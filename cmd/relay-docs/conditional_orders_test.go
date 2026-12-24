package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/traffic"
)

// Same isolated portal and publisher as the ordinary SDK test. The proof is
// supplied directly here; the API separately tests fixed snapshot selection.
func checkConditionalOrders(t *testing.T, h *hxTerminal, handler http.Handler) {
	ctx, id := t.Context(), h.account
	if !h.conditional {
		t.Fatal("no conditional binding")
	}
	if _, err := h.db.ExecContext(ctx, `INSERT INTO performance_fee_rules
 (rule_id,account_id,version,status,effective_from,market,instrument_type,business_type,trade_side,commission_rate,minimum_commission)
 VALUES ('buy',$1,1,'active',current_date-2,'SH','etf','S','B',0.00005,0.1),
 ('sell',$1,2,'active',current_date-2,'SH','etf','S','S',0.00005,0.1)`, id); err != nil {
		t.Fatal(err)
	}
	scope := h.scope()
	settings, err := scope.Snapshot(ctx, h.db)
	if err != nil {
		t.Fatal(err)
	}
	settings.Policy.Limits = traffic.Limits{Daily: 20, Second: 20, CancelBP: 10000}
	if err := scope.Save(ctx, h.db, settings.Policy); err != nil {
		t.Fatal(err)
	}
	stream := redisstream.NewStreams(h.receiver.Accounts[0].StreamPrefix).CmdTrade
	proof := func(request trading.SubmitOrderRequest) *ledger.ConditionalRegistration {
		conn := h.cache.Conn()
		defer conn.Close()
		v, err := redisstream.ReadHuaxinOrderTraffic(ctx, h.db, conn, h.receiver, id, h.verify)
		if err != nil || !v.Complete {
			t.Fatal(v, err)
		}
		return &ledger.ConditionalRegistration{Environment: "test", GatewayID: id, Request: request, Account: id, Session: v.Session, Generation: v.Generation, Day: v.TradeDate, CashAvailable: "800", Sellable: 100,
			Revision: v.Revision, ValidUntil: time.Now().Add(30 * time.Second), Condition: ledger.OrderCondition{BaselineID: "ab-example", LedgerRevision: v.Revision.AccountRevision,
				PolicyRevision: v.PolicyRevision, FeeRuleID: "buy", FeeRuleVersion: 1}}
	}
	order := trading.SubmitOrderRequest{AccountID: id, Symbol: "515300", Exchange: "SH", TradeSide: "B", OffsetType: "O", BusinessType: "S", TradeDate: h.day,
		GatewayOrderID: "one", ClientOrderID: "one", IdempotencyKey: "intent-one", BasketID: "plan", Qty: 100, Price: 1.243}
	send := func(o trading.SubmitOrderRequest, p *ledger.ConditionalRegistration, accept bool) {
		t.Helper()
		_, err := h.SubmitOrder(ctx, o, orderflow.SubmitOptions{RequestID: "q-" + o.GatewayOrderID, Reservation: p})
		if (err == nil) != accept {
			t.Fatalf("send %s want %v: %v", o.GatewayOrderID, accept, err)
		}
	}
	call := func(key string, body any, code int, environments ...string) ledger.ConditionalReceipt {
		t.Helper()
		method, path, b := "GET", "/v1/accounts/"+id+"/order-intent", []byte(nil)
		if body != nil {
			method, path = "POST", "/v1/orders"
			b, _ = json.Marshal(body)
		}
		r := httptest.NewRequest(method, testSecuritiesOrigin+path, strings.NewReader(string(b)))
		for _, env := range environments {
			r.Header.Add("X-Relay-Expected-Environment", env)
		}
		if body == nil {
			r.Header.Set("Idempotency-Key", key)
		}
		r.Header.Set("Content-Type", "application/json")
		r.RemoteAddr = "127.0.0.1:9091"
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		var out struct{ Data ledger.ConditionalReceipt }
		if w.Code != code || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal(code, w.Code, w.Body.String())
		}
		return out.Data
	}
	p := proof(order)
	bad := *p
	bad.CashAvailable = "124.30"
	send(order, &bad, false)
	bad = *p
	bad.Condition.PolicyRevision++
	send(order, &bad, false)
	bad = *p
	bad.Condition.FeeRuleID = "sell"
	send(order, &bad, false)
	call(order.IdempotencyKey, nil, 404)
	input := struct {
		trading.SubmitOrderRequest
		Condition ledger.OrderCondition `json:"condition"`
	}{order, p.Condition}
	call("", input, 409) // no fixed snapshot
	outcomes := make(chan error, 2)
	for range 2 {
		candidate := *p
		go func() {
			_, err := h.SubmitOrder(ctx, order, orderflow.SubmitOptions{RequestID: "race", Reservation: &candidate})
			outcomes <- err
		}()
	}
	if x, y := <-outcomes, <-outcomes; (x == nil) == (y == nil) {
		t.Fatal("concurrent acceptance", x, y)
	}
	a := call(order.IdempotencyKey, nil, 200)
	if a.Publication != "published" || a.Reservation.State != "held" || strings.TrimRight(a.Reservation.Amount, "0") != "124.4" || a.RevisionAfter == a.RevisionBefore {
		t.Fatal(a)
	}
	if b := call("", input, 200); !b.Replayed || b.CommandID != a.CommandID {
		t.Fatal(b)
	}
	call("", input, 409, "production")
	call("", order, 409, "test") // same key cannot change the reservation contract
	call(order.IdempotencyKey, nil, 409, "test", "test")
	call(order.IdempotencyKey, nil, 409, "production")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "127.0.0.1:9092"
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	probe := exec.CommandContext(ctx, "python3", "-B", "-I", "-S", "-c", `
import sys, urllib.request
sys.path.insert(0, "../../sdk/python")
from relay_sdk import RelayClient
c=RelayClient(sys.argv[1], account_id=sys.argv[2], opener=urllib.request.build_opener(urllib.request.ProxyHandler({})))
a=c.get_order_intent(idempotency_key="intent-one",expected_environment="test")
b=c.submit_order(symbol="515300",exchange="SH",trade_side="B",price=1.243,qty=100,offset_type="O",
                 trade_date=sys.argv[3],gateway_order_id="one",idempotency_key="intent-one",
                 basket_id="plan",condition=a.raw["condition"],expected_environment="test")
assert b.replayed and a.message_id == b.message_id and a.raw["reservation"] == b.raw["reservation"]
`, srv.URL, id, h.day)
	if output, err := probe.CombinedOutput(); err != nil {
		t.Fatal(err, string(output))
	}
	input.Condition.PolicyRevision++
	call("", input, 409)
	input.Condition = p.Condition
	input.Qty = 200
	call("", input, 409)
	second := order
	second.GatewayOrderID, second.ClientOrderID, second.IdempotencyKey = "two", "two", "intent-two"
	send(second, nil, false)
	send(second, p, false)
	if _, err := h.db.ExecContext(ctx, `UPDATE orders SET status='working',gateway_status='working',cum_filled_qty=40,leaves_qty=60,
 adapter_context=jsonb_build_object('counter_session_id',$2::text) WHERE account_id=$1 AND gateway_order_id='one'`, id, a.CounterSessionID); err != nil {
		t.Fatal(err)
	}
	cancelLookup := func(query string, status int, keys ...string) {
		t.Helper()
		r := httptest.NewRequest("GET", testSecuritiesOrigin+"/v1/accounts/"+id+"/order-intent?"+query, nil)
		for _, key := range keys {
			r.Header.Add("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	cancelLookup("action=order.cancel", 404, order.IdempotencyKey)
	cancelLookup("action=order.cancel&action=order.submit", 400, "attempt")
	cancelLookup("action=order.cancel", 400, "attempt", "attempt")
	cancelled, err := h.CancelOrder(ctx, trading.CancelOrderRequest{AccountID: id, GatewayOrderID: "one", CancelID: "attempt", IdempotencyKey: "attempt"}, orderflow.CancelOptions{RequestID: "cancel-request"})
	if err != nil {
		t.Fatal(err)
	}
	call("attempt", nil, 404)
	cancelLookup("action=order.cancel", 200, "attempt")
	if b := call(order.IdempotencyKey, nil, 200); b.Reservation.State != "held" || b.Reservation.RemainingQty != 60 {
		t.Fatal(b)
	}
	if _, err := h.db.ExecContext(ctx, `UPDATE orders SET status='cancelled',is_terminal=true,leaves_qty=0,cancelled_qty=60 WHERE account_id=$1 AND gateway_order_id='one'`, id); err != nil {
		t.Fatal(err)
	}
	if b := call(order.IdempotencyKey, nil, 200); b.Reservation.State != "held" {
		t.Fatal("release before fill", b)
	}
	if _, err := h.db.ExecContext(ctx, `INSERT INTO fills(account_id,fill_id,gateway_order_id,symbol,exchange,trade_side,price,qty,trade_date)
 VALUES ($1,'part-1','one','515300','SH','B',1.243,40,$2)`, id, h.day); err != nil {
		t.Fatal(err)
	}
	if b := call(order.IdempotencyKey, nil, 200); b.Reservation.State != "released" || b.Reservation.CancelBudget != "consumed" {
		t.Fatal(b)
	}
	recoverCancel := exec.CommandContext(ctx, "python3", "-B", "-I", "-S", "-c", `
import sys, urllib.request
sys.path.insert(0, "../../sdk/python")
from relay_sdk import RelayClient
c=RelayClient(sys.argv[1], account_id=sys.argv[2], opener=urllib.request.build_opener(urllib.request.ProxyHandler({})))
pub=c.get_cancel_intent(idempotency_key="attempt",cancel_id="attempt",gateway_order_id="one",
                        trade_date=sys.argv[3],submit_command_id=sys.argv[4],expected_environment="test")
assert pub.message_id==sys.argv[5] and pub.stream_id==sys.argv[6] and pub.request_id=="cancel-request"
assert pub.replayed and pub.raw["publication"]=="published" and "status" not in pub.raw["order"]
`, srv.URL, id, h.day, a.CommandID, cancelled.MessageID, cancelled.StreamID)
	if output, err := recoverCancel.CombinedOutput(); err != nil {
		t.Fatal(err, string(output))
	}
	send(second, p, false)
	second.TradeSide = "S"
	p2 := proof(second)
	p2.Condition.FeeRuleID, p2.Condition.FeeRuleVersion = "sell", 2
	send(second, p2, false)
	p2.Condition.ParentCommandID = a.CommandID
	p2.Generation++
	send(second, p2, false)
	p2.Generation--
	p2.Sellable = 99
	send(second, p2, false)
	p2.Sellable = 100
	// The first child has a terminal partial fill but no actual fee yet.
	send(second, p2, true)
	if b := call(second.IdempotencyKey, nil, 200); b.Reservation.Resource != "sellable_qty" || b.Reservation.Amount != "100" {
		t.Fatal(b)
	}
	cancelUnfilled := func(child trading.SubmitOrderRequest) ledger.ConditionalReceipt {
		t.Helper()
		if _, err := h.db.ExecContext(ctx, `UPDATE orders SET status='cancelled',is_terminal=true,leaves_qty=0,cancelled_qty=order_qty
 WHERE account_id=$1 AND gateway_order_id=$2 AND cum_filled_qty=0`, id, child.GatewayOrderID); err != nil {
			t.Fatal(err)
		}
		receipt := call(child.IdempotencyKey, nil, 200)
		if receipt.Reservation.State != "released" {
			t.Fatal("cancelled child still owns resources", receipt)
		}
		return receipt
	}
	parent := cancelUnfilled(second)
	repo := ledger.NewRepository(h.db)
	third := order
	third.GatewayOrderID, third.ClientOrderID, third.IdempotencyKey = "three", "three", "intent-three"
	stale := proof(third)
	stale.Condition.ParentCommandID = parent.CommandID
	// A late fee changes the revision, but not the closed order/fill book.
	if err := repo.UpsertOrderFeeRecord(ctx, ledger.OrderFeeRecord{
		AccountID: id, TradeDate: h.day, GatewayOrderID: order.GatewayOrderID, FeeRecordID: "fee-one",
		Symbol: order.Symbol, Exchange: string(order.Exchange), TradeSide: string(order.TradeSide), BusinessType: string(order.BusinessType),
		TotalFee: 0.15, FeeAsOf: time.Now(), FeeSource: "broker_order_fund_detail", FeeComplete: true, AssociationComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	send(third, stale, false)
	p3 := proof(third)
	if p3.Revision.AccountRevision == stale.Revision.AccountRevision {
		t.Fatal("late order fee did not invalidate the old revision")
	}
	p3.Condition.ParentCommandID = parent.CommandID
	p3.CashAvailable = "124.39"
	send(third, p3, false)
	// The refreshed balance already includes prior activity: reserve 124.30
	// plus this child's 0.10, not the prior actual or estimated fee again.
	p3.CashAvailable = "124.40"
	send(third, p3, true)
	last := cancelUnfilled(third)
	if strings.TrimRight(last.Reservation.Amount, "0") != "124.4" {
		t.Fatal("unexpected reservation after fee reconciliation", last)
	}
	outside, err := repo.GetOrder(ctx, id, "two")
	if err != nil {
		t.Fatal(err)
	}
	outside.GatewayOrderID, outside.ClientOrderID, outside.IdempotencyKey = "foreign", "outside", "outside"
	outside.OriginMessageID, outside.BasketID = "foreign-source", ""
	if err := repo.CreateOrder(ctx, outside); err != nil {
		t.Fatal(err)
	}
	fourth := order
	fourth.GatewayOrderID, fourth.ClientOrderID, fourth.IdempotencyKey = "four", "four", "intent-four"
	p4 := proof(fourth)
	p4.Condition.ParentCommandID = last.CommandID
	send(fourth, p4, false)
	rows, err := h.cache.XRange(ctx, stream, "-", "+").Result()
	if err != nil || len(rows) != 4 {
		t.Fatal(err, len(rows))
	}
	for _, row := range rows {
		if strings.Contains(row.Values["body"].(string), "condition") {
			t.Fatal("Relay condition leaked to OC")
		}
	}
	t.Run("cancel_two_working_targets", func(t *testing.T) {
		// Only the fixture overlaps the two serial submissions. There are
		// exactly two ratio slots left, and no broker replies between cancels.
		if _, err := h.db.ExecContext(ctx, `UPDATE orders SET status='working',gateway_status='working',
 is_terminal=false,leaves_qty=order_qty,cancelled_qty=0,adapter_context=jsonb_build_object('counter_session_id',$2::text)
 WHERE account_id=$1 AND gateway_order_id IN ('two','three','foreign')`, id, a.CounterSessionID); err != nil {
			t.Fatal(err)
		}
		cancel := func(target, key string) error {
			_, err := h.CancelOrder(ctx, trading.CancelOrderRequest{AccountID: id, GatewayOrderID: target,
				CancelID: key, IdempotencyKey: key}, orderflow.CancelOptions{RequestID: key})
			return err
		}
		if err := cancel("foreign", "outside-cancel"); err == nil {
			t.Fatal("unrelated order consumed a reserved slot")
		}
		if err := cancel("two", "cancel-two"); err != nil {
			t.Fatal(err)
		}
		if err := cancel("two", "second-cancel-two"); err == nil {
			t.Fatal("second cancellation while the first is pending")
		}
		if err := cancel("three", "cancel-three"); err != nil {
			t.Fatal(err)
		}
		cancelLookup("action=order.cancel", 200, "cancel-two")
		cancelLookup("action=order.cancel", 200, "cancel-three")
		if n, err := h.cache.XLen(ctx, stream).Result(); err != nil || n != 6 {
			t.Fatal("expected exactly two additional commands", n, err)
		}
	})
}
