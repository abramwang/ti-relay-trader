package futures

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCaptureRestartVerifiedTransition(t *testing.T) {
	for _, scenario := range []string{"ok", "missing_output", "missing_command", "wrong_epoch", "wrong_owner", "uncertain_command", "active_health", "commit_failure"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, source, store, p, c := captureServiceFixture(t)
			actual := c.Target
			// Synthetic pre-restart binding; the real isolated Redis supplies the
			// newly observed run_id. All verification uses actual Redis originals.
			old := actual
			old.ServerRunID = strings.Repeat("a", 40)
			command := residentProjectionCommand(t, ctx, store.db, source.scope, old)
			keys := serviceKeys(source)
			residentAppend(t, ctx, source, p.prefix()+":cmd.trade", "1-0", string(command.Original.Raw))
			residentAppend(t, ctx, source, keys["reply"], "1-0", string(resultTradeBody(t, command, old)))
			residentAppend(t, ctx, source, keys["event"], "1-0", string(assessmentOrderBody(t, command, old, nil)))
			run, cancel := context.WithCancel(ctx)
			watch := time.AfterFunc(8*time.Second, cancel)
			seen := map[string]bool{}
			err := RunTestCaptureService(run, source, store, p, c, func(v ResidentCaptureProgress) error {
				if v.Phase == "captured" {
					seen[v.Stream] = true
					if len(seen) == 2 {
						cancel()
					}
				}
				return nil
			})
			cancel()
			watch.Stop()
			if !errors.Is(err, context.Canceled) || len(seen) != 2 {
				t.Fatal(err, seen)
			}
			before := serviceOwners(t, ctx, store, source)
			c.Target = old
			transport, _ := json.Marshal(struct{ SourceID, RunID, Epoch, Group string }{old.SourceID, old.ServerRunID, old.Epoch, old.Group})
			if _, err := store.db.ExecContext(ctx, `UPDATE futures_capture_services SET binding_json=$1`, captureBinding(c.Scope, old)); err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(ctx, `UPDATE futures_test_reply_sources SET transport_json=$1`, transport); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "missing_output":
				err = source.reader.client.XDel(ctx, keys["event"], "1-0").Err()
			case "missing_command":
				err = source.reader.client.XDel(ctx, p.prefix()+":cmd.trade", "1-0").Err()
			case "wrong_epoch":
				err = source.reader.client.Set(ctx, p.prefix()+":cmd.trade:transport-epoch", "foreign", 0).Err()
			case "wrong_owner":
				_, err = store.db.ExecContext(ctx, `UPDATE futures_stream_receivers SET owner_id='foreign'`)
			case "active_health":
				_, err = store.db.ExecContext(ctx, `UPDATE futures_capture_health SET state='running'`)
			case "uncertain_command":
				_, err = store.db.ExecContext(ctx, `UPDATE futures_test_trade_publications SET state='attempted',entry_id=NULL,finished_at=NULL`)
			case "commit_failure":
				_, err = store.db.ExecContext(ctx, `CREATE FUNCTION reject_rebind() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic failure'; END $$; CREATE TRIGGER reject_rebind BEFORE UPDATE ON futures_capture_services FOR EACH ROW EXECUTE FUNCTION reject_rebind()`)
			}
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			next, report, err := ReconcileTestCaptureRestart(ctx, store, source, c)
			if scenario != "ok" {
				if err == nil || storedCount(t, store.db, "futures_capture_run_transitions") != 0 {
					t.Fatal("failed check partly committed", report, err)
				}
				var same bool
				if e := store.db.QueryRowContext(ctx, `SELECT bool_and(transport_json=$1::jsonb) FROM futures_test_reply_sources`, transport).Scan(&same); e != nil || !same {
					t.Fatal("partial binding", e)
				}
				return
			}
			if err != nil || next.Target.ServerRunID != actual.ServerRunID || report.Originals != 2 || report.Commands != 1 {
				t.Fatal(next, report, err)
			}
			if after := serviceOwners(t, ctx, store, source); after != before {
				t.Fatal("rebind moved owners/cursors", after, before)
			}
			if _, _, err = ReconcileTestCaptureRestart(ctx, store, source, c); err == nil {
				t.Fatal("old config repeated transition")
			}
			if _, err = store.db.ExecContext(ctx, `UPDATE futures_capture_health SET binding_json=$1`, captureRegisteredBinding(c.Scope, actual)); err != nil {
				t.Fatal(err)
			}
			if _, _, err = readCaptureHealth(ctx, store.db, c.Scope, actual); err == nil {
				t.Fatal("maintenance granted readiness")
			}
			replies, _ := NewReplyProjector(store, c.Scope, actual)
			replies.followSessions = true
			events, err := NewLocalEventProjector(ctx, store, c.Scope, actual)
			if err != nil {
				t.Fatal(err)
			}
			events.followSessions = true
			rh := StreamHandle{config: source.StreamConfig("reply"), stream: keys["reply"], owner: before.Reply.Owner}
			eh := StreamHandle{config: source.StreamConfig("event"), stream: keys["event"], owner: before.Event.Owner}
			if page, err := replies.Step(ctx, rh, 32); err != nil || page.Delivered != 1 || page.Invalid != 0 {
				t.Fatal(page, err)
			}
			if page, err := events.Step(ctx, eh, 32); err != nil || page.Applied != 1 {
				t.Fatal(page, err)
			}
			if _, err := store.db.ExecContext(ctx, `DELETE FROM futures_capture_run_transitions`); err != nil {
				t.Fatal(err)
			}
			tx, err := store.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if ok, err := registeredCaptureTransport(ctx, tx, c.Scope, old, actual); err != nil || ok {
				t.Fatal("unproven source accepted", ok, err)
			}
		})
	}
}
