package main

import (
	"context"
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
	if _, err := s.bindTerminalLedger(http.NewServeMux(), "relative.yaml"); err == nil {
		t.Fatal("accepted implicit relative config")
	}
	out := httptest.NewRecorder()
	s.handleTradeTerminal(out, httptest.NewRequest("GET", "/trade?terminal_scope=test&terminal_account=paper", nil))
	if out.Code != 404 {
		t.Fatal("disabled test bookmark fell back to production")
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
	cleanup, err := s.bindTerminalLedger(mux, path)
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
	old := serviceEnvironment
	live.Service.FuturesTestViewerURL = "http://127.0.0.1:8081"
	live.Service.FuturesTestTradingEnabled = true
	serviceEnvironment = "production"
	defer func() { serviceEnvironment = old }()
	s := &portalServer{cfg: live, testAccounts: cfg.Accounts, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	mux := http.NewServeMux()
	s.bindPublicFiles(mux)
	mux.HandleFunc("/", s.handleHome)
	server := httptest.NewServer(mux)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "../../tests/integration/terminal_account_scope.py", server.URL)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
}
