package redisstream

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

func TestProcessLedgerEntryArchivesReplyOnly(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:reply", "1-0", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-1",
			"origin_message_id":"msg-1",
			"request_id":"req-1",
			"correlation_id":"corr-1",
			"idempotency_key":"idem-1",
			"status":"accepted",
			"action":"order.submit",
			"code":"OK",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{"gateway_order_id":"gw-1"}
		}`,
	})

	if result.Archived != 1 || result.Replies != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.raw) != 1 {
		t.Fatalf("raw writes = %d, want 1", len(writer.raw))
	}
	if writer.raw[0].Role != SuffixReply || writer.raw[0].Direction != "out" {
		t.Fatalf("raw role/direction = %s/%s", writer.raw[0].Role, writer.raw[0].Direction)
	}
	if len(writer.orders) != 0 || len(writer.fills) != 0 {
		t.Fatalf("reply should not write orders/fills")
	}
}

func TestProcessLedgerEntryWritesAssetReply(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:reply", "1-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-asset-1",
			"action":"account.asset.query",
			"result_type":"asset_page",
			"status":"completed",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"produced_at":"2026-06-13T10:00:00Z",
			"payload":{"account":{"account_id":"00030484","cash_available":900000,"cash_total":1000000,"net_asset":1200000,"market_value":200000}}
		}`,
	})

	if result.Archived != 1 || result.Replies != 1 || result.Accounts != 1 || result.Assets != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.assets) != 1 || writer.assets[0].asset.CashAvailable != 900000 {
		t.Fatalf("assets = %#v", writer.assets)
	}
}

func TestProcessLedgerEntryFailedAssetQueryPreservesPreviousSnapshot(t *testing.T) {
	for _, code := range []string{"QUERY_FAILED", "QUERY_EMPTY_RESULT", "QUERY_SUBMIT_FAILED"} {
		t.Run(code, func(t *testing.T) {
			writer := &fakeLedgerWriter{}
			body := map[string]any{
				"protocol": "relay.stream.v1", "message_type": "reply",
				"message_id": "reply-asset-before-failure", "action": "account.asset.query",
				"result_type": "asset_page", "status": "completed", "code": "OK",
				"routing":     map[string]any{"env": "prod", "broker_id": "huaxin", "gateway_id": "00030484", "account_id": "00030484"},
				"produced_at": "2026-10-19T09:01:00+08:00",
				"payload":     map[string]any{"account": map[string]any{"account_id": "00030484", "cash_available": 900000, "cash_total": 1000000, "net_asset": 1000000}},
			}
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			stream := "relay:prod:v1:huaxin:00030484:reply"
			before := ProcessLedgerEntry(context.Background(), writer, stream, "1-0", map[string]any{"body": string(encoded)})
			if before.Assets != 1 || len(writer.assets) != 1 {
				t.Fatalf("could not seed previous asset snapshot: %#v", before)
			}
			body["message_id"] = "reply-asset-failure"
			body["status"], body["code"] = "failed", code
			body["message"] = "ambiguous account scope, empty result, or SDK return=-2"
			body["payload"] = map[string]any{"account": map[string]any{"account_id": "00030484", "cash_available": 0, "cash_total": 0, "net_asset": 0}}
			encoded, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			after := ProcessLedgerEntry(context.Background(), writer, stream, "2-0", map[string]any{"body": string(encoded)})
			if after.Archived != 1 || after.Replies != 1 || after.Assets != 0 || after.Accounts != 0 || after.Orders != 0 || after.ParseErrors != 0 || after.LedgerErrors != 0 {
				t.Fatalf("failed query mutated a ledger or lost the reply: %#v", after)
			}
			if len(writer.assets) != 1 || writer.assets[0].asset.CashTotal != 1000000 || len(writer.raw) != 2 {
				t.Fatalf("failed query replaced the previous balance: assets=%#v raw=%d", writer.assets, len(writer.raw))
			}
			got, err := json.Marshal(writer.raw[1].Body)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(got), code) || !strings.Contains(string(got), "SDK return=-2") {
				t.Fatalf("failed query lost raw error evidence: %s", got)
			}
		})
	}
}

func TestProcessLedgerEntryWritesPositionReply(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:reply", "1-2", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-position-1",
			"action":"account.positions.query",
			"result_type":"position_page",
			"status":"partial",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"produced_at":"2026-06-13T10:00:01Z",
			"payload":{"items":[{"account_id":"00030484","symbol":"600000","exchange":"SH","quantity":100,"sellable_qty":80,"avg_cost":9.54,"total_cost":954,"avg_cost_source":"broker_total_position_cost","cost_complete":true,"market_value":954,"shareholder_id":"A00030484"}]}
		}`,
	})

	if result.Archived != 1 || result.Replies != 1 || result.Accounts != 1 || result.Positions != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.positions) != 1 || writer.positions[0].position.Symbol != "600000" {
		t.Fatalf("positions = %#v", writer.positions)
	}
	position := writer.positions[0].position
	if position.TotalCost != 954 || position.AvgCostSource != "broker_total_position_cost" || !position.CostComplete {
		t.Fatalf("position cost quality = %#v", position)
	}
	if position.MarketValue != 0 {
		t.Fatalf("broker TotalPosCost leaked into standardized market_value: %#v", position)
	}
}

func TestProcessLedgerEntryKeepsCurrentPositionPageAcrossClockSkew(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:reply", "1-clock-skew", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-position-clock-skew",
			"origin_message_id":"msg-positions-query-1788693488497586709-2",
			"action":"account.positions.query",
			"result_type":"position_page",
			"status":"partial",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"produced_at":"2026-09-06T11:18:08.471Z",
			"payload":{"items":[{"account_id":"00030484","symbol":"600000","exchange":"SH","quantity":100,"sellable_qty":100,"avg_cost":9.54}]}
		}`,
	})

	if result.Positions != 1 || len(writer.positions) != 1 {
		t.Fatalf("result/writes = %#v/%#v", result, writer.positions)
	}
	cutoff := time.Unix(0, 1788693488497586709).UTC()
	if !writer.positions[0].updatedAt.Equal(cutoff.Add(time.Nanosecond)) {
		t.Fatalf("updated_at = %s, want after cutoff %s", writer.positions[0].updatedAt, cutoff)
	}
}

func TestProcessLedgerEntryClearsStalePositionsOnCompletedReply(t *testing.T) {
	writer := &fakeLedgerWriter{stalePositionsDeleted: 7}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:reply", "1-20", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-position-completed-1",
			"origin_message_id":"msg-positions-query-1782090166477198918-19",
			"action":"account.positions.query",
			"result_type":"position_page",
			"status":"completed",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"produced_at":"2026-06-22T09:02:55+08:00",
			"payload":{"items":[]}
		}`,
	})

	if result.LedgerErrors != 0 || result.StalePositions != 7 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.stalePositionClears) != 1 {
		t.Fatalf("stale clears = %#v", writer.stalePositionClears)
	}
	clear := writer.stalePositionClears[0]
	if clear.accountID != "00030484" {
		t.Fatalf("account_id = %q", clear.accountID)
	}
	wantCutoff := time.Unix(0, 1782090166477198918).UTC()
	if !clear.cutoff.Equal(wantCutoff) {
		t.Fatalf("cutoff = %s, want %s", clear.cutoff, wantCutoff)
	}
}

func TestProcessLedgerEntryWritesOrderPageReply(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:reply", "1-3", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-order-page-1",
			"idempotency_key":"orders:query:00030484:req-1",
			"action":"order.list.query",
			"result_type":"order_page",
			"status":"completed",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"produced_at":"2026-06-13T10:00:02Z",
			"payload":{"items":[{
				"gateway_order_id":"gw-page-1",
				"client_order_id":"cli-page-1",
				"order_id":1680001,
				"order_stream_id":"110018100000001",
				"account_id":"00030484",
				"symbol":"600000",
				"exchange":"SH",
				"trade_side":"B",
				"business_type":"S",
				"offset_type":"C",
				"order_qty":100,
				"cum_filled_qty":100,
				"leaves_qty":0,
				"limit_price":9.54,
					"gateway_status":"filled",
					"adapter_status":"全部成交",
					"adapter_status_code":8,
					"created_at":"2026-06-13T09:30:00+08:00",
					"update_time":"2026-06-13 10:00:01"
				}]}
			}`,
	})

	if result.Archived != 1 || result.Replies != 1 || result.Accounts != 1 || result.Orders != 1 || result.Fills != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.orders) != 1 {
		t.Fatalf("orders = %#v", writer.orders)
	}
	order := writer.orders[0]
	if order.GatewayOrderID != "gw-page-1" || order.Status != trading.OrderStatusFilled || order.AdapterStatusName != "全部成交" {
		t.Fatalf("order = %#v", order)
	}
	if order.IdempotencyKey != "" {
		t.Fatalf("query request key leaked into order idempotency_key: %q", order.IdempotencyKey)
	}
	if order.LastUpdatedAt.IsZero() {
		t.Fatalf("last_updated_at was not parsed: %#v", order)
	}
	if len(writer.fills) != 1 {
		t.Fatalf("summary fills = %#v", writer.fills)
	}
	fill := writer.fills[0].fill
	if fill.FillID != "relay-summary:gw-page-1" || fill.Qty != 100 || fill.Price != 9.54 {
		t.Fatalf("summary fill = %#v", fill)
	}
	if got := fill.MatchedAt.In(timeutil.Location()).Format("15:04:05"); got != "09:30:00" {
		t.Fatalf("summary fill matched_at = %s, want order created_at", got)
	}
	if fill.AdapterContext["relay_synthesis_time_source"] != "created_at" {
		t.Fatalf("summary fill time source = %#v", fill.AdapterContext)
	}
	if fill.AdapterContext["relay_synthesized"] != true || fill.AdapterContext["relay_synthesis_source"] != "order_page" {
		t.Fatalf("summary fill context = %#v", fill.AdapterContext)
	}
	if writer.fills[0].stream.ID != "1-3:summary:gw-page-1" {
		t.Fatalf("summary fill stream = %#v", writer.fills[0].stream)
	}
}

func TestProcessLedgerEntryPreservesOrderPageBusinessStatusAndFinalAudit(t *testing.T) {
	writer := &fakeLedgerWriter{}
	pageResult := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:314000046830:reply", "1-3a", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-order-page-business-status",
			"origin_message_id":"query-orders-20046",
			"action":"order.list.query",
			"result_type":"order_page",
			"status":"partial",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"314000046830","account_id":"314000046830"},
			"produced_at":"2026-08-05T15:01:02+08:00",
			"payload":{"items":[{
				"gateway_order_id":"external-huaxin-31400004683001-12001A180002454",
				"order_id":2454,
				"order_stream_id":"12001A180002454",
				"account_id":"314000046830",
				"symbol":"600000",
				"exchange":"SH",
				"trade_side":"B",
				"business_type":"S",
				"order_qty":100,
				"cum_filled_qty":0,
				"leaves_qty":0,
				"cancelled_qty":100,
				"limit_price":9.54,
				"status":"cancelled",
				"gateway_status":"cancelled",
				"is_terminal":true,
				"status_message":"20046:市价单不能满足成交条件撤单",
				"cancel_reason":"20046:市价单不能满足成交条件撤单",
				"adapter_context":{
					"broker_status_text":"20046:市价单不能满足成交条件撤单",
					"error_text":""
				}
			}]}
		}`,
	})

	if pageResult.Archived != 1 || pageResult.Replies != 1 || pageResult.Orders != 1 || pageResult.Skipped != 0 {
		t.Fatalf("page result = %#v", pageResult)
	}
	if len(writer.orders) != 1 {
		t.Fatalf("orders = %#v", writer.orders)
	}
	order := writer.orders[0]
	if order.Status != trading.OrderStatusCancelled || order.GatewayStatus != trading.GatewayStatusCancelled || !order.IsTerminal {
		t.Fatalf("order state = %s/%s terminal=%v", order.Status, order.GatewayStatus, order.IsTerminal)
	}
	if order.RejectCode != "" || order.RejectMessage != "" {
		t.Fatalf("cancelled order was converted to rejection: %#v", order)
	}
	for key, want := range map[string]any{
		"status_message":     "20046:市价单不能满足成交条件撤单",
		"cancel_reason":      "20046:市价单不能满足成交条件撤单",
		"broker_status_text": "20046:市价单不能满足成交条件撤单",
		"error_text":         "",
	} {
		if got := order.AdapterContext[key]; got != want {
			t.Fatalf("order context[%s] = %#v, want %#v: %#v", key, got, want, order.AdapterContext)
		}
	}

	finalResult := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:314000046830:reply", "1-3b", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-order-page-final",
			"origin_message_id":"query-orders-20046",
			"action":"order.list.query",
			"result_type":"order_page",
			"status":"completed",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"314000046830","account_id":"314000046830"},
			"produced_at":"2026-08-05T15:01:03+08:00",
			"payload":{
				"items":[],
				"broker_terminal_status_ignored":true,
				"adapter_context":{
					"error_id":20046,
					"error_text":"20046:市价单不能满足成交条件撤单",
					"classification":"single_order_business_status"
				}
			},
			"chunk":{"is_last":true}
		}`,
	})

	if finalResult.Archived != 1 || finalResult.Replies != 1 || finalResult.Orders != 0 || finalResult.Skipped != 0 {
		t.Fatalf("final result = %#v", finalResult)
	}
	if len(writer.raw) != 2 || !strings.Contains(writer.raw[1].BodyText, `"broker_terminal_status_ignored":true`) {
		t.Fatalf("final audit was not archived: %#v", writer.raw)
	}
}

