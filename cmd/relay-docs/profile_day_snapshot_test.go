package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/events"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/terminalquery"
	"ti-relay-trader/internal/timeutil"
)

func TestPositionBaselineDayReceipt(t *testing.T) {
	dsn, db := profilePG(t, isolatedPGConfig(t), "daily_test")
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const id = "00000009"
	const prefix = "relay:test:v1:huaxin:" + id
	const path = "/v1/accounts/" + id + "/positions/baseline?trade_date="
	catalog := fmt.Sprintf(`redis_profiles:
  paper: {source_id: demo, worker_health_addr: "127.0.0.1:19229", test_receive_only: true, environment: test, asset_class: securities, url: "redis://fixture.invalid/2", database: {dsn: %q, expected_name: daily_test}}
accounts:
  - {account_id: %q, enabled: true, daily_snapshots_enabled: true, environment: test, asset_class: securities, broker_id: huaxin, gateway_id: %q, redis_profile: paper}
`, dsn, id, id)
	routes, err := config.DecodeAccountRoutes(strings.NewReader(catalog))
	must(err)
	cfg, err := routes.SecuritiesReviewConfig("paper")
	must(err)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path == "/v1/metadata/trading-day" {
			d := q.Get("date")
			fmt.Fprintf(w, `{"data":{"date":%q,"is_trading_day":true,"previous_or_current_trading_date":%q}}`, d, d)
			return
		}
		if r.URL.Path != "/v1/market/bars" || q.Get("adjustment") != "none" || q.Get("start_date") != "20261012" {
			t.Error("unexpected valuation", r.URL)
			w.WriteHeader(400)
			return
		}
		var bars []any
		for _, symbol := range strings.Split(q.Get("security_ids"), ",") {
			bars = append(bars, map[string]any{"trade_date": "20261012", "security_id": symbol, "close": 10})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": bars})
	}))
	defer upstream.Close()
	cfg.Market.BaseURL = upstream.URL
	_, err = db.ExecContext(ctx, "INSERT INTO accounts(account_id,broker_id,enabled,trading_enabled) VALUES($1,'huaxin',true,false)", id)
	must(err)
	repo := ledger.NewRepository(db)
	live := config.Default()
	live.Service.Environment, live.Service.Mode, live.Database.ExpectedName = config.EnvironmentProduction, config.ModeDocs, "live"
	reader, err := terminalLedgerConfig(live, cfg)
	must(err)
	orders, err := orderflow.New(orderflow.Options{Config: reader, Ledger: repo})
	must(err)
	cache := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	defer cache.Close()
	portal := func(receiver config.Config) profileCall {
		s := portalServer{cfg: live, controls: map[string]*accountControls{"test/" + id: {paper: &hxTerminal{
			account: id, receiver: receiver, cache: cache, db: db, verify: func(context.Context, string) error { return nil },
		}}}, testQueryScopes: map[string]string{id: terminalquery.Scope(cfg, id)},
			readLedger: &api.SecuritiesProfile{Config: reader, Dependencies: api.Dependencies{Orders: orders, Settlements: repo, Jobs: repo,
				DatabasePing: db.PingContext, AccountEvents: func(string) *events.Hub { return nil }, EventBridgePing: db.PingContext}}}
		handler, e := s.securitiesAPI(api.Dependencies{}, id, "")
		must(e)
		return profileRequest(t, handler)
	}
	call := portal(cfg)
	const history = "/v1/jobs/pre_open_init/runs?account_ids=" + id + "&trade_date=2026-10-12"
	const settlements = "/v1/jobs/post_close_settlement/runs?account_ids=" + id + "&trade_date="
	call("POST", settlements+"2026-10-12", "{}", "", 404)
	call("GET", settlements+"2026-10-12&environment=production", "", "", 400)
	call("GET", "/v1/jobs/pre_open_init/runs?account_ids=foreign", "", "", 400)
	call("GET", history+"&environment=production", "", "", 400)
	call("GET", "/v1/jobs/performance_daily/runs?account_ids="+id, "", "", 404)
	call("POST", history, "{}", "", 404)
	check := func(body string, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(body, p) {
				t.Fatal("missing", p, body[:min(len(body), 500)])
			}
		}
	}
	check(call("GET", path+"20261012", "", "", 200), `"completeness":"unavailable"`, `"missing_security_means_zero":false`)
	check(call("GET", history, "", "", 200), `"count":0`, `"environment":"test"`)
	check(call("GET", "/v1/accounts/"+id+"/status", "", "", 200), `"positions.close_baseline.v1"`, `"positions.open_baseline.v1"`, `"trading_enabled":false`)
	call("GET", path+"20261012&account_ids="+id, "", "", 400)
	call("POST", "/v1/accounts/"+id+"/positions/refresh", "", "", 404)
	call("POST", "/v1/orders", `{"account_id":"00000009"}`, "", 403)
	seq := 0
	hash := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	binding := hash(`test-receive-only.v1:["paper","test","demo",2,"daily_test",[["` + prefix + `","` + id + `",""]]]`)
	encode := func(x any) string { raw, e := json.Marshal(x); must(e); return string(raw) }
	wire := map[string]string{"env": "test", "broker_id": "huaxin", "account_id": id, "gateway_id": id}
	archive := func(role string, at time.Time, body string) {
		t.Helper()
		var m struct {
			MessageType    string `json:"message_type"`
			MessageID      string `json:"message_id"`
			Origin         string `json:"origin_message_id"`
			RequestID      string `json:"request_id"`
			Key            string `json:"idempotency_key"`
			Action, Status string
		}
		must(json.Unmarshal([]byte(body), &m))
		seq++
		ref := ledger.StreamRef{Key: prefix + ":" + role, ID: fmt.Sprintf("100-%d", seq)}
		direction := "out"
		if role == "cmd.query" {
			direction, m.Origin = "in", m.MessageID
		}
		must(repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{StreamRef: ref, SourceRef: ledger.SourceRef{
			OriginMessageID: m.Origin, RequestID: m.RequestID, IdempotencyKey: m.Key, CorrelationID: m.RequestID},
			Role: role, Direction: direction, AccountID: id, MessageType: m.MessageType, Action: m.Action, Status: m.Status,
			Body: json.RawMessage(body), BodyText: body, ReceivedAt: at.Add(time.Millisecond)}))
		if role == "reply" {
			must(repo.UpsertStreamCheckpoint(ctx, ledger.StreamCheckpoint{StreamKey: ref.Key, Role: role, LastStreamID: ref.ID,
				Metadata: map[string]any{"receive_only": true, "profile_body_sha256": hash(body), "profile_binding_sha256": binding}}))
		}
	}
	fixture := func(day, variant string, n int) api.ReceiptSnapshot {
		t.Helper()
		at, e := time.ParseInLocation("2006-01-02 15:04:05", day+" 15:01:00", timeutil.Location())
		must(e)
		if variant == "late" {
			at = at.Add(29 * time.Minute)
		}
		if variant == "open" {
			at = at.Add(-6 * time.Hour)
		}
		indexed := variant == "open" || variant == "skew" || variant == "receipt-before-command" || variant == "wrong-generation" || variant == "future-heartbeat"
		heartbeat := func(ts time.Time, session string) {
			d := ts.Format("20060102")
			if variant == "wrong-day" {
				d = "20261001"
			}
			payload := map[string]any{"state": "UP", "trade_date": d,
				"broker_ready": true, "redis_ready": true, "managed_account_id": id, "counter_session_id": session}
			hb := map[string]any{"protocol": "relay.stream.v1", "message_id": "h-" + session + day, "message_type": "heartbeat",
				"routing": wire, "produced_at": ts, "trade_date": d, "payload": payload}
			if indexed {
				hb["counter_session_id"], hb["connection_generation"], payload["connection_generation"] = session, 1, 1
				hb["produced_at"] = ts.Add(15 * time.Millisecond)
				if variant == "future-heartbeat" {
					hb["produced_at"] = ts.Add(2 * time.Second)
				}
			}
			archive("hb", ts, encode(hb))
		}
		if variant != "no-heartbeat" {
			heartbeat(at, "s1")
		}
		if variant == "switched" {
			heartbeat(at.Add(2500*time.Millisecond), "s2")
		}
		if variant == "during-dispatch" {
			// The new login arrives after sent_at, before command archival.
			heartbeat(at.Add(time.Second-500*time.Microsecond), "s2")
		}
		batch := day
		if variant == "open" {
			batch = "daily-" + at.Format("20060102") + "-open"
		}
		step := func(kind, action, result string, second int, payload any) {
			sent := at.Add(time.Duration(second) * time.Second)
			request := "hx-" + batch + "-" + kind
			key := kind + ":query:" + id + ":" + request
			message := fmt.Sprintf("msg-%s-query-%d-%s", kind, sent.UnixNano(), hash(key)[:16])
			cmd := redisstream.NewCommandEnvelope(action, message, request, request, key, map[string]string{"account_id": id}, sent)
			archive("cmd.query", sent, encode(cmd))
			if variant == "missing" && kind == "positions" {
				return
			}
			ts := sent.Add(time.Second)
			reply := map[string]any{"protocol": "relay.stream.v1", "message_type": "reply", "message_id": "reply-" + message,
				"origin_message_id": message, "request_id": request, "routing": wire, "produced_at": ts, "action": action, "result_type": result,
				"status": "completed", "chunk": map[string]bool{"is_last": true}, "payload": payload}
			if indexed {
				reply["counter_session_id"], reply["connection_generation"], reply["trade_date"] = "s1", 1, at.Format("20060102")
				reply["chunk"] = map[string]any{"index": 0, "is_last": true}
				reply["produced_at"] = sent.Add(-12 * time.Millisecond)
				if kind == "positions" {
					reply["produced_at"] = ts.Add(15 * time.Millisecond)
				}
				if variant == "receipt-before-command" && kind == "positions" {
					ts = sent.Add(-2 * time.Millisecond)
				}
				if variant == "wrong-generation" {
					reply["connection_generation"] = 2
				}
			}
			archive("reply", ts, encode(reply))
		}
		step("asset", "account.asset.query", "asset_page", 1, map[string]any{"account": map[string]any{"account_id": id,
			"cash_total": 100, "cash_available": 80, "market_value": n * 10, "net_asset": 100 + n*10}})
		items := []any{}
		for i := 1; i <= n; i++ {
			item := map[string]any{"account_id": id, "symbol": fmt.Sprintf("%06d", i), "exchange": "SZ", "quantity": 1, "sellable_qty": 0}
			if variant == "wrong-position-day" {
				item["trade_date"] = "20261001"
			}
			items = append(items, item)
		}
		step("positions", "account.positions.query", "position_page", 3, map[string]any{"items": items})
		return api.ReceiptSnapshot{Account: id, Day: day, Kind: "broker_close", RunID: "capture-" + day, Batch: batch}
	}
	for i, variant := range []string{"wrong-day", "switched", "late", "missing", "no-heartbeat", "during-dispatch", "wrong-position-day", "receipt-before-command", "wrong-generation", "future-heartbeat"} {
		req := fixture(fmt.Sprintf("2026-09-%02d", i+1), variant, 1)
		req.Publish = true
		if _, e := api.RunReceiptSnapshot(ctx, cfg, db, req); e == nil {
			t.Fatal("unsafe capture", variant)
		}
	}
	open := fixture("2026-10-13", "open", 501)
	open.Kind, open.Publish = "open", true
	openURL := path + open.Day + "&snapshot_type=open"
	check(call("GET", strings.Replace(history, "2026-10-12", open.Day, 1), "", "", 200), `"count":0`, `"state":"collected"`, `"position_rows":501`)
	check(call("GET", openURL, "", "", 200), `"completeness":"unavailable"`, `"missing_security_means_zero":false`)
	run, err := api.RunReceiptSnapshot(ctx, cfg, db, open)
	must(err)
	if run.Status != "succeeded" || run.Trigger != "manual" || run.Report["open_snapshot"] == nil {
		t.Fatal("opening publication missing")
	}
	check(call("GET", strings.Replace(history, "2026-10-12", open.Day, 1), "", "", 200), `"count":1`, `"position_snapshots":501`, `"status":"succeeded"`)
	check(call("GET", history, "", "", 200), `"count":0`)
	// No close or broker_close has been published, even for the preceding day.
	first := call("GET", openURL, "", "", 200)
	check(first, `"snapshot_type":"open"`, `"completeness":"complete"`, `"open_snapshot_published":true`,
		`"missing_security_means_zero":true`, `"counter_session_linked":true`, `"execution_ready":false`, `"total_rows":501`)
	var opening struct {
		Data ledger.PositionBaselinePage `json:"data"`
	}
	must(json.Unmarshal([]byte(first), &opening))
	if opening.Data.Baseline.CashObservedAt != "2026-10-13T09:01:00.988+08:00" {
		t.Fatal("original OC cash observation time changed", opening.Data.Baseline.CashObservedAt)
	}
	fixed := "&baseline_id=" + opening.Data.Baseline.BaselineID
	second := call("GET", openURL+fixed+"&cursor="+opening.Data.NextCursor, "", "", 200)
	check(second, `"count":1`, `"offset":500`, `"page_complete":true`)
	for _, version := range []string{"0.1.45", "0.1.47"} {
		cmd := exec.CommandContext(ctx, "python3", "-I", "-B", "-S", "../../tests/integration/sdk_account_discovery.py", version, "open")
		cmd.Stdin = strings.NewReader("[" + first + "," + second + "]")
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("opening SDK %s: %v: %s", version, e, out)
		}
	}
	call("GET", path+open.Day+fixed, "", "", 409)
	call("GET", path+open.Day+"&cursor="+opening.Data.NextCursor, "", "", 409)
	_, err = db.ExecContext(ctx, "UPDATE asset_snapshots SET raw_payload=jsonb_set(raw_payload,'{counter_session_id}','\"changed\"') WHERE account_id=$1 AND snapshot_type='open'", id)
	must(err)
	call("GET", openURL+fixed, "", "", 409)
	check(call("GET", openURL, "", "", 200), `"counter_session_linked":false`, `"missing_security_means_zero":false`)
	for _, tc := range []struct {
		day  string
		rows int
	}{{"2026-10-09", 0}, {"2026-10-12", 501}} {
		variant := ""
		if tc.rows > 0 {
			variant = "skew"
		}
		req := fixture(tc.day, variant, tc.rows)
		slot := func(id string) error {
			view, e := ledger.BeginProfileReview(ctx, db, cfg.Database.ExpectedName)
			must(e)
			defer view.Close()
			return view.CheckCaptureSlot(ctx, req.Account, tc.day, "broker_close", id)
		}
		must(slot(req.RunID))
		for _, kind := range []string{"broker_close", "close"} {
			if kind == "close" {
				req.Kind, req.CaptureRunID, req.RunID, req.Batch = kind, req.RunID, "close-"+tc.day, ""
			}
			req.Publish = false
			_, e := api.RunReceiptSnapshot(ctx, cfg, db, req)
			must(e)
			if kind == "close" {
				probe := req
				probe.VerifyPrices = true
				if tc.rows > 0 {
					wrongDay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						fmt.Fprint(w, `{"data":[{"trade_date":"20261009","security_id":"000001.SZ","close":10}]}`)
					}))
					defer wrongDay.Close()
					invalid := cfg
					invalid.Market.BaseURL = wrongDay.URL
					if _, e := api.RunReceiptSnapshot(ctx, invalid, db, probe); e != ledger.ErrClosePriceUnavailable {
						t.Fatalf("invalid closing bars accepted: %v", e)
					}
				}
				_, e = api.RunReceiptSnapshot(ctx, cfg, db, probe)
				must(e)
				probe.Publish = true
				if _, e := api.RunReceiptSnapshot(ctx, cfg, db, probe); e != ledger.ErrInvalidLedgerInput {
					t.Fatal("price probe must not publish")
				}
				check(call("GET", settlements+tc.day, "", "", 200), `"count":0`)
			}
			req.Publish, req.Scheduled = true, true
			run, e := api.RunReceiptSnapshot(ctx, cfg, db, req)
			must(e)
			if kind == "broker_close" {
				check(call("GET", "/v1/jobs/post_close_capture/runs?account_ids="+id+"&trade_date="+tc.day, "", "", 200), `"count":1`, fmt.Sprintf(`"position_snapshots":%d`, tc.rows))
			} else {
				check(call("GET", settlements+tc.day+"&limit=1", "", "", 200), `"count":1`, `"environment":"test"`,
					`"capture_run_id":"`+req.CaptureRunID+`"`, `"snapshot_type":"close"`, fmt.Sprintf(`"position_snapshots":%d`, tc.rows))
			}
			if run.Status != "succeeded" || run.Trigger != "cron" {
				t.Fatal(run.Status, run.Trigger)
			}
			if slot("different-id") != ledger.ErrBrokerCloseConflict {
				t.Fatal("occupied day permits a second collection")
			}
			if _, e = api.RunReceiptSnapshot(ctx, cfg, db, req); e == nil {
				t.Fatal("duplicate snapshot published")
			}
		}
		raw := call("GET", path+tc.day, "", "", 200)
		check(raw, `"completeness":"complete"`, `"execution_ready":false`, `"missing_security_means_zero":true`, `"counter_session_id":"s1"`, `"environment":"test"`)
		if strings.Contains(raw, `"account_ids"`) {
			t.Fatal("leaked internal group")
		}
		var page struct {
			Data ledger.PositionBaselinePage `json:"data"`
		}
		must(json.Unmarshal([]byte(raw), &page))
		if page.Data.Baseline.TotalRows != tc.rows || page.Data.Count != min(500, tc.rows) {
			t.Fatal("invalid totals")
		}
		if tc.rows > 500 {
			bodies := map[string]json.RawMessage{}
			for _, name := range []string{"pre_open_init", "post_close_capture", "post_close_settlement"} {
				day := tc.day
				if name == "pre_open_init" {
					day = open.Day
				}
				url := "/v1/jobs/" + name + "/runs?account_ids=" + id + "&limit=1&trade_date=" + day
				bodies[url] = json.RawMessage(call("GET", url, "", "", 200))
			}
			samples, err := json.Marshal(bodies)
			must(err)
			sdk := exec.CommandContext(ctx, "python3", "-I", "-B", "-S", "../../tests/integration/sdk_account_discovery.py", "0.1.51", "snapshot-runs")
			sdk.Stdin = strings.NewReader(string(samples))
			if out, e := sdk.CombinedOutput(); e != nil {
				t.Fatalf("SDK snapshot runs: %v: %s", e, out)
			}
			url := path + tc.day + "&baseline_id=" + page.Data.Baseline.BaselineID + "&cursor=" + page.Data.NextCursor
			second := call("GET", url, "", "", 200)
			check(second, `"count":1`, `"offset":500`, `"page_complete":true`)
			cmd := exec.CommandContext(ctx, "python3", "-I", "-B", "-S", "../../tests/integration/sdk_account_discovery.py", "0.1.44", "close")
			cmd.Stdin = strings.NewReader("[" + raw + "," + second + "]")
			if out, e := cmd.CombinedOutput(); e != nil {
				t.Fatalf("published SDK: %v: %s", e, out)
			}
			other := cfg
			other.Redis.ProfileSourceID = "different"
			portal(other)("GET", url, "", "", 409)
			_, e := db.ExecContext(ctx, "UPDATE position_snapshots SET quantity=9 WHERE account_id=$1 AND trade_date=$2 AND snapshot_type='close' AND symbol='000001'", id, tc.day)
			must(e)
			call("GET", url, "", "", 409)
			check(call("GET", path+tc.day, "", "", 200), `"missing_security_means_zero":false`)
		}
	}
}
