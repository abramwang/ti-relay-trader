package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"

	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

var ErrBrokerCloseConflict = errors.New("broker close publication already exists")

// BrokerCloseRoute comes only from the account catalog, never the report.
type BrokerCloseRoute struct {
	AccountID, NativeAccountID, BrokerID, GatewayID, ReplyStream string
}

func (route BrokerCloseRoute) valid() bool {
	return route.AccountID != "" && route.BrokerID != "" && route.GatewayID != "" &&
		route.ReplyStream == "relay:prod:v1:"+route.BrokerID+":"+route.GatewayID+":reply"
}

type brokerCloseObservation struct {
	asset      trading.Asset
	positions  []trading.Position
	capturedAt time.Time
}

// PublishBrokerClose writes the verified accounts and the report together.
// An incomplete query is an account result; a storage or ownership failure
// rolls back the entire publication. Reruns must not prune an earlier capture.
func (repo *Repository) PublishBrokerClose(ctx context.Context, run JobRun, routes []BrokerCloseRoute) (JobRun, error) {
	if run.ScopeDigest == "" || run.JobName != "post_close_capture" || len(routes) == 0 ||
		run.RunID == "" || strings.TrimSpace(run.RunID) != run.RunID || run.Skipped ||
		(run.Status != "succeeded" && run.Status != "failed" && run.Status != "completed") ||
		run.Report["dry_run"] != false || run.Report["skip_refresh"] != false {
		return JobRun{}, ErrInvalidLedgerInput
	}
	for _, key := range []string{"broker_close_snapshot", "broker_close_snapshot_run_id", "snapshot_account_ids", "relay_job_scope"} {
		if _, exists := run.Report[key]; exists {
			return JobRun{}, ErrInvalidLedgerInput
		}
	}
	now := repo.now()
	run, err := normalizeJobRun(run, now)
	if err != nil {
		return JobRun{}, err
	}
	var report baselineJobReport
	raw, err := json.Marshal(run.Report)
	if err != nil || json.Unmarshal(raw, &report) != nil || len(report.Accounts) != len(routes) {
		return JobRun{}, ErrInvalidLedgerInput
	}
	byID := make(map[string]int, len(routes))
	for i, a := range report.Accounts {
		byID[a.AccountID] = i
	}
	db, ok := repo.exec.(*sql.DB)
	if !ok {
		return JobRun{}, errors.New("transactional broker close store required")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return JobRun{}, err
	}
	defer tx.Rollback()
	writer := NewRepository(tx)
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM job_runs WHERE run_id=$1)", run.RunID).Scan(&exists); err != nil {
		return JobRun{}, err
	}
	if exists {
		return JobRun{}, ErrBrokerCloseConflict
	}

	results := make([]any, 0, len(routes))
	published := make([]string, 0, len(routes))
	total := 0
	for _, route := range routes {
		i, ok := byID[route.AccountID]
		if !ok || !route.valid() {
			return JobRun{}, ErrInvalidLedgerInput
		}
		delete(byID, route.AccountID)
		a := report.Accounts[i]
		item := map[string]any{"account_id": a.AccountID, "asset_snapshot_written": false}
		results = append(results, item)
		if a.SnapshotBlocked || len(a.Errors) != 0 || !a.Freshness.OK || !a.Freshness.AssetFresh || !a.Freshness.PositionsFresh {
			item["errors"] = []string{"refresh_incomplete"}
			continue
		}
		obs, reason, err := readBrokerClose(ctx, tx, route, run.TargetTradeDate, now, report, i)
		if err != nil {
			return JobRun{}, err
		}
		if reason != "" {
			item["errors"] = []string{reason}
			continue
		}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM asset_snapshots WHERE account_id=$1 AND trade_date=$2::date AND snapshot_type IN ('broker_close','close')
			UNION ALL
			SELECT 1 FROM position_snapshots WHERE account_id=$1 AND trade_date=$2::date AND snapshot_type IN ('broker_close','close')
		)`, a.AccountID, run.TargetTradeDate).Scan(&exists); err != nil {
			return JobRun{}, err
		}
		if exists {
			return JobRun{}, ErrBrokerCloseConflict
		}
		base := map[string]any{"trade_date": run.TargetTradeDate, "snapshot_type": "broker_close", "source": run.JobName,
			"run_id": run.RunID, "relay_job_scope": run.ScopeDigest, "input_snapshot_type": "",
			"asset_query_message_id": a.Freshness.Terminals.Asset.MessageID, "position_query_message_id": a.Freshness.Terminals.Positions.MessageID}
		assetRaw := maps.Clone(base)
		assetRaw["asset"], assetRaw["broker_asset"] = obs.asset, obs.asset
		if err := writer.UpsertAssetSnapshotForDate(ctx, obs.asset, run.TargetTradeDate, "broker_close", run.JobName, assetRaw, obs.capturedAt); err != nil {
			return JobRun{}, err
		}
		for _, p := range obs.positions {
			positionRaw := maps.Clone(base)
			positionRaw["position"], positionRaw["broker_position"] = p, p
			if err := writer.UpsertPositionSnapshotWithType(ctx, p, "broker_close", run.JobName, positionRaw, obs.capturedAt); err != nil {
				return JobRun{}, err
			}
		}
		item["asset_snapshot_written"], item["captured_at"] = true, baselineTime(obs.capturedAt)
		item["positions_count"], item["position_snapshots_written"] = len(obs.positions), len(obs.positions)
		total += len(obs.positions)
		published = append(published, a.AccountID)
	}
	run.Report = maps.Clone(run.Report)
	status := "completed"
	if len(published) != len(routes) {
		status, run.Status, run.Report["ok"] = "failed", "failed", false
		run.ErrorSummary = "one or more broker close accounts lack verified query evidence"
	}
	run.FinishedAt = repo.now()
	run.DurationMS = max(0, run.FinishedAt.Sub(run.StartedAt).Milliseconds())
	run.Report["snapshot_account_ids"] = published
	run.Report["broker_close_snapshot_run_id"] = run.RunID
	run.Report["broker_close_snapshot"] = map[string]any{
		"ok": status == "completed", "result": map[string]any{
			"run_id": run.RunID, "trade_date": run.TargetTradeDate, "source": run.JobName, "status": status,
			"snapshot_type": "broker_close", "snapshot_only": true, "dry_run": false, "completed_at": baselineTime(run.FinishedAt),
			"accounts": results, "asset_snapshots": len(published), "position_snapshots": total, "account_error_count": len(routes) - len(published),
		},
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

func readBrokerClose(ctx context.Context, tx *sql.Tx, route BrokerCloseRoute, day string, now time.Time, report baselineJobReport, index int) (brokerCloseObservation, string, error) {
	var obs brokerCloseObservation
	terms := report.Accounts[index].Freshness.Terminals
	if terms.Asset.MessageID == "" || terms.Positions.MessageID == "" || terms.Asset.MessageID == terms.Positions.MessageID {
		return obs, "query_identity_missing", nil
	}
	positions, err := loadRoutedBaselineReplies(ctx, tx, route.AccountID, terms.Positions.MessageID, route.ReplyStream)
	if err != nil {
		return obs, "", err
	}
	assets, err := loadRoutedBaselineReplies(ctx, tx, route.AccountID, terms.Asset.MessageID, route.ReplyStream)
	if err != nil {
		return obs, "", err
	}
	q := PositionBaselineQuery{Environment: "production", AccountID: route.AccountID, BrokerID: route.BrokerID, GatewayID: route.GatewayID, TradeDate: day}
	meta := PositionBaseline{Proof: map[string]bool{}}
	expected, asset, start, err := inspectBaselineArchive(&meta, q, now, report, positions, assets)
	if err != nil {
		return obs, "", err
	}
	if len(meta.QualityFlags) > 0 {
		return obs, meta.QualityFlags[0], nil
	}
	if asset == nil || !closeBusinessTime(day, start) || meta.SourceBrokerAccountID != firstNonEmpty(route.NativeAccountID, route.AccountID) {
		return obs, "cash_source_unverified", nil
	}
	obs.asset = *asset
	for _, page := range append(positions, assets...) {
		if !obs.collect(page, day, start, now) {
			return brokerCloseObservation{}, "invalid_broker_close_page", nil
		}
	}
	if len(obs.positions) != len(expected) || asset.UpdatedAt.After(obs.capturedAt) {
		return brokerCloseObservation{}, "source_generation_mismatch", nil
	}
	if len(obs.positions) == 0 && asset.MarketValue > 0 {
		return brokerCloseObservation{}, "empty_positions_with_market_value", nil
	}
	return obs, "", nil
}

func closeBusinessTime(day string, at time.Time) bool {
	local := at.In(timeutil.Location())
	return local.Format("2006-01-02") == day && local.Hour() >= 15
}

// The legacy projection uses zero-valued fields. On new publication, require
// the actual values on the wire before interpreting a zero as a fact.
func (o *brokerCloseObservation) collect(raw baselineRawReply, day string, start, now time.Time) bool {
	var page struct {
		ProducedAt time.Time `json:"produced_at"`
		Chunk      struct {
			Last *bool `json:"is_last"`
		} `json:"chunk"`
		Payload struct {
			Account *struct {
				CashAvailable *float64 `json:"cash_available"`
				CashTotal     *float64 `json:"cash_total"`
				NetAsset      *float64 `json:"net_asset"`
				MarketValue   *float64 `json:"market_value"`
			} `json:"account"`
			Items *[]struct {
				trading.Position
				Qty      *int64 `json:"quantity"`
				Sellable *int64 `json:"sellable_qty"`
			} `json:"items"`
		} `json:"payload"`
	}
	if ValidateCurrentBaselineSourceJSON(raw.Body) != nil || json.Unmarshal(raw.Body, &page) != nil || page.Chunk.Last == nil ||
		!closeBusinessTime(day, raw.ReceivedAt) || !closeBusinessTime(day, page.ProducedAt) || page.ProducedAt.Before(start) || page.ProducedAt.After(now) {
		return false
	}
	if raw.ReceivedAt.After(o.capturedAt) {
		o.capturedAt = raw.ReceivedAt
	}
	if a := page.Payload.Account; a != nil {
		return page.Payload.Items == nil && a.CashAvailable != nil && a.CashTotal != nil && a.NetAsset != nil && a.MarketValue != nil
	}
	if page.Payload.Items == nil {
		return false
	}
	for _, row := range *page.Payload.Items {
		if row.Qty == nil || row.Sellable == nil || *row.Sellable > *row.Qty {
			return false
		}
		if *row.Qty == 0 {
			continue
		}
		p := row.Position
		p.Quantity, p.SellableQty = *row.Qty, *row.Sellable
		p.TradeDate, p.SnapshotType, p.UpdatedAt = day, "broker_close", page.ProducedAt
		p.MarketValue = float64(p.Quantity) * max(0, p.LastPrice)
		o.positions = append(o.positions, p)
	}
	return true
}