func TestProcessLedgerEntryScopesReusableBasketGatewayOrderID(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:501000114077:reply", "1-30", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-order-page-basket",
			"action":"order.list.query",
			"result_type":"order_page",
			"status":"partial",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"501000114077","account_id":"501000114077"},
			"produced_at":"2026-06-17T09:44:28+08:00",
			"payload":{"items":[{
				"gateway_order_id":"etfarb#159915.SZSE#094008#s",
				"order_id":121,
				"order_stream_id":"12001A180001681",
				"account_id":"50100011407701",
				"symbol":"300347",
				"exchange":"SZ",
				"trade_side":"S",
				"business_type":"S",
				"order_qty":300,
				"cum_filled_qty":300,
				"leaves_qty":0,
				"limit_price":31.49,
				"gateway_status":"filled",
				"adapter_status":"dealt",
				"created_at":"2026-06-17T09:40:39+08:00"
			},{
				"gateway_order_id":"etfarb#159915.SZSE#094008#s",
				"order_id":122,
				"order_stream_id":"12001A180001682",
				"account_id":"50100011407701",
				"symbol":"300308",
				"exchange":"SZ",
				"trade_side":"S",
				"business_type":"S",
				"order_qty":500,
				"cum_filled_qty":500,
				"leaves_qty":0,
				"limit_price":998.47,
				"gateway_status":"filled",
				"adapter_status":"dealt",
				"created_at":"2026-06-17T09:40:39+08:00"
			}]}
		}`,
	})

	if result.Archived != 1 || result.Orders != 2 || result.Fills != 2 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.orders) != 2 {
		t.Fatalf("orders = %#v", writer.orders)
	}
	first := writer.orders[0]
	second := writer.orders[1]
	if first.GatewayOrderID != "etfarb#159915.SZSE#094008#s#12001A180001681" ||
		second.GatewayOrderID != "etfarb#159915.SZSE#094008#s#12001A180001682" {
		t.Fatalf("scoped gateway ids = %q / %q", first.GatewayOrderID, second.GatewayOrderID)
	}
	if first.AdapterContext["relay_raw_gateway_order_id"] != "etfarb#159915.SZSE#094008#s" ||
		second.AdapterContext["relay_raw_account_id"] != "50100011407701" {
		t.Fatalf("adapter contexts = %#v / %#v", first.AdapterContext, second.AdapterContext)
	}
	if writer.fills[0].fill.GatewayOrderID != first.GatewayOrderID {
		t.Fatalf("summary fill gateway id = %#v", writer.fills[0].fill)
	}
}

func TestProcessLedgerEntryNormalizesRoutedOrderPageAccount(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:314000046830:reply", "1-31", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-order-page-routed-account",
			"action":"order.list.query",
			"result_type":"order_page",
			"status":"completed",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"314000046830","account_id":"314000046830"},
			"produced_at":"2026-06-15T13:00:00+08:00",
			"payload":{"items":[{
				"gateway_order_id":"external-huaxin-31400004683001-12001A180002899",
				"order_id":884,
				"order_stream_id":"12001A180002899",
				"account_id":"31400004683001",
				"symbol":"000767",
				"exchange":"SZ",
				"trade_side":"B",
				"business_type":"S",
				"order_qty":200,
				"cum_filled_qty":200,
				"leaves_qty":0,
				"limit_price":4.8,
				"gateway_status":"filled"
			}]}
		}`,
	})

	if result.Archived != 1 || result.Replies != 1 || result.Accounts != 1 || result.Orders != 1 || result.Fills != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.orders) != 1 {
		t.Fatalf("orders = %#v", writer.orders)
	}
	order := writer.orders[0]
	if order.AccountID != "314000046830" {
		t.Fatalf("order account_id = %q", order.AccountID)
	}
	if order.AdapterContext["relay_raw_account_id"] != "31400004683001" {
		t.Fatalf("order context = %#v", order.AdapterContext)
	}
	fill := writer.fills[0].fill
	if fill.AccountID != "314000046830" || fill.AdapterContext["relay_raw_account_id"] != "31400004683001" {
		t.Fatalf("summary fill = %#v", fill)
	}
}

func TestProcessLedgerEntryWritesFillPageReply(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:reply", "1-4", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-fill-page-1",
			"action":"fill.list.query",
			"result_type":"fill_page",
			"status":"partial",
			"origin_message_id":"msg-fill-query-1",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"produced_at":"2026-06-13T10:00:03Z",
			"payload":{"items":[{
				"fill_id":"fill-page-1",
				"gateway_order_id":"gw-page-1",
				"order_id":1680001,
				"order_stream_id":"110018100000001",
				"account_id":"00030484",
				"symbol":"600000",
				"exchange":"SH",
				"price":9.54,
				"qty":100,
				"trade_side":"B",
				"matched_at":"2026-06-13 10:00:02"
			},{
				"fill_id":"fill-page-2",
				"gateway_order_id":"gw-page-2",
				"order_id":1680002,
				"order_stream_id":"110018100000002",
				"account_id":"00030484",
				"symbol":"600001",
				"exchange":"SH",
				"price":10.01,
				"qty":200,
				"trade_side":"S",
				"matched_at":"2026-06-13T10:00:05+08:00"
			}]}
		}`,
	})

	if result.Archived != 1 || result.Replies != 1 || result.Accounts != 1 || result.Fills != 2 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.fills) != 2 {
		t.Fatalf("fills = %#v", writer.fills)
	}
	fill := writer.fills[0].fill
	if fill.FillID != "fill-page-1" || fill.GatewayOrderID != "gw-page-1" || fill.MatchedAt.IsZero() {
		t.Fatalf("fill = %#v", fill)
	}
	if fill.TradeDate != "2026-06-13" {
		t.Fatalf("fill trade_date = %q", fill.TradeDate)
	}
	if got := fill.MatchedAt.In(timeutil.Location()).Format(time.RFC3339); got != "2026-06-13T10:00:02+08:00" {
		t.Fatalf("fill matched_at = %s, want Asia/Shanghai local parse", got)
	}
	if writer.fills[0].stream.ID != "1-4:fill:fill-page-1" || writer.fills[0].source.OriginMessageID != "msg-fill-query-1" {
		t.Fatalf("fill source = %#v", writer.fills[0])
	}
	if writer.fills[1].stream.ID != "1-4:fill:fill-page-2" {
		t.Fatalf("second fill source = %#v", writer.fills[1])
	}
}

func TestProcessLedgerEntryWritesFeePageReply(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:314000046830:reply", "1-5", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-fee-page-1",
			"origin_message_id":"msg-fee-query-1",
			"request_id":"req-fee-query-1",
			"correlation_id":"corr-fee-query-1",
			"action":"fee.list.query",
			"result_type":"fee_page",
			"status":"completed",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"314000046830","account_id":"314000046830"},
			"produced_at":"2026-08-01T15:02:03+08:00",
			"payload":{
				"account_id":"314000046830",
				"trade_date":"2026-08-01",
				"item_count":1,
				"account_total_fee":12.34,
				"items":[{
					"fee_record_id":"broker-order-fee:110010180003456",
					"record_scope":"order",
					"account_id":"31400004683001",
					"gateway_order_id":"external-huaxin-314000046830-110010180003456",
					"order_id":888,
					"order_stream_id":"110010180003456",
					"symbol":"603738",
					"exchange":"SH",
					"trade_side":"S",
					"business_type":"S",
					"order_amount":5431,
					"turnover":5431,
					"commission":5,
					"stamp_tax":5.431,
					"transfer_fee":0.109,
					"handling_fee":1.8,
					"regulatory_fee":0,
					"settlement_fee":0,
					"other_fee":0,
					"total_fee":12.34,
					"currency":"CNY",
					"fee_complete":true,
					"fee_source":"broker_order_fund_detail",
					"fee_as_of":"2026-08-01T15:01:59+08:00",
					"settled_at":"",
					"association_complete":true,
					"adapter_context":{"broker_account_id":"31400004683001"}
				}]
			}
		}`,
	})

	if result.Archived != 1 || result.Replies != 1 || result.Accounts != 1 || result.Fees != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.fees) != 1 {
		t.Fatalf("fees = %#v", writer.fees)
	}
	fee := writer.fees[0]
	if fee.AccountID != "314000046830" || fee.FeeRecordID != "broker-order-fee:110010180003456" {
		t.Fatalf("fee identity = %#v", fee)
	}
	if fee.TotalFee != 12.34 || !fee.FeeComplete || !fee.AssociationComplete {
		t.Fatalf("fee amounts/status = %#v", fee)
	}
	if fee.FeeSource != "broker_order_fund_detail" || fee.OriginMessageID != "msg-fee-query-1" {
		t.Fatalf("fee source = %#v", fee)
	}
	if fee.AdapterContext["relay_raw_account_id"] != "31400004683001" {
		t.Fatalf("fee context = %#v", fee.AdapterContext)
	}
	if got := fee.FeeAsOf.In(timeutil.Location()).Format(time.RFC3339); got != "2026-08-01T15:01:59+08:00" {
		t.Fatalf("fee_as_of = %s", got)
	}
}

