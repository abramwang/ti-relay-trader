package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
)

func TestPreviewRejectsUnverifiedPositionSources(t *testing.T) {
	store := previewStore{accountID: "a", day: "2026-10-09"}
	for _, q := range []trading.PositionQuery{
		{AccountID: "a", TradeDate: "2026-10-08", SnapshotType: "close", History: true},
		{AccountID: "a", TradeDate: "2026-10-12", SnapshotType: "open", History: true},
		{AccountID: "a", TradeDate: store.day, SnapshotType: "broker_close", History: true},
		{AccountID: "a", TradeDate: store.day, SnapshotType: "close"},
		{AccountID: "b", TradeDate: store.day, SnapshotType: "open", History: true},
	} {
		if _, err := store.ListPositionSnapshots(t.Context(), q); !errors.Is(err, ledger.ErrPerformanceInputs) {
			t.Fatalf("unexpected snapshot access: %+v", q)
		}
	}
	prices := &previewMarket{}
	if _, err := prices.MarketSnapshots(t.Context(), nil); err == nil || !prices.failed {
		t.Fatal("preview allowed live fallback")
	}
}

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
	preview := "/v1/accounts/live-001/performance/preview?account_ids=live-001&trade_date=20261215&baseline_id=pb-" +
		strings.Repeat("b", 64) + "&expected_scope_sha256=" + strings.Repeat("c", 64)
	publish := strings.Replace(preview, "preview?", "publish?", 1) + "&expected_preview_sha256=" + strings.Repeat("d", 64)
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
		{"GET", "/v1/operations/status", "", 400, ""},
		{"GET", "/v1/operations/status?account_id=paper-001&environment=production", "", 400, ""},
		{"GET", "/v1/operations/status?account_id=paper-001", "", 503, ""},
		{"GET", "/v1/accounts/live-001/readiness", "", 503, ""},
		{"GET", "/v1/accounts/live-001/performance/lifecycle?account_id=paper-001", "", 400, ""},
		{"GET", "/v1/accounts/live-001/performance/scope", "", 503, ""},
		{"GET", preview, "", 503, ""},
		{"GET", preview + "&persist=true", "", 400, ""},
		{"GET", strings.Replace(preview, "pb-", "x-", 1), "", 400, ""},
		{"GET", strings.Replace(preview, "20261215", "20260229", 1), "", 400, ""},
		{"GET", strings.Replace(preview, "sha256=c", "sha256=C", 1), "", 400, ""},
		{"GET", strings.ReplaceAll(preview, "live-001", "paper-001"), "", 403, ""},
		{"POST", preview, "{}", 404, ""},
		{"GET", publish, "", 404, ""},
		{"POST", publish, "{}", 403, ""},
		{"POST", publish, `{"persist":true}`, 400, ""},
		{"POST", strings.ReplaceAll(publish, "live-001", "paper-001"), "", 403, ""},
		{"POST", publish + "&expected_preview_sha256=" + strings.Repeat("d", 64), "", 400, ""},
		{"POST", publish + "&environment=production", "", 400, ""},
		{"GET", "/v1/accounts/live-001/performance/daily?trade_date=20261215", "", 503, ""},
		{"GET", "/v1/accounts/paper-001/performance/economic-nav?trade_date=20261215", "", 403, ""},
		{"GET", "/v1/accounts/live-001/performance/series?trade_date=20261215&environment=production", "", 400, ""},
		{"GET", "/v1/accounts/live-001/performance/series?date_from=20261215&date_to=20261215&trade_date=20261215", "", 400, ""},
		{"GET", "/v1/accounts/live-001/performance/nav-reconciliations?trade_date=20260229", "", 400, ""},
		{"GET", "/v1/accounts/live-001/performance/default-range", "", 404, ""},
		{"POST", "/v1/accounts/live-001/performance/economic-nav/rebuild", "{}", 404, ""},
		{"GET", "/v1/events/stream", "", 400, ""},
		{"GET", "/v1/events/stream?account_id=live-001&account_id=paper-001", "", 400, ""},
		{"GET", "/v1/events/stream?account_id=paper-001", "", 503, ""},
		{"GET", "/v1/events/stream?account_id=paper-002", "", 404, ""},
		{"GET", "/v1/operations/dlq?account_id=live-001", "", 404, ""},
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

func discoveryProfiles(t *testing.T) (SecuritiesProfile, SecuritiesProfile, map[string]*fakeAccountAliasStore) {
	t.Helper()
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
		t.Fatal("expected live and paper groups", err)
	}
	aliases := map[string]*fakeAccountAliasStore{}
	var live, paper SecuritiesProfile
	for _, cfg := range cfgs {
		id := cfg.Accounts[0].AccountID
		aliases[id] = &fakeAccountAliasStore{aliases: map[string]string{id: "alias-" + id}}
		p := SecuritiesProfile{Config: cfg, Dependencies: Dependencies{Accounts: aliases[id]}}
		if cfg.Service.Environment == config.EnvironmentTest {
			paper = p
		} else {
			live = p
		}
	}
	return live, paper, aliases
}

