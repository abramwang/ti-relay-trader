package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"ti-relay-trader/internal/timeutil"
)

const EnvPath = "RELAY_CONFIG_PATH"

type Mode string

const (
	ModeDocs   Mode = "docs"
	ModeAPI    Mode = "api"
	ModeWorker Mode = "worker"
)

type Config struct {
	accountProfile       string
	testReceiveOnly      bool
	allowFirstAssetQuery bool
	Service              ServiceConfig         `yaml:"service"`
	Database             DatabaseConfig        `yaml:"database"`
	Redis                RedisConfig           `yaml:"redis"`
	Market               MarketConfig          `yaml:"market"`
	Performance          PerformanceConfig     `yaml:"performance"`
	Operations           OperationsConfig      `yaml:"operations"`
	Worker               WorkerConfig          `yaml:"worker"`
	AutoRefresh          AutoRefreshConfig     `yaml:"auto_refresh"`
	Accounts             []AccountRouteConfig  `yaml:"accounts"`
	Jobs                 map[string]JobConfig  `yaml:"jobs"`
	FuturesTerminal      FuturesTerminalConfig `yaml:"futures_terminal"`
}

// Separate TEST storage with optional execution; never a securities account route.
type FuturesTerminalConfig struct {
	Database         DatabaseConfig `yaml:"database"`
	ManifestFile     string         `yaml:"manifest_file"`
	ExecutionEnabled bool           `yaml:"execution_enabled"`
}

type ServiceConfig struct {
	FuturesTestViewerURL          string      `yaml:"futures_test_viewer_url"`
	FuturesTestTradingEnabled     bool        `yaml:"futures_test_trading_enabled"`
	SecuritiesCommandRegistration bool        `yaml:"securities_command_registration"`
	PublicURL                     string      `yaml:"public_url"`
	DocsAddr                      string      `yaml:"docs_addr"`
	APIAddr                       string      `yaml:"api_addr"`
	Mode                          Mode        `yaml:"mode"`
	Environment                   Environment `yaml:"environment"`
	Timezone                      string      `yaml:"timezone"`
	LogLevel                      string      `yaml:"log_level"`
	LogFormat                     string      `yaml:"log_format"`
}

type Environment string

const (
	EnvironmentTest       Environment = "test"
	EnvironmentProduction Environment = "production"
)

type DatabaseConfig struct {
	Driver       string `yaml:"driver"`
	DSN          string `yaml:"dsn"`
	ExpectedName string `yaml:"expected_name"`
	MaxOpenConns int    `yaml:"max_open_conns"`
	MaxIdleConns int    `yaml:"max_idle_conns"`
}

type RedisConfig struct {
	ProfileSourceID string `yaml:"-" json:"-"`
	URL             string `yaml:"url"`
	Env             string `yaml:"env"`
	BrokerID        string `yaml:"broker_id"`
	GatewayID       string `yaml:"gateway_id"`
}

type MarketConfig struct {
	BaseURL             string `yaml:"base_url"`
	TimeoutSeconds      int    `yaml:"timeout_seconds"`
	SnapshotMarketLevel string `yaml:"snapshot_market_level"`
	SnapshotDataScope   string `yaml:"snapshot_data_scope"`
}

type PerformanceConfig struct {
	ProfilePublishEnabled bool    `yaml:"-" json:"-"`
	SettingsWriteEnabled  bool    `yaml:"settings_write_enabled"`
	FormulaVersion        string  `yaml:"formula_version"`
	ETFT0FrictionRate     float64 `yaml:"etf_t0_friction_rate"`
	AutoToleranceCNY      float64 `yaml:"auto_tolerance_cny"`
	AutoToleranceBP       float64 `yaml:"auto_tolerance_bp"`
	WarningToleranceCNY   float64 `yaml:"warning_tolerance_cny"`
	WarningToleranceBP    float64 `yaml:"warning_tolerance_bp"`
}

type OperationsConfig struct {
	CredentialAdminTokenEnv string `yaml:"-" json:"-"`
	ActionsWriteEnabled     bool   `yaml:"actions_write_enabled"`
	CredentialAdminEnabled  bool   `yaml:"credential_admin_enabled"`
	HeartbeatStaleSeconds   int    `yaml:"heartbeat_stale_seconds"`
	LagWarningEntries       int64  `yaml:"lag_warning_entries"`
	LagCriticalEntries      int64  `yaml:"lag_critical_entries"`
	SnapshotCacheSeconds    int    `yaml:"snapshot_cache_seconds"`
}

