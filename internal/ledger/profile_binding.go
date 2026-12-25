package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
)

// Always check the whole gateway, even when a legacy reader only requests
// one unused role. No zero checkpoint is created for an unused stream.
func profileKeys(prefixes []string) []string {
	var keys []string
	for _, prefix := range prefixes {
		for _, role := range []string{"reply", "event", "hb", "dlq"} {
			keys = append(keys, prefix+":"+role)
		}
	}
	sort.Strings(keys)
	return keys
}

func checkUnboundPrefixes(ctx context.Context, q currentBaselineReader, prefixes []string) error {
	var bound bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM stream_checkpoints WHERE stream_key=ANY($1)
		AND metadata ?| ARRAY['profile_binding_sha256','profile_body_sha256'])`, profileKeys(prefixes)).Scan(&bound)
	if err != nil {
		return err
	}
	if bound {
		return ErrLedgerCaptureBinding
	}
	return nil
}

func (w *LedgerStreamWriter) CheckUnboundPrefixes(ctx context.Context, prefixes []string) error {
	return checkUnboundPrefixes(ctx, w.conn, prefixes)
}

// Lock all senders and all four output roles before reading the boundary.
// READ COMMITTED prevents the initial lock statement from pinning a snapshot
// older than the final commit of a writer which has just stopped.
func BeginProfileBinding(ctx context.Context, db *sql.DB, expected string, accounts, prefixes []string) (*ProfileReview, error) {
	keys := profileKeys(prefixes)
	if len(accounts) == 0 || len(keys) == 0 || len(keys) > 128 {
		return nil, ErrInvalidLedgerInput
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*ProfileReview, error) { tx.Rollback(); return nil, err }
	for _, account := range accounts {
		var held bool
		if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('relay.securities-publisher:' || $1,0))`, account).Scan(&held); err != nil {
			return fail(err)
		}
		if !held {
			return fail(ErrLedgerWriterBusy)
		}
	}
	locked := make(map[string]bool, len(keys))
	for _, key := range keys {
		if err := lockLedgerStreamTransition(ctx, tx, key); err != nil {
			return fail(err)
		}
		locked[key] = true
	}
	if _, err := tx.ExecContext(ctx, `SELECT stream_key FROM stream_checkpoints WHERE stream_key=ANY($1) FOR UPDATE NOWAIT`, keys); err != nil {
		return fail(err)
	}
	return openProfileReview(ctx, tx, expected, locked)
}

func (r *ProfileReview) IdentityDigest() string {
	raw, _ := json.Marshal([]string{r.name, r.schema, r.epoch})
	return baselineHash(raw)
}

// Bind only existing, clean cursors. Do not use the normal checkpoint upsert:
// it advances time, accrues processed counts and replaces metadata.
func (r *ProfileReview) BindCheckpoint(ctx context.Context, key, id, binding, digest string) error {
	return r.bindCheckpoint(ctx, key, id, binding, digest, false)
}

