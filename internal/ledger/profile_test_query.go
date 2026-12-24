package ledger

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Intake of broker facts must not overwrite enablement, trading flags or
// simulation tags with defaults from a wire envelope.
func (repo *Repository) RequireReceiptAccount(ctx context.Context, account, broker string) error {
	reader, ok := repo.exec.(currentBaselineReader)
	if !ok {
		return ErrLedgerCaptureBinding
	}
	var matches bool
	if err := reader.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts
		WHERE account_id=$1 AND broker_id=$2)`, account, broker).Scan(&matches); err != nil || !matches {
		return ErrLedgerCaptureBinding
	}
	return nil
}

// TestReceiptQuery is a scoped command archive, not a trade publisher or a
// checkpoint handoff. Only an explicit dispatch gets a writable transaction.
type TestReceiptQuery struct {
	*ProfileReview
	stream, account string
	writable        bool
	reserved        bool
}

func BeginTestReceiptQuery(ctx context.Context, db *sql.DB, expected, prefix, account, binding string, execute bool) (*TestReceiptQuery, error) {
	return beginTestReceiptQuery(ctx, db, expected, prefix, account, binding, execute, false)
}

// BeginTestAssetProbe permits an empty reply archive only for a new TEST
// receiver. The caller must also verify the live streams before publishing.
func BeginTestAssetProbe(ctx context.Context, db *sql.DB, expected, prefix, account, binding string, execute bool) (*TestReceiptQuery, error) {
	return beginTestReceiptQuery(ctx, db, expected, prefix, account, binding, execute, true)
}

func beginTestReceiptQuery(ctx context.Context, db *sql.DB, expected, prefix, account, binding string, execute, allowFirst bool) (*TestReceiptQuery, error) {
	if !strings.HasSuffix(expected, "_test") || !strings.HasPrefix(prefix, "relay:test:v1:huaxin:") ||
		account == "" || !validHandoffToken(binding) {
		return nil, ErrLedgerCaptureBinding
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: !execute, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	var locks map[string]bool
	if execute {
		locks = map[string]bool{} // no checkpoint mutation authorized
	}
	v, err := openProfileReview(ctx, tx, expected, locks)
	if err != nil {
		return nil, err
	}
	if execute {
		var held bool
		if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('relay.securities-publisher:' || $1,0))`, account).Scan(&held); err != nil || !held {
			v.Close()
			return nil, ErrLedgerWriterBusy
		}
	}
	reply := prefix + ":reply"
	cp, err := NewRepository(tx).GetStreamCheckpoint(ctx, reply)
	verified := err == nil && cp.Metadata["receive_only"] == true && v.verifyReplyCheckpoint(ctx, reply, binding, cp) == nil
	if allowFirst && errors.Is(err, ErrStreamCheckpointNotFound) && prefix == "relay:test:v1:huaxin:"+account {
		b, e := v.Boundary(ctx, reply)
		verified = e == nil && b.WriterActive && !b.Dedicated && b.Checkpoint == nil && b.ArchiveID == ""
	}
	if !verified || NewRepository(tx).RequireReceiptAccount(ctx, account, "huaxin") != nil {
		v.Close()
		return nil, ErrLedgerCaptureBinding
	}
	return &TestReceiptQuery{ProfileReview: v, stream: prefix + ":cmd.query", account: account, writable: execute}, nil
}

// ReserveArchive takes the same transaction lock as the raw message revision
// trigger. Under repeatable read, locking a row modified since the snapshot
// fails with 40001. Detect that *before* XADD and hold through the archive
// commit so a fast reply cannot advance this account's revision first.
func (q *TestReceiptQuery) ReserveArchive(ctx context.Context) error {
	if !q.writable || q.reserved {
		return ErrInvalidLedgerInput
	}
	var held bool
	if err := q.tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('relay.account-baseline:' || $1,0))`, q.account).Scan(&held); err != nil || !held {
		return ErrLedgerWriterBusy
	}
	var revision int64
	if err := q.tx.QueryRowContext(ctx, `SELECT revision FROM account_baseline_revisions
		WHERE account_id=$1 FOR UPDATE NOWAIT`, q.account).Scan(&revision); err != nil {
		return err
	}
	q.reserved = true
	return nil
}

func (q *TestReceiptQuery) Status(ctx context.Context, messageID string) (CommandStatus, error) {
	return NewRepository(q.tx).GetCommandStatus(ctx, messageID)
}

// A confirmed working order can coexist with a read-only TEST query. It is
// still outstanding for handoff, trial authorization and obligation reports.
func (q *TestReceiptQuery) CommandsBlockQuery(ctx context.Context) (bool, error) {
	return q.unresolvedCommands(ctx, strings.TrimSuffix(q.stream, ":cmd.query"), true)
}

// Validate against the archived wire bytes, not a re-serialization of JSONB.
func (q *TestReceiptQuery) Reply(ctx context.Context, id string) ([]byte, error) {
	var body []byte
	err := q.tx.QueryRowContext(ctx, `SELECT body_text FROM raw_stream_messages
		WHERE stream_key=$1 AND stream_id=$2 AND direction='out' AND stream_role='reply'
		AND account_id=$3 AND parse_error IS NULL AND body=body_text::jsonb`,
		strings.TrimSuffix(q.stream, ":cmd.query")+":reply", id, q.account).Scan(&body)
	return body, err
}

// Look up the original bytes, including prior uses of a key with a different
// message ID. The normal command idempotency lookup covers cmd.trade only.
func (q *TestReceiptQuery) Find(ctx context.Context, request, key string) (id, body string, err error) {
	var valid bool
	err = q.tx.QueryRowContext(ctx, `SELECT stream_id,body_text,
		count(*) OVER ()=1 AND request_id=$2 AND idempotency_key=$3 AND direction='in'
		AND stream_role='cmd.query' AND message_type='command' AND account_id=$4
		AND parse_error IS NULL AND body=body_text::jsonb AND action=body->>'action'
		AND origin_message_id=body->>'message_id' AND request_id=body->>'request_id'
		AND idempotency_key=body->>'idempotency_key'
		FROM raw_stream_messages WHERE stream_key=$1 AND (request_id=$2 OR idempotency_key=$3) LIMIT 1`,
		q.stream, request, key, q.account).Scan(&id, &body, &valid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err == nil && !valid {
		return "", "", ErrLedgerCaptureConflict
	}
	return
}

// Commit only an actual XADD receipt, never a provisional row or an upsert.
// A lost response leaves Redis ahead of the archive and stops the next probe.
func (q *TestReceiptQuery) Record(ctx context.Context, id, action string, ref SourceRef, body string) error {
	switch action {
	case "account.asset.query", "account.positions.query", "order.list.query", "fill.list.query", "fee.list.query":
	default:
		return ErrInvalidLedgerInput
	}
	if !q.writable || !q.reserved ||
		ref.OriginMessageID == "" || ref.RequestID == "" || ref.IdempotencyKey == "" {
		return ErrInvalidLedgerInput
	}
	_, err := q.tx.ExecContext(ctx, `INSERT INTO raw_stream_messages
		(stream_key,stream_id,direction,stream_role,message_type,action,account_id,
		origin_message_id,request_id,correlation_id,idempotency_key,body,body_text,received_at)
		VALUES ($1,$2,'in','cmd.query','command',$3,$4,$5,$6,$7,$8,$9::text::jsonb,$9,clock_timestamp())`,
		q.stream, id, action, q.account, ref.OriginMessageID, ref.RequestID, ref.CorrelationID, ref.IdempotencyKey, body)
	if err != nil {
		return err
	}
	return q.tx.Commit()
}
