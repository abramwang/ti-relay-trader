package futures

import (
	"crypto/sha256"
	"encoding/json"
	"testing"
)

func TestCloseAcceptanceBoundaryDoesNotBecomeBusiness(t *testing.T) {
	for _, mode := range []string{"reviewed_anchor", "pending", "other_quarantine", "current_day", "future_day", "missing_day", "wrong_route", "wrong_role", "digest", "later_receipt", "after_registration", "registered_origin", "registered_idempotency", "registered_order"} {
		t.Run(mode, func(t *testing.T) {
			f := newCloseReservationFixture(t)
			payload := map[string]any{"trade_date": "20261103", "product_type": "futures", "schema_version": "ctp.f0.draft.2"}
			m := map[string]any{"protocol": "relay.stream.v1", "message_type": "event", "routing": f.c.Scope.Route, "message_id": "boundary-observation", "origin_message_id": "old-external-command", "idempotency_key": "old-external-intent", "produced_at": "2025-12-31T09:00:00+08:00", "payload": payload}
			switch mode {
			case "current_day":
				payload["trade_date"] = f.target.TradeDate
			case "future_day":
				payload["trade_date"] = "20270101"
			case "missing_day":
				delete(payload, "trade_date")
			case "wrong_route":
				r := f.c.Scope.Route
				r.AccountID = "990000000002"
				m["routing"] = r
			case "wrong_role":
				m["message_type"] = "reply"
			case "registered_origin":
				m["origin_message_id"] = f.c.Original.MessageID
			case "registered_idempotency":
				m["idempotency_key"] = f.c.Original.IdempotencyKey
			}
			if mode == "registered_order" {
				raw, e := f.intent("prior-local-close", 1, "S")
				reg, err := f.reserve(raw, e)
				if err != nil {
					t.Fatal(err)
				}
				payload["gateway_order_id"] = reg.Command.Original.Orders[0].GatewayOrderID
			}
			raw, _ := json.Marshal(m)
			cursor := "0-0"
			if mode == "later_receipt" {
				first := captureStream(t, f.store, f.ctx, f.event, cursor, StreamInput{"1-0", raw})
				cursor = "1-0"
				if err := f.store.Quarantine(f.ctx, f.event, first.ReceiptIDs[0], "unresolved"); err != nil {
					t.Fatal(err)
				}
			}
			captured := captureStream(t, f.store, f.ctx, f.event, cursor, StreamInput{"2-0", raw})
			id := captured.ReceiptIDs[0]
			if mode != "pending" {
				reason := "acceptance_baseline_boundary_not_business"
				if mode == "other_quarantine" {
					reason = "unresolved"
				}
				if err := f.store.Quarantine(f.ctx, f.event, id, reason); err != nil {
					t.Fatal(err)
				}
			}
			if mode != "after_registration" {
				if _, err := f.db.ExecContext(f.ctx, `UPDATE futures_stream_inbox SET received_at='2026-01-01T00:00:00Z' WHERE receipt_id=$1`, id); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "digest" {
				bad := sha256.Sum256([]byte("different"))
				if _, err := f.db.ExecContext(f.ctx, `UPDATE futures_stream_inbox SET body_sha256=$2 WHERE receipt_id=$1`, id, bad[:]); err != nil {
					t.Fatal(err)
				}
			}
			before := storedCount(t, f.db, "futures_stream_inbox")
			intent, e := f.intent("current-close", 1, "S")
			_, err := f.reserve(intent, e)
			if (err == nil) != (mode == "reviewed_anchor") {
				t.Fatalf("mode %s: %v", mode, err)
			}
			if storedCount(t, f.db, "futures_stream_inbox") != before {
				t.Fatal("anchor deleted")
			}
			var state string
			var after []byte
			if err := f.db.QueryRowContext(f.ctx, `SELECT state,body FROM futures_stream_inbox WHERE receipt_id=$1`, id).Scan(&state, &after); err != nil {
				t.Fatal(err)
			}
			if string(after) != string(raw) || (mode != "pending" && state != "quarantined") {
				t.Fatal("anchor changed or marked delivered")
			}
		})
	}
}
