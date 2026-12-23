package ledger

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"ti-relay-trader/internal/trading"
)

var ErrClosePriceUnavailable = errors.New("historical closing prices unavailable")

// The API resolves the scope and sources. The caller supplies only the two
// run IDs and the date, never the portfolio, cash balance or closing prices.
type SecuritiesClose struct {
	RunID, CaptureRunID, TradeDate string
	Trigger                        string
	CloseScope, CaptureScope       string
	Routes                         []BrokerCloseRoute
}

// CloseValuer uses already fetched marks. No remote I/O in the write transaction.
type CloseValuer func(trading.Asset, []trading.Position, []trading.Fill) (trading.Asset, error)

func (b SecuritiesClose) accountIDs() ([]string, error) {
	date, err := normalizeTradeDate(b.TradeDate)
	if err != nil || date == "" || date != b.TradeDate || b.CaptureScope == "" || b.CloseScope == "" || b.CaptureScope == b.CloseScope ||
		len(b.Routes) == 0 || b.RunID == "" || b.CaptureRunID == "" || b.RunID == b.CaptureRunID ||
		strings.TrimSpace(b.RunID) != b.RunID || strings.TrimSpace(b.CaptureRunID) != b.CaptureRunID {
		return nil, ErrInvalidLedgerInput
	}
	ids := make([]string, len(b.Routes))
	for i, r := range b.Routes {
		env := r.snapshotEnvironment()
		if env == "" || (env == "test" && len(b.Routes) != 1) || (i > 0 && ids[i-1] >= r.AccountID) {
			return nil, ErrInvalidLedgerInput
		}
		ids[i] = r.AccountID
	}
	return ids, nil
}