type WorkerConfig struct {
	EmbeddedLedgerSync    *bool  `yaml:"embedded_ledger_sync"`
	LedgerReceiptManifest string `yaml:"ledger_receipt_manifest"`
	HealthAddr            string `yaml:"health_addr"`
	HealthURL             string `yaml:"health_url"`
}

type AutoRefreshConfig struct {
	Enabled         *bool `yaml:"enabled"`
	DebounceSeconds int   `yaml:"debounce_seconds"`
	CooldownSeconds int   `yaml:"cooldown_seconds"`
	TimeoutSeconds  int   `yaml:"timeout_seconds"`
}

type AccountRouteConfig struct {
	NativeAccountID    string                    `yaml:"-" json:"-"`
	AccountID          string                    `yaml:"account_id"`
	Alias              string                    `yaml:"alias"`
	BrokerID           string                    `yaml:"broker_id"`
	GatewayID          string                    `yaml:"gateway_id"`
	StreamPrefix       string                    `yaml:"stream_prefix"`
	Enabled            bool                      `yaml:"enabled"`
	TradingEnabled     bool                      `yaml:"trading_enabled"`
	Simulated          bool                      `yaml:"simulated"`
	CounterTradeDate   bool                      `yaml:"counter_trade_date,omitempty" json:"-"`
	OrderEntrySchedule *OrderEntryScheduleConfig `yaml:"order_entry_schedule"`

	// A legacy configuration has no performance flag, unlike explicit false.
	ProfilePerformanceEnabled  *bool  `yaml:"-" json:"-"`
	ProfileDailySnapshotSource string `yaml:"-" json:"-"`
}

type OrderEntryScheduleConfig struct {
	CounterMode string                   `yaml:"counter_mode"`
	Timezone    string                   `yaml:"timezone"`
	Windows     []OrderEntryWindowConfig `yaml:"windows"`
}

type OrderEntryWindowConfig struct {
	Start string `yaml:"start"`
	End   string `yaml:"end"`
}

type JobConfig struct {
	Enabled          bool   `yaml:"enabled"`
	Schedule         string `yaml:"schedule"`
	Trigger          string `yaml:"trigger"`
	DependsOn        string `yaml:"depends_on"`
	UpstreamSchedule string `yaml:"upstream_schedule"`
	ReadyDeadline    string `yaml:"ready_deadline"`
	RetryUntil       string `yaml:"retry_until"`
}

func Load(path string) (*Config, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("config path is empty")
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open config: %w", err)
	}
	defer file.Close()

	cfg, err := Decode(file)
	if err != nil {
		return nil, fmt.Errorf("decode config %s: %w", path, err)
	}
	return cfg, nil
}

func LoadFromEnv() (*Config, bool, error) {
	path := strings.TrimSpace(os.Getenv(EnvPath))
	if path == "" {
		cfg := Default()
		return &cfg, false, nil
	}
	cfg, err := Load(path)
	return cfg, true, err
}

