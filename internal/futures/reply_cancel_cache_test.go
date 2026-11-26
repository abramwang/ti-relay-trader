package futures

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

func cancelCacheMissFixture(t *testing.T) (CommandRegistration, TestQueryTarget, []byte) {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/fixtures/oc_ctp_cancel_cache_miss_20261126.json")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != "5d5cbb6c51f3e96e8c672c3ac1b91a2eec7fc57f40afc052d4984ae1303ed5e7" {
		t.Fatal("OC synthetic reply original bytes changed")
	}
	scope := CommandScope{Route: QueryRoute{Env: "test", BrokerID: "ctp_fixture", GatewayID: "fixture-gw", AccountID: "990000000001"}, NativeBrokerID: "9999", UserID: "990000000001", InvestorID: "990000000001"}
	// The reply is OC's offline output; this matching registration is synthetic.
	command, err := json.Marshal(map[string]any{
		"protocol": "relay.stream.v1", "message_type": "command", "action": "order.cancel",
		"message_id": "cancel-cache-miss", "request_id": "req-cancel-cache-miss",
		"correlation_id": "fixture-correlation", "idempotency_key": "idem-cancel-cache-miss",
		"sent_at": "2026-11-26T20:08:18+08:00",
		"payload": map[string]any{"account_id": scope.Route.AccountID, "product_type": "futures", "schema_version": "ctp.f0.draft.2", "gateway_order_id": "fixture-order", "cancel_id": "fixture-cancel", "trade_date": "20261104"},
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := DecodeCommand(command, scope, "cmd.trade")
	if err != nil {
		t.Fatal(err)
	}
	target := publicationTarget()
	target.CounterSessionID = "ctpproc-894eb4cfa071bdf317b0c4df85c1cbdd"
	target.TradeDate = "20261104"
	target.ConnectionGeneration = 1
	return CommandRegistration{CommandID: 1, Scope: scope, Original: c}, target, raw
}

func TestReplyResultOCCancelCacheMiss(t *testing.T) {
	r, target, raw := cancelCacheMissFixture(t)
	for _, bodies := range [][][]byte{{raw}, {raw, raw}} {
		got := assembleReplyResult(r, target, bodies)
		if got.State != "failed" || !got.ResponseValidated || got.NativeAuditVerified || got.OrderStateChanged || got.RetrySafe || got.Snapshot != nil {
			t.Fatal(got)
		}
	}
	for name, edit := range map[string]func(map[string]any){
		"session":    func(m map[string]any) { m["payload"].(map[string]any)["counter_session_id"] = "other-session" },
		"generation": func(m map[string]any) { m["adapter_context"].(map[string]any)["connection_generation"] = 2 },
		"day":        func(m map[string]any) { m["payload"].(map[string]any)["trade_date"] = "20261105" },
		"gateway":    func(m map[string]any) { m["routing"].(map[string]any)["gateway_id"] = "other-gw" },
		"order":      func(m map[string]any) { m["payload"].(map[string]any)["gateway_order_id"] = "other-order" },
		"cancel":     func(m map[string]any) { m["payload"].(map[string]any)["cancel_id"] = "other-cancel" },
		"request":    func(m map[string]any) { m["request_id"] = "other-request" },
		"origin":     func(m map[string]any) { m["origin_message_id"] = "other-command" },
		"sdk_id":     func(m map[string]any) { m["adapter_context"].(map[string]any)["sdk_request_id"] = 3 },
		"sdk_return": func(m map[string]any) { m["adapter_context"].(map[string]any)["sdk_return_code"] = 0 },
		"sdk_calls":  func(m map[string]any) { m["adapter_context"].(map[string]any)["sdk_calls"] = 1 },
		"terminal":   func(m map[string]any) { m["status"] = "cancelled" },
	} {
		t.Run(name, func(t *testing.T) {
			got := assembleReplyResult(r, target, [][]byte{editBody(t, raw, edit)})
			if got.State != "invalid" || got.ResponseValidated || got.OrderStateChanged || got.RetrySafe || got.Snapshot != nil {
				t.Fatal(got)
			}
		})
	}
	changed := editBody(t, raw, func(m map[string]any) { m["message"] = "different evidence" })
	got := assembleReplyResult(r, target, [][]byte{raw, changed})
	if got.State != "invalid" || got.ResponseValidated || got.OrderStateChanged {
		t.Fatal(got)
	}
}
