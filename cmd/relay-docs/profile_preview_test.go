package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

func verifyProfilePreview(t *testing.T, cfg config.Config, db *sql.DB, scope string) {
	ctx := t.Context()
	var calls, bars atomic.Int32
	var invalid, revised, changeSnapshot atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		switch r.URL.Path {
		case "/v1/metadata/trading-day":
			day := q.Get("date")
			prev := map[string]string{"20261008": "20260930", "20261011": "20261009", "20261010": "20261009"}[day]
			if prev == "" {
				prev = day
			}
			fmt.Fprintf(w, `{"data":{"date":"%s","is_trading_day":%t,"previous_or_current_trading_date":"%s"}}`, day, day == prev, prev)
		case "/v1/market/bars":
			bars.Add(1)
			if q.Get("data_scope") != "historical" || q.Get("security_ids") != "000001.SZ" || q.Get("start_date") != "20261012" || q.Get("adjustment") != "none" {
				t.Errorf("unverified price lookup %v", q)
			}
			day := "20261012"
			if invalid.Load() {
				day = "20261009"
			}
			if changeSnapshot.Swap(false) {
				// A concurrent update even with identical values must prevent
				// committing the older read snapshot after the market call.
				if _, err := db.ExecContext(ctx, `UPDATE asset_snapshots SET cash_total=cash_total
					WHERE account_id='900001' AND trade_date='20261012' AND snapshot_type='open'`); err != nil {
					t.Error(err)
				}
			}
			pre := 8
			if revised.Load() {
				pre = 9
			}
			fmt.Fprintf(w, `{"data":[{"security_id":"000001.SZ","trade_date":"%s","pre_close":%d,"close":10}]}`, day, pre)
		case "/v1/metadata/instruments":
			fmt.Fprint(w, `{"data":[{"security_id":"000001.SZ","instrument_type":"stock"}]}`)
		default:
			fmt.Fprint(w, `{"data":[]}`)
		}
	}))
	defer upstream.Close()
	call := snapshotProfileRequest(t, cfg, db, upstream.URL)
	path := func(day string) string {
		query := "account_ids=900004,900001&trade_date=" + day
		body := call("GET", "/v1/accounts/900001/positions/baseline?"+query, "", "", 200)
		var res struct{ Data ledger.PositionBaselinePage }
		if err := json.Unmarshal([]byte(body), &res); err != nil || res.Data.Baseline.Completeness != "complete" {
			t.Fatal("fixture baseline", err, body)
		}
		return performancePath + "preview?" + query + "&baseline_id=" + res.Data.Baseline.BaselineID + "&expected_scope_sha256=" + scope
	}
	day, empty := path("20261012"), path("20261009")
	for query, code := range map[string]int{
		day + "&persist=true": 400, day + "&trade_date=20261012": 400,
		strings.Replace(day, "900004,", "", 1):                  409,
		strings.Replace(day, "900004,", "900002,", 1):           400,
		strings.Replace(day, scope, strings.Repeat("0", 64), 1): 409,
		strings.Replace(day, "20261012", "20261009", 1):         409,
		strings.Replace(day, "/900001/", "/900004/", 1):         403,
	} {
		call("GET", query, "", "", code)
	}
	if calls.Load() != 0 {
		t.Fatal("market read before verification")
	}
	check := func(path, status string, want ...string) {
		t.Helper()
		body := call("GET", path, "", "", 200)
		var out struct{ Data struct{ Status string } }
		if err := json.Unmarshal([]byte(body), &out); err != nil || out.Data.Status != status ||
			strings.Contains(body, "private-fixture") || strings.Contains(body, "070001A") || strings.Contains(body, `"persisted":true`) {
			t.Fatalf("unexpected preview: %v %s", err, body)
		}
		for _, field := range append(want, scope, `"preview_only":true`, `"account_ids":["900001","900004"]`, `"cost_ledger":`, `"economic_nav":`) {
			if !strings.Contains(body, field) {
				t.Fatal("preview missing "+field, body)
			}
		}
	}
	check(empty, "blocked", "missing_performance_inception")
	if _, err := ledger.NewRepository(db).UpsertPerformanceInception(ctx, ledger.PerformanceInception{
		AccountID: "900001", InceptionDate: "2026-10-09", Status: "confirmed", CleanStart: true, OpeningCash: 100,
		RawPayload: map[string]any{"native": "private-fixture"}, Description: "private-fixture", ConfirmedBy: "private-fixture",
	}); err != nil {
		t.Fatal(err)
	}
	check(empty, "preview", `"open_run_id":"empty"`, `"capture_run_id":"capture-1"`, `"close_run_id":"close-1"`, `"close_economic_nav":100`)
	if bars.Load() != 0 {
		t.Fatal("empty account borrowed another day's positions")
	}
	check(day, "blocked", `"open_run_id":"open-valid"`, `"capture_run_id":"capture-2"`, `"close_run_id":"close-2"`, `"opening_valuation_date":"2026-10-09"`, `"broker_close_quantity":33`)
	if bars.Load() != 1 {
		t.Fatal("expected a single price read", bars.Load())
	}
	invalid.Store(true)
	call("GET", day, "", "", 503)
	invalid.Store(false)
	checkRows := func(want int) {
		t.Helper()
		var n int
		err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM performance_position_cost_states)
		+ (SELECT count(*) FROM performance_nav_versions WHERE trade_date<'20261101')
		+ (SELECT count(*) FROM performance_nav_reconciliations WHERE trade_date<'20261101')`).Scan(&n)
		if err != nil || n != want {
			t.Fatal("net, reconciliation and cost rows", n, err)
		}
	}
	checkRows(0)
	publicationPath := func(path string, status string) string {
		t.Helper()
		body := call("GET", path, "", "", 200)
		var out struct {
			Data struct {
				Status string
				Digest string `json:"preview_sha256"`
			}
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil || out.Data.Status != status || len(out.Data.Digest) != 64 {
			t.Fatal("unexpected preview", err, body)
		}
		return strings.Replace(path, "preview?", "publish?", 1) + "&expected_preview_sha256=" + out.Data.Digest
	}
	blocked := publicationPath(day, "blocked")
	call("POST", blocked, "", "", 403)
	cfg.Performance.ProfilePublishEnabled = true
	write := snapshotProfileRequest(t, cfg, db, upstream.URL)
	write("POST", blocked, "", "", 409)
	write("POST", strings.Split(blocked, "&expected_preview_sha256=")[0], "", "", 400)
	write("POST", strings.Replace(blocked, "/900001/", "/900004/", 1), "", "", 403)
	write("POST", strings.Replace(blocked, scope, strings.Repeat("0", 64), 1), "", "", 409)
	write("POST", strings.Replace(blocked, "900004,", "", 1), "", "", 409)
	write("POST", blocked, `{"cost_ledger":{}}`, "", 400)
	if _, err := ledger.NewRepository(db).UpsertPerformanceInception(ctx, ledger.PerformanceInception{
		AccountID: "900001", InceptionDate: "2026-10-12", Status: "confirmed", OpeningCash: 100,
		CostSource: "meridian_pre_close_mark_to_market",
	}); err != nil {
		t.Fatal(err)
	}
	target := publicationPath(day, "preview")
	write("POST", blocked, "", "", 409)
	revised.Store(true)
	write("POST", target, "", "", 409)
	revised.Store(false)
	changeSnapshot.Store(true)
	write("POST", target, "", "", 409)
	if changeSnapshot.Load() {
		t.Fatal("missing concurrent snapshot change")
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`ALTER TABLE performance_nav_reconciliations ADD CONSTRAINT reject_pair CHECK(trade_date <> '20261012')`)
	write("POST", target, "", "", 503)
	checkRows(0)
	exec("ALTER TABLE performance_nav_reconciliations DROP CONSTRAINT reject_pair")
	if _, err := ledger.NewRepository(db).UpsertPositionCostState(ctx, ledger.PositionCostState{
		AccountID: "900001", TradeDate: "2026-10-12", Symbol: "000001", Exchange: "SZ", CloseTotalCost: 11,
	}); err != nil {
		t.Fatal(err)
	}
	write("POST", target, "", "", 409)
	checkRows(1)
	exec("DELETE FROM performance_position_cost_states WHERE account_id='900001' AND trade_date='20261012' AND close_total_cost=11")
	checkRows(0)
	for _, outcome := range []string{"created", "reused"} {
		body := write("POST", target, "", "", 200)
		for _, field := range []string{`"publication":"` + outcome + `"`, `"cost_rows":1`, `"status":"provisional"`, `"version":1`, `"persisted":true`} {
			if !strings.Contains(body, field) {
				t.Fatal("unexpected publication", body)
			}
		}
		checkRows(3)
	}
	var matches bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM performance_position_cost_states c
		JOIN performance_nav_versions n USING (account_id,trade_date)
		JOIN performance_nav_reconciliations r USING (account_id,trade_date,performance_nav_pk)
		WHERE c.account_id='900001' AND c.trade_date='20261012' AND c.close_quantity=33 AND c.open_total_cost=264
		AND n.is_current AND n.close_economic_nav=430 AND r.provisional_close_nav=n.close_economic_nav
		AND r.details#>>'{grouped_inputs,open_run_id}'='open-valid'
		AND r.details#>>'{grouped_inputs,capture_run_id}'='capture-2'
		AND r.details#>>'{grouped_inputs,close_run_id}'='close-2'
		AND r.details->>'grouped_preview_sha256'=$1)`, strings.Split(target, "&expected_preview_sha256=")[1]).Scan(&matches); err != nil || !matches {
		t.Fatal("published facts differ", err)
	}
	exec("UPDATE performance_position_cost_states SET close_total_cost=1 WHERE trade_date='20261012'")
	write("POST", target, "", "", 409)
	before := calls.Load()
	for _, stmt := range []string{
		"UPDATE asset_snapshots SET cash_total=cash_total+1 WHERE trade_date='20261009' AND snapshot_type='close' AND account_id='900001'",
		"UPDATE position_snapshots SET quantity=quantity+1 WHERE trade_date='20261012' AND snapshot_type='open' AND account_id='900001'",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	call("GET", day, "", "", 409)
	call("GET", empty, "", "", 409)
	write("POST", target, "", "", 409)
	checkRows(3)
	if calls.Load() != before {
		t.Fatal("unsafe preview", calls.Load(), before)
	}
}