func Decode(reader io.Reader) (*Config, error) {
	var cfg Config
	decoder := yaml.NewDecoder(reader)
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		return nil, err
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func Default() Config {
	cfg := Config{}
	cfg.ApplyDefaults()
	return cfg
}

func (cfg *Config) ApplyDefaults() {
	if cfg.Service.PublicURL == "" {
		cfg.Service.PublicURL = "http://relay-trader.quantstage.com"
	}
	if cfg.Service.DocsAddr == "" {
		cfg.Service.DocsAddr = "0.0.0.0:9092"
	}
	if cfg.Service.APIAddr == "" {
		cfg.Service.APIAddr = "0.0.0.0:9092"
	}
	if cfg.Service.Mode == "" {
		cfg.Service.Mode = ModeDocs
	}
	if cfg.Service.Environment == "" {
		cfg.Service.Environment = EnvironmentTest
	}
	cfg.Service.Timezone = strings.TrimSpace(cfg.Service.Timezone)
	if cfg.Service.Timezone == "" {
		cfg.Service.Timezone = timeutil.LocationName
	}
	if cfg.Service.LogLevel == "" {
		cfg.Service.LogLevel = "info"
	}
	if cfg.Service.LogFormat == "" {
		cfg.Service.LogFormat = "json"
	}
	if cfg.Database.Driver == "" {
		cfg.Database.Driver = "postgres"
	}
	if cfg.Database.MaxOpenConns == 0 {
		cfg.Database.MaxOpenConns = 16
	}
	if cfg.Database.MaxIdleConns == 0 {
		cfg.Database.MaxIdleConns = 4
	}
	if cfg.Market.BaseURL == "" {
		cfg.Market.BaseURL = "http://meridian-data.quantstage.com"
	}
	if cfg.Market.TimeoutSeconds == 0 {
		cfg.Market.TimeoutSeconds = 15
	}
	if cfg.Market.SnapshotMarketLevel == "" {
		cfg.Market.SnapshotMarketLevel = "level1"
	}
	if cfg.Market.SnapshotDataScope == "" {
		cfg.Market.SnapshotDataScope = "realtime"
	}
	if cfg.Performance.FormulaVersion == "" {
		cfg.Performance.FormulaVersion = "performance_economic_nav.v2.7"
	}
	if cfg.Performance.ETFT0FrictionRate == 0 {
		cfg.Performance.ETFT0FrictionRate = 0.0015
	}
	if cfg.Performance.AutoToleranceCNY == 0 {
		cfg.Performance.AutoToleranceCNY = 50
	}
	if cfg.Performance.AutoToleranceBP == 0 {
		cfg.Performance.AutoToleranceBP = 0.1
	}
	if cfg.Performance.WarningToleranceCNY == 0 {
		cfg.Performance.WarningToleranceCNY = 500
	}
	if cfg.Performance.WarningToleranceBP == 0 {
		cfg.Performance.WarningToleranceBP = 1
	}
	if cfg.Operations.HeartbeatStaleSeconds == 0 {
		cfg.Operations.HeartbeatStaleSeconds = 30
	}
	if cfg.Operations.LagWarningEntries == 0 {
		cfg.Operations.LagWarningEntries = 500
	}
	if cfg.Operations.LagCriticalEntries == 0 {
		cfg.Operations.LagCriticalEntries = 5000
	}
	if cfg.Operations.SnapshotCacheSeconds == 0 {
		cfg.Operations.SnapshotCacheSeconds = 5
	}
	if cfg.Worker.HealthAddr == "" {
		cfg.Worker.HealthAddr = "127.0.0.1:19092"
	}
	if cfg.Worker.HealthURL == "" {
		cfg.Worker.HealthURL = "http://127.0.0.1:19092/readyz"
	}
	if cfg.AutoRefresh.DebounceSeconds == 0 {
		cfg.AutoRefresh.DebounceSeconds = 2
	}
	if cfg.AutoRefresh.CooldownSeconds == 0 {
		cfg.AutoRefresh.CooldownSeconds = 20
	}
	if cfg.AutoRefresh.TimeoutSeconds == 0 {
		cfg.AutoRefresh.TimeoutSeconds = 10
	}
	if cfg.Jobs == nil {
		cfg.Jobs = map[string]JobConfig{}
	}
	for index := range cfg.Accounts {
		schedule := cfg.Accounts[index].OrderEntrySchedule
		if schedule != nil && strings.TrimSpace(schedule.Timezone) == "" {
			schedule.Timezone = cfg.Service.Timezone
		}
	}
}

func (cfg Config) Validate() error {
	if cfg.Service.FuturesTestTradingEnabled && cfg.Service.FuturesTestViewerURL == "" {
		return errors.New("futures TEST trading mount requires an explicit viewer URL")
	}
	if cfg.Service.FuturesTestViewerURL != "" {
		u, err := ParseFuturesTestViewerURL(cfg.Service.FuturesTestViewerURL)
		if err != nil {
			return err
		}
		for _, addr := range []string{cfg.Service.DocsAddr, cfg.Service.APIAddr} {
			_, port, _ := net.SplitHostPort(addr)
			if port == u.Port() {
				return errors.New("futures TEST viewer must use a separate local port")
			}
		}
	}
	if cfg.Service.SecuritiesCommandRegistration && !cfg.ValidSecuritiesRegistrationScope() {
		return errors.New("securities registration requires a matching TEST database or a dedicated production API profile")
	}
	if cfg.FuturesTerminal.ExecutionEnabled && (cfg.FuturesTerminal.ManifestFile == "" || !strings.HasSuffix(cfg.FuturesTerminal.Database.ExpectedName, "_test")) {
		return errors.New("futures execution requires an explicit TEST manifest and an independent _test database")
	}
	if cfg.FuturesTerminal.ManifestFile != "" {
		if cfg.Service.Environment != EnvironmentTest || cfg.Redis.Env != "test" {
			return errors.New("futures_terminal currently requires TEST")
		}
		db, err := pgx.ParseConfig(cfg.FuturesTerminal.Database.DSN)
		if err != nil || cfg.FuturesTerminal.Database.ExpectedName == "" || db.Database != cfg.FuturesTerminal.Database.ExpectedName || db.Database == cfg.Database.ExpectedName {
			return errors.New("futures_terminal requires a named, separate observation database")
		}
	}
	if !cfg.Service.Mode.Valid() {
		return fmt.Errorf("invalid service.mode %q", cfg.Service.Mode)
	}
	if !cfg.Service.Environment.Valid() {
		return fmt.Errorf("invalid service.environment %q", cfg.Service.Environment)
	}
	if _, err := time.LoadLocation(cfg.Service.Timezone); err != nil {
		return fmt.Errorf("invalid service.timezone %q: %w", cfg.Service.Timezone, err)
	}
	if !validLogLevel(cfg.Service.LogLevel) {
		return fmt.Errorf("invalid service.log_level %q", cfg.Service.LogLevel)
	}
	if !validLogFormat(cfg.Service.LogFormat) {
		return fmt.Errorf("invalid service.log_format %q", cfg.Service.LogFormat)
	}
	if cfg.Database.MaxIdleConns > cfg.Database.MaxOpenConns {
		return fmt.Errorf("database.max_idle_conns must be <= max_open_conns")
	}
	if strings.TrimSpace(cfg.Database.DSN) != "" {
		expectedName := strings.TrimSpace(cfg.Database.ExpectedName)
		if expectedName == "" {
			return errors.New("database.expected_name is required when database.dsn is configured")
		}
		databaseConfig, err := pgx.ParseConfig(cfg.Database.DSN)
		if err != nil {
			return errors.New("database.dsn is invalid")
		}
		actualName := strings.TrimSpace(databaseConfig.Database)
		if actualName != expectedName {
			return fmt.Errorf("database DSN targets %q, expected database.expected_name %q", actualName, expectedName)
		}
	}
	if strings.TrimSpace(cfg.Market.BaseURL) == "" {
		return fmt.Errorf("market.base_url is required")
	}
	if cfg.Market.TimeoutSeconds < 0 {
		return fmt.Errorf("market.timeout_seconds must be non-negative")
	}
	if strings.TrimSpace(cfg.Performance.FormulaVersion) == "" {
		return fmt.Errorf("performance.formula_version is required")
	}
	if cfg.Performance.ETFT0FrictionRate < 0 || cfg.Performance.ETFT0FrictionRate > 1 {
		return fmt.Errorf("performance.etf_t0_friction_rate must be between 0 and 1")
	}
	if cfg.Performance.AutoToleranceCNY < 0 || cfg.Performance.AutoToleranceBP < 0 {
		return fmt.Errorf("performance auto tolerances must be non-negative")
	}
	if cfg.Performance.WarningToleranceCNY < cfg.Performance.AutoToleranceCNY ||
		cfg.Performance.WarningToleranceBP < cfg.Performance.AutoToleranceBP {
		return fmt.Errorf("performance warning tolerances must be >= auto tolerances")
	}
	if cfg.Operations.HeartbeatStaleSeconds < 1 {
		return fmt.Errorf("operations.heartbeat_stale_seconds must be positive")
	}
	if cfg.Operations.LagWarningEntries < 0 || cfg.Operations.LagCriticalEntries < 0 {
		return fmt.Errorf("operations lag thresholds must be non-negative")
	}
	if cfg.Operations.LagCriticalEntries < cfg.Operations.LagWarningEntries {
		return fmt.Errorf("operations.lag_critical_entries must be >= lag_warning_entries")
	}
	if cfg.Operations.SnapshotCacheSeconds < 1 {
		return fmt.Errorf("operations.snapshot_cache_seconds must be positive")
	}
	if strings.TrimSpace(cfg.Worker.HealthAddr) == "" {
		return errors.New("worker.health_addr is required")
	}
	healthHost, _, err := net.SplitHostPort(cfg.Worker.HealthAddr)
	if err != nil || !isLoopbackHost(healthHost) {
		return errors.New("worker.health_addr must use a loopback host and explicit port")
	}
	if strings.TrimSpace(cfg.Worker.HealthURL) == "" {
		return errors.New("worker.health_url is required")
	}
	healthURL, err := url.Parse(strings.TrimSpace(cfg.Worker.HealthURL))
	if err != nil || healthURL.Scheme != "http" || healthURL.Host == "" {
		return errors.New("worker.health_url must be a valid http URL")
	}
	healthURLHost := healthURL.Hostname()
	if !isLoopbackHost(healthURLHost) {
		return errors.New("worker.health_url must use a loopback host")
	}
	if healthURL.Path != "/readyz" {
		return errors.New("worker.health_url path must be /readyz")
	}
	if cfg.AutoRefresh.DebounceSeconds < 0 {
		return fmt.Errorf("auto_refresh.debounce_seconds must be non-negative")
	}
	if cfg.AutoRefresh.CooldownSeconds < 0 {
		return fmt.Errorf("auto_refresh.cooldown_seconds must be non-negative")
	}
	if cfg.AutoRefresh.TimeoutSeconds < 0 {
		return fmt.Errorf("auto_refresh.timeout_seconds must be non-negative")
	}

	seenAccounts := make(map[string]struct{}, len(cfg.Accounts))
	for i, account := range cfg.Accounts {
		if strings.TrimSpace(account.AccountID) == "" {
			return fmt.Errorf("accounts[%d].account_id is required", i)
		}
		if _, ok := seenAccounts[account.AccountID]; ok {
			return fmt.Errorf("duplicate account route for account_id %q", account.AccountID)
		}
		seenAccounts[account.AccountID] = struct{}{}
		if err := validateAccountRoute(i, account, cfg.Service.Environment, cfg.Redis.Env); err != nil {
			return err
		}
	}

	return nil
}

// A legacy YAML file cannot set accountProfile. Production registration is
// staged internally only; the catalog does not enable it or grant trading.
func (cfg Config) ValidSecuritiesRegistrationScope() bool {
	if cfg.testReceiveOnly {
		return false
	}
	name := cfg.Database.ExpectedName
	if cfg.Service.Environment == EnvironmentTest {
		return cfg.Redis.Env == "test" && strings.HasSuffix(name, "_test")
	}
	return cfg.Service.Environment == EnvironmentProduction && cfg.Service.Mode == ModeAPI &&
		cfg.accountProfile != "" && cfg.Redis.ProfileSourceID != "" && cfg.Redis.Env == "prod" &&
		name != "" && !strings.HasSuffix(strings.ToLower(name), "_test")
}

func validateAccountRoute(i int, account AccountRouteConfig, environment Environment, redisEnv string) error {
	if strings.TrimSpace(account.BrokerID) == "" {
		return fmt.Errorf("accounts[%d].broker_id is required", i)
	}
	if strings.TrimSpace(account.GatewayID) == "" {
		return fmt.Errorf("accounts[%d].gateway_id is required", i)
	}
	if strings.TrimSpace(account.StreamPrefix) == "" {
		return fmt.Errorf("accounts[%d].stream_prefix is required", i)
	}
	if account.TradingEnabled && !account.Enabled {
		return fmt.Errorf("accounts[%d].trading_enabled requires enabled=true", i)
	}
	if environment == EnvironmentProduction && account.TradingEnabled && account.Simulated {
		return fmt.Errorf("accounts[%d].simulated must be false when production trading is enabled", i)
	}
	if account.CounterTradeDate && (environment != EnvironmentTest || account.BrokerID != "huaxin" || account.GatewayID != account.AccountID || account.OrderEntrySchedule != nil) {
		return fmt.Errorf("accounts[%d].counter_trade_date requires a dedicated Huaxin TEST account without a wall-clock schedule", i)
	}
	if account.OrderEntrySchedule != nil {
		if environment != EnvironmentTest {
			return fmt.Errorf("accounts[%d].order_entry_schedule is only supported in the test environment", i)
		}
		if err := validateOrderEntrySchedule(*account.OrderEntrySchedule); err != nil {
			return fmt.Errorf("accounts[%d].order_entry_schedule: %w", i, err)
		}
	}
	if expected := streamPrefixForAccount(redisEnv, account); expected != "" && account.StreamPrefix != expected {
		return fmt.Errorf("accounts[%d].stream_prefix %q does not match expected %q", i, account.StreamPrefix, expected)
	}
	return nil
}

// This is an optional read-only HTTP mount, never a production futures route.
func ParseFuturesTestViewerURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("invalid futures TEST viewer URL")
	}
	ip := net.ParseIP(u.Hostname())
	port, portErr := strconv.Atoi(u.Port())
	if u.Scheme != "http" || ip == nil || !ip.IsLoopback() || portErr != nil || port < 1 || port > 65535 ||
		u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("futures TEST viewer requires an HTTP loopback IP and explicit port, without credentials or path")
	}
	return u, nil
}