// Select symbols from this publication only. The write path rechecks the
// report, archived pages and snapshots after obtaining market data.
func (repo *Repository) CloseSymbols(ctx context.Context, b SecuritiesClose) ([]string, error) {
	ids, err := b.accountIDs()
	if err != nil {
		return nil, err
	}
	q, err := repo.queryer()
	if err != nil {
		return nil, err
	}
	job, err := loadBaselineJob(ctx, q, b.TradeDate, "broker_close_snapshot", b.CaptureRunID, b.CaptureScope)
	if err != nil {
		return nil, err
	}
	if job.Capture.Result.RunID != b.CaptureRunID || (b.Routes[0].Environment == "test" && job.AccountScope.Environment != "test") {
		return nil, ErrJobRunScopeConflict
	}
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT symbol,exchange FROM position_snapshots
		WHERE trade_date=$1::date AND snapshot_type='broker_close' AND raw_payload->>'run_id'=$2
		AND raw_payload->>'relay_job_scope'=$3 AND account_id=ANY($4::text[]) ORDER BY symbol,exchange LIMIT $5`,
		b.TradeDate, b.CaptureRunID, b.CaptureScope, ids, PositionBaselineMaxRows+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var symbols []string
	for rows.Next() {
		var symbol, exchange string
		if err := rows.Scan(&symbol, &exchange); err != nil {
			return nil, err
		}
		if len(symbols) >= PositionBaselineMaxRows {
			return nil, ErrPositionBaselineTooLarge
		}
		symbols = append(symbols, symbol+"."+exchange)
	}
	return symbols, rows.Err()
}

func (repo *Repository) PublishSecuritiesClose(ctx context.Context, b SecuritiesClose, value CloseValuer) (JobRun, error) {
	ids, err := b.accountIDs()
	if err != nil || value == nil {
		return JobRun{}, ErrInvalidLedgerInput
	}
	db, ok := repo.exec.(*sql.DB)
	if !ok {
		return JobRun{}, errors.New("transactional securities close store required")
	}
	started := repo.now()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return JobRun{}, err
	}
	defer tx.Rollback()
	var occupied bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM job_runs WHERE run_id=$1
		UNION ALL SELECT 1 FROM asset_snapshots WHERE account_id=ANY($2::text[]) AND trade_date=$3::date AND snapshot_type='close'
		UNION ALL SELECT 1 FROM position_snapshots WHERE account_id=ANY($2::text[]) AND trade_date=$3::date AND snapshot_type='close'
	)`, b.RunID, ids, b.TradeDate).Scan(&occupied)
	if err != nil {
		return JobRun{}, err
	}
	if occupied {
		return JobRun{}, ErrBrokerCloseConflict
	}
	report, err := loadBaselineJob(ctx, tx, b.TradeDate, "broker_close_snapshot", b.CaptureRunID, b.CaptureScope)
	if err != nil {
		return JobRun{}, err
	}
	capture := report.Capture.Result
	if capture.RunID != b.CaptureRunID || (b.Routes[0].Environment == "test" && report.AccountScope.Environment != "test") ||
		!capture.validScopedPublication(b.TradeDate, "broker_close") ||
		len(capture.Accounts) != len(ids) || len(report.Accounts) != len(ids) {
		return JobRun{}, ErrJobRunScopeConflict
	}
	index := make(map[string]int, len(ids))
	for i, a := range report.Accounts {
		index[a.AccountID] = i
	}
	writer := NewRepository(tx)
	results := make([]any, 0, len(ids))
	var published []string
	total := 0
	for i, route := range b.Routes {
		source := capture.Accounts[i]
		j, found := index[route.AccountID]
		if !found || source.AccountID != route.AccountID {
			return JobRun{}, ErrJobRunScopeConflict
		}
		item := map[string]any{"account_id": route.AccountID, "asset_snapshot_written": false}
		results = append(results, item)
		if !source.AssetWritten || len(source.Errors) > 0 {
			item["errors"] = []string{"broker_capture_unavailable"}
			continue
		}
		obs, reason, err := readBrokerObservation(ctx, tx, route, b.TradeDate, started, report, j, "broker_close")
		if err != nil {
			return JobRun{}, err
		}
		if reason != "" || source.Count == nil || source.Written == nil || *source.Count != len(obs.positions) || *source.Written != len(obs.positions) {
			return JobRun{}, ErrJobRunScopeConflict
		}
		terms := report.Accounts[j].Freshness.Terminals
		snapshot, err := loadBaselineSnapshot(ctx, tx, PositionBaselineQuery{AccountID: route.AccountID, TradeDate: b.TradeDate}, "broker_close")
		if err != nil {
			return JobRun{}, err
		}
		if snapshot.Raw.AssetQueryID != terms.Asset.MessageID || snapshot.Raw.PositionQueryID != terms.Positions.MessageID ||
			!b.matchesSource(snapshot, obs) {
			return JobRun{}, ErrJobRunScopeConflict
		}
		stored, err := writer.GetAssetSnapshot(ctx, route.AccountID, b.TradeDate, "broker_close")
		if err != nil {
			return JobRun{}, err
		}
		// GetAssetSnapshot casts the same JSON timestamp to timestamptz,
		// rounding to microseconds. matchesSource checked the exact raw time.
		if stored.UpdatedAt.Sub(obs.asset.UpdatedAt).Abs() >= time.Microsecond {
			return JobRun{}, ErrJobRunScopeConflict
		}
		stored.UpdatedAt = obs.asset.UpdatedAt
		if !baselineAssetFactEqual(&stored, &obs.asset) {
			return JobRun{}, ErrJobRunScopeConflict
		}
		if err := writer.writeValuedClose(ctx, b, obs, value); err != nil {
			return JobRun{}, err
		}
		item["asset_snapshot_written"], item["captured_at"] = true, baselineTime(obs.asset.UpdatedAt)
		item["positions_count"], item["position_snapshots_written"] = len(obs.positions), len(obs.positions)
		total += len(obs.positions)
		published = append(published, route.AccountID)
	}
	if len(published) == 0 {
		return JobRun{}, ErrJobRunScopeConflict
	}
	finished := repo.now()
	complete := len(published) == len(ids)
	status, publication := "succeeded", "completed"
	if !complete {
		status, publication = "failed", "failed"
	}
	const job = "post_close_settlement"
	run := JobRun{RunID: b.RunID, JobName: job, ScopeDigest: b.CloseScope, TargetTradeDate: b.TradeDate, Status: status, Trigger: b.Trigger, StartedAt: started, FinishedAt: finished,
		Report: map[string]any{
			"job": job, "ok": complete, "selected_account_ids": ids, "snapshot_account_ids": published, "capture_run_id": b.CaptureRunID,
			"account_scope": map[string]any{"environment": b.Routes[0].snapshotEnvironment(), "asset_class": "securities", "performance_only": false},
			"trading_day":   map[string]any{"target_trade_date": b.TradeDate},
			"settlement_snapshot": map[string]any{"ok": complete, "result": map[string]any{
				"run_id": b.RunID, "trade_date": b.TradeDate, "source": job, "status": publication, "completed_at": baselineTime(finished),
				"input_snapshot_type": "broker_close", "snapshot_type": "close", "dry_run": false, "snapshot_only": false,
				"accounts": results, "asset_snapshots": len(published), "position_snapshots": total, "account_error_count": len(ids) - len(published),
			}},
		}}
	if !complete {
		run.ErrorSummary = "one or more accounts lack a verified broker close"
	}
	saved, err := writer.UpsertJobRun(ctx, run)
	if err != nil {
		return JobRun{}, err
	}
	if err := tx.Commit(); err != nil {
		return JobRun{}, err
	}
	return saved, nil
}

