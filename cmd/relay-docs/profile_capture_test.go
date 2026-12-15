package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
)

type captureScenario struct{ empty, incomplete, inconsistent bool }

func captureFixture(t *testing.T, live *sql.DB, job string) func(string, time.Time, captureScenario) string {
	ctx := t.Context()
	repo := ledger.NewRepository(live)
	streamMS := 200
	if job == "pre_open_init" {
		streamMS = 201
	}
	sequence := 0
	encode := func(v any) string {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	return func(run string, start time.Time, test captureScenario) string {
		t.Helper()
		var accounts []any
		for _, id := range []string{"900001", "900004"} {
			query := func(action, kind string, payload any, last bool) map[string]any {
				t.Helper()
				sequence++
				key := fmt.Sprintf("fixture-%s-%d", job, sequence)
				at := start.Add(time.Duration(sequence)*time.Second + 789*time.Nanosecond)
				status := "completed"
				if !last {
					status = "partial"
				}
				body := encode(map[string]any{
					"protocol": "relay.stream.v1", "message_type": "reply", "action": action, "result_type": kind,
					"origin_message_id": key, "message_id": "reply-" + key, "status": status, "chunk": map[string]bool{"is_last": last},
					"routing":     map[string]string{"env": "prod", "broker_id": "huaxin", "gateway_id": "shared", "account_id": id},
					"produced_at": at, "payload": payload,
				})
				stream := "relay:prod:v1:huaxin:shared:reply"
				if test.inconsistent && id == "900004" && kind == "position_page" {
					stream = "relay:test:v1:huaxin:shared:reply"
				}
				err := repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{
					StreamRef: ledger.StreamRef{Key: stream, ID: fmt.Sprintf("%d-%d", streamMS, sequence)},
					SourceRef: ledger.SourceRef{OriginMessageID: key}, Role: "reply", Direction: "out", AccountID: id,
					MessageType: "reply", Action: action, Status: status, Body: json.RawMessage(body), BodyText: body, ReceivedAt: at.Add(time.Millisecond),
				})
				if err != nil {
					t.Fatal(err)
				}
				// The caller claims success even for a missing last page. Trust the archive.
				return map[string]any{"account_id": id, "action": action, "origin_message_id": key, "success": true,
					"terminal": true, "terminal_count": 1, "reply_count": 1}
			}
			native := id
			if id == "900001" {
				native = "070001A"
			}
			items := []any{}
			if !test.empty {
				items = append(items, map[string]any{"account_id": id, "symbol": "000001", "exchange": "SZ", "quantity": 33, "sellable_qty": 22, "last_price": 88})
			}
			value := 0
			if test.inconsistent && id == "900001" {
				value = 10
			}
			cash := 100
			if job == "pre_open_init" && id == "900004" {
				cash = 0
			}
			asset := query("account.asset.query", "asset_page", map[string]any{"account": map[string]any{
				"account_id": native, "cash_total": cash, "cash_available": 90, "net_asset": cash, "market_value": value}}, true)
			positions := query("account.positions.query", "position_page", map[string]any{"items": items}, !(test.incomplete && id == "900004"))
			accounts = append(accounts, map[string]any{"account_id": id, "refresh_freshness": map[string]any{
				"ok": true, "refresh_started_at": start, "asset_fresh": true, "positions_fresh": true,
				"query_terminals": map[string]any{"asset": asset, "positions": positions},
			}})
		}
		return encode(map[string]any{"run_id": run, "report": map[string]any{
			"job": job, "ok": true, "dry_run": false, "skip_refresh": false,
			"selected_account_ids": []string{"900001", "900004"}, "accounts": accounts,
			"account_scope": map[string]any{"environment": "production", "asset_class": "securities", "performance_only": false},
			"trading_day":   map[string]any{"target_trade_date": start.Format("20060102")},
		}})
	}
}