func validateOrderEntrySchedule(schedule OrderEntryScheduleConfig) error {
	if strings.TrimSpace(schedule.CounterMode) == "" {
		return errors.New("counter_mode is required")
	}
	if _, err := time.LoadLocation(strings.TrimSpace(schedule.Timezone)); err != nil {
		return fmt.Errorf("invalid timezone %q: %w", schedule.Timezone, err)
	}
	if len(schedule.Windows) == 0 {
		return errors.New("at least one window is required")
	}
	previousEnd := -1
	for index, window := range schedule.Windows {
		start, err := clockMinute(window.Start)
		if err != nil {
			return fmt.Errorf("windows[%d].start: %w", index, err)
		}
		end, err := clockMinute(window.End)
		if err != nil {
			return fmt.Errorf("windows[%d].end: %w", index, err)
		}
		if start >= end {
			return fmt.Errorf("windows[%d] start must be before end", index)
		}
		if start < previousEnd {
			return fmt.Errorf("windows[%d] overlaps or is out of order", index)
		}
		previousEnd = end
	}
	return nil
}

func clockMinute(value string) (int, error) {
	parsed, err := time.Parse("15:04", strings.TrimSpace(value))
	if err != nil {
		return 0, errors.New("must use HH:MM")
	}
	return parsed.Hour()*60 + parsed.Minute(), nil
}

