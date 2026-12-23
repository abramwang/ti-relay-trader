package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"ti-relay-trader/internal/accountbaseline"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/events"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/worker"
)

func simulationHandler(t *testing.T, cfg config.Config, db SettlementStore, source func(context.Context) (redisstream.TestBaselineSources, error)) http.Handler {
	t.Helper()
	live := config.Config{Service: config.ServiceConfig{Environment: config.EnvironmentProduction, Mode: config.ModeDocs}, Accounts: []config.AccountRouteConfig{{AccountID: "live", Enabled: true}}}
	healthy := func(context.Context) error { return nil }
	p := SecuritiesProfile{Config: cfg, BaselineSource: source, Dependencies: Dependencies{
		Orders: &fakeOrderSubmitter{}, Settlements: db, DatabasePing: healthy, WorkerPing: healthy, EventBridgePing: healthy, RedisPing: healthy,
		AccountEvents: func(string) *events.Hub { return nil }, AccountGateway: func(context.Context, string) (redisstream.GatewayRuntimeStatus, error) {
			return redisstream.GatewayRuntimeStatus{}, nil
		}},
		Refresh: &SecuritiesRefresh{Account: cfg.Accounts[0].AccountID, Allow: func(*http.Request) bool { return false }, Query: func(context.Context, string, orderflow.RefreshOptions) redisstream.TestQueryReport {
			t.Error("unexpected query")
			return redisstream.TestQueryReport{}
		}}}
	h, err := NewWithSecuritiesReads(live, slog.New(slog.DiscardHandler), Dependencies{}, []SecuritiesProfile{p})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func simulationReaderConfig() config.Config {
	cfg := config.Default()
	cfg.Service.Environment = config.EnvironmentTest
	cfg.Redis.Env = "test"
	cfg.Redis.ProfileSourceID = "test-source"
	cfg.Database.ExpectedName = "ledger_test"
	cfg.Accounts = []config.AccountRouteConfig{{AccountID: "a", GatewayID: "a", BrokerID: "huaxin", Enabled: true, StreamPrefix: "relay:test:v1:huaxin:a", ProfileDailySnapshotSource: "example"}}
	return cfg
}

func TestSimulationReaderScope(t *testing.T) {
	cfg := simulationReaderConfig()
	reads := 0
	h := simulationHandler(t, cfg, &fakeBaselineProvider{fakeSettlementStore: &fakeSettlementStore{}}, func(context.Context) (redisstream.TestBaselineSources, error) {
		reads++
		return redisstream.TestBaselineSources{}, ledger.ErrCurrentBaselineUnavailable
	})
	day := timeutil.Now().Format("20060102")
	for _, tc := range []struct {
		path string
		code int
		cap  bool
	}{
		{"schema", 200, true}, {"accounts/a/status", 200, true}, {"accounts/live/status", 200, false},
		{"accounts/live/baselines/current?trade_date=" + day, 404, false}, {"accounts/a/baselines/no-such/positions", 404, false},
		{"accounts/a/baselines/current", 400, false}, {"accounts/a/baselines/current?trade_date=" + day + "&trade_date=" + day, 400, false},
		{"accounts/a/baselines/current?trade_date=" + day + "&account_id=live", 400, false},
		{"accounts/a/baselines/current?trade_date=" + day, 409, false},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/"+tc.path, nil))
		if rec.Code != tc.code || strings.Contains(rec.Body.String(), "accounts.current_baseline.v1") != tc.cap {
			t.Fatalf("%s: %d %.160s", tc.path, rec.Code, rec.Body.String())
		}
	}
	if reads != 1 {
		t.Fatal("unexpected source reads", reads)
	}
}

func TestSimulationReaderReasons(t *testing.T) {
	day := timeutil.Now()
	db := &fakeBaselineProvider{fakeSettlementStore: &fakeSettlementStore{}}
	queries := func(resource, problem string) redisstream.TestBaselineSources {
		sample := &redisstream.TestBaselineSample{Window: &redisstream.TestSampleWindow{}, Queries: make([]redisstream.TestSampleQuery, 4)}
		sample.Queries[0] = redisstream.TestSampleQuery{Resource: resource, Problem: problem}
		return redisstream.TestBaselineSources{TradeDate: day.Format(time.DateOnly), Sample: sample, DayFacts: &ledger.TestDayFacts{}}
	}
	for _, tc := range []struct {
		reason string
		src    redisstream.TestBaselineSources
		err    error
	}{
		{"live_sources_unverified", redisstream.TestBaselineSources{}, errors.New("private data")},
		{"source_binding_unverified", redisstream.TestBaselineSources{}, ledger.ErrLedgerCaptureBinding},
		{"hb_not_caught_up", redisstream.TestBaselineSources{Problems: []string{"private", "hb_not_caught_up"}}, nil},
		{"gateway_not_query_ready", redisstream.TestBaselineSources{Problems: []string{"gateway_not_query_ready"}}, nil},
		{"four_queries_required", redisstream.TestBaselineSources{TradeDate: day.Format(time.DateOnly)}, nil},
		{"positions_query_unverified", queries("positions", "sample_page_indices_unverified"), nil},
		{"asset_query_unverified", queries("asset", "private"), nil},
		{"query_context_unverified", queries("orders", "sample_reply_context_conflict"), nil},
		{"query_sequence_unverified", queries("private", "private"), nil},
		{"opening_baseline_unverified", queries("orders", ""), nil},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			h := simulationHandler(t, simulationReaderConfig(), db, func(context.Context) (redisstream.TestBaselineSources, error) { return tc.src, tc.err })
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/accounts/a/baselines/current?trade_date="+day.Format("20060102"), nil))
			body := rec.Body.String()
			if rec.Code != 409 || !strings.Contains(body, `"reasons":["`+tc.reason+`"]`) || strings.Contains(body, "private") {
				t.Fatalf("unexpected response: %d %s", rec.Code, body)
			}
		})
	}
	h := simulationHandler(t, simulationReaderConfig(), db, func(context.Context) (redisstream.TestBaselineSources, error) {
		return redisstream.TestBaselineSources{}, ledger.ErrDayQueryGroupMissing
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	cmd := exec.CommandContext(t.Context(), "python3", "-I", "-B", "-S", "../../tests/integration/sdk_account_discovery.py", "0.1.50", "day-error", srv.URL, day.Format(time.DateOnly))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("published SDK errors: %v: %s", err, out)
	}
}

