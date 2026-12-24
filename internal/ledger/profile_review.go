package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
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
	if err != nil {
		return ErrLedgerCaptureBinding
	}
	return view.verifyReplyCheckpoint(ctx, replyStream, binding, cp)
}

func (view *ProfileReview) verifyReplyCheckpoint(ctx context.Context, replyStream, binding string, cp StreamCheckpoint) error {
	anchor, _ := cp.Metadata["profile_body_sha256"].(string)
	cmp, idErr := CompareCurrentBaselineStreamIDs(cp.LastStreamID, "0")
	if cp.Role != "reply" || cp.StreamKey != replyStream || idErr != nil || cmp <= 0 ||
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
	b, err := r.Boundaries(ctx, []string{key})
	return b[key], err
}

// Read the live writer locks together and seek each numeric tail on the same
// ledger snapshot. A missing checkpoint and an empty stream are distinct.
func (r *ProfileReview) Boundaries(ctx context.Context, keys []string) (map[string]ProfileBoundary, error) {
	// Keep cardinality identical for custom and generic plans on the order
	// path. PostgreSQL otherwise repeatedly plans the tail seeks for unnest.
	source := "unnest($1::text[])"
	args := []any{keys}
	if len(keys) == 4 {
		source = "(VALUES ($1::text),($2::text),($3::text),($4::text))"
		args = []any{keys[0], keys[1], keys[2], keys[3]}
	}
	rows, err := r.tx.QueryContext(ctx, `WITH target AS (
 SELECT k,hashtextextended('relay.ledger-writer:'||k,0) AS h FROM `+source+` u(k)
), writers AS MATERIALIZED (
 SELECT classid::bigint AS hi,objid::bigint AS lo FROM pg_locks
 WHERE locktype='advisory' AND granted AND objsubid=1 AND pid<>pg_backend_pid()
 AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
)
SELECT k, EXISTS(SELECT 1 FROM writers WHERE hi=((h >> 32) & 4294967295) AND lo=(h & 4294967295)),
 EXISTS(SELECT FROM ledger_stream_receivers WHERE stream_key=k), row_to_json(cp),
 coalesce(m.stream_id,''),coalesce(m.account_id,''),coalesce(m.stream_role,''),coalesce(m.direction,''),
 coalesce(m.body_text,''),m.parse_error IS NOT NULL,m.stream_id IS NULL OR m.stream_id ~ '^[0-9]{1,20}-[0-9]{1,20}$'
FROM target LEFT JOIN stream_checkpoints cp ON cp.stream_key=k
LEFT JOIN LATERAL (
 SELECT stream_id,account_id,stream_role,direction,body_text,parse_error
 FROM raw_stream_messages WHERE stream_key=k
 ORDER BY CASE WHEN stream_id ~ '^[0-9]{1,20}-[0-9]{1,20}$'
 THEN string_to_array(stream_id,'-')::numeric[] END DESC NULLS FIRST LIMIT 1
) m ON true`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]ProfileBoundary, len(keys))
	for rows.Next() {
		var b ProfileBoundary
		var key string
		var cp []byte
		var valid bool
		if err := rows.Scan(&key, &b.WriterActive, &b.Dedicated, &cp, &b.ArchiveID, &b.AccountID, &b.Role, &b.Direction, &b.Body, &b.ParseFailed, &valid); err != nil {
			return nil, err
		}
		if !valid {
			return nil, ErrLedgerCaptureBinding
		}
		if len(cp) != 0 {
			if err := json.Unmarshal(cp, &b.Checkpoint); err != nil {
				return nil, err
			}
		}
		out[key] = b
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) != len(keys) {
		return nil, ErrLedgerCaptureBinding
	}
	return out, nil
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
