package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
)

// Legacy requests use the configured services. Profile reads use a single
// read-only ledger snapshot for both close snapshots and NAV overlays.
type performanceHistory struct {
	settles SettlementStore
	nav     interface {
		ListPerformanceNAVs(context.Context, string, string, string) ([]ledger.PerformanceNAV, error)
		ListNAVReconciliations(context.Context, string, string, string) ([]ledger.NAVReconciliation, error)
	}
	scope *redisstream.PerformanceScope
}

func (s *Server) history() performanceHistory {
	return performanceHistory{settles: s.settles, nav: s.perf}
}

func (h performanceHistory) write(w http.ResponseWriter, r *http.Request, data map[string]any) {
	if h.scope != nil {
		data["scope"] = h.scope
	}
	httpx.WriteOK(w, r, http.StatusOK, data)
}

func validPerformanceFilters(kind string, q url.Values) bool {
	if kind == "scope" {
		return len(q) == 0
	}
	for _, v := range q {
		if len(v) != 1 || strings.TrimSpace(v[0]) == "" {
			return false
		}
	}
	// Require either one explicit day or a complete interval. No relative
	// defaults, benchmark lookups or account overrides in the grouped API.
	day := len(q) == 1 && q.Has("trade_date")
	interval := kind != "daily" && len(q) == 2 && q.Has("date_from") && q.Has("date_to")
	_, _, err := dateRangeFromQuery(q)
	return (day || interval) && err == nil
}

func (s *Server) handleProfilePerformance(w http.ResponseWriter, r *http.Request, id, kind string) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.cfg.ProfileJobAccount(id, true); !ok {
		httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeForbidden, "account not enabled for production performance", nil)
		return
	}
	if !validPerformanceFilters(kind, r.URL.Query()) {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid performance filters", nil)
		return
	}
	repo, _ := s.settles.(*ledger.Repository)
	read, err := redisstream.BeginPerformanceRead(r.Context(), s.cfg, repo, id)
	if err != nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "performance ledger binding not verified", nil)
		return
	}
	defer read.Close()
	h := performanceHistory{settles: read.Store, nav: read.Store, scope: &read.Scope}
	switch kind {
	case "scope":
		h.write(w, r, map[string]any{})
	case "daily":
		s.handleDailyPerformance(w, r, id, h)
	case "series":
		s.handlePerformanceSeries(w, r, id, h)
	case "economic-nav":
		s.handleListPerformanceNAVs(w, r, id, h)
	case "nav-reconciliations":
		s.handleListNAVReconciliations(w, r, id, h)
	}
}
