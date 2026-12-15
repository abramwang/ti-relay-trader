package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

type fakeLifecycleStore struct {
	AccountAliasStore
	env, account string
	mismatch     bool
	err          error
}

func (f *fakeLifecycleStore) ListAccountLifecycleEvents(_ context.Context, env, account string) ([]ledger.AccountLifecycleEvent, error) {
	f.env, f.account = env, account
	if f.mismatch {
		account = "other"
	}
	return []ledger.AccountLifecycleEvent{{Environment: env, AccountID: account, Action: "account_disabled", EffectiveDate: "2026-11-18"}}, f.err
}

func TestAccountLifecycleIndependentOfNAVAndDisabledAccount(t *testing.T) {
	cfg := config.Default()
	cfg.Service.Environment = config.EnvironmentProduction
	cfg.Accounts = []config.AccountRouteConfig{{AccountID: "a", Enabled: false, TradingEnabled: false}}
	f := &fakeLifecycleStore{}
	h := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Accounts: f})
	request := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}
	w := request(http.MethodGet, "/v1/accounts/a/performance/lifecycle")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"effective_time":null`) || !strings.Contains(w.Body.String(), `"changes_performance":false`) || f.env != "production" || f.account != "a" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if request(http.MethodPost, "/v1/accounts/a/performance/lifecycle").Code != 405 {
		t.Fatal("write endpoint exposed")
	}
	if request(http.MethodGet, "/v1/accounts/unknown/performance/lifecycle").Code != 404 {
		t.Fatal("unknown account accepted")
	}
	f.mismatch = true
	if w = request(http.MethodGet, "/v1/accounts/a/performance/lifecycle"); w.Code != 503 || strings.Contains(w.Body.String(), "other") {
		t.Fatal("foreign history returned")
	}
	f.mismatch = false
	f.err = errors.New("missing migration")
	w = request(http.MethodGet, "/v1/accounts/a/performance/lifecycle")
	if w.Code != 503 || strings.Contains(w.Body.String(), `"events":[]`) {
		t.Fatalf("failure hidden as empty: %d %s", w.Code, w.Body.String())
	}
}
