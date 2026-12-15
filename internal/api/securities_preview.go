package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/performance"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
)

func (s *Server) previewPerformance(w http.ResponseWriter, r *http.Request, repo *ledger.Repository, scope redisstream.PerformanceScope, pub *ledger.ProfilePublication) {
	ctx, q := r.Context(), r.URL.Query()
	if q.Get("expected_scope_sha256") != scope.ScopeSHA256 {
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, "performance scope changed", nil)
		return
	}
	job, group := s.snapshotGroup(scope.AccountID, q.Get("account_ids"))
	if group == nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "exact snapshot account group required", nil)
		return
	}
	day, _ := normalizeAPIDate(q.Get("trade_date"))
	inputs, err := repo.VerifyPerformanceInputs(ctx, ledger.PositionBaselineQuery{
		Environment: string(scope.Environment), AccountID: scope.AccountID, BrokerID: scope.BrokerID,
		GatewayID: scope.GatewayID, TradeDate: day, SnapshotType: "close", Group: group,
		BaselineID: q.Get("baseline_id"), Limit: 1,
	}, job.openDigest)
	if errors.Is(err, ledger.ErrPerformanceInputs) || errors.Is(err, ledger.ErrPositionBaselineChanged) ||
		errors.Is(err, ledger.ErrJobRunScopeConflict) || errors.Is(err, ledger.ErrPositionBaselineTooLarge) {
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, "performance snapshot proof incomplete or changed", nil)
		return
	}
	unavailable := func() {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "performance preview unavailable", nil)
	}
	if err != nil || s.market == nil {
		unavailable()
		return
	}
	previous, err := s.verifiedOpeningDate(ctx, day)
	if err != nil {
		unavailable()
		return
	}
	if previous != inputs.OpeningValuationDate {
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, "opening valuation date changed", nil)
		return
	}
	prices := &previewMarket{MeridianClient: s.market, bars: make(map[[2]string]map[string]any)}
	opts := performance.ConfiguredOptions(s.cfg.Performance)
	opts.Store = previewStore{Repository: repo, accountID: scope.AccountID, day: day}
	opts.Calendar, opts.Market = prices, prices
	opts.HistoricalPartialDayOrderExpiry = true
	engine, err := performance.New(opts)
	if err != nil {
		unavailable()
		return
	}
	cost, err := engine.CalculateCostLedger(ctx, scope.AccountID, day, performance.CostLedgerOptions{})
	if err != nil || prices.failed {
		unavailable()
		return
	}
	nav, err := engine.CalculateEconomicNAV(ctx, scope.AccountID, day, performance.EconomicNAVOptions{})
	if err != nil || prices.failed || ctx.Err() != nil {
		unavailable()
		return
	}
	status := "preview"
	if (cost.Status != "calculated" && cost.Status != "estimated") || cost.Inception.Status != "confirmed" ||
		cost.Summary.T0ResidualBuckets != 0 || cost.Summary.T0ComponentBuckets != 0 ||
		slices.Contains(cost.QualityFlags, "t0_residual_preview_only") || nav.Status != "provisional" {
		status = "blocked"
	}
	// The inception record can contain private broker import details.
	cost.Inception.RawPayload = nil
	cost.Inception.Description, cost.Inception.ConfirmedBy = "", ""
	digest, err := performancePreviewDigest(scope, job.digest, inputs, cost, nav)
	if err != nil {
		unavailable()
		return
	}
	if pub != nil {
		if status != "preview" || digest != q.Get("expected_preview_sha256") {
			httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, "performance preview changed or blocked", nil)
			return
		}
		saved, err := pub.Publish(ctx, inputs, digest, cost.Positions, ledger.NAVPair{NAV: nav.NAV, Reconciliation: nav.Reconciliation})
		if errors.Is(err, ledger.ErrNAVConflict) || errors.Is(err, ledger.ErrPerformanceInputs) {
			httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, "publication conflicts with current ledger; review before retrying", nil)
			return
		}
		if err != nil {
			httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "publication not confirmed; verify the ledger", nil)
			return
		}
		outcome := "created"
		if saved.Reused {
			outcome = "reused"
		}
		httpx.WriteOK(w, r, http.StatusOK, map[string]any{
			"scope": scope, "account_ids": job.ids, "trade_date": day, "inputs": inputs, "preview_sha256": digest,
			"status": saved.NAV.Status, "persisted": true, "publication": outcome, "version": saved.NAV.Version,
			"performance_nav_pk": saved.NAV.PerformanceNAVPK, "reconciliation_id": saved.Reconciliation.ReconciliationID,
			"cost_status": cost.Status, "cost_rows": len(cost.Positions),
		})
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{
		"scope": scope, "account_ids": job.ids, "trade_date": day, "inputs": inputs,
		"preview_sha256": digest,
		"status":         status, "preview_only": true, "persisted": false, "cost_ledger": cost, "economic_nav": nav,
	})
}

