package futures

import (
	"bytes"
	"errors"
	"testing"
)

func startupRecoveryFailure(t *testing.T, base []byte, syncCode any) []byte {
	t.Helper()
	return editBody(t, failureBody(t, base), func(m map[string]any) {
		m["message"] = "query_result_unavailable_after_restart"
		e := evidence(m)
		e["ticket"], e["failure_stage"] = nil, "startup_recovery"
		e["sdk_return_code"], e["callback_error_id"] = syncCode, nil
		m["adapter_context"].(map[string]any)["standard_validation"] = map[string]any{"raw_completed": nil}
	})
}

func TestReplyResultStartupRecoveryFailure(t *testing.T) {
	for _, kind := range []string{"asset", "positions", "order", "fill"} {
		t.Run(kind, func(t *testing.T) {
			r, target, base := resultQueryFixture(t, kind)
			for _, syncCode := range []any{nil, 0, -2} {
				raw := startupRecoveryFailure(t, base, syncCode)
				got := assembleReplyResult(r, target, [][]byte{raw, raw})
				if got.State != "failed" || got.Snapshot != nil || !got.ResponseValidated || got.NativeAuditVerified || got.RetrySafe || got.OrderStateChanged {
					t.Fatal(got)
				}
				// A late failure belongs to the original publication, not the new login.
				newTarget := target
				newTarget.CounterSessionID = "new-session"
				if got := assembleReplyResult(r, newTarget, [][]byte{raw}); got.State != "invalid" {
					t.Fatal("accepted as a new session result", got)
				}
			}
		})
	}
}

func TestReplyResultStartupRecoveryRejectsInventedFacts(t *testing.T) {
	r, target, base := resultQueryFixture(t, "fill")
	raw := startupRecoveryFailure(t, base, 0)
	for name, change := range map[string]func(map[string]any){
		"no_stage":       func(m map[string]any) { delete(evidence(m), "failure_stage") },
		"other_stage":    func(m map[string]any) { evidence(m)["failure_stage"] = "unknown" },
		"before_enqueue": func(m map[string]any) { evidence(m)["failure_stage"] = "before_enqueue" },
		"queue_expired":  func(m map[string]any) { evidence(m)["failure_stage"] = "queue_expired" },
		"no_sdk":         func(m map[string]any) { evidence(m)["sdk_request_id"] = nil },
		"sdk_zero":       func(m map[string]any) { evidence(m)["sdk_request_id"] = 0 },
		"sdk_string":     func(m map[string]any) { evidence(m)["sdk_request_id"] = "4" },
		"no_generation":  func(m map[string]any) { evidence(m)["connection_generation"] = nil },
		"new_generation": func(m map[string]any) { evidence(m)["connection_generation"] = 99 },
		"new_session":    func(m map[string]any) { evidence(m)["counter_session_id"] = "new-session" },
		"callback_zero":  func(m map[string]any) { evidence(m)["callback_error_id"] = 0 },
		"applied":        func(m map[string]any) { evidence(m)["snapshot_applied"] = true },
		"completed":      func(m map[string]any) { m["status"] = "completed" },
		"partial":        func(m map[string]any) { m["status"] = "partial" },
		"code_ok":        func(m map[string]any) { m["code"] = "OK" },
		"other_code":     func(m map[string]any) { m["code"] = "ORDER_SUBMIT_REJECTED" },
		"items":          func(m map[string]any) { m["payload"].(map[string]any)["items"] = []any{} },
		"chunk":          func(m map[string]any) { m["chunk"] = map[string]any{"index": 0, "is_last": true} },
		"no_day":         func(m map[string]any) { delete(m["payload"].(map[string]any), "trade_date") },
		"new_day":        func(m map[string]any) { m["payload"].(map[string]any)["trade_date"] = "20261125" },
		"no_validation":  func(m map[string]any) { delete(m["adapter_context"].(map[string]any), "standard_validation") },
		"no_raw_completed": func(m map[string]any) {
			m["adapter_context"].(map[string]any)["standard_validation"] = map[string]any{}
		},
		"raw_completed": func(m map[string]any) {
			m["adapter_context"].(map[string]any)["standard_validation"] = map[string]any{"raw_completed": true}
		},
		"raw_incomplete": func(m map[string]any) {
			m["adapter_context"].(map[string]any)["standard_validation"] = map[string]any{"raw_completed": false}
		},
		"request":     func(m map[string]any) { m["request_id"] = "wrong" },
		"correlation": func(m map[string]any) { m["correlation_id"] = "wrong" },
		"idempotency": func(m map[string]any) { m["idempotency_key"] = "wrong" },
		"origin":      func(m map[string]any) { m["origin_message_id"] = "wrong" },
	} {
		t.Run(name, func(t *testing.T) {
			if got := assembleReplyResult(r, target, [][]byte{editBody(t, raw, change)}); got.State != "invalid" || got.Snapshot != nil || got.ResponseValidated {
				t.Fatal(got)
			}
		})
	}
	// Even a complete-looking successful page cannot claim startup recovery.
	for _, status := range []string{"partial", "completed"} {
		success := editBody(t, base, func(m map[string]any) {
			m["status"] = status
			m["chunk"].(map[string]any)["is_last"] = status == "completed"
			evidence(m)["failure_stage"] = "startup_recovery"
		})
		if got := assembleReplyResult(r, target, [][]byte{success}); got.State != "invalid" {
			t.Fatal(got)
		}
	}
}

