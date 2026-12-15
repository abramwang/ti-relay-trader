package api

import (
	"context"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
)

const publishPerformancePath = "POST /v1/accounts/{account}/performance/publish"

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

func validPerformanceDigest(v string) bool {
	if len(v) != 64 {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil && v == strings.ToLower(v)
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
	if kind == "preview" || kind == "publish" {
		_, err := normalizeAPIDate(q.Get("trade_date"))
		baseline, ok := strings.CutPrefix(q.Get("baseline_id"), "pb-")
		expected := 4
		if kind == "publish" {
			if !validPerformanceDigest(q.Get("expected_preview_sha256")) {
				return false
			}
			expected++
		}
		return len(q) == expected && q.Has("account_ids") && err == nil &&
			ok && validPerformanceDigest(baseline) && validPerformanceDigest(q.Get("expected_scope_sha256"))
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
	if kind == "preview" || kind == "publish" {
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		defer cancel()
		r = r.WithContext(ctx)
	}
	repo, _ := s.settles.(*ledger.Repository)
	if kind == "publish" {
		if !s.cfg.Performance.ProfilePublishEnabled {
			httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeForbidden, "grouped performance publication disabled", nil)
			return
		}
		pub, scope, err := redisstream.BeginPerformancePublication(r.Context(), s.cfg, repo, id)
		if err != nil {
			httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "performance ledger binding not verified", nil)
			return
		}
		defer pub.Close()
		s.previewPerformance(w, r, pub.Store(), scope, pub)
		return
	}
	read, err := redisstream.BeginPerformanceRead(r.Context(), s.cfg, repo, id)
	if err != nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "performance ledger binding not verified", nil)
		return
	}
	defer read.Close()
	h := performanceHistory{settles: read.Store, nav: read.Store, scope: &read.Scope}
	switch kind {
	case "preview":
		s.previewPerformance(w, r, read.Store, read.Scope, nil)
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