// Pin the verified origins and the actual proposal. Wall-clock calculation
// times and the next generated version/ID must not break an identical replay.
func performancePreviewDigest(scope redisstream.PerformanceScope, group string, inputs ledger.PerformanceInputs, cost performance.CostLedgerResult, nav performance.EconomicNAVResult) (string, error) {
	cost.CalculatedAt = time.Time{}
	cost.Positions = slices.Clone(cost.Positions)
	for i := range cost.Positions {
		cost.Positions[i].CalculatedAt = time.Time{}
	}
	nav.NAV.Version = 0
	nav.Reconciliation.ReconciliationID = ""
	raw, err := json.Marshal([]any{"securities.performance.preview.v1", scope, group, inputs, cost, nav.NAV, nav.Reconciliation})
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:]), nil
}

// Only these two position snapshots were verified. Reject the legacy engine's
// optional previous-close and next-open lookups, including on a true empty day.
// Prior-day costs, cash flows and other ledger history remain available.
type previewStore struct {
	*ledger.Repository
	accountID, day string
}

func (s previewStore) ListPositionSnapshots(ctx context.Context, q trading.PositionQuery) ([]trading.Position, error) {
	if q.AccountID != s.accountID || q.TradeDate != s.day || !q.History || (q.SnapshotType != "open" && q.SnapshotType != "close") {
		return nil, ledger.ErrPerformanceInputs
	}
	return s.Repository.ListPositionSnapshots(ctx, q)
}

// Request-local: cost and NAV can ask for the same instrument in different
// batches. Neither may fall back to chart cache or a live quote for a close.
type previewMarket struct {
	*market.MeridianClient
	bars   map[[2]string]map[string]any
	failed bool
}

func (m *previewMarket) TradingDayStatus(ctx context.Context, date string) (market.TradingDayStatus, error) {
	return m.VerifiedTradingDayStatus(ctx, date)
}

func (m *previewMarket) MarketSnapshots(context.Context, url.Values) (market.MeridianResponse, error) {
	m.failed = true
	return market.MeridianResponse{}, ledger.ErrClosePriceUnavailable
}

func (m *previewMarket) MarketBars(ctx context.Context, q url.Values) (market.MeridianResponse, error) {
	if q.Get("frequency") != "1d" {
		return m.MeridianClient.MarketBars(ctx, q)
	}
	// The legacy engine may downgrade a source error to a quality flag.
	// Reject this preview instead of returning estimates from invalid bars.
	fail := func() (market.MeridianResponse, error) {
		m.failed = true
		return market.MeridianResponse{}, ledger.ErrClosePriceUnavailable
	}
	day, err := normalizeAPIDate(q.Get("start_date"))
	if err != nil || q.Get("end_date") != q.Get("start_date") || q.Get("adjustment") != "none" {
		return fail()
	}
	ids := strings.Split(q.Get("security_ids"), ",")
	var missing []string
	for _, id := range ids {
		if m.bars[[2]string{day, id}] == nil {
			missing = append(missing, id)
		}
	}
	bars, err := verifiedDailyBars(ctx, m.MeridianClient, missing, day)
	if err != nil {
		return fail()
	}
	for id, row := range bars {
		pre, ok := floatFromAny(row["pre_close"])
		if !ok || pre <= 0 || math.IsNaN(pre) || math.IsInf(pre, 0) {
			return fail()
		}
		m.bars[[2]string{day, id}] = row
	}
	rows := make([]any, 0, len(ids))
	for _, id := range ids {
		rows = append(rows, m.bars[[2]string{day, id}])
	}
	return market.MeridianResponse{StatusCode: http.StatusOK, Payload: map[string]any{"data": rows}}, nil
}
