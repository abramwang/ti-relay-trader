package main

import (
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
)

const performancePath = "/v1/accounts/900001/performance/"

func verifyProfilePerformance(t *testing.T, call profileCall, plan string, live, paper *sql.DB) string {
	t.Helper()
	ctx := t.Context()
	const day = "2026-12-10"
	// Deliberately place a conflicting copy under the same logical ID in
	// the other database and another account on the same live gateway.
	seed := func(db *sql.DB, id string, value float64, label string) {
		repo := ledger.NewRepository(db)
		if err := repo.UpsertAccount(ctx, trading.Account{AccountID: id, BrokerID: "huaxin"}); err != nil {
			t.Fatal(err)
		}
		if err := repo.UpsertAssetSnapshotForDate(ctx, trading.Asset{AccountID: id, NetAsset: value}, day, "close", "fixture", nil, time.Now()); err != nil {
			t.Fatal(err)
		}
		nav, err := repo.UpsertPerformanceNAV(ctx, ledger.PerformanceNAV{AccountID: id, TradeDate: day, OpenEconomicNAV: value,
			CloseEconomicNAV: value, ReturnDenominator: value, FormulaVersion: "performance_economic_nav.v2", Source: label})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := repo.UpsertNAVReconciliation(ctx, ledger.NAVReconciliation{ReconciliationID: label, AccountID: id,
			TradeDate: day, PerformanceNAVPK: nav.PerformanceNAVPK}); err != nil {
			t.Fatal(err)
		}
	}
	seed(live, "900001", 12345, "expected-nav")
	seed(live, "900004", 54321, "foreign-nav")
	seed(paper, "900001", 54321, "foreign-nav")

	var response struct {
		Data struct{ Scope redisstream.PerformanceScope }
	}
	body := call("GET", performancePath+"scope", "", "", 200)
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatal(err)
	}
	scope := response.Data.Scope
	if scope.Environment != "production" || scope.AssetClass != "securities" || scope.AccountID != "900001" ||
		scope.BrokerID != "huaxin" || scope.GatewayID != "shared" || len(scope.ScopeSHA256) != 64 ||
		strings.Contains(body, "fixture-live") || strings.Contains(body, "scope_live") || strings.Contains(body, "070001A") {
		t.Fatal("incorrect or private performance scope")
	}
	for query, want := range map[string]string{
		"daily?trade_date=20261210":                  `"net_asset":12345`,
		"series?date_from=20261210&date_to=20261210": `"end_net_asset":12345`,
		"economic-nav?trade_date=20261210":           `"close_economic_nav":12345`,
		"nav-reconciliations?trade_date=20261210":    `"reconciliation_id":"expected-nav"`,
		"series?trade_date=20261209":                 `"series":[]`,
		"economic-nav?trade_date=20261209":           `"navs":[]`,
	} {
		got := call("GET", performancePath+query, "", "", 200)
		if !strings.Contains(got, scope.ScopeSHA256) || !strings.Contains(got, want) ||
			strings.Contains(got, "foreign-nav") || strings.Contains(got, ":54321") || strings.Contains(got, `"account_id":"900004"`) {
			t.Fatalf("unexpected scoped result for %s: %s", query, got)
		}
	}
	for _, id := range []string{"900002", "900003", "900004"} {
		call("GET", "/v1/accounts/"+id+"/performance/series?trade_date=20261210", "", "", 403)
	}
	for _, q := range []string{"daily", "scope?profile=live", "economic-nav?trade_date=20261210&account_ids=900001",
		"series?date_from=20261210", "daily?trade_date=20261210&trade_date=20261210",
		"series?date_from=20261210&date_to=20261209", "series?trade_date=20261210&benchmark_security_id=000300.SH"} {
		call("GET", performancePath+q, "", "", 400)
	}
	call("GET", performancePath+"default-range", "", "", 404)
	call("POST", performancePath+"economic-nav/rebuild", "{}", "", 404)

	dir := t.TempDir()
	bin, file := filepath.Join(dir, "relayctl"), filepath.Join(dir, "routes.yaml")
	if out, err := exec.CommandContext(ctx, "go", "build", "-mod=readonly", "-o", bin, "../relayctl").CombinedOutput(); err != nil {
		t.Fatalf("build relayctl: %v: %s", err, out)
	}
	check := func(catalog, expected string, success bool) {
		t.Helper()
		if err := os.WriteFile(file, []byte(catalog), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.CommandContext(ctx, bin, "performance-scope-check", "-config", file, "-account", "900001", "-expect-scope", expected).Output()
		if (err == nil) != success || (!success && len(out) != 0) {
			t.Fatalf("unexpected scope check result: %v", err)
		}
		if success {
			var result struct {
				Matched  bool
				ReadOnly bool `json:"read_only"`
				Scope    redisstream.PerformanceScope
			}
			if json.Unmarshal(out, &result) != nil || !result.Matched || !result.ReadOnly || result.Scope != scope {
				t.Fatal("CLI did not verify the exact API scope")
			}
		}
	}
	check(plan, scope.ScopeSHA256, true)
	check(plan, strings.Repeat("a", 64), false)
	check(strings.Replace(plan, "070001A", "070001B", 1), scope.ScopeSHA256, false)
	check(strings.Replace(plan, "fixture-live", "other-source", 1), scope.ScopeSHA256, false)
	return scope.ScopeSHA256
}
