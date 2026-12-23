package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// CheckIsolatedRejection uses the full external identity, not the display
// check code or a broker order number that can recur across sessions.
func CheckIsolatedRejection(ctx context.Context, tx *sql.Tx, ref StreamRef, account, day, order string) error {
	var isolated bool
	err := tx.QueryRowContext(ctx, `SELECT
 EXISTS (SELECT FROM raw_stream_messages WHERE stream_key=$1 AND stream_id=$2
   AND account_id=$3 AND gateway_order_id=$5 AND body_text::jsonb=body
   AND (coalesce(origin_message_id,'')='' OR origin_message_id=body->>'message_id')
   AND coalesce(request_id,'')='')
 AND NOT EXISTS (SELECT FROM raw_stream_messages WHERE account_id=$3 AND gateway_order_id=$5
   AND (stream_key,stream_id)<>($1,$2))
 AND NOT EXISTS (SELECT FROM raw_stream_messages WHERE account_id=$3 AND stream_role='cmd.trade' AND direction='in'
   AND received_at >= ($4::date::timestamp AT TIME ZONE 'Asia/Shanghai')
   AND received_at < (($4::date + 1)::timestamp AT TIME ZONE 'Asia/Shanghai')
   AND (parse_error IS NOT NULL OR body#>>'{payload,gateway_order_id}'=$5
     OR body#>'{payload,orders}' @> jsonb_build_array(jsonb_build_object('gateway_order_id',$5::text))))
 AND NOT EXISTS (SELECT FROM orders WHERE account_id=$3 AND trade_date=$4 AND gateway_order_id=$5)
 AND NOT EXISTS (SELECT FROM order_events WHERE account_id=$3 AND trade_date=$4 AND gateway_order_id=$5)
 AND NOT EXISTS (SELECT FROM fills WHERE account_id=$3 AND trade_date=$4 AND gateway_order_id=$5)
 AND NOT EXISTS (SELECT FROM cash_ledger WHERE account_id=$3 AND trade_date=$4 AND gateway_order_id=$5)
 AND NOT EXISTS (SELECT FROM etf_component_transfers WHERE account_id=$3 AND trade_date=$4 AND gateway_order_id=$5)
 AND NOT EXISTS (SELECT FROM order_cancel_attempts WHERE account_id=$3 AND trade_date=$4 AND gateway_order_id=$5)
 AND NOT EXISTS (SELECT FROM reconciliation_breaks WHERE account_id=$3 AND status='open' AND object_id=$5)`,
		ref.Key, ref.ID, account, day, order).Scan(&isolated)
	if err != nil {
		return err
	}
	if !isolated {
		return fmt.Errorf("rejection archive unverified or related activity present")
	}
	return nil
}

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
