package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
)

func TestAccountRoutesCheckExample(t *testing.T) {
	example, err := os.ReadFile("../../config/account-routes.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.NewReplacer("redis://", "redis://user:redacted@", "postgres://", "postgres://user:redacted@").Replace(string(example))
	path := filepath.Join(t.TempDir(), "routes.yaml")
	if err := os.WriteFile(path, []byte(plan), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runAccountRoutesCheck([]string{"-config", path}, &out); err != nil {
		t.Fatal(err)
	}
	var report struct {
		OfflineOnly bool                `json:"offline_only"`
		Accounts    []accountRouteCheck `json:"accounts"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if !report.OfflineOnly || len(report.Accounts) != 3 || strings.Contains(out.String(), ".invalid") || strings.Contains(out.String(), "redacted") {
		t.Fatalf("unexpected offline report: %s", out.String())
	}
	for i, a := range report.Accounts {
		if a.TradingEnabled || a.PerformanceEnabled != (i == 0) {
			t.Fatalf("unexpected permissions: %+v", a)
		}
	}
	if a := report.Accounts[2]; a.AccountID != "paper-002" || a.Environment != "test" || a.AssetClass != "futures" ||
		a.RedisProfile != "futures-paper" || a.StreamPrefix != "relay:test:v1:ctp_example:paper-002" {
		t.Fatalf("unexpected futures route: %+v", a)
	}
}

func TestReceiptsReviewRejectsWritesAndOrdinaryProfiles(t *testing.T) {
	base := []string{"-config", "../../config/account-routes.example.yaml", "-profile", "securities-live", "-account", "live-001"}
	for _, extra := range [][]string{nil, {"-account", "other"}, {"-execute"}, {"-bind-digest", "test"}, {"-config", "another"}, {"extra"}, {"-baseline-sources"}} {
		var out bytes.Buffer
		if err := runTestReceiptsReview(append(base, extra...), &out); err == nil || out.Len() != 0 {
			t.Fatal("invalid review produced a report", extra)
		}
	}
}

func TestReceiptsBaselineRejectsMixedModes(t *testing.T) {
	base := []string{"-config", "not-opened", "-profile", "p", "-account", "a", "-baseline-sources"}
	for _, extra := range [][]string{{"-baseline-sources"}, {"-baseline-sources=false"}, {"-execute"},
		{"-simulation-day"}, {"-simulation-day", "-asset-id", "a", "-positions-id", "b"},
		{"-simulation-day=false", "-asset-id", "a", "-positions-id", "b", "-orders-id", "c", "-fills-id", "d"},
		{"-asset-id", "a"}, {"-asset-id", "a", "-positions-id", "a"},
		{"-asset-id", "a", "-positions-id", "b", "-orders-id", "c"},
		{"-asset-id", "a", "-positions-id", "b", "-orders-id", "c", "-fills-id", "b"},
		{"-asset-id", "a", "-positions-id", "b", "-price", "1", "-qty", "100"},
		{"-asset-id", "a", "-positions-id", "b c"},
		{"-refresh-batch", "a", "-activity-batch", "b", "-price", "1", "-qty", "1", "-security-id", "600000.SH", "-side", "B"}} {
		var out bytes.Buffer
		if err := runTestReceiptsReview(append(base, extra...), &out); err == nil || !strings.HasPrefix(err.Error(), "usage:") || out.Len() != 0 {
			t.Fatal("mixed review reached configuration", extra, err)
		}
	}
	pair := []string{"-asset-id", "a", "-positions-id", "b"}
	for _, args := range [][]string{append(base, pair...), append(base, "-asset-id", "a", "-positions-id", "b", "-orders-id", "c", "-fills-id", "d"), append(base, "-simulation-day", "-asset-id", "a", "-positions-id", "b", "-orders-id", "c", "-fills-id", "d")} {
		if err := runTestReceiptsReview(args, io.Discard); err == nil || strings.HasPrefix(err.Error(), "usage:") {
			t.Fatal("valid pinned sample did not reach config check", err)
		}
	}
	if err := runTestReceiptsReview(append(base[:len(base)-1:len(base)-1], pair...), io.Discard); err == nil || !strings.HasPrefix(err.Error(), "usage:") {
		t.Fatal("sample without source review", err)
	}
}

func TestReceiptQueryRejectsInvalidArgumentsAndOrdinaryProfiles(t *testing.T) {
	base := []string{"-config", "../../config/account-routes.example.yaml", "-profile", "securities-live", "-account", "live-001", "-batch", "demo"}
	for _, extra := range [][]string{
		nil, {"-kind", "asset"}, {"-kind", "order.cancel", "-execute"},
		{"-kind", "activity"}, {"-kind", "activity", "-execute"}, {"-kind", "activity", "-kind", "refresh"},
		{"-kind", "orders", "-execute"}, {"-kind", "fills", "-execute"},
		{"-kind", "refresh", "-after-orders-heartbeat", "1-0"}, {"-kind", "activity", "-after-orders-heartbeat", "1-0", "-execute"},
		{"-kind", "refresh"}, {"-kind", "refresh", "-execute"}, {"-kind", "refresh", "-kind", "asset"},
		{"-kind", "asset", "-execute", "-execute"}, {"-kind", "asset", "-account", "paper-001"},
		{"-kind", "positions", "-execute=false"}, {"-kind", "asset", "-redis", "redacted"},
	} {
		var out bytes.Buffer
		err := runTestReceiptsQuery(append(base, extra...), &out)
		if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "redacted") {
			t.Fatal(extra, err, out.String())
		}
	}
}

func TestSecuritiesSnapshotRejectsLiveAndAmbiguousPublication(t *testing.T) {
	base := []string{"-config", "../../config/account-routes.example.yaml", "-profile", "securities-live",
		"-account", "live-001", "-trade-date", "2026-10-12", "-run-id", "r1"}
	for _, extra := range [][]string{
		{"-kind", "open", "-batch", "demo"}, {"-kind", "broker_close", "-batch", "demo", "-publish"},
		{"-kind", "close", "-capture-run-id", "r0", "-publish"},
		{"-kind", "close", "-capture-run-id", "r1"}, {"-kind", "broker_close", "-capture-run-id", "r0"},
		{"-kind", "open", "-batch", "demo", "-execute"}, {"-kind", "close", "-batch", "demo"},
		{"-kind", "open", "-batch", "demo", "-publish", "-publish"},
		{"-kind", "broker_close", "-batch", "demo", "-account", "other"},
		{"-kind", "broker_close", "-collect", "-publish"},
		{"-kind", "open", "-collect", "-publish", "-batch", "other"},
		{"-kind", "broker_close", "-collect", "-collect", "-publish"},
		{"-kind", "broker_close", "-collect=false", "-publish"},
		{"-kind", "close", "-capture-run-id", "r0", "-collect", "-publish"},
		{"-kind", "close", "-capture-run-id", "r0", "-verify-prices"},
		{"-kind", "close", "-capture-run-id", "r0", "-verify-prices", "-publish"},
		{"-kind", "close", "-capture-run-id", "r0", "-verify-prices", "-verify-prices"},
		{"-kind", "broker_close", "-collect", "-verify-prices"},
	} {
		var out bytes.Buffer
		err := runSecuritiesSnapshot(append(base, extra...), &out)
		if err == nil || out.Len() != 0 {
			t.Fatal("invalid snapshot produced a report", extra)
		}
		if !strings.HasPrefix(err.Error(), "usage:") && !strings.Contains(err.Error(), "isolated TEST receipt profile") {
			t.Fatal("did not reject before opening ledger", extra, err)
		}
	}
}

func TestSecuritiesSnapshotClosedWindowSkipsAllConnections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "paper.yaml")
	receipts := `redis_profiles:
  paper: {source_id: demo, worker_health_addr: "127.0.0.1:19229", test_receive_only: true, environment: test, asset_class: securities, url: "redis://fixture.invalid/2", database: {dsn: "postgres://fixture.invalid/daily_test", expected_name: daily_test}}
accounts:
  - {account_id: "00000009", enabled: true, daily_snapshots_enabled: true, environment: test, asset_class: securities, broker_id: huaxin, gateway_id: "00000009", redis_profile: paper}
`
	if err := os.WriteFile(path, []byte(receipts), 0600); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"open", "broker_close"} {
		for _, publish := range []bool{false, true} {
			args := []string{"-config", path, "-profile", "paper", "-account", "00000009", "-trade-date", "2001-01-01",
				"-run-id", "example", "-kind", kind, "-collect"}
			if publish {
				args = append(args, "-publish")
			}
			var out bytes.Buffer
			err := runSecuritiesSnapshot(args, &out)
			var result map[string]any
			if err == nil || !strings.Contains(err.Error(), "outside ordinary") || json.Unmarshal(out.Bytes(), &result) != nil ||
				result["batch"] != "daily-20010101-"+kind || result["command_published"] != false ||
				result["job_status"] != "not_started" || result["ready"] != false || result["check_only"] != !publish {
				t.Fatal("unsafe dispatch result", err, out.String())
			}
		}
	}
}

func TestSecuritiesCollectionBounds(t *testing.T) {
	day := time.Date(2026, 12, 21, 0, 0, 0, 0, timeutil.Location())
	for kind, bounds := range map[string][2]int{"open": {535, 555}, "broker_close": {900, 930}} {
		start, end := day.Add(time.Duration(bounds[0])*time.Minute), day.Add(time.Duration(bounds[1])*time.Minute)
		for _, at := range []time.Time{start, end.Add(-time.Nanosecond)} {
			if got, err := collectionDeadline(day, kind, at.UTC()); err != nil || !got.Equal(end) {
				t.Fatal(kind, at, got, err)
			}
		}
		for _, at := range []time.Time{start.Add(-time.Nanosecond), end, start.Add(24 * time.Hour)} {
			if _, err := collectionDeadline(day, kind, at); err == nil {
				t.Fatal("accepted outside window", kind, at)
			}
		}
	}
	if _, err := collectionDeadline(day, "close", day.Add(15*time.Hour)); err == nil {
		t.Fatal("valuation must never query broker")
	}
	r := redisstream.TestRefreshReport{State: "unknown"}
	if publicationStatus(r) != nil {
		t.Fatal("unknown publication must not claim no command sent")
	}
	r.Asset.Published = true
	if publicationStatus(r) != true {
		t.Fatal("lost first query on uncertain second command")
	}
}

func TestAccountRoutesCheckNoFallbackOrPartialOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid.yaml")
	if err := os.WriteFile(path, []byte("redis_profiles: redacted\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"-config", path}, {"-config", path, "unexpected"}} {
		var out bytes.Buffer
		err := runAccountRoutesCheck(args, &out)
		if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "redacted") {
			t.Fatalf("unexpected output or error: %d bytes, %v", out.Len(), err)
		}
	}
}

func TestAccountRoutesCheckLegacyPair(t *testing.T) {
	const live = `service: {environment: production}
redis: {env: prod, url: "redis://user:redacted@live.invalid:8000/0"}
database: {dsn: "postgres://user:redacted@db.invalid/live", expected_name: live}
worker: {embedded_ledger_sync: false}
accounts:
  - {account_id: live-01, broker_id: huaxin, gateway_id: g, stream_prefix: "relay:prod:v1:huaxin:g", enabled: true, trading_enabled: true}
  - {account_id: live-02, broker_id: huaxin, gateway_id: g, stream_prefix: "relay:prod:v1:huaxin:g", enabled: false}
`
	const paper = `service: {environment: test}
redis: {env: test, url: "redis://paper.invalid:8000/1"}
database: {dsn: "postgres://db.invalid/ledger_test", expected_name: ledger_test}
accounts:
  - {account_id: paper-01, broker_id: huaxin, gateway_id: g, stream_prefix: "relay:test:v1:huaxin:g", enabled: true, simulated: false}
`
	dir := t.TempDir()
	write := func(name, data string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	p, q := write("production.yaml", live), write("test.yaml", paper)
	args := []string{"-production-config", p, "-test-config", q}
	var out bytes.Buffer
	if err := runAccountRoutesCheck(args, &out); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Offline    bool                      `json:"offline_only"`
		Authorized *bool                     `json:"cutover_authorized"`
		Scopes     map[string]map[string]any `json:"legacy_securities"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if !report.Offline || report.Authorized == nil || *report.Authorized ||
		report.Scopes["production"]["configured"] != float64(2) || report.Scopes["production"]["gateways"] != float64(1) ||
		report.Scopes["production"]["legacy_trading_enabled"] != float64(1) ||
		report.Scopes["test"]["configured"] != float64(1) || report.Scopes["test"]["legacy_trading_enabled"] != float64(0) {
		t.Fatal("incorrect legacy summary")
	}
	checkPrivate := func(s string) {
		t.Helper()
		for _, private := range []string{"redacted", ".invalid", "live-01", "paper-01", "ledger_test", "relay:test:", dir} {
			if strings.Contains(s, private) {
				t.Fatal("private inputs leaked")
			}
		}
	}
	checkPrivate(out.String())
	no := func(flags ...string) {
		t.Helper()
		out.Reset()
		err := runAccountRoutesCheck(flags, &out)
		if err == nil || out.Len() != 0 {
			t.Fatal("accepted ambiguous flags or invalid legacy pair")
		}
		checkPrivate(err.Error())
	}
	no("-production-config", p)
	no("-test-config", q)
	no("-production-config", q, "-test-config", p)
	no(append(args, "-config", q)...)
	no(append(args, "-test-config", q)...)
	for _, invalid := range []string{
		strings.ReplaceAll(paper, "paper-01", "live-02"),
		strings.ReplaceAll(paper, "paper.invalid", "LIVE.INVALID."),
		strings.ReplaceAll(paper, "ledger_test", "live"),
		strings.ReplaceAll(paper, "env: test", "env: prod"),
		strings.ReplaceAll(paper, "service: {environment: test}", ""),
		paper + "---\nredacted: private\n",
	} {
		write("test.yaml", invalid)
		no(args...)
	}
}

func TestAccountHandoffCheckRequiresExplicitSecuritiesInputs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid.yaml")
	if err := os.WriteFile(path, []byte("service: [redacted"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RELAY_CONFIG_PATH", path)
	const catalog = "../../config/account-routes.example.yaml"
	for _, args := range [][]string{
		nil,
		{"-config", catalog, "-profile", "securities-paper"},
		{"-config", catalog, "-profile", "futures-paper", "-legacy-config", path},
		{"-config", catalog, "-profile", "securities-paper", "-legacy-config", path},
		{"-config", path, "-profile", "securities-paper", "-legacy-config", path},
		{"-config", catalog, "-profile", "securities-paper", "-legacy-config", path, "redacted"},
	} {
		var out bytes.Buffer
		err := runAccountHandoffCheck(args, &out)
		if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "redacted") {
			t.Fatalf("unexpected output or error: %d bytes, %v", out.Len(), err)
		}
	}
}

func TestReceiptPreparationDoesNotApplyByDefault(t *testing.T) {
	for _, flags := range [][]string{
		{"-bind-digest", ""}, {"-bind-digest", "bad"}, {"-verify-history"},
		{"-profile", "other"}, {"-bind-digest", strings.Repeat("a", 64), "-bind-digest", strings.Repeat("b", 64)},
	} {
		args := append([]string{"-config", "missing", "-legacy-config", "legacy", "-profile", "paper"}, flags...)
		var out bytes.Buffer
		if err := runHandoffCommand("test-receipts-prepare", args, &out); err == nil || out.Len() != 0 || !strings.Contains(err.Error(), "valid options") {
			t.Fatalf("invalid flags reached configuration: %v", err)
		}
	}
	if err := runAccountHandoffCheck([]string{"-bind-digest", strings.Repeat("a", 64)}, new(bytes.Buffer)); err == nil {
		t.Fatal("read-only command accepted write option")
	}
}

func TestPerformanceScopeCheckRejectsAmbiguousOrIneligibleSelection(t *testing.T) {
	const catalog = "../../config/account-routes.example.yaml"
	t.Setenv("RELAY_CONFIG_PATH", catalog)
	digest := strings.Repeat("a", 64)
	for _, args := range [][]string{
		nil,
		{"-account", "live-001", "-expect-scope", digest},
		{"-config", catalog, "-account", "live-001"},
		{"-config", catalog, "-account", "live-001", "-expect-scope", "redacted"},
		{"-config", catalog, "-account", "live-001", "-account", "paper-001", "-expect-scope", digest},
		{"-config", catalog, "-account", "live-001", "-expect-scope", digest, "-persist"},
		{"-config", catalog, "-account", "paper-001", "-expect-scope", digest},
		{"-config", catalog, "-account", "paper-002", "-expect-scope", digest},
		{"-config", catalog, "-account", "live-001-funds", "-expect-scope", digest},
	} {
		var out bytes.Buffer
		err := runPerformanceScopeCheck(args, &out)
		if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "redacted") || strings.Contains(err.Error(), "binding not verified") {
			t.Fatalf("unexpected output or late rejection: %d bytes, %v", out.Len(), err)
		}
	}
}
