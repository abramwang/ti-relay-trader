package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"gopkg.in/yaml.v3"

	"ti-relay-trader/internal/timeutil"
)

type AssetClass string

const (
	AssetSecurities AssetClass = "securities"
	AssetFutures    AssetClass = "futures"
)

// AccountBinding contains no connection secrets. Never infer the scope from
// Simulated: a TEST account may use a production-mode broker API.
type AccountBinding struct {
	AccountRouteConfig    `yaml:",inline"`
	BrokerAccountID       string      `yaml:"broker_account_id,omitempty" json:"-"`
	Environment           Environment `yaml:"environment"`
	AssetClass            AssetClass  `yaml:"asset_class"`
	RedisProfile          string      `yaml:"redis_profile"`
	PerformanceEnabled    bool        `yaml:"performance_enabled"`
	DailySnapshotsEnabled bool        `yaml:"daily_snapshots_enabled,omitempty"`
}

type RouteProfile struct {
	TestReceiveOnly           bool           `yaml:"test_receive_only,omitempty"`
	AllowFirstAssetQuery      bool           `yaml:"allow_first_asset_query,omitempty"`
	SourceID                  string         `yaml:"source_id" json:"-"`
	Environment               Environment    `yaml:"environment"`
	AssetClass                AssetClass     `yaml:"asset_class"`
	URL                       string         `yaml:"url" json:"-"`
	Database                  DatabaseConfig `yaml:"database" json:"-"`
	WorkerHealthAddr          string         `yaml:"worker_health_addr" json:"-"`
	CredentialAdminTokenEnv   string         `yaml:"credential_admin_token_env" json:"-"`
	PerformancePublishEnabled bool           `yaml:"performance_publish_enabled"`
}

// Keep the mixed catalog separate from Config: single-connection services must
// fail to load it until publishers, consumers and ledger reads are all scoped.
type AccountRoutes struct {
	accounts map[string]AccountBinding
	profiles map[string]RouteProfile
}

func (env Environment) ProtocolEnv() (string, error) {
	switch env {
	case EnvironmentProduction:
		return "prod", nil
	case EnvironmentTest:
		return "test", nil
	default:
		return "", fmt.Errorf("unsupported Relay environment %q", env)
	}
}