func TestProcessLedgerEntryPreservesUnavailableFillFeeMetadata(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:reply", "1-6", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-fill-fee-metadata",
			"action":"fill.list.query",
			"result_type":"fill_page",
			"status":"completed",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{"items":[{
				"fill_id":"fill-fee-metadata",
				"gateway_order_id":"gw-fee-metadata",
				"account_id":"00030484",
				"symbol":"600000",
				"exchange":"SH",
				"price":10,
				"qty":100,
				"trade_side":"B",
				"fee":0,
				"fee_complete":false,
				"fee_source":"unavailable",
				"fee_as_of":"2026-08-01T15:01:59+08:00"
			}]}
		}`,
	})

	if result.Fills != 1 || len(writer.fills) != 1 {
		t.Fatalf("result/writes = %#v/%#v", result, writer.fills)
	}
	context := writer.fills[0].fill.AdapterContext
	if context["fee_complete"] != false || context["fee_source"] != "unavailable" {
		t.Fatalf("fill fee context = %#v", context)
	}
}

func TestFeePageDistinguishesExplicitZeroFromMissingAmount(t *testing.T) {
	for _, tc := range []struct {
		name, amount string
		valid        bool
	}{
		{"explicit zero", `"total_fee":0,`, true},
		{"absent", "", false},
		{"null", `"total_fee":null,`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writer := &fakeLedgerWriter{}
			body := `{"protocol":"relay.stream.v1","message_type":"reply","message_id":"reply-fees",
				"origin_message_id":"query-fees","action":"fee.list.query","result_type":"fee_page",
				"status":"completed","routing":{"env":"test","broker_id":"huaxin","gateway_id":"acct-1","account_id":"acct-1"},
				"payload":{"trade_date":"2026-12-22","item_count":2,"account_total_fee":1,"items":[
					{"fee_record_id":"charged","gateway_order_id":"gw-1","total_fee":1,"fee_as_of":"2026-12-22T15:01:00+08:00"},
					{"fee_record_id":"other","gateway_order_id":"gw-2",` + tc.amount + `
					 "fee_complete":true,"association_complete":true,"fee_as_of":"2026-12-22T15:01:00+08:00"}]}}`
			got := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:huaxin:acct-1:reply", "1-7", map[string]any{"body": body})
			if len(writer.raw) != 1 {
				t.Fatal("fee reply not archived")
			}
			if !tc.valid {
				if got.Skipped != 1 || len(writer.fees) != 0 || !strings.Contains(strings.Join(got.SkipReasons, " "), "total_fee") {
					t.Fatalf("invalid page projected: %+v", got)
				}
				return
			}
			if len(writer.fees) != 2 || writer.fees[1].TotalFee != 0 || !writer.fees[1].FeeComplete || writer.fees[1].OriginMessageID != "query-fees" {
				t.Fatalf("explicit zero not preserved: %+v", got)
			}
		})
	}
}

func TestProcessLedgerEntryRejectsInconsistentFeePageTotal(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:acct-1:reply", "1-7", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-fee-page-bad-total",
			"action":"fee.list.query",
			"result_type":"fee_page",
			"status":"completed",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"acct-1","account_id":"acct-1"},
			"payload":{"item_count":1,"account_total_fee":9,"items":[{
				"fee_record_id":"fee-1",
				"record_scope":"order",
				"account_id":"acct-1",
				"trade_date":"2026-08-01",
				"gateway_order_id":"gw-1",
				"total_fee":5,
				"fee_complete":true,
				"fee_source":"broker_order_fund_detail",
				"fee_as_of":"2026-08-01T15:01:59+08:00",
				"association_complete":true
			}]}
		}`,
	})

	if result.Skipped != 1 || result.Fees != 0 || len(writer.fees) != 0 {
		t.Fatalf("result/writes = %#v/%#v", result, writer.fees)
	}
	if len(result.SkipReasons) != 1 || !strings.Contains(result.SkipReasons[0], "account_total_fee") {
		t.Fatalf("skip reasons = %#v", result.SkipReasons)
	}
}

func TestProcessLedgerEntryRejectsDuplicateFeeRecordIDs(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:acct-1:reply", "1-8", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-fee-page-duplicate",
			"action":"fee.list.query",
			"result_type":"fee_page",
			"status":"completed",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"acct-1","account_id":"acct-1"},
			"payload":{"item_count":2,"account_total_fee":10,"items":[{
				"fee_record_id":"fee-duplicate",
				"record_scope":"order",
				"account_id":"acct-1",
				"trade_date":"2026-08-01",
				"gateway_order_id":"gw-1",
				"total_fee":5,
				"fee_complete":true,
				"fee_source":"broker_order_fund_detail",
				"fee_as_of":"2026-08-01T15:01:59+08:00",
				"association_complete":true
			},{
				"fee_record_id":"fee-duplicate",
				"record_scope":"order",
				"account_id":"acct-1",
				"trade_date":"2026-08-01",
				"gateway_order_id":"gw-1",
				"total_fee":5,
				"fee_complete":true,
				"fee_source":"broker_order_fund_detail",
				"fee_as_of":"2026-08-01T15:01:59+08:00",
				"association_complete":true
			}]}
		}`,
	})

	if result.Skipped != 1 || result.Fees != 0 || len(writer.fees) != 0 {
		t.Fatalf("result/writes = %#v/%#v", result, writer.fees)
	}
	if len(result.SkipReasons) != 1 || !strings.Contains(result.SkipReasons[0], "duplicate fee_record_id") {
		t.Fatalf("skip reasons = %#v", result.SkipReasons)
	}
}

func TestProcessLedgerEntryNormalizesRoutedFillPageAccount(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:314000046830:reply", "1-41", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-fill-page-routed-account",
			"action":"fill.list.query",
			"result_type":"fill_page",
			"status":"completed",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"314000046830","account_id":"314000046830"},
			"produced_at":"2026-06-15T13:00:01+08:00",
			"payload":{"items":[{
				"fill_id":"fill-page-routed-1",
				"gateway_order_id":"external-huaxin-31400004683001-12001A180002899",
				"order_id":884,
				"order_stream_id":"12001A180002899",
				"account_id":"31400004683001",
				"symbol":"000767",
				"exchange":"SZ",
				"price":4.8,
				"qty":200,
				"trade_side":"B",
				"matched_at":"2026-06-15 13:00:01"
			}]}
		}`,
	})

	if result.Archived != 1 || result.Replies != 1 || result.Accounts != 1 || result.Fills != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.fills) != 1 {
		t.Fatalf("fills = %#v", writer.fills)
	}
	fill := writer.fills[0].fill
	if fill.AccountID != "314000046830" {
		t.Fatalf("fill account_id = %q", fill.AccountID)
	}
	if fill.AdapterContext["relay_raw_account_id"] != "31400004683001" {
		t.Fatalf("fill context = %#v", fill.AdapterContext)
	}
}

func TestProcessLedgerEntryWritesOrderEvent(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:event", "2-0", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-1",
			"event_type":"order.event",
			"origin_message_id":"msg-1",
			"request_id":"req-1",
			"correlation_id":"corr-1",
			"idempotency_key":"submit-idem-1",
			"gateway_order_id":"gw-1",
			"produced_at":"2026-06-13T10:00:00.123Z",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{
				"gateway_order_id":"gw-1",
				"counter_session_id":"session-20260613-a",
				"account_id":"00030484",
				"symbol":"600000",
				"exchange":"SH",
				"trade_side":"B",
				"business_type":"S",
				"offset_type":"C",
				"order_qty":100,
				"cum_filled_qty":0,
				"leaves_qty":100,
				"limit_price":9.54,
				"gateway_status":"working",
				"is_terminal":false
			},
			"adapter_context":{"order_status_code":2,"order_status_name":"queued"}
		}`,
	})

	if result.Archived != 1 || result.Accounts != 1 || result.Orders != 1 || result.OrderEvents != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.accounts) != 1 || writer.accounts[0].BrokerID != "huaxin" {
		t.Fatalf("accounts = %#v", writer.accounts)
	}
	if len(writer.orders) != 1 {
		t.Fatalf("orders = %#v", writer.orders)
	}
	order := writer.orders[0]
	if order.Status != trading.OrderStatusWorking || order.GatewayStatus != trading.GatewayStatusWorking {
		t.Fatalf("order status = %s/%s", order.Status, order.GatewayStatus)
	}
	if order.AdapterStatusCode != 2 || order.AdapterStatusName != "queued" {
		t.Fatalf("adapter status = %d/%s", order.AdapterStatusCode, order.AdapterStatusName)
	}
	if order.IdempotencyKey != "submit-idem-1" {
		t.Fatalf("order idempotency_key = %q", order.IdempotencyKey)
	}
	if order.CounterSessionID != "session-20260613-a" || order.AdapterContext["counter_session_id"] != "session-20260613-a" {
		t.Fatalf("order counter session = %#v", order)
	}
	wantUpdatedAt := time.Date(2026, 6, 13, 10, 0, 0, 123000000, time.UTC)
	if !order.LastUpdatedAt.Equal(wantUpdatedAt) {
		t.Fatalf("last_updated_at = %s, want %s", order.LastUpdatedAt, wantUpdatedAt)
	}
	if len(writer.orderEvents) != 1 || writer.orderEvents[0].stream.ID != "2-0" {
		t.Fatalf("order events = %#v", writer.orderEvents)
	}
}

func TestHuaxinWithdrawalProjection(t *testing.T) {
	const row = `{"gateway_order_id":"gw","account_id":"fixture","symbol":"000006","exchange":"SZ","trade_side":"B","business_type":"S","order_qty":100,"cum_filled_qty":0,"leaves_qty":0,"limit_price":5,"gateway_status":"cancelled","is_terminal":true,"withdrawn_qty":100}`
	const header = `{"protocol":"relay.stream.v1","message_id":"sample","produced_at":"2026-12-24T07:30:28Z","routing":{"env":"prod","broker_id":"huaxin","gateway_id":"fixture","account_id":"fixture"},`
	for stream, body := range map[string]string{
		"event": header + `"message_type":"event","event_type":"order.event","payload":` + row + `}`,
		"reply": header + `"message_type":"reply","action":"order.list.query","result_type":"order_page","status":"completed","payload":{"items":[` + row + `]}}`,
	} {
		writer := &fakeLedgerWriter{}
		result := ProcessLedgerEntry(t.Context(), writer, "relay:prod:v1:huaxin:fixture:"+stream, "1-0", map[string]any{"body": body})
		if result.LedgerErrors != 0 || len(writer.orders) != 1 || writer.orders[0].CancelledQty != 100 ||
			writer.orders[0].CumFilledQty != 0 || !writer.orders[0].IsTerminal || len(writer.raw) != 1 || writer.raw[0].BodyText != body {
			t.Fatal(stream, result, writer.orders)
		}
	}
	var p orderPayload
	if err := json.Unmarshal([]byte(row), &p); err != nil {
		t.Fatal(err)
	}
	zero := int64(0)
	p.CancelledQty = &zero
	if _, err := p.toOrder(EntryEnvelope{Routing: Routing{BrokerID: "huaxin"}}); err == nil {
		t.Fatal("conflicting cancellation quantities")
	}
	if o, err := p.toOrder(EntryEnvelope{Routing: Routing{BrokerID: "other"}}); err != nil || o.CancelledQty != 0 {
		t.Fatal("unexpected Huaxin mapping", o, err)
	}
}

func TestProcessLedgerEntryNormalizesOCPartialFillGatewayStatus(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:314000046830:event", "2-partial-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-partial-1",
			"event_type":"order.event",
			"produced_at":"2026-09-23T01:30:01Z",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"314000046830","account_id":"314000046830"},
			"payload":{
				"gateway_order_id":"external-huaxin-31400004683001-12002A620001744",
				"account_id":"314000046830",
				"symbol":"600000",
				"exchange":"SH",
				"trade_side":"S",
				"business_type":"S",
				"order_qty":600,
				"cum_filled_qty":400,
				"leaves_qty":200,
				"limit_price":9.54,
				"status":"partially_filled",
				"gateway_status":"partially_filled",
				"is_terminal":false
			}
		}`,
	})

	if result.LedgerErrors != 0 || result.Orders != 1 || result.OrderEvents != 1 || result.GatewayStatusNormalized != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.orders) != 1 || len(writer.orderEvents) != 1 || len(writer.raw) != 1 {
		t.Fatalf("writes = orders %d events %d raw %d", len(writer.orders), len(writer.orderEvents), len(writer.raw))
	}
	order := writer.orders[0]
	if order.Status != trading.OrderStatusPartiallyFilled || order.GatewayStatus != trading.GatewayStatusWorking || order.IsTerminal {
		t.Fatalf("normalized state = %#v", order)
	}
	if order.CumFilledQty != 400 || order.LeavesQty != 200 {
		t.Fatalf("normalized quantities = %d/%d", order.CumFilledQty, order.LeavesQty)
	}
	if order.AdapterContext["relay_gateway_status_normalized_from"] != "partially_filled" ||
		order.AdapterContext["relay_gateway_status_normalization"] != "partial_fill_to_working" {
		t.Fatalf("normalization audit = %#v", order.AdapterContext)
	}
	if !strings.Contains(writer.raw[0].BodyText, `"gateway_status":"partially_filled"`) {
		t.Fatalf("raw payload was not preserved: %s", writer.raw[0].BodyText)
	}
}

