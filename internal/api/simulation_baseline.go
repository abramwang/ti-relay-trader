package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"ti-relay-trader/internal/accountbaseline"
	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
)

// Keep only one immutable short-lived view per explicit TEST reader. A fixed
// ID cannot select new pages after replacement, expiration or portal restart.
type simulationReader struct {
	mu    sync.Mutex
	read  func(context.Context) (redisstream.TestBaselineSources, error)
	carry *accountbaseline.SimulationCarry
	fixed *accountbaseline.DayWindow
}

func baselineReason(err error) string {
	var block accountbaseline.DayWindowBlock
	switch {
	case errors.As(err, &block):
		return string(block)
	case errors.Is(err, ledger.ErrDayQueryGroupMissing):
		return "four_queries_required"
	case errors.Is(err, ledger.ErrCurrentBaselineLimit):
		return "collection_limit_exceeded"
	case errors.Is(err, ledger.ErrLedgerCaptureBinding):
		return "source_binding_unverified"
	default:
		return "live_sources_unverified"
	}
}

// A failed intake leaves the login day blank. Do not diagnose that as
// yesterday's holdings or as missing broker pages.
func intakeBlock(src redisstream.TestBaselineSources) accountbaseline.DayWindowBlock {
	for _, problem := range src.Problems {
		switch problem {
		case "gateway_not_query_ready", "snapshot_day_or_account_unverified", "heartbeat_context_unverified",
			"hb_not_caught_up", "hb_head_unverified", "hb_checkpoint_unverified",
			"reply_not_caught_up", "reply_head_unverified", "reply_checkpoint_unverified":
			return accountbaseline.DayWindowBlock(problem)
		}
	}
	return "snapshot_day_or_account_unverified"
}

func queryBlock(src redisstream.TestBaselineSources) accountbaseline.DayWindowBlock {
	if src.Sample == nil || len(src.Sample.Queries) != 4 {
		return "four_queries_required"
	}
	for _, q := range src.Sample.Queries {
		if q.Problem == "" {
			continue
		}
		switch q.Problem {
		case "sample_request_day_mismatch", "sample_reply_context_conflict", "sample_reply_context_unverified":
			return "query_context_unverified"
		}
		switch q.Resource {
		case "orders", "fills", "asset", "positions":
			return accountbaseline.DayWindowBlock(q.Resource + "_query_unverified")
		default:
			return "query_sequence_unverified"
		}
	}
	if src.Sample.Window == nil {
		return "query_sequence_unverified"
	}
	if src.DayFacts == nil {
		return "day_evidence_unverified"
	}
	return ""
}

type baselineTiming struct {
	wait, source, opening, build, compare time.Duration
	reused                                bool
	result                                string
}

func (s *Server) simulationWindow(ctx context.Context, id string) (*accountbaseline.DayWindow, error) {
	return s.timedSimulationWindow(ctx, id, &baselineTiming{})
}

func (s *Server) timedSimulationWindow(ctx context.Context, id string, t *baselineTiming) (*accountbaseline.DayWindow, error) {
	start := time.Now()
	src, err := s.simulationBaseline.read(ctx)
	t.source, t.reused = time.Since(start), src.ReusedHistory
	if err != nil {
		return nil, err
	}
	if src.TradeDate != timeutil.InBusinessLocation(time.Now()).Format(time.DateOnly) {
		return nil, intakeBlock(src)
	}
	if reason := queryBlock(src); reason != "" {
		return nil, reason
	}
	_, group := s.snapshotGroup(id, id)
	if group == nil {
		return nil, accountbaseline.DayWindowBlock("opening_scope_unverified")
	}
	start = time.Now()
	page, err := s.settles.(positionBaselineStore).GetPositionBaseline(ctx, ledger.PositionBaselineQuery{
		Group: group, Environment: "test", AccountID: id, BrokerID: "huaxin", GatewayID: id, TradeDate: src.TradeDate, SnapshotType: "open", Limit: 1,
	})
	t.opening = time.Since(start)
	if err != nil {
		return nil, accountbaseline.DayWindowBlock("opening_read_failed")
	}
	b := page.Baseline
	if b.Completeness != "complete" || !b.MissingSecurityMeansZero || b.Environment != "test" || b.AccountID != id ||
		b.SnapshotType != "open" || b.TradeDate != src.TradeDate || b.GatewayID != id || b.BrokerID != "huaxin" || b.BaselineID == "" || b.TotalRows != len(src.DayFacts.Opening) {
		return nil, accountbaseline.DayWindowBlock("opening_baseline_unverified")
	}
	start = time.Now()
	window, err := accountbaseline.BuildSimulationWindow(src, id, b.BaselineID, start, s.simulationBaseline.carry)
	t.build = time.Since(start)
	return window, err
}

