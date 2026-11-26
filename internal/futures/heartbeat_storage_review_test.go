package futures

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestStorageReviewOriginalHeartbeats(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/oc_feitai_storage_20261123/heartbeat_examples.json")
	if err != nil || commandDigest(raw) != "46fbbb03da83a14811a27f730ae092a4db2b495c53c6fac5e4ce6e594c8a87b5" {
		t.Fatal("OC fixture changed", err)
	}
	var doc struct {
		Synthetic bool `json:"synthetic_only"`
		RealSDK   bool `json:"real_sdk_calls"`
		RealRedis bool `json:"real_redis"`
		Cases     []struct {
			Backend string          `json:"backend"`
			Body    json.RawMessage `json:"body"`
		} `json:"cases"`
	}
	if json.Unmarshal(raw, &doc) != nil || !doc.Synthetic || doc.RealSDK || doc.RealRedis || len(doc.Cases) != 2 {
		t.Fatal("invalid offline provenance")
	}
	for i, c := range doc.Cases {
		t.Run(c.Backend, func(t *testing.T) {
			fileLimit, callbackLimit := int64(64*1024*1024), int64(10000)
			backend := "json_snapshot.v1"
			if i == 1 {
				fileLimit, callbackLimit, backend = 512*1024*1024, 100000, "sqlite_rows.v2"
			}
			if c.Backend != backend {
				t.Fatal("unexpected backend")
			}
			h, err := DecodeHeartbeat(c.Body, responsibilityRoute())
			if err != nil {
				t.Fatal(err)
			}
			a := h.Assessment
			if !bytes.Equal(h.Raw, c.Body) || a.ResourceUsage == nil || a.ResourceUsage.Journal.Metrics["file_bytes"].Limit != fileLimit || a.ResourceUsage.Journal.Metrics["callbacks"].Limit != callbackLimit {
				t.Fatal("budget or raw evidence changed")
			}
			if a.PendingCallbacks != 5000 || a.DeferredCallbacks != 5000 || a.BlockingCallbacks != 0 || a.CallbackReconciliationComplete || a.AssetScopeVerified {
				t.Fatal("capacity upgrade resolved unrelated responsibility")
			}
			if _, ready := h.queryCollection(); !ready || !h.AcceptingTradeCommands || !h.AcceptingCancelCommands {
				t.Fatal("capability changed")
			}
			scope := CommandScope{Route: responsibilityRoute(), NativeBrokerID: "4900", UserID: "300052141", InvestorID: "300052141"}
			target := publicationTarget()
			target.CounterSessionID, target.TradeDate = h.CounterSessionID, h.TradeDate
			row := StreamInput{"1-0", c.Body}
			if _, err := testQueryHeartbeatProof(row, scope, target, h.ProducedAt); err != nil {
				t.Fatal(err)
			}
			if _, err := testQueryHeartbeatProof(row, scope, target, h.ProducedAt.Add(5*time.Second)); err == nil {
				t.Fatal("stale fixture became usable")
			}
			if _, err := testTradeHeartbeatProof(row, scope.Route, target, TestTradeApproval{}, h.ProducedAt); err == nil {
				t.Fatal("capacity authorized trading")
			}
			prod := editBody(t, c.Body, func(m map[string]any) { m["routing"].(map[string]any)["env"] = "prod" })
			route := scope.Route
			route.Env = "prod"
			if _, err := DecodeHeartbeat(prod, route); err == nil {
				t.Fatal("TEST capacity enabled production")
			}
		})
	}
}

func syntheticSQLiteUsage(t *testing.T, callbacks, fileBytes int64) map[string]any {
	t.Helper()
	u := syntheticResidentUsage(t, 0)
	j := u["journal"].(map[string]any)
	metrics := j["metrics"].(map[string]any)
	warning, exhausted := false, false
	for key, amount := range map[string]struct{ used, limit int64 }{
		"callbacks": {callbacks, 100000}, "file_bytes": {fileBytes, 512 * 1024 * 1024},
	} {
		w, e := amount.used >= (amount.limit*4+4)/5, amount.used >= amount.limit
		metrics[key] = map[string]any{"used": amount.used, "limit": amount.limit, "remaining": max(int64(0), amount.limit-amount.used), "warning": w, "exhausted": e}
		warning, exhausted = warning || w, exhausted || e
	}
	j["warning"], j["exhausted"] = warning, exhausted
	return u
}