func TestProcessLedgerEntryNormalizesOCPartialFillOrderPage(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:307000051387:reply", "2-partial-page-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-partial-page-1",
			"action":"order.list.query",
			"result_type":"order_page",
			"status":"completed",
			"produced_at":"2026-09-23T02:00:00Z",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"307000051387","account_id":"307000051387"},
			"payload":{"items":[{
				"gateway_order_id":"external-huaxin-30700005138701-12002A620000071",
				"account_id":"307000051387",
				"symbol":"000001",
				"exchange":"SZ",
				"trade_side":"B",
				"business_type":"S",
				"order_qty":175000,
				"cum_filled_qty":12500,
				"leaves_qty":162500,
				"limit_price":10.20,
				"status":"partially_filled",
				"gateway_status":"partially_filled",
				"is_terminal":false
			}]}
		}`,
	})

	if result.LedgerErrors != 0 || result.Orders != 1 || result.GatewayStatusNormalized != 1 || len(writer.orders) != 1 {
		t.Fatalf("result/writes = %#v/%#v", result, writer.orders)
	}
	order := writer.orders[0]
	if order.Status != trading.OrderStatusPartiallyFilled || order.GatewayStatus != trading.GatewayStatusWorking || order.CumFilledQty != 12500 || order.LeavesQty != 162500 {
		t.Fatalf("normalized order page = %#v", order)
	}
}

func TestProcessLedgerEntryDoesNotApplyPartialCompatibilityToInconsistentQuantities(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:314000046830:event", "2-partial-bad", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-partial-bad",
			"event_type":"order.event",
			"produced_at":"2026-09-23T01:30:02Z",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"314000046830","account_id":"314000046830"},
			"payload":{
				"gateway_order_id":"gw-partial-bad",
				"account_id":"314000046830",
				"symbol":"600000",
				"exchange":"SH",
				"trade_side":"S",
				"business_type":"S",
				"order_qty":600,
				"cum_filled_qty":400,
				"leaves_qty":199,
				"limit_price":9.54,
				"status":"partially_filled",
				"gateway_status":"partially_filled",
				"is_terminal":false
			}
		}`,
	})

	if result.GatewayStatusNormalized != 0 || len(writer.orders) != 1 {
		t.Fatalf("unexpected normalization: result=%#v orders=%#v", result, writer.orders)
	}
	if writer.orders[0].GatewayStatus != trading.GatewayStatus("partially_filled") || writer.orders[0].Status != trading.OrderStatusPartiallyFilled || writer.orders[0].IsTerminal {
		t.Fatalf("inconsistent input was silently normalized: %#v", writer.orders[0])
	}
	if _, exists := writer.orders[0].AdapterContext["relay_gateway_status_normalization"]; exists {
		t.Fatalf("compatibility audit was added to a terminal order: %#v", writer.orders[0].AdapterContext)
	}
}

func TestProcessLedgerEntryDoesNotExposeFilledUntilQuantitiesClose(t *testing.T) {
	writer := &fakeLedgerWriter{}
	incomplete := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:huaxin:00030484:event", "2-filled-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-filled-incomplete",
			"event_type":"order.event",
			"produced_at":"2026-09-16T05:20:00Z",
			"routing":{"env":"test","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{
				"gateway_order_id":"gw-filled-atomic",
				"account_id":"00030484",
				"symbol":"000001",
				"exchange":"SZ",
				"trade_side":"B",
				"business_type":"S",
				"order_qty":100,
				"cum_filled_qty":60,
				"leaves_qty":40,
				"status":"filled",
				"gateway_status":"filled",
				"is_terminal":true
			}
		}`,
	})

	if incomplete.Orders != 1 || incomplete.OrderEvents != 1 || len(writer.orderUpdates) != 1 {
		t.Fatalf("incomplete result/writes = %#v/%#v", incomplete, writer.orderUpdates)
	}
	first := writer.orderUpdates[0].Order
	if first.Status != trading.OrderStatusPartiallyFilled || first.GatewayStatus != trading.GatewayStatusWorking || first.IsTerminal {
		t.Fatalf("incomplete filled projection = %#v", first)
	}
	if first.CumFilledQty != 60 || first.LeavesQty != 40 {
		t.Fatalf("incomplete quantities = %d/%d", first.CumFilledQty, first.LeavesQty)
	}

	complete := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:huaxin:00030484:event", "2-filled-2", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-filled-complete",
			"event_type":"order.event",
			"produced_at":"2026-09-16T05:20:01Z",
			"routing":{"env":"test","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{
				"gateway_order_id":"gw-filled-atomic",
				"account_id":"00030484",
				"symbol":"000001",
				"exchange":"SZ",
				"trade_side":"B",
				"business_type":"S",
				"order_qty":100,
				"cum_filled_qty":100,
				"leaves_qty":0,
				"status":"filled",
				"gateway_status":"filled",
				"is_terminal":true
			}
		}`,
	})

	if complete.Orders != 1 || len(writer.orderUpdates) != 2 {
		t.Fatalf("complete result/writes = %#v/%#v", complete, writer.orderUpdates)
	}
	second := writer.orderUpdates[1].Order
	if second.Status != trading.OrderStatusFilled || second.GatewayStatus != trading.GatewayStatusFilled || !second.IsTerminal {
		t.Fatalf("complete filled projection = %#v", second)
	}
	if second.CumFilledQty != second.OrderQty || second.LeavesQty != 0 {
		t.Fatalf("complete quantities = qty %d cum %d leaves %d", second.OrderQty, second.CumFilledQty, second.LeavesQty)
	}
}

func TestHuaxinTestTradingDayAcrossReceipts(t *testing.T) {
	const prefix = "relay:test:v1:huaxin:demo:"
	const header = `"protocol":"relay.stream.v1","produced_at":"2026-12-20T13:00:00+08:00",
		"routing":{"env":"test","broker_id":"huaxin","gateway_id":"demo","account_id":"demo"}`
	const order = `{"account_id":"demo","gateway_order_id":"test-order","trade_date":"20460816",
		"symbol":"600000","exchange":"SH","trade_side":"B","business_type":"S","limit_price":9.45,
		"order_qty":100,"cum_filled_qty":100,"leaves_qty":0,"gateway_status":"filled","is_terminal":true}`
	for _, msg := range []struct{ role, body string }{
		{"event", `{` + header + `,"message_id":"evt","message_type":"event","event_type":"order.event","payload":` + order + `}`},
		{"reply", `{` + header + `,"message_id":"page","message_type":"reply","action":"order.list.query",
			"result_type":"order_page","status":"completed","payload":{"items":[` + order + `]}}`},
	} {
		w := &fakeLedgerWriter{}
		r := ProcessLedgerEntry(t.Context(), w, prefix+msg.role, "1-0", map[string]any{"body": msg.body})
		if r.Orders != 1 || r.Fills != 1 || w.orders[0].TradeDate != "20460816" ||
			w.orders[0].AdapterContext["relay_trade_date_normalized"] != nil || w.fills[0].fill.TradeDate != "20460816" {
			t.Fatalf("%s: counter date lost: %+v", msg.role, r)
		}
	}
	const cancel = `{` + header + `,"message_id":"cancel","message_type":"reply","action":"order.cancel",
		"status":"accepted","payload":{"account_id":"demo","gateway_order_id":"target","counter_session_id":"current","reconciliation_required":false}}`
	w := &fakeLedgerWriter{orders: []trading.Order{
		{AccountID: "demo", GatewayOrderID: "target", TradeDate: "2046-08-16", CounterSessionID: "current"},
		{AccountID: "other", GatewayOrderID: "target", TradeDate: "2026-12-18"},
	}}
	r := ProcessLedgerEntry(t.Context(), w, prefix+"reply", "2-0", map[string]any{"body": cancel})
	if r.CancelAttempts != 1 || w.cancelAttempts[0].TradeDate != "2046-08-16" || w.cancelAttempts[0].OccurredAt.Year() != 2026 || w.cancelAttempts[0].ReconciliationRequired {
		t.Fatal("wrong cancel day or receipt timestamp", r)
	}
	w.orders = append(w.orders, trading.Order{AccountID: "demo", GatewayOrderID: "target", TradeDate: "2046-08-17"})
	for _, orders := range [][]trading.Order{w.orders, nil, {{AccountID: "demo", GatewayOrderID: "target", TradeDate: "2046-08-16", CounterSessionID: "old"}}} {
		w := &fakeLedgerWriter{orders: orders}
		r := ProcessLedgerEntry(t.Context(), w, prefix+"reply", "3-0", map[string]any{"body": cancel})
		if r.Archived != 1 || r.CancelAttempts != 1 || !w.cancelAttempts[0].ReconciliationRequired ||
			w.cancelAttempts[0].RetrySafe == nil || *w.cancelAttempts[0].RetrySafe || w.cancelAttempts[0].TradeDate == "2046-08-16" {
			t.Fatal("unproven cancel attributed to an order", r)
		}
	}
}

func TestHuaxinSubmissionDayOnFillsAndRejections(t *testing.T) {
	const prefix = "relay:test:v1:huaxin:demo:"
	const header = `{"protocol":"relay.stream.v1","produced_at":"2026-12-20T14:00:00+08:00",
		"routing":{"env":"test","broker_id":"huaxin","gateway_id":"demo","account_id":"demo"},
		"origin_message_id":"original-submit","message_id":"fixture",`
	const fill = header + `"message_type":"event","event_type":"fill.event",
		"payload":{"gateway_order_id":"local","fill_id":"deal","trade_date":"20261220",
		"symbol":"600000","exchange":"SH","trade_side":"B","price":10,"qty":100}}`
	const reject = header + `"message_type":"reply","action":"order.submit","status":"rejected",
		"gateway_order_id":"local","code":"BROKER_REJECTED","payload":{}}`
	const batch = header + `"message_type":"reply","action":"order.batch.submit","status":"rejected",
		"payload":{"failed_orders":[{"gateway_order_id":"other","code":"BROKER_REJECTED"}]}}`
	w := &fakeLedgerWriter{submissionDays: map[string]string{"local": "2046-08-16", "other": "2046-08-17"}}
	for _, tc := range []struct{ role, raw string }{{"event", fill}, {"reply", reject}, {"reply", batch}} {
		r := ProcessLedgerEntry(t.Context(), w, prefix+tc.role, "1-0", map[string]any{"body": tc.raw})
		if r.Archived != 1 || r.Skipped != 0 || r.LedgerErrors != 0 {
			t.Fatal(r)
		}
	}
	if len(w.fills) != 1 || w.fills[0].fill.TradeDate != "2046-08-16" || w.fills[0].fill.MatchedAt.Year() != 2026 ||
		len(w.orderUpdates) != 2 || w.orderUpdates[0].Order.TradeDate != "2046-08-16" || w.orderUpdates[1].Order.TradeDate != "2046-08-17" {
		t.Fatal("receipt not matched to its submitted order day")
	}
	for _, raw := range []string{
		strings.Replace(fill, `"local"`, `"unknown"`, 1),
		strings.Replace(fill, `"payload":`, `"adapter_context":{"broker_trade_date":"20460818"},"payload":`, 1),
		strings.Replace(fill, `"payload":`, `"adapter_context":{"broker_trade_date":"20460230"},"payload":`, 1),
	} {
		r := ProcessLedgerEntry(t.Context(), w, prefix+"event", "2-0", map[string]any{"body": raw})
		if r.Archived != 1 || r.Skipped != 1 || r.Fills != 0 || len(w.fills) != 1 || len(r.SkipReasons) != 1 {
			t.Fatal("conflict was not isolated", r)
		}
	}
	foreign := strings.Replace(fill, "original-submit", "different-origin", 1)
	r := ProcessLedgerEntry(t.Context(), w, prefix+"event", "3-0", map[string]any{"body": foreign})
	if r.Fills != 1 || w.fills[1].fill.TradeDate != "20261220" {
		t.Fatal("borrowed another command's trading day", r)
	}
}