func TestStandaloneProfilesCannotPublishOrders(t *testing.T) {
	_, paper, _ := discoveryProfiles(t)
	paper.Config.Accounts[0].TradingEnabled = true
	paper.Dependencies.AccountGateway = func(context.Context, string) (redisstream.GatewayRuntimeStatus, error) {
		a := paper.Config.Accounts[0]
		accepting := true
		return redisstream.GatewayRuntimeStatus{AccountID: a.AccountID, GatewayID: a.GatewayID, BrokerID: a.BrokerID,
			OrderEntryReady: true, AcceptingTradeCommands: &accepting}, nil
	}
	h, err := NewSecuritiesHandler([]SecuritiesProfile{paper}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if !paper.Config.Accounts[0].TradingEnabled {
		t.Fatal("standalone handler mutated the caller's sender configuration")
	}
	for _, path := range []string{"/v1/orders", "/v1/orders/batch", "/v1/orders/sample/cancel"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(`{"account_id":"paper-001"}`)))
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s: expected refusal before any dependency, got %d", path, w.Code)
		}
	}
	for _, path := range []string{"/v1/accounts?environment=test", "/v1/accounts/paper-001/status",
		"/v1/accounts/paper-001/readiness", "/v1/operations/status?account_id=paper-001"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		body := w.Body.String()
		if w.Code != http.StatusOK || strings.Contains(body, `"trading_enabled":true`) ||
			strings.Contains(body, `"order_entry_ready":true`) || strings.Contains(body, trading.CapabilityExplicitCommandIDs) ||
			strings.Contains(body, trading.CapabilityBatchChildOutcomes) {
			t.Fatalf("%s advertised an independent trading path: %s", path, body)
		}
		if strings.HasSuffix(path, "/readiness") && (!strings.Contains(body, `"order_entry_ready":false`) ||
			!strings.Contains(body, `"accepting_trade_commands":true`)) {
			t.Fatalf("lost the distinction between Relay permission and OC status: %s", body)
		}
	}
}

func TestSecuritiesAccountDiscovery(t *testing.T) {
	live, paper, aliases := discoveryProfiles(t)
	logger := slog.New(slog.DiscardHandler)
	handler := func(p ...SecuritiesProfile) http.Handler {
		h, err := NewSecuritiesHandler(p, logger)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	both := handler(paper, live)
	check := func(h http.Handler, suffix, env string, ids ...string) {
		t.Helper()
		out := httptest.NewRecorder()
		h.ServeHTTP(out, httptest.NewRequest("GET", "/v1/accounts"+suffix, nil))
		var result struct {
			Data struct {
				Accounts []AccountView
				Scope    struct {
					Environment string
					Profiled    bool
				}
			}
		}
		if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &result) != nil || !result.Data.Scope.Profiled ||
			result.Data.Scope.Environment != env || result.Data.Accounts == nil || len(result.Data.Accounts) != len(ids) {
			t.Fatal("account list", out.Body.String())
		}
		for i, row := range result.Data.Accounts {
			if row.AccountID != ids[i] || row.Alias != "alias-"+ids[i] || row.AssetClass != config.AssetSecurities ||
				row.PerformanceEnabled == nil || *row.PerformanceEnabled != (ids[i] == "live-001") ||
				(row.Environment == "production") != (ids[i] == "live-001") {
				t.Fatalf("incorrect account scope: %+v", row)
			}
		}
		for _, private := range []string{"live-001-funds", "redis_profile", "stream_prefix", "redis://", "postgres://"} {
			if strings.Contains(out.Body.String(), private) {
				t.Fatal("account list exposed physical details")
			}
		}
	}
	check(both, "", "production", "live-001")
	check(handler(paper), "", "production")
	if len(aliases["paper-001"].aliasIDs) != 0 {
		t.Fatal("unfiltered list touched the paper database")
	}
	check(both, "?environment=test&asset_class=securities", "test", "paper-001")
	check(both, "?environment=all", "all", "live-001", "paper-001")
	check(handler(live), "?environment=test", "test")
	for _, filter := range []string{"environment=", "environment=prod", "environment=test&environment=production", "asset_class=futures", "env=test", "account_id=paper-001", "redis_profile=paper"} {
		out := httptest.NewRecorder()
		both.ServeHTTP(out, httptest.NewRequest("GET", "/v1/accounts?"+filter, nil))
		if out.Code != 400 {
			t.Errorf("accepted %s: %d", filter, out.Code)
		}
	}
}

