package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/events"
	"ti-relay-trader/internal/redisstream"
)

func terminalConfigs() (config.Config, config.Config) {
	live := config.Default()
	live.Service.Environment, live.Service.Mode = config.EnvironmentProduction, config.ModeDocs
	live.Database.ExpectedName = "live"
	live.Accounts = []config.AccountRouteConfig{{AccountID: "live", BrokerID: "huaxin", GatewayID: "live", Enabled: true, TradingEnabled: true}}
	paper := config.Default()
	paper.Database.DSN, paper.Database.ExpectedName = "postgres://localhost/terminal_test", "terminal_test"
	paper.Service.Environment, paper.Redis.Env = config.EnvironmentTest, "test"
	paper.Accounts = []config.AccountRouteConfig{{
		AccountID: "paper", BrokerID: "huaxin", GatewayID: "g", Enabled: true, TradingEnabled: true,
		StreamPrefix: "relay:test:v1:huaxin:g", NativeAccountID: "private-id", Alias: "仿真一号",
	}}
	return live, paper
}

func TestTerminalLedgerGuard(t *testing.T) {
	live, paper := terminalConfigs()
	cfg, err := terminalLedgerConfig(live, paper)
	if err != nil || cfg.Accounts[0].TradingEnabled || cfg.Redis.URL != "" || !paper.Accounts[0].TradingEnabled {
		t.Fatal("must project a separate read-only account", err)
	}
	for _, change := range []func(*config.Config){
		func(p *config.Config) { p.Accounts[0].AccountID = "live" },
		func(p *config.Config) { p.Accounts = append(p.Accounts, p.Accounts[0]) },
		func(p *config.Config) { p.Accounts[0].StreamPrefix = "relay:prod:v1:huaxin:g" },
		func(p *config.Config) { p.Redis.Env = "prod" },
		func(p *config.Config) { p.Database.ExpectedName = "live" },
		func(p *config.Config) { p.Service.Environment = config.EnvironmentProduction },
	} {
		_, invalid := terminalConfigs()
		change(&invalid)
		if _, err := terminalLedgerConfig(live, invalid); err == nil {
			t.Fatal("accepted ambiguous terminal configuration")
		}
	}
	s := &portalServer{cfg: live, logger: slog.Default(), testAccounts: cfg.Accounts}
	home := httptest.NewRecorder()
	s.handleHome(home, httptest.NewRequest("GET", "/", nil))
	if body := home.Body.String(); !strings.Contains(body, "仿真一号") || !strings.Contains(body, "实盘 / 仿真") ||
		strings.Contains(body, "环境切换与本机命令") || strings.Contains(body, "private-id") {
		t.Fatal("home page did not isolate the test ledger")
	}
	for path, code := range map[string]int{
		"/trade": 200,
		"/trade?terminal_scope=test&terminal_account=paper":                       200,
		"/trade?terminal_scope=test&terminal_account=live":                        404,
		"/trade?terminal_scope=production&terminal_account=paper":                 404,
		"/trade?terminal_scope=test&terminal_account=paper&terminal_account=live": 404,
		"/trade?terminal_account=paper":                                           404,
	} {
		out := httptest.NewRecorder()
		s.handleTradeTerminal(out, httptest.NewRequest("GET", path, nil))
		if out.Code != code || strings.Contains(out.Body.String(), "private-id") || strings.Contains(out.Body.String(), "relay:test:") {
			t.Fatalf("unexpected page for %s, status %d", path, out.Code)
		}
	}
	s.testAccounts = nil
	if _, err := s.bindTerminalLedger(http.NewServeMux(), "relative.yaml", false); err == nil {
		t.Fatal("accepted implicit relative config")
	}
	out := httptest.NewRecorder()
	s.handleTradeTerminal(out, httptest.NewRequest("GET", "/trade?terminal_scope=test&terminal_account=paper", nil))
	if out.Code != 404 {
		t.Fatal("disabled test bookmark fell back to production")
	}
}

func TestTerminalFuturesEntry(t *testing.T) {
	live, paper := terminalConfigs()
	s := &portalServer{cfg: live, logger: slog.Default(), testAccounts: paper.Accounts}
	const simulation = "/trade?terminal_scope=test&terminal_account=paper"
	for _, tc := range []struct {
		path            string
		viewer, trading bool
		label           string
	}{
		{"/trade", true, true, ""},
		{"/trade?terminal_scope=production&terminal_account=live", true, true, ""},
		{simulation, false, false, ""},
		{simulation, true, false, "飞泰期货 TEST · 只读"},
		{simulation, true, true, "飞泰期货 TEST"},
	} {
		s.cfg.Service.FuturesTestViewerURL = ""
		if tc.viewer {
			s.cfg.Service.FuturesTestViewerURL = "http://127.0.0.1:8081"
		}
		s.cfg.Service.FuturesTestTradingEnabled = tc.trading
		w := httptest.NewRecorder()
		s.handleTradeTerminal(w, httptest.NewRequest("GET", tc.path, nil))
		body := w.Body.String()
		if w.Code != http.StatusOK || strings.Contains(body, "/futures-test/") != (tc.label != "") {
			t.Errorf("incorrect TEST navigation for %+v, status %d", tc, w.Code)
		}
		if tc.label != "" && !strings.Contains(body, ">"+tc.label+"</a>") {
			t.Errorf("missing TEST entry label %q", tc.label)
		}
		for _, forbidden := range []string{`id="futuresAccountEntry"`, "data-futures-test-trading", "futures-account.js", "futures-execution.js", "futuresPositionTestControl"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("securities terminal mounted %s for %+v", forbidden, tc)
			}
		}
	}
}

