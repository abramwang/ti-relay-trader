package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/futures"
)

type controlServiceStub struct {
	futuresExecutionStub
	changes int
	err     error
}

func (s *controlServiceStub) TradingControl(context.Context, string) (futures.TradingControlState, error) {
	return futures.TradingControlState{}, s.err
}
func (s *controlServiceStub) ChangeTradingControl(_ context.Context, r futures.TradingControlRequest) (futures.TradingControlResult, error) {
	s.changes++
	return futures.TradingControlResult{State: futures.TradingControlState{Paused: r.Paused, Revision: 1}}, s.err
}

func TestFuturesTradingControlHTTPBoundary(t *testing.T) {
	const body = `{"account_id":"600102001","idempotency_key":"pause-1","expected_revision":0,"paused":true,"operator":"test operator","reason":"synthetic only"}`
	for _, name := range []string{"pause", "get", "production", "disabled", "cross_origin", "wrong_type", "null", "conflict", "get_params", "method"} {
		t.Run(name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Service.Environment = config.EnvironmentTest
			cfg.FuturesTerminal.ExecutionEnabled = true
			stub := &controlServiceStub{}
			method, path, raw, origin, content, want := "POST", "/v1/futures/trading-control", body, "", "application/json", 200
			switch name {
			case "get":
				method, path, raw = "GET", path+"?account_id=600102001", ""
			case "production":
				cfg.Service.Environment = config.EnvironmentProduction
				want = 503
			case "disabled":
				cfg.FuturesTerminal.ExecutionEnabled = false
				want = 503
			case "cross_origin":
				origin = "https://foreign.invalid"
				want = 400
			case "wrong_type":
				content = "text/plain"
				want = 400
			case "null":
				raw = strings.Replace(raw, `"paused":true`, `"paused":null`, 1)
				want = 400
			case "conflict":
				stub.err = futures.ErrTradingControlConflict
				want = 409
			case "get_params":
				method, path = "GET", path+"?account_id=a&account_id=b"
				want = 400
			case "method":
				method = "DELETE"
				want = 405
			}
			h := NewWithDependencies(cfg, nil, Dependencies{FuturesOrders: stub})
			r := httptest.NewRequest(method, path, strings.NewReader(raw))
			r.Header.Set("Content-Type", content)
			r.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatal(w.Code, w.Body.String())
			}
			if name != "pause" && name != "conflict" && stub.changes != 0 {
				t.Fatal("unexpected control write")
			}
			if stub.submits != 0 {
				t.Fatal("submitted trade")
			}
		})
	}
}