func TestStorageReviewBudgetBoundaries(t *testing.T) {
	for key, limit := range map[string]int64{"callbacks": 100000, "file_bytes": 512 * 1024 * 1024} {
		threshold := (limit*4 + 4) / 5
		for _, used := range []int64{0, 21500, threshold - 1, threshold, limit - 1, limit, limit + 1} {
			callbacks, fileBytes := int64(0), int64(0)
			if key == "callbacks" {
				callbacks = used
			} else {
				fileBytes = used
			}
			u := syntheticSQLiteUsage(t, callbacks, fileBytes)
			raw, _ := json.Marshal(u)
			got, err := decodeExecutionResources(raw)
			if err != nil || got.Journal.Warning != (used >= threshold) || got.Journal.Exhausted != (used >= limit) {
				t.Fatal(key, used, err)
			}
			// A consistent capacity observation can be retained when exhausted,
			// but cannot coexist with advertised execution/query readiness.
			heartbeat := editBody(t, syntheticResidentHeartbeat(t, 0, false), func(m map[string]any) {
				a := m["adapter_context"].(map[string]any)
				a["admission_evidence"].(map[string]any)["resource_usage"] = u
			})
			_, err = DecodeHeartbeat(heartbeat, responsibilityRoute())
			if (err == nil) != (used < limit) {
				t.Fatal("exhaustion readiness", key, used, err)
			}
			blocked := editBody(t, syntheticResidentHeartbeat(t, 0, true), func(m map[string]any) {
				m["adapter_context"].(map[string]any)["admission_evidence"].(map[string]any)["resource_usage"] = u
			})
			h, err := DecodeHeartbeat(blocked, responsibilityRoute())
			if err != nil {
				t.Fatal(err)
			}
			if _, ready := h.queryCollection(); ready || h.AcceptingTradeCommands || h.AcceptingCancelCommands || h.Assessment.RuntimeBlockedReason != "synthetic_storage_failure" {
				t.Fatal("new budget bypassed blocked session")
			}
		}
	}
}

func TestStorageReviewCallbackBudgetCanDecrease(t *testing.T) {
	// Synthetic compatibility check for 112 compact receipts no longer charged
	// against 128 rows. This does not execute OC's compaction or count its rows.
	for revision, used := range []int64{128, 16} {
		raw := editBody(t, syntheticResidentHeartbeat(t, 0, false), func(m map[string]any) {
			a := m["adapter_context"].(map[string]any)["admission_evidence"].(map[string]any)
			u := syntheticSQLiteUsage(t, used, 493961216)
			u["journal"].(map[string]any)["revision"] = revision + 1
			a["resource_usage"] = u
			a["callback_policy"] = "local_assessment_only.v1"
			a["pending_callback_count"], a["deferred_callback_count"] = 16, 16
			a["blocking_callback_count"] = 0
			a["callback_reconciliation_complete"] = false
		})
		h, err := DecodeHeartbeat(raw, responsibilityRoute())
		if err != nil {
			t.Fatal(used, err)
		}
		a := h.Assessment
		j := a.ResourceUsage.Journal
		metric := j.Metrics["callbacks"]
		if metric.Used != used || metric.Remaining != 100000-used || metric.Warning || metric.Exhausted || j.Revision != int64(revision+1) || !bytes.Equal(h.Raw, raw) {
			t.Fatal("charged-row observation changed", used)
		}
		if !j.Warning || j.Exhausted || j.Metrics["file_bytes"].Used != 493961216 {
			t.Fatal("callback reduction changed file capacity")
		}
		if a.PendingCallbacks != 16 || a.DeferredCallbacks != 16 || a.BlockingCallbacks != 0 || a.CallbackReconciliationComplete || a.AssetScopeVerified {
			t.Fatal("budget reduction reconciled unrelated responsibility")
		}
		if _, ready := h.queryCollection(); !ready || h.AcceptingTradeCommands || h.AcceptingCancelCommands {
			t.Fatal("budget reduction changed advertised capabilities")
		}
		target := publicationTarget()
		target.CounterSessionID, target.TradeDate = h.CounterSessionID, h.TradeDate
		scope := CommandScope{Route: responsibilityRoute(), NativeBrokerID: "4900", UserID: "300052141", InvestorID: "300052141"}
		row := StreamInput{"1-0", raw}
		if _, err := testQueryHeartbeatProof(row, scope, target, h.ProducedAt); err != nil {
			t.Fatal(err)
		}
		if _, err := testQueryHeartbeatProof(row, scope, target, h.ProducedAt.Add(5*time.Second)); err == nil {
			t.Fatal("lower budget bypassed heartbeat freshness")
		}
	}
}

