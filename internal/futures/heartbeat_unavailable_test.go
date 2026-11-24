package futures

import (
	"bytes"
	"encoding/json"
	"testing"
)

// Relay fault injections, separate from OC's recorded blocked-heartbeat bodies.
func unavailableJournalHeartbeat(t *testing.T) []byte {
	t.Helper()
	return editBody(t, syntheticResidentHeartbeat(t, 0, true), func(m map[string]any) {
		a := m["adapter_context"].(map[string]any)["admission_evidence"].(map[string]any)
		for _, key := range []string{"resource_usage", "pending_callback_count", "deferred_callback_count", "blocking_callback_count", "callback_reconciliation_complete"} {
			delete(a, key)
		}
	})
}

func TestUnavailableJournalHeartbeatPreservesUnknown(t *testing.T) {
	for _, withPolicy := range []bool{true, false} {
		raw := editBody(t, unavailableJournalHeartbeat(t), func(m map[string]any) {
			a := m["adapter_context"].(map[string]any)["admission_evidence"].(map[string]any)
			if !withPolicy {
				delete(a, "callback_policy")
			} else {
				a["callback_reconciliation_complete"] = false
			}
		})
		h, err := DecodeHeartbeat(raw, responsibilityRoute())
		if err != nil {
			t.Fatal(err)
		}
		a := h.Assessment
		if !a.callbackCountsUnavailable || a.ResourceUsage != nil || a.CallbackReconciliationComplete || a.callbacksAllowAssessment() || !bytes.Equal(raw, h.Raw) {
			t.Fatal("unreadable journal became empty, reconciled or rewritten")
		}
		if _, ready := h.queryCollection(); ready || h.AcceptingTradeCommands || h.AcceptingCancelCommands {
			t.Fatal("fault diagnostics became execution capability")
		}
		target := publicationTarget()
		target.CounterSessionID, target.TradeDate = h.CounterSessionID, h.TradeDate
		scope := CommandScope{Route: responsibilityRoute(), NativeBrokerID: "4900", UserID: "300052141", InvestorID: "300052141"}
		if _, err := testQueryHeartbeatProof(StreamInput{"1-0", raw}, scope, target, h.ProducedAt); err == nil {
			t.Fatal("unreadable journal authorized a query")
		}
		f, req := inspectFixture(t, scope.Route, raw)
		out, err := InspectTestHeartbeats(inspectContext(t), f, req)
		if err != nil || len(out.Records) != 1 || out.BusinessAuthorized {
			t.Fatal(out, err)
		}
		ad := out.Records[0].Advertised
		if ad == nil || ad.StateText != "recovery_blocked" || ad.RuntimeBlockedReason != "synthetic_storage_failure" ||
			ad.PendingCallbacks != nil || ad.DeferredCallbacks != nil || ad.BlockingCallbacks != nil ||
			ad.CallbackReconciliationComplete != nil || ad.ResourceUsage != nil || ad.RecoveryClear == nil || *ad.RecoveryClear ||
			ad.QueryCollectionReady == nil || *ad.QueryCollectionReady {
			t.Fatal("inspection manufactured counts or hid the fault", ad)
		}
		encoded, err := json.Marshal(ad)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"resource_usage", "pending_callback_count", "deferred_callback_count", "blocking_callback_count", "callback_reconciliation_complete"} {
			if _, present := fields[key]; present {
				t.Fatal("unknown diagnostic serialized as a value", key)
			}
		}
	}
}

func TestUnavailableJournalHeartbeatRejectsContradictions(t *testing.T) {
	for name, mutate := range map[string]func(map[string]any){
		"reason_missing": func(a map[string]any) { delete(a, "runtime_blocked_reason") },
		"reason_empty":   func(a map[string]any) { a["runtime_blocked_reason"] = "" },
		"reason_null":    func(a map[string]any) { a["runtime_blocked_reason"] = nil },
		"counts_null":    func(a map[string]any) { a["pending_callback_count"] = nil },
		"partial_deferred": func(a map[string]any) {
			a["deferred_callback_count"] = 0
		},
		"partial_blocking": func(a map[string]any) { a["blocking_callback_count"] = 0 },
		"reconciled":       func(a map[string]any) { a["callback_reconciliation_complete"] = true },
		"reconciled_null":  func(a map[string]any) { a["callback_reconciliation_complete"] = nil },
		"policy_null":      func(a map[string]any) { a["callback_policy"] = nil },
		"policy_unknown":   func(a map[string]any) { a["callback_policy"] = "new_policy" },
		"usage_null":       func(a map[string]any) { a["resource_usage"] = nil },
	} {
		t.Run(name, func(t *testing.T) {
			raw := editBody(t, unavailableJournalHeartbeat(t), func(m map[string]any) {
				mutate(m["adapter_context"].(map[string]any)["admission_evidence"].(map[string]any))
			})
			if _, err := DecodeHeartbeat(raw, responsibilityRoute()); err == nil {
				t.Fatal("contradictory diagnostics accepted")
			}
		})
	}
	for _, key := range []string{"accepting_query_commands", "accepting_trade_commands", "accepting_cancel_commands"} {
		raw := editBody(t, unavailableJournalHeartbeat(t), func(m map[string]any) {
			m[key], m["payload"].(map[string]any)[key] = true, true
			adapter := m["adapter_context"].(map[string]any)
			reason := map[string]string{"accepting_query_commands": "query", "accepting_trade_commands": "submit", "accepting_cancel_commands": "cancel"}[key]
			adapter["operation_reasons"].(map[string]any)[reason] = "ready"
			if reason == "query" {
				adapter["admission_evidence"].(map[string]any)["query_execution"] = map[string]any{"ready": true, "reason": "ready"}
			}
		})
		if _, err := DecodeHeartbeat(raw, responsibilityRoute()); err == nil {
			t.Fatal("fault allowed capability", key)
		}
	}
	raw := editBody(t, unavailableJournalHeartbeat(t), func(m map[string]any) {
		m["adapter_context"].(map[string]any)["transport_recovery_clear"] = true
	})
	if _, err := DecodeHeartbeat(raw, responsibilityRoute()); err == nil {
		t.Fatal("fault became recovery clear")
	}
}

func TestUnavailableJournalHeartbeatDoesNotRelaxNormalProfiles(t *testing.T) {
	for _, base := range [][]byte{executionAuthorityHeartbeats(t)[0], executionAuthorityHeartbeats(t)[1], ocAssessmentCases(t)[0].Heartbeats[0]} {
		raw := editBody(t, base, func(m map[string]any) {
			for _, key := range []string{"pending_callback_count", "deferred_callback_count", "blocking_callback_count", "callback_reconciliation_complete"} {
				delete(m["adapter_context"].(map[string]any)["admission_evidence"].(map[string]any), key)
			}
		})
		var doc struct{ Routing QueryRoute }
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeHeartbeat(base, doc.Routing); err != nil {
			t.Fatal("invalid baseline", err)
		}
		if _, err := DecodeHeartbeat(raw, doc.Routing); err == nil {
			t.Fatal("normal profile accepted missing callback evidence")
		}
	}
}