// The legacy batch rejection remains an active error. Only the receipt-only
// TEST binding can carry it forward, never a normal handoff or recovery.
func (r *ProfileReview) KnownBatchRejection(ctx context.Context, cp StreamCheckpoint) bool {
	active, _ := cp.Metadata["active_error"].(map[string]any)
	id, _ := active["stream_id"].(string)
	if !strings.HasSuffix(r.name, "_test") || !strings.HasPrefix(cp.StreamKey, "relay:test:v1:huaxin:") ||
		cp.Role != "reply" || cp.LastError == "" || cp.ErrorCount <= 0 || active["code"] != "BROKER_NOT_READY" ||
		active["action"] != "order.batch.submit" || id == "" || cp.Metadata["last_error_stream_id"] != id {
		return false
	}
	var verified bool
	err := r.tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM raw_stream_messages r JOIN raw_stream_messages c
		ON c.stream_key=$3 AND c.account_id=r.account_id AND c.body->>'message_id'=r.origin_message_id
		AND c.action=r.action AND c.direction='in' AND c.parse_error IS NULL
		WHERE r.stream_key=$1 AND r.stream_id=$2 AND r.direction='out' AND r.parse_error IS NULL
		AND r.action='order.batch.submit' AND r.status='rejected' AND r.code='BROKER_NOT_READY'
		AND r.body->>'origin_message_id'=r.origin_message_id AND r.body->>'status'=r.status AND r.body->>'code'=r.code
	) `, cp.StreamKey, id, strings.TrimSuffix(cp.StreamKey, ":reply")+":cmd.trade").Scan(&verified)
	return err == nil && verified
}

func (r *ProfileReview) BindTestReceipt(ctx context.Context, key, id, binding, digest string) error {
	if !strings.HasSuffix(r.name, "_test") || !strings.HasPrefix(key, "relay:test:v1:huaxin:") {
		return ErrLedgerCaptureBinding
	}
	cp, err := NewRepository(r.tx).GetStreamCheckpoint(ctx, key)
	if err != nil || cp.LastStreamID != id {
		return ErrLedgerCaptureBinding
	}
	if _, active := cp.Metadata["active_error"]; (cp.LastError != "" || cp.ErrorCount != 0 || active) && !r.KnownBatchRejection(ctx, cp) {
		return ErrLedgerCaptureBinding
	}
	return r.bindCheckpoint(ctx, key, id, binding, digest, true)
}

func (r *ProfileReview) bindCheckpoint(ctx context.Context, key, id, binding, digest string, receiveOnly bool) error {
	if !r.locked[key] || !validHandoffToken(binding) || !validHandoffToken(digest) {
		return ErrLedgerCaptureBinding
	}
	result, err := r.tx.ExecContext(ctx, `UPDATE stream_checkpoints SET metadata=metadata ||
		jsonb_build_object('profile_binding_sha256',$3::text,'profile_body_sha256',$4::text) ||
		CASE WHEN $5 THEN '{"receive_only":true}'::jsonb ELSE '{}'::jsonb END, updated_at=clock_timestamp()
		WHERE stream_key=$1 AND last_stream_id=$2 AND ($5 OR (last_error='' AND error_count=0 AND NOT metadata ? 'active_error'))
		AND jsonb_typeof(metadata)='object'
		AND NOT (metadata ?| ARRAY['profile_binding_sha256','profile_body_sha256','receive_only'])
		AND EXISTS(SELECT 1 FROM raw_stream_messages WHERE stream_key=$1 AND stream_id=$2
			AND encode(sha256(convert_to(body_text,'UTF8')), 'hex')=$4)`, key, id, binding, digest, receiveOnly)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return ErrLedgerCaptureConflict
	}
	return nil
}

func (r *ProfileReview) CommitBinding() error {
	if len(r.locked) == 0 {
		return ErrLedgerCaptureBinding
	}
	return r.tx.Commit()
}

func (r *ProfileReview) HasOpenOrders(ctx context.Context, account string) (bool, error) {
	var active bool
	err := r.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM orders WHERE account_id=$1 AND NOT is_terminal)`, account).Scan(&active)
	return active, err
}

// An empty PEL proves neither a query result nor a trade outcome. Treat
// missing final evidence as unresolved, never as permission to resend.
func (r *ProfileReview) UnresolvedCommands(ctx context.Context, prefix string) (bool, error) {
	return r.unresolvedCommands(ctx, prefix, false)
}

func (r *ProfileReview) unresolvedCommands(ctx context.Context, prefix string, allowWorkingSubmit bool) (bool, error) {
	var unresolved bool
	err := r.tx.QueryRowContext(ctx, `SELECT EXISTS(`+unresolvedCommandRows+`)`, prefix, allowWorkingSubmit).Scan(&unresolved)
	return unresolved, err
}

