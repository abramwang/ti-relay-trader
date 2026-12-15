package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
)

// This endpoint is deliberately independent of status, pricing, preview and
// publication. Even the snapshot reports come from the verified ledger view.
func performancePlan(w http.ResponseWriter, r *http.Request, accounts map[string]*Server) {
	w.Header().Set("Cache-Control", "no-store")
	bad := func() {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "explicit snapshot group, performance accounts, run IDs, date and ledger fingerprints required", nil)
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	keys := []string{"trade_date", "snapshot_account_ids", "account_ids", "open_run_id", "capture_run_id", "close_run_id", "expected_scope_sha256"}
	if err != nil || r.ContentLength != 0 || len(q) != len(keys) {
		bad()
		return
	}
	for _, k := range keys {
		if len(q[k]) != 1 || q.Get(k) == "" || strings.TrimSpace(q.Get(k)) != q.Get(k) {
			bad()
			return
		}
	}
	day, err := normalizeAPIDate(q.Get("trade_date"))
	targets, ok := resolveSecuritiesJob(accounts, "performance_daily", q.Get("account_ids"))
	original, groupOK := resolveSecuritiesJob(accounts, "post_close_settlement", q.Get("snapshot_account_ids"))
	expected := strings.Split(q.Get("expected_scope_sha256"), ",")
	if err != nil || !ok || !groupOK || original.server != targets.server ||
		len(expected) != len(targets.ids) || q.Get("account_ids") != strings.Join(targets.ids, ",") {
		bad()
		return
	}
	for i, id := range targets.ids {
		if !slices.Contains(original.ids, id) || !validPerformanceDigest(expected[i]) {
			bad()
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	repo, _ := targets.server.settles.(*ledger.Repository)
	view, store, scopes, err := redisstream.BeginPerformanceGroupRead(ctx, targets.server.cfg, repo, targets.ids)
	if err != nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "performance ledger binding not verified", nil)
		return
	}
	defer view.Close()
	conflict := func() {
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeConflict, "performance ledger or snapshot group does not match", nil)
	}
	for i, scope := range scopes {
		if scope.ScopeSHA256 != expected[i] {
			conflict()
			return
		}
	}
	input := ledger.PerformancePlanQuery{
		TradeDate: day, OpenRunID: q.Get("open_run_id"), CaptureRunID: q.Get("capture_run_id"), CloseRunID: q.Get("close_run_id"),
		OpenScope: original.openDigest, CaptureScope: original.captureDigest, CloseScope: original.digest,
		SnapshotIDs: original.ids, Targets: targets.routes(),
	}
	plan, err := store.InspectPerformancePlan(ctx, input)
	if errors.Is(err, ledger.ErrJobRunScopeConflict) {
		conflict()
		return
	}
	if err != nil {
		writeJobLedgerError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{
		"scope": targets.scope(), "account_scopes": scopes, "snapshot_account_ids": original.ids,
		"trade_date": day, "open_run_id": input.OpenRunID, "capture_run_id": input.CaptureRunID, "close_run_id": input.CloseRunID,
		"read_only": true, "execution_enabled": false, "plan": plan,
	})
}
