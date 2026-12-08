package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/futures"
	"ti-relay-trader/internal/httpx"
)

type futuresLogReader interface {
	Logs(context.Context, string, futures.TerminalLogOptions) (futures.TerminalLogPage, error)
}

func (s *Server) handleFuturesLogs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	reader, ok := s.futuresTerminal.(futuresLogReader)
	if !ok || s.cfg.Service.Environment != config.EnvironmentTest {
		httpx.WriteError(w, r, 503, httpx.CodeUnavailable, "TEST futures logs unavailable", nil)
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	valid := err == nil && len(q["account_id"]) == 1 && q.Get("account_id") != ""
	o := futures.TerminalLogOptions{Kind: "trade", Limit: 50}
	for key, values := range q {
		if len(values) != 1 || values[0] == "" {
			valid = false
			continue
		}
		switch key {
		case "account_id":
		case "kind":
			o.Kind = values[0]
		case "date":
			o.Date = values[0]
		case "category":
			o.Category = values[0]
		case "search":
			o.Search = values[0]
		case "cursor":
			o.Cursor = values[0]
		case "limit":
			n, e := strconv.Atoi(values[0])
			if e != nil || strconv.Itoa(n) != values[0] {
				valid = false
			}
			o.Limit = n
		default:
			valid = false
		}
	}
	if !valid || o.Validate() != nil {
		httpx.WriteError(w, r, 400, httpx.CodeBadRequest, "invalid TEST log filters", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	page, err := reader.Logs(ctx, q.Get("account_id"), o)
	if err != nil {
		switch {
		case errors.Is(err, futures.ErrTerminalLogRequest):
			httpx.WriteError(w, r, 400, httpx.CodeBadRequest, "invalid TEST log cursor or filters", nil)
		case errors.Is(err, futures.ErrOrderRequestMissing):
			httpx.WriteError(w, r, 404, httpx.CodeNotFound, "configured futures account not found", nil)
		default:
			httpx.WriteError(w, r, 503, httpx.CodeUnavailable, "TEST log evidence unavailable; not an empty result", nil)
		}
		return
	}
	httpx.WriteOK(w, r, 200, page)
}
