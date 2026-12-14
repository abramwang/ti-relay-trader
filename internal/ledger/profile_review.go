package ledger

import (
	"context"
	"database/sql"
	"errors"
)

// ProfileReview only exposes observations from one read-only snapshot. It never
// takes a writer lock, registers a receiver or upgrades a legacy checkpoint.
type ProfileReview struct {
	tx                  *sql.Tx
	name, schema, epoch string
}

func BeginProfileReview(ctx context.Context, db *sql.DB, expected string) (*ProfileReview, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	r := &ProfileReview{tx: tx}
	err = tx.QueryRowContext(ctx, `SELECT current_database(), current_schema(), epoch
		FROM account_baseline_revision_epoch WHERE singleton AND NOT pg_is_in_recovery()
		AND current_setting('transaction_read_only')='on'`).Scan(&r.name, &r.schema, &r.epoch)
	if err != nil || r.name != expected || r.epoch == "" {
		tx.Rollback()
		return nil, ErrLedgerCaptureBinding
	}
	if installed, err := securitiesCommandTracking(ctx, tx); err != nil || !installed {
		tx.Rollback()
		return nil, ErrCurrentBaselineTracking
	}
	return r, nil
}

func (r *ProfileReview) Close() { _ = r.tx.Rollback() }

func (r *ProfileReview) SameLedger(other *ProfileReview) bool {
	return r.name == other.name && r.schema == other.schema && r.epoch == other.epoch
}

type ProfileBoundary struct {
	Checkpoint                                  *StreamCheckpoint
	WriterActive, Dedicated                     bool
	ArchiveID, AccountID, Role, Direction, Body string
	ParseFailed                                 bool
}

// postgres represents a bigint advisory lock as two unsigned 32-bit parts.
// Observe the lock used by AcquireStreamWriter without contending with it.
func (r *ProfileReview) Boundary(ctx context.Context, key string) (ProfileBoundary, error) {
	var b ProfileBoundary
	err := r.tx.QueryRowContext(ctx, `WITH target AS (SELECT hashtextextended('relay.ledger-writer:' || $1,0) AS h)
		SELECT EXISTS(SELECT 1 FROM pg_locks,target WHERE locktype='advisory' AND granted AND objsubid=1
		  AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
		  AND classid::bigint=((h >> 32) & 4294967295) AND objid::bigint=(h & 4294967295)),
		  EXISTS(SELECT 1 FROM ledger_stream_receivers WHERE stream_key=$1)`, key).Scan(&b.WriterActive, &b.Dedicated)
	if err != nil {
		return b, err
	}
	cp, err := NewRepository(r.tx).GetStreamCheckpoint(ctx, key)
	if err == nil {
		b.Checkpoint = &cp
	} else if !errors.Is(err, ErrStreamCheckpointNotFound) {
		return b, err
	}
	err = r.tx.QueryRowContext(ctx, `SELECT stream_id,coalesce(account_id,''),stream_role,direction,coalesce(body_text,''),parse_error IS NOT NULL
		FROM raw_stream_messages WHERE stream_key=$1
		ORDER BY split_part(stream_id,'-',1)::numeric DESC,split_part(stream_id,'-',2)::numeric DESC LIMIT 1`, key).
		Scan(&b.ArchiveID, &b.AccountID, &b.Role, &b.Direction, &b.Body, &b.ParseFailed)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return b, err
}

// A heartbeat proves no native funds identity. Only examine an actual asset
// result, preserving its bytes for the same routing validator as the worker.
func (r *ProfileReview) LatestAsset(ctx context.Context, key, account string) (id, body string, err error) {
	err = r.tx.QueryRowContext(ctx, `SELECT stream_id, CASE WHEN parse_error IS NULL THEN coalesce(body_text,'') ELSE '' END FROM raw_stream_messages
		WHERE stream_key=$1 AND account_id=$2 AND direction='out' AND stream_role='reply'
		AND action='account.asset.query' AND status='completed' AND body->>'result_type'='asset_page'
		ORDER BY split_part(stream_id,'-',1)::numeric DESC,split_part(stream_id,'-',2)::numeric DESC LIMIT 1`, key, account).Scan(&id, &body)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return
}

func (r *ProfileReview) Unpublished(ctx context.Context, account string) (int, error) {
	var n int
	err := r.tx.QueryRowContext(ctx, `SELECT count(*) FROM securities_command_intents i
		WHERE i.account_id=$1 AND NOT EXISTS (SELECT 1 FROM securities_command_publications p
		WHERE p.command_id=i.command_id AND p.account_id=i.account_id)`, account).Scan(&n)
	return n, err
}
