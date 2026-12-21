package api

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
)

var securitiesRefreshKinds = []string{"asset", "positions", "orders", "fills", "fees"}

// The portal binds this narrower capability instead of giving a ledger reader
// a trading service or access to another account's publisher.
type SecuritiesRefresh struct {
	Account string
	Allow   func(*http.Request) bool
	Query   func(context.Context, string, orderflow.RefreshOptions) redisstream.TestQueryReport
}

func (f *SecuritiesRefresh) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	kind, suffix, _ := strings.Cut(r.PathValue("rest"), "/")
	if !slices.Contains(securitiesRefreshKinds, kind) || suffix != "refresh" ||
		r.URL.EscapedPath() != "/v1/accounts/"+f.Account+"/"+kind+"/refresh" {
		httpx.WriteNotFound(w, r)
		return
	}
	if !f.Allow(r) {
		httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeForbidden, "account refresh origin denied", nil)
		return
	}
	id, ok := requestAccountID(w, r)
	q := r.URL.Query()
	headers := r.Header.Values("X-Request-ID")
	if !ok || id != f.Account || (len(q) != 0 && (len(q) != 1 || len(q["trade_date"]) != 1 || strings.TrimSpace(q.Get("trade_date")) == "")) ||
		len(headers) > 1 || (len(headers) == 1 && headers[0] == "") {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid account refresh scope", nil)
		return
	}
	opts, err := refreshOptionsFromRequest(r)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid refresh query", nil)
		return
	}
	report := f.Query(r.Context(), kind, opts)
	if receipt := report.Receipt; receipt != nil && report.Account == id && report.RequestID == opts.RequestID &&
		(report.State == "archived" || report.State == "published") {
		result := orderflow.NewRefreshQueryResult(id, receipt.Command, receipt.Published)
		result.Replayed = report.State == "archived"
		httpx.WriteOK(w, r, http.StatusAccepted, result)
		return
	}
	switch report.Problem {
	case "invalid_refresh_request_id", "invalid_refresh_trade_date":
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, report.Problem, nil)
	case "command_identity_conflict":
		httpx.WriteError(w, r, http.StatusConflict, httpx.CodeIdempotencyConflict, report.Problem, nil)
	default:
		// Never turn an uncertain EXEC/commit into a retry recommendation.
		details := map[string]string{"state": report.State, "reason": report.Problem}
		if report.State == "unknown" {
			details["message_id"] = report.MessageID
			details["stream_id"] = report.CommandID
		}
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "account refresh not confirmed", details)
	}
}
