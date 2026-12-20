package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/futures"
	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/traffic"
)

func (s *Server) futuresExecutionAvailable(w http.ResponseWriter, r *http.Request, write bool) bool {
	w.Header().Set("Cache-Control", "no-store")
	if s.cfg.Service.Environment != config.EnvironmentTest || (write && !s.cfg.FuturesTerminal.ExecutionEnabled) || s.futuresOrders == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "futures TEST execution service is not enabled", nil)
		return false
	}
	return true
}

func (s *Server) handleFuturesOrderSubmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	if !s.futuresExecutionAvailable(w, r, true) {
		return
	}
	if !validFuturesWriteRequest(r) {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "JSON order intention required; cross-origin writes are not allowed", nil)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	request, decodeErr := futures.DecodeOrderExecutionRequest(raw)
	if err != nil || decodeErr != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid futures order intention", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	result, err := s.futuresOrders.Submit(ctx, request)
	if err == nil && result.RequestClosed {
		httpx.WriteOK(w, r, http.StatusOK, result)
		return
	}
	if result.Publication.CommandID > 0 {
		// HTTP 202 acknowledges durable registration only. In particular an
		// unknown publication is returned with its identity, not hidden by 500.
		httpx.WriteOK(w, r, http.StatusAccepted, result)
		return
	}
	s.writeFuturesExecutionError(w, r, err)
}

func validFuturesWriteRequest(r *http.Request) bool {
	typ, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	origin, originErr := url.Parse(r.Header.Get("Origin"))
	return mediaErr == nil && typ == "application/json" && r.URL.RawQuery == "" && (r.Header.Get("Origin") == "" || (originErr == nil && origin.Host == r.Host && (origin.Scheme == "http" || origin.Scheme == "https")))
}

func (s *Server) handleFuturesOrderReconcile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpx.WriteMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	if !s.futuresExecutionAvailable(w, r, false) {
		return
	}
	service, ok := s.futuresOrders.(interface {
		ReconcileOrder(context.Context, futures.OrderExecutionRequest) (futures.OrderExecutionResult, error)
	})
	if !ok {
		s.writeFuturesExecutionError(w, r, futures.ErrOrderExecutionOff)
		return
	}
	if !validFuturesWriteRequest(r) {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "same-origin JSON order intention required", nil)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	request, decodeErr := futures.DecodeOrderExecutionRequest(raw)
	if err != nil || decodeErr != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid futures order intention", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	result, err := service.ReconcileOrder(ctx, request)
	if err != nil {
		s.writeFuturesExecutionError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, result)
}

func (s *Server) handleFuturesOrderCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if !s.futuresExecutionAvailable(w, r, false) {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q) != 2 || len(q["account_id"]) != 1 || len(q["idempotency_key"]) != 1 || q.Get("account_id") == "" || q.Get("idempotency_key") == "" {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "account_id and idempotency_key are required", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	result, err := s.futuresOrders.Lookup(ctx, q.Get("account_id"), q.Get("idempotency_key"))
	if err != nil {
		s.writeFuturesExecutionError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, result)
}

func (s *Server) writeFuturesExecutionError(w http.ResponseWriter, r *http.Request, err error) {
	status, code, message := http.StatusServiceUnavailable, httpx.CodeUnavailable, "futures execution unavailable; query the same request key before taking further action"
	var details any
	var tickError *futures.OrderPriceTickError
	switch {
	case errors.Is(err, traffic.ErrBlocked), errors.Is(err, traffic.ErrUnavailable):
		status, code, message = http.StatusConflict, httpx.CodeConflict, err.Error()
		details = map[string]any{"reason": "traffic_blocked", "command_published": false}
	case errors.Is(err, futures.ErrTradingPaused):
		status, code, message = http.StatusConflict, httpx.CodeConflict, "TEST new order submissions are paused; no new command was registered or published"
		details = map[string]any{"reason": "trading_paused", "command_published": false}
	case errors.Is(err, futures.ErrTradingControlUnavailable):
		message = "TEST trading control unavailable; new order submission blocked"
	case errors.As(err, &tickError):
		status, code = http.StatusBadRequest, httpx.CodeBadRequest
		message = fmt.Sprintf("order rejected: price %s is not a multiple of price tick %s; no command published", tickError.Price, tickError.Tick)
		details = map[string]any{"reason": "price_off_tick", "price": tickError.Price, "price_tick": tickError.Tick, "command_published": false}
	case errors.Is(err, futures.ErrCommandBacklog):
		message = "futures command response backlog is full; no new command was registered or published"
	case errors.Is(err, futures.ErrCloseBaselineMissing):
		message = "current-session position baseline is missing; complete a new account.positions.query for the current session, connection generation and trading day before closing; no new command was registered or published"
		details = map[string]any{"reason": "current_session_position_query_required", "command_published": false}
	case errors.Is(err, futures.ErrCloseReservation):
		message = "futures close capacity or position baseline requires reconciliation; no new command was published"
	case errors.Is(err, futures.ErrCaptureUnavailable):
		message = "futures reply/event receiver is unavailable; retain the original request key for reconciliation"
	case errors.Is(err, futures.ErrOrderRequestConflict):
		status, code, message = http.StatusConflict, httpx.CodeConflict, "idempotency key belongs to a different order intention"
	case errors.Is(err, futures.ErrOrderRequestMissing):
		status, code, message = http.StatusNotFound, httpx.CodeNotFound, "futures order request not found"
	case errors.Is(err, futures.ErrStreamIdentity):
		status, code, message = http.StatusBadRequest, httpx.CodeBadRequest, "invalid futures order identity or price evidence"
	}
	httpx.WriteError(w, r, status, code, message, details)
}