func TestHuaxinFillQueryBindsOnlyExactOrder(t *testing.T) {
	const prefix = "relay:test:v1:huaxin:demo:"
	const raw = `{"protocol":"relay.stream.v1","message_type":"reply","action":"fill.list.query",
		"message_id":"query-result","origin_message_id":"query","result_type":"fill_page","status":"completed",
		"routing":{"env":"test","broker_id":"huaxin","gateway_id":"demo","account_id":"demo"},
		"payload":{"items":[{"gateway_order_id":"local","order_stream_id":"stream","order_id":42,
		"fill_id":"1","trade_date":"20261224","symbol":"600000","exchange":"SH","trade_side":"B",
		"price":10,"qty":100}]}}`
	key := ledger.HuaxinFillOrderKey{Gateway: "local", Stream: "stream", OrderID: 42, Symbol: "600000", Exchange: "SH", Side: "B", ReportedDay: "2026-12-24"}
	for _, tc := range []struct{ from, to, day, want string }{
		{"", "", "2046-09-01", "2046-09-01"},
		{"stream\"", "other\"", "2046-09-01", "20261224"},
		{"42", "43", "2046-09-01", "20261224"},
		{"20261224", "20261223", "2046-09-01", "20261223"},
		{"", "", "", ""},
		{`"qty":100`, `"qty":100,"adapter_context":{"broker_trade_date":"20460902"}`, "2046-09-01", ""},
	} {
		w := &fakeLedgerWriter{fillOrderDays: map[ledger.HuaxinFillOrderKey]string{key: tc.day}}
		r := ProcessLedgerEntry(t.Context(), w, prefix+"reply", "1-0", map[string]any{"body": strings.Replace(raw, tc.from, tc.to, 1)})
		if tc.want == "" {
			if r.LedgerErrors != 1 || len(w.fills) != 0 {
				t.Fatal("conflict accepted", tc, r)
			}
		} else if len(w.fills) != 1 || w.fills[0].fill.TradeDate != tc.want {
			t.Fatal("wrong day", tc, r)
		}
	}
}

func TestHuaxinQueryTradingDayIsPerRow(t *testing.T) {
	const prefix = "relay:test:v1:huaxin:demo:"
	const raw = `{"protocol":"relay.stream.v1","message_type":"reply","action":"fill.list.query",
		"message_id":"query-result","origin_message_id":"original-submit","result_type":"fill_page","status":"completed",
		"routing":{"env":"test","broker_id":"huaxin","gateway_id":"demo","account_id":"demo"},
		"adapter_context":{"broker_trade_date":"20460819"},
		"payload":{"items":[{"gateway_order_id":"local","fill_id":"1","trade_date":"20261220",
			"symbol":"600000","exchange":"SH","trade_side":"B","price":10,"qty":100,
			"adapter_context":{"broker_trade_date":"20460816"}},
			{"gateway_order_id":"other","fill_id":"2","trade_date":"20261219",
			"symbol":"600000","exchange":"SH","trade_side":"B","price":10,"qty":100}]}}`
	w := &fakeLedgerWriter{submissionDays: map[string]string{"local": "2046-08-17"}}
	r := ProcessLedgerEntry(t.Context(), w, prefix+"reply", "1-0", map[string]any{"body": raw})
	if r.Fills != 2 || w.fills[0].fill.TradeDate != "2046-08-16" || w.fills[1].fill.TradeDate != "20261219" {
		t.Fatal("used query or envelope date instead of row date", r)
	}
}

func TestProcessLedgerEntryGuardsOrderTradeDateAgainstTimestamp(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:event", "2-date-guard", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-date-guard",
			"event_type":"order.event",
			"produced_at":"2026-09-06T12:16:59.732Z",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{
				"gateway_order_id":"gw-date-guard",
				"account_id":"00030484",
				"symbol":"600000",
				"exchange":"SH",
				"trade_side":"B",
				"business_type":"S",
				"order_qty":100,
				"leaves_qty":100,
				"limit_price":9.24,
				"trade_date":"20450624",
				"created_at":"2026-09-06T20:16:59+08:00",
				"status":"working",
				"gateway_status":"working"
			},
			"adapter_context":{"trade_date":"20450624","broker_trade_date":"20450624"}
		}`,
	})

	if result.Orders != 1 || len(writer.orders) != 1 {
		t.Fatalf("result/writes = %#v/%#v", result, writer.orders)
	}
	order := writer.orders[0]
	if order.TradeDate != "2026-09-06" {
		t.Fatalf("trade_date = %q", order.TradeDate)
	}
	if order.AdapterContext["relay_reported_trade_date"] != "20450624" || order.AdapterContext["relay_trade_date_normalized"] != true {
		t.Fatalf("trade date context = %#v", order.AdapterContext)
	}
	if order.AdapterContext["trade_date"] != "20450624" {
		t.Fatalf("raw adapter trade_date was not preserved: %#v", order.AdapterContext)
	}
}

func TestProcessLedgerEntryPreservesUnavailableOrderFeeMetadataAsReported(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:event", "2-fee", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-order-fee-metadata",
			"event_type":"order.event",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{
				"gateway_order_id":"gw-fee-metadata",
				"account_id":"00030484",
				"symbol":"600000",
				"exchange":"SH",
				"trade_side":"B",
				"business_type":"S",
				"order_qty":100,
				"limit_price":9.54,
				"status":"working",
				"gateway_status":"working",
				"fee":0,
				"fee_complete":false,
				"fee_source":"unavailable",
				"fee_as_of":"2026-08-01T15:01:59+08:00"
			}
		}`,
	})

	if result.Orders != 1 || len(writer.orders) != 1 {
		t.Fatalf("result/writes = %#v/%#v", result, writer.orders)
	}
	context := writer.orders[0].AdapterContext
	if context["reported_fee_complete"] != false || context["reported_fee_source"] != "unavailable" {
		t.Fatalf("order fee context = %#v", context)
	}
	if _, exists := context["fee_source"]; exists {
		t.Fatalf("reported metadata must not overwrite authoritative fee context: %#v", context)
	}
}

func TestProcessLedgerEntryInfersFilledOrderEventFromQuantities(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:sim:00030484:event", "2-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-filled-qty",
			"event_type":"order.event",
			"produced_at":"2026-06-13T10:00:01.456Z",
			"routing":{"env":"test","broker_id":"sim","gateway_id":"00030484","account_id":"00030484"},
			"payload":{
				"gateway_order_id":"gw-filled-qty",
				"account_id":"00030484",
				"symbol":"600000",
				"exchange":"SH",
				"trade_side":"B",
				"business_type":"S",
				"offset_type":"C",
				"order_qty":100,
				"cum_filled_qty":100,
				"leaves_qty":0,
				"limit_price":9.54,
				"status":"accepted",
				"gateway_status":"accepted",
				"adapter_status":"unAccept",
				"adapter_status_code":0,
				"is_terminal":false
			},
			"adapter_context":{"order_status_code":0,"order_status_name":"unAccept","broker_status_text":"VIP:正确"}
		}`,
	})

	if result.Archived != 1 || result.Orders != 1 || result.OrderEvents != 1 || result.Fills != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.orders) != 1 {
		t.Fatalf("orders = %#v", writer.orders)
	}
	order := writer.orders[0]
	if order.Status != trading.OrderStatusFilled || order.GatewayStatus != trading.GatewayStatusFilled || !order.IsTerminal {
		t.Fatalf("order state = %s/%s terminal=%v", order.Status, order.GatewayStatus, order.IsTerminal)
	}
	wantTerminalAt := time.Date(2026, 6, 13, 10, 0, 1, 456000000, time.UTC)
	if !order.TerminalAt.Equal(wantTerminalAt) {
		t.Fatalf("terminal_at = %s, want %s", order.TerminalAt, wantTerminalAt)
	}
	if order.AdapterStatusName != "unAccept" {
		t.Fatalf("adapter status should preserve raw broker name: %#v", order)
	}
	if order.RejectCode != "" || order.RejectMessage != "" {
		t.Fatalf("accepted order should not expose normal broker text as reject info: %s/%q", order.RejectCode, order.RejectMessage)
	}
	if _, ok := order.AdapterContext["relay_error_message"]; ok {
		t.Fatalf("accepted order should not expose relay_error_message: %#v", order.AdapterContext)
	}
	if len(writer.fills) != 1 {
		t.Fatalf("summary fills = %#v", writer.fills)
	}
	fill := writer.fills[0].fill
	if fill.FillID != "relay-summary:gw-filled-qty" || fill.Qty != 100 || fill.Price != 9.54 {
		t.Fatalf("summary fill = %#v", fill)
	}
	if fill.AdapterContext["relay_synthesized"] != true || fill.AdapterContext["relay_synthesis_source"] != "order.event" {
		t.Fatalf("summary fill context = %#v", fill.AdapterContext)
	}
}

func TestProcessLedgerEntrySynthesizesOnlyMissingFillQty(t *testing.T) {
	writer := &fakeLedgerWriter{
		fills: []recordedFill{{
			fill: trading.Fill{
				FillID:         "fill-real-1",
				AccountID:      "00030484",
				GatewayOrderID: "gw-partial-ledger",
				Symbol:         "000333",
				Exchange:       trading.ExchangeSZ,
				TradeSide:      trading.TradeSideBuy,
				Price:          83.57,
				Qty:            500,
			},
		}},
	}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:sim:00030484:event", "2-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-filled-partial-ledger",
			"event_type":"order.event",
			"routing":{"env":"test","broker_id":"sim","gateway_id":"00030484","account_id":"00030484"},
			"payload":{
				"gateway_order_id":"gw-partial-ledger",
				"account_id":"00030484",
				"symbol":"000333",
				"exchange":"SZ",
				"trade_side":"B",
				"business_type":"S",
				"offset_type":"C",
				"order_qty":1000,
				"cum_filled_qty":1000,
				"leaves_qty":0,
				"limit_price":84.89,
				"gateway_status":"filled",
				"is_terminal":true
			}
		}`,
	})

	if result.Fills != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.fills) != 2 {
		t.Fatalf("fills = %#v", writer.fills)
	}
	fill := writer.fills[1].fill
	if fill.FillID != "relay-summary:gw-partial-ledger" || fill.Qty != 500 || fill.Price != 84.89 {
		t.Fatalf("summary fill = %#v", fill)
	}
}

func TestProcessLedgerEntrySkipsSummaryFillWhenFilledQtyAlreadyCovered(t *testing.T) {
	writer := &fakeLedgerWriter{
		fills: []recordedFill{{
			fill: trading.Fill{
				FillID:         "fill-real-1",
				AccountID:      "00030484",
				GatewayOrderID: "gw-covered",
				Symbol:         "600000",
				Exchange:       trading.ExchangeSH,
				TradeSide:      trading.TradeSideBuy,
				Price:          9.54,
				Qty:            100,
			},
		}},
	}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:sim:00030484:event", "2-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-filled-covered",
			"event_type":"order.event",
			"routing":{"env":"test","broker_id":"sim","gateway_id":"00030484","account_id":"00030484"},
			"payload":{
				"gateway_order_id":"gw-covered",
				"account_id":"00030484",
				"symbol":"600000",
				"exchange":"SH",
				"trade_side":"B",
				"business_type":"S",
				"offset_type":"C",
				"order_qty":100,
				"cum_filled_qty":100,
				"leaves_qty":0,
				"limit_price":9.54,
				"gateway_status":"filled",
				"is_terminal":true
			}
		}`,
	})

	if result.Fills != 0 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.fills) != 1 {
		t.Fatalf("fills = %#v", writer.fills)
	}
}

func TestProcessLedgerEntryKeepsCounterRejectMessage(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:sim:00030484:event", "2-2", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-rejected",
			"event_type":"order.event",
			"routing":{"env":"test","broker_id":"sim","gateway_id":"00030484","account_id":"00030484"},
			"payload":{
				"gateway_order_id":"gw-rejected",
				"account_id":"00030484",
				"symbol":"600000",
				"exchange":"SH",
				"trade_side":"B",
				"business_type":"S",
				"offset_type":"C",
				"order_qty":100,
				"cum_filled_qty":0,
				"leaves_qty":0,
				"limit_price":99.99,
				"gateway_status":"rejected",
				"reject_code":"COUNTER_REJECT",
				"is_terminal":true
			},
			"adapter_context":{"error_text":"VIP:超过涨停价","broker_status_text":"废单"}
		}`,
	})

	if result.Archived != 1 || result.Orders != 1 || result.OrderEvents != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.orders) != 1 {
		t.Fatalf("orders = %#v", writer.orders)
	}
	order := writer.orders[0]
	if order.RejectCode != "COUNTER_REJECT" || order.RejectMessage != "VIP:超过涨停价" {
		t.Fatalf("reject = %s/%q", order.RejectCode, order.RejectMessage)
	}
	if order.AdapterContext["relay_error_message"] != "VIP:超过涨停价" {
		t.Fatalf("adapter context = %#v", order.AdapterContext)
	}
}

