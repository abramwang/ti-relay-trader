package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/performance"
)

func calculatePerformanceDay(ctx context.Context, service *performance.Service, item *performanceRebuildItem, publish bool) error {
	cost, err := service.CalculateCostLedger(ctx, item.AccountID, item.TradeDate, performance.CostLedgerOptions{})
	item.Cost = cost
	if err != nil {
		return fmt.Errorf("cost ledger: %w", err)
	}
	eligible := publish && performanceCostPublishable(cost.Status)
	if eligible {
		if err := service.ValidateCostPersistence(cost); err != nil {
			return fmt.Errorf("cost ledger: %w", err)
		}
	}
	nav, err := service.CalculateEconomicNAV(ctx, item.AccountID, item.TradeDate, performance.EconomicNAVOptions{
		Persist: eligible, PublishableOnly: true,
	})
	if err != nil {
		return fmt.Errorf("economic nav: %w", err)
	}
	item.NAV = nav
	return nil
}

// The service writes the NAV pair under a savepoint. Only the outer commit
// publishes it, together with the costs calculated from the same DB snapshot.
func publishPerformanceDay(ctx context.Context, db *sql.DB, options performance.Options, item *performanceRebuildItem) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	repo := ledger.NewRepository(tx)
	// Remember the current version before the service stages its replacement.
	// A cash-only correction can break the next day even with identical costs.
	later, err := hasLaterPerformance(ctx, tx, item.AccountID, item.TradeDate)
	if err != nil {
		return err
	}
	var current *ledger.PerformanceNAV
	if later {
		rows, err := repo.ListPerformanceNAVs(ctx, item.AccountID, item.TradeDate, item.TradeDate)
		if err != nil {
			return err
		}
		if len(rows) == 1 {
			current = &rows[0]
		}
	}
	options.Store = repo
	service, err := performance.New(options)
	if err != nil {
		return err
	}
	staged := performanceRebuildItem{AccountID: item.AccountID, TradeDate: item.TradeDate}
	err = calculatePerformanceDay(ctx, service, &staged, true)
	// A failed or ambiguous commit must not leak a staged NAV ID or persisted
	// receipt. The caller retains only the original, unpersisted cost preview.
	item.Cost = staged.Cost
	if err != nil {
		return err
	}
	if !staged.NAV.Persisted {
		*item = staged
		return nil
	}
	if later && staged.NAV.Publication == "created" && changesNAVBasis(current, staged.NAV.NAV) {
		return fmt.Errorf("%w: later performance days require an explicit NAV review", ledger.ErrNAVConflict)
	}
	rows, err := publishDayCosts(ctx, tx, &staged, later)
	if err != nil {
		return fmt.Errorf("publish costs: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit performance day; verify ledger before retry: %w", err)
	}
	staged.Cost.Positions, staged.Cost.Persisted = rows, true
	*item = staged
	return nil
}

func changesNAVBasis(old *ledger.PerformanceNAV, next ledger.PerformanceNAV) bool {
	return old == nil || old.FormulaVersion != next.FormulaVersion || old.Status != next.Status ||
		old.OpenEconomicNAV != next.OpenEconomicNAV || old.CloseEconomicNAV != next.CloseEconomicNAV ||
		old.ExternalNetFlow != next.ExternalNetFlow || old.SettlementAdjustment != next.SettlementAdjustment ||
		old.AccountDayPnL != next.AccountDayPnL || old.ReturnDenominator != next.ReturnDenominator ||
		old.DailyReturn != next.DailyReturn || old.CumulativeNAV != next.CumulativeNAV
}

func publishDayCosts(ctx context.Context, tx *sql.Tx, item *performanceRebuildItem, later bool) ([]ledger.PositionCostState, error) {
	if !performanceResultPublishable(item.Cost.Status, item.NAV.Status) ||
		(item.NAV.Publication != "created" && item.NAV.Publication != "reused") || item.NAV.NAV.Version < 1 ||
		item.Cost.AccountID != item.AccountID || item.Cost.TradeDate != item.TradeDate ||
		item.NAV.NAV.AccountID != item.AccountID || item.NAV.NAV.TradeDate != item.TradeDate {
		return nil, ledger.ErrInvalidLedgerInput
	}
	repo := ledger.NewRepository(tx)
	existing, err := repo.ListPositionCostStates(ctx, ledger.PositionCostStateQuery{AccountID: item.AccountID, TradeDate: item.TradeDate})
	if err != nil {
		return nil, err
	}
	// A legacy cost-only day or missing buckets need explicit reconciliation.
	// Never use an upsert to silently repair them during an ordinary rebuild.
	first := item.NAV.Publication == "created" && item.NAV.NAV.Version == 1
	if first && len(existing) != 0 {
		return nil, fmt.Errorf("%w: costs already exist without a current NAV", ledger.ErrNAVConflict)
	}
	if !first && len(existing) != len(item.Cost.Positions) {
		return nil, fmt.Errorf("%w: cost bucket count changed", ledger.ErrNAVConflict)
	}
	type key struct{ bucket, symbol, exchange string }
	byKey := make(map[key]ledger.PositionCostState, len(existing))
	for _, row := range existing {
		byKey[key{row.CostBucket, row.Symbol, row.Exchange}] = row
	}
	rows := make([]ledger.PositionCostState, len(item.Cost.Positions))
	for i, row := range item.Cost.Positions {
		if row.AccountID != item.AccountID || row.TradeDate != item.TradeDate || !performanceCostPublishable(row.Status) {
			return nil, ledger.ErrInvalidLedgerInput
		}
		k := key{row.CostBucket, row.Symbol, row.Exchange}
		if first {
			if _, duplicate := byKey[k]; duplicate {
				return nil, fmt.Errorf("%w: duplicate cost bucket", ledger.ErrInvalidLedgerInput)
			}
			byKey[k] = row
		} else {
			old, ok := byKey[k]
			if !ok || old.Source != row.Source {
				return nil, fmt.Errorf("%w: cost bucket or source changed", ledger.ErrNAVConflict)
			}
			delete(byKey, k)
			if sameRebuildCost(old, row) {
				rows[i] = old
				continue
			}
			if item.NAV.Publication != "created" {
				return nil, fmt.Errorf("%w: stored cost differs on NAV replay", ledger.ErrNAVConflict)
			}
		}
		if later {
			return nil, fmt.Errorf("%w: later performance days require an explicit cost review", ledger.ErrNAVConflict)
		}
		rows[i], err = repo.UpsertPositionCostState(ctx, row)
		if err != nil {
			return nil, err
		}
	}
	return rows, nil
}

func hasLaterPerformance(ctx context.Context, tx *sql.Tx, account, day string) (bool, error) {
	var later bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM performance_position_cost_states WHERE account_id=$1 AND trade_date>$2::date
		UNION ALL SELECT 1 FROM performance_nav_versions WHERE account_id=$1 AND trade_date>$2::date
	)`, account, day).Scan(&later)
	return later, err
}

func rebuildCostContent(row ledger.PositionCostState) ledger.PositionCostState {
	row.CalculatedAt, row.CreatedAt, row.UpdatedAt = time.Time{}, time.Time{}, time.Time{}
	return row
}

func sameRebuildCost(a, b ledger.PositionCostState) bool {
	x, err := json.Marshal(rebuildCostContent(a))
	if err != nil {
		return false
	}
	y, err := json.Marshal(rebuildCostContent(b))
	return err == nil && bytes.Equal(x, y)
}