// Use exactly the same unresolved rows for the gate and the read-only
// breakdown. Only an explicit query preflight may set $2 (allow working).
// Materialize just the command projection once. Otherwise an inlined batch
// payload can be decoded again for each order in the terminal evidence join.
const unresolvedCommandRows = `WITH commands AS MATERIALIZED (
		SELECT account_id, received_at, stream_role, action, body->>'message_id' AS message_id,
			CASE WHEN action='order.batch.submit' THEN body->'payload'->'orders'
				ELSE jsonb_build_array(body->'payload') END AS targets
		FROM raw_stream_messages WHERE stream_key IN ($1||':cmd.query',$1||':cmd.trade')
	), working_submits AS (
		-- Query-only evidence. Neither a local draft nor an accepted receipt
		-- alone proves that the counter is working this order.
		SELECT o.account_id, o.origin_message_id, o.gateway_order_id
		FROM orders o
		JOIN order_events e USING (account_id, trade_date, gateway_order_id, origin_message_id)
		JOIN raw_stream_messages m ON m.stream_key=e.stream_key AND m.stream_id=e.stream_id
		WHERE $2 AND e.stream_key=$1||':event' AND e.gateway_status='working' AND NOT e.is_terminal
		  AND o.status IN ('working','partially_filled') AND o.gateway_status='working' AND NOT o.is_terminal
		  AND o.leaves_qty>0 AND o.order_id>0
		  AND m.account_id=o.account_id AND m.origin_message_id=o.origin_message_id AND m.parse_error IS NULL
		  AND m.stream_role='event' AND m.direction='out' AND m.event_type='order.event'
		  AND m.body#>>'{payload,gateway_order_id}'=o.gateway_order_id
		  AND m.body#>>'{payload,order_id}'=o.order_id::text
		  AND m.body#>>'{payload,gateway_status}'='working' AND m.body#>'{payload,is_terminal}'='false'::jsonb
	), confirmed_cancels AS (
		-- The first receipt may require reconciliation. A later cancel event
		-- settles the attempt, not the order: require both event chains.
		SELECT a.account_id,a.attempt_id,a.gateway_order_id,a.order_id,a.order_stream_id
		FROM order_cancel_attempts a
		JOIN raw_stream_messages e ON e.stream_key=a.stream_key AND e.stream_id=a.stream_id
		JOIN orders o ON o.account_id=a.account_id AND o.trade_date=a.trade_date AND o.gateway_order_id=a.gateway_order_id
		JOIN order_events t ON t.account_id=a.account_id AND t.trade_date=a.trade_date AND t.gateway_order_id=a.gateway_order_id
		JOIN raw_stream_messages m ON m.stream_key=t.stream_key AND m.stream_id=t.stream_id
		WHERE a.stream_key=$1||':event' AND a.attempt_id=a.origin_message_id
		  AND a.status='accepted' AND a.code='OK' AND NOT a.reconciliation_required
		  AND a.order_id>0 AND a.order_stream_id<>'' AND a.gateway_order_id<>''
		  AND e.stream_role='event' AND e.direction='out' AND e.message_type='event'
		  AND e.account_id=a.account_id AND e.origin_message_id=a.attempt_id AND e.parse_error IS NULL
		  AND e.body->>'origin_message_id'=a.attempt_id AND e.event_type='order.cancel.event'
		  AND e.body->>'event_name'='order.cancel.accepted' AND e.body#>>'{payload,cancel_status}'='accepted'
		  AND e.body#>>'{payload,code}'='OK' AND e.body#>'{payload,reconciliation_required}'='false'::jsonb
		  AND o.order_id=a.order_id AND o.order_stream_id=a.order_stream_id
		  AND o.is_terminal AND o.status='cancelled' AND t.is_terminal AND t.status='cancelled'
		  AND t.stream_key=a.stream_key AND m.account_id=a.account_id AND m.parse_error IS NULL
		  AND m.stream_role='event' AND m.direction='out' AND m.message_type='event'
		  AND m.event_type='order.event' AND m.body#>'{payload,is_terminal}'='true'::jsonb
		  AND e.body#>>'{payload,gateway_order_id}'=a.gateway_order_id AND m.body#>>'{payload,gateway_order_id}'=a.gateway_order_id
		  AND e.body#>>'{payload,order_id}'=a.order_id::text AND m.body#>>'{payload,order_id}'=a.order_id::text
		  AND e.body#>>'{payload,order_stream_id}'=a.order_stream_id AND m.body#>>'{payload,order_stream_id}'=a.order_stream_id
	)
	SELECT c.account_id,c.received_at,c.stream_role,c.action,c.message_id FROM commands c WHERE NOT EXISTS (
			SELECT 1 FROM raw_stream_messages r WHERE r.stream_key=$1||':reply'
			AND r.account_id=c.account_id AND r.action=c.action AND r.parse_error IS NULL
			AND r.origin_message_id=c.message_id AND r.body->>'origin_message_id'=r.origin_message_id
			-- Exclude intermediate pages before fetching their large JSON bodies.
			AND r.status IN ('accepted','completed','failed','rejected') AND r.status=r.body->>'status'
			AND coalesce(r.body->>'code','') NOT IN ('COMMAND_OUTCOME_UNKNOWN','CANCEL_RESPONSE_TIMEOUT')
			AND coalesce(r.body#>>'{payload,code}','') NOT IN ('COMMAND_OUTCOME_UNKNOWN','CANCEL_RESPONSE_TIMEOUT')
			AND (coalesce(r.body#>>'{payload,reconciliation_required}','false')='false' OR (
				c.stream_role='cmd.trade' AND c.action='order.cancel' AND r.status='accepted'
				AND r.body->>'result_type'='order_action_receipt' AND r.code='OK'
				AND r.body->>'code'='OK' AND r.body#>>'{payload,code}'='OK'
				AND r.body#>>'{payload,cancel_status}'='accepted' AND r.body#>'{payload,reconciliation_required}'='true'::jsonb
				AND EXISTS (SELECT 1 FROM confirmed_cancels a WHERE a.account_id=c.account_id AND a.attempt_id=c.message_id
					AND a.gateway_order_id=c.targets#>>'{0,gateway_order_id}' AND a.gateway_order_id=r.body#>>'{payload,gateway_order_id}'
					AND a.order_id::text=r.body#>>'{payload,order_id}' AND a.order_stream_id=r.body#>>'{payload,order_stream_id}')))
			AND (r.status IN ('failed','rejected') OR
				(c.stream_role='cmd.query' AND r.status='completed' AND r.body->'chunk'->'is_last'='true'::jsonb)
				OR (c.stream_role='cmd.trade' AND c.action='order.submit' AND r.status IN ('accepted','completed')
					AND r.code='OK' AND r.body->>'code'='OK' AND r.body->>'result_type'='order_action_receipt'
					AND EXISTS (SELECT 1 FROM working_submits w WHERE w.account_id=c.account_id
						AND w.origin_message_id=c.message_id AND w.gateway_order_id=c.targets#>>'{0,gateway_order_id}'
						AND w.gateway_order_id=r.body#>>'{payload,gateway_order_id}'))
				OR (c.stream_role='cmd.trade' AND r.status IN ('accepted','completed')
					AND jsonb_array_length(c.targets)>0
					AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(c.targets) t WHERE NOT EXISTS (
						SELECT 1 FROM orders o WHERE o.account_id=c.account_id AND o.is_terminal
						AND o.gateway_order_id=t->>'gateway_order_id'
						AND (o.origin_message_id=c.message_id OR c.action='order.cancel')))))
		)`

// Compare the retained history in numeric Redis ID order, in bounded pages.
// The callback only reads Redis and never needs a second query on this tx.
func (r *ProfileReview) CompareHistory(ctx context.Context, key, role, direction string, visit func(string, string, string) error) (int64, error) {
	rows, err := r.tx.QueryContext(ctx, `SELECT stream_id,coalesce(account_id,''),coalesce(encode(sha256(convert_to(body_text,'UTF8')),'hex'),''),
		stream_role=$2 AND direction=$3 AND parse_error IS NULL AND body=body_text::jsonb
		AND (direction<>'in' OR action=body->>'action')
		FROM raw_stream_messages WHERE stream_key=$1
		ORDER BY split_part(stream_id,'-',1)::numeric,split_part(stream_id,'-',2)::numeric`, key, role, direction)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var total int64
	for rows.Next() {
		var id, account, hash string
		var valid bool
		if err := rows.Scan(&id, &account, &hash, &valid); err != nil {
			return total, err
		}
		if !valid || !validHandoffToken(hash) {
			return total, ErrLedgerCaptureBinding
		}
		if err := visit(id, account, hash); err != nil {
			return total, err
		}
		total++
	}
	return total, rows.Err()
}