// ActiveAt evaluates a configured daily test-counter order-entry schedule.
// Window starts are inclusive and ends are exclusive.
func (schedule OrderEntryScheduleConfig) ActiveAt(now time.Time) (bool, time.Time, error) {
	if err := validateOrderEntrySchedule(schedule); err != nil {
		return false, time.Time{}, err
	}
	location, _ := time.LoadLocation(strings.TrimSpace(schedule.Timezone))
	localNow := now.In(location)
	dayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, location)
	var next time.Time
	for _, window := range schedule.Windows {
		startMinute, _ := clockMinute(window.Start)
		endMinute, _ := clockMinute(window.End)
		start := dayStart.Add(time.Duration(startMinute) * time.Minute)
		end := dayStart.Add(time.Duration(endMinute) * time.Minute)
		if !localNow.Before(start) && localNow.Before(end) {
			return true, end, nil
		}
		if localNow.Before(start) && (next.IsZero() || start.Before(next)) {
			next = start
		}
	}
	if next.IsZero() {
		firstStart, _ := clockMinute(schedule.Windows[0].Start)
		next = dayStart.Add(24*time.Hour + time.Duration(firstStart)*time.Minute)
	}
	return false, next, nil
}

func (cfg Config) EmbeddedLedgerSyncEnabled() bool {
	return cfg.Worker.EmbeddedLedgerSync == nil || *cfg.Worker.EmbeddedLedgerSync
}

