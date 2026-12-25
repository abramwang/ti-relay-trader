package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/accountbaseline"
	"ti-relay-trader/internal/huaxin"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/traffic"
)

// Supply a verified starting view, not a broker. Exercise the real portal,
// account lock, PG journal, Redis publisher and original-key recovery.
func bookMutation(t *testing.T, h *hxTerminal) func(string, ...any) {
	return func(sql string, args ...any) {
		t.Helper()
		if _, err := h.db.ExecContext(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
}

func setupAccountBook(t *testing.T, h *hxTerminal, load, series bool) (accountbaseline.DayWindow, redisstream.HuaxinOrderTraffic) {
	ctx, id := t.Context(), h.account
	mutate := bookMutation(t, h)
	mutate(`INSERT INTO performance_fee_rules
 (rule_id,account_id,version,status,effective_from,market,instrument_type,business_type,trade_side,commission_rate,minimum_commission)
 VALUES ('account-buy-'||$1::text,$1,1,'active',current_date-2,'SH','etf','S','B',0.00005,0.1)`, id)
	policy, err := h.scope().Snapshot(ctx, h.db)
	if err != nil {
		t.Fatal(err)
	}
	policy.Policy.Limits = traffic.Limits{Daily: 20, Second: 20, CancelBP: 10000}
	if load {
		policy.Policy.Limits = traffic.Limits{Daily: 104, Second: 100, CancelBP: 10000}
		if series {
			policy.Policy.Limits.Daily = int64(seriesSize() * 2)
			if os.Getenv("RELAY_TEST_SUSTAINED") == "1" {
				// Long synthetic runs exercise publication, not OC heartbeats.
				h.receiver.Operations.HeartbeatStaleSeconds = 300
			}
			// Old heartbeat history must not turn each tail check into a sort.
			mutate(`INSERT INTO raw_stream_messages(stream_key,stream_id,account_id,direction,stream_role,body,received_at)
 SELECT $1,n::text||'-0',$2,'out','hb','{}',now()-interval '1 day' FROM generate_series(1,$3::int) n`,
				h.receiver.Accounts[0].StreamPrefix+":hb", id, map[bool]int{false: 5000, true: 50000}[os.Getenv("RELAY_TEST_SUSTAINED") == "1"])
			mutate("ANALYZE raw_stream_messages")
		}
		if os.Getenv("RELAY_TEST_LARGE_BOOK") == "1" {
			mutate(`INSERT INTO positions(account_id,symbol,exchange,quantity,sellable_qty,raw_payload)
 SELECT $1,(601000+n)::text,'SH',100,100,jsonb_build_object('fixture',repeat('x',512))
 FROM generate_series(1,622) n`, id)
			mutate(`INSERT INTO position_snapshots(account_id,symbol,exchange,quantity,sellable_qty,raw_payload,trade_date,snapshot_type)
 SELECT account_id,symbol,exchange,quantity,sellable_qty,raw_payload,(now() AT TIME ZONE 'Asia/Shanghai')::date,'open'
 FROM positions WHERE account_id=$1 AND symbol BETWEEN '601001' AND '601622'`, id)
		}
	}
	if err = h.scope().Save(ctx, h.db, policy.Policy); err != nil {
		t.Fatal(err)
	}
	conn := h.cache.Conn()
	v, err := redisstream.ReadHuaxinOrderTraffic(ctx, h.db, conn, h.receiver, id, h.verify)
	conn.Close()
	if err != nil || !v.Complete {
		t.Fatal(v, err)
	}
	var w accountbaseline.DayWindow
	m := &w.Manifest
	m.BaselineID = "ab-managed-" + id
	m.RevisionEvidence = &v.Revision
	m.Scope = ledger.CurrentBaselineScope{Environment: "test", BrokerID: "huaxin", GatewayID: id, AccountID: id,
		CounterSessionID: v.Session, ConnectionGeneration: &v.Generation, TradeDate: strings.ReplaceAll(v.TradeDate, "-", "")}
	until := time.Now().Add(time.Minute)
	m.ValidUntil, m.Completeness, m.MissingSecurityMeansZero = &until, "complete", true
	m.Consistency.Coverage = map[string]any{"policy": "huaxin_cash_equity_day.v1"}
	m.Cash = json.RawMessage(`{"cash_available":373.20}`)
	if load {
		m.Cash = json.RawMessage(`{"cash_available":6468.80}`)
		if series {
			m.Cash = json.RawMessage(`{"cash_available":500000.00}`)
		}
	}
	h.window.Store(&w)
	return w, v
}

func checkAccountOrders(t *testing.T, h *hxTerminal, handler http.Handler) {
	ctx, id := t.Context(), h.account
	mutate := bookMutation(t, h)
	series := os.Getenv("RELAY_TEST_ORDER_SERIES") == "1"
	load := os.Getenv("RELAY_TEST_ACCOUNT_LOAD") == "1" || series
	w, v := setupAccountBook(t, h, load, series)
	streams := redisstream.NewStreams(h.receiver.Accounts[0].StreamPrefix)
	initial := h.cache.XLen(ctx, streams.CmdQuery).Val()
	order := func(key, symbol string) trading.SubmitOrderRequest {
		return trading.SubmitOrderRequest{AccountID: id, TradeDate: v.TradeDate, TradeSide: "B", BusinessType: "S", OffsetType: "O",
			Symbol: symbol, Exchange: "SH", GatewayOrderID: key, ClientOrderID: key, IdempotencyKey: "intent-" + key, Price: 1.243, Qty: 100}
	}
	post := func(o trading.SubmitOrderRequest, env string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(o)
		r := httptest.NewRequest("POST", testSecuritiesOrigin+"/v1/orders", strings.NewReader(string(raw)))
		r.RemoteAddr = "127.0.0.1:9091"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Relay-Expected-Environment", env)
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, r)
		return out
	}
	a := order("a", "515300")
	if res := post(a, "production"); res.Code != 409 {
		t.Fatal(res.Code, res.Body)
	}
	expired := w
	past := time.Now().Add(-time.Minute)
	expired.Manifest.ValidUntil = &past
	h.window.Store(&expired)
	if res := post(a, "test"); res.Code != 409 {
		t.Fatal("expired bootstrap", res.Code, res.Body)
	}
	if !load {
		mismatch := w
		generation := v.Generation + 1
		mismatch.Manifest.Scope.ConnectionGeneration = &generation
		h.window.Store(&mismatch)
		if res := post(a, "test"); res.Code != 409 || h.cache.XLen(ctx, streams.CmdTrade).Val() != 0 {
			t.Fatal("other login generation", res.Code, res.Body)
		}
		if !slices.ContainsFunc(h.records, func(e hxRecord) bool {
			return e.Category == "错误" && strings.Contains(e.Message, "login_or_trade_date")
		}) {
			t.Fatal("missing login mismatch diagnostic")
		}
	}
	h.window.Store(&w)
	start := time.Now()
	if series {
		checkSDKThroughput(t, h, handler, v.TradeDate)
		if h.cache.XLen(ctx, streams.CmdTrade).Val() != int64(seriesSize()) || h.cache.XLen(ctx, streams.CmdQuery).Val() != initial {
			t.Fatal("unexpected command count")
		}
		return
	}
	if load {
		durations := make([]time.Duration, 52)
		for i := range durations {
			now := time.Now()
			resp := post(order(fmt.Sprintf("load-%d", i), []string{"515300", "510300"}[i%2]), "test")
			durations[i] = time.Since(now)
			if resp.Code != 202 || !strings.Contains(resp.Body.String(), `"publication":"published"`) {
				t.Fatalf("order %d: %d %s", i, resp.Code, resp.Body)
			}
		}
		elapsed := time.Since(start)
		slices.Sort(durations)
		if h.cache.XLen(ctx, streams.CmdTrade).Val() != 52 || h.cache.XLen(ctx, streams.CmdQuery).Val() != initial {
			t.Fatal("unexpected publication count")
		}
		t.Logf("isolated HTTP->publication 52 outstanding, no queries: total=%v throughput=%.2f/s P50=%v P95=%v P99=%v", elapsed, 52/elapsed.Seconds(), durations[25], durations[49], durations[51])
		return
	}
	lock, err := h.scope().LockPublisher(ctx, h.db)
	if err != nil {
		t.Fatal(err)
	}
	busy := post(a, "test")
	lock.Rollback()
	if busy.Code != 409 || h.cache.XLen(ctx, streams.CmdTrade).Val() != 0 {
		t.Fatal("managed submit bypassed account traffic lock", busy.Code, busy.Body)
	}
	t.Run("publication_stream_guard", func(t *testing.T) {
		conn := h.cache.Conn()
		defer conn.Close()
		check := func(ready bool) {
			t.Helper()
			for _, unified := range []bool{true, false} {
				state, err := redisstream.InspectHuaxinPublication(ctx, conn, h.receiver, id, h.verify, unified)
				if (err == nil) != ready || ready && (!state.Submit || state.Session != v.Session) {
					t.Fatalf("unexpected publication guard: ready=%v unified=%v err=%v", ready, unified, err)
				}
			}
		}
		check(true)
		if !h.cache.Expire(ctx, streams.CmdTrade, time.Hour).Val() {
			t.Fatal("missing trade stream")
		}
		check(false)
		if !h.cache.Persist(ctx, streams.CmdTrade).Val() {
			t.Fatal("failed to restore persistent stream")
		}
		if err := h.cache.XGroupCreate(ctx, streams.CmdTrade, "unexpected", "0-0").Err(); err != nil {
			t.Fatal(err)
		}
		check(false)
		if h.cache.XGroupDestroy(ctx, streams.CmdTrade, "unexpected").Val() != 1 {
			t.Fatal("failed to remove extra test group")
		}
		check(true)
	})
	setRate := func(second int64) {
		t.Helper()
		state, err := h.scope().Snapshot(ctx, h.db)
		if err != nil {
			t.Fatal(err)
		}
		state.Policy.Limits.Second = second
		if err = h.scope().Save(ctx, h.db, state.Policy); err != nil {
			t.Fatal(err)
		}
	}
	setRate(1)
	h.buffer = ledger.CashBuffer{MinimumCents: 24881, Enforce: true}
	if res := post(order("cushion-block", "510300"), "test"); res.Code != 409 || h.cache.XLen(ctx, streams.CmdTrade).Val() != 0 {
		t.Fatal("cash cushion did not block before registration", res.Code, res.Body)
	}
	h.buffer = ledger.CashBuffer{BasisPoints: 7000}
	res := post(a, "test")
	var receipt struct{ Data ledger.ConditionalReceipt }
	if res.Code != 202 || json.Unmarshal(res.Body.Bytes(), &receipt) != nil || !receipt.Data.AccountManaged ||
		receipt.Data.Condition.FeeRuleID != "account-buy-"+id || receipt.Data.Publication != "published" {
		t.Fatal(res.Code, res.Body)
	}
	if !slices.ContainsFunc(h.records, func(e hxRecord) bool { return e.Category == "监测" && strings.Contains(e.Message, "达到 1 笔/s") }) {
		t.Fatal("missing at-limit warning for managed order")
	}
	if !slices.ContainsFunc(h.records, func(e hxRecord) bool { return strings.Contains(e.Message, "触及资金缓冲") }) {
		t.Fatal("missing shadow observation")
	}
	h.buffer = ledger.CashBuffer{}
	setRate(20)
	store, err := ledger.NewRepository(h.db).SecuritiesCommandStore(h.receiver.Database.ExpectedName)
	if err != nil {
		t.Fatal(err)
	}
	revisions := func() (int64, int64) {
		t.Helper()
		var full, exposure int64
		if err := h.db.QueryRowContext(ctx, "SELECT revision, exposure_changes FROM account_baseline_revisions WHERE account_id=$1", id).Scan(&full, &exposure); err != nil {
			t.Fatal(err)
		}
		return full, exposure
	}
	full, exposure := revisions()
	mutate(`UPDATE orders SET status='working',gateway_status='working',adapter_context=jsonb_build_object('counter_session_id',$2::text)
 WHERE account_id=$1 AND gateway_order_id='a'`, id, v.Session)
	if next, unchanged := revisions(); next <= full || unchanged != exposure {
		t.Fatal("working report must change the ledger, not the debit", full, exposure, next, unchanged)
	}
	// With a watcher offline, only the complete row comparison is safe.
	mutate("ALTER TABLE position_snapshots DISABLE TRIGGER securities_snapshot_revision_watch")
	mutate(`INSERT INTO position_snapshots(account_id,trade_date,symbol,exchange,snapshot_type,quantity)
 VALUES($1,$2,'600997','SH','open',100)`, id, v.TradeDate)
	if res := post(order("missing-watcher", "510300"), "test"); res.Code != 409 {
		t.Fatal("missing watcher skipped row comparison", res.Code, res.Body)
	}
	mutate("DELETE FROM position_snapshots WHERE account_id=$1 AND symbol='600997'", id)
	mutate("ALTER TABLE position_snapshots ENABLE TRIGGER securities_snapshot_revision_watch")
	mutate("UPDATE orders SET limit_price=1.244 WHERE account_id=$1 AND gateway_order_id='a'", id)
	if res := post(order("changed-price", "510300"), "test"); res.Code != 409 {
		t.Fatal("mismatched reserved price", res.Code, res.Body)
	}
	mutate("UPDATE orders SET limit_price=1.243 WHERE account_id=$1 AND gateway_order_id='a'", id)
	mutate(`INSERT INTO position_snapshots(account_id,trade_date,symbol,exchange,snapshot_type,quantity)
 VALUES($1,$2,'600998','SH','open',100)`, id, v.TradeDate)
	if res := post(order("changed-opening", "510300"), "test"); res.Code != 409 {
		t.Fatal("changed opening snapshot", res.Code, res.Body)
	}
	mutate("DELETE FROM position_snapshots WHERE account_id=$1 AND symbol='600998'", id)
	// Fee rules are outside the account revision trigger set. An otherwise
	// exact projection hit must still reject a change before publication.
	mutate(`UPDATE performance_fee_rules SET minimum_commission=0.09 WHERE rule_id='account-buy-'||$1::text`, id)
	if res := post(order("changed-fee", "510300"), "test"); res.Code != 409 {
		t.Fatal("changed fee schedule", res.Code, res.Body)
	}
	mutate(`UPDATE performance_fee_rules SET minimum_commission=0.1 WHERE rule_id='account-buy-'||$1::text`, id)
	h.window.Store(nil)
	h.usage = nil
	if err = h.resumeReservations(store); err != nil {
		t.Fatal(err)
	}
	if _, err = h.window.Load().Page("positions", "", 10); err == nil {
		t.Fatal("private start exposed as a public page")
	}
	if res := post(a, "test"); res.Code != 200 || !strings.Contains(res.Body.String(), `"replayed":true`) {
		t.Fatal(res.Code, res.Body)
	}
	if res := post(order("a", "510300"), "test"); res.Code != 409 {
		t.Fatal(res.Code, res.Body)
	}
	// A terminal-originated order must use the very same cash pool.
	b := order("b", "510300")
	sender, err := huaxin.Sender(h.senderFile, h.receiver)
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	err = h.sendOrder(ctx, sender, &hxCommand{order: b, target: hxTarget{ID: "b"}, session: v.Session, generation: v.Generation, request: "manual-b"})
	h.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, k := range []string{"c", "d"} {
		go func() { results <- post(order(k, "515300"), "test") }()
	}
	r1, r2 := <-results, <-results
	if r2.Code == 202 {
		r1, r2 = r2, r1
	}
	if r1.Code != 202 || r2.Code != 409 {
		t.Fatal(r1.Code, r1.Body, r2.Code, r2.Body)
	}
	t.Log("three published with A still working; two competing for last cash slot", time.Since(start))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "127.0.0.1:9092"
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	probe := exec.CommandContext(ctx, "python3", "-B", "-I", "-S", "-c", `
import sys, urllib.request
sys.path.insert(0, "../../sdk/python")
from relay_sdk import RelayClient
c=RelayClient(sys.argv[1],account_id=sys.argv[2],opener=urllib.request.build_opener(urllib.request.ProxyHandler({})))
a=c.get_order_intent(idempotency_key="intent-a",expected_environment="test")
assert a.raw["account_managed"] and a.raw["order_status"]=="working"
b=c.submit_order(symbol="515300",exchange="SH",trade_side="B",price=1.243,qty=100,offset_type="O",
                 trade_date=sys.argv[3],gateway_order_id="a",idempotency_key="intent-a",expected_environment="test")
assert b.replayed and a.message_id==b.message_id
cancel=c.cancel_order("a",cancel_id="cancel-a",idempotency_key="cancel-a",expected_environment="test")
assert c.get_cancel_intent(cancel_id="cancel-a",idempotency_key="cancel-a",gateway_order_id="a",
    trade_date=sys.argv[3],submit_command_id=a.raw["command_id"],expected_environment="test").message_id==cancel.message_id
`, srv.URL, id, v.TradeDate)
	if output, err := probe.CombinedOutput(); err != nil {
		t.Fatal(err, string(output))
	}
	mutate(`UPDATE orders SET status='cancelled',is_terminal=true,cancelled_qty=order_qty,leaves_qty=0 WHERE account_id=$1 AND gateway_order_id='a'`, id)
	mutate(`UPDATE orders SET status='cancelled',is_terminal=true,cancelled_qty=order_qty,leaves_qty=0 WHERE account_id=$1 AND gateway_order_id='b'`, id)
	probe = exec.CommandContext(ctx, "python3", "-B", "-I", "-S", "-c", `
import sys, urllib.request
sys.path.insert(0, "../../sdk/python")
from relay_sdk import RelayClient
c=RelayClient(sys.argv[1],account_id=sys.argv[2],opener=urllib.request.build_opener(urllib.request.ProxyHandler({})))
items=[dict(symbol="515300",exchange="SH",trade_side="B",price=1.243,qty=100,offset_type="O",
            trade_date=sys.argv[3],gateway_order_id=k,idempotency_key="intent-"+k) for k in ("e","g")]
seen=[]
result=c.submit_orders(items,expected_environment="test",on_receipt=lambda i,r:seen.append((i,r.message_id)))
assert len(seen)==2 and seen[0][1]!=seen[1][1]
for i,r in enumerate(result):
    assert seen[i]==(i,r.message_id)
    assert c.get_order_intent(idempotency_key=items[i]["idempotency_key"],expected_environment="test").message_id==r.message_id
`, srv.URL, id, v.TradeDate)
	if output, err := probe.CombinedOutput(); err != nil {
		t.Fatal(err, string(output))
	}
	mutate(`UPDATE orders SET status='cancelled',is_terminal=true,cancelled_qty=order_qty,leaves_qty=0 WHERE account_id=$1 AND gateway_order_id='e'`, id)
	mutate(`INSERT INTO cash_ledger(entry_id,effective_at,account_id,trade_date,ledger_type,amount) VALUES('fixture-flow',now(),$1,$2,'withdraw',-100)`, id, v.TradeDate)
	if res := post(order("f", "515300"), "test"); res.Code != 409 {
		t.Fatal(res.Code, res.Body)
	}
	if h.cache.XLen(ctx, streams.CmdTrade).Val() != 6 || h.cache.XLen(ctx, streams.CmdQuery).Val() != initial {
		t.Fatal("extra command or query")
	}
}

func seriesSize() int {
	if os.Getenv("RELAY_TEST_SUSTAINED") == "1" {
		if os.Getenv("RELAY_TEST_TARGET_RATE") == "50" {
			return 52 * 60 // 62.4s at the intended rate
		}
		return 52 * 48
	}
	return 208
}

func checkSDKThroughput(t *testing.T, h *hxTerminal, handler http.Handler, day string, more ...*hxTerminal) {
	accounts := []string{h.account}
	byAccount := map[string]*hxTerminal{h.account: h}
	terminals := append([]*hxTerminal{h}, more...)
	for _, a := range more {
		accounts = append(accounts, a.account)
		byAccount[a.account] = a
	}
	t.Helper()
	if os.Getenv("RELAY_TEST_SQL_PROFILE") == "1" {
		if _, err := h.db.ExecContext(t.Context(), "CREATE EXTENSION pg_stat_statements; SELECT pg_stat_statements_reset()"); err != nil {
			t.Fatal(err)
		}
		defer func() {
			rows, err := h.db.QueryContext(t.Context(), `SELECT calls, total_plan_time, total_exec_time, shared_blks_hit,
				left(regexp_replace(query,'\s+',' ','g'),105) FROM pg_stat_statements
				ORDER BY total_exec_time+total_plan_time DESC LIMIT 15`)
			if err != nil {
				t.Error(err)
				return
			}
			defer rows.Close()
			for rows.Next() {
				var calls, blocks int64
				var plan, run float64
				var label string
				if err := rows.Scan(&calls, &plan, &run, &blocks, &label); err != nil {
					t.Error(err)
					return
				}
				t.Logf("SQL %d calls plan %.0f exec %.0f ms hits %d: %s", calls, plan, run, blocks, label)
			}
			if err := rows.Err(); err != nil {
				t.Error(err)
			}
		}()
	}
	reports := os.Getenv("RELAY_TEST_ORDER_REPORTS") == "1"
	mixed := os.Getenv("RELAY_TEST_TERMINAL_REPORTS") == "1"
	if mixed && !reports {
		t.Fatal("terminal report load requires order reports")
	}
	for _, h := range terminals {
		if os.Getenv("RELAY_TEST_ORDER_REFRESH") != "1" {
			break
		}
		stop := make(chan struct{})
		done := make(chan int)
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			n := 0
			for {
				select {
				case <-stop:
					done <- n
					return
				case <-ticker.C:
					if v := h.snapshot(t.Context()); v.Account != h.account || v.Gateway.TradeDate != day {
						t.Error("terminal view lost its scope")
					}
					n++
				}
			}
		}()
		defer func() { close(stop); t.Log("concurrent views", <-done) }()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "127.0.0.1:9092"
		if reports && r.Method == "POST" && r.URL.Path == "/v1/orders" {
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, r)
			if out.Code == http.StatusAccepted {
				var v struct{ Data ledger.ConditionalReceipt }
				if err := json.Unmarshal(out.Body.Bytes(), &v); err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				owner := byAccount[v.Data.AccountID]
				if owner == nil || v.Data.Order.AccountID != owner.account {
					t.Error("unknown receipt account")
					w.WriteHeader(500)
					return
				}
				report := `UPDATE orders SET status='working',gateway_status='working',
 adapter_context=jsonb_build_object('counter_session_id',$3::text)
 WHERE account_id=$1 AND gateway_order_id=$2 AND is_terminal=false`
				args := []any{v.Data.AccountID, v.Data.Order.GatewayOrderID, v.Data.CounterSessionID}
				if mixed {
					// Synthetic ledger changes only; no broker fills or cancel commands.
					n, err := strconv.Atoi(strings.TrimPrefix(v.Data.Order.GatewayOrderID, "load-"))
					if err != nil || n < 0 {
						t.Error("unexpected order ID")
						w.WriteHeader(500)
						return
					}
					args = append(args, []int{0, 41, 100}[n%3])
					report = `WITH changed AS (
 UPDATE orders SET status=CASE WHEN $4::bigint=order_qty THEN 'filled' ELSE 'cancelled' END,
 is_terminal=true,leaves_qty=0,cum_filled_qty=$4,cancelled_qty=order_qty-$4,
 adapter_context=jsonb_build_object('counter_session_id',$3::text)
 WHERE account_id=$1 AND gateway_order_id=$2 AND is_terminal=false
 RETURNING *
), executions AS (
 INSERT INTO fills(account_id,fill_id,gateway_order_id,symbol,exchange,trade_side,price,qty,trade_date)
 SELECT account_id,'fill-'||gateway_order_id,gateway_order_id,symbol,exchange,trade_side,limit_price,cum_filled_qty,trade_date
 FROM changed WHERE cum_filled_qty>0
) SELECT 1 FROM changed`
				}
				result, err := owner.db.ExecContext(r.Context(), report, args...)
				if err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				if n, _ := result.RowsAffected(); n != 1 {
					t.Error("missing registered draft")
				}
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(out.Code)
			_, _ = w.Write(out.Body.Bytes())
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	probe := exec.CommandContext(t.Context(), "python3", "-B", "-I", "-S", "-c", `
import sys,time,urllib.request
sys.path.insert(0,"../../sdk/python")
from relay_sdk import RelayClient
import concurrent.futures, threading
accounts=sys.argv[2].split(",")
barrier=threading.Barrier(len(accounts))
def publish(account):
    c=RelayClient(sys.argv[1],account_id=account,opener=urllib.request.build_opener(urllib.request.ProxyHandler({})))
    count=int(sys.argv[4])
    rate=int(sys.argv[5] or (40 if count>208 else 0))
    assert rate in (0,40,50,100)
    orders=[dict(symbol=str(510300+i%52),exchange="SH",trade_side="B",price=1.243,qty=100,offset_type="O",
                 trade_date=sys.argv[3],gateway_order_id=f"load-{i}",idempotency_key=f"intent-{i}") for i in range(count)]
    times=[]
    def received(i,r):
        assert i==len(times) and r.raw["publication"]=="published" and not r.replayed
        assert r.raw["account_id"]==account and r.raw["counter_session_id"]=="s"+account
        times.append(time.perf_counter())
        if rate and i+1<count:
            time.sleep(max(0,start+(i+1)/rate-time.perf_counter()))
    barrier.wait(timeout=10)
    start=time.perf_counter()
    result=c.submit_orders(orders,expected_environment="test",on_receipt=received)
    elapsed=time.perf_counter()-start
    assert len(result)==len(times)==len({r.message_id for r in result})==len({r.raw["stream_id"] for r in result})==len(orders)
    ms=sorted((b-a)*1000 for a,b in zip([start]+times,times))
    if rate:
        # Serial SDK: lag against intended receipt deadlines, not a server queue.
        lag=sorted(max(0,(t-start-(i+1)/rate)*1000) for i,t in enumerate(times))
        print(f"target {rate}/s, receipt schedule lag P95/max {lag[int(count*.95)]:.1f}/{lag[-1]:.1f}ms")
    print(f"SDK {account} 52 symbols / {count} published: {elapsed:.3f}s, {len(result)/elapsed:.2f}/s, P50/95/99 {ms[count//2-1]:.1f}/{ms[int(count*.95)]:.1f}/{ms[int(count*.99)]:.1f}ms, per 52: "+
          ", ".join(f"{52/(times[i+51]-(times[i-1] if i else start)):.2f}/s" for i in range(0,count,52)))
    slow=max(b-a for a,b in zip([start]+times,times[51:]))
    print(f"{account} slowest rolling 52: {slow:.3f}s ({52/slow:.2f}/s)")
    if slow>2.6 or len(result)/elapsed<20:
        print("below minimum:",account)
    return start,times[-1],{r.message_id for r in result}
if len(accounts)==1:
    publish(accounts[0])
else:
    with concurrent.futures.ThreadPoolExecutor(max_workers=len(accounts)) as pool:
        runs=list(pool.map(publish,accounts))
    assert max(r[0] for r in runs)<min(r[1] for r in runs)
    n=len(accounts)*int(sys.argv[4])
    assert len(set.union(*(r[2] for r in runs)))==n
    elapsed=max(r[1] for r in runs)-min(r[0] for r in runs)
    print(f"concurrent {len(accounts)} accounts: {n} published in {elapsed:.3f}s, {n/elapsed:.2f}/s")
`, srv.URL, strings.Join(accounts, ","), day, strconv.Itoa(seriesSize()), os.Getenv("RELAY_TEST_TARGET_RATE"))
	output, err := probe.CombinedOutput()
	if err != nil {
		t.Fatal(err, string(output))
	}
	t.Log(string(output))
	if strings.Contains(string(output), "below minimum:") {
		t.Error("SDK publication throughput below 20 orders/s")
	}
	for _, a := range terminals {
		streams := redisstream.NewStreams(a.receiver.Accounts[0].StreamPrefix)
		entries, err := a.cache.XRange(t.Context(), streams.CmdTrade, "-", "+").Result()
		if err != nil || len(entries) != seriesSize() || a.cache.XLen(t.Context(), streams.CmdQuery).Val() != 0 {
			t.Fatal("unexpected command streams", a.account, len(entries), err)
		}
		// Command routing is physical. Match every Stream entry against the
		// immutable registration and publication for this account.
		rows, err := a.db.QueryContext(t.Context(), `SELECT p.stream_id,i.body_text FROM securities_command_intents i
			JOIN securities_command_publications p USING(command_id,account_id)
			WHERE i.environment='test' AND i.account_id=$1 AND i.stream_key=$2 AND i.action='order.submit'`, a.account, streams.CmdTrade)
		if err != nil {
			t.Fatal(err)
		}
		registered := make(map[string]string, len(entries))
		for rows.Next() {
			var id, body string
			if err := rows.Scan(&id, &body); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			registered[id] = body
		}
		rows.Close()
		if rows.Err() != nil || len(registered) != len(entries) {
			t.Fatal("publication count mismatch", a.account, rows.Err())
		}
		if mixed {
			var closed, fills, shares int
			err = a.db.QueryRowContext(t.Context(), `SELECT count(*) FILTER(WHERE o.is_terminal AND o.leaves_qty=0
 AND o.cancelled_qty+o.cum_filled_qty=o.order_qty AND coalesce(f.qty,0)=o.cum_filled_qty),
 count(f.fill_id),sum(o.cum_filled_qty) FROM orders o LEFT JOIN fills f USING(account_id,trade_date,gateway_order_id)
 WHERE o.account_id=$1 AND o.gateway_order_id LIKE 'load-%'`, a.account).Scan(&closed, &fills, &shares)
			n := len(entries)
			if err != nil || closed != n || fills != n-(n+2)/3 || shares != (n+1)/3*41+n/3*100 {
				t.Fatal("terminal report mismatch", closed, fills, shares, err)
			}
		}
		for i, m := range entries {
			raw := m.Values["body"].(string)
			var cmd struct {
				Payload trading.SubmitOrderRequest `json:"payload"`
			}
			if err := json.Unmarshal([]byte(raw), &cmd); err != nil || registered[m.ID] != raw ||
				cmd.Payload.AccountID != a.account || cmd.Payload.GatewayOrderID != fmt.Sprintf("load-%d", i) {
				t.Fatalf("wrong account, bytes or sequence on %s at %d: %v", a.account, i, err)
			}
		}
	}
}
