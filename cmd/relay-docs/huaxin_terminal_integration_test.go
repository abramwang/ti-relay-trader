package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/huaxin"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/traffic"
)

// Reuse the isolated trial's databases, including the already published pair.
func hxIntegration(t *testing.T, db *sql.DB, c *redis.Client, receiver, sender config.Config) {
	ctx := t.Context()
	s := redisstream.NewStreams(sender.Accounts[0].StreamPrefix)
	if err := c.Set(ctx, redisstream.ProfileSourceKey, "test:fixture", 0).Err(); err != nil {
		t.Fatal(err)
	}
	undated := fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"heartbeat","message_id":"hb-1","produced_at":%q,
	"routing":{"env":"test","broker_id":"huaxin","gateway_id":"demo","account_id":"demo"},
	"payload":{"state":"UP","state_text":"running","counter_session_id":"now","redis_ready":true,
	"broker_ready":true,"order_snapshot_ready":true,"accepting_trade_commands":true,"accepting_cancel_commands":true,
	"managed_account_id":"demo","credential_status":"loaded","credential_version":1,"credential_key_id":"local",
	"credential_source":"relay_redis_encrypted"}}`, time.Now().UTC().Format(time.RFC3339Nano))
	// The original pair was traded on this counter day, not on the host's today.
	body := strings.Replace(undated, `"payload":{`, `"trade_date":"20261216","payload":{"trade_date":"20261216",`, 1)
	if err := c.XAdd(ctx, &redis.XAddArgs{Stream: s.HB, Values: map[string]any{"body": body}}).Err(); err != nil {
		t.Fatal(err)
	}
	h := &hxTerminal{db: db, receiver: receiver, account: "demo", cache: c,
		verify: func(context.Context, string) error { return nil }}
	if err := h.openLog(filepath.Join(t.TempDir(), "terminal.log")); err != nil {
		t.Fatal(err)
	}
	defer h.log.Close()
	t.Run("unified_reads", func(t *testing.T) { checkTerminalReads(t, h) })
	conn := c.Conn()
	defer conn.Close()
	if v := h.snapshot(ctx); v.Day != "2026-12-16" || !v.Gateway.Cancel || !v.Gateway.Submit || v.Day != v.Gateway.TradeDate ||
		v.Gateway.Heartbeat != "fresh" || v.Gateway.OrderSnapshotReady == nil || !*v.Gateway.OrderSnapshotReady || v.HeartbeatMatched {
		t.Fatal("ordinary simulator ignored login day", v.Day, v.Gateway)
	}
	for _, a := range []string{"submit", "cancel", "cancel-all"} {
		if _, err := h.act(ctx, hxAction{ID: strings.Repeat("a", 32), Day: "2026-12-17", Action: a}); err == nil || !strings.Contains(err.Error(), "柜台交易日") {
			t.Fatal("wrong day accepted", a, err)
		}
	}
	if err := redisstream.CheckHuaxinTerminalIntake(ctx, db, conn, receiver, "demo"); err == nil {
		t.Fatal("missing receipt ownership passed")
	}
	hxFlow := func() (hxCounts, error) {
		v, e := h.scope().Snapshot(ctx, db)
		if e != nil || v.Counts == nil {
			t.Fatal(e, v.Problem)
		}
		return *v.Counts, nil
	}
	save := func() {
		v, e := h.scope().Snapshot(ctx, db)
		if e != nil {
			t.Fatal(e)
		}
		if err := h.scope().Save(ctx, db, traffic.Policy{Revision: v.Revision, Limits: h.limits, Paused: h.paused}); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := h.scope().Snapshot(ctx, db); err != nil || v.Revision != 0 {
		t.Fatal(v, err)
	}
	settings := hxAction{ID: strings.Repeat("f", 32), Day: h.day, Action: "limits", Limits: h.limits}
	if _, err := h.act(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if _, err := h.act(ctx, settings); err == nil {
		t.Fatal("duplicate click accepted")
	}
	settings.ID = strings.Repeat("b", 32)
	if _, err := h.act(ctx, settings); !errors.Is(err, traffic.ErrChanged) {
		t.Fatal("stale revision", err)
	}
	check := hxAction{ID: strings.Repeat("c", 32), Day: h.day, Action: "rate-check"}
	if v, err := h.act(ctx, check); err != nil || !strings.Contains(v.Message, "第 21 笔") {
		t.Fatal(v, err)
	}
	before, err := hxFlow()
	if err != nil || before.Orders != 1 || before.Cancels != 1 {
		t.Fatal(before, err)
	}
	first := trading.SubmitOrderRequest{AccountID: "demo", TradeDate: h.day, Symbol: "600000", Exchange: "SH", Price: 10, Qty: 100,
		TradeSide: "S", BusinessType: "S", GatewayOrderID: "local-a", ClientOrderID: "local-a", IdempotencyKey: "local-a"}
	submit := func(id string) hxResult {
		req := first
		req.GatewayOrderID, req.ClientOrderID, req.IdempotencyKey = id, id, id
		return h.dispatch(ctx, sender, hxAction{Action: "submit", Session: "now", ID: id}, req, 0, hxTarget{ID: id})
	}
	h.limits.Daily = 3
	save()
	if r := submit("local-a"); r.Status != "sent" || !strings.Contains(r.Message, "达到") {
		t.Fatal(r)
	}
	if r := submit("blocked"); r.Status != "blocked" || !strings.Contains(r.Message, "单日申报超限") {
		t.Fatal(r)
	}
	if n := c.XLen(ctx, s.CmdTrade).Val(); n != 3 {
		t.Fatal("daily limit leaked command", n)
	}
	h.limits.Daily = 100
	save()
	if r := submit("local-b"); r.Status != "sent" {
		t.Fatal(r)
	}
	if _, err := db.ExecContext(ctx, `UPDATE orders SET status='working',gateway_status='working',leaves_qty=100,
		adapter_context='{"counter_session_id":"now"}' WHERE account_id='demo' AND gateway_order_id IN ('local-a','local-b')`); err != nil {
		t.Fatal(err)
	}
	view := h.snapshot(ctx)
	if view.Problem != "" || len(view.Targets) != 2 || view.Key == "" {
		t.Fatalf("unexpected snapshot: %s, %d targets", view.Problem, len(view.Targets))
	}
	if stale, held, err := h.cancelScope(ctx, "stale", "", ""); err != nil || len(stale) != 0 ||
		held["local-a"] != "other_session" || held["local-b"] != "other_session" {
		t.Fatal(stale, held, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE orders SET adapter_context='{}' WHERE account_id='demo' AND gateway_order_id='local-a'`); err != nil {
		t.Fatal(err)
	}
	if check := h.snapshot(ctx); check.Excluded["local-a"] != "missing_session" || len(check.Targets) != 1 ||
		check.Targets[0].ID != "local-b" || check.Key == view.Key {
		t.Fatal("missing session entered cancel set", check.Excluded, check.Targets)
	}
	if _, err := db.ExecContext(ctx, `UPDATE orders SET adapter_context='{"counter_session_id":"now"}' WHERE account_id='demo' AND gateway_order_id='local-a'`); err != nil {
		t.Fatal(err)
	}
	h.paused = true
	save()
	if r := submit("paused"); r.Status != "blocked" || !strings.Contains(r.Message, "暂停") {
		t.Fatal(r)
	}
	// Cancel while paused. First child brings the ratio to 2/3, second
	// would raise it to 100%. Neither a duplicate nor the blocked child is sent.
	h.limits.CancelBP = 7000
	save()
	action := hxAction{Action: "cancel-all", Session: "now", ID: "all"}
	result, err := h.applyBatch(ctx, action, view.Targets, func(ctx context.Context, i int, target hxTarget) hxResult {
		return h.dispatch(ctx, sender, action, trading.SubmitOrderRequest{}, i, target)
	})
	if err != nil || len(result.Results) != 2 || result.Results[0].Status != "sent" || !strings.Contains(result.Results[1].Message, "撤单比例超限") {
		t.Fatal(result, err)
	}
	remaining, held, err := h.cancelScope(ctx, "now", "", "")
	if err != nil || len(remaining) != 1 || remaining[0].ID != "local-b" || hxTargetKey(remaining) == view.Key || held["local-a"] != "cancel_pending" {
		t.Fatal(remaining, held, err)
	}
	if r := h.dispatch(ctx, sender, hxAction{Action: "cancel", Session: "now", ID: "again"}, trading.SubmitOrderRequest{}, 0, view.Targets[0]); r.Status != "skipped" {
		t.Fatal(r)
	}
	if n := c.XLen(ctx, s.CmdTrade).Val(); n != 5 {
		t.Fatal("blocked cancel leaked", n)
	}
	after, err := hxFlow()
	if err != nil || after.Cancels != 2 || after.Orders != 3 {
		t.Fatal(after, err)
	}
	// A single pre-existing batch publication consumes 20 slots, not one.
	// Let the earlier publications roll out of the 1s window first.
	time.Sleep(1050 * time.Millisecond)
	h.paused = false
	save()
	pub, err := redisstream.OpenHuaxinTestOrderPublisher(sender, func(context.Context, *redis.Conn) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	service, err := orderflow.New(orderflow.Options{Config: sender, Ledger: huaxin.Ledger{Repository: ledger.NewRepository(db)}, Publisher: pub})
	if err != nil {
		t.Fatal(err)
	}
	batch := trading.BatchSubmitOrderRequest{AccountID: h.account, IdempotencyKey: "synthetic-burst"}
	for i := 0; i < 20; i++ {
		child := first
		child.GatewayOrderID = fmt.Sprintf("burst-%d", i)
		child.ClientOrderID, child.IdempotencyKey = child.GatewayOrderID, child.GatewayOrderID
		batch.Orders = append(batch.Orders, child)
	}
	// The independent SDK/API service does not share the page's memory.
	h.limits.Second = 19
	save()
	if _, err := service.BatchSubmitOrders(ctx, batch, orderflow.BatchSubmitOptions{}); !errors.Is(err, traffic.ErrBlocked) {
		t.Fatal(err)
	}
	if _, err := ledger.NewRepository(db).GetOrder(ctx, h.account, batch.Orders[0].GatewayOrderID); !errors.Is(err, ledger.ErrOrderNotFound) {
		t.Fatal("blocked batch created draft", err)
	}
	h.limits.Second = 20
	save()
	if result, err := service.BatchSubmitOrders(ctx, batch, orderflow.BatchSubmitOptions{}); err != nil || !strings.Contains(result.TrafficWarning, "20 笔/s") {
		t.Fatal(err)
	}
	if again, err := service.BatchSubmitOrders(ctx, batch, orderflow.BatchSubmitOptions{}); err != nil || !again.Replayed {
		t.Fatal("replay must not spend slots", err)
	}
	if r := submit("too-fast"); r.Status != "blocked" || !strings.Contains(r.Message, "第 21 笔") {
		t.Fatal(r)
	}
	if n := c.XLen(ctx, s.CmdTrade).Val(); n != 6 {
		t.Fatal("rate limit leaked", n)
	}
	time.Sleep(1050 * time.Millisecond)
	after, err = hxFlow()
	if err != nil || after.Second != 0 || after.Orders != 23 || after.Cancels != 2 {
		t.Fatal(after, err)
	}
	blocked := strings.NewReplacer(`"running"`, `"broker_global_state_rejection"`, `"accepting_trade_commands":true`, `"accepting_trade_commands":false`, `"hb-1"`, `"hb-2"`).Replace(body)
	if err := c.XAdd(ctx, &redis.XAddArgs{Stream: s.HB, Values: map[string]any{"body": blocked}}).Err(); err != nil {
		t.Fatal(err)
	}
	if h, err := h.gateway(ctx, conn); err != nil || h.Submit || !h.Cancel {
		t.Fatal(h, err)
	}
	if err := c.XAdd(ctx, &redis.XAddArgs{Stream: s.HB, Values: map[string]any{"body": undated}}).Err(); err != nil {
		t.Fatal(err)
	}
	if v := h.snapshot(ctx); v.Day != "" || v.Gateway.Cancel || v.Gateway.Submit || len(v.Targets) != 0 || v.Counts != nil || !strings.Contains(v.Problem, "交易日未核实") {
		t.Fatal("missing counter date inherited old state", v.Day, v.Gateway)
	}
	offline := strings.NewReplacer(`"hb-1"`, `"not-ready"`, `"broker_ready":true`, `"broker_ready":false`, `"order_snapshot_ready":true`, `"order_snapshot_ready":false`).Replace(body)
	if err := c.XAdd(ctx, &redis.XAddArgs{Stream: s.HB, Values: map[string]any{"body": offline}}).Err(); err != nil {
		t.Fatal(err)
	}
	if v := h.snapshot(ctx); v.Day != "" || v.Gateway.Broker || v.Gateway.Cancel || v.Gateway.Submit || v.Gateway.Heartbeat != "fresh" ||
		v.Gateway.CredentialVersion != 1 || v.Gateway.OrderSnapshotReady == nil || *v.Gateway.OrderSnapshotReady || !strings.Contains(v.Problem, "交易柜台未就绪") {
		t.Fatal("live process confused with logged-in broker", v.Gateway, v.Problem)
	}
	var old map[string]any
	if err := json.Unmarshal([]byte(body), &old); err != nil {
		t.Fatal(err)
	}
	old["message_id"] = "expired"
	old["produced_at"] = time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339Nano)
	stale, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.XAdd(ctx, &redis.XAddArgs{Stream: s.HB, Values: map[string]any{"body": string(stale)}}).Err(); err != nil {
		t.Fatal(err)
	}
	if v := h.snapshot(ctx); v.Day != "" || v.Gateway.Session != "" || v.Gateway.Heartbeat != "stale" || v.Gateway.At.IsZero() || v.Gateway.OrderSnapshotReady != nil ||
		v.Gateway.Broker || v.Gateway.Cancel || v.Gateway.Submit || v.Gateway.CredentialVersion != 0 || !strings.Contains(v.Problem, "已过期") {
		t.Fatal("stale heartbeat restored execution state", v.Gateway, v.Problem)
	}
	// The 7x24 login may be decades away from Shanghai time.
	h.receiver.Accounts[0].CounterTradeDate = true
	sender.Accounts[0].CounterTradeDate = true
	next := strings.NewReplacer(`"hb-1"`, `"hb-3"`, `"20261216"`, `"20450806"`).Replace(body)
	if err := c.XAdd(ctx, &redis.XAddArgs{Stream: s.HB, Values: map[string]any{"body": next}}).Err(); err != nil {
		t.Fatal(err)
	}
	v := h.snapshot(ctx)
	if v.Day != "2045-08-06" || v.Problem != "" || v.Counts == nil || v.Counts.Orders != 0 || v.Counts.Cancels != 0 || !v.Gateway.Submit || !v.Gateway.Cancel || len(v.Targets) != 0 {
		t.Fatal("unexpected counter snapshot", v.Day, v.Problem, v.Counts, v.Gateway)
	}
	if r := submit("stale-order-day"); r.Status != "blocked" {
		t.Fatal(r)
	}
	first.TradeDate = v.Day
	if r := submit("counter-day"); r.Status != "sent" {
		t.Fatal(r)
	}
	if got, e := hxFlow(); e != nil || got.Orders != 1 || got.Cancels != 0 {
		t.Fatal(got, e)
	}
	// R3 sends the wall date on both callbacks. Only the second has
	// broker_trade_date. Each must update the existing simulated-day draft.
	repo := ledger.NewRepository(db)
	draft, err := repo.GetOrder(ctx, h.account, "counter-day")
	if err != nil || draft.OriginMessageID == "" || draft.TradeDate != v.Day {
		t.Fatal("missing counter-day draft", err)
	}
	for i, state := range []string{"accepted", "working"} {
		native := ""
		if state == "working" {
			native = `,"broker_trade_date":"20450806"`
		}
		raw := fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"event","event_type":"order.event",
			"routing":{"env":"test","broker_id":"huaxin","gateway_id":"demo","account_id":"demo"},
			"message_id":"day-%s","origin_message_id":%q,"gateway_order_id":"counter-day",
			"produced_at":"2026-12-20T14:00:00+08:00","adapter_context":{"trade_date":"20261220"%s},
			"payload":{"account_id":"demo","gateway_order_id":"counter-day","trade_date":"20261220",
				"counter_session_id":"now","order_id":123,"gateway_status":%q,"leaves_qty":100,
				"symbol":"600000","exchange":"SH","trade_side":"S","business_type":"S","order_qty":100,"limit_price":10}}`,
			state, draft.OriginMessageID, native, state)
		res := redisstream.ProcessLedgerEntry(ctx, huaxin.Ledger{Repository: repo}, s.Event, fmt.Sprintf("1797746672000-%d", i), map[string]any{"body": raw})
		if res.OrderEvents != 1 || res.Orders != 1 || res.Archived != 1 || res.LedgerErrors != 0 {
			t.Fatal(res)
		}
		rows, err := repo.ListOrders(ctx, trading.OrderQuery{AccountID: h.account, GatewayOrderID: draft.GatewayOrderID})
		if err != nil || len(rows) != 1 || rows[0].TradeDate != v.Day || string(rows[0].GatewayStatus) != state {
			t.Fatalf("%s split the simulated-day order: rows=%d, err=%v", state, len(rows), err)
		}
	}
	if targets, err := h.targets(ctx, "now", "", ""); err != nil || len(targets) != 1 || targets[0].ID != draft.GatewayOrderID {
		t.Fatal("working order not available for cancellation", targets, err)
	}
	// A query can replace the projected session without replacing the
	// original event. Check both the full list and single-target checks.
	for _, session := range []string{"now", "later", "now"} {
		if _, err := db.ExecContext(ctx, `UPDATE orders SET adapter_context=jsonb_build_object(
			'counter_session_id',$1::text,'relay_reply_status','completed')
			WHERE account_id=$2 AND trade_date=$3::date AND gateway_order_id=$4`,
			session, h.account, v.Day, draft.GatewayOrderID); err != nil {
			t.Fatal(err)
		}
		for _, only := range []string{"", draft.GatewayOrderID} {
			current, held, err := h.cancelScope(ctx, session, only, "")
			if err != nil || (session == "now" && (len(current) != 1 || len(held) != 0)) ||
				(session == "later" && (len(current) != 0 || held[draft.GatewayOrderID] != "other_session")) {
				t.Fatal("projected session overrode event", session, only, current, held, err)
			}
		}
	}
	t.Run("secondary_market_etf", func(t *testing.T) {
		catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/metadata/instruments" || r.URL.Query().Get("security_ids") != "515300.SH" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, hxETFMeta)
		}))
		defer catalog.Close()
		h.market, err = market.NewMeridianClient(config.MarketConfig{BaseURL: catalog.URL, TimeoutSeconds: 1})
		if err != nil {
			t.Fatal(err)
		}
		a := hxAction{Action: "submit", Session: "now", ID: strings.Repeat("e", 32), Day: v.Day,
			Order: hxTicket{"515300.SH", "B", "limit", "1.335", "100"}}
		order, err := h.submitRequest(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		if r := h.dispatch(ctx, sender, a, order, 0, hxTarget{ID: order.GatewayOrderID}); r.Status != "sent" {
			t.Fatal(r)
		}
		entries, err := c.XRevRangeN(ctx, s.CmdTrade, "+", "-", 1).Result()
		if err != nil || len(entries) != 1 {
			t.Fatal(entries, err)
		}
		var wire struct {
			Action  string                     `json:"action"`
			Payload trading.SubmitOrderRequest `json:"payload"`
		}
		if err := json.Unmarshal([]byte(entries[0].Values["body"].(string)), &wire); err != nil {
			t.Fatal(err)
		}
		p := wire.Payload
		if wire.Action != "order.submit" || p.Symbol != "515300" || p.Exchange != "SH" || p.BusinessType != "S" ||
			p.TradeSide != "B" || p.Price != 1.335 || p.Qty != 100 || p.TradeDate != v.Day || p.AccountID != h.account {
			t.Fatalf("unexpected ETF command: %+v", wire)
		}
	})
	mismatch := strings.Replace(next, `"20450806"`, `"20450807"`, 1)
	if err := c.XAdd(ctx, &redis.XAddArgs{Stream: s.HB, Values: map[string]any{"body": mismatch}}).Err(); err != nil {
		t.Fatal(err)
	}
	if v := h.snapshot(ctx); v.Day != "" || v.Gateway.Submit || v.Gateway.Cancel || v.Problem == "" {
		t.Fatal("counter date conflict", v.Day, v.Gateway)
	}
	if n := c.XLen(ctx, s.CmdTrade).Val(); n != 8 {
		t.Fatal("wrong command count", n)
	}
}

func checkTerminalReads(t *testing.T, h *hxTerminal) {
	live, _ := terminalConfigs()
	s := &portalServer{cfg: live, logger: slog.Default(), controls: map[string]*accountControls{
		"test/demo": {paper: h},
	}}
	testFile := filepath.Join(t.TempDir(), "ledger.yaml")
	raw := fmt.Sprintf(`service: {environment: test, mode: docs}
database: {dsn: %q, expected_name: hx_trial_test}
redis: {env: test, url: %q}
accounts:
  - {account_id: demo, broker_id: huaxin, gateway_id: demo, enabled: true, stream_prefix: "relay:test:v1:huaxin:demo"}
  - {account_id: other, broker_id: huaxin, gateway_id: other, enabled: true, stream_prefix: "relay:test:v1:huaxin:other"}
`, h.receiver.Database.DSN, h.receiver.Redis.URL)
	if err := os.WriteFile(testFile, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	stop, err := s.bindTerminalLedger(mux, testFile, true)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for _, bad := range []string{"other", "live", "demo,demo", "demo,", "demo,other"} {
		if _, err := s.securitiesAPI(api.Dependencies{}, bad, ""); err == nil || len(s.standardReads) != 0 {
			t.Fatal("invalid reader set accepted", bad)
		}
	}
	handler, err := s.securitiesAPI(api.Dependencies{}, "demo", "")
	if err != nil {
		t.Fatal(err)
	}
	mux.Handle("/v1/", handler)
	mux.HandleFunc("/trade", s.handleTradeTerminal)
	get := func(path string, code int) string {
		t.Helper()
		r := httptest.NewRecorder()
		mux.ServeHTTP(r, httptest.NewRequest("GET", path, nil))
		if r.Code != code {
			t.Fatalf("%s got %d, want %d: %.250s", path, r.Code, code, r.Body.String())
		}
		return r.Body.String()
	}
	for _, id := range []string{"demo", "other"} {
		page := get("/trade?terminal_scope=test&terminal_account="+id, 200)
		if strings.Contains(page, `data-standard-reads="true"`) != (id == "demo") {
			t.Fatal("incorrect terminal read path", id)
		}
	}
	ctx := t.Context()
	streams := redisstream.NewStreams(h.receiver.Accounts[0].StreamPrefix)
	counts := func() [2]int64 {
		return [2]int64{h.cache.XLen(ctx, streams.CmdQuery).Val(), h.cache.XLen(ctx, streams.CmdTrade).Val()}
	}
	before := counts()
	waitProfile(t, "read-only event bridge", func() bool { return s.readLedger.Dependencies.EventBridgePing(ctx) == nil })
	for _, path := range []string{"orders?account_id=demo&enrich=false", "fills?account_id=demo&enrich=false",
		"history/orders?account_id=demo&enrich=false", "accounts/demo/positions?enrich=false"} {
		var main, old struct{ Data json.RawMessage }
		if json.Unmarshal([]byte(get("/v1/"+path, 200)), &main) != nil ||
			json.Unmarshal([]byte(get(terminalLedgerPrefix+"/v1/"+path, 200)), &old) != nil ||
			len(main.Data) == 0 || string(main.Data) != string(old.Data) {
			t.Fatal("ledger differs by client", path)
		}
	}
	get("/v1/orders?account_id=other", 404)
	get("/v1/accounts/demo/fees", 200)
	get("/v1/order-cancel-attempts?account_id=demo", 200)
	get("/v1/command-status/absent?account_id=demo", 200)
	if status := get("/v1/accounts/demo/status", 200); !strings.Contains(status, `"status":"ok"`) ||
		!strings.Contains(status, `"trading_enabled":false`) {
		t.Fatal(status)
	}
	ready := get("/v1/accounts/demo/readiness?force=true", 200)
	for _, want := range []string{`"counter_session_id":"now"`, `"trade_date":"2026-12-16"`, `"order_entry_ready":false`, `"accepting_cancel_commands":true`} {
		if !strings.Contains(ready, want) {
			t.Fatal("bad readiness", ready)
		}
	}
	original := h.verify
	h.verify = func(context.Context, string) error { return errors.New("fixture offline") }
	defer func() { h.verify = original }()
	get("/v1/accounts/demo/readiness", 503)
	if !strings.Contains(get("/v1/accounts/demo/status", 200), `"status":"degraded"`) || before != counts() {
		t.Fatal("unverified receiver or command side effect")
	}
}
