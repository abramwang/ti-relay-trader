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
	var invalid atomic.Bool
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
			fmt.Fprintf(w, `{"data":[{"security_id":"000001.SZ","trade_date":"%s","pre_close":8,"close":10}]}`, day)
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
	var n int
	err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM performance_position_cost_states)
	+ (SELECT count(*) FROM performance_nav_versions WHERE trade_date<'20261101')
	+ (SELECT count(*) FROM performance_nav_reconciliations WHERE trade_date<'20261101')`).Scan(&n)
	if err != nil || n != 0 || calls.Load() != before {
		t.Fatal("unsafe preview", err, n, calls.Load(), before)
	}
}
