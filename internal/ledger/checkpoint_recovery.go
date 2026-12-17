package ledger

import (
	"context"
	"encoding/json"
	"fmt"
)

// Structure updates error identity without advancing the worker's cursor.
func (repo *Repository) StructureStreamCheckpointError(ctx context.Context, checkpoint StreamCheckpoint, active map[string]any) (bool, error) {
	metadata, err := json.Marshal(map[string]any{"active_error": active, "last_error_stream_id": active["stream_id"]})
	if err != nil {
		return false, err
	}
	result, err := repo.exec.ExecContext(ctx, `UPDATE stream_checkpoints
SET metadata = metadata || $4::jsonb, updated_at = now()
WHERE stream_key = $1 AND last_stream_id = $2 AND last_error = $3
AND NOT (metadata ? 'active_error' AND metadata->'active_error' = 'null'::jsonb)`, checkpoint.StreamKey, checkpoint.LastStreamID, checkpoint.LastError, metadata)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (repo *Repository) RecordCheckpointReconciliationAttempt(ctx context.Context, checkpoint StreamCheckpoint, errorID string, report any) (bool, error) {
	metadata, err := json.Marshal(map[string]any{"last_reconciliation_attempt": report})
	if err != nil {
		return false, err
	}
	result, err := repo.exec.ExecContext(ctx, `UPDATE stream_checkpoints
SET metadata = metadata || $5::jsonb, updated_at = now()
WHERE stream_key = $1 AND last_stream_id = $2 AND last_error = $3
AND metadata->'active_error'->>'stream_id' = $4`, checkpoint.StreamKey, checkpoint.LastStreamID, checkpoint.LastError, errorID, metadata)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (repo *Repository) ReadCheckpointReply(ctx context.Context, stream, id string) (json.RawMessage, error) {
	q, err := repo.queryer()
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT body FROM raw_stream_messages
WHERE stream_key = $1 AND stream_id = $2 AND stream_role = 'reply' AND COALESCE(parse_error, '') = ''`, stream, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("archived reply %s/%s not found", stream, id)
	}
	var body json.RawMessage
	err = rows.Scan(&body)
	return body, err
}

// ReadCheckpointOrderEvents only looks up the exact archive keys of the
// selected checkpoints. A missing row is not a zero-quantity rejection.
func (repo *Repository) ReadCheckpointOrderEvents(ctx context.Context, refs []StreamRef) (map[StreamRef]string, error) {
	q, err := repo.queryer()
	if err != nil {
		return nil, err
	}
	keys, ids := make([]string, len(refs)), make([]string, len(refs))
	for i, ref := range refs {
		keys[i], ids[i] = ref.Key, ref.ID
	}
	rows, err := q.QueryContext(ctx, `SELECT r.stream_key, r.stream_id, r.body_text
FROM unnest($1::text[], $2::text[]) AS target(stream_key, stream_id)
JOIN raw_stream_messages r USING (stream_key, stream_id)
WHERE r.direction = 'out' AND r.stream_role = 'event'
  AND r.message_type = 'event' AND r.event_type = 'order.event'
  AND COALESCE(r.parse_error, '') = '' AND octet_length(r.body_text) BETWEEN 1 AND 65536
  AND r.account_id = r.body->'routing'->>'account_id'
  AND r.gateway_order_id = r.body->>'gateway_order_id'`, keys, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[StreamRef]string, len(refs))
	for rows.Next() {
		var ref StreamRef
		var body string
		if err := rows.Scan(&ref.Key, &ref.ID, &body); err != nil {
			return nil, err
		}
		out[ref] = body
	}
	return out, rows.Err()
}

// Recovery changes health metadata only; the cursor and historical error remain intact.
func (repo *Repository) RecoverStreamCheckpoint(ctx context.Context, stream, cursor, lastError string, evidence map[string]any) (bool, error) {
	fields := map[string]any{"active_error": nil, "last_recovered_error": evidence}
	if evidence["recovery_source"] == "cross_session_full_readonly_reconciliation" {
		fields["last_reconciliation_attempt"] = map[string]any{"account_id": evidence["account_id"], "status": "recovered", "evidence": evidence}
	}
	metadata, err := json.Marshal(fields)
	if err != nil {
		return false, err
	}
	result, err := repo.exec.ExecContext(ctx, `UPDATE stream_checkpoints
SET metadata = metadata || $4::jsonb, updated_at = now()
WHERE stream_key = $1 AND last_stream_id = $2 AND last_error = $3
AND NOT (metadata ? 'active_error' AND metadata->'active_error' = 'null'::jsonb)`, stream, cursor, lastError, metadata)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (repo *Repository) CheckpointRecoveryBlocked(ctx context.Context, account string) (bool, error) {
	return repo.checkpointRecoveryBlocked(ctx, account, "", false)
}

func (repo *Repository) CheckpointReconciliationBlocked(ctx context.Context, account, session string) (bool, error) {
	return repo.checkpointRecoveryBlocked(ctx, account, session, true)
}

func (repo *Repository) checkpointRecoveryBlocked(ctx context.Context, account, session string, includeActiveOrders bool) (bool, error) {
	q, err := repo.queryer()
	if err != nil {
		return true, err
	}
	sqlText := `SELECT EXISTS (
SELECT 1 FROM raw_stream_messages WHERE account_id = $1
AND code = 'COMMAND_OUTCOME_UNKNOWN'
) OR EXISTS (
SELECT 1 FROM reconciliation_breaks WHERE account_id = $1 AND status = 'open'
)`
	args := []any{account}
	if includeActiveOrders {
		sqlText += ` OR EXISTS (SELECT 1 FROM orders o WHERE o.account_id = $1
AND NOT o.is_terminal AND NOT EXISTS (` + validTestOrderResolutionSQL + `))`
		args = append(args, session)
	}
	rows, err := q.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return true, err
	}
	defer rows.Close()
	if !rows.Next() {
		return true, rows.Err()
	}
	var blocked bool
	err = rows.Scan(&blocked)
	return blocked, err
}
