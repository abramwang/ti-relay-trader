package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

var ErrPerformanceInputs = errors.New("grouped performance snapshots not verified")

type PerformanceInputs struct {
	BaselineID            string `json:"baseline_id"`
	OpenRunID             string `json:"open_run_id"`
	OpeningValuationDate  string `json:"opening_valuation_date"`
	OpeningSnapshotSHA256 string `json:"opening_snapshot_sha256"`
	CaptureRunID          string `json:"capture_run_id"`
	CloseRunID            string `json:"close_run_id"`
}

// VerifyPerformanceInputs must share the caller's ledger snapshot with both
// calculations. The close baseline verifies the full archive before pagination.
func (repo *Repository) VerifyPerformanceInputs(ctx context.Context, query PositionBaselineQuery, openScope string) (PerformanceInputs, error) {
	if query.BaselineID == "" {
		return PerformanceInputs{}, ErrInvalidLedgerInput
	}
	return repo.inspectPerformanceInputs(ctx, query, openScope)
}

// Only the read-only plan can discover the baseline. Preview and publication
// still require the caller to provide the previously verified ID.
func (repo *Repository) inspectPerformanceInputs(ctx context.Context, query PositionBaselineQuery, openScope string) (PerformanceInputs, error) {
	var empty PerformanceInputs
	tx, ok := repo.exec.(*sql.Tx)
	if !ok || query.Group == nil || openScope == "" || query.SnapshotType != "close" {
		return empty, ErrInvalidLedgerInput
	}
	page, err := repo.GetPositionBaseline(ctx, query)
	if err != nil {
		return empty, err
	}
	b := page.Baseline
	if b.Completeness != "complete" || !b.MissingSecurityMeansZero || b.SourceRunID == "" || b.CaptureRunID == "" {
		return empty, ErrPerformanceInputs
	}
	open, err := loadBaselineSnapshot(ctx, tx, query, "open")
	if err != nil {
		return empty, err
	}
	raw := open.Raw
	if !open.Exists || !snapshotScopeMatches(open, openScope) || raw.Source != "pre_open_init" ||
		raw.CaptureRunID != "" || raw.InputSnapshotType != "" || raw.Asset == nil {
		return empty, ErrPerformanceInputs
	}
	report, err := loadBaselineJob(ctx, tx, query.TradeDate, "open_snapshot", raw.RunID, openScope)
	if err != nil {
		return empty, err
	}
	result := report.Open.Result
	if !query.published(result, open, "open") {
		return empty, ErrPerformanceInputs
	}
	index := -1
	for i, a := range report.Accounts {
		if a.AccountID != query.AccountID {
			continue
		}
		if index != -1 || a.SnapshotBlocked || len(a.Errors) != 0 || !a.Freshness.OK || !a.Freshness.AssetFresh || !a.Freshness.PositionsFresh {
			return empty, ErrPerformanceInputs
		}
		index = i
	}
	if index < 0 {
		return empty, ErrPerformanceInputs
	}
	obs, reason, err := readBrokerObservation(ctx, tx, query.Group.Route, query.TradeDate, repo.now(), report, index, "open")
	if err != nil {
		return empty, err
	}
	if reason != "" || raw.AssetQueryID != obs.assetQueryID || raw.PositionQueryID != obs.positionQueryID ||
		!open.CapturedAt.Equal(obs.capturedAt) || !open.matchesPositions(obs) || !baselineAssetFactEqual(raw.BrokerAsset, &obs.asset) ||
		raw.Asset.AccountID != obs.asset.AccountID || !raw.Asset.UpdatedAt.Equal(obs.asset.UpdatedAt) ||
		raw.Asset.CashTotal != obs.asset.CashTotal || raw.Asset.CashAvailable != obs.asset.CashAvailable {
		return empty, ErrPerformanceInputs
	}
	// The engine reads numeric columns, not just the archived quantities.
	// Compare at the ledger's storage precision, including explicit zero cash.
	var match bool
	err = tx.QueryRowContext(ctx, `
SELECT (SELECT count(*) = 2 FROM asset_snapshots
 WHERE account_id=$1 AND trade_date=$2::date AND snapshot_type IN ('open','close')
 AND raw_payload #>> '{valuation,trade_date}' = CASE WHEN snapshot_type='open' THEN $3 ELSE $2::date::text END
 AND cash_available=(raw_payload #>> '{asset,cash_available}')::numeric(20,6)
 AND cash_total=(raw_payload #>> '{asset,cash_total}')::numeric(20,6)
 AND market_value=(raw_payload #>> '{asset,market_value}')::numeric(20,6)
 AND net_asset=(raw_payload #>> '{asset,net_asset}')::numeric(20,6)
 AND reverse_repo_receivable=(raw_payload #>> '{asset,reverse_repo_receivable}')::numeric(20,6))
 AND NOT EXISTS (SELECT 1 FROM position_snapshots
 WHERE account_id=$1 AND trade_date=$2::date AND snapshot_type IN ('open','close')
 AND (avg_cost IS DISTINCT FROM (raw_payload #>> '{position,avg_cost}')::numeric(20,6)
 OR last_price IS DISTINCT FROM (raw_payload #>> '{position,last_price}')::numeric(20,6)
 OR market_value IS DISTINCT FROM (raw_payload #>> '{position,market_value}')::numeric(20,6)))`,
		query.AccountID, query.TradeDate, result.ValuationTradeDate).Scan(&match)
	if err != nil {
		return empty, err
	}
	if !match {
		return empty, ErrPerformanceInputs
	}
	// The close baseline already pins the published close and capture. Include
	// the verified opening facts, not just an operator-supplied run name.
	openFacts, err := json.Marshal(open)
	if err != nil {
		return empty, err
	}
	return PerformanceInputs{BaselineID: b.BaselineID, OpenRunID: raw.RunID, OpeningValuationDate: result.ValuationTradeDate,
		OpeningSnapshotSHA256: baselineHash(openFacts),
		CaptureRunID:          b.CaptureRunID, CloseRunID: b.SourceRunID}, nil
}
