package api

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/futures"
)

type logStub struct {
	terminalStub
	callsLog int
	options  futures.TerminalLogOptions
	err      error
}

func (s *logStub) Logs(_ context.Context, _ string, o futures.TerminalLogOptions) (futures.TerminalLogPage, error) {
	s.callsLog++
	s.options = o
	return futures.TerminalLogPage{Items: []futures.TerminalLogRow{}}, s.err
}

func TestFuturesLogsReadOnlyFiltersAndIsolation(t *testing.T) {
	for _, tc := range []struct {
		method, query string
		production    bool
		status        int
	}{
		{"GET", "account_id=300052141", false, 200}, {"GET", "account_id=300052141&kind=trade&date=2026-12-08&category=fill&search=001&limit=2", false, 200},
		{"GET", "account_id=300052141&kind=connection", false, 200}, {"POST", "account_id=300052141", false, 405},
		{"GET", "account_id=300052141&kind=monitor", false, 200}, {"GET", "account_id=300052141&kind=monitor&category=order", false, 400},
		{"GET", "account_id=300052141", true, 503}, {"GET", "account_id=300052141&account_id=600102001", false, 400},
		{"GET", "account_id=300052141&kind=connection&cursor=abc", false, 200}, {"GET", "account_id=300052141&date=2026-02-30", false, 400},
		{"GET", "account_id=300052141&limit=101", false, 400}, {"GET", "account_id=300052141&unknown=x", false, 400},
		{"GET", "account_id=300052141&search=%00", false, 400}, {"GET", "", false, 400},
	} {
		cfg := config.Default()
		cfg.Service.Environment = config.EnvironmentTest
		if tc.production {
			cfg.Service.Environment = config.EnvironmentProduction
		}
		s := &logStub{}
		w := httptest.NewRecorder()
		NewWithDependencies(cfg, nil, Dependencies{FuturesTerminal: s}).ServeHTTP(w, httptest.NewRequest(tc.method, "/v1/futures/logs?"+tc.query, nil))
		if w.Code != tc.status || s.calls != 0 || (s.callsLog == 1) != (tc.status == 200) || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(tc, w.Code, w.Body.String(), s)
		}
	}
}
func TestFuturesLogsErrorsNotEmptySuccess(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{{futures.ErrTerminalLogRequest, 400}, {futures.ErrOrderRequestMissing, 404}, {errors.New("private-secret"), 503}} {
		cfg := config.Default()
		cfg.Service.Environment = config.EnvironmentTest
		s := &logStub{err: tc.err}
		w := httptest.NewRecorder()
		NewWithDependencies(cfg, nil, Dependencies{FuturesTerminal: s}).ServeHTTP(w, httptest.NewRequest("GET", "/v1/futures/logs?account_id=300052141", nil))
		if w.Code != tc.status || strings.Contains(w.Body.String(), "private-secret") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}
