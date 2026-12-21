package config

import (
	"encoding/json"
	"strings"
	"testing"
)

const routingPlan = `
redis_profiles:
  live:
    source_id: fixture-live
    environment: production
    asset_class: securities
    url: redis://live.invalid
    database: {dsn: "postgres://db.invalid/ledger", expected_name: ledger}
  paper:
    source_id: fixture-paper
    environment: test
    asset_class: securities
    url: redis://test.invalid/1
    database: {dsn: "postgres://db.invalid/paper_test", expected_name: paper_test}
accounts:
  - account_id: simulated-01
    environment: test
    asset_class: securities
    redis_profile: paper
    broker_id: broker
    gateway_id: gateway
    simulated: false
    enabled: true
    order_entry_schedule:
      counter_mode: test
      windows: [{start: "09:00", end: "11:30"}]
  - account_id: live-01
    environment: production
    asset_class: securities
    redis_profile: live
    broker_id: broker
    gateway_id: gateway
    enabled: true
    performance_enabled: true
`

func TestHuaxinCounterTradeDateIsAccountScoped(t *testing.T) {
	const paper = `redis_profiles:
  test-24:
    source_id: fixture
    environment: test
    asset_class: securities
    url: redis://fixture.invalid
    worker_health_addr: 127.0.0.1:19110
    test_receive_only: true
    database: {dsn: "postgres://db.invalid/paper_test", expected_name: paper_test}
accounts:
  - account_id: "00000002"
    environment: test
    broker_id: huaxin
    gateway_id: "00000002"
    asset_class: securities
    redis_profile: test-24
    enabled: true
    counter_trade_date: true
`
	r, err := DecodeAccountRoutes(strings.NewReader(paper))
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.SecuritiesReviewConfig("test-24")
	if err != nil || len(c.Accounts) != 1 || !c.Accounts[0].CounterTradeDate || c.AllowFirstAssetQuery() || c.Accounts[0].StreamPrefix != "relay:test:v1:huaxin:00000002" {
		t.Fatal("invalid TEST projection", err)
	}
	ordinary := strings.Replace(paper, "counter_trade_date: true", "daily_snapshots_enabled: true", 1)
	daily, err := DecodeAccountRoutes(strings.NewReader(ordinary))
	if err != nil {
		t.Fatal(err)
	}
	receiver, err := daily.SecuritiesReviewConfig("test-24")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := receiver.ProfileJobAccount("00000002", false); !ok {
		t.Fatal("explicit daily snapshot scope missing")
	}
	if _, ok := receiver.ProfileJobAccount("00000002", true); ok {
		t.Fatal("daily permission grants performance")
	}
	if _, ok := c.ProfileJobAccount("00000002", false); ok {
		t.Fatal("7x24 entered ordinary snapshot schedule")
	}
	for _, bad := range []string{
		paper + "    daily_snapshots_enabled: true\n",
		strings.Replace(ordinary, "test_receive_only: true", "test_receive_only: false", 1),
		strings.Replace(ordinary, "enabled: true", "enabled: false", 1),
		routingPlan + "    daily_snapshots_enabled: true\n",
		paper + `    order_entry_schedule: {counter_mode: test, windows: [{start: "09:00", end: "11:30"}]}`,
		strings.Replace(paper, `gateway_id: "00000002"`, `gateway_id: "00000003"`, 1),
		strings.Replace(routingPlan, "performance_enabled: true", "counter_trade_date: true", 1),
		strings.Replace(paper, "test_receive_only: true", "allow_first_asset_query: true", 1),
	} {
		if _, err := DecodeAccountRoutes(strings.NewReader(bad)); err == nil {
			t.Error("invalid counter calendar allowed")
		}
	}
}