func TestProfileAccountStatusIsolation(t *testing.T) {
	live, paper, _ := discoveryProfiles(t)
	var liveChecks, paperChecks int
	healthy := func(context.Context) error { liveChecks++; return nil }
	unavailable := func(context.Context) error { paperChecks++; return errors.New("private backend address") }
	live.Dependencies = Dependencies{DatabasePing: healthy, RedisPing: healthy, WorkerPing: healthy, EventBridgePing: healthy}
	paper.Dependencies = Dependencies{DatabasePing: unavailable, WorkerPing: unavailable}
	h, err := NewSecuritiesHandler([]SecuritiesProfile{paper, live}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for path, code := range map[string]int{
		"/v1/status": 404, "/v1/schema": 404, "/v1/accounts/foreign/status": 404,
		"/v1/accounts/live-001/status?account_id=live-001": 400,
		"/v1/accounts/live-001/status?environment=test":    400,
		"/v1/accounts/paper-001/status?force=true":         400,
	} {
		out := httptest.NewRecorder()
		h.ServeHTTP(out, httptest.NewRequest("GET", path, nil))
		if out.Code != code || liveChecks != 0 || paperChecks != 0 {
			t.Fatalf("unexpected dispatch %s %d", path, out.Code)
		}
	}
	for _, tc := range []struct{ id, env, status string }{
		{"live-001", "production", "ok"}, {"paper-001", "test", "degraded"},
	} {
		out := httptest.NewRecorder()
		h.ServeHTTP(out, httptest.NewRequest("GET", "/v1/accounts/"+tc.id+"/status", nil))
		var result struct {
			Data struct {
				Account         AccountView
				Status, Version string
				Dependencies    map[string]DependencyStatus
				Capabilities    []string
			}
		}
		if out.Code != 200 || out.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(out.Body.Bytes(), &result) != nil {
			t.Fatal(out.Body.String())
		}
		data := result.Data
		if data.Account.AccountID != tc.id || data.Account.Environment != tc.env || data.Account.AssetClass != config.AssetSecurities ||
			data.Status != tc.status || data.Version != trading.SchemaVersion || len(data.Dependencies) != 4 || liveChecks != 4 ||
			(tc.env == "production" && paperChecks != 0) || (tc.env == "test" && paperChecks != 2) {
			t.Fatalf("incorrect profile status: %+v", data)
		}
		for _, bad := range []string{"futures.", "current_baseline", "private backend", "funds", "order_entry_ready", "redis_profile"} {
			if strings.Contains(out.Body.String(), bad) {
				t.Fatalf("unexpected %s in %s", bad, out.Body.String())
			}
		}
		if !strings.Contains(out.Body.String(), trading.CapabilityAccountOrderReadiness) {
			t.Fatal("missing readiness capability")
		}
	}
}

// Exercise the same HTTP envelopes in independent interpreters so the installed
// SDK or PYTHONPATH cannot accidentally stand in for a released client.
func TestSecuritiesAccountSDKCompatibility(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 required for SDK compatibility test")
	}
	live, paper, _ := discoveryProfiles(t)
	healthy := func(context.Context) error { return nil }
	paper.Dependencies.DatabasePing, paper.Dependencies.RedisPing = healthy, healthy
	paper.Dependencies.WorkerPing, paper.Dependencies.EventBridgePing = healthy, healthy
	paper.Dependencies.AccountGateway = func(_ context.Context, id string) (redisstream.GatewayRuntimeStatus, error) {
		a, _ := paper.Config.AccountRoute(id)
		cancel := true
		return redisstream.GatewayRuntimeStatus{AccountID: id, BrokerID: a.BrokerID, GatewayID: a.GatewayID,
			TradeDate: "2026-12-21", AcceptingCancelCommands: &cancel}, nil
	}
	live.Dependencies.Settlements = &fakeSettlementStore{commandStatus: ledger.CommandStatus{
		OriginMessageID: "waiting", State: "pending", Replies: []ledger.CommandReplyStatus{},
	}}
	paper.Dependencies.Settlements = &fakeSettlementStore{commandStatus: ledger.CommandStatus{
		OriginMessageID: "observed", AccountID: "paper-001", State: "completed", Success: true, Terminal: true,
		Action: "account.asset.query", ReplyCount: 1, TerminalCount: 1,
		Replies: []ledger.CommandReplyStatus{{AccountID: "paper-001", Status: "completed", IsLast: true, ResultType: "asset_page"}},
	}}
	h, err := NewSecuritiesHandler([]SecuritiesProfile{paper, live}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	responses := make(map[string]json.RawMessage)
	for _, path := range []string{
		"/v1/accounts/paper-001/status", "/v1/accounts/paper-001/readiness?force=true",
		"/v1/accounts", "/v1/accounts?environment=production", "/v1/accounts?asset_class=securities&environment=test",
		"/v1/accounts?environment=all", "/v1/command-status/waiting?account_id=live-001",
		"/v1/command-status/observed?account_id=paper-001",
	} {
		req := httptest.NewRequest("GET", path, nil)
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		if out.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", req.URL, out.Code)
		}
		responses[path] = out.Body.Bytes()
	}
	input, err := json.Marshal(responses)
	if err != nil {
		t.Fatal(err)
	}
	for _, sdk := range []string{"0.1.43", "0.1.44", "0.1.45", "0.1.46", "0.1.47", "source"} {
		t.Run(sdk, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), python, "-I", "-B", "-S", "../../tests/integration/sdk_account_discovery.py", sdk)
			cmd.Stdin = bytes.NewReader(input)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("SDK account discovery: %v\n%s", err, output)
			}
		})
	}
}
