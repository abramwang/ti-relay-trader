package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"ti-relay-trader/internal/futures"
	"ti-relay-trader/internal/httpx"
)

type futuresTradingControl interface {
	TradingControl(context.Context, string) (futures.TradingControlState, error)
	ChangeTradingControl(context.Context, futures.TradingControlRequest) (futures.TradingControlResult, error)
}

func (s *Server) handleFuturesTradingControl(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		httpx.WriteMethodNotAllowed(w, r, "GET, POST")
		return
	}
	if !s.futuresExecutionAvailable(w, r, r.Method == http.MethodPost) {
		return
	}
	service, ok := s.futuresOrders.(futuresTradingControl)
	if !ok {
		s.writeFuturesExecutionError(w, r, futures.ErrOrderExecutionOff)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	var result any
	var err error
	if r.Method == http.MethodGet {
		q, e := url.ParseQuery(r.URL.RawQuery)
		if e != nil || len(q) != 1 || len(q["account_id"]) != 1 || q.Get("account_id") == "" {
			httpx.WriteError(w, r, 400, httpx.CodeBadRequest, "account_id required", nil)
			return
		}
		result, err = service.TradingControl(ctx, q.Get("account_id"))
	} else {
		if !validFuturesWriteRequest(r) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			httpx.WriteError(w, r, 400, httpx.CodeBadRequest, "same-origin JSON trading control request required", nil)
			return
		}
		raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		request, de := futures.DecodeTradingControlRequest(raw)
		if e != nil || de != nil {
			httpx.WriteError(w, r, 400, httpx.CodeBadRequest, "invalid trading control request", nil)
			return
		}
		result, err = service.ChangeTradingControl(ctx, request)
	}
	if errors.Is(err, futures.ErrTradingControlConflict) {
		httpx.WriteError(w, r, 409, httpx.CodeConflict, "trading control changed or request conflicts; read current state before another operation", nil)
		return
	}
	if err != nil {
		s.writeFuturesExecutionError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, 200, result)
}