func verifyProfileBrokerClose(t *testing.T, call profileCall, live, paper *sql.DB) {
	const path = "/v1/jobs/post_close_capture/snapshots?account_ids=900004,900001"
	const runs = "/v1/jobs/post_close_capture/runs?account_ids=900001,900004"
	ctx := t.Context()
	start := time.Date(2026, 10, 9, 15, 1, 0, 0, timeutil.Location())
	prepare := captureFixture(t, live, "post_close_capture")
	count := func(db *sql.DB, assets, positions, jobs int) {
		t.Helper()
		var a, p, j int
		err := db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM asset_snapshots WHERE snapshot_type='broker_close'),
			(SELECT count(*) FROM position_snapshots WHERE snapshot_type='broker_close'),
			(SELECT count(*) FROM job_runs WHERE report_json ? 'broker_close_snapshot')`).Scan(&a, &p, &j)
		if err != nil || a != assets || p != positions || j != jobs {
			t.Fatal("publication totals", a, p, j, err)
		}
	}
	first := prepare("capture-1", start, captureScenario{empty: true, incomplete: true})
	call("POST", path, strings.Replace(first, `"dry_run":false`, `"dry_run":true`, 1), "", 400)
	call("POST", strings.Replace(path, "900004", "900002", 1), first, "", 400)
	call("POST", path, first[:len(first)-1]+`,"environment":"test"}`, "", 400)
	call("POST", runs, strings.Replace(first, `"dry_run":false`, `"broker_close_snapshot":{}`, 1), "", 400)
	count(live, 0, 0, 0)
	result := call("POST", path, first, "", 202)
	for _, fragment := range []string{`"status":"failed"`, `"snapshot_account_ids":["900001"]`, `"positions_count":0`, "query_archive_incomplete_or_inconsistent"} {
		if !strings.Contains(result, fragment) {
			t.Fatal("missing account failure or full empty", fragment, result)
		}
	}
	count(live, 1, 0, 1)
	call("POST", path, first, "", 409)
	call("POST", runs, first, "", 409)
	call("POST", path, strings.Replace(first, "capture-1", "collision", 1), "", 409)
	count(live, 1, 0, 1)
	start = start.AddDate(0, 0, 3)
	second := prepare("capture-2", start, captureScenario{})
	if _, err := live.ExecContext(ctx, "ALTER TABLE position_snapshots ADD CONSTRAINT reject_fixture CHECK (account_id <> '900004')"); err != nil {
		t.Fatal(err)
	}
	call("POST", path, second, "", 503)
	count(live, 1, 0, 1)
	if _, err := live.ExecContext(ctx, "ALTER TABLE position_snapshots DROP CONSTRAINT reject_fixture"); err != nil {
		t.Fatal(err)
	}
	call("POST", path, second, "", 202)
	if got := call("GET", runs+"&trade_date=20261012", "", "", 200); !strings.Contains(got, `"position_snapshots":2`) || !strings.Contains(got, `"status":"succeeded"`) {
		t.Fatal("missing successful job", got)
	}
	count(live, 3, 2, 2)
	count(paper, 0, 0, 0)
	var matched int
	err := live.QueryRowContext(ctx, `SELECT count(*) FROM asset_snapshots a JOIN position_snapshots p
		USING (account_id, trade_date, snapshot_type, captured_at) JOIN job_runs j ON j.run_id=a.raw_payload->>'run_id'
		WHERE j.run_id='capture-2' AND a.raw_payload->>'relay_job_scope'=j.report_json->>'relay_job_scope'
		AND p.raw_payload->>'relay_job_scope'=j.report_json->>'relay_job_scope' AND a.cash_total=100
		AND p.quantity=33 AND p.sellable_qty=22 AND a.captured_at > (a.raw_payload#>>'{asset,updated_at}')::timestamptz`).Scan(&matched)
	if err != nil || matched != 2 {
		t.Fatal("broken snapshot identity or observation time", matched, err)
	}
	start = start.AddDate(0, 0, 1)
	invalid := call("POST", path, prepare("capture-3", start, captureScenario{empty: true, inconsistent: true}), "", 202)
	if !strings.Contains(invalid, "empty_positions_with_market_value") || !strings.Contains(invalid, "query_archive_incomplete_or_inconsistent") ||
		!strings.Contains(invalid, `"snapshot_account_ids":[]`) {
		t.Fatal("inconsistent observations treated as empty", invalid)
	}
	count(live, 3, 2, 3)
}
