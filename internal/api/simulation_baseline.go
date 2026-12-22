package api

import (
	"context"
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
	fixed *accountbaseline.SimulationWindow
}

func (s *Server) simulationWindow(ctx context.Context, id string) (*accountbaseline.SimulationWindow, error) {
	src, err := s.simulationBaseline.read(ctx)
	if err != nil {
		return nil, err
	}
	if src.TradeDate != timeutil.InBusinessLocation(time.Now()).Format(time.DateOnly) {
		return nil, ledger.ErrCurrentBaselineScope
	}
	_, group := s.snapshotGroup(id, id)
	if group == nil {
		return nil, ledger.ErrCurrentBaselineScope
	}
	page, err := s.settles.(positionBaselineStore).GetPositionBaseline(ctx, ledger.PositionBaselineQuery{
		Group: group, Environment: "test", AccountID: id, BrokerID: "huaxin", GatewayID: id, TradeDate: src.TradeDate, SnapshotType: "open", Limit: 1,
	})
	if err != nil {
		return nil, err
	}
	b := page.Baseline
	if b.Completeness != "complete" || !b.MissingSecurityMeansZero || b.Environment != "test" || b.AccountID != id ||
		b.SnapshotType != "open" || b.TradeDate != src.TradeDate || b.GatewayID != id || b.BrokerID != "huaxin" || src.DayFacts == nil || b.TotalRows != len(src.DayFacts.Opening) {
		return nil, ledger.ErrCurrentBaselineUnavailable
	}
	return accountbaseline.BuildSimulationWindow(src, id, b.BaselineID, time.Now())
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
	reader.mu.Lock()
	defer reader.mu.Unlock()
	if r.Context().Err() != nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "simulation baseline read timed out", nil)
		return
	}
	if key == "current" {
		latest, err := s.simulationWindow(r.Context(), account)
		if err != nil {
			httpx.WriteError(w, r, http.StatusConflict, "ACCOUNT_BASELINE_UNAVAILABLE", "no fresh reconciled simulation query group", nil)
			return
		}
		if !reader.fixed.Matches(latest) {
			reader.fixed = latest
		}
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
			latest, err := s.simulationWindow(r.Context(), account)
			if err != nil {
				v.Reasons = append(v.Reasons, "live_sources_unverified")
			} else {
				v.CurrentLedgerRevision = latest.Manifest.LedgerRevision
				v.RevisionEvidence = latest.Manifest.RevisionEvidence
				if fixed.Matches(latest) {
					v.Status = "current"
				} else {
					v.Status = "invalidated"
					v.Reasons = append(v.Reasons, "simulation_source_changed")
				}
			}
		}
		v.CheckedAt = time.Now().UTC()
		if !v.CheckedAt.Before(*m.ValidUntil) {
			v.Status = "expired"
			v.Reasons = []string{"collection_expired"}
		}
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