var routeToken = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,127}$`)
var profileAdminEnv = regexp.MustCompile(`^RELAY_[A-Z0-9_]+_CREDENTIAL_ADMIN_TOKEN$`)

type routeDocument struct {
	Profiles map[string]RouteProfile `yaml:"redis_profiles"`
	Accounts []AccountBinding        `yaml:"accounts"`
}

func DecodeAccountRoutes(r io.Reader) (*AccountRoutes, error) {
	var doc routeDocument
	decoder := yaml.NewDecoder(r)
	decoder.KnownFields(true)
	if err := decoder.Decode(&doc); err != nil {
		// YAML type errors may quote values from a private configuration.
		return nil, errors.New("invalid account routing YAML: check field names, types and duplicate keys")
	}
	if decoder.Decode(new(any)) != io.EOF || len(doc.Profiles) == 0 || len(doc.Accounts) == 0 {
		return nil, errors.New("one routing document with redis_profiles and accounts is required")
	}
	return doc.validate()
}

func (doc routeDocument) validate() (*AccountRoutes, error) {
	if err := validateRouteProfiles(doc.Profiles); err != nil {
		return nil, err
	}

	out := &AccountRoutes{accounts: make(map[string]AccountBinding), profiles: doc.Profiles}
	owners := make(map[string]string)
	type nativeKey struct {
		env        Environment
		broker, id string
	}
	identities := make(map[nativeKey]int)
	for i, a := range doc.Accounts {
		if !routeToken.MatchString(a.AccountID) || !routeToken.MatchString(a.BrokerID) || !routeToken.MatchString(a.GatewayID) {
			return nil, fmt.Errorf("accounts[%d]: invalid account_id, broker_id or gateway_id", i)
		}
		if _, exists := out.accounts[a.AccountID]; exists {
			return nil, fmt.Errorf("accounts[%d]: duplicate account_id across routes", i)
		}
		p, ok := doc.Profiles[a.RedisProfile]
		if !ok || p.Environment != a.Environment || p.AssetClass != a.AssetClass {
			return nil, fmt.Errorf("accounts[%d]: redis_profile must exist and match environment and asset_class", i)
		}
		if p.TestReceiveOnly && (a.TradingEnabled || a.BrokerID != "huaxin") {
			return nil, fmt.Errorf("accounts[%d]: test receipt worker requires non-trading Huaxin accounts", i)
		}
		if a.BrokerAccountID != "" && (a.AssetClass != AssetSecurities || a.BrokerID != "huaxin" || !routeToken.MatchString(a.BrokerAccountID)) {
			return nil, fmt.Errorf("accounts[%d]: invalid Huaxin broker_account_id", i)
		}
		// Both the logical and native ID must resolve to at most one account.
		for _, id := range []string{a.AccountID, a.BrokerAccountID} {
			if id == "" {
				continue
			}
			key := nativeKey{a.Environment, a.BrokerID, id}
			if owner, exists := identities[key]; exists && owner != i {
				return nil, fmt.Errorf("accounts[%d]: ambiguous broker account mapping", i)
			}
			identities[key] = i
		}
		if a.PerformanceEnabled && (!a.Enabled || a.Simulated || a.Environment != EnvironmentProduction || a.AssetClass != AssetSecurities) {
			return nil, fmt.Errorf("accounts[%d]: performance_enabled requires enabled non-simulated production securities", i)
		}
		if a.DailySnapshotsEnabled && (!p.TestReceiveOnly || !a.Enabled || a.Environment != EnvironmentTest || a.AssetClass != AssetSecurities ||
			a.BrokerID != "huaxin" || a.GatewayID != a.AccountID || a.CounterTradeDate) {
			return nil, fmt.Errorf("accounts[%d]: daily_snapshots_enabled requires an enabled ordinary Huaxin TEST account", i)
		}
		if a.OrderEntrySchedule != nil && strings.TrimSpace(a.OrderEntrySchedule.Timezone) == "" {
			a.OrderEntrySchedule.Timezone = timeutil.LocationName
		}
		env, err := a.Environment.ProtocolEnv()
		if err != nil {
			return nil, err
		}
		expected := streamPrefixForAccount(env, a.AccountRouteConfig)
		if a.StreamPrefix != "" && a.StreamPrefix != expected {
			return nil, fmt.Errorf("accounts[%d]: stream_prefix disagrees with account binding", i)
		}
		a.StreamPrefix = expected
		if err := validateAccountRoute(i, a.AccountRouteConfig, a.Environment, env); err != nil {
			return nil, err
		}
		if owner, exists := owners[expected]; exists && owner != a.RedisProfile {
			return nil, fmt.Errorf("accounts[%d]: stream prefix has multiple profile owners", i)
		}
		owners[expected] = a.RedisProfile
		out.accounts[a.AccountID] = a
	}
	return out, nil
}

type LegacySecuritiesSummary struct {
	Configured            int  `json:"configured"`
	Enabled               int  `json:"enabled"`
	LegacyTradingEnabled  int  `json:"legacy_trading_enabled"`
	Gateways              int  `json:"gateways"`
	LegacyEmbeddedSync    bool `json:"legacy_embedded_sync"`
	LegacyReceiptManifest bool `json:"legacy_receipt_manifest"`
}

// CheckLegacySecuritiesPair compares the existing portal and paper ledgers
// before any source ID, worker address or native mapping is assigned. Never
// return a runnable catalog or copy credentials into the report.
func CheckLegacySecuritiesPair(live, paper io.Reader) (map[Environment]LegacySecuritiesSummary, error) {
	doc := routeDocument{Profiles: make(map[string]RouteProfile)}
	result := make(map[Environment]LegacySecuritiesSummary)
	for _, input := range []struct {
		env    Environment
		reader io.Reader
	}{{EnvironmentProduction, live}, {EnvironmentTest, paper}} {
		var cfg Config
		decoder := yaml.NewDecoder(input.reader)
		decoder.KnownFields(true)
		protocol, _ := input.env.ProtocolEnv()
		if decoder.Decode(&cfg) != nil || decoder.Decode(new(any)) != io.EOF ||
			cfg.Service.Environment != input.env || cfg.Redis.Env != protocol || len(cfg.Accounts) == 0 {
			return nil, fmt.Errorf("one explicit %s service, matching Redis env and securities accounts required", input.env)
		}
		cfg.ApplyDefaults()
		if cfg.Validate() != nil {
			return nil, fmt.Errorf("invalid %s service configuration", input.env)
		}
		name := string(input.env)
		doc.Profiles[name] = RouteProfile{
			Environment: input.env, AssetClass: AssetSecurities, URL: cfg.Redis.URL, Database: cfg.Database,
		}
		gateways := make(map[string]bool)
		summary := LegacySecuritiesSummary{Configured: len(cfg.Accounts), LegacyEmbeddedSync: cfg.EmbeddedLedgerSyncEnabled(),
			LegacyReceiptManifest: cfg.Worker.LedgerReceiptManifest != ""}
		for _, a := range cfg.Accounts {
			gateways[a.StreamPrefix] = true
			if a.Enabled {
				summary.Enabled++
			}
			if a.TradingEnabled {
				summary.LegacyTradingEnabled++
			}
			doc.Accounts = append(doc.Accounts, AccountBinding{
				AccountRouteConfig: a, Environment: input.env, AssetClass: AssetSecurities, RedisProfile: name,
			})
		}
		summary.Gateways = len(gateways)
		result[input.env] = summary
	}
	if _, err := doc.validate(); err != nil {
		return nil, err
	}
	return result, nil
}

func validateRouteProfiles(profiles map[string]RouteProfile) error {
	endpoints := make(map[string]Environment)
	databases := make(map[string]bool)
	tokens := make(map[string]bool)
	workers := make(map[string]bool)
	sources := make(map[string]string)
	sourceByDB := make(map[string]string)
	for name, p := range profiles {
		if !routeToken.MatchString(name) || !p.Environment.Valid() || (p.AssetClass != AssetSecurities && p.AssetClass != AssetFutures) {
			return errors.New("invalid redis_profiles key, environment or asset_class")
		}
		if p.AllowFirstAssetQuery && !p.TestReceiveOnly {
			return errors.New("allow_first_asset_query requires test_receive_only")
		}
		if p.TestReceiveOnly && (p.Environment != EnvironmentTest || p.AssetClass != AssetSecurities ||
			p.CredentialAdminTokenEnv != "" || p.WorkerHealthAddr == "" || p.SourceID == "") {
			return errors.New("test_receive_only requires a dedicated TEST securities worker without credential administration")
		}
		if addr := p.WorkerHealthAddr; addr != "" {
			if p.AssetClass != AssetSecurities || !validProfileAddress(addr) || workers[addr] {
				return fmt.Errorf("redis_profiles.%s: require a distinct securities worker loopback address", name)
			}
			workers[addr] = true
		}
		if p.PerformancePublishEnabled && (p.AssetClass != AssetSecurities || p.Environment != EnvironmentProduction) {
			return fmt.Errorf("redis_profiles.%s: performance publication requires production securities", name)
		}
		if key := p.CredentialAdminTokenEnv; key != "" {
			if p.AssetClass != AssetSecurities || !profileAdminEnv.MatchString(key) || tokens[key] {
				return fmt.Errorf("redis_profiles.%s: require a distinct RELAY_<GROUP>_CREDENTIAL_ADMIN_TOKEN variable", name)
			}
			tokens[key] = true
		}
		// Compare the Redis instance, not the URL (password, TLS and DB number
		// cannot isolate two environments on the same instance).
		u, err := url.Parse(p.URL)
		if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("redis_profiles.%s: invalid Redis URL", name)
		}
		opt, err := redis.ParseURL(p.URL)
		if err != nil {
			return fmt.Errorf("redis_profiles.%s: invalid Redis URL", name)
		}
		host, port, err := net.SplitHostPort(opt.Addr)
		n, portErr := strconv.ParseUint(port, 10, 16)
		host = strings.TrimSuffix(strings.ToLower(host), ".")
		if err != nil || portErr != nil || host == "" || n == 0 || opt.DB < 0 {
			return fmt.Errorf("redis_profiles.%s: invalid Redis address", name)
		}
		if ip := net.ParseIP(host); ip != nil {
			host = ip.String()
			if ip.IsLoopback() {
				host = "localhost"
			}
		}
		endpoint := net.JoinHostPort(host, strconv.Itoa(int(n)))
		if p.SourceID != "" {
			dbKey := endpoint + "/" + strconv.Itoa(opt.DB)
			if p.AssetClass != AssetSecurities || !routeToken.MatchString(p.SourceID) ||
				(sources[p.SourceID] != "" && sources[p.SourceID] != dbKey) ||
				(sourceByDB[dbKey] != "" && sourceByDB[dbKey] != p.SourceID) {
				return fmt.Errorf("redis_profiles.%s: require one stable source_id per securities Redis database", name)
			}
			sources[p.SourceID], sourceByDB[dbKey] = dbKey, p.SourceID
		}
		if other, exists := endpoints[endpoint]; exists && other != p.Environment {
			return errors.New("production and test cannot share a Redis endpoint")
		}
		endpoints[endpoint] = p.Environment

		db := p.Database
		dsn, err := url.Parse(db.DSN)
		if err != nil || (dsn.Scheme != "postgres" && dsn.Scheme != "postgresql") || dsn.Hostname() == "" ||
			!routeToken.MatchString(db.ExpectedName) || dsn.Path != "/"+db.ExpectedName ||
			(db.Driver != "" && db.Driver != "postgres") ||
			strings.HasSuffix(strings.ToLower(db.ExpectedName), "_test") != (p.Environment == EnvironmentTest) {
			return fmt.Errorf("redis_profiles.%s: require a named PostgreSQL database with matching environment (_test for test only)", name)
		}
		parsed, err := pgx.ParseConfig(db.DSN)
		if err != nil || parsed.Database != db.ExpectedName {
			return fmt.Errorf("redis_profiles.%s: invalid DSN or database name mismatch", name)
		}
		if databases[db.ExpectedName] {
			return errors.New("each profile requires a separate named ledger database")
		}
		databases[db.ExpectedName] = true
	}
	return nil
}

// Resolve never falls back to a default route. A binding is not trading permission.
func (routes *AccountRoutes) Resolve(accountID string) (AccountBinding, RouteProfile, bool) {
	binding, ok := routes.accounts[accountID]
	if !ok {
		return AccountBinding{}, RouteProfile{}, false
	}
	if schedule := binding.OrderEntrySchedule; schedule != nil {
		cloned := *schedule
		cloned.Windows = append([]OrderEntryWindowConfig(nil), schedule.Windows...)
		binding.OrderEntrySchedule = &cloned
	}
	return binding, routes.profiles[binding.RedisProfile], true
}

func (routes *AccountRoutes) AccountIDs() []string {
	ids := make([]string, 0, len(routes.accounts))
	for id := range routes.accounts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// AccountProfile is set only by projection from a validated catalog. It is not
// a switch that a legacy YAML configuration can use to select another scope.
func (cfg Config) AccountProfile() string { return cfg.accountProfile }

// TestReceiveOnly cannot be selected by legacy service YAML or projected as an API.
func (cfg Config) TestReceiveOnly() bool { return cfg.testReceiveOnly }

// A new TEST receiver can be provisioned before there is a reply to import.
func (cfg Config) AllowFirstAssetQuery() bool {
	return cfg.testReceiveOnly && cfg.allowFirstAssetQuery && len(cfg.Accounts) == 1
}

// SecuritiesWorkerConfig projects exactly one connection and its accounts.
// Disabled accounts remain in the receiver to collect late broker outputs.
func (routes *AccountRoutes) SecuritiesWorkerConfig(name, healthAddr string) (Config, error) {
	return routes.securitiesConfig(name, healthAddr, ModeWorker)
}

// Project only the explicitly selected group, with its declared worker address.
// A review never falls back to the first group or an API default.
func (routes *AccountRoutes) SecuritiesReviewConfig(name string) (Config, error) {
	return routes.SecuritiesWorkerConfig(name, routes.profiles[name].WorkerHealthAddr)
}

// ProfileJobAccount deliberately ignores trading permission: a paused
// production account can still participate in performance reporting.
func (cfg Config) ProfileJobAccount(id string, performance bool) (AccountRouteConfig, bool) {
	a, ok := cfg.AccountRoute(id)
	if cfg.Service.Environment == EnvironmentTest {
		return a, ok && !performance && a.ProfileDailySnapshotSource != "" && a.Enabled && !a.CounterTradeDate &&
			a.BrokerID == "huaxin" && a.AccountID == a.GatewayID && a.StreamPrefix == "relay:test:v1:huaxin:"+id &&
			cfg.Redis.Env == "test" && cfg.Redis.ProfileSourceID != "" && strings.HasSuffix(strings.ToLower(cfg.Database.ExpectedName), "_test")
	}
	return a, ok && cfg.Service.Environment == EnvironmentProduction && a.Enabled && !a.Simulated &&
		(!performance || (a.ProfilePerformanceEnabled != nil && *a.ProfilePerformanceEnabled))
}

func validProfileAddress(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	n, portErr := strconv.ParseUint(port, 10, 16)
	return err == nil && isLoopbackHost(host) && portErr == nil && n != 0
}

// SecuritiesAPIConfigs never projects futures accounts or accepts an implicit
// default worker. Each group gets its own pool, publisher and health target.
func (routes *AccountRoutes) SecuritiesAPIConfigs() ([]Config, error) {
	var configs []Config
	seen := make(map[string]bool)
	for _, id := range routes.AccountIDs() {
		a := routes.accounts[id]
		if a.AssetClass != AssetSecurities || seen[a.RedisProfile] {
			continue
		}
		seen[a.RedisProfile] = true
		p := routes.profiles[a.RedisProfile]
		cfg, err := routes.securitiesConfig(a.RedisProfile, p.WorkerHealthAddr, ModeAPI)
		if err != nil {
			return nil, err
		}
		configs = append(configs, cfg)
	}
	if len(configs) == 0 {
		return nil, errors.New("no securities accounts in routing catalog")
	}
	return configs, nil
}

func (routes *AccountRoutes) securitiesConfig(name, healthAddr string, mode Mode) (Config, error) {
	p, ok := routes.profiles[name]
	if p.TestReceiveOnly && mode != ModeWorker {
		return Config{}, errors.New("receipt-only profile cannot serve a securities API")
	}
	if !ok || p.AssetClass != AssetSecurities {
		return Config{}, errors.New("a known securities profile is required for relay-worker")
	}
	if p.SourceID == "" {
		return Config{}, fmt.Errorf("profile %s requires a stable Redis source_id", name)
	}
	if !validProfileAddress(healthAddr) || (p.WorkerHealthAddr != "" && healthAddr != p.WorkerHealthAddr) {
		return Config{}, fmt.Errorf("profile %s requires a matching loopback worker address and port", name)
	}
	env, err := p.Environment.ProtocolEnv()
	if err != nil {
		return Config{}, err
	}
	// Do not inherit a default account, Redis URL, jobs or automatic queries.
	cfg := Config{
		accountProfile:       name,
		testReceiveOnly:      p.TestReceiveOnly,
		allowFirstAssetQuery: p.AllowFirstAssetQuery,
		Service:              ServiceConfig{Mode: mode, Environment: p.Environment},
		Redis:                RedisConfig{URL: p.URL, Env: env, ProfileSourceID: p.SourceID},
		Database:             p.Database,
		Worker:               WorkerConfig{HealthAddr: healthAddr, HealthURL: "http://" + healthAddr + "/readyz", EmbeddedLedgerSync: new(bool)},
		AutoRefresh:          AutoRefreshConfig{Enabled: new(bool)},
	}
	if mode == ModeAPI {
		cfg.Performance.ProfilePublishEnabled = p.PerformancePublishEnabled
		cfg.Operations.CredentialAdminEnabled = p.CredentialAdminTokenEnv != ""
		cfg.Operations.CredentialAdminTokenEnv = p.CredentialAdminTokenEnv
		cfg.Service.SecuritiesCommandRegistration = p.Environment == EnvironmentTest
	}
	for _, id := range routes.AccountIDs() {
		a, _, _ := routes.Resolve(id)
		if a.RedisProfile == name {
			a.AccountRouteConfig.NativeAccountID = a.BrokerAccountID
			a.AccountRouteConfig.ProfilePerformanceEnabled = &a.PerformanceEnabled
			if a.DailySnapshotsEnabled {
				opt, err := redis.ParseURL(p.URL)
				if err != nil {
					return Config{}, errors.New("invalid daily snapshot source")
				}
				a.ProfileDailySnapshotSource = name + "/" + strconv.Itoa(opt.DB)
			}
			// The staged production journal does not authorize profile trading.
			if mode == ModeAPI && p.Environment == EnvironmentProduction {
				a.TradingEnabled = false
			}
			cfg.Accounts = append(cfg.Accounts, a.AccountRouteConfig)
		}
	}
	if len(cfg.Accounts) == 0 {
		return Config{}, errors.New("profile has no assigned accounts")
	}
	if p.AllowFirstAssetQuery && (len(cfg.Accounts) != 1 || cfg.Accounts[0].GatewayID != cfg.Accounts[0].AccountID) {
		return Config{}, errors.New("allow_first_asset_query requires a single dedicated TEST account")
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}