func (s *Server) handleSimulationBaseline(w http.ResponseWriter, r *http.Request) {
	reader := s.simulationBaseline
	if reader == nil || !s.readOnlyProfile || r.URL.EscapedPath() != r.URL.Path {
		httpx.WriteNotFound(w, r)
		return
	}
	account, key, kind := r.PathValue("account"), r.PathValue("baseline"), r.PathValue("resource")
	q := r.URL.Query()
	bad := func() {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid baseline query", nil)
	}
	if key == "current" {
		if kind != "" || len(q) != 1 || len(q["trade_date"]) != 1 || q.Get("trade_date") != timeutil.InBusinessLocation(time.Now()).Format("20060102") {
			bad()
			return
		}
	} else if kind == "" || kind == "validity" {
		if len(q) != 0 {
			bad()
			return
		}
	} else {
		if kind != "positions" && kind != "orders" && kind != "fills" {
			httpx.WriteNotFound(w, r)
			return
		}
		for k, v := range q {
			if len(v) != 1 || k != "cursor" && k != "limit" {
				bad()
				return
			}
		}
	}
	start := time.Now()
	t := baselineTiming{result: "unavailable"}
	if s.logger != nil && (key == "current" || kind == "validity") {
		op := "current"
		if kind == "validity" {
			op = kind
		}
		defer func() {
			s.logger.InfoContext(r.Context(), "simulation_baseline_timing", "request_id", httpx.RequestID(r),
				"operation", op, "result", t.result, "reused_history", t.reused,
				"lock_us", t.wait.Microseconds(), "source_us", t.source.Microseconds(), "opening_us", t.opening.Microseconds(),
				"build_us", t.build.Microseconds(), "compare_us", t.compare.Microseconds(), "total_us", time.Since(start).Microseconds())
		}()
	}
	reader.mu.Lock()
	t.wait = time.Since(start)
	defer reader.mu.Unlock()
	if r.Context().Err() != nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "simulation baseline read timed out", nil)
		return
	}
	if key == "current" {
		latest, err := s.timedSimulationWindow(r.Context(), account, &t)
		if err != nil {
			httpx.WriteError(w, r, http.StatusConflict, "ACCOUNT_BASELINE_UNAVAILABLE", "no fresh reconciled account query group",
				map[string]any{"reasons": []string{baselineReason(err)}})
			return
		}
		check := time.Now()
		if !reader.fixed.Matches(latest) {
			reader.fixed = latest
		}
		if s.accountSubmitEnabled(account) {
			s.singleTrades.Window.Store(reader.fixed)
		}
		t.compare, t.result = time.Since(check), "current"
		httpx.WriteOK(w, r, http.StatusOK, reader.fixed.Manifest)
		return
	}
	fixed := reader.fixed
	if fixed == nil || key != fixed.Manifest.BaselineID || account != fixed.Manifest.Scope.AccountID {
		httpx.WriteNotFound(w, r)
		return
	}
	m := fixed.Manifest
	if kind == "validity" {
		v := ledger.CurrentBaselineValidity{BaselineID: key, Status: "unverifiable", Reasons: []string{}, ValidUntil: m.ValidUntil}
		if time.Now().Before(*m.ValidUntil) {
			latest, err := s.timedSimulationWindow(r.Context(), account, &t)
			if err != nil {
				v.Reasons = append(v.Reasons, baselineReason(err))
			} else {
				v.CurrentLedgerRevision = latest.Manifest.LedgerRevision
				v.RevisionEvidence = latest.Manifest.RevisionEvidence
				check := time.Now()
				if fixed.Matches(latest) {
					v.Status = "current"
				} else {
					v.Status = "invalidated"
					v.Reasons = append(v.Reasons, "simulation_source_changed")
				}
				t.compare = time.Since(check)
			}
		}
		v.CheckedAt = time.Now().UTC()
		if !v.CheckedAt.Before(*m.ValidUntil) {
			v.Status = "expired"
			v.Reasons = []string{"collection_expired"}
		}
		t.result = v.Status
		httpx.WriteOK(w, r, http.StatusOK, v)
		return
	}
	if kind == "" {
		httpx.WriteOK(w, r, http.StatusOK, m)
		return
	}
	limit := 500
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || strconv.Itoa(n) != q.Get("limit") {
			bad()
			return
		}
		limit = n
	}
	if strings.TrimSpace(q.Get("cursor")) != q.Get("cursor") {
		bad()
		return
	}
	page, err := fixed.Page(kind, q.Get("cursor"), limit)
	if err != nil {
		bad()
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, page)
}
