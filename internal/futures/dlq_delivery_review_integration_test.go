package futures

import (
	"bytes"
	"errors"
	"testing"
)

func TestDLQDeliveryReviewLocalCapture(t *testing.T) {
	for _, review := range dlqDeliveryReviews {
		for _, c := range dlqDeliveryCases(t, review.File, review.SHA256) {
			t.Run(review.Name+"/"+c.Backend+"/"+c.Checkpoint, func(t *testing.T) {
				scope := dlqDeliveryScope(t, []byte(c.Outputs[0].Body))
				ctx, source, store, verifier, _ := residentFixtureForSource(t, TestSourceConfig{Scope: scope, DeploymentID: "local-dlq-delivery-review"})
				config := source.StreamConfig("dlq")
				key, err := config.stream()
				if err != nil || key != c.Outputs[0].Stream {
					t.Fatal("fixture route was rewritten", key, err)
				}
				// Reproduce recorded fixture entries only in this test's private
				// Unix-socket Redis. No shared endpoint or broker is involved.
				for _, output := range c.Outputs {
					residentAppend(t, ctx, source, key, output.StreamID, output.Body)
				}
				var progress QueryReceiveProgress
				emit := func(p QueryReceiveProgress) error { progress = p; return nil }
				options := TestQueryReceiveOptions{Role: "dlq", Checkpoint: HeartbeatCheckpoint{Cursor: "0-0"}, PageSize: 1, MaxPages: 1}
				if err := ReceiveTestQueryReplies(ctx, source, store, verifier, options, emit); err != nil ||
					progress.Captured != 1 || progress.Cursor != c.Outputs[0].StreamID || progress.BusinessAuthorized || progress.Snapshot != nil {
					t.Fatal(progress, err)
				}
				first, err := store.DLQCheckpoint(ctx, config)
				if err != nil {
					t.Fatal(err)
				}
				// A new reader must resume from the old durable owner/cursor, not
				// treat the unconfirmed XADD replay as a new order or discard it.
				fresh, _ := NewStreamStore(store.db)
				options.Checkpoint, options.MaxPages = first, 2
				if err := ReceiveTestQueryReplies(ctx, source, fresh, verifier, options, emit); err != nil ||
					progress.Captured != len(c.Outputs)-1 || progress.BusinessAuthorized || progress.Snapshot != nil {
					t.Fatal(progress, err)
				}
				if _, err := store.OpenDLQCapture(ctx, config, first, verifier.target); !errors.Is(err, ErrStreamOwner) {
					t.Fatal("retired reader could resume", err)
				}
				cp, err := fresh.DLQCheckpoint(ctx, config)
				if err != nil || cp.Cursor != c.Outputs[len(c.Outputs)-1].StreamID {
					t.Fatal(cp, err)
				}
				h, err := fresh.OpenDLQCapture(ctx, config, cp, verifier.target)
				if err != nil {
					t.Fatal(err)
				}
				rows, err := fresh.Pending(ctx, h, 0, 10)
				if err != nil || len(rows) != len(c.Outputs) {
					t.Fatal("transport replay observation was lost", len(rows), err)
				}
				for i, row := range rows {
					output := c.Outputs[i]
					var digest string
					if err := store.db.QueryRowContext(ctx, `SELECT encode(body_sha256,'hex') FROM futures_stream_inbox WHERE receipt_id=$1`, row.ID).Scan(&digest); err != nil ||
						row.EntryID != output.StreamID || !bytes.Equal(row.Raw, []byte(output.Body)) || digest != output.SHA256 || row.State != "pending" ||
						row.EventID.Valid || row.BatchID.Valid || row.ReplyCommandID.Valid {
						t.Fatal("raw evidence changed or became business facts", row.ID, err)
					}
					if _, err := fresh.ForwardEvent(ctx, h, row.ID, "not-a-business-event"); !errors.Is(err, ErrStreamIdentity) {
						t.Fatal("DLQ escaped raw-only lane", err)
					}
				}
				got, err := source.ReadOnce(ctx, fresh, h, 2)
				if err != nil || len(got.ReceiptIDs) != 0 || got.Cursor != cp.Cursor {
					t.Fatal("resume duplicated captured entries", got, err)
				}
				status, err := fresh.Status(ctx, h)
				if err != nil || status.Records != int64(len(c.Outputs)) || status.Pending != len(c.Outputs) || status.Delivered != 0 || status.Quarantined != 0 {
					t.Fatal(status, err)
				}
				for _, table := range []string{"futures_commands", "futures_event_inbox", "futures_query_batches", "futures_capture_health", "futures_order_states", "futures_execution_facts"} {
					if n := storedCount(t, store.db, table); n != 0 {
						t.Fatal("raw diagnostic created business state", table, n)
					}
				}
				for _, suffix := range []string{"cmd.query", "cmd.trade"} {
					groups, err := source.reader.client.XInfoGroups(ctx, verifier.prefix()+":"+suffix).Result()
					if err != nil || len(groups) != 1 || groups[0].Pending != 0 || groups[0].Consumers != 0 || groups[0].LastDeliveredID != "0-0" {
						t.Fatal("raw collector changed an OC input group", groups, err)
					}
				}
				if groups, err := source.reader.client.XInfoGroups(ctx, key).Result(); err != nil || len(groups) != 0 {
					t.Fatal("raw collector created a DLQ consumer group", groups, err)
				}
			})
		}
	}
}
