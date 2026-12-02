package config

import (
	"strings"
	"testing"
	"time"
)

func TestFuturesTestViewerURLIsOptionalAndLoopbackOnly(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1:19195", "http://[::1]:19195"} {
		cfg := Default()
		cfg.Service.Environment = EnvironmentProduction
		cfg.Service.FuturesTestViewerURL = raw
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, raw := range []string{"http://example.com:19195", "http://192.168.0.1:19195", "http://localhost:19195", "https://127.0.0.1:19195", "http://127.0.0.1", "http://127.0.0.1:0", "http://127.0.0.1:65536", "http://user:pass@127.0.0.1:19195", "http://127.0.0.1:19195/", "http://127.0.0.1:19195?x=1", "http://127.0.0.1:19195#test", "http://127.0.0.1:9092"} {
		cfg := Default()
		cfg.Service.FuturesTestViewerURL = raw
		if cfg.Validate() == nil {
			t.Fatal("invalid viewer accepted", raw)
		}
	}
}

func TestFuturesTerminalRequiresSeparateTestDatabase(t *testing.T) {
	cfg := Default()
	cfg.Redis.Env = "test"
	cfg.FuturesTerminal = FuturesTerminalConfig{ManifestFile: "private.json", Database: DatabaseConfig{DSN: "postgres://localhost/ctp_test", ExpectedName: "ctp_test"}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Service.Environment = EnvironmentProduction
	if cfg.Validate() == nil {
		t.Fatal("production observation enabled")
	}
	cfg.Service.Environment = EnvironmentTest
	cfg.Database.ExpectedName = "ctp_test"
	if cfg.Validate() == nil {
		t.Fatal("business and observation database shared")
	}
	cfg.Database.ExpectedName = ""
	cfg.FuturesTerminal.Database.ExpectedName = "wrong"
	if cfg.Validate() == nil {
		t.Fatal("wrong database accepted")
	}
}

func TestFuturesExecutionExplicitTestConfiguration(t *testing.T) {
	cfg := Default()
	if cfg.FuturesTerminal.ExecutionEnabled {
		t.Fatal("execution enabled by default")
	}
	cfg.FuturesTerminal.ExecutionEnabled = true
	if cfg.Validate() == nil {
		t.Fatal("enabled without manifest")
	}
	cfg.Redis.Env = "test"
	cfg.FuturesTerminal.ManifestFile = "private.json"
	cfg.FuturesTerminal.Database = DatabaseConfig{DSN: "postgres://localhost/futures_test", ExpectedName: "futures_test"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Service.Environment = EnvironmentProduction
	if cfg.Validate() == nil {
		t.Fatal("production execution enabled")
	}
	cfg.Service.Environment = EnvironmentTest
	cfg.FuturesTerminal.Database = DatabaseConfig{DSN: "postgres://localhost/futures", ExpectedName: "futures"}
	if cfg.Validate() == nil {
		t.Fatal("unmarked database allowed")
	}
}

func TestDecodeAppliesDefaults(t *testing.T) {
	cfg, err := Decode(strings.NewReader(`service: {}`))
	if err != nil {
		t.Fatalf("Decode returned error: %v", err)
	}
	if cfg.Service.Mode != ModeDocs {
		t.Fatalf("mode = %q, want %q", cfg.Service.Mode, ModeDocs)
	}
	if cfg.Service.Environment != EnvironmentTest {
		t.Fatalf("environment = %q, want %q", cfg.Service.Environment, EnvironmentTest)
	}
	if cfg.Service.PublicURL == "" {
		t.Fatal("public URL default was not applied")
	}
	if cfg.Database.Driver != "postgres" {
		t.Fatalf("database driver = %q, want postgres", cfg.Database.Driver)
	}
	if cfg.Service.LogLevel != "info" {
		t.Fatalf("log level = %q, want info", cfg.Service.LogLevel)
	}
	if cfg.Service.LogFormat != "json" {
		t.Fatalf("log format = %q, want json", cfg.Service.LogFormat)
	}
	if cfg.Service.Timezone != "Asia/Shanghai" {
		t.Fatalf("timezone = %q, want Asia/Shanghai", cfg.Service.Timezone)
	}
	if cfg.Market.BaseURL != "http://meridian-data.quantstage.com" {
		t.Fatalf("market base url = %q", cfg.Market.BaseURL)
	}
	if cfg.Market.TimeoutSeconds != 15 {
		t.Fatalf("market timeout = %d, want 15", cfg.Market.TimeoutSeconds)
	}
	if cfg.Market.SnapshotMarketLevel != "level1" || cfg.Market.SnapshotDataScope != "realtime" {
		t.Fatalf("market snapshot defaults = %q/%q", cfg.Market.SnapshotMarketLevel, cfg.Market.SnapshotDataScope)
	}
	if !cfg.AutoRefreshEnabled() {
		t.Fatal("auto refresh should be enabled by default")
	}
	if cfg.AutoRefresh.DebounceSeconds != 2 || cfg.AutoRefresh.CooldownSeconds != 20 || cfg.AutoRefresh.TimeoutSeconds != 10 {
		t.Fatalf("auto refresh defaults = %+v", cfg.AutoRefresh)
	}
	if cfg.Performance.ETFT0FrictionRate != 0.0015 {
		t.Fatalf("performance ETF T0 friction rate = %v, want 0.0015", cfg.Performance.ETFT0FrictionRate)
	}
	if cfg.Operations.HeartbeatStaleSeconds != 30 ||
		cfg.Operations.LagWarningEntries != 500 ||
		cfg.Operations.LagCriticalEntries != 5000 ||
		cfg.Operations.SnapshotCacheSeconds != 5 {
		t.Fatalf("operations defaults = %+v", cfg.Operations)
	}
	if !cfg.EmbeddedLedgerSyncEnabled() {
		t.Fatal("embedded ledger sync should remain enabled by default")
	}
	if cfg.Worker.LedgerReceiptManifest != "" {
		t.Fatal("durable receipt worker must remain opt-in")
	}
	if cfg.Worker.HealthAddr != "127.0.0.1:19092" || cfg.Worker.HealthURL != "http://127.0.0.1:19092/readyz" {
		t.Fatalf("worker defaults = %+v", cfg.Worker)
	}
}

func TestDecodeCanSelectExternalWorker(t *testing.T) {
	cfg, err := Decode(strings.NewReader(`
worker:
  embedded_ledger_sync: false
  ledger_receipt_manifest: "/private/receipt-manifest.json"
  health_addr: "127.0.0.1:19093"
  health_url: "http://127.0.0.1:19093/readyz"
`))
	if err != nil {
		t.Fatalf("Decode returned error: %v", err)
	}
	if cfg.EmbeddedLedgerSyncEnabled() {
		t.Fatal("embedded ledger sync should be disabled")
	}
	if cfg.Worker.LedgerReceiptManifest != "/private/receipt-manifest.json" {
		t.Fatal("receipt manifest setting was lost")
	}
}

func TestDecodeJobSuccessDependency(t *testing.T) {
	cfg, err := Decode(strings.NewReader(`
jobs:
  performance_daily:
    enabled: true
    trigger: job_success
    depends_on: post_close_settlement
`))
	if err != nil {
		t.Fatalf("Decode returned error: %v", err)
	}
	job := cfg.Jobs["performance_daily"]
	if job.Trigger != "job_success" || job.DependsOn != "post_close_settlement" || job.Schedule != "" {
		t.Fatalf("performance job = %+v", job)
	}
}

func TestDecodeRejectsNonLoopbackWorkerHealth(t *testing.T) {
	_, err := Decode(strings.NewReader(`
worker:
  health_addr: "0.0.0.0:9093"
  health_url: "http://relay-worker.internal:9093/readyz"
`))
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDecodeRejectsInvalidETFT0FrictionRate(t *testing.T) {
	_, err := Decode(strings.NewReader(`performance: {etf_t0_friction_rate: 1.1}`))
	if err == nil {
		t.Fatal("expected invalid ETF T0 friction rate error")
	}
	if !strings.Contains(err.Error(), "etf_t0_friction_rate") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDecodeRejectsReversedOperationsLagThresholds(t *testing.T) {
	_, err := Decode(strings.NewReader(`operations: {lag_warning_entries: 100, lag_critical_entries: 10}`))
	if err == nil {
		t.Fatal("expected invalid operations lag threshold error")
	}
	if !strings.Contains(err.Error(), "lag_critical_entries") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDecodeRejectsInvalidMode(t *testing.T) {
	_, err := Decode(strings.NewReader(`service: {mode: bad}`))
	if err == nil {
		t.Fatal("expected invalid mode error")
	}
	if !strings.Contains(err.Error(), "invalid service.mode") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDecodeRejectsInvalidEnvironment(t *testing.T) {
	_, err := Decode(strings.NewReader(`service: {environment: staging}`))
	if err == nil {
		t.Fatal("expected invalid environment error")
	}
	if !strings.Contains(err.Error(), "invalid service.environment") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDecodeRequiresExpectedDatabaseName(t *testing.T) {
	_, err := Decode(strings.NewReader(`
database:
  dsn: "postgres://relay:secret@db:5432/relay_trader_test"
`))
	if err == nil || !strings.Contains(err.Error(), "database.expected_name is required") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDecodeRejectsUnexpectedDatabaseNameWithoutLeakingCredentials(t *testing.T) {
	_, err := Decode(strings.NewReader(`
database:
  dsn: "postgres://relay:do-not-leak@db:5432/relay_trader"
  expected_name: "relay_trader_test"
`))
	if err == nil || !strings.Contains(err.Error(), `targets "relay_trader"`) {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(err.Error(), "do-not-leak") {
		t.Fatalf("database validation leaked credentials: %v", err)
	}
}

func TestDecodeAcceptsExpectedDatabaseName(t *testing.T) {
	cfg, err := Decode(strings.NewReader(`
database:
  dsn: "postgres://relay:secret@db:5432/relay_trader_test"
  expected_name: "relay_trader_test"
`))
	if err != nil {
		t.Fatalf("Decode returned error: %v", err)
	}
	if cfg.Database.ExpectedName != "relay_trader_test" {
		t.Fatalf("expected database name = %q", cfg.Database.ExpectedName)
	}
}

func TestDecodeRejectsDuplicateAccounts(t *testing.T) {
	_, err := Decode(strings.NewReader(`
accounts:
  - account_id: "acct-1"
    broker_id: "huaxin"
    gateway_id: "gw-1"
    stream_prefix: "relay:prod:v1:huaxin:gw-1"
  - account_id: "acct-1"
    broker_id: "huaxin"
    gateway_id: "gw-2"
    stream_prefix: "relay:prod:v1:huaxin:gw-2"
`))
	if err == nil {
		t.Fatal("expected duplicate account error")
	}
	if !strings.Contains(err.Error(), "duplicate account route") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDecodeRejectsStreamPrefixMismatch(t *testing.T) {
	_, err := Decode(strings.NewReader(`
redis:
  env: "prod"
accounts:
  - account_id: "acct-1"
    broker_id: "huaxin"
    gateway_id: "gw-1"
    stream_prefix: "relay:test:v1:huaxin:gw-1"
    enabled: true
    trading_enabled: true
`))
	if err == nil {
		t.Fatal("expected stream prefix mismatch")
	}
	if !strings.Contains(err.Error(), "does not match expected") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDecodeRejectsProductionTradingForSimulatedAccount(t *testing.T) {
	_, err := Decode(strings.NewReader(`
service:
  environment: "production"
redis:
  env: "prod"
accounts:
  - account_id: "acct-1"
    broker_id: "huaxin"
    gateway_id: "gw-1"
    stream_prefix: "relay:prod:v1:huaxin:gw-1"
    enabled: true
    trading_enabled: true
    simulated: true
`))
	if err == nil {
		t.Fatal("expected production simulated trading error")
	}
	if !strings.Contains(err.Error(), "simulated must be false") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDecodeRejectsTradingWhenAccountDisabled(t *testing.T) {
	_, err := Decode(strings.NewReader(`
accounts:
  - account_id: "acct-1"
    broker_id: "huaxin"
    gateway_id: "gw-1"
    stream_prefix: "relay:prod:v1:huaxin:gw-1"
    enabled: false
    trading_enabled: true
`))
	if err == nil {
		t.Fatal("expected disabled trading account error")
	}
	if !strings.Contains(err.Error(), "trading_enabled requires enabled=true") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDecodeRejectsInvalidLogFormat(t *testing.T) {
	_, err := Decode(strings.NewReader(`service: {log_format: xml}`))
	if err == nil {
		t.Fatal("expected invalid log format error")
	}
	if !strings.Contains(err.Error(), "invalid service.log_format") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDecodeRejectsInvalidTimezone(t *testing.T) {
	_, err := Decode(strings.NewReader(`service: {timezone: Mars/Relay}`))
	if err == nil {
		t.Fatal("expected invalid timezone error")
	}
	if !strings.Contains(err.Error(), "invalid service.timezone") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestAccountRoute(t *testing.T) {
	cfg, err := Decode(strings.NewReader(`
accounts:
  - account_id: "acct-1"
    broker_id: "huaxin"
    gateway_id: "gw-1"
    stream_prefix: "relay:prod:v1:huaxin:gw-1"
`))
	if err != nil {
		t.Fatalf("Decode returned error: %v", err)
	}
	route, ok := cfg.AccountRoute("acct-1")
	if !ok {
		t.Fatal("expected route for acct-1")
	}
	if route.StreamPrefix != "relay:prod:v1:huaxin:gw-1" {
		t.Fatalf("stream prefix = %q", route.StreamPrefix)
	}
}

func TestDecodeCanDisableAutoRefresh(t *testing.T) {
	cfg, err := Decode(strings.NewReader(`
service: {}
auto_refresh:
  enabled: false
  debounce_seconds: 1
  cooldown_seconds: 30
  timeout_seconds: 5
`))
	if err != nil {
		t.Fatalf("Decode returned error: %v", err)
	}
	if cfg.AutoRefreshEnabled() {
		t.Fatal("auto refresh should be disabled")
	}
	if cfg.AutoRefresh.CooldownSeconds != 30 {
		t.Fatalf("cooldown = %d", cfg.AutoRefresh.CooldownSeconds)
	}
}

func TestOrderEntryScheduleUsesInclusiveStartsAndExclusiveEnds(t *testing.T) {
	schedule := OrderEntryScheduleConfig{
		CounterMode: "huaxin_7x24_test",
		Timezone:    "Asia/Shanghai",
		Windows: []OrderEntryWindowConfig{
			{Start: "13:15", End: "13:25"},
			{Start: "13:30", End: "15:30"},
			{Start: "15:40", End: "17:40"},
		},
	}
	location, _ := time.LoadLocation("Asia/Shanghai")

	ready, next, err := schedule.ActiveAt(time.Date(2026, 9, 15, 13, 14, 44, 0, location))
	if err != nil || ready || next.Format(time.RFC3339) != "2026-09-15T13:15:00+08:00" {
		t.Fatalf("before window = ready %v next %s err %v", ready, next.Format(time.RFC3339), err)
	}
	ready, next, err = schedule.ActiveAt(time.Date(2026, 9, 15, 13, 15, 0, 0, location))
	if err != nil || !ready || next.Format(time.RFC3339) != "2026-09-15T13:25:00+08:00" {
		t.Fatalf("window start = ready %v next %s err %v", ready, next.Format(time.RFC3339), err)
	}
	ready, next, err = schedule.ActiveAt(time.Date(2026, 9, 15, 13, 25, 0, 0, location))
	if err != nil || ready || next.Format(time.RFC3339) != "2026-09-15T13:30:00+08:00" {
		t.Fatalf("pause start = ready %v next %s err %v", ready, next.Format(time.RFC3339), err)
	}
}

func TestDecodeRejectsOrderEntryScheduleInProduction(t *testing.T) {
	_, err := Decode(strings.NewReader(`
service:
  environment: "production"
redis:
  env: "prod"
accounts:
  - account_id: "acct-1"
    broker_id: "huaxin"
    gateway_id: "gw-1"
    stream_prefix: "relay:prod:v1:huaxin:gw-1"
    order_entry_schedule:
      counter_mode: "huaxin_7x24_test"
      windows:
        - {start: "13:15", end: "13:25"}
`))
	if err == nil || !strings.Contains(err.Error(), "only supported in the test environment") {
		t.Fatalf("production schedule error = %v", err)
	}
}
