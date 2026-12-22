package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/timeutil"
)

func verifyProfileOpen(t *testing.T, cfg config.Config, live, paper *sql.DB) {
	const path = "/v1/jobs/pre_open_init/snapshots?account_ids=900004,900001"
	const runs = "/v1/jobs/pre_open_init/runs?account_ids=900001,900004"
	ctx := t.Context()
	var bars atomic.Int32
	var missing atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/v1/metadata/trading-day":
			date := q.Get("date")
			previous, ok := map[string]string{"20261008": "20260930", "20261009": "20261009", "20261011": "20261009", "20261012": "20261012"}[date]
			if !ok {
				t.Errorf("unexpected calendar date %s", date)
			}
			fmt.Fprintf(w, `{"data":{"date":"%s","is_trading_day":%t,"previous_or_current_trading_date":"%s"}}`, date, date == previous, previous)
		case "/v1/market/bars":
			bars.Add(1)
			if q.Get("start_date") != "20261009" || q.Get("end_date") != "20261009" || q.Get("security_ids") != "000001.SZ" ||
				q.Get("data_scope") != "historical" || q.Get("adjustment") != "none" || q.Get("frequency") != "1d" {
				t.Errorf("incorrect opening mark request %v", q)
			}
			if missing.Load() {
				fmt.Fprint(w, `{"data":[]}`)
				return
			}
			fmt.Fprint(w, `{"data":[{"trade_date":20261009,"security_id":"000001.SZ","close":"8","open":9}]}`)
		default:
			t.Errorf("unexpected market request %v", r.URL)
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	call := snapshotProfileRequest(t, cfg, live, upstream.URL)
	prepare := captureFixture(t, live, "pre_open_init")
	day := time.Date(2026, 10, 12, 9, 1, 0, 0, timeutil.Location())
	body := prepare("open-valid", day, captureScenario{})
	call("POST", path, strings.Replace(body, `"trading_day":{`, `"trading_day":{"is_trading_day":false,`, 1), "", 400)
	for _, key := range []string{"open_snapshot", "open_snapshot_run_id", "skip_refresh"} {
		modified := strings.Replace(body, `"skip_refresh":false`, `"skip_refresh":false,"`+key+`":true`, 1)
		if key == "skip_refresh" {
			modified = strings.Replace(body, `"skip_refresh":false`, `"skip_refresh":true`, 1)
		}
		call("POST", path, modified, "", 400)
	}
	call("POST", strings.Replace(path, "900004", "900002", 1), body, "", 400)
	call("POST", strings.Replace(path, "900004,", "", 1), body, "", 400)
	call("POST", runs, strings.Replace(body, `"dry_run":false`, `"open_snapshot":{}`, 1), "", 400)
	call("POST", path, prepare("weekend", day.AddDate(0, 0, -1), captureScenario{}), "", 409)
	late := call("POST", path, prepare("auction", day.Add(14*time.Minute), captureScenario{}), "", 202)
	if !strings.Contains(late, `"snapshot_account_ids":[]`) || !strings.Contains(late, `"status":"failed"`) {
		t.Fatal("admitted intraday evidence", late)
	}
	empty := call("POST", path, prepare("empty", day.AddDate(0, 0, -3), captureScenario{empty: true, incomplete: true}), "", 202)
	if !strings.Contains(empty, `"snapshot_account_ids":["900001"]`) || !strings.Contains(empty, `"positions_count":0`) ||
		!strings.Contains(empty, `"status":"failed"`) || !strings.Contains(empty, "query_archive_incomplete_or_inconsistent") || bars.Load() != 0 {
		t.Fatal("empty or incomplete account misclassified", empty)
	}
	count := func(db *sql.DB, want int) {
		t.Helper()
		var n int
		err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM asset_snapshots WHERE trade_date='20261012' AND snapshot_type='open')
			+(SELECT count(*) FROM position_snapshots WHERE trade_date='20261012' AND snapshot_type='open')
			+(SELECT count(*) FROM job_runs WHERE run_id='open-valid')`).Scan(&n)
		if err != nil || n != want {
			t.Fatal("unexpected snapshot publication", n, want, err)
		}
	}
	missing.Store(true)
	call("POST", path, body, "", 503)
	count(live, 0)
	missing.Store(false)
	if _, err := live.ExecContext(ctx, `ALTER TABLE position_snapshots ADD CONSTRAINT reject_open CHECK(snapshot_type <> 'open' OR account_id <> '900004')`); err != nil {
		t.Fatal(err)
	}
	call("POST", path, body, "", 503)
	count(live, 0)
	if _, err := live.ExecContext(ctx, "ALTER TABLE position_snapshots DROP CONSTRAINT reject_open"); err != nil {
		t.Fatal(err)
	}
	saved := call("POST", path, body, "", 202)
	for _, part := range []string{`"status":"succeeded"`, `"valuation_trade_date":"2026-10-09"`, `"snapshot_type":"open"`, `"snapshot_only":false`, `"position_snapshots":2`} {
		if !strings.Contains(saved, part) {
			t.Fatal("missing opening receipt", part, saved)
		}
	}
	call("POST", path, body, "", 409)
	call("POST", path, strings.Replace(body, "open-valid", "different", 1), "", 409)
	call("POST", runs, body, "", 409)
	history := call("GET", runs+"&trade_date=20261012", "", "", 200)
	if !strings.Contains(history, `"open_snapshot_run_id":"open-valid"`) {
		t.Fatal("missing opening proof", history)
	}
	count(live, 5)
	count(paper, 0)
	const base = "/v1/accounts/900001/positions/baseline?snapshot_type=open&account_ids=900001,900004&trade_date="
	for _, tc := range []struct{ url, state, evidence string }{
		{base + "20261012", "complete", `"sellable_qty":22`},
		{base + "20261009", "complete", `"missing_security_means_zero":true`},
		{strings.Replace(base, "900001/", "900004/", 1) + "20261009", "unavailable", `"missing_security_means_zero":false`},
	} {
		got := call("GET", tc.url, "", "", 200)
		if !strings.Contains(got, `"completeness":"`+tc.state+`"`) || !strings.Contains(got, tc.evidence) ||
			!strings.Contains(got, `"execution_ready":false`) {
			t.Fatal("unexpected account opening proof", got)
		}
	}
	call("GET", strings.Replace(base, ",900004", "", 1)+"20261012", "", "", 409)
	var n int
	err := live.QueryRowContext(ctx, `SELECT count(*) FROM asset_snapshots a JOIN position_snapshots p USING(account_id,trade_date,snapshot_type,captured_at)
		JOIN job_runs j ON a.raw_payload->>'run_id'=j.run_id
		WHERE j.run_id='open-valid' AND a.snapshot_type='open' AND a.trade_date='20261012'
		AND a.raw_payload->>'relay_job_scope'=j.report_json->>'relay_job_scope'
		AND p.raw_payload->>'relay_job_scope'=j.report_json->>'relay_job_scope'
		AND a.raw_payload#>>'{valuation,trade_date}'='2026-10-09' AND p.raw_payload#>>'{valuation,source}'='meridian_1d_previous_close'
		AND p.raw_payload#>>'{broker_position,last_price}'='88'
		AND p.quantity=33 AND p.sellable_qty=22 AND p.market_value=264 AND a.market_value=264
		AND a.reverse_repo_receivable=0 AND a.net_asset=CASE WHEN a.account_id='900001' THEN 364 ELSE 264 END`).Scan(&n)
	if err != nil || n != 2 {
		t.Fatal("opening cash/marks or grouping not preserved", n, err)
	}
}
