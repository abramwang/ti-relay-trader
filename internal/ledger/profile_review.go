package ledger

import (
	"context"
	"database/sql"
	"errors"
)

// BeginProfileReview uses a read-only snapshot. Only BeginProfileBinding
// creates a review with locked cursors that can accept binding metadata.
type ProfileReview struct {
	tx                  *sql.Tx
	name, schema, epoch string
	locked              map[string]bool
}

func BeginProfileReview(ctx context.Context, db *sql.DB, expected string) (*ProfileReview, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	return openProfileReview(ctx, tx, expected, nil)
}

func openProfileReview(ctx context.Context, tx *sql.Tx, expected string, locked map[string]bool) (*ProfileReview, error) {
	r := &ProfileReview{tx: tx, locked: locked}
	err := tx.QueryRowContext(ctx, `SELECT current_database(), current_schema(), epoch
		FROM account_baseline_revision_epoch WHERE singleton AND NOT pg_is_in_recovery()
		AND current_setting('transaction_read_only')::boolean=$1`, locked == nil).Scan(&r.name, &r.schema, &r.epoch)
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

// BeginProfileRead keeps both the ownership check and subsequent queries on
// the same read-only snapshot. A legacy or missing cursor proves no binding.
func (repo *Repository) BeginProfileRead(ctx context.Context, expected, replyStream, binding string) (*ProfileReview, *Repository, error) {
	return repo.BeginProfileGroupRead(ctx, expected, map[string]string{replyStream: binding})
}

// BeginProfileGroupRead checks every distinct reply stream on the same
// repeatable-read snapshot that will supply job reports and accounting rows.
func (repo *Repository) BeginProfileGroupRead(ctx context.Context, expected string, bindings map[string]string) (*ProfileReview, *Repository, error) {
	db, ok := repo.exec.(*sql.DB)
	if !ok || len(bindings) == 0 {
		return nil, nil, ErrLedgerCaptureBinding
	}
	view, err := BeginProfileReview(ctx, db, expected)
	if err != nil {
		return nil, nil, err
	}
	for stream, binding := range bindings {
		if !validHandoffToken(binding) || view.verifyProfileReply(ctx, stream, binding) != nil {
			view.Close()
			return nil, nil, ErrLedgerCaptureBinding
		}
	}
	return view, NewRepository(view.tx), nil
}

func (view *ProfileReview) verifyProfileReply(ctx context.Context, replyStream, binding string) error {
	reader := NewRepository(view.tx)
	cp, err := reader.GetStreamCheckpoint(ctx, replyStream)
	anchor, _ := cp.Metadata["profile_body_sha256"].(string)
	cmp, idErr := CompareCurrentBaselineStreamIDs(cp.LastStreamID, "0")
	if err != nil || cp.Role != "reply" || cp.StreamKey != replyStream || idErr != nil || cmp <= 0 ||
		cp.Metadata["profile_binding_sha256"] != binding || !validHandoffToken(anchor) ||
		checkArchiveAnchor(ctx, view.tx, replyStream, cp.LastStreamID, anchor) != nil {
		return ErrLedgerCaptureBinding
	}
	return nil
}

func (r *ProfileReview) SameLedger(other *ProfileReview) bool {
	return r.name == other.name && r.schema == other.schema && r.epoch == other.epoch
}

type ProfileBoundary struct {
	Checkpoint                                  *StreamCheckpoint
	WriterActive, Dedicated                     bool
	ArchiveID, AccountID, Role, Direction, Body string
	ParseFailed                                 bool
}

// PostgreSQL represents a bigint advisory lock as two unsigned 32-bit parts.
func (r *ProfileReview) lockHeld(ctx context.Context, name string) (bool, error) {
	var held bool
	err := r.tx.QueryRowContext(ctx, `WITH target AS (SELECT hashtextextended($1,0) AS h)
		SELECT EXISTS(SELECT 1 FROM pg_locks,target WHERE locktype='advisory' AND granted AND objsubid=1 AND pid<>pg_backend_pid()
		  AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
		  AND classid::bigint=((h >> 32) & 4294967295) AND objid::bigint=(h & 4294967295))`, name).Scan(&held)
	return held, err
}

func (r *ProfileReview) Publisher(ctx context.Context, account string) (SecuritiesProductionRoute, bool, error) {
	var route SecuritiesProductionRoute
	held, err := r.lockHeld(ctx, "relay.securities-publisher:"+account)
	if err != nil {
		return route, false, err
	}
	installed, err := productionPublisherInstalled(ctx, r.tx)
	if err != nil || !installed {
		return route, held, err
	}
	err = r.tx.QueryRowContext(ctx, `SELECT stream_key,binding_sha256 FROM securities_production_publishers WHERE account_id=$1`, account).Scan(&route.StreamKey, &route.BindingSHA256)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return route, held, err
}

func (r *ProfileReview) Boundary(ctx context.Context, key string) (ProfileBoundary, error) {
	var b ProfileBoundary
	var err error
	b.WriterActive, err = r.lockHeld(ctx, "relay.ledger-writer:"+key)
	if err != nil {
		return b, err
	}
	err = r.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ledger_stream_receivers WHERE stream_key=$1)`, key).Scan(&b.Dedicated)
	if err != nil {
		return b, err
	}
	cp, err := NewRepository(r.tx).GetStreamCheckpoint(ctx, key)
	if err == nil {
		b.Checkpoint = &cp
	} else if !errors.Is(err, ErrStreamCheckpointNotFound) {
		return b, err
	}
	// Find the numeric tail using just the (stream_key, stream_id) index
	// before fetching its envelope. Do not sort the entire heartbeat bodies.
	err = r.tx.QueryRowContext(ctx, `SELECT stream_id,coalesce(account_id,''),stream_role,direction,coalesce(body_text,''),parse_error IS NOT NULL
		FROM raw_stream_messages WHERE stream_key=$1 AND stream_id=(
		SELECT stream_id FROM raw_stream_messages WHERE stream_key=$1
		ORDER BY split_part(stream_id,'-',1)::numeric DESC,split_part(stream_id,'-',2)::numeric DESC LIMIT 1)`, key).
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
