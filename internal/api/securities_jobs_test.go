package api

import (
	"encoding/json"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

func TestSecuritiesJobSelectionAndReport(t *testing.T) {
	enabled := true
	server := func(ids ...string) *Server {
		cfg := config.Default()
		cfg.Service.Environment = config.EnvironmentProduction
		for _, id := range ids {
			cfg.Accounts = append(cfg.Accounts, config.AccountRouteConfig{AccountID: id, Enabled: true, ProfilePerformanceEnabled: &enabled})
		}
		return &Server{cfg: cfg}
	}
	live := server("one", "two")
	other := server("three")
	accounts := map[string]*Server{"one": live, "two": live, "three": other}
	const name = "performance_canonical"
	for _, bad := range []string{"one,three", "two,two", "unknown", "one,", " one", ""} {
		if _, ok := resolveSecuritiesJob(accounts, name, bad); ok {
			t.Fatal("invalid selection", bad)
		}
	}
	job, ok := resolveSecuritiesJob(accounts, name, "two,one")
	if !ok {
		t.Fatal("eligible selection refused")
	}
	same, _ := resolveSecuritiesJob(accounts, name, "one,two")
	live.cfg.Accounts[len(live.cfg.Accounts)-1].NativeAccountID = "alternate"
	changed, _ := resolveSecuritiesJob(accounts, name, "one,two")
	if same.digest != job.digest || changed.digest == job.digest {
		t.Fatal("binding not tied to stable route")
	}
	live.cfg.Accounts[len(live.cfg.Accounts)-1].Simulated = true
	if _, ok := resolveSecuritiesJob(accounts, name, "one,two"); ok {
		t.Fatal("simulated production account selected")
	}

	report := map[string]any{
		"job": name, "ok": true,
		"trading_day":          map[string]any{"target_trade_date": "20261215"},
		"account_scope":        map[string]any{"environment": "production", "asset_class": "securities", "performance_only": true},
		"selected_account_ids": []any{"two", "one"},
		"comparison_summary":   map[string]any{"compared_accounts": json.Number("1"), "warning_accounts": []any{"two"}},
		"performance_summary":  map[string]any{"accounts": json.Number("2")},
	}
	run := ledger.JobRun{JobName: name, TargetTradeDate: "2026-12-15", Report: report, Status: "succeeded"}
	if !job.matchesReport(run) {
		t.Fatal("valid performance report rejected")
	}
	for _, bad := range []map[string]any{
		{"accounts": []any{map[string]any{"account_id": "three"}}},
		{"accounts": []any{map[string]any{"Account_ID": "three"}}},
		{"account_ids": []any{"three"}},
		{"performance_ready_accounts": []any{"three"}},
		{"relay_job_scope": job.digest},
		{"environment": "test"},
	} {
		report["nested"] = bad
		if job.matchesReport(run) {
			t.Fatal("foreign result accepted", bad)
		}
	}
	delete(report, "nested")
	report["selected_account_ids"] = []any{"one", "one"}
	if job.matchesReport(run) {
		t.Fatal("repeated selection accepted")
	}
}