func TestProfileWorkerIsolatedTerminalLedger(t *testing.T) {
	dsn, db := profilePG(t, isolatedPGConfig(t), "terminal_test")
	_, err := db.ExecContext(t.Context(), `INSERT INTO accounts(account_id,broker_id) VALUES ('paper','huaxin'),('foreign','huaxin');
		INSERT INTO positions(account_id,symbol,exchange,quantity) VALUES ('paper','600001','SH',200),('foreign','600002','SH',100)`)
	if err != nil {
		t.Fatal(err)
	}
	live, paper := terminalConfigs()
	paper.Database.DSN = dsn
	ro, err := openVerifiedDatabase(paper, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if err := ro.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := ro.ExecContext(t.Context(), "UPDATE accounts SET enabled=false WHERE false"); err == nil {
		t.Fatal("ledger pool allowed a write")
	}
	path := filepath.Join(t.TempDir(), "test.yaml")
	fixture := fmt.Sprintf(`service: {environment: test, mode: docs}
database: {dsn: %q, expected_name: terminal_test}
redis: {env: test}
accounts:
  - {account_id: paper, broker_id: huaxin, gateway_id: g, enabled: true, trading_enabled: true, stream_prefix: "relay:test:v1:huaxin:g"}
`, dsn)
	if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	s := &portalServer{cfg: live, logger: slog.Default()}
	mux := http.NewServeMux()
	cleanup, err := s.bindTerminalLedger(mux, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for _, tc := range []struct {
		method, path string
		code         int
	}{
		{"GET", "accounts/paper/positions?enrich=false", 200},
		{"GET", "accounts/foreign/positions", 404},
		{"GET", "accounts/paper/positions?account_id=foreign", 400},
		{"GET", "accounts/paper/positions?redis_profile=live", 400},
		{"GET", "accounts/live/asset", 404},
		{"GET", "orders", 400},
		{"GET", "orders?account_id=paper&account_id=foreign", 400},
		{"GET", "orders?account_id=paper&env=production", 400},
		{"GET", "orders?account_id=paper", 200},
		{"GET", "history/fills?account_id=paper", 200},
		{"GET", "transfers?account_id=paper", 200},
		{"POST", "orders", 405},
		{"HEAD", "orders?account_id=paper", 405},
		{"POST", "orders/123/cancel", 405},
		{"POST", "accounts/paper/asset/refresh", 405},
		{"GET", "admin/credentials?account_id=paper", 404},
		{"GET", "accounts", 404},
		{"GET", "events/stream?account_id=paper", 404},
	} {
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, httptest.NewRequest(tc.method, terminalLedgerPrefix+"/v1/"+tc.path, nil))
		if out.Code != tc.code || strings.Contains(out.Body.String(), "600002") ||
			(tc.code == 200 && strings.Contains(tc.path, "positions") && !strings.Contains(out.Body.String(), "600001")) {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, out.Code, out.Body.String())
		}
	}
}

