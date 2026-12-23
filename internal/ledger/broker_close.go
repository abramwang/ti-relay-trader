package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

var ErrBrokerCloseConflict = errors.New("broker close publication already exists")

// BrokerCloseRoute comes only from the account catalog, never the report.
// Opening and closing captures use the same account and reply stream.
type BrokerCloseRoute struct {
	AccountID, NativeAccountID, BrokerID, GatewayID, ReplyStream string
	Environment                                                  string
}

// Coverage, performance and live day-order reconciliation remain production-only.
func (route BrokerCloseRoute) valid() bool {
	return (route.Environment == "" || route.Environment == "production") &&
		route.AccountID != "" && route.BrokerID != "" && route.GatewayID != "" &&
		route.ReplyStream == "relay:prod:v1:"+route.BrokerID+":"+route.GatewayID+":reply"
}

func (route BrokerCloseRoute) snapshotEnvironment() string {
	if route.valid() {
		return "production"
	}
	if route.Environment == "test" && route.AccountID != "" && route.BrokerID == "huaxin" &&
		route.GatewayID == route.AccountID && route.ReplyStream == "relay:test:v1:huaxin:"+route.AccountID+":reply" {
		return "test"
	}
	return ""
}

type brokerObservation struct {
	counterSession                string
	asset                         trading.Asset
	positions                     []trading.Position
	capturedAt                    time.Time
	assetQueryID, positionQueryID string
}

// OpeningPricing fetches the previous trading day's marks outside the write
// transaction. Value only applies those marks; it must not perform I/O.
type OpeningPricing func(context.Context, string, []string) (OpeningValuation, error)

type OpeningValuation struct {
	TradeDate string
	Value     func(trading.Asset, []trading.Position) (trading.Asset, error)
}

func (repo *Repository) PublishSecuritiesOpen(ctx context.Context, run JobRun, routes []BrokerCloseRoute, price OpeningPricing) (JobRun, error) {
	if run.JobName != "pre_open_init" || price == nil {
		return JobRun{}, ErrInvalidLedgerInput
	}
	return repo.publishBrokerCapture(ctx, run, routes, price)
}

// PublishBrokerClose writes the verified accounts and the report together.
// An incomplete query is an account result; a storage or ownership failure
// rolls back the entire publication. Reruns must not prune an earlier capture.
func (repo *Repository) PublishBrokerClose(ctx context.Context, run JobRun, routes []BrokerCloseRoute) (JobRun, error) {
	if run.JobName != "post_close_capture" {
		return JobRun{}, ErrInvalidLedgerInput
	}
	return repo.publishBrokerCapture(ctx, run, routes, nil)
}

// CheckBrokerCapture verifies a single archive without materializing a
// snapshot. Publishing always repeats this check in its own transaction.
func (repo *Repository) CheckBrokerCapture(ctx context.Context, run JobRun, route BrokerCloseRoute, kind string) error {
	q, err := repo.queryer()
	if err != nil {
		return err
	}
	var report baselineJobReport
	raw, err := json.Marshal(run.Report)
	if err != nil || json.Unmarshal(raw, &report) != nil || len(report.Accounts) != 1 || route.snapshotEnvironment() == "" ||
		report.Accounts[0].AccountID != route.AccountID || report.AccountScope.Environment != route.snapshotEnvironment() {
		return ErrInvalidLedgerInput
	}
	_, reason, err := readBrokerObservation(ctx, q, route, run.TargetTradeDate, repo.now(), report, 0, kind)
	if err != nil {
		return err
	}
	if reason != "" {
		return ErrJobRunScopeConflict
	}
	return nil
}

