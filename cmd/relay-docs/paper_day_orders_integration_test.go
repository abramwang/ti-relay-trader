package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

type paperCloseClock struct{ at time.Time }

func (c *paperCloseClock) Now() time.Time { return c.at }

func TestDayOrdersPostgresPaper(t *testing.T) {
	_, db := profilePG(t, isolatedPGConfig(t), "paper_day_orders")
	ctx := t.Context()
	repo := ledger.NewRepository(db)
	const account, day, prefix = "00000001", "2025-06-12", "relay:test:v1:huaxin:00000001"
	closeAt := timeutil.AShareTradingDayClose(day)
	clock := &paperCloseClock{closeAt.Add(-time.Second)}
	cfg := config.Config{
		Service:  config.ServiceConfig{Environment: config.EnvironmentTest},
		Redis:    config.RedisConfig{Env: "test"},
		Accounts: []config.AccountRouteConfig{{AccountID: account, GatewayID: account, BrokerID: "huaxin", StreamPrefix: prefix, Enabled: true}},
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(repo.UpsertAccount(ctx, trading.Account{AccountID: account, BrokerID: "huaxin", GatewayID: account, StreamPrefix: prefix, Status: "enabled", Enabled: true}))
	s, err := orderflow.New(orderflow.Options{Config: cfg, Ledger: repo, Clock: clock})
	must(err)
	h, err := api.NewTerminalLedger(cfg, nil, s, repo, nil)
	must(err)
	get := func(path string) orderflow.ListOrdersResult {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/"+path+"&account_id="+account, nil))
		var reply struct{ Data orderflow.ListOrdersResult }
		must(json.Unmarshal(rec.Body.Bytes(), &reply))
		if rec.Code != 200 {
			t.Fatal(rec.Code, rec.Body.String())
		}
		return reply.Data
	}
	const today = "orders?trade_date=" + day
	const history = "history/orders?date_from=" + day + "&date_to=" + day
	at := closeAt.Add(-time.Hour)
	add := func(i int, id string, partial bool) {
		o := trading.Order{AccountID: account, GatewayOrderID: id, OrderID: int64(100 + i), OrderStreamID: "ref-" + id, OriginMessageID: "origin-" + id,
			TradeDate: day, Symbol: "159530", Exchange: "SZ", TradeSide: "B", BusinessType: "S", LimitPrice: 1.3, OrderQty: 100, LeavesQty: 100,
			Status: "working", GatewayStatus: "working", AdapterStatusName: "queued", AdapterStatusCode: 2, CreatedAt: at, LastUpdatedAt: at,
			AdapterContext: map[string]any{"counter_session_id": "session"}}
		if partial {
			o.Symbol, o.Exchange = "600000", "SH"
			o.CumFilledQty, o.LeavesQty = 30, 70
			o.Status, o.AdapterStatusName, o.AdapterStatusCode = "partially_filled", "dealt", -8
		}
		must(repo.UpsertOrder(ctx, o))
		if id == "draft-only" {
			return
		}
		stream := ledger.StreamRef{Key: prefix + ":event", ID: fmt.Sprintf("10-%d", i)}
		source := ledger.SourceRef{OriginMessageID: o.OriginMessageID}
		event := trading.OrderEvent{EventID: "real-" + id, Order: o, ProducedAt: at}
		must(repo.AppendOrderEvent(ctx, event, stream, source))
		if id == "wrong-order" {
			o.OrderID++
		}
		body := map[string]any{"routing": map[string]string{"env": "test", "account_id": account, "gateway_id": account, "broker_id": "huaxin"}, "payload": o}
		if id == "gtc" {
			payload, err := json.Marshal(o)
			must(err)
			var fields map[string]any
			must(json.Unmarshal(payload, &fields))
			fields["time_in_force"] = "GTC"
			body["payload"] = fields
		}
		raw, err := json.Marshal(body)
		must(err)
		must(repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{AccountID: account, StreamRef: stream, SourceRef: source, Direction: "out", Role: "event",
			EventType: "order.event", MessageType: "event", Body: body, BodyText: string(raw), ReceivedAt: at}))
	}
	add(1, "zero", false)
	add(2, "partial", true)
	add(3, "draft-only", false)
	add(4, "pending", false)
	must(repo.UpsertOrderCancelAttempt(ctx, ledger.OrderCancelAttempt{AccountID: account, TradeDate: day, GatewayOrderID: "pending", AttemptID: "c", Status: "accepted", OccurredAt: at}))
	if got := get(today + "&status=cancelled"); got.Count != 0 {
		t.Fatal("early expiry", got)
	}
	clock.at = closeAt
	if got := get(today + "&status=cancelled"); got.Count != 1 || got.Orders[0].GatewayOrderID != "zero" {
		t.Fatal("missing fill did not block", got)
	}
	fill := trading.Fill{AccountID: account, TradeDate: day, FillID: "actual", GatewayOrderID: "partial", Symbol: "600000", Exchange: "SH", TradeSide: "B", BusinessType: "S", Qty: 30, Price: 1.3, MatchedAt: at}
	must(repo.InsertFill(ctx, fill, ledger.StreamRef{Key: prefix + ":event", ID: "11-1"}, ledger.SourceRef{}))
	first := get(history + "&status=cancelled&limit=1")
	if first.Count != 1 || first.NextCursor == "" {
		t.Fatalf("first: %+v", first)
	}
	second := get(history + "&status=cancelled&limit=1&cursor=" + first.NextCursor)
	if second.Count != 1 || second.NextCursor != "" || second.Orders[0].GatewayOrderID == first.Orders[0].GatewayOrderID {
		t.Fatalf("second: %+v", second)
	}
	for _, o := range []trading.Order{first.Orders[0], second.Orders[0]} {
		if !o.IsTerminal || o.Status != "cancelled" || !o.TerminalAt.Equal(closeAt) || o.LeavesQty != 0 || o.DayEnd == nil ||
			o.DayEnd.Basis != "simulation_day_rule" || o.DayEnd.OrderEventID != "real-"+o.GatewayOrderID || o.DayEnd.CaptureRunID != "" ||
			o.CancelledQty != o.DayEnd.RawLeavesQty || o.CumFilledQty+o.CancelledQty != 100 || o.GatewayStatus != "working" {
			t.Fatalf("expiry: %+v", o)
		}
	}
	if got := get(today + "&status=working"); got.Count != 2 {
		t.Fatal("missing event and pending cancel should remain", got)
	}
	terminal := hxTerminal{account: account, day: day, db: db, receiver: cfg}
	targets, held, err := terminal.cancelScope(ctx, "session", "", "")
	must(err)
	if len(targets) != 0 || held["draft-only"] != "day_end_pending" || held["pending"] != "cancel_pending" || len(held) != 2 {
		t.Fatalf("cancel set: %+v %+v", targets, held)
	}
	raw, err := repo.GetOrder(ctx, account, "zero")
	must(err)
	if raw.Status != "working" || raw.IsTerminal || raw.LeavesQty != 100 {
		t.Fatal("archive mutated", raw)
	}
	cfg.Accounts[0].TradingEnabled = true
	exec, err := orderflow.New(orderflow.Options{Config: cfg, Ledger: repo, Clock: clock, Publisher: forbiddenDayPublisher{t}})
	must(err)
	_, err = exec.CancelOrder(ctx, trading.CancelOrderRequest{AccountID: account, GatewayOrderID: "zero", IdempotencyKey: "cancel-new"}, orderflow.CancelOptions{})
	if !errors.Is(err, orderflow.ErrOrderTerminalNotCancelable) {
		t.Fatal("expired order cancellation", err)
	}
	cfg.Accounts[0].CounterTradeDate = true
	if got := get(today + "&status=cancelled"); got.Count != 0 {
		t.Fatal("7x24 expired", got)
	}
	cfg.Accounts[0].CounterTradeDate = false
	add(5, "wrong-order", false)
	add(6, "gtc", false)
	for _, id := range []string{"wrong-order", "gtc"} {
		got := get(today + "&gateway_order_id=" + id)
		if got.Count != 1 || got.Orders[0].IsTerminal || got.Orders[0].DayEnd == nil || got.Orders[0].DayEnd.Reason != "pending_review" {
			t.Fatalf("unproven expiry %s: %+v", id, got)
		}
	}
	fill.GatewayOrderID, fill.Symbol, fill.Exchange, fill.FillID = "zero", "159530", "SZ", "late"
	must(repo.InsertFill(ctx, fill, ledger.StreamRef{Key: prefix + ":event", ID: "11-2"}, ledger.SourceRef{}))
	if got := get(today + "&gateway_order_id=zero"); got.Count != 1 || got.Orders[0].IsTerminal || got.Orders[0].DayEnd == nil || got.Orders[0].DayEnd.Reason != "pending_review" {
		t.Fatalf("late fill did not invalidate projection: %+v", got)
	}
}
