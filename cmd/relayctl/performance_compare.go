package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"

	"ti-relay-trader/internal/ledger"
)

// Comparisons describe differences only. They are neither a publication plan
// nor an approval to replace an existing cost chain or reviewed reconciliation.
type performanceComparison struct {
	Current          *ledger.PerformanceNAV `json:"current_nav"`
	Reconciliation   *currentReconciliation `json:"current_reconciliation"`
	ChangedNAVFields []string               `json:"changed_nav_fields"`
	StoredRows       int                    `json:"stored_cost_rows"`
	PreviewRows      int                    `json:"preview_cost_rows"`
	CostChanges      []costChange           `json:"cost_changes"`
	LaterDays        bool                   `json:"has_later_performance"`
	Flags            []string               `json:"review_flags"`
}

type currentReconciliation struct {
	ID           string `json:"reconciliation_id"`
	Status       string `json:"status"`
	ObservedDate string `json:"observed_trade_date"`
	Reviewed     bool   `json:"reviewed"`
}

type costKey struct {
	Bucket   string `json:"cost_bucket"`
	Symbol   string `json:"symbol"`
	Exchange string `json:"exchange"`
}

type costChange struct {
	costKey
	Kind   string   `json:"kind"`
	Fields []string `json:"fields,omitempty"`
}

func compareStoredPerformance(ctx context.Context, tx *sql.Tx, item performanceRebuildItem) (*performanceComparison, error) {
	// Do not use performancePreviewStore here: it overlays earlier candidate days.
	repo := ledger.NewRepository(tx)
	account, day := item.AccountID, item.TradeDate
	current, err := repo.ListPerformanceNAVs(ctx, account, day, day)
	if err != nil {
		return nil, err
	}
	recs, err := repo.ListNAVReconciliations(ctx, account, day, day)
	if err != nil {
		return nil, err
	}
	costs, err := repo.ListPositionCostStates(ctx, ledger.PositionCostStateQuery{AccountID: account, TradeDate: day})
	if err != nil {
		return nil, err
	}
	later, err := hasLaterPerformance(ctx, tx, account, day)
	if err != nil {
		return nil, err
	}
	return comparePerformanceDay(item, current, recs, costs, later)
}

func comparePerformanceDay(item performanceRebuildItem, current []ledger.PerformanceNAV, recs []ledger.NAVReconciliation, stored []ledger.PositionCostState, later bool) (*performanceComparison, error) {
	account, day := item.AccountID, item.TradeDate
	candidate := item.NAV.NAV
	if account == "" || day == "" || candidate.AccountID != account || candidate.TradeDate != day ||
		item.NAV.AccountID != account || item.NAV.TradeDate != day ||
		item.Cost.AccountID != account || item.Cost.TradeDate != day || len(current) > 1 {
		return nil, fmt.Errorf("invalid performance comparison scope")
	}
	out := &performanceComparison{
		LaterDays: later, StoredRows: len(stored), PreviewRows: len(item.Cost.Positions),
		Flags: []string{}, CostChanges: []costChange{},
	}
	if !performanceResultPublishable(item.Cost.Status, item.NAV.Status) {
		out.Flags = append(out.Flags, "preview_not_publishable")
	}
	if len(current) == 0 {
		out.Flags = append(out.Flags, "no_current_nav")
		if len(stored) > 0 || len(recs) > 0 {
			out.Flags = append(out.Flags, "ledger_rows_without_current_nav")
		}
	} else {
		n := current[0]
		if n.AccountID != account || n.TradeDate != day || !n.IsCurrent || n.PerformanceNAVPK <= 0 || n.Version <= 0 {
			return nil, fmt.Errorf("invalid current NAV identity")
		}
		out.Current = &n
		if n.Status == "finalized" {
			out.Flags = append(out.Flags, "finalized_nav")
		}
		for _, r := range recs {
			if r.PerformanceNAVPK != n.PerformanceNAVPK {
				continue
			}
			if r.AccountID != account || r.TradeDate != day || r.ReconciliationID == "" || out.Reconciliation != nil {
				return nil, fmt.Errorf("invalid current reconciliation identity")
			}
			reviewed := r.ReviewedBy != "" || !r.ReviewedAt.IsZero()
			out.Reconciliation = &currentReconciliation{r.ReconciliationID, r.Status, r.ObservedTradeDate, reviewed}
			if reviewed {
				out.Flags = append(out.Flags, "reviewed_reconciliation")
			}
			if r.ObservedTradeDate != day {
				out.Flags = append(out.Flags, "different_observation_day")
			}
			if r.ProvisionalCloseNAV != n.CloseEconomicNAV {
				out.Flags = append(out.Flags, "reconciliation_close_mismatch")
			}
		}
		if out.Reconciliation == nil {
			out.Flags = append(out.Flags, "missing_current_reconciliation")
		}
		// Version, IDs, timestamps and preview/publish source are not economic changes.
		candidate.PerformanceNAVPK, candidate.Version, candidate.IsCurrent, candidate.Source = n.PerformanceNAVPK, n.Version, n.IsCurrent, n.Source
		candidate.CreatedAt, candidate.UpdatedAt, candidate.FinalizedAt = n.CreatedAt, n.UpdatedAt, n.FinalizedAt
		fields, err := changedJSONFields(n, candidate)
		if err != nil {
			return nil, err
		}
		out.ChangedNAVFields = fields
	}
	if later && changesNAVBasis(out.Current, candidate) {
		out.Flags = append(out.Flags, "later_days_require_nav_review")
	}
	if err := out.compareCosts(account, day, stored, item.Cost.Positions); err != nil {
		return nil, err
	}
	return out, nil
}