func TestSimulationReaderValidity(t *testing.T) {
	window := new(accountbaseline.DayWindow)
	window.Manifest.Scope.AccountID = "a"
	window.Manifest.BaselineID = "pinned"
	reads := 0
	s := &Server{readOnlyProfile: true, simulationBaseline: &simulationReader{
		fixed: window, read: func(context.Context) (redisstream.TestBaselineSources, error) {
			reads++
			return redisstream.TestBaselineSources{}, ledger.ErrCurrentBaselineUnavailable
		},
	}}
	for _, tc := range []struct {
		account, key string
		offset       time.Duration
		code         int
		state        string
	}{
		{"b", "pinned", time.Minute, 404, ""},
		{"a", "missing", time.Minute, 404, ""},
		{"a", "pinned", -time.Minute, 200, "expired"},
		{"a", "pinned", time.Minute, 200, "unverifiable"},
	} {
		expiry := time.Now().Add(tc.offset)
		window.Manifest.ValidUntil = &expiry
		r := httptest.NewRequest("GET", "/v1/accounts/"+tc.account+"/baselines/"+tc.key+"/validity", nil)
		r.SetPathValue("account", tc.account)
		r.SetPathValue("baseline", tc.key)
		r.SetPathValue("resource", "validity")
		rec := httptest.NewRecorder()
		s.handleSimulationBaseline(rec, r)
		if rec.Code != tc.code || tc.state != "" && !strings.Contains(rec.Body.String(), `"status":"`+tc.state+`"`) {
			t.Fatalf("%s: %d %s", r.URL.Path, rec.Code, rec.Body.String())
		}
		if tc.state == "unverifiable" && !strings.Contains(rec.Body.String(), `"reasons":["live_sources_unverified"]`) {
			t.Fatal(rec.Body.String())
		}
	}
	if reads != 1 {
		t.Fatal("queried source for expired or unknown ID")
	}
}