func isLoopbackHost(host string) bool {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (mode Mode) Valid() bool {
	switch mode {
	case ModeDocs, ModeAPI, ModeWorker:
		return true
	default:
		return false
	}
}

func (environment Environment) Valid() bool {
	switch environment {
	case EnvironmentTest, EnvironmentProduction:
		return true
	default:
		return false
	}
}

func (cfg Config) AccountRoute(accountID string) (AccountRouteConfig, bool) {
	for _, account := range cfg.Accounts {
		if account.AccountID == accountID {
			return account, true
		}
	}
	return AccountRouteConfig{}, false
}

func (cfg Config) AutoRefreshEnabled() bool {
	return cfg.AutoRefresh.Enabled == nil || *cfg.AutoRefresh.Enabled
}

func validLogLevel(level string) bool {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug", "info", "warn", "warning", "error":
		return true
	default:
		return false
	}
}

func validLogFormat(format string) bool {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "json", "text":
		return true
	default:
		return false
	}
}

func streamPrefixForAccount(redisEnv string, account AccountRouteConfig) string {
	redisEnv = strings.TrimSpace(redisEnv)
	brokerID := strings.TrimSpace(account.BrokerID)
	gatewayID := strings.TrimSpace(account.GatewayID)
	if redisEnv == "" || brokerID == "" || gatewayID == "" {
		return ""
	}
	return fmt.Sprintf("relay:%s:v1:%s:%s", redisEnv, brokerID, gatewayID)
}