func TestTestReceiptProfileCannotBePromoted(t *testing.T) {
	catalog := strings.NewReplacer("source_id: fixture-paper", "source_id: fixture-paper\n    worker_health_addr: 127.0.0.1:19111\n    test_receive_only: true", "broker_id: broker", "broker_id: huaxin").Replace(routingPlan)
	routes, err := DecodeAccountRoutes(strings.NewReader(catalog))
	if err != nil {
		t.Fatal(err)
	}
	paper, err := routes.SecuritiesReviewConfig("paper")
	if err != nil || !paper.TestReceiveOnly() || paper.ValidSecuritiesRegistrationScope() || paper.AutoRefreshEnabled() {
		t.Fatal("unexpected receipt-only scope", err)
	}
	if _, err := routes.SecuritiesAPIConfigs(); err == nil {
		t.Fatal("receipt profile projected into API")
	}
	for _, bad := range []string{
		strings.Replace(catalog, "simulated: false", "trading_enabled: true", 1),
		strings.Replace(catalog, "source_id: fixture-live", "source_id: fixture-live\n    test_receive_only: true\n    worker_health_addr: 127.0.0.1:19112", 1),
		strings.Replace(catalog, "source_id: fixture-paper", "source_id: fixture-paper\n    credential_admin_token_env: RELAY_PAPER_CREDENTIAL_ADMIN_TOKEN", 1),
		strings.Replace(catalog, "broker_id: huaxin", "broker_id: other", 1),
	} {
		if _, err := DecodeAccountRoutes(strings.NewReader(bad)); err == nil {
			t.Fatal("unsafe receipt profile accepted")
		}
	}
}

func TestAccountRoutesResolveAndIsolate(t *testing.T) {
	if _, err := Decode(strings.NewReader(routingPlan)); err == nil {
		t.Fatal("legacy single-connection configuration must reject the mixed catalog")
	}
	routes, err := DecodeAccountRoutes(strings.NewReader(routingPlan))
	if err != nil {
		t.Fatal(err)
	}
	if ids := routes.AccountIDs(); strings.Join(ids, ",") != "live-01,simulated-01" {
		t.Fatalf("account IDs: %v", ids)
	}
	live, lp, ok := routes.Resolve("live-01")
	if !ok || live.StreamPrefix != "relay:prod:v1:broker:gateway" || !live.PerformanceEnabled ||
		lp.Database.ExpectedName != "ledger" || lp.URL != "redis://live.invalid" {
		t.Fatalf("live binding: %+v", live)
	}
	paper, pp, ok := routes.Resolve("simulated-01")
	if !ok || paper.Environment != EnvironmentTest || paper.Simulated || paper.PerformanceEnabled ||
		paper.StreamPrefix != "relay:test:v1:broker:gateway" || pp.Database.ExpectedName != "paper_test" ||
		pp.URL != "redis://test.invalid/1" {
		t.Fatalf("test binding: %+v", paper)
	}
	paper.OrderEntrySchedule.Windows[0].Start = "00:00"
	again, _, _ := routes.Resolve("simulated-01")
	if again.OrderEntrySchedule.Windows[0].Start != "09:00" || again.OrderEntrySchedule.Timezone != "Asia/Shanghai" {
		t.Fatal("mutable or incomplete schedule in catalog")
	}
	for _, id := range []string{"", "live-01 ", "unknown"} {
		if a, p, found := routes.Resolve(id); found || a.Enabled || p.URL != "" || p.Database.DSN != "" {
			t.Fatalf("unexpected fallback for %q", id)
		}
	}
	raw, err := json.Marshal(lp)
	if err != nil || strings.Contains(string(raw), ".invalid") {
		t.Fatalf("profile serialization exposed connection details or failed: %v", err)
	}
}