func TestProcessLedgerEntryUpdatesDraftForRejectedOrderReply(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:sim:00030484:reply", "2-3", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-rejected",
			"origin_message_id":"msg-submit-1",
			"request_id":"req-submit-1",
			"action":"order.submit",
			"status":"rejected",
			"code":"COUNTER_REJECT",
			"message":"柜台拒绝",
			"routing":{"env":"test","broker_id":"sim","gateway_id":"00030484","account_id":"00030484"},
			"payload":{"gateway_order_id":"gw-reply-rejected","message":"VIP:无效的报单类别"}
		}`,
	})

	if result.Archived != 1 || result.Replies != 1 || result.Orders != 1 || result.OrderEvents != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.orderUpdates) != 1 || len(writer.orderEvents) != 1 {
		t.Fatalf("order updates/events = %#v / %#v", writer.orderUpdates, writer.orderEvents)
	}
	event := writer.orderUpdates[0]
	if event.Status != trading.OrderStatusRejected || event.GatewayStatus != trading.GatewayStatusRejected || !event.IsTerminal {
		t.Fatalf("event = %#v", event)
	}
	if event.Order.RejectCode != "COUNTER_REJECT" || event.Order.RejectMessage != "VIP:无效的报单类别" {
		t.Fatalf("reject = %s/%q", event.Order.RejectCode, event.Order.RejectMessage)
	}
}

func TestProcessLedgerEntryDoesNotRejectOrderForBrokerNotReadyReply(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:reply", "2-30", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-broker-not-ready",
			"origin_message_id":"msg-submit-1",
			"request_id":"req-submit-1",
			"action":"order.submit",
			"status":"failed",
			"code":"BROKER_NOT_READY",
			"message":"华鑫柜台登录尚未完成",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{"gateway_order_id":"gw-broker-not-ready"}
		}`,
	})

	if result.Archived != 1 || result.Replies != 1 || result.Skipped != 1 || result.Orders != 0 || result.OrderEvents != 0 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.orderUpdates) != 0 || len(writer.orderEvents) != 0 {
		t.Fatalf("transient broker readiness should not reject order: %#v / %#v", writer.orderUpdates, writer.orderEvents)
	}
	if len(result.SkipReasons) != 1 || !strings.Contains(result.SkipReasons[0], "BROKER_NOT_READY") {
		t.Fatalf("skip reasons = %#v", result.SkipReasons)
	}
}

func TestProcessLedgerEntryDoesNotRejectOrderForRejectedCancelReply(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:sim:00030484:reply", "2-4", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-cancel-rejected",
			"origin_message_id":"msg-cancel-1",
			"request_id":"req-cancel-1",
			"action":"order.cancel",
			"status":"rejected",
			"code":"CANCEL_REJECT",
			"message":"撤单失败",
			"routing":{"env":"test","broker_id":"sim","gateway_id":"00030484","account_id":"00030484"},
			"payload":{"gateway_order_id":"gw-cancel-rejected","message":"柜台未找到可撤委托"}
		}`,
	})

	if result.Archived != 1 || result.Replies != 1 || result.Orders != 0 || result.OrderEvents != 0 ||
		result.CancelAttempts != 1 || result.CancelFailures != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.orderUpdates) != 0 || len(writer.orderEvents) != 0 {
		t.Fatalf("cancel rejection should not change order state: %#v / %#v", writer.orderUpdates, writer.orderEvents)
	}
	if len(writer.cancelAttempts) != 1 || writer.cancelAttempts[0].Status != "rejected" ||
		writer.cancelAttempts[0].GatewayOrderID != "gw-cancel-rejected" {
		t.Fatalf("cancel attempts = %#v", writer.cancelAttempts)
	}
}

func TestProcessLedgerEntryRecordsCancelRejectedEventWithoutChangingOrder(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:501000114077:event", "3-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-cancel-rejected",
			"event_type":"order.cancel.event",
			"event_name":"order.cancel.rejected",
			"action":"order.cancel",
			"origin_message_id":"msg-cancel-v12",
			"request_id":"req-cancel-v12",
			"gateway_order_id":"gw-cancel-v12",
			"produced_at":"2026-07-30T02:00:00.123Z",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"501000114077","account_id":"501000114077"},
			"payload":{
				"gateway_order_id":"gw-cancel-v12",
				"account_id":"50100011407701",
				"order_id":123,
				"order_stream_id":"12001A180000123",
				"counter_session_id":"session-20260730-a",
				"cancel_status":"rejected",
				"code":"BROKER_CANCEL_REJECTED",
				"message":"当前状态禁止此项操作",
				"order_state_changed":false,
				"retry_safe":false,
				"occurred_at":"2026-07-30T02:00:00.123Z"
			}
		}`,
	})

	if result.CancelAttempts != 1 || result.CancelFailures != 1 || len(result.CancelFailureItems) != 1 ||
		result.Orders != 0 || result.OrderEvents != 0 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.orderUpdates) != 0 || len(writer.orderEvents) != 0 || len(writer.cancelAttempts) != 1 {
		t.Fatalf("writer = %#v", writer)
	}
	attempt := writer.cancelAttempts[0]
	if attempt.AccountID != "501000114077" || attempt.Code != "BROKER_CANCEL_REJECTED" || attempt.TradeDate != "2026-07-30" ||
		attempt.RetrySafe == nil || *attempt.RetrySafe || attempt.OrderStateChanged == nil || *attempt.OrderStateChanged ||
		attempt.CounterSessionID != "session-20260730-a" {
		t.Fatalf("cancel attempt = %#v", attempt)
	}
}

func TestProcessLedgerEntryRecordsCancelAcceptedEventWithoutChangingOrder(t *testing.T) {
	writer := &fakeLedgerWriter{orders: []trading.Order{{
		AccountID: "00030484", GatewayOrderID: "gw-cancel-accepted", TradeDate: "2026-09-16",
		OrderID: 1680001, OrderStreamID: "110018000000266", CounterSessionID: "hxproc-session-a",
	}}}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:huaxin:00030484:event", "3-2", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-cancel-accepted",
			"event_type":"order.cancel.event",
			"event_name":"order.cancel.accepted",
			"action":"order.cancel",
			"origin_message_id":"msg-cancel-accepted",
			"request_id":"req-cancel-accepted",
			"gateway_order_id":"gw-cancel-accepted",
			"produced_at":"2026-09-16T05:35:27.806Z",
			"routing":{"env":"test","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{
				"gateway_order_id":"gw-cancel-accepted",
				"account_id":"00030484",
				"order_id":1680001,
				"order_stream_id":"110018000000266",
				"counter_session_id":"hxproc-session-a",
				"cancel_status":"accepted",
				"code":"OK",
				"message":"VIP:正确",
				"order_state_changed":false,
				"retry_safe":false,
				"reconciliation_required":false,
				"occurred_at":"2026-09-16T13:35:27.806+08:00"
			}
		}`,
	})

	if result.CancelAttempts != 1 || result.CancelFailures != 0 || result.Unsupported != 0 || result.Skipped != 0 ||
		len(result.SkipReasons) != 0 || result.Orders != 0 || result.OrderEvents != 0 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.orderUpdates) != 0 || len(writer.orderEvents) != 0 || len(writer.cancelAttempts) != 1 {
		t.Fatalf("writer = %#v", writer)
	}
	attempt := writer.cancelAttempts[0]
	if attempt.AttemptID != "msg-cancel-accepted" || attempt.AccountID != "00030484" || attempt.Status != "accepted" ||
		attempt.Code != "OK" || attempt.CounterSessionID != "hxproc-session-a" || attempt.ReconciliationRequired ||
		attempt.RetrySafe == nil || *attempt.RetrySafe || attempt.OrderStateChanged == nil || *attempt.OrderStateChanged {
		t.Fatalf("cancel attempt = %#v", attempt)
	}
}

func TestProcessLedgerEntryMapsBatchFailedOrdersByIndex(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:sim:00030484:reply", "4-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-batch-partial",
			"origin_message_id":"msg-batch-1",
			"action":"order.batch.submit",
			"status":"accepted",
			"routing":{"env":"test","broker_id":"sim","gateway_id":"00030484","account_id":"00030484"},
			"payload":{
				"accepted_count":1,
				"failed_count":1,
				"failed_orders":[{
					"index":1,
					"gateway_order_id":"gw-batch-2",
					"code":"ORDER_SUBMIT_REJECTED",
					"message":"exchange must be SH or SZ"
				}]
			}
		}`,
	})

	if result.Orders != 1 || result.OrderEvents != 1 || len(writer.orderUpdates) != 1 || len(writer.orderEvents) != 1 {
		t.Fatalf("result/writer = %#v / %#v", result, writer)
	}
	event := writer.orderUpdates[0]
	if event.GatewayOrderID != "gw-batch-2" || event.Order.RejectCode != trading.ErrorOrderSubmitRejected ||
		event.Order.RejectMessage != "exchange must be SH or SZ" {
		t.Fatalf("batch failure event = %#v", event)
	}
	if writer.orderEvents[0].stream.ID != "4-1#failed-1" {
		t.Fatalf("batch event stream = %#v", writer.orderEvents[0].stream)
	}
}

func TestProcessLedgerEntryDoesNotRejectOrderForUnknownCommandOutcome(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:reply", "5-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"reply-outcome-unknown",
			"origin_message_id":"msg-submit-restart",
			"action":"order.submit",
			"status":"failed",
			"code":"COMMAND_OUTCOME_UNKNOWN",
			"message":"OC restarted before the command outcome was known",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{"gateway_order_id":"gw-outcome-unknown"}
		}`,
	})

	if result.Skipped != 1 || result.Orders != 0 || result.OrderEvents != 0 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.orderUpdates) != 0 || len(writer.orderEvents) != 0 {
		t.Fatalf("unknown command outcome changed order: %#v / %#v", writer.orderUpdates, writer.orderEvents)
	}
}

func TestProcessLedgerEntryRecordsCancelTimeoutDLQ(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:dlq", "6-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"deadletter",
			"message_id":"dlq-cancel-timeout",
			"origin_message_id":"msg-cancel-timeout",
			"request_id":"req-cancel-timeout",
			"action":"order.cancel",
			"code":"CANCEL_RESPONSE_TIMEOUT",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{
				"gateway_order_id":"gw-cancel-timeout",
				"reconciliation_required":true
			}
		}`,
	})

	if result.DeadLetters != 1 || result.CancelAttempts != 1 || result.CancelFailures != 1 ||
		len(writer.cancelAttempts) != 1 || !writer.cancelAttempts[0].ReconciliationRequired ||
		writer.cancelAttempts[0].Status != "timeout" {
		t.Fatalf("timeout result/writer = %#v / %#v", result, writer.cancelAttempts)
	}
}

