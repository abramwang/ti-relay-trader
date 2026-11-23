package futures

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"testing"
)

func TestDLQCaptureRawBytesAndAtomicResume(t *testing.T) {
	ctx, source, store, verifier, _ := residentFixture(t)
	c := source.StreamConfig("dlq")
	key, _ := c.stream()
	// Synthetic diagnostics, invalid UTF-8 and misleading event-shaped content
	// are all retained without treating the body's route or status as authority.
	bodies := []string{
		string(dlqCandidate(t)),
		string([]byte{0xff, 0, '{'}),
		`{"message_type":"event","event_type":"order.event","payload":{"status":"cancelled"},"routing":{"env":"prod"}}`,
	}
	for i, id := range []string{"1-0", "2-0", "3-0"} {
		residentAppend(t, ctx, source, key, id, bodies[i])
	}
	options := TestQueryReceiveOptions{Role: "dlq", Checkpoint: HeartbeatCheckpoint{Cursor: "0-0"}, PageSize: 2, MaxPages: 3}
	var last QueryReceiveProgress
	err := ReceiveTestQueryReplies(ctx, source, store, verifier, options, func(p QueryReceiveProgress) error { last = p; return nil })
	if err != nil || last.Captured != 3 || last.Cursor != "3-0" || last.Pending != 3 || last.Delivered != 0 || last.BusinessAuthorized || last.Snapshot != nil {
		t.Fatal(last, err)
	}
	cp, err := store.DLQCheckpoint(ctx, c)
	if err != nil || !cp.Registered || cp.Cursor != "3-0" {
		t.Fatal(cp, err)
	}
	wrong := verifier.target
	wrong.Epoch = "different"
	if _, err := store.OpenDLQCapture(ctx, c, cp, wrong); !errors.Is(err, ErrStreamIdentity) {
		t.Fatal("rebound DLQ history", err)
	}
	fresh, _ := NewStreamStore(store.db)
	h, err := fresh.OpenDLQCapture(ctx, c, cp, verifier.target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.OpenDLQCapture(ctx, c, cp, verifier.target); !errors.Is(err, ErrStreamOwner) {
		t.Fatal("stale owner accepted", err)
	}
	rows, err := fresh.Pending(ctx, h, 0, 10)
	if err != nil || len(rows) != 3 {
		t.Fatal(rows, err)
	}
	for i, row := range rows {
		var digest []byte
		sum := sha256.Sum256([]byte(bodies[i]))
		if err := store.db.QueryRowContext(ctx, `SELECT body_sha256 FROM futures_stream_inbox WHERE receipt_id=$1`, row.ID).Scan(&digest); err != nil ||
			!bytes.Equal(row.Raw, []byte(bodies[i])) || !bytes.Equal(digest, sum[:]) || row.State != "pending" || row.EventID.Valid || row.BatchID.Valid || row.ReplyCommandID.Valid {
			t.Fatal("raw receipt was changed or projected", row.ID, err)
		}
	}
	replay, err := fresh.Capture(ctx, h, "3-0", []StreamInput{{"1-0", []byte(bodies[0])}})
	if err != nil || !replay.Replayed || replay.Cursor != "3-0" || replay.ReceiptIDs[0] != rows[0].ID {
		t.Fatal(replay, err)
	}
	if _, err := fresh.Capture(ctx, h, "3-0", []StreamInput{{"1-0", []byte("changed")}}); !errors.Is(err, ErrStreamIdentity) {
		t.Fatal("same entry different body accepted", err)
	}
	// Fail at the second row, proving the first row and cursor also roll back.
	_, err = store.db.ExecContext(ctx, `CREATE FUNCTION reject_dlq_insert() RETURNS trigger LANGUAGE plpgsql AS $$
        BEGIN IF NEW.entry_id='5-0' THEN RAISE EXCEPTION 'synthetic DLQ write failure'; END IF; RETURN NEW; END $$;
        CREATE TRIGGER reject_dlq BEFORE INSERT ON futures_stream_inbox FOR EACH ROW EXECUTE FUNCTION reject_dlq_insert()`)
	if err != nil {
		t.Fatal(err)
	}
	residentAppend(t, ctx, source, key, "4-0", bodies[0])
	residentAppend(t, ctx, source, key, "5-0", "late raw callback")
	if _, err := source.ReadOnce(ctx, fresh, h, 2); err == nil {
		t.Fatal("failed write reported success")
	}
	status, err := fresh.Status(ctx, h)
	if err != nil || status.Cursor != "3-0" || status.Records != 3 {
		t.Fatal("partial DLQ commit", status, err)
	}
	if _, err := store.db.ExecContext(ctx, `DROP TRIGGER reject_dlq ON futures_stream_inbox; DROP FUNCTION reject_dlq_insert()`); err != nil {
		t.Fatal(err)
	}
	got, err := source.ReadOnce(ctx, fresh, h, 2)
	if err != nil || got.Cursor != "5-0" || len(got.ReceiptIDs) != 2 {
		t.Fatal(got, err)
	}
	// Same message/body under a new Stream ID is retained as a new transport
	// observation, never a second economic event or an implicit acknowledgement.
	status, err = fresh.Status(ctx, h)
	if err != nil || status.Records != 5 || status.Pending != 5 || status.Delivered != 0 {
		t.Fatal(status, err)
	}
	for _, table := range []string{"futures_commands", "futures_event_inbox", "futures_query_batches", "futures_capture_health", "futures_order_states", "futures_execution_facts"} {
		if n := storedCount(t, store.db, table); n != 0 {
			t.Fatal("DLQ changed business state", table, n)
		}
	}
	for _, suffix := range []string{"cmd.query", "cmd.trade"} {
		input := verifier.prefix() + ":" + suffix
		if n, err := source.reader.client.XLen(ctx, input).Result(); err != nil || n != 0 {
			t.Fatal("capture sent a command", n, err)
		}
		groups, err := source.reader.client.XInfoGroups(ctx, input).Result()
		if err != nil || len(groups) != 1 || groups[0].LastDeliveredID != "0-0" || groups[0].Pending != 0 || groups[0].Consumers != 0 {
			t.Fatal("capture consumed or ACKed an input", groups, err)
		}
	}
	if groups, err := source.reader.client.XInfoGroups(ctx, key).Result(); err != nil || len(groups) != 0 {
		t.Fatal("capture created an output group", groups, err)
	}
}

func TestDLQCaptureRequiresBothTransportGroups(t *testing.T) {
	for _, suffix := range []string{"cmd.query", "cmd.trade"} {
		t.Run(suffix, func(t *testing.T) {
			ctx, source, store, verifier, _ := residentFixture(t)
			c := source.StreamConfig("dlq")
			key, _ := c.stream()
			residentAppend(t, ctx, source, key, "1-0", "raw retained at source")
			if err := source.reader.client.XGroupDestroy(ctx, verifier.prefix()+":"+suffix, verifier.target.Group).Err(); err != nil {
				t.Fatal(err)
			}
			err := ReceiveTestQueryReplies(ctx, source, store, verifier, TestQueryReceiveOptions{
				Role: "dlq", Checkpoint: HeartbeatCheckpoint{Cursor: "0-0"}, PageSize: 1, MaxPages: 1,
			}, func(QueryReceiveProgress) error { return nil })
			if err == nil {
				t.Fatal("missing command group accepted")
			}
			cp, err := store.DLQCheckpoint(ctx, c)
			if err != nil || cp.Registered || storedCount(t, store.db, "futures_stream_inbox") != 0 {
				t.Fatal("failed verification opened a receiver", cp, err)
			}
		})
	}
}
