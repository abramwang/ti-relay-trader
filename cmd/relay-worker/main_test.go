package main

import (
	"testing"

	"ti-relay-trader/internal/config"
)

func TestProfileConfigIsIndependentOfLegacyProcess(t *testing.T) {
	const catalog = "../../config/account-routes.example.yaml"
	t.Setenv(config.EnvPath, "/does/not/exist")
	t.Setenv("REDIS_URL", "redis://unexpected.invalid")
	t.Setenv("HX_ACCOUNT_ID", "other")
	cfg, err := loadWorkerConfig("", catalog, "securities-paper", "127.0.0.1:19234")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AccountProfile() != "securities-paper" || cfg.Service.Mode != config.ModeWorker ||
		cfg.Service.Environment != "test" || cfg.Redis.Env != "test" || cfg.Redis.URL != "redis://paper-redis.invalid:6379/0" ||
		cfg.Database.ExpectedName != "relay_stock_test" || cfg.Worker.HealthURL != "http://127.0.0.1:19234/readyz" ||
		cfg.AutoRefreshEnabled() || cfg.EmbeddedLedgerSyncEnabled() || len(cfg.Jobs) != 0 ||
		len(cfg.Accounts) != 1 || cfg.Accounts[0].AccountID != "paper-001" {
		t.Fatal("worker inherited unexpected connection, accounts or automation")
	}
	for _, c := range [][4]string{
		{"legacy.yaml", catalog, "securities-live", "127.0.0.1:19235"},
		{"", catalog, "", "127.0.0.1:19235"},
		{"", "", "securities-live", "127.0.0.1:19235"},
		{"", catalog, "futures-paper", "127.0.0.1:19235"},
		{"", catalog, "absent", "127.0.0.1:19235"},
		{"", catalog, "securities-live", ""},
		{"", catalog, "securities-live", "0.0.0.0:19235"},
		{"", catalog, "securities-live", "localhost:0"},
	} {
		if _, err := loadWorkerConfig(c[0], c[1], c[2], c[3]); err == nil {
			t.Errorf("unsafe or incomplete selection accepted: %v", c)
		}
	}
}
