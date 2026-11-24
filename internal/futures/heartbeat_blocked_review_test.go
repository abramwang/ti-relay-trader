package futures

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

type blockedReviewCase struct {
	Storage    string
	Synthetic  bool              `json:"synthetic_only"`
	RealSDK    bool              `json:"real_sdk_calls"`
	RealRedis  bool              `json:"real_redis"`
	Heartbeats []json.RawMessage `json:"heartbeats"`
	Published  []struct {
		Body      string
		BodyBytes int `json:"body_bytes"`
		SHA256    string
		Stream    string
		EntryID   string `json:"stream_id"`
	} `json:"published_blocked_heartbeats"`
}

func blockedReviewRoute() QueryRoute {
	return QueryRoute{"test", "ctp_4900", "ctp-dongwu-assessment-pm-20261117", "300052141"}
}

func blockedReviewCases(t *testing.T) []blockedReviewCase {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/fixtures/ctp_blocked_heartbeat_review_20261124.json")
	if err != nil || commandDigest(raw) != "fe973c0030366fe9725d555f529487eb1dda594a5505070f8d4c7242ecfb24f2" {
		t.Fatal("attachment changed", err)
	}
	var cases []blockedReviewCase
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) != 2 {
		t.Fatal("invalid OC review", err)
	}
	for i, c := range cases {
		if c.Storage != []string{"json", "sqlite"}[i] || !c.Synthetic || c.RealSDK || c.RealRedis || len(c.Heartbeats) != 4 || len(c.Published) != 3 {
			t.Fatal("not the delivered offline cases")
		}
	}
	return cases
}

func TestBlockedReviewOriginalBodies(t *testing.T) {
	for _, c := range blockedReviewCases(t) {
		t.Run(c.Storage, func(t *testing.T) {
			for _, raw := range c.Heartbeats {
				if _, err := DecodeHeartbeat(raw, blockedReviewRoute()); err != nil {
					t.Fatal("OC encoded heartbeat rejected", err)
				}
			}
			var previous string
			for i, p := range c.Published {
				var compact bytes.Buffer
				if json.Compact(&compact, c.Heartbeats[i+1]) != nil || compact.String() != p.Body ||
					len(p.Body) != p.BodyBytes || p.BodyBytes != 1515 || commandDigest([]byte(p.Body)) != p.SHA256 ||
					p.Stream != "relay:test:v1:ctp_4900:ctp-dongwu-assessment-pm-20261117:hb" {
					t.Fatal("body, length, digest or physical stream mismatch")
				}
				if i > 0 {
					if cmp, err := compareStreamID(p.EntryID, previous); err != nil || cmp <= 0 {
						t.Fatal("invalid publication sequence")
					}
				}
				previous = p.EntryID
				h, err := DecodeHeartbeat([]byte(p.Body), blockedReviewRoute())
				if err != nil || !bytes.Equal(h.Raw, []byte(p.Body)) {
					t.Fatal("original publication rejected or rewritten", err)
				}
				if _, ready := h.queryCollection(); ready || h.AcceptingTradeCommands || h.AcceptingCancelCommands || h.Assessment.callbacksAllowAssessment() {
					t.Fatal("diagnostic became execution authority")
				}
				f, req := inspectFixture(t, blockedReviewRoute(), []byte(p.Body))
				out, err := InspectTestHeartbeats(inspectContext(t), f, req)
				if err != nil || len(out.Records) != 1 || out.BusinessAuthorized {
					t.Fatal(out, err)
				}
				a := out.Records[0].Advertised
				if a == nil || a.RuntimeBlockedReason != "journal_callback_conflict" || a.ResourceUsage != nil ||
					a.PendingCallbacks != nil || a.DeferredCallbacks != nil || a.BlockingCallbacks != nil || a.CallbackReconciliationComplete != nil ||
					a.NativeOrderSnapshotReady != nil || a.OrderProjectionReady != nil || a.QueryCollectionReady == nil || *a.QueryCollectionReady {
					t.Fatal("unreadable facts invented", a)
				}
			}
		})
	}
}

func TestBlockedReviewRejectsContradictions(t *testing.T) {
	base := []byte(blockedReviewCases(t)[0].Published[0].Body)
	for name, mutate := range map[string]func(map[string]any){
		"ready_broker": func(m map[string]any) { m["broker_ready"], m["payload"].(map[string]any)["broker_ready"] = true, true },
		"ready_settlement": func(m map[string]any) {
			m["settlement_confirmed"], m["payload"].(map[string]any)["settlement_confirmed"] = true, true
		},
		"ready_snapshot": func(m map[string]any) {
			m["order_snapshot_ready"], m["payload"].(map[string]any)["order_snapshot_ready"] = true, true
		},
		"state_up":        func(m map[string]any) { m["state"], m["payload"].(map[string]any)["state"] = "UP", "UP" },
		"wrong_account":   func(m map[string]any) { m["routing"].(map[string]any)["account_id"] = "990000000099" },
		"recovery_clear":  func(m map[string]any) { m["adapter_context"].(map[string]any)["transport_recovery_clear"] = true },
		"generation_zero": func(m map[string]any) { m["adapter_context"].(map[string]any)["connection_generation"] = 0 },
		"mirror_mismatch": func(m map[string]any) { m["counter_session_id"] = "different-session" },
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeHeartbeat(editBody(t, base, mutate), blockedReviewRoute()); err == nil {
				t.Fatal("contradictory diagnostic accepted")
			}
		})
	}
	for _, key := range []string{"resource_usage", "pending_callback_count", "trade_response_pending", "asset_scope_verified", "runtime_blocked_reason", "authorization_owner"} {
		raw := editBody(t, base, func(m map[string]any) {
			m["adapter_context"].(map[string]any)["admission_evidence"].(map[string]any)[key] = nil
		})
		if _, err := DecodeHeartbeat(raw, blockedReviewRoute()); err == nil {
			t.Fatal("partial or null evidence accepted", key)
		}
	}
	for _, key := range []string{"accepting_query_commands", "accepting_trade_commands", "accepting_cancel_commands"} {
		raw := editBody(t, base, func(m map[string]any) {
			m[key], m["payload"].(map[string]any)[key] = true, true
			adapter := m["adapter_context"].(map[string]any)
			reason := map[string]string{"accepting_query_commands": "query", "accepting_trade_commands": "submit", "accepting_cancel_commands": "cancel"}[key]
			adapter["operation_reasons"].(map[string]any)[reason] = "ready"
			if reason == "query" {
				adapter["admission_evidence"].(map[string]any)["query_execution"] = map[string]any{"ready": true, "reason": "ready"}
			}
		})
		if _, err := DecodeHeartbeat(raw, blockedReviewRoute()); err == nil {
			t.Fatal("fault allowed capability", key)
		}
	}
}
