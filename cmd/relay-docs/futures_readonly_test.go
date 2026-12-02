package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ti-relay-trader/internal/api"
	relayconfig "ti-relay-trader/internal/config"
	"ti-relay-trader/internal/futures"
)

func readonlyTerminalConfig(t *testing.T, policy bool) relayconfig.Config {
	t.Helper()
	cfg := relayconfig.Default()
	cfg.Service.Environment = relayconfig.EnvironmentTest
	cfg.Database.DSN = ""
	cfg.Redis.URL = "redis://127.0.0.1:1/0"
	cfg.FuturesTerminal.Database.DSN = "postgres://viewer@127.0.0.1:1/observation_test?sslmode=disable"
	cfg.FuturesTerminal.Database.ExpectedName = "observation_test"
	scope := futures.CommandScope{
		Route:          futures.QueryRoute{Env: "test", BrokerID: "ctp_fixture", GatewayID: "990000000001", AccountID: "990000000001"},
		NativeBrokerID: "9999", UserID: "990000000001", InvestorID: "990000000001",
	}
	source, err := futures.NewTestStreamSource(futures.TestSourceConfig{Scope: scope, DeploymentID: "readonly-fixture", RedisURL: cfg.Redis.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	account := futures.TerminalAccountConfig{Scope: scope, DeploymentID: "readonly-fixture", SourceID: source.String(), ServerRunID: strings.Repeat("a", 40), Epoch: "fixture-epoch"}
	if policy {
		account.Execution = &futures.TerminalExecutionConfig{SubmitEnabled: true, CancelEnabled: true}
	}
	raw, err := json.Marshal(futures.TerminalManifest{Accounts: []futures.TerminalAccountConfig{account}})
	if err != nil {
		t.Fatal(err)
	}
	cfg.FuturesTerminal.ManifestFile = filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(cfg.FuturesTerminal.ManifestFile, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestStandaloneFuturesReaderWithoutSecuritiesDatabase(t *testing.T) {
	cfg := readonlyTerminalConfig(t, false)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	deps, writer, cleanup, err := buildAPIDependencies(cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if deps.FuturesTerminal == nil || deps.DatabasePing == nil {
		t.Fatal("standalone observation unavailable")
	}
	if writer != nil || deps.FuturesOrders != nil || deps.Orders != nil || deps.Jobs != nil || deps.Accounts != nil || deps.Operations != nil || deps.CredentialAdmin != nil || deps.RedisPing != nil || deps.WorkerPing != nil {
		t.Fatal("read-only viewer acquired write or securities dependencies")
	}
	handler := api.NewWithDependencies(cfg, logger, deps)
	for _, path := range []string{"/v1/futures/orders", "/v1/futures/cancels"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}")))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
}

func TestStandaloneFuturesRejectsExecutionAndInvalidSource(t *testing.T) {
	for _, scenario := range []string{"execution_flag", "manifest_policy", "missing_manifest", "missing_database", "wrong_source", "invalid_database"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := readonlyTerminalConfig(t, scenario == "manifest_policy")
			switch scenario {
			case "execution_flag":
				cfg.FuturesTerminal.ExecutionEnabled = true
			case "missing_manifest":
				cfg.FuturesTerminal.ManifestFile += ".missing"
			case "missing_database":
				cfg.FuturesTerminal.Database.DSN = ""
			case "wrong_source":
				cfg.Redis.URL = "redis://127.0.0.1:2/0"
			case "invalid_database":
				cfg.FuturesTerminal.Database.DSN = "postgres://private-user:do-not-log@%secret/invalid"
			}
			deps, cleanup, err := buildReadonlyFuturesDependencies(cfg)
			defer cleanup()
			if err == nil || deps.FuturesTerminal != nil || deps.FuturesOrders != nil || deps.DatabasePing != nil {
				t.Fatal("invalid standalone configuration accepted")
			}
			if strings.Contains(err.Error(), "do-not-log") || strings.Contains(err.Error(), "private-user") {
				t.Fatal("database error leaked credentials")
			}
		})
	}
}

func TestStandaloneFuturesRemainsTestOnlyAndOptional(t *testing.T) {
	for _, scenario := range []string{"production", "no_manifest"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := readonlyTerminalConfig(t, false)
			if scenario == "production" {
				cfg.Service.Environment = relayconfig.EnvironmentProduction
			} else {
				cfg.FuturesTerminal.ManifestFile = ""
			}
			deps, cleanup, err := buildReadonlyFuturesDependencies(cfg)
			defer cleanup()
			if err != nil || deps.FuturesTerminal != nil || deps.DatabasePing != nil {
				t.Fatal("non-TEST or unconfigured viewer opened dependencies", err)
			}
		})
	}
}