func TestCancelAttemptReconciliationAndRetrySafety(t *testing.T) {
	boolPtr := func(value bool) *bool { return &value }
	for _, test := range []struct {
		name          string
		messageType   string
		code          string
		flag          *bool
		wantStatus    string
		wantReconcile bool
		wantRetrySafe bool
	}{
		{"explicit rejection needs no reconciliation", "event", "BROKER_CANCEL_REJECTED", boolPtr(false), "rejected", false, true},
		{"rejection explicit reconciliation", "event", "BROKER_CANCEL_REJECTED", boolPtr(true), "rejected", true, true},
		{"legacy rejection fails closed", "event", "BROKER_CANCEL_REJECTED", nil, "rejected", true, true},
		{"unknown reply overrides unsafe flags", "reply", "COMMAND_OUTCOME_UNKNOWN", boolPtr(false), "outcome_unknown", true, false},
		{"unknown DLQ is audited", "deadletter", "COMMAND_OUTCOME_UNKNOWN", boolPtr(false), "outcome_unknown", true, false},
		{"timeout reply is audited", "reply", "CANCEL_RESPONSE_TIMEOUT", boolPtr(false), "timeout", true, false},
		{"timeout DLQ is audited", "deadletter", "CANCEL_RESPONSE_TIMEOUT", nil, "timeout", true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			payload := map[string]any{
				"gateway_order_id": "gw-cancel-fault", "cancel_status": "rejected",
				"code": test.code, "message": "controlled cancel result",
				"retry_safe": true, "order_state_changed": false,
			}
			if test.flag != nil {
				payload["reconciliation_required"] = *test.flag
			}
			body, err := json.Marshal(map[string]any{
				"protocol": "relay.stream.v1", "message_type": test.messageType,
				"message_id": "fault-result", "origin_message_id": "original-cancel",
				"request_id": "request-cancel", "action": "order.cancel", "status": "failed",
				"code": test.code, "event_type": "order.cancel.event", "event_name": "order.cancel.rejected",
				"produced_at": "2026-10-05T12:00:00Z",
				"routing":     map[string]string{"env": "test", "broker_id": "huaxin", "gateway_id": "00030484", "account_id": "00030484"},
				"payload":     payload,
			})
			if err != nil {
				t.Fatal(err)
			}
			writer := &fakeLedgerWriter{}
			role := test.messageType
			if role == "deadletter" {
				role = "dlq"
			}
			result := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:huaxin:00030484:"+role, "8-1", map[string]any{"body": string(body)})
			if result.Archived != 1 || result.CancelAttempts != 1 || result.LedgerErrors != 0 ||
				len(writer.cancelAttempts) != 1 || len(writer.orderUpdates) != 0 || len(writer.orderEvents) != 0 {
				t.Fatalf("result/writer = %#v / %#v", result, writer)
			}
			attempt := writer.cancelAttempts[0]
			if attempt.AttemptID != "original-cancel" || attempt.OriginMessageID != "original-cancel" ||
				attempt.Status != test.wantStatus || attempt.ReconciliationRequired != test.wantReconcile ||
				attempt.RetrySafe == nil || *attempt.RetrySafe != test.wantRetrySafe ||
				attempt.OrderStateChanged == nil || *attempt.OrderStateChanged {
				t.Fatalf("attempt = %#v", attempt)
			}
			var raw cancelAttemptPayload
			if err := json.Unmarshal(attempt.RawPayload.(json.RawMessage), &raw); err != nil {
				t.Fatal(err)
			}
			if raw.RetrySafe == nil || !*raw.RetrySafe {
				t.Fatal("safety normalization changed the original payload audit")
			}
		})
	}
}

func TestCancelUnknownEnvelopeCannotBeOverriddenByAcceptedPayload(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:huaxin:00030484:reply", "8-3", map[string]any{
		"body": `{"protocol":"relay.stream.v1","message_type":"reply","message_id":"unknown-cancel",
		"origin_message_id":"original-cancel","action":"order.cancel","status":"failed","code":"COMMAND_OUTCOME_UNKNOWN",
		"routing":{"env":"test","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
		"payload":{"gateway_order_id":"gw-cancel","cancel_status":"accepted","code":"OK","retry_safe":true,"reconciliation_required":false}}`,
	})
	if result.CancelAttempts != 1 || len(writer.cancelAttempts) != 1 {
		t.Fatalf("result = %#v", result)
	}
	attempt := writer.cancelAttempts[0]
	if attempt.Status != "outcome_unknown" || attempt.Code != "COMMAND_OUTCOME_UNKNOWN" || !attempt.ReconciliationRequired || attempt.RetrySafe == nil || *attempt.RetrySafe {
		t.Fatalf("attempt = %#v", attempt)
	}
}

type unchangedCancelWriter struct{ *fakeLedgerWriter }

func (writer unchangedCancelWriter) UpsertOrderCancelAttemptChanged(context.Context, ledger.OrderCancelAttempt) (bool, error) {
	return false, nil
}

func TestControlledCancelFaultPreservesAuditAndSuppressesUnchangedProjection(t *testing.T) {
	body := `{"protocol":"relay.stream.v1","message_type":"deadletter","message_id":"dlq-fault",
	"origin_message_id":"original-cancel","action":"order.cancel","code":"CANCEL_RESPONSE_TIMEOUT",
	"routing":{"env":"test","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
	"payload":{"gateway_order_id":"gw-cancel","cancel_status":"unknown","reconciliation_required":true,
	"retry_safe":false,"order_state_changed":false,"controlled_test_fault":true,"fault_plan_id":"plan-test",
	"original_body":{"message_id":"original-cancel","idempotency_key":"idem-cancel","payload":{"cancel_id":"cancel-test"}}}}`
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:huaxin:00030484:dlq", "8-4", map[string]any{"body": body})
	if result.CancelAttempts != 1 || writer.cancelAttempts[0].Status != "timeout" {
		t.Fatalf("result = %#v", result)
	}
	var raw map[string]any
	if err := json.Unmarshal(writer.cancelAttempts[0].RawPayload.(json.RawMessage), &raw); err != nil {
		t.Fatal(err)
	}
	if raw["fault_plan_id"] != "plan-test" || raw["controlled_test_fault"] != true || raw["original_body"] == nil {
		t.Fatalf("raw audit = %#v", raw)
	}
	replayWriter := unchangedCancelWriter{&fakeLedgerWriter{}}
	replay := ProcessLedgerEntry(context.Background(), replayWriter, "relay:test:v1:huaxin:00030484:dlq", "8-5", map[string]any{"body": body})
	if replay.Archived != 1 || replay.CancelAttempts != 0 || replay.CancelFailures != 0 || len(replay.CancelFailureItems) != 0 {
		t.Fatalf("unchanged projection still notified: %#v", replay)
	}
}

func TestUnknownSubmitDLQDoesNotCreateCancelAttempt(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:test:v1:huaxin:00030484:dlq", "8-2", map[string]any{
		"body": `{"protocol":"relay.stream.v1","message_type":"deadletter","message_id":"unknown-submit",
		"origin_message_id":"original-submit","action":"order.submit","code":"COMMAND_OUTCOME_UNKNOWN",
		"routing":{"env":"test","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
		"payload":{"gateway_order_id":"gw-submit"}}`,
	})
	if result.Archived != 1 || result.DeadLetters != 1 || result.CancelAttempts != 0 || len(writer.cancelAttempts) != 0 || len(writer.orderUpdates) != 0 {
		t.Fatalf("result/writer = %#v / %#v", result, writer)
	}
}

func TestProcessLedgerEntryArchivesUnknownEventWithoutLedgerFailure(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:event", "7-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-future-v2",
			"event_type":"order.future.event",
			"event_name":"order.future.changed",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{"future_field":"preserved in raw"}
		}`,
	})

	if result.Archived != 1 || result.Unsupported != 1 || result.Skipped != 1 || result.LedgerErrors != 0 ||
		len(writer.raw) != 1 {
		t.Fatalf("unknown event result/writer = %#v / %#v", result, writer.raw)
	}
}

func TestProcessLedgerEntryArchivesHeartbeatWithoutUnsupportedError(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:hb", "7-2", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"heartbeat",
			"message_id":"hb-1",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{"state":"UP","broker_ready":true}
		}`,
	})

	if result.Archived != 1 || result.Unsupported != 0 || result.Skipped != 0 || result.LedgerErrors != 0 ||
		len(writer.raw) != 1 {
		t.Fatalf("heartbeat result/writer = %#v / %#v", result, writer.raw)
	}
}

func TestProcessLedgerEntryUpdatesDraftForIncompleteOrderEvent(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:event", "3-0", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-2",
			"event_type":"order.event",
			"routing":{"account_id":"00030484"},
			"payload":{"gateway_order_id":"gw-2","account_id":"00030484","symbol":"600000"}
		}`,
	})

	if result.Archived != 1 || result.Orders != 1 || result.OrderEvents != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.raw) != 1 {
		t.Fatalf("raw writes = %d, want 1", len(writer.raw))
	}
	if len(writer.orderUpdates) != 1 || len(writer.orderEvents) != 1 {
		t.Fatalf("incomplete event should update draft and append event: updates=%#v events=%#v", writer.orderUpdates, writer.orderEvents)
	}
}

func TestProcessLedgerEntrySkipsUnidentifiableOrderEvent(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:event", "3-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"event-3",
			"event_type":"order.event",
			"payload":{"symbol":"600000"}
		}`,
	})

	if result.Archived != 1 || result.Skipped != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.orderUpdates) != 0 || len(writer.orderEvents) != 0 {
		t.Fatalf("unidentifiable event should not write order ledger")
	}
	if !strings.Contains(strings.Join(result.SkipReasons, ";"), "missing account_id") {
		t.Fatalf("skip reasons = %#v", result.SkipReasons)
	}
}

func TestProcessLedgerEntryWritesFillEvent(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:event", "4-0", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"fill-event-1",
			"event_type":"fill.event",
			"origin_message_id":"msg-1",
			"request_id":"req-1",
			"gateway_order_id":"gw-1",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"00030484","account_id":"00030484"},
			"payload":{
				"gateway_order_id":"gw-1",
				"fill_id":"fill-1",
				"order_id":1680001,
				"order_stream_id":"110018100000001",
				"account_id":"00030484",
				"symbol":"600000",
				"exchange":"SH",
				"price":9.54,
				"qty":100,
				"match_timestamp":1777103459957,
				"trade_side":"B"
			},
			"adapter_context":{"fee":1.23}
		}`,
	})

	if result.Archived != 1 || result.Accounts != 1 || result.Fills != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.fills) != 1 {
		t.Fatalf("fills = %#v", writer.fills)
	}
	fill := writer.fills[0].fill
	if fill.FillID != "fill-1" || fill.Fee != 1.23 {
		t.Fatalf("fill = %#v", fill)
	}
}

func TestProcessLedgerEntryScopesReusableBasketGatewayOrderIDForFillEvent(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:501000114077:event", "4-10", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"fill-event-basket",
			"event_type":"fill.event",
			"gateway_order_id":"etfarb#159915.SZSE#094008#s",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"501000114077","account_id":"501000114077"},
			"payload":{
				"gateway_order_id":"etfarb#159915.SZSE#094008#s",
				"fill_id":"01010000135897600000",
				"order_id":121,
				"order_stream_id":"12001A180001681",
				"account_id":"50100011407701",
				"symbol":"300347",
				"exchange":"SZ",
				"price":38.76,
				"qty":100,
				"matched_at":"2026-06-17T09:40:39+08:00",
				"trade_side":"S",
				"business_type":"S",
				"record_type":"trade_fill",
				"is_transfer":false
			}
		}`,
	})

	if result.Archived != 1 || result.Fills != 1 {
		t.Fatalf("result = %#v", result)
	}
	fill := writer.fills[0].fill
	if fill.GatewayOrderID != "etfarb#159915.SZSE#094008#s#12001A180001681" {
		t.Fatalf("fill gateway id = %q", fill.GatewayOrderID)
	}
	if fill.AdapterContext["relay_raw_gateway_order_id"] != "etfarb#159915.SZSE#094008#s" ||
		fill.AdapterContext["relay_raw_account_id"] != "50100011407701" {
		t.Fatalf("fill context = %#v", fill.AdapterContext)
	}
	if fill.TradeSide != trading.TradeSideSell ||
		fill.AdapterContext["business_type"] != "S" ||
		fill.AdapterContext["record_type"] != "trade_fill" ||
		fill.AdapterContext["is_transfer"] != false {
		t.Fatalf("fill semantics = %#v/%#v", fill.TradeSide, fill.AdapterContext)
	}
}