func TestStorageReviewCallbackBudgetDoesNotClearBlockedState(t *testing.T) {
	for _, tc := range []struct {
		name      string
		callbacks int64
		fileBytes int64
	}{
		{"remaining_five", 99995, 493961216},
		{"receipts_excluded", 16, 493961216},
		{"no_charged_rows", 0, 493961216},
		{"file_still_exhausted", 16, 512 * 1024 * 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := editBody(t, syntheticResidentHeartbeat(t, 0, true), func(m map[string]any) {
				a := m["adapter_context"].(map[string]any)["admission_evidence"].(map[string]any)
				a["resource_usage"] = syntheticSQLiteUsage(t, tc.callbacks, tc.fileBytes)
				a["runtime_blocked_reason"] = "journal_callback_limit"
			})
			h, err := DecodeHeartbeat(raw, responsibilityRoute())
			if err != nil {
				t.Fatal(err)
			}
			if h.Assessment.RuntimeBlockedReason != "journal_callback_limit" || h.Assessment.ResourceUsage.Journal.Metrics["callbacks"].Used != tc.callbacks || !bytes.Equal(h.Raw, raw) {
				t.Fatal("latched failure or capacity evidence changed")
			}
			if _, ready := h.queryCollection(); ready || h.AcceptingTradeCommands || h.AcceptingCancelCommands {
				t.Fatal("remaining capacity cleared a runtime failure")
			}
			target := publicationTarget()
			target.CounterSessionID, target.TradeDate = h.CounterSessionID, h.TradeDate
			scope := CommandScope{Route: responsibilityRoute(), NativeBrokerID: "4900", UserID: "300052141", InvestorID: "300052141"}
			if _, err := testQueryHeartbeatProof(StreamInput{"1-0", raw}, scope, target, h.ProducedAt); err == nil {
				t.Fatal("fresh blocked heartbeat permitted a query")
			}
			for _, capability := range []string{"accepting_query_commands", "accepting_trade_commands", "accepting_cancel_commands"} {
				invalid := editBody(t, raw, func(m map[string]any) {
					m[capability], m["payload"].(map[string]any)[capability] = true, true
				})
				if _, err := DecodeHeartbeat(invalid, scope.Route); err == nil {
					t.Fatal("lower budget permitted contradictory readiness", capability)
				}
			}
		})
	}
}