func (out *performanceComparison) compareCosts(account, day string, stored, preview []ledger.PositionCostState) error {
	index := func(group []ledger.PositionCostState) (map[costKey]ledger.PositionCostState, error) {
		rows := make(map[costKey]ledger.PositionCostState, len(group))
		for _, row := range group {
			key := costKey{row.CostBucket, row.Symbol, row.Exchange}
			_, duplicate := rows[key]
			if row.AccountID != account || row.TradeDate != day || key.Bucket == "" || key.Symbol == "" || key.Exchange == "" || duplicate {
				return nil, fmt.Errorf("invalid or duplicate cost bucket in performance comparison")
			}
			rows[key] = row
		}
		return rows, nil
	}
	rows, err := index(stored)
	if err != nil {
		return err
	}
	next, err := index(preview)
	if err != nil {
		return err
	}
	for key, row := range next {
		old, ok := rows[key]
		if !ok {
			out.CostChanges = append(out.CostChanges, costChange{costKey: key, Kind: "preview_only"})
			continue
		}
		delete(rows, key)
		if sameRebuildCost(old, row) {
			continue
		}
		fields, err := changedJSONFields(rebuildCostContent(old), rebuildCostContent(row))
		if err != nil {
			return err
		}
		out.CostChanges = append(out.CostChanges, costChange{costKey: key, Kind: "changed", Fields: fields})
	}
	for key := range rows {
		out.CostChanges = append(out.CostChanges, costChange{costKey: key, Kind: "stored_only"})
	}
	sort.Slice(out.CostChanges, func(i, j int) bool {
		a, b := out.CostChanges[i], out.CostChanges[j]
		if a.Bucket != b.Bucket {
			return a.Bucket < b.Bucket
		}
		if a.Symbol != b.Symbol {
			return a.Symbol < b.Symbol
		}
		return a.Exchange < b.Exchange
	})
	if len(out.CostChanges) > 0 && out.LaterDays {
		out.Flags = append(out.Flags, "later_days_require_cost_review")
	}
	return nil
}

// Preserve exact serialized amounts, including distinctions between absent and null.
func changedJSONFields(a, b any) ([]string, error) {
	objects := [2]map[string]json.RawMessage{}
	for i, v := range []any{a, b} {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &objects[i]); err != nil {
			return nil, err
		}
	}
	fields := []string{}
	for k, left := range objects[0] {
		right := objects[1][k]
		delete(objects[1], k)
		if bytes.Equal(left, right) {
			continue
		}
		if len(right) > 0 && left[0] == '{' && right[0] == '{' {
			more, err := changedJSONFields(left, right)
			if err != nil {
				return nil, err
			}
			for _, field := range more {
				fields = append(fields, k+"."+field)
			}
		} else {
			fields = append(fields, k)
		}
	}
	for k := range objects[1] {
		fields = append(fields, k)
	}
	sort.Strings(fields)
	return fields, nil
}
