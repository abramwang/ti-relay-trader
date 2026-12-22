package ledger

import (
	"context"
	"slices"
	"time"
)

// Unlike close, open captures and values the account in a single run. Its
// quantities must be provable even on the first day of an account's history.
func readOpeningBaseline(ctx context.Context, db Queryer, query PositionBaselineQuery) (PositionBaselinePage, error) {
	var scope, stream string
	if g := query.Group; g != nil {
		scope, stream = g.OpenScope, g.Route.ReplyStream
	} else if query.Environment != "production" {
		return PositionBaselinePage{}, ErrInvalidLedgerInput
	}
	snapshot, err := loadBaselineSnapshot(ctx, db, query, "open")
	if err != nil {
		return PositionBaselinePage{}, err
	}
	if !snapshotScopeMatches(snapshot, scope) {
		return PositionBaselinePage{}, ErrJobRunScopeConflict
	}
	job, err := loadBaselineJob(ctx, db, query.TradeDate, "open_snapshot", snapshot.Raw.RunID, scope)
	if err != nil {
		return PositionBaselinePage{}, err
	}
	positions, assets, err := loadBaselineArchives(ctx, db, query.AccountID, job, stream)
	if err != nil {
		return PositionBaselinePage{}, err
	}
	page, err := assembleOpeningBaseline(ctx, db, query, snapshot, job, positions, assets)
	if err != nil {
		return PositionBaselinePage{}, err
	}
	return paginatePositionBaseline(page, query)
}

func (query PositionBaselineQuery) openingPublished(snapshot baselineSnapshot, job baselineJobReport) bool {
	r := job.Open.Result
	if !snapshot.Exists || !query.published(r, snapshot, "open") || !slices.Contains(job.Published, query.AccountID) ||
		r.TradeDate != query.TradeDate || r.Source != "pre_open_init" || snapshot.Raw.Source != r.Source ||
		r.InputSnapshotType != "" || snapshot.Raw.InputSnapshotType != "" || snapshot.Raw.CaptureRunID != "" ||
		(r.DryRun != nil && *r.DryRun) || (r.SnapshotOnly != nil && *r.SnapshotOnly) ||
		(r.Status != "completed" && r.Status != "failed") {
		return false
	}
	// A multi-account run may have failed for another account. Only the
	// selected account's unique refresh and publication are authoritative.
	refreshed, published := 0, 0
	for _, a := range job.Accounts {
		if a.AccountID == query.AccountID {
			if a.SnapshotBlocked || len(a.Errors) > 0 {
				return false
			}
			refreshed++
		}
	}
	for _, a := range r.Accounts {
		if a.AccountID == query.AccountID {
			published++
		}
	}
	return refreshed == 1 && published == 1
}

func assembleOpeningBaseline(ctx context.Context, db Queryer, query PositionBaselineQuery, snapshot baselineSnapshot, job baselineJobReport, positions, assets []baselineRawReply) (PositionBaselinePage, error) {
	raw := snapshot.Raw
	meta := PositionBaseline{
		SchemaVersion: "position_baseline.v1", DigestFormat: "position_baseline_rows.v1", MaxRows: PositionBaselineMaxRows,
		Environment: query.Environment, AccountID: query.AccountID, BrokerID: query.BrokerID, GatewayID: query.GatewayID,
		TradeDate: query.TradeDate, SnapshotType: "open", SourceRunID: raw.RunID, CaptureRunID: raw.RunID,
		BusinessAsOf: baselineTime(snapshot.CapturedAt), GeneratedAt: job.Open.Result.CompletedAt,
		Completeness: "partial", Proof: map[string]bool{}, QualityFlags: []string{},
	}
	prove := func(key, reason string, ok bool) {
		meta.Proof[key] = ok
		if !ok {
			meta.QualityFlags = append(meta.QualityFlags, reason)
		}
	}
	if !snapshot.Exists && len(snapshot.Rows) == 0 {
		meta.Completeness = "unavailable"
	}
	prove("open_snapshot_published", "open_publication_unproven", query.openingPublished(snapshot, job))
	expected, cash, start, err := inspectBaselineArchive(&meta, query, snapshot.CapturedAt, job, positions, assets)
	if err != nil {
		return PositionBaselinePage{}, err
	}

	// Check the original fields, including explicit zero quantities. A missing
	// sellable field or a late intraday observation is not opening evidence.
	var obs brokerObservation
	window := func(at time.Time) bool { return captureBusinessTime("open", query.TradeDate, at) }
	valid := window(start) && window(snapshot.CapturedAt)
	for _, pages := range [][]baselineRawReply{assets, positions} {
		for _, page := range pages {
			if !obs.collect(page, "open", query.TradeDate, start, snapshot.CapturedAt) {
				valid = false
			}
		}
	}
	prove("opening_window_verified", "opening_observation_unverified", valid && len(obs.positions) == len(expected))
	linked := meta.Proof["asset_archive_closed"] && baselineAssetFactEqual(raw.BrokerAsset, cash) &&
		raw.Asset != nil && raw.Asset.AccountID == query.AccountID && raw.Asset.UpdatedAt.Equal(cash.UpdatedAt) &&
		raw.Asset.CashTotal == cash.CashTotal && raw.Asset.CashAvailable == cash.CashAvailable
	if linked {
		meta.CashObservedAt = baselineTime(cash.UpdatedAt)
	}
	prove("cash_observation_time_linked", "opening_cash_unverified", linked)
	if len(expected) == 0 && cash != nil && cash.MarketValue > 0 {
		meta.QualityFlags = append(meta.QualityFlags, "empty_positions_with_market_value")
	}
	sameRun := linked && meta.AssetQueryMessageID != meta.PositionQueryMessageID && meta.SourceBrokerAccountID != ""
	if g := query.Group; g != nil {
		sameRun = sameRun && raw.AssetQueryID == meta.AssetQueryMessageID && raw.PositionQueryID == meta.PositionQueryMessageID &&
			meta.SourceBrokerAccountID == firstNonEmpty(g.Route.NativeAccountID, query.AccountID) && snapshot.CapturedAt.Equal(obs.capturedAt)
		if query.Environment == "test" {
			session, err := verifyDayCapture(ctx, db, g.Route, "open", query.TradeDate, start, meta, assets, positions)
			if err != nil {
				return PositionBaselinePage{}, err
			}
			prove("counter_session_linked", "counter_day_or_session_unverified", session != "" && session == raw.CounterSession &&
				job.AccountScope.Environment == "test" && len(job.Selected) == 1 && job.Selected[0] == query.AccountID)
			meta.CounterSessionID = session
		}
	}
	prove("source_generation_verified", "snapshot_source_generation_mismatch", sameRun)
	return finishPositionBaseline(meta, snapshot, expected), nil
}