func TestStorageReviewNativeFailureBelowBudget(t *testing.T) {
	// Synthetic shape based on the r12 handoff's live failure observation,
	// not a replay of the private account heartbeat or a diagnosis of its cause.
	raw := editBody(t, syntheticResidentHeartbeat(t, 0, true), func(m map[string]any) {
		a := m["adapter_context"].(map[string]any)["admission_evidence"].(map[string]any)
		a["resource_usage"] = syntheticSQLiteUsage(t, 67532, 429821952)
		a["runtime_blocked_reason"] = "assessment_native_callback_failure"
		a["callback_policy"] = "local_assessment_only.v1"
		a["pending_callback_count"], a["deferred_callback_count"], a["blocking_callback_count"] = 37842, 33745, 4097
		a["callback_reconciliation_complete"] = false
	})
	h, err := DecodeHeartbeat(raw, responsibilityRoute())
	if err != nil {
		t.Fatal(err)
	}
	a := h.Assessment
	j := a.ResourceUsage.Journal
	if a.RuntimeBlockedReason != "assessment_native_callback_failure" || j.Exhausted || j.Metrics["callbacks"].Exhausted || j.Metrics["file_bytes"].Exhausted || !bytes.Equal(h.Raw, raw) {
		t.Fatal("native failure relabeled as exhaustion or original evidence changed")
	}
	if a.PendingCallbacks != 37842 || a.DeferredCallbacks != 33745 || a.BlockingCallbacks != 4097 || a.CallbackReconciliationComplete {
		t.Fatal("callback counters treated as budget usage or cleared")
	}
	if _, ready := h.queryCollection(); ready || h.BrokerReady || h.AcceptingTradeCommands || h.AcceptingCancelCommands {
		t.Fatal("available capacity reopened a failed native callback path")
	}
	target := publicationTarget()
	target.CounterSessionID, target.TradeDate = h.CounterSessionID, h.TradeDate
	scope := CommandScope{Route: responsibilityRoute(), NativeBrokerID: "4900", UserID: "300052141", InvestorID: "300052141"}
	if _, err := testQueryHeartbeatProof(StreamInput{"1-0", raw}, scope, target, h.ProducedAt); err == nil {
		t.Fatal("fresh diagnostic heartbeat permitted a query")
	}
}

func TestStorageReviewRejectsMixedAndMalformedBudgets(t *testing.T) {
	// Recompute remaining so a mixed pair cannot fail only on arithmetic.
	for _, pair := range [][2]int64{{64 * 1024 * 1024, 100000}, {512 * 1024 * 1024, 10000}, {1024 * 1024 * 1024, 200000}} {
		u := syntheticSQLiteUsage(t, 0, 0)
		metrics := u["journal"].(map[string]any)["metrics"].(map[string]any)
		for key, limit := range map[string]int64{"file_bytes": pair[0], "callbacks": pair[1]} {
			metric := metrics[key].(map[string]any)
			metric["limit"], metric["remaining"] = limit, limit
		}
		raw, _ := json.Marshal(u)
		if _, err := decodeExecutionResources(raw); err == nil {
			t.Fatal("unsupported paired budget", pair)
		}
	}
	for _, key := range []string{"file_bytes", "callbacks", "commands", "messages", "deliveries", "conflicts", "events"} {
		for _, value := range []any{nil, "100000", -1, 1.5, 9223372036854775807, 10000, 64 * 1024 * 1024, 0} {
			u := syntheticSQLiteUsage(t, 21500, 100892672)
			j := u["journal"].(map[string]any)
			metric := j["metrics"].(map[string]any)[key].(map[string]any)
			old, _ := json.Marshal(metric["limit"])
			next, _ := json.Marshal(value)
			if bytes.Equal(old, next) {
				continue
			}
			metric["limit"] = value
			raw, _ := json.Marshal(u)
			if _, err := decodeExecutionResources(raw); err == nil {
				t.Fatal("invalid or mixed budget", key, value)
			}
		}
	}
	for _, key := range []string{"callbacks", "file_bytes"} {
		for field, value := range map[string]any{"used": nil, "remaining": 0, "warning": true, "exhausted": true} {
			u := syntheticSQLiteUsage(t, 21500, 100892672)
			j := u["journal"].(map[string]any)
			j["metrics"].(map[string]any)[key].(map[string]any)[field] = value
			raw, _ := json.Marshal(u)
			if _, err := decodeExecutionResources(raw); err == nil {
				t.Fatal("inconsistent capacity", key, field)
			}
		}
	}
	// Matching the supported pair is not enough: null and false aggregate
	// flags must still agree with the independently checked metrics.
	for _, value := range []any{nil, false} {
		u := syntheticSQLiteUsage(t, 80000, 0)
		u["journal"].(map[string]any)["warning"] = value
		raw, _ := json.Marshal(u)
		if _, err := decodeExecutionResources(raw); err == nil {
			t.Fatal("incorrect summary", value)
		}
	}
}