func TestReplyProjectionStartupRecoveryFailure(t *testing.T) {
	for _, kind := range []string{"asset", "positions", "order", "fill"} {
		t.Run(kind, func(t *testing.T) {
			f := projectionReplyFixture(t, kind)
			raw := startupRecoveryFailure(t, f.raw, nil)
			id := f.append(t, raw)
			if page, err := f.p.Step(f.ctx, f.h, 32); err != nil || page.Delivered != 1 || page.Invalid != 0 {
				t.Fatal(page, err)
			}
			stored := f.result(t)
			if stored == nil || stored.State != "failed" || stored.Snapshot != nil || !stored.ResponseValidated || stored.NativeAuditVerified || stored.RetrySafe || stored.OrderStateChanged {
				t.Fatal(stored)
			}
			row, err := f.store.Record(f.ctx, f.h, id)
			if err != nil || !bytes.Equal(row.Raw, raw) || row.State != "delivered" || row.BatchID.Valid || row.EventID.Valid {
				t.Fatal(row, err)
			}
			assertCommandPending(t, f.db, f.c.CommandID, false)
			cp, err := f.store.ReplyCheckpoint(f.ctx, f.h.config)
			if err != nil {
				t.Fatal(err)
			}
			old := f.h
			f.h, err = f.store.OpenReplyCapture(f.ctx, f.h.config, cp, f.target)
			if err != nil {
				t.Fatal(err)
			}
			f.p, err = NewReplyProjector(f.store, f.c.Scope, f.target)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.p.Step(f.ctx, old, 32); !errors.Is(err, ErrStreamOwner) {
				t.Fatal(err)
			}
			f.append(t, raw)
			if page, err := f.p.Step(f.ctx, f.h, 32); err != nil || page.Delivered != 1 || page.Invalid != 0 {
				t.Fatal(page, err)
			}
			if got := f.result(t); got.State != "failed" || got.Snapshot != nil {
				t.Fatal(got)
			}
			for _, table := range []string{"futures_query_heads", "futures_trade_observations", "futures_test_query_reviews"} {
				if storedCount(t, f.db, table) != 0 {
					t.Fatal("invented business/audit facts", table)
				}
			}
			f.append(t, editBody(t, raw, func(m map[string]any) { m["message"] = "same ID changed" }))
			if page, err := f.p.Step(f.ctx, f.h, 32); err != nil || page.Invalid != 1 {
				t.Fatal(page, err)
			}
			assertCommandPending(t, f.db, f.c.CommandID, true)
		})
	}
}
