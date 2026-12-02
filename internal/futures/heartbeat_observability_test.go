package futures

import (
	"bytes"
	"encoding/json"
	"testing"
)

func observabilityHeartbeat(t *testing.T, blocked bool) []byte {
	t.Helper()
	return editBody(t, syntheticResidentHeartbeat(t, 0, blocked), func(m map[string]any) {
		a := m["adapter_context"].(map[string]any)
		a["connection_observation"] = map[string]any{
			"last_front_disconnected": map[string]any{"reason_code": 4097, "observed_at": "2026-11-18T10:00:00+08:00", "connection_generation": 1},
			"last_login_success":      map[string]any{"observed_at": "2026-11-18T09:00:00+08:00", "connection_generation": 1, "sdk_request_id": 2, "trade_date": "20261118"},
		}
		a["sdk_call_counts"] = map[string]any{"scope": "counter_session", "req_order_insert_total": 7, "req_order_action_total": 0}
	})
}

func TestHeartbeatObservabilityOptionalOriginalAndBlocked(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		raw := observabilityHeartbeat(t, blocked)
		h, err := DecodeHeartbeat(raw, responsibilityRoute())
		if err != nil || !bytes.Equal(h.Raw, raw) || h.ConnectionObservation.LastFrontDisconnected.ReasonCode != 4097 ||
			*h.SDKCallCounts.ReqOrderInsertTotal != 7 || *h.SDKCallCounts.ReqOrderActionTotal != 0 {
			t.Fatal(h, err)
		}
		base, err := DecodeHeartbeat(syntheticResidentHeartbeat(t, 0, blocked), responsibilityRoute())
		if err != nil || base.SDKCallCounts != nil || base.ConnectionObservation != nil || base.BrokerReady != h.BrokerReady || base.AcceptingTradeCommands != h.AcceptingTradeCommands {
			t.Fatal("diagnostics changed readiness or legacy compatibility", base, err)
		}
	}
	raw := editBody(t, observabilityHeartbeat(t, false), func(m map[string]any) {
		a := m["adapter_context"].(map[string]any)
		for k := range a["connection_observation"].(map[string]any) {
			a["connection_observation"].(map[string]any)[k] = nil
		}
		for _, k := range []string{"req_order_insert_total", "req_order_action_total"} {
			a["sdk_call_counts"].(map[string]any)[k] = nil
		}
	})
	h, err := DecodeHeartbeat(raw, responsibilityRoute())
	if err != nil || h.ConnectionObservation.LastFrontDisconnected != nil || h.ConnectionObservation.LastLoginSuccess != nil || h.SDKCallCounts.ReqOrderActionTotal != nil || h.SDKCallCounts.ReqOrderInsertTotal != nil {
		t.Fatal("unknown became zero or an observation", h, err)
	}
	b, _ := json.Marshal(h.SDKCallCounts)
	if !bytes.Contains(b, []byte(`"req_order_insert_total":null`)) {
		t.Fatal(string(b))
	}
}

func TestHeartbeatObservabilityRejectsInvalidShapes(t *testing.T) {
	for _, mode := range []string{"counts_null", "negative", "fraction", "string", "overflow", "scope", "missing", "disconnect_null_reason", "reason_range", "generation_zero", "request_zero", "timestamp", "day", "unknown_field"} {
		t.Run(mode, func(t *testing.T) {
			raw := editBody(t, observabilityHeartbeat(t, false), func(m map[string]any) {
				a := m["adapter_context"].(map[string]any)
				c := a["sdk_call_counts"].(map[string]any)
				o := a["connection_observation"].(map[string]any)
				d, l := o["last_front_disconnected"].(map[string]any), o["last_login_success"].(map[string]any)
				switch mode {
				case "counts_null":
					a["sdk_call_counts"] = nil
				case "negative":
					c["req_order_insert_total"] = -1
				case "fraction":
					c["req_order_insert_total"] = 1.5
				case "string":
					c["req_order_insert_total"] = "1"
				case "overflow":
					c["req_order_insert_total"] = 9007199254740992
				case "scope":
					c["scope"] = "day"
				case "missing":
					delete(c, "req_order_insert_total")
				case "disconnect_null_reason":
					d["reason_code"] = nil
				case "reason_range":
					d["reason_code"] = 2147483648
				case "generation_zero":
					d["connection_generation"] = 0
				case "request_zero":
					l["sdk_request_id"] = 0
				case "timestamp":
					d["observed_at"] = "2026-12-02 10:00:00"
				case "day":
					l["trade_date"] = "today"
				case "unknown_field":
					o["counter_session_id"] = "foreign-session"
				}
			})
			if _, err := DecodeHeartbeat(raw, responsibilityRoute()); err == nil {
				t.Fatal("invalid monitoring accepted")
			}
		})
	}
}