func TestProfileNativeAccountOwnership(t *testing.T) {
	plan := strings.ReplaceAll(routingPlan, "broker_id: broker", "broker_id: huaxin")
	plan = strings.Replace(plan, "performance_enabled: true", "broker_account_id: '00123'", 1)
	routes, err := DecodeAccountRoutes(strings.NewReader(plan))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := routes.Resolve("00123"); ok {
		t.Fatal("native ID became routable")
	}
	cfg, err := routes.SecuritiesWorkerConfig("live", "127.0.0.1:19235")
	if err != nil || cfg.Accounts[0].NativeAccountID != "00123" {
		t.Fatal("lost exact native ID", err)
	}
	for _, a := range []string{
		"account_id: '00123'",
		"account_id: another, broker_account_id: '00123'",
		"account_id: another, broker_account_id: live-01",
	} {
		collision := plan + "  - {" + a + ", broker_id: huaxin, gateway_id: another, environment: production, asset_class: securities, redis_profile: live}\n"
		if _, err := DecodeAccountRoutes(strings.NewReader(collision)); err == nil {
			t.Errorf("accepted %s", a)
		}
	}
	withoutSource, err := DecodeAccountRoutes(strings.NewReader(strings.Replace(plan, "source_id: fixture-live", "", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := withoutSource.SecuritiesWorkerConfig("live", "127.0.0.1:19235"); err == nil {
		t.Fatal("missing source accepted at runtime")
	}
}

func TestSecuritiesAPIConfigs(t *testing.T) {
	routes, err := DecodeAccountRoutes(strings.NewReader(routingPlan))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := routes.SecuritiesAPIConfigs(); err == nil {
		t.Fatal("API must not infer worker addresses")
	}
	plan := strings.Replace(routingPlan, "  live:", "  live:\n    worker_health_addr: 127.0.0.1:19235\n    credential_admin_token_env: RELAY_LIVE_CREDENTIAL_ADMIN_TOKEN", 1)
	plan = strings.Replace(plan, "  paper:", "  paper:\n    worker_health_addr: 127.0.0.1:19234", 1)
	plan = strings.ReplaceAll(plan, "    enabled: true", "    enabled: true\n    trading_enabled: true")
	routes, err = DecodeAccountRoutes(strings.NewReader(plan))
	if err != nil {
		t.Fatal(err)
	}
	cfgs, err := routes.SecuritiesAPIConfigs()
	if err != nil || len(cfgs) != 2 {
		t.Fatalf("API projection: %v", err)
	}
	live, paper := cfgs[0], cfgs[1]
	if live.Performance.ProfilePublishEnabled || paper.Performance.ProfilePublishEnabled {
		t.Fatal("profile publication must be disabled by default")
	}
	if live.AccountProfile() != "live" || live.Service.Mode != ModeAPI || live.EmbeddedLedgerSyncEnabled() ||
		len(live.Accounts) != 1 || live.Accounts[0].TradingEnabled || live.Service.SecuritiesCommandRegistration ||
		!live.Operations.CredentialAdminEnabled || live.Operations.CredentialAdminTokenEnv != "RELAY_LIVE_CREDENTIAL_ADMIN_TOKEN" {
		t.Fatal("unexpected live capabilities")
	}
	if paper.AccountProfile() != "paper" || len(paper.Accounts) != 1 || !paper.Accounts[0].TradingEnabled ||
		!paper.Service.SecuritiesCommandRegistration || paper.Operations.CredentialAdminEnabled ||
		paper.Worker.HealthURL != "http://127.0.0.1:19234/readyz" {
		t.Fatal("unexpected paper capabilities")
	}
	if _, err := routes.SecuritiesWorkerConfig("live", paper.Worker.HealthAddr); err == nil {
		t.Fatal("worker bound to another group's health endpoint")
	}
	enabled, err := DecodeAccountRoutes(strings.NewReader(strings.Replace(plan, "  live:", "  live:\n    performance_publish_enabled: true", 1)))
	if err != nil {
		t.Fatal(err)
	}
	projected, err := enabled.SecuritiesAPIConfigs()
	if err != nil || !projected[0].Performance.ProfilePublishEnabled || projected[0].Performance.SettingsWriteEnabled ||
		projected[0].Accounts[0].TradingEnabled || projected[1].Performance.ProfilePublishEnabled {
		t.Fatal("performance publication must be limited to the selected API", err)
	}
	if worker, err := enabled.SecuritiesWorkerConfig("live", live.Worker.HealthAddr); err != nil || worker.Performance.ProfilePublishEnabled {
		t.Fatal("worker inherited performance write mode", err)
	}
	for _, bad := range []string{
		strings.Replace(plan, "  paper:", "  paper:\n    performance_publish_enabled: true", 1),
		strings.Replace(plan, "19235", "19234", 1),
		strings.Replace(plan, "127.0.0.1", "0.0.0.0", 1),
		strings.Replace(plan, "RELAY_LIVE_", "RELAY_", 1),
		strings.Replace(plan, "  paper:", "  paper:\n    credential_admin_token_env: RELAY_LIVE_CREDENTIAL_ADMIN_TOKEN", 1),
	} {
		if _, err := DecodeAccountRoutes(strings.NewReader(bad)); err == nil {
			t.Fatal("accepted ambiguous worker or token binding")
		}
	}
}

func TestAccountRoutesDisabledBindingKeepsIdentityOnly(t *testing.T) {
	plan := strings.Replace(routingPlan, "enabled: true\n    performance_enabled: true", "enabled: false", 1)
	routes, err := DecodeAccountRoutes(strings.NewReader(plan))
	if err != nil {
		t.Fatal(err)
	}
	account, profile, found := routes.Resolve("live-01")
	if !found || account.Enabled || account.TradingEnabled || account.PerformanceEnabled ||
		account.StreamPrefix != "relay:prod:v1:broker:gateway" || profile.Database.ExpectedName != "ledger" {
		t.Fatalf("disabled account lost its scope or retained permissions: %+v", account)
	}
}

func TestAccountRoutesRejectUnsafePlan(t *testing.T) {
	for _, tc := range []struct{ name, before, after string }{
		{"second document", "performance_enabled: true", "performance_enabled: true\n---\n{}"},
		{"unknown key", "simulated: false", "simulation: false"},
		{"duplicate account across environments", "live-01", "simulated-01"},
		{"invalid broker", "broker_id: broker", "broker_id: broker:fake"},
		{"duplicate logical source at distinct endpoints", "fixture-live", "fixture-paper"},
		{"invalid source", "fixture-live", "id:with:colon"},
		{"non Huaxin mapping", "performance_enabled: true", "broker_account_id: native-001"},
		{"missing account environment", "    environment: test\n    asset_class: securities\n    redis_profile", "    asset_class: securities\n    redis_profile"},
		{"wrong environment", "redis_profile: paper", "redis_profile: live"},
		{"wrong asset class", "asset_class: securities\n    redis_profile", "asset_class: futures\n    redis_profile"},
		{"unknown profile", "redis_profile: paper", "redis_profile: not-found"},
		{"wrong prefix", "simulated: false", "stream_prefix: relay:prod:v1:broker:gateway"},
		{"disabled trading", "enabled: true", "enabled: false\n    trading_enabled: true"},
		{"simulated production trading", "performance_enabled: true", "trading_enabled: true\n    simulated: true"},
		{"simulated performance", "simulated: false", "performance_enabled: true"},
		{"simulated live performance", "performance_enabled: true", "performance_enabled: true\n    simulated: true"},
		{"disabled performance", "enabled: true\n    performance_enabled: true", "enabled: false\n    performance_enabled: true"},
		{"unknown class", "asset_class: securities", "asset_class: options"},
		{"shared Redis instance", "redis://test.invalid/1", "rediss://user:redacted@LIVE.INVALID.:06379/4"},
		{"Redis query override", "redis://test.invalid/1", "redis://test.invalid/1?addr=live.invalid"},
		{"invalid Redis port", "redis://test.invalid/1", "redis://test.invalid:65536/1"},
		{"bad Redis URL", "redis://test.invalid/1", "redis://user:redacted@%zz/0"},
		{"wrong database", "expected_name: ledger", "expected_name: another"},
		{"unbound database", "postgres://db.invalid/ledger", "postgres://db.invalid/"},
		{"DSN override", "postgres://db.invalid/ledger", "postgres://db.invalid/ledger?dbname=other"},
		{"not a test ledger", "environment: production", "environment: test"},
		{"test ledger in production", "ledger\", expected_name: ledger", "bad_test\", expected_name: bad_test"},
		{"bad DSN", "postgres://db.invalid/ledger", "postgres://user:redacted@%zz/ledger"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.Replace(routingPlan, tc.before, tc.after, 1)
			if src == routingPlan {
				t.Fatal("invalid test mutation")
			}
			routes, err := DecodeAccountRoutes(strings.NewReader(src))
			if err == nil || routes != nil || strings.Contains(err.Error(), "redacted") {
				t.Fatalf("expected sanitized rejection, got %v", err)
			}
		})
	}
}

func TestAccountRoutesSeparateLedgerAndStreamOwner(t *testing.T) {
	extra := `
  other:
    environment: test
    asset_class: securities
    url: redis://other.invalid
    database: {dsn: "postgres://db.invalid/other_test", expected_name: other_test}
`
	plan := strings.Replace(routingPlan, "\naccounts:", extra+"accounts:", 1)
	if _, err := DecodeAccountRoutes(strings.NewReader(plan)); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeAccountRoutes(strings.NewReader(strings.ReplaceAll(plan, "other_test", "paper_test"))); err == nil {
		t.Fatal("same ledger used by two profiles")
	}
	plan += `
  - account_id: other-01
    environment: test
    asset_class: securities
    redis_profile: other
    broker_id: broker
    gateway_id: gateway
`
	if _, err := DecodeAccountRoutes(strings.NewReader(plan)); err == nil {
		t.Fatal("same physical stream assigned to multiple profiles")
	}
}
