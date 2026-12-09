package futures

import (
	"errors"
	"testing"
)

func TestCloseMissingCurrentSessionBaseline(t *testing.T) {
	for _, scenario := range []string{"absent", "session", "generation", "day", "source", "query_failed", "storage_error"} {
		t.Run(scenario, func(t *testing.T) {
			db, store, ctx := assessmentDB(t)
			publisher := &fakeQueryPublisher{}
			s, market, _ := serviceFixture(t, store, publisher)
			marketFixture(t, market, "DCE", "l2612F")
			a := s.accounts["300052141"]
			a.Markets = []MarketExecutionPolicy{marketPolicyFixture("DCE")}
			s.accounts["300052141"] = a
			if scenario != "absent" {
				base := seedMarketServicePosition(t, s, ctx, "DCE", "l2612F")
				if scenario == "query_failed" {
					raw := editBody(t, base.c.Original.Raw, func(m map[string]any) {
						m["message_id"], m["request_id"], m["correlation_id"], m["idempotency_key"] = "new-position", "new-request", "new-correlation", "new-key"
					})
					c, err := store.Register(ctx, base.c.Scope, "cmd.query", raw, RegistrationEvidence{})
					if err != nil {
						t.Fatal(err)
					}
					seedPublishedReview(t, db, ctx, c, base.target)
					base.append(t, boundReply(t, failureBody(t, base.raw), c))
					if page, err := base.p.Step(ctx, base.h, 32); err != nil || page.Delivered != 1 {
						t.Fatal(page, err)
					}
				}
			} else {
				migrateFuturesTest(t, db, ctx, "000051_futures_close_reservations", "up")
			}
			var change string
			switch scenario {
			case "session":
				change = `UPDATE futures_test_query_publications SET target_json=jsonb_set(target_json,'{counter_session_id}','"previous-session"')`
			case "generation":
				change = `UPDATE futures_test_query_publications SET target_json=jsonb_set(target_json,'{connection_generation}','99')`
			case "day":
				change = `UPDATE futures_test_query_publications SET target_json=jsonb_set(target_json,'{trade_date}','"20261116"')`
			case "source":
				change = `UPDATE futures_test_query_publications SET target_json=jsonb_set(target_json,'{server_run_id}','"0000000000000000000000000000000000000000"')`
			case "storage_error":
				change = `ALTER TABLE futures_test_query_publications RENAME TO unavailable_publications`
			}
			if change != "" {
				if _, err := db.ExecContext(ctx, change); err != nil {
					t.Fatal(err)
				}
			}
			r := orderServiceRequest()
			r.Order.SecurityID, r.Order.TradeSide, r.Order.OffsetType, r.Order.Qty = "L2612F.DCE", "S", "C", 1
			commands, reservations := storedCount(t, db, "futures_commands"), storedCount(t, db, "futures_close_reservations")
			result, err := s.Submit(ctx, r)
			wantMissing := scenario != "query_failed" && scenario != "storage_error"
			if !errors.Is(err, ErrCloseReservation) || errors.Is(err, ErrCloseBaselineMissing) != wantMissing || result.Publication.CommandID != 0 || publisher.appends.Load() != 0 {
				t.Fatal(result, err, publisher.appends.Load())
			}
			if storedCount(t, db, "futures_commands") != commands || storedCount(t, db, "futures_close_reservations") != reservations {
				t.Fatal("rejected close left a registration or quantity reservation")
			}
		})
	}
}