// Opt-in: exercise the unmodified SDK and Portal handler against already
// received ordinary TEST rows. No sender, credentials endpoint or new query.
func TestSimulationSDKReadOnly(t *testing.T) {
	path := os.Getenv("RELAY_SIMULATION_REVIEW_ROUTES")
	if path == "" {
		t.Skip("explicit TEST routing file required")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal("routes unavailable")
	}
	defer f.Close()
	routes, err := config.DecodeAccountRoutes(f)
	if err != nil {
		t.Fatal("invalid routes")
	}
	account := os.Getenv("RELAY_SIMULATION_REVIEW_ACCOUNT")
	binding, _, ok := routes.Resolve(account)
	if !ok {
		t.Fatal("missing account")
	}
	cfg, err := routes.SecuritiesReviewConfig(binding.RedisProfile)
	a, ok := cfg.ProfileJobAccount(account, false)
	if err != nil || !ok || !cfg.TestReceiveOnly() || len(cfg.Accounts) != 1 {
		t.Fatal("not an ordinary TEST receipt account")
	}
	pg, err := pgx.ParseConfig(cfg.Database.DSN)
	if err != nil || pg.Database != cfg.Database.ExpectedName {
		t.Fatal("unexpected ledger")
	}
	pg.RuntimeParams["default_transaction_read_only"] = "on"
	db := stdlib.OpenDB(*pg)
	defer db.Close()
	verify := worker.ProfileBindingCheckURL(cfg.Worker.HealthURL, string(cfg.Service.Environment), cfg.AccountProfile())
	readLatest := redisstream.NewSimulationDayReader(cfg, account, verify)
	read := func(ctx context.Context) (redisstream.TestBaselineSources, error) {
		out, err := readLatest(ctx)
		if err != nil {
			t.Error("TEST collection not available")
		} else {
			t.Logf("revision %s, day %s, queries present %t", out.RevisionBefore.AccountRevision, out.TradeDate, out.Sample != nil)
		}
		return out, err
	}
	apiCfg := config.Default()
	apiCfg.Service.Environment = config.EnvironmentTest
	apiCfg.Redis.Env = "test"
	apiCfg.Redis.ProfileSourceID = cfg.Redis.ProfileSourceID
	apiCfg.Database.ExpectedName = cfg.Database.ExpectedName
	apiCfg.Accounts = []config.AccountRouteConfig{a}
	h := simulationHandler(t, apiCfg, ledger.NewRepository(db), read)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || (r.URL.Path != "/v1/schema" && !strings.HasPrefix(r.URL.Path, "/v1/accounts/"+account+"/baselines/")) {
			http.NotFound(w, r)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	cmd := exec.CommandContext(t.Context(), "python3", "-B", "-c", `
import sys
from relay_sdk import RelayClient
client=RelayClient(base_url=sys.argv[1], account_id=sys.argv[2])
s=client.get_current_account_baseline(trade_date=sys.argv[3], expected_environment="test",page_size=7)
b=client.get_account_baseline(baseline_id=s.baseline_id,expected_environment="test")
assert s.resources==b.resources and s.manifest==b.manifest
print(s.validity["status"], len(s.responses), {k:len(v) for k,v in s.resources.items()})
`, srv.URL, account, timeutil.Now().Format("2006-01-02"))
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "PYTHONPATH=" + filepath.Join("..", "..", "sdk", "python")}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("SDK read: %v %.1100s", err, out)
	}
	t.Log(string(out))
}