func TestProcessLedgerEntryWritesComponentTransferEvent(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:501000114077:event", "5-0", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"event",
			"message_id":"transfer-event-1",
			"event_type":"transfer.event",
			"gateway_order_id":"external-huaxin-50100011407701-12001A180003508",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"501000114077","account_id":"50100011407701"},
			"produced_at":"2026-07-29T10:15:00+08:00",
			"payload":{
				"gateway_order_id":"external-huaxin-50100011407701-12001A180003508",
				"fill_id":"01010000135897600000",
				"order_id":121,
				"order_stream_id":"12001A180003508",
				"account_id":"50100011407701",
				"symbol":"300001",
				"exchange":"SZ",
				"price":0,
				"qty":300,
				"trade_side":"R",
				"business_type":"E",
				"record_type":"etf_component_transfer",
				"transfer_type":"etf_redemption_component_transfer",
				"is_transfer":true,
				"component_symbol":"300001",
				"component_exchange":"SZ",
				"component_qty":300,
				"component_value":null,
				"cash_substitution":false,
				"broker_trade_side":"S",
				"broker_business_type":"S"
			}
		}`,
	})

	if result.Archived != 1 || result.Transfers != 1 || result.Fills != 0 || result.Unsupported != 0 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.transfers) != 1 {
		t.Fatalf("transfers = %#v", writer.transfers)
	}
	transfer := writer.transfers[0].transfer
	if transfer.ComponentSymbol != "300001" || transfer.ComponentQty != 300 || transfer.ComponentValue != nil {
		t.Fatalf("transfer = %#v", transfer)
	}
}

func TestSynthesizeOrderSummaryFillSkipsETFSubscriptionAndRedemption(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := LedgerProcessResult{}
	err := synthesizeOrderSummaryFill(context.Background(), writer, EntryEnvelope{
		Stream:     "relay:prod:v1:huaxin:acct:event",
		StreamID:   "5-2",
		ProducedAt: time.Date(2026, 7, 29, 13, 4, 31, 0, timeutil.Location()),
	}, trading.Order{
		AccountID:      "acct",
		GatewayOrderID: "etf-redeem",
		Symbol:         "588200",
		Exchange:       trading.ExchangeSH,
		TradeSide:      trading.TradeSideRedemption,
		BusinessType:   trading.BusinessTypeETF,
		OrderQty:       4_500_000,
		CumFilledQty:   4_500_000,
		AvgFillPrice:   1.23,
		Status:         trading.OrderStatusFilled,
		GatewayStatus:  trading.GatewayStatusFilled,
		IsTerminal:     true,
		LastUpdatedAt:  time.Date(2026, 7, 29, 13, 4, 31, 0, timeutil.Location()),
	}, "order.event", &result)
	if err != nil {
		t.Fatalf("synthesizeOrderSummaryFill() error = %v", err)
	}
	if len(writer.fills) != 0 || result.Fills != 0 {
		t.Fatalf("ETF transfer produced summary fill: %#v / %#v", writer.fills, result)
	}
}

func TestProcessLedgerEntryWritesFillPageComponentTransfers(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:501000114077:reply", "5-1", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"reply",
			"message_id":"fill-page-1",
			"action":"fill.list.query",
			"result_type":"fill_page",
			"status":"completed",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"501000114077","account_id":"50100011407701"},
			"produced_at":"2026-07-29T15:05:00+08:00",
			"payload":{
				"items":[],
				"component_transfers":[{
					"gateway_order_id":"external-huaxin-50100011407701-12001A180001681",
					"fill_id":"01010000135897600001",
					"order_id":122,
					"order_stream_id":"12001A180001681",
					"account_id":"50100011407701",
					"symbol":"300347",
					"exchange":"SZ",
					"price":0,
					"qty":100,
					"trade_side":"R",
					"business_type":"E",
					"record_type":"etf_component_transfer",
					"transfer_type":"etf_redemption_component_transfer",
					"is_transfer":true,
					"component_symbol":"300347",
					"component_exchange":"SZ",
					"component_qty":100,
					"cash_substitution":false
				}]
			}
		}`,
	})

	if result.Replies != 1 || result.Transfers != 1 || result.Fills != 0 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.transfers) != 1 || !strings.Contains(writer.transfers[0].stream.ID, ":transfer:") {
		t.Fatalf("transfers = %#v", writer.transfers)
	}
}

func TestProcessLedgerEntryTracksAdapterDataQualityDeadLetter(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:501000114077:dlq", "6-0", map[string]any{
		"body": `{
			"protocol":"relay.stream.v1",
			"message_type":"deadletter",
			"message_id":"dlq-1",
			"action":"adapter.data_quality",
			"routing":{"env":"prod","broker_id":"huaxin","gateway_id":"501000114077","account_id":"50100011407701"},
			"payload":{"reason":"fill/order context mismatch"}
		}`,
	})

	if result.Archived != 1 || result.DeadLetters != 1 || result.DataQualityDLQ != 1 || result.Unsupported != 0 {
		t.Fatalf("result = %#v", result)
	}
}

func TestProcessLedgerEntryArchivesParseError(t *testing.T) {
	writer := &fakeLedgerWriter{}
	result := ProcessLedgerEntry(context.Background(), writer, "relay:prod:v1:huaxin:00030484:event", "bad-0", map[string]any{
		"body": `{bad-json`,
	})

	if result.Archived != 1 || result.ParseErrors != 1 || result.Skipped != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(writer.raw) != 1 || writer.raw[0].ParseError == "" {
		t.Fatalf("raw parse archive = %#v", writer.raw)
	}
}

type fakeLedgerWriter struct {
	fillOrderDays         map[ledger.HuaxinFillOrderKey]string
	submissionDays        map[string]string
	accounts              []trading.Account
	orders                []trading.Order
	orderUpdates          []trading.OrderEvent
	orderEvents           []recordedOrderEvent
	cancelAttempts        []ledger.OrderCancelAttempt
	fills                 []recordedFill
	transfers             []recordedComponentTransfer
	fees                  []ledger.OrderFeeRecord
	assets                []recordedAsset
	positions             []recordedPosition
	stalePositionClears   []recordedStalePositionClear
	stalePositionsDeleted int64
	raw                   []ledger.RawStreamMessage
}

type recordedOrderEvent struct {
	event  trading.OrderEvent
	stream ledger.StreamRef
	source ledger.SourceRef
}

type recordedFill struct {
	fill   trading.Fill
	stream ledger.StreamRef
	source ledger.SourceRef
}

type recordedComponentTransfer struct {
	transfer trading.ComponentTransfer
	stream   ledger.StreamRef
	source   ledger.SourceRef
}

type recordedAsset struct {
	asset        trading.Asset
	snapshotType string
	source       string
}

type recordedPosition struct {
	position  trading.Position
	source    string
	updatedAt time.Time
}

type recordedStalePositionClear struct {
	accountID string
	cutoff    time.Time
}

func (writer *fakeLedgerWriter) UpsertAccount(_ context.Context, account trading.Account) error {
	writer.accounts = append(writer.accounts, account)
	return nil
}

func (writer *fakeLedgerWriter) UpsertOrder(_ context.Context, order trading.Order) error {
	writer.orders = append(writer.orders, order)
	return nil
}

func (writer *fakeLedgerWriter) UpsertOrderCancelAttempt(_ context.Context, attempt ledger.OrderCancelAttempt) error {
	writer.cancelAttempts = append(writer.cancelAttempts, attempt)
	return nil
}

func (writer *fakeLedgerWriter) UpdateOrderStatus(_ context.Context, event trading.OrderEvent) error {
	writer.orderUpdates = append(writer.orderUpdates, event)
	return nil
}

func (writer *fakeLedgerWriter) AppendOrderEvent(_ context.Context, event trading.OrderEvent, stream ledger.StreamRef, source ledger.SourceRef) error {
	writer.orderEvents = append(writer.orderEvents, recordedOrderEvent{event: event, stream: stream, source: source})
	return nil
}

func (writer *fakeLedgerWriter) InsertFill(_ context.Context, fill trading.Fill, stream ledger.StreamRef, source ledger.SourceRef) error {
	writer.fills = append(writer.fills, recordedFill{fill: fill, stream: stream, source: source})
	return nil
}

func (writer *fakeLedgerWriter) InsertComponentTransfer(_ context.Context, transfer trading.ComponentTransfer, stream ledger.StreamRef, source ledger.SourceRef) error {
	writer.transfers = append(writer.transfers, recordedComponentTransfer{transfer: transfer, stream: stream, source: source})
	return nil
}

func (writer *fakeLedgerWriter) UpsertOrderFeeRecord(_ context.Context, fee ledger.OrderFeeRecord) error {
	writer.fees = append(writer.fees, fee)
	return nil
}

func (writer *fakeLedgerWriter) TestFillOrderDays(_ context.Context, _ string, _ []string) (map[ledger.HuaxinFillOrderKey]string, error) {
	return writer.fillOrderDays, nil
}

func (writer *fakeLedgerWriter) TestSubmissionDays(_ context.Context, account, stream, origin string) (map[string]string, error) {
	if account == "demo" && stream == "relay:test:v1:huaxin:demo:cmd.trade" && origin == "original-submit" {
		return writer.submissionDays, nil
	}
	return nil, nil
}

func (writer *fakeLedgerWriter) ListOrders(_ context.Context, query trading.OrderQuery) ([]trading.Order, error) {
	var orders []trading.Order
	for _, order := range writer.orders {
		if order.AccountID == query.AccountID && order.GatewayOrderID == query.GatewayOrderID {
			orders = append(orders, order)
		}
	}
	return orders, nil
}

func (writer *fakeLedgerWriter) ListFills(_ context.Context, query trading.FillQuery) ([]trading.Fill, error) {
	fills := make([]trading.Fill, 0, len(writer.fills))
	for _, recorded := range writer.fills {
		fill := recorded.fill
		if query.AccountID != "" && fill.AccountID != query.AccountID {
			continue
		}
		if query.GatewayOrderID != "" && fill.GatewayOrderID != query.GatewayOrderID {
			continue
		}
		fills = append(fills, fill)
	}
	return fills, nil
}

func (writer *fakeLedgerWriter) UpsertAssetSnapshot(_ context.Context, asset trading.Asset, snapshotType string, source string, _ any, _ time.Time) error {
	writer.assets = append(writer.assets, recordedAsset{asset: asset, snapshotType: snapshotType, source: source})
	return nil
}

func (writer *fakeLedgerWriter) UpsertPosition(_ context.Context, position trading.Position, source string, _ any, updatedAt time.Time) error {
	writer.positions = append(writer.positions, recordedPosition{position: position, source: source, updatedAt: updatedAt})
	return nil
}

func (writer *fakeLedgerWriter) DeleteStalePositions(_ context.Context, accountID string, cutoff time.Time) (int64, error) {
	writer.stalePositionClears = append(writer.stalePositionClears, recordedStalePositionClear{
		accountID: accountID,
		cutoff:    cutoff,
	})
	return writer.stalePositionsDeleted, nil
}

func (writer *fakeLedgerWriter) ArchiveRawStreamMessage(_ context.Context, message ledger.RawStreamMessage) error {
	writer.raw = append(writer.raw, message)
	return nil
}