func TestProfileWorkerIsolatedTerminalNotifications(t *testing.T) {
	dsn, db := profilePG(t, isolatedPGConfig(t), "terminal_notifications_test")
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "notifications.yaml")
	fixture := fmt.Sprintf(`service: {environment: test, mode: docs}
database: {dsn: %q, expected_name: terminal_notifications_test}
redis: {env: test}
accounts:
  - {account_id: paper, broker_id: huaxin, gateway_id: shared, enabled: true, stream_prefix: "relay:test:v1:huaxin:shared"}
  - {account_id: other, broker_id: huaxin, gateway_id: shared, enabled: true, stream_prefix: "relay:test:v1:huaxin:shared"}
`, dsn)
	if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	live, _ := terminalConfigs()
	s := &portalServer{cfg: live, logger: slog.Default()}
	mux := http.NewServeMux()
	cleanup, err := s.bindTerminalLedger(mux, path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	for query, code := range map[string]int{
		"": 400, "?account_id=live": 404, "?account_id=paper&account_id=other": 400,
		"?account_id=paper&env=test": 400,
	} {
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, httptest.NewRequest("GET", terminalLedgerPrefix+"/v1/events/stream"+query, nil))
		if out.Code != code {
			t.Fatalf("invalid event scope %s: %d", query, out.Code)
		}
	}
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	base := server.URL + terminalLedgerPrefix
	paper := accountSSE(t, base, "paper", "")
	other := accountSSE(t, base, "other", "")
	const key = "relay:test:v1:huaxin:shared:reply"
	notify := func(exec events.SQLExecutor, stream, id string, accounts ...string) {
		t.Helper()
		change := redisstream.LedgerChange{Stream: stream, AccountIDs: accounts, LastStreamID: id,
			Role: redisstream.SuffixReply, Assets: 1}
		if err := events.NewPostgresNotifier(exec).Notify(ctx, events.FromLedgerChange(change)[0]); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	notify(tx, key, "1-0", "paper")
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	notify(db, key, "2-0", "paper", "other")
	notify(db, "relay:prod:v1:huaxin:shared:reply", "3-0", "paper")
	notify(db, key, "4-0", "other")
	notify(db, key, "5-0", "paper")
	other(events.TypeAssetChanged, key, "4-0")
	cursor := paper(events.TypeAssetChanged, key, "5-0")
	accountSSE(t, base, "other", cursor)(events.TypeGap, "", "")
	notify(db, key, "6-0", "paper")
	paper(events.TypeAssetChanged, key, "6-0")
	accountSSE(t, base, "paper", cursor)(events.TypeAssetChanged, key, "6-0")
	var disconnected bool
	if err := db.QueryRowContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE datname=current_database() AND state='idle' AND query=$1`, "LISTEN "+events.PostgresChannel).Scan(&disconnected); err != nil || !disconnected {
		t.Fatal("isolated notification listener not found", err)
	}
	paper(events.TypeGap, "", "")
	paper(events.TypeGap, "", "")
	notify(db, key, "7-0", "paper")
	last := paper(events.TypeAssetChanged, key, "7-0")
	notify(db, key, "8-0", "other")
	// Wait across the ordinary ledger GET deadline for the actual SSE tick.
	if got := paper(events.TypeHeartbeat, "", ""); last == "" || got != last {
		t.Fatalf("heartbeat cursor %q, last paper event %q", got, last)
	}
}

func TestTerminalAccountBrowser(t *testing.T) {
	python := os.Getenv("RELAY_TERMINAL_BROWSER_PYTHON")
	if python == "" {
		t.Skip("set RELAY_TERMINAL_BROWSER_PYTHON to run isolated Playwright test")
	}
	live, paper := terminalConfigs()
	cfg, err := terminalLedgerConfig(live, paper)
	if err != nil {
		t.Fatal(err)
	}
	live.Service.FuturesTestViewerURL = "http://127.0.0.1:8081"
	live.Service.FuturesTestTradingEnabled = true
	start := func(notifications, query, controls, standard bool) string {
		s := &portalServer{cfg: live, testAccounts: cfg.Accounts, testLedgerEvents: notifications, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
		if standard {
			s.standardReads = map[string]bool{"paper": true}
		}
		mux := http.NewServeMux()
		s.bindPublicFiles(mux)
		mux.HandleFunc("/", s.handleHome)
		server := httptest.NewUnstartedServer(mux)
		if controls {
			for i, alias := range []string{"华鑫 7×24", "华鑫 7×24 二号"} {
				a := cfg.Accounts[0]
				id := fmt.Sprintf("%08d", i+2)
				a.AccountID, a.GatewayID, a.StreamPrefix = id, id, "relay:test:v1:huaxin:"+id
				a.Alias, a.CounterTradeDate = alias, true
				s.testAccounts = append(s.testAccounts, a)
			}
			s.controls = map[string]*accountControls{}
			origin := "http://" + strings.Replace(server.Listener.Addr().String(), "127.0.0.1", "terminal.test", 1)
			for _, a := range s.testAccounts {
				s.controls["test/"+a.AccountID] = &accountControls{paper: &hxTerminal{},
					grant: controlGrant{Scope: "test", Account: a.AccountID, Origins: []string{origin, "http://" + server.Listener.Addr().String()}}}
			}
		}
		if query {
			digest := sha256.Sum256([]byte(proxyFixture()))
			host := server.Listener.Addr().String()
			s.testQuery = &terminalQuery{account: "paper", mode: terminalAllowQuery, origin: "http://" + host, host: host, tokenDigest: digest[:]}
		}
		server.Start()
		t.Cleanup(server.Close)
		return server.URL
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "../../tests/integration/terminal_account_scope.py",
		start(false, false, false, false), start(true, false, false, true),
		start(true, true, false, false), start(true, false, true, true))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
}