func (b SecuritiesClose) matchesSource(s baselineSnapshot, obs brokerObservation) bool {
	if !s.Exists || !snapshotScopeMatches(s, b.CaptureScope) || s.Raw.RunID != b.CaptureRunID || s.Raw.Source != "post_close_capture" ||
		(obs.counterSession != "" && s.Raw.CounterSession != obs.counterSession) || s.Raw.CaptureRunID != "" ||
		s.Raw.InputSnapshotType != "" || !s.CapturedAt.Equal(obs.capturedAt) ||
		!baselineAssetFactEqual(s.Raw.Asset, &obs.asset) || !baselineAssetFactEqual(s.Raw.BrokerAsset, &obs.asset) {
		return false
	}
	return s.matchesPositions(obs)
}

func (s baselineSnapshot) matchesPositions(obs brokerObservation) bool {
	if len(s.Rows) != len(obs.positions) {
		return false
	}
	byID := make(map[string]trading.Position, len(obs.positions))
	for _, p := range obs.positions {
		byID[p.Symbol+"."+string(p.Exchange)] = p
	}
	for _, row := range s.Rows {
		p, ok := byID[row.Symbol+"."+row.Exchange]
		if !ok || p.Quantity != row.Quantity || p.SellableQty != row.SellableQty || !row.CapturedAt.Equal(s.CapturedAt) ||
			row.Raw.RunID != s.Raw.RunID || row.Raw.InputSnapshotType != "" {
			return false
		}
	}
	return true
}

func validValuedPosition(old, p trading.Position) bool {
	return p.AccountID == old.AccountID && p.Symbol == old.Symbol && p.Exchange == old.Exchange && p.Quantity == old.Quantity &&
		p.SellableQty == old.SellableQty && p.TradeDate == old.TradeDate && p.UpdatedAt.Equal(old.UpdatedAt) &&
		p.LastPrice > 0 && p.MarketValue == p.LastPrice*float64(p.Quantity)
}

func (repo *Repository) writeValuedClose(ctx context.Context, b SecuritiesClose, obs brokerObservation, value CloseValuer) error {
	// Read fills with the same transaction as the source verification. Page by
	// ledger offset, never the terminal's default first page.
	var fills []trading.Fill
	for {
		rows, err := repo.ListFills(ctx, trading.FillQuery{AccountID: obs.asset.AccountID, TradeDate: b.TradeDate, History: true, Limit: 500, Cursor: strconv.Itoa(len(fills))})
		if err != nil {
			return err
		}
		fills = append(fills, rows...)
		if len(fills) > PositionBaselineMaxRows {
			return ErrPositionBaselineTooLarge
		}
		if len(rows) < 500 {
			break
		}
	}
	positions := slices.Clone(obs.positions)
	asset, err := value(obs.asset, positions, fills)
	if err != nil {
		return err
	}
	at := obs.asset.UpdatedAt
	if asset.AccountID != obs.asset.AccountID || !asset.UpdatedAt.Equal(at) {
		return ErrJobRunScopeConflict
	}
	const source = "post_close_settlement"
	base := map[string]any{"run_id": b.RunID, "relay_job_scope": b.CloseScope, "capture_run_id": b.CaptureRunID,
		"trade_date": b.TradeDate, "source": source, "snapshot_type": "close", "input_snapshot_type": "broker_close",
		"valuation":    map[string]any{"source": "meridian_1d_close", "trade_date": b.TradeDate},
		"reverse_repo": map[string]any{"source": "ordinary_fill_ledger", "cash_observed_at": at, "principal_receivable": asset.ReverseRepoReceivable}}
	raw := maps.Clone(base)
	raw["asset"], raw["broker_asset"] = asset, obs.asset
	if err := repo.UpsertAssetSnapshotForDate(ctx, asset, b.TradeDate, "close", source, raw, at); err != nil {
		return err
	}
	for i, p := range positions {
		old := obs.positions[i]
		if !validValuedPosition(old, p) {
			return ErrJobRunScopeConflict
		}
		p.SnapshotType = "close"
		raw := maps.Clone(base)
		raw["position"], raw["broker_position"] = p, old
		if err := repo.UpsertPositionSnapshotWithType(ctx, p, "close", source, raw, at); err != nil {
			return err
		}
	}
	return nil
}
