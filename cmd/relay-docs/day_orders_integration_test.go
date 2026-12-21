package main

import (
	"context"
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
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
)

type forbiddenDayPublisher struct{ t *testing.T }

func (p forbiddenDayPublisher) PublishCommand(context.Context, string, redisstream.CommandEnvelope) (redisstream.CommandPublishResult, error) {
	p.t.Fatal("unexpected publication")
	return redisstream.CommandPublishResult{}, nil
}

func TestDayOrdersPostgres(t *testing.T) {
	_, db := profilePG(t, isolatedPGConfig(t), "day_orders")
	ctx := t.Context()
	repo := ledger.NewRepository(db)
	const account, day, prefix = "day-test", "2025-06-12", "relay:prod:v1:huaxin:fixture"
	start, _ := time.Parse(time.RFC3339, day+"T15:01:00+08:00")
	cfg := config.Config{Service: config.ServiceConfig{Environment: config.EnvironmentProduction}, Accounts: []config.AccountRouteConfig{{AccountID: account, BrokerID: "huaxin", GatewayID: "fixture", StreamPrefix: prefix, Enabled: true, TradingEnabled: true}}}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(repo.UpsertAccount(ctx, trading.Account{AccountID: account, BrokerID: "huaxin", GatewayID: "fixture", StreamPrefix: prefix, Status: "enabled", Enabled: true, TradingEnabled: true}))
	s, err := orderflow.New(orderflow.Options{Config: cfg, Ledger: repo, Publisher: forbiddenDayPublisher{t}})
	must(err)
	h := api.NewWithDependencies(cfg, nil, api.Dependencies{Orders: s, Jobs: repo, Settlements: repo})
	get := func(filter string) orderflow.ListOrdersResult {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/orders?account_id="+account+"&trade_date="+day+filter, nil))
		if rec.Code != 200 {
			t.Fatalf("%d: %s", rec.Code, rec.Body)
		}
		var reply struct {
			Data orderflow.ListOrdersResult `json:"data"`
		}
		must(json.Unmarshal(rec.Body.Bytes(), &reply))
		return reply.Data
	}
	order := trading.Order{AccountID: account, TradeDate: day, Symbol: "600000", Exchange: "SH", TradeSide: "B", BusinessType: "S", LimitPrice: 10, OrderQty: 1000, LeavesQty: 1000, Status: "working", GatewayStatus: "working", AdapterStatusName: "queued", CreatedAt: start.Add(-time.Hour), LastUpdatedAt: start}
	var orders []trading.Order
	for _, id := range []string{"zero", "cancel-pending", "missing", "partial"} {
		order.GatewayOrderID = id
		if id == "partial" {
			order.Status = "partially_filled"
			order.AdapterStatusName, order.AdapterStatusCode = "dealt", -8
			order.CumFilledQty = 300
			order.LeavesQty = 700
		}
		must(repo.UpsertOrder(ctx, order))
		if id != "missing" {
			orders = append(orders, order)
		}
	}
	fill := trading.Fill{AccountID: account, TradeDate: day, GatewayOrderID: "partial", FillID: "fill1", Symbol: "600000", Exchange: "SH", TradeSide: "B", BusinessType: "S", Price: 10, Qty: 300, MatchedAt: start.Add(-time.Hour)}
	must(repo.InsertFill(ctx, fill, ledger.StreamRef{Key: prefix + ":event", ID: "10-0"}, ledger.SourceRef{}))
	must(repo.UpsertOrderCancelAttempt(ctx, ledger.OrderCancelAttempt{AttemptID: "attempt1", AccountID: account, TradeDate: day, GatewayOrderID: "cancel-pending", Status: "accepted", OccurredAt: start}))
	terms := map[string]any{}
	// Counter timestamps come from a different clock than local send/receipt
	// times. In production, the asset observation preceded send by ~75 ms.
	observed := start.Add(-75 * time.Millisecond)
	const native = account + "01"
	archive := func(n int, step, action, result string, items any) {
		origin := "refresh-" + step
		cmd := redisstream.NewCommandEnvelope(action, origin, "req-"+step, "req-"+step, "key-"+step, map[string]string{"account_id": account}, start)
		must(repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{
			StreamRef: ledger.StreamRef{Key: prefix + ":cmd.query", ID: fmt.Sprintf("10-%d", n)},
			SourceRef: ledger.SourceRef{OriginMessageID: origin, RequestID: cmd.RequestID}, Direction: "in",
			Role: "cmd.query", Action: action, MessageType: "command", AccountID: account, Body: cmd, ReceivedAt: start,
		}))
		terms[step] = map[string]any{"account_id": account, "action": action, "success": true, "terminal": true, "terminal_count": 1, "origin_message_id": origin, "reply_count": 1}
		body := map[string]any{"protocol": "relay.stream.v1", "message_type": "reply", "message_id": "reply-" + step, "origin_message_id": origin, "action": action, "result_type": result, "status": "completed", "code": "OK", "routing": map[string]string{"env": "prod", "broker_id": "huaxin", "gateway_id": "fixture", "account_id": account}, "produced_at": start.Add(time.Second), "chunk": map[string]bool{"is_last": true}, "payload": map[string]any{"items": items}}
		body["request_id"] = cmd.RequestID
		if step == "asset" {
			body["payload"] = map[string]any{"account": map[string]string{"account_id": native}}
			body["produced_at"] = observed
		}
		raw, err := json.Marshal(body)
		must(err)
		must(repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{StreamRef: ledger.StreamRef{Key: prefix + ":reply", ID: fmt.Sprintf("11-%d", n)}, SourceRef: ledger.SourceRef{OriginMessageID: origin}, Direction: "out", Role: "reply", Action: action, MessageType: "reply", AccountID: account, Body: body, BodyText: string(raw), ReceivedAt: start.Add(2 * time.Second)}))
	}
	archive(0, "asset", "account.asset.query", "asset_page", nil)
	rawOrders, err := json.Marshal(orders)
	must(err)
	var nativeOrders []map[string]any
	must(json.Unmarshal(rawOrders, &nativeOrders))
	for _, item := range nativeOrders {
		item["account_id"] = native
		item["adapter_status"] = item["adapter_status_name"]
		delete(item, "adapter_status_name")
		if item["status"] == "partially_filled" {
			item["gateway_status"] = "partially_filled"
		}
		delete(item, "status")
	}
	archive(1, "orders", "order.list.query", "order_page", nativeOrders)
	nativeFill := fill
	nativeFill.AccountID = native
	archive(2, "fills", "fill.list.query", "fill_page", []trading.Fill{nativeFill})
	archive(3, "fees", "fee.list.query", "fee_page", []ledger.OrderFeeRecord{{
		AccountID: native, TradeDate: day, GatewayOrderID: "partial", FeeRecordID: "fee-partial",
		FeeSource: "broker", RecordScope: "order", AssociationComplete: true, FeeComplete: true, FeeAsOf: start.Add(time.Second),
	}})
	const run = "post_close_capture-fixture"
	must(repo.UpsertAssetSnapshotForDate(ctx, trading.Asset{AccountID: account, UpdatedAt: observed}, day, "broker_close", "post_close_capture", map[string]any{"run_id": run, "source": "post_close_capture", "broker_asset": map[string]any{"updated_at": observed}}, start.Add(3*time.Second)))
	if rows := get("&status=cancelled"); rows.Count != 0 {
		t.Fatal("no capture yet", rows)
	}
	report := map[string]any{
		"dry_run": false, "skip_refresh": false, "trading_day": map[string]bool{"is_trading_day": true},
		"broker_close_snapshot": map[string]any{"result": map[string]any{
			"run_id": run, "completed_at": start.Add(4 * time.Second), "snapshot_type": "broker_close", "trade_date": day,
			"accounts": []any{map[string]any{"account_id": account, "asset_snapshot_written": true}},
		}},
		"accounts": []any{map[string]any{"account_id": account, "refresh_freshness": map[string]any{
			"ok": true, "asset_fresh": true, "refresh_started_at": start, "query_terminals": terms,
		}}},
	}
	_, err = repo.UpsertJobRun(ctx, ledger.JobRun{JobName: "post_close_capture", RunID: run, TargetTradeDate: day, Status: "succeeded", StartedAt: start, FinishedAt: start.Add(5 * time.Second), Report: report})
	must(err)
	review := func() *ledger.CloseCoverage {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/reconciliations/review-report?trade_date="+day, nil))
		var reply struct {
			Data api.DailyReviewReport `json:"data"`
		}
		must(json.Unmarshal(rec.Body.Bytes(), &reply))
		if rec.Code != 200 || len(reply.Data.Accounts) != 1 || reply.Data.Accounts[0].AccountID != account {
			t.Fatalf("daily review: %d %s", rec.Code, rec.Body.String())
		}
		return reply.Data.Accounts[0].CloseCoverage
	}
	if c := review(); c == nil || c.CaptureRunID != run || c.FillCount != 1 || c.FilledOrderCount != 1 ||
		c.Cash.LaterFills != 0 || c.FillReply == nil || c.FillReply.LedgerOnly != 0 || c.FillReply.ReplyOnly != 0 ||
		c.Fees == nil || c.Fees.OrdersWithoutCompleteFee != 0 || c.TimingOrFeeOrders != 0 || len(c.OrderSamples) != 0 {
		t.Fatalf("initial coverage: %+v", c)
	}
	rows := get("")
	if rows.Count != 4 {
		t.Fatalf("expected 4 orders: %+v", rows)
	}
	for _, o := range rows.Orders {
		if o.DayEnd == nil {
			t.Fatalf("no decision: %+v", o)
		}
		switch o.GatewayOrderID {
		case "partial", "zero":
			if !o.IsTerminal || o.Status != "cancelled" || o.GatewayStatus != "working" || o.DayEnd.Reason != "day_end_expired" || o.LeavesQty != 0 || o.DayEnd.RawLeavesQty != o.CancelledQty || o.CumFilledQty+o.CancelledQty != 1000 {
				t.Fatalf("unresolved: %+v %+v", o, o.DayEnd)
			}
			if o.GatewayOrderID == "partial" && o.CumFilledQty != 300 {
				t.Fatal(o)
			}
		default:
			if o.IsTerminal || o.DayEnd.Reason != "pending_review" {
				t.Fatal(o)
			}
		}
	}
	page := get("&status=cancelled&limit=1")
	if page.Count != 1 || page.NextCursor == "" {
		t.Fatal(page)
	}
	next := get("&status=cancelled&limit=1&cursor=" + page.NextCursor)
	if next.Count != 1 || next.NextCursor != "" || page.Orders[0].GatewayOrderID == next.Orders[0].GatewayOrderID {
		t.Fatal(next)
	}
	if r := get("&status=working"); r.Count != 2 {
		t.Fatal(r)
	}
	_, err = s.CancelOrder(ctx, trading.CancelOrderRequest{AccountID: account, GatewayOrderID: "partial", CancelID: "never", IdempotencyKey: "never"}, orderflow.CancelOptions{})
	if !errors.Is(err, orderflow.ErrOrderTerminalNotCancelable) {
		t.Fatal(err)
	}
	original, err := repo.GetOrder(ctx, account, "partial")
	must(err)
	if original.Status != "partially_filled" || original.LeavesQty != 700 || original.IsTerminal || original.DayEnd != nil {
		t.Fatal("broker order was modified", original)
	}
	fill.FillID = "late"
	fill.MatchTimestamp = fill.MatchedAt.UnixMilli()
	must(repo.InsertFill(ctx, fill, ledger.StreamRef{Key: prefix + ":event", ID: "12-0"}, ledger.SourceRef{}))
	if r := get("&gateway_order_id=partial"); r.Count != 1 || r.Orders[0].DayEnd.Reason != "pending_review" {
		t.Fatal("late fill must invalidate decision", r)
	}
	// Fourteen fills of one order, including one before the snapshot write.
	// The earlier unreported fill above must also be visible by identity.
	for i := 0; i < 14; i++ {
		fill.GatewayOrderID = "missing"
		fill.FillID = fmt.Sprintf("post-%d", i)
		fill.MatchedAt = start.Add(time.Duration(i+2) * time.Second)
		fill.MatchTimestamp = fill.MatchedAt.UnixMilli()
		fill.Qty = 1
		must(repo.InsertFill(ctx, fill, ledger.StreamRef{Key: prefix + ":event", ID: fmt.Sprintf("13-%d", i)}, ledger.SourceRef{}))
	}
	must(repo.UpsertOrderFeeRecord(ctx, ledger.OrderFeeRecord{AccountID: account, TradeDate: day,
		GatewayOrderID: "missing", FeeRecordID: "newer", FeeSource: "broker", RecordScope: "order", AssociationComplete: true,
		FeeComplete: true, FeeAsOf: start.Add(time.Minute)}))
	if c := review(); c == nil || c.Cash.LaterFills != 14 || c.Cash.LaterOrders != 1 ||
		c.FillReply == nil || c.FillReply.LaterFills != 14 || c.FillReply.LedgerOnly != 15 || c.FillReply.ReplyOnly != 0 ||
		c.Fees == nil || c.Fees.LaterFills != 14 || c.Fees.OrdersWithoutCompleteFee != 1 ||
		c.TimingOrFeeOrders != 1 || len(c.OrderSamples) != 1 || c.OrderSamples[0].CheckCode != "ffa63583dfa6" ||
		c.OrderSamples[0].AfterCash != 14 || c.OrderSamples[0].AfterFees != 14 || c.OrderSamples[0].AfterFillReply != 14 ||
		c.OrderSamples[0].FeeGap != "no_complete_fee" {
		t.Fatalf("late fills: %+v", c)
	}
	// In the absence of a match timestamp the projection time alone
	// cannot distinguish an execution from a delayed notification.
	_, err = db.ExecContext(ctx, `UPDATE fills SET match_timestamp=NULL WHERE fill_id='post-0'`)
	must(err)
	if c := review(); c == nil || c.Cash.LaterFills != 13 || c.UnverifiedRows != 1 || c.FillReply == nil || c.FillReply.LedgerOnly != 15 {
		t.Fatalf("fallback clock accepted as execution: %+v", c)
	}
	must(repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{
		StreamRef: ledger.StreamRef{Key: prefix + ":event", ID: "13-0"}, Direction: "out", Role: "event", MessageType: "event",
		AccountID: account, ReceivedAt: start.Add(time.Minute), Body: map[string]any{"payload": map[string]any{
			"fill_id": "post-0", "gateway_order_id": "missing", "matched_at": start.Add(2 * time.Second),
		}},
	}))
	if c := review(); c == nil || c.Cash.LaterFills != 14 || c.UnverifiedRows != 0 {
		t.Fatalf("missing event time: %+v", c)
	}
	// A completed page can include ETF purchase rows that are not ordinary fills.
	_, err = db.ExecContext(ctx, `UPDATE raw_stream_messages SET
		body=jsonb_set(body,'{payload,items}',body#>'{payload,items}' || $1::jsonb),
		body_text=jsonb_set(body,'{payload,items}',body#>'{payload,items}' || $1::jsonb)::text
		WHERE direction='out' AND action='fill.list.query'`,
		`[{"gateway_order_id":"etf","fill_id":"fill1","business_type":"E","trade_side":"P","symbol":""}]`)
	must(err)
	want := ledger.ReplyOnlyOrder{CheckCode: ledger.OrderCheckCode("etf"), Rows: 1, MissingSymbol: 1, ETFPurchases: 1}
	if c := review(); c == nil || c.FillReply == nil || c.FillReply.ReplyOnly != 1 || c.FillReply.ReplyOnlyOrders != 1 ||
		c.FillReply.LedgerOnly != 15 || len(c.FillReply.ReplyOnlySamples) != 1 || c.FillReply.ReplyOnlySamples[0] != want ||
		c.FillCount != 16 || c.Cash.LaterFills != 14 {
		t.Fatalf("query-only ETF row must not change ledger totals: %+v", c)
	}
	// A filtered fill request cannot prove the absence of other fills.
	_, err = db.ExecContext(ctx, `UPDATE raw_stream_messages SET body=jsonb_set(body,'{payload,symbol}','"600000"') WHERE direction='in' AND action='fill.list.query'`)
	must(err)
	if r := get("&gateway_order_id=zero"); r.Count != 1 || r.Orders[0].DayEnd.Reason != "pending_review" {
		t.Fatal("filtered query treated as complete", r)
	}
	if c := review(); c == nil || c.FillReply != nil || c.Cash.LaterFills != 14 || c.Fees == nil {
		t.Fatalf("filtered reply hid valid observations: %+v", c)
	}
	_, err = db.ExecContext(ctx, `UPDATE raw_stream_messages SET body=(body #- '{payload,symbol}') WHERE direction='in' AND action='fill.list.query'`)
	must(err)
	_, err = db.ExecContext(ctx, `UPDATE raw_stream_messages SET parse_error='bad fee page' WHERE direction='out' AND action='fee.list.query'`)
	must(err)
	if c := review(); c == nil || c.Fees != nil || c.FillReply == nil || c.Cash.LaterFills != 14 ||
		len(c.OrderSamples) != 1 || c.OrderSamples[0].FeeGap != "" || c.OrderSamples[0].AfterFees != 0 {
		t.Fatalf("fee page error: %+v", c)
	}
	_, err = db.ExecContext(ctx, `UPDATE asset_snapshots SET raw_payload=jsonb_set(raw_payload,'{broker_asset,updated_at}',to_jsonb($1::text)) WHERE snapshot_type='broker_close'`, start.Add(-3*time.Second).Format(time.RFC3339Nano))
	must(err)
	if r := get("&gateway_order_id=zero"); r.Count != 1 || r.Orders[0].DayEnd.Reason != "pending_review" {
		t.Fatal("unverified native alias used", r)
	}
	if c := review(); c != nil {
		t.Fatalf("unverified cash timestamp: %+v", c)
	}
}