func checkCaptureSlot(ctx context.Context, q *sql.Tx, account, day, kind string) error {
	kinds := []string{"broker_close", "close"}
	if kind == "open" {
		kinds = []string{"open"}
	} else if kind != "broker_close" {
		return ErrInvalidLedgerInput
	}
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM asset_snapshots WHERE account_id=$1 AND trade_date=$2::date AND snapshot_type=ANY($3::text[])
		UNION ALL
		SELECT 1 FROM position_snapshots WHERE account_id=$1 AND trade_date=$2::date AND snapshot_type=ANY($3::text[])
	)`, account, day, kinds).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrBrokerCloseConflict
	}
	return nil
}

// CheckCaptureSlot avoids new queries for an already materialized day.
// It is not a reservation: publication repeats the check inside the transaction.
func (r *ProfileReview) CheckCaptureSlot(ctx context.Context, account, day, kind, runID string) error {
	var exists bool
	if err := r.tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM job_runs WHERE run_id=$1)", runID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrBrokerCloseConflict
	}
	return checkCaptureSlot(ctx, r.tx, account, day, kind)
}

func (repo *Repository) publishBrokerCapture(ctx context.Context, run JobRun, routes []BrokerCloseRoute, price OpeningPricing) (JobRun, error) {
	kind := "broker_close"
	if price != nil {
		kind = "open"
		day, _ := run.Report["trading_day"].(map[string]any)
		if flag, provided := day["is_trading_day"]; provided && flag != true {
			return JobRun{}, ErrInvalidLedgerInput
		}
	}
	if run.ScopeDigest == "" || len(routes) == 0 ||
		run.RunID == "" || strings.TrimSpace(run.RunID) != run.RunID || run.Skipped ||
		(run.Status != "succeeded" && run.Status != "failed" && run.Status != "completed") ||
		run.Report["dry_run"] != false || run.Report["skip_refresh"] != false {
		return JobRun{}, ErrInvalidLedgerInput
	}
	for _, key := range []string{"broker_close_snapshot", "broker_close_snapshot_run_id", "open_snapshot", "open_snapshot_run_id", "settlement_snapshot", "snapshot_account_ids", "relay_job_scope"} {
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
	indices := make([]int, len(routes))
	for i, route := range routes {
		index, found := byID[route.AccountID]
		env := route.snapshotEnvironment()
		if !found || env == "" || report.AccountScope.Environment != env || (env == "test" && len(routes) != 1) {
			return JobRun{}, ErrInvalidLedgerInput
		}
		indices[i] = index
		delete(byID, route.AccountID)
	}
	db, ok := repo.exec.(*sql.DB)
	if !ok {
		return JobRun{}, errors.New("transactional broker capture store required")
	}
	observe := func(q Queryer, i int) (brokerObservation, string, error) {
		a := report.Accounts[indices[i]]
		if a.SnapshotBlocked || len(a.Errors) != 0 || !a.Freshness.OK || !a.Freshness.AssetFresh || !a.Freshness.PositionsFresh {
			return brokerObservation{}, "refresh_incomplete", nil
		}
		return readBrokerObservation(ctx, q, routes[i], run.TargetTradeDate, now, report, indices[i], kind)
	}
	var opening OpeningValuation
	if price != nil {
		// Only verified, positive positions may determine the upstream symbol
		// set. Re-read each account in the publication transaction below.
		symbols := make(map[string]struct{})
		for i := range routes {
			obs, reason, err := observe(db, i)
			if err != nil {
				return JobRun{}, err
			}
			if reason != "" {
				continue
			}
			for _, p := range obs.positions {
				symbols[p.Symbol+"."+string(p.Exchange)] = struct{}{}
			}
		}
		opening, err = price(ctx, run.TargetTradeDate, slices.Sorted(maps.Keys(symbols)))
		if err != nil {
			return JobRun{}, err
		}
		day, err := normalizeTradeDate(opening.TradeDate)
		if err != nil || day == "" || day != opening.TradeDate || day >= run.TargetTradeDate || opening.Value == nil {
			return JobRun{}, ErrInvalidLedgerInput
		}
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
	for i := range routes {
		a := report.Accounts[indices[i]]
		item := map[string]any{"account_id": a.AccountID, "asset_snapshot_written": false}
		results = append(results, item)
		obs, reason, err := observe(tx, i)
		if err != nil {
			return JobRun{}, err
		}
		if reason != "" {
			item["errors"] = []string{reason}
			continue
		}
		if err := checkCaptureSlot(ctx, tx, a.AccountID, run.TargetTradeDate, kind); err != nil {
			return JobRun{}, err
		}
		if err := writer.writeBrokerObservation(ctx, run, kind, obs, opening); err != nil {
			return JobRun{}, err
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
		run.ErrorSummary = "one or more " + kind + " accounts lack verified query evidence"
	}
	run.FinishedAt = repo.now()
	run.DurationMS = max(0, run.FinishedAt.Sub(run.StartedAt).Milliseconds())
	run.Report["snapshot_account_ids"] = published
	run.Report[kind+"_snapshot_run_id"] = run.RunID
	result := map[string]any{
		"run_id": run.RunID, "trade_date": run.TargetTradeDate, "source": run.JobName, "status": status,
		"snapshot_type": kind, "snapshot_only": price == nil, "dry_run": false, "completed_at": baselineTime(run.FinishedAt),
		"accounts": results, "asset_snapshots": len(published), "position_snapshots": total, "account_error_count": len(routes) - len(published),
	}
	if price != nil {
		result["valuation_trade_date"] = opening.TradeDate
		result["valuation_source"] = "meridian_1d_previous_close"
	}
	run.Report[kind+"_snapshot"] = map[string]any{"ok": status == "completed", "result": result}
	saved, err := writer.UpsertJobRun(ctx, run)
	if err != nil {
		return JobRun{}, err
	}
	if err := tx.Commit(); err != nil {
		return JobRun{}, err
	}
	return saved, nil
}

func (repo *Repository) writeBrokerObservation(ctx context.Context, run JobRun, kind string, obs brokerObservation, opening OpeningValuation) error {
	base := map[string]any{"trade_date": run.TargetTradeDate, "snapshot_type": kind, "source": run.JobName,
		"run_id": run.RunID, "relay_job_scope": run.ScopeDigest, "input_snapshot_type": "",
		"asset_query_message_id": obs.assetQueryID, "position_query_message_id": obs.positionQueryID}
	if obs.counterSession != "" {
		base["counter_session_id"] = obs.counterSession
	}
	asset, positions := obs.asset, obs.positions
	if kind == "open" {
		positions = slices.Clone(obs.positions)
		var err error
		asset, err = opening.Value(obs.asset, positions)
		if err != nil {
			return err
		}
		if asset.AccountID != obs.asset.AccountID || !asset.UpdatedAt.Equal(obs.asset.UpdatedAt) ||
			asset.CashTotal != obs.asset.CashTotal || asset.CashAvailable != obs.asset.CashAvailable || asset.ReverseRepoReceivable != 0 ||
			asset.NetAsset != asset.CashTotal+asset.MarketValue {
			return ErrJobRunScopeConflict
		}
		base["valuation"] = map[string]any{"source": "meridian_1d_previous_close", "trade_date": opening.TradeDate}
	}
	assetRaw := maps.Clone(base)
	assetRaw["asset"], assetRaw["broker_asset"] = asset, obs.asset
	if err := repo.UpsertAssetSnapshotForDate(ctx, asset, run.TargetTradeDate, kind, run.JobName, assetRaw, obs.capturedAt); err != nil {
		return err
	}
	for j, p := range positions {
		old := obs.positions[j]
		if kind == "open" && !validValuedPosition(old, p) {
			return ErrJobRunScopeConflict
		}
		positionRaw := maps.Clone(base)
		positionRaw["position"], positionRaw["broker_position"] = p, old
		if err := repo.UpsertPositionSnapshotWithType(ctx, p, kind, run.JobName, positionRaw, obs.capturedAt); err != nil {
			return err
		}
	}
	return nil
}

func readBrokerObservation(ctx context.Context, tx Queryer, route BrokerCloseRoute, day string, now time.Time, report baselineJobReport, index int, kind string) (brokerObservation, string, error) {
	var obs brokerObservation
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
	q := PositionBaselineQuery{Environment: route.snapshotEnvironment(), AccountID: route.AccountID, BrokerID: route.BrokerID, GatewayID: route.GatewayID, TradeDate: day}
	meta := PositionBaseline{Proof: map[string]bool{}}
	expected, asset, start, err := inspectBaselineArchive(&meta, q, now, report, positions, assets)
	if err != nil {
		return obs, "", err
	}
	if len(meta.QualityFlags) > 0 {
		return obs, meta.QualityFlags[0], nil
	}
	if asset == nil || !captureBusinessTime(kind, day, start) || meta.SourceBrokerAccountID != firstNonEmpty(route.NativeAccountID, route.AccountID) {
		return obs, "cash_source_unverified", nil
	}
	if q.Environment == "test" {
		obs.counterSession, err = verifyDayCapture(ctx, tx, route, kind, day, start, meta, assets, positions)
		if err != nil || obs.counterSession == "" {
			return brokerObservation{}, "counter_day_or_session_unverified", err
		}
	}
	obs.asset = *asset
	obs.assetQueryID, obs.positionQueryID = terms.Asset.MessageID, terms.Positions.MessageID
	for _, page := range append(positions, assets...) {
		if !obs.collect(page, kind, day, start, now) {
			return brokerObservation{}, "invalid_" + kind + "_page", nil
		}
	}
	if len(obs.positions) != len(expected) || !assets[0].observedBy(asset.UpdatedAt, obs.capturedAt) {
		return brokerObservation{}, "source_generation_mismatch", nil
	}
	if len(obs.positions) == 0 && asset.MarketValue > 0 {
		return brokerObservation{}, "empty_positions_with_market_value", nil
	}
	return obs, "", nil
}

func captureBusinessTime(kind, day string, at time.Time) bool {
	local := at.In(timeutil.Location())
	if local.Format("2006-01-02") != day {
		return false
	}
	if kind == "open" {
		return local.Hour()*60+local.Minute() < 9*60+15
	}
	return kind == "broker_close" && local.Hour() >= 15
}

// Only verified, numbered Huaxin replies have a login-bound request identity.
// Keep legacy bounds otherwise. Always order receipts on Relay's clock.
func (raw baselineRawReply) withinQueryWindow(sent, produced time.Time) bool {
	if raw.ReceivedAt.Before(sent) {
		return false
	}
	if raw.login != nil {
		sent = sent.Add(-HuaxinClockSkew)
	}
	return !produced.Before(sent)
}

func (raw baselineRawReply) observedBy(produced, cutoff time.Time) bool {
	if raw.ReceivedAt.After(cutoff) {
		return false
	}
	if raw.login != nil {
		return !produced.After(raw.ReceivedAt.Add(HuaxinClockSkew))
	}
	return !produced.After(cutoff)
}

// The legacy projection uses zero-valued fields. On new publication, require
// the actual values on the wire before interpreting a zero as a fact.
func (o *brokerObservation) collect(raw baselineRawReply, kind, day string, start, now time.Time) bool {
	var page struct {
		TradeDate  string    `json:"trade_date"`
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
		!captureBusinessTime(kind, day, raw.ReceivedAt) || !captureBusinessTime(kind, day, page.ProducedAt) ||
		!raw.withinQueryWindow(start, page.ProducedAt) || !raw.observedBy(page.ProducedAt, now) {
		return false
	}
	matchesDay := func(explicit string) bool {
		return (kind != "open" && o.counterSession == "") || explicit == "" || explicit == day || explicit == strings.ReplaceAll(day, "-", "")
	}
	if !matchesDay(page.TradeDate) {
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
		if row.Qty == nil || row.Sellable == nil || *row.Sellable > *row.Qty || !matchesDay(row.TradeDate) {
			return false
		}
		if *row.Qty == 0 {
			continue
		}
		p := row.Position
		p.Quantity, p.SellableQty = *row.Qty, *row.Sellable
		p.TradeDate, p.SnapshotType, p.UpdatedAt = day, kind, page.ProducedAt
		p.MarketValue = float64(p.Quantity) * max(0, p.LastPrice)
		o.positions = append(o.positions, p)
	}
	return true
}
