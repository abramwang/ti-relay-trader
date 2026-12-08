package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/futures"
)

type reconcileStub struct {
	futuresExecutionStub
	reconciles int
}

func (s *reconcileStub) ReconcileOrder(_ context.Context, r futures.OrderExecutionRequest) (futures.OrderExecutionResult, error) {
	s.reconciles++
	s.request = r
	return s.result, s.err
}

func TestFuturesOrderReconcileHTTP(t *testing.T) {
	for _, mode := range []string{"closed", "registered", "unknown", "production", "cross_origin", "read_only_switch", "invalid", "get"} {
		t.Run(mode, func(t *testing.T) {
			cfg := config.Default()
			cfg.Service.Environment = config.EnvironmentTest
			cfg.FuturesTerminal.ExecutionEnabled = true
			r, _ := futures.DecodeOrderExecutionRequest([]byte(futuresOrderRequestJSON))
			no := false
			s := &reconcileStub{futuresExecutionStub: futuresExecutionStub{result: futures.OrderExecutionResult{RequestClosed: true, IdempotencyKey: r.IdempotencyKey, Order: r.Order, Publication: futures.QueryPublication{State: "not_published", Published: &no, Reason: "unregistered_request_closed"}}}}
			want, calls, method, body, origin := 200, 1, "POST", futuresOrderRequestJSON, ""
			switch mode {
			case "registered", "unknown":
				s.result.RequestClosed = false
				s.result.Publication.CommandID = 3
				s.result.Publication.State = "attempted"
			case "production":
				cfg.Service.Environment = config.EnvironmentProduction
				want, calls = 503, 0
			case "cross_origin":
				origin = "https://other.invalid"
				want, calls = 400, 0
			case "read_only_switch":
				cfg.FuturesTerminal.ExecutionEnabled = false
			case "invalid":
				body = `{}`
				want, calls = 400, 0
			case "get":
				method = "GET"
				want, calls = 405, 0
			}
			h := NewWithDependencies(cfg, nil, Dependencies{FuturesOrders: s})
			req := httptest.NewRequest(method, "/v1/futures/order-command/reconcile", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != want || s.reconciles != calls || s.submits != 0 {
				t.Fatal(w.Code, w.Body.String(), s.reconciles, s.submits)
			}
			if mode == "closed" && !strings.Contains(w.Body.String(), `"request_closed":true`) {
				t.Fatal(w.Body.String())
			}
			if calls > 0 && s.request.Order.Price != "3000.000" {
				t.Fatal(s.request)
			}
		})
	}
}
