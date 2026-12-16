package orderflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/trading"
)

type dayLedger struct {
	fakeLedger
	capture ledger.DayOrderCapture
	read    int
}

func (l *dayLedger) DayOrderEvidence(context.Context, ledger.BrokerCloseRoute, string, []string) (ledger.DayOrderCapture, error) {
	l.read++
	return l.capture, nil
}

func TestDayOrderProjection(t *testing.T) {
	start, err := time.Parse(time.RFC3339, "2025-06-12T15:01:00+08:00")
	if err != nil {
		t.Fatal(err)
	}
	raw := validDraftOrder()
	raw.TradeDate = "2025-06-12"
	raw.Status, raw.GatewayStatus, raw.AdapterStatusName = "working", "working", "queued"
	raw.CreatedAt = start.Add(-time.Hour)
	raw.LastUpdatedAt = start
	for _, tc := range []struct{ name, expected string }{
		{"unfilled", "day_end_expired"}, {"complete_empty_final", "day_end_expired"}, {"timestamp_only", "day_end_expired"},
		{"before_close", ""}, {"simulation", ""}, {"etf", ""}, {"already_terminal", ""},
		{"repo", ""}, {"listed_fund", ""}, {"post_close_order", "pending_review"},
		{"non_day", "pending_review"}, {"partial_without_quantity", "pending_review"}, {"wrong_item_count", "pending_review"},
		{"gateway_only", "day_end_expired"}, {"gateway_conflict", "pending_review"}, {"unknown_validity", "pending_review"},
		{"foreign_native", "pending_review"}, {"wrong_dealt_code", "pending_review"}, {"withdrawn", "pending_review"},
		{"wrong_route", "pending_review"}, {"wrong_request", "pending_review"}, {"wrong_session", "pending_review"},
		{"missing_final", "pending_review"}, {"wrong_day", "pending_review"}, {"missing_count", "pending_review"},
		{"duplicate_observation", "pending_review"}, {"null_items", "pending_review"}, {"execution_unknown", "pending_review"},
		{"quantity_conflict", "pending_review"}, {"partial_no_fills", "pending_review"}, {"summary_only", "pending_review"},
		{"late_order", "pending_review"}, {"same_id_next_day", "pending_review"}, {"conflicting_terminal", "pending_review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(true, true)
			cfg.Service.Environment = config.EnvironmentProduction
			o := raw
			now := start.Add(time.Hour)
			c := ledger.DayOrderCapture{
				RunID: "close-day", StartedAt: start, CapturedAt: start.Add(time.Minute),
				Orders: ledger.DayOrderPages{MessageID: "orders", RequestID: "req-orders"},
				Fills:  ledger.DayOrderPages{MessageID: "fills", RequestID: "req-fills"},
			}
			page := func(action, kind, id string, items any) map[string]any {
				return map[string]any{
					"protocol": "relay.stream.v1", "message_type": "reply", "action": action, "result_type": kind, "status": "completed",
					"message_id": "page-" + id, "origin_message_id": id, "request_id": "req-" + id, "counter_session_id": "session",
					"routing":     map[string]string{"env": "prod", "broker_id": "huaxin", "gateway_id": "gw-1", "account_id": "acct-1"},
					"produced_at": start.Add(time.Second), "chunk": map[string]bool{"is_last": true}, "payload": map[string]any{"items": items},
				}
			}
			encode := func(v any) []byte {
				b, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			var item map[string]any
			if err := json.Unmarshal(encode(raw), &item); err != nil {
				t.Fatal(err)
			}
			orders := page("order.list.query", "order_page", "orders", []any{item})
			fills := page("fill.list.query", "fill_page", "fills", []any{})
			switch tc.name {
			case "before_close":
				now = start.Add(-61 * time.Second)
			case "simulation":
				cfg.Service.Environment = config.EnvironmentTest
			case "etf":
				o.BusinessType = trading.BusinessTypeETF
			case "repo":
				o.Symbol = "204001"
			case "listed_fund":
				o.Symbol = "510300"
			case "post_close_order":
				o.CreatedAt = start
			case "non_day":
				item["time_in_force"] = "GTC"
			case "gateway_only":
				delete(item, "status")
			case "gateway_conflict":
				item["gateway_status"] = "filled"
			case "unknown_validity":
				item["time_in_force"] = nil
			case "foreign_native":
				c.NativeAccountID = o.AccountID + "01"
				item["account_id"] = o.AccountID + "02"
			case "wrong_dealt_code":
				item["adapter_status_name"], item["adapter_status_code"] = "dealt", -7
			case "withdrawn":
				item["withdrawn_qty"] = 100
			case "partial_without_quantity":
				item["status"] = "partially_filled"
			case "wrong_item_count":
				fills["payload"].(map[string]any)["item_count"] = 1
			case "already_terminal":
				o.Status, o.IsTerminal = "rejected", true
			case "wrong_route":
				fills["routing"].(map[string]string)["account_id"] = "another"
			case "wrong_request":
				orders["request_id"] = "unrelated"
			case "wrong_session":
				fills["counter_session_id"] = "next"
			case "wrong_day":
				item["trade_date"] = "20250611"
			case "timestamp_only":
				delete(item, "trade_date")
			case "missing_count":
				delete(item, "cum_filled_qty")
			case "null_items":
				fills["payload"] = map[string]any{"items": nil}
			case "execution_unknown":
				c.Blocked = map[string]bool{o.GatewayOrderID: true}
			case "quantity_conflict":
				item["leaves_qty"] = 90
			case "late_order":
				o.LastUpdatedAt = now
			case "same_id_next_day":
				o.TradeDate = "2025-06-13"
				now = now.AddDate(0, 0, 1)
			case "conflicting_terminal":
				item["is_terminal"] = true
			case "partial_no_fills", "summary_only":
				o.Status, o.CumFilledQty, o.LeavesQty = "partially_filled", 30, 70
				item["status"], item["cum_filled_qty"], item["leaves_qty"] = o.Status, 30, 70
				if tc.name == "summary_only" {
					c.Trades = map[string][]ledger.DayOrderTrade{o.GatewayOrderID: {{ID: "relay-summary:test", Qty: 30}}}
				}
			case "missing_final":
				orders["status"] = "partial"
				orders["chunk"] = map[string]bool{"is_last": false}
			case "complete_empty_final", "duplicate_observation":
				orders["status"] = "partial"
				orders["chunk"] = map[string]bool{"is_last": false}
				c.Orders.Bodies = append(c.Orders.Bodies, encode(orders))
				orders["message_id"] = "final"
				orders["status"] = "completed"
				orders["chunk"] = map[string]bool{"is_last": true}
				if tc.name == "complete_empty_final" {
					orders["payload"] = map[string]any{"items": []any{}}
				}
			}
			c.Orders.Bodies = append(c.Orders.Bodies, encode(orders))
			c.Fills.Bodies = [][]byte{encode(fills)}
			store := &dayLedger{capture: c}
			s := Service{cfg: cfg, ledger: store, clock: fixedClock{now}}
			view := []trading.Order{o}
			if err := s.applyDayEnd(t.Context(), view); err != nil {
				t.Fatal(err)
			}
			got := view[0]
			if tc.expected == "" {
				if store.read != 0 || got.DayEnd != nil || got.Status != o.Status {
					t.Fatal(got, store.read)
				}
				return
			}
			if got.DayEnd == nil || got.DayEnd.Reason != tc.expected || store.read != 1 {
				t.Fatalf("decision=%+v reads=%d", got.DayEnd, store.read)
			}
			if got.CumFilledQty != o.CumFilledQty || got.GatewayStatus != o.GatewayStatus {
				t.Fatal("counter facts changed")
			}
			if tc.expected == "pending_review" && (got.IsTerminal || got.Status != o.Status || got.LeavesQty != o.LeavesQty) {
				t.Fatalf("unverified terminal: %+v", got)
			}
		})
	}
}
