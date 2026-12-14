package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

func TestSecuritiesProfileDispatch(t *testing.T) {
	f, err := os.Open("../../config/account-routes.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	routes, err := config.DecodeAccountRoutes(f)
	if err != nil {
		t.Fatal(err)
	}
	cfgs, err := routes.SecuritiesAPIConfigs()
	if err != nil || len(cfgs) != 2 {
		t.Fatalf("project securities only: %v", err)
	}
	var profiles []SecuritiesProfile
	var checked string
	for _, cfg := range cfgs {
		profiles = append(profiles, SecuritiesProfile{Config: cfg, Dependencies: Dependencies{
			WorkerPing: func(context.Context) error {
				checked += cfg.AccountProfile()
				return errors.New("offline")
			},
		}})
	}
	logger := slog.New(slog.DiscardHandler)
	h, err := NewSecuritiesHandler(profiles, logger)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, body string
		status             int
		worker             string
	}{
		{"GET", "/v1/accounts/paper-002/asset", "", 404, ""},
		{"GET", "/v1/accounts/unknown/asset", "", 404, ""},
		{"GET", "/v1/orders", "", 400, ""},
		{"GET", "/v1/orders?account_id=paper-001&account_id=live-001", "", 400, ""},
		{"GET", "/v1/orders?account_id=paper-001&ENV=prod", "", 400, ""},
		{"GET", "/v1/jobs?account_id=paper-001", "", 404, ""},
		{"GET", "/v1/command-status/abc", "", 400, ""},
		{"GET", "/v1/admin/credentials?account_id=live-001", "", 403, ""},
		{"POST", "/v1/accounts/live-001/asset/refresh?account_id=paper-001", "", 400, ""},
		{"POST", "/v1/accounts/live-001/asset/refresh", `{"account_id":"paper-001"}`, 400, ""},
		{"POST", "/v1/accounts/live-001/asset/refresh", "{}", 503, "securities-live"},
		{"POST", "/v1/accounts/paper-001/asset/refresh", "", 503, "securities-paper"},
		{"POST", "/v1/orders?account_id=live-001", `{"account_id":"paper-001"}`, 400, ""},
		{"POST", "/v1/orders", `{"account_id":"paper-001"}{}`, 400, ""},
		{"POST", "/v1/orders", `{"account_id":"paper-001","account_id":"live-001"}`, 400, ""},
		{"POST", "/v1/orders/batch", `{"account_id":"paper-001","ACCOUNT_ID":"live-001"}`, 400, ""},
		{"POST", "/v1/orders/o1/cancel", `{"account_id":"paper-001","redis_profile":"securities-live"}`, 400, ""},
		{"POST", "/v1/orders", `{"account_id":"live-001"}`, 403, ""},
		{"POST", "/v1/orders", `{"account_id":"paper-001"}`, 403, ""},
	} {
		checked = ""
		out := httptest.NewRecorder()
		h.ServeHTTP(out, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if out.Code != tc.status || checked != tc.worker {
			t.Errorf("%s %s %s: status=%d checked=%q", tc.method, tc.path, tc.body, out.Code, checked)
		}
	}
	if _, err := NewSecuritiesHandler([]SecuritiesProfile{profiles[0], profiles[0]}, logger); err == nil {
		t.Fatal("duplicate account accepted")
	}
	for i := range profiles {
		profiles[i].Dependencies.CredentialToken = strings.Repeat("x", 32)
	}
	if _, err := NewSecuritiesHandler(profiles, logger); err == nil {
		t.Fatal("shared admin token accepted")
	}
}

func TestScopedCommandStatusAttribution(t *testing.T) {
	status := ledger.CommandStatus{AccountID: "one", Replies: []ledger.CommandReplyStatus{{AccountID: "one"}}}
	if !commandBelongsTo(status, "one") || commandBelongsTo(status, "other") {
		t.Fatal("wrong command owner")
	}
	status.CancelAttempts = []ledger.OrderCancelAttempt{{AccountID: "other"}}
	if commandBelongsTo(status, "one") {
		t.Fatal("foreign cancel exposed")
	}
	status.CancelAttempts = nil
	status.Replies = append(status.Replies, ledger.CommandReplyStatus{AccountID: "other"})
	if commandBelongsTo(status, "one") {
		t.Fatal("foreign reply exposed")
	}
}
