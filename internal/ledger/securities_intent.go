package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ti-relay-trader/internal/trading"
)

// Read the original accepted version and derive the current reservation from
// a single consistent observation. No lookup path claims or republishes work.
type ConditionalReceipt struct {
	Action           string                     `json:"action"`
	StreamKey        string                     `json:"stream_key"`
	IdempotencyKey   string                     `json:"idempotency_key"`
	RequestID        string                     `json:"request_id"`
	AccountID        string                     `json:"account_id"`
	CommandID        string                     `json:"command_id"`
	MessageID        string                     `json:"message_id"`
	StreamID         *string                    `json:"stream_id"`
	Acceptance       string                     `json:"acceptance"`
	Publication      string                     `json:"publication"`
	Replayed         bool                       `json:"replayed"`
	AccountManaged   bool                       `json:"account_managed,omitempty"`
	Condition        OrderCondition             `json:"condition"`
	Order            trading.SubmitOrderRequest `json:"order"`
	RevisionBefore   string                     `json:"revision_before"`
	RevisionAfter    string                     `json:"revision_after"`
	CounterSessionID string                     `json:"counter_session_id"`
	Generation       int64                      `json:"connection_generation"`
	Status           string                     `json:"order_status"`
	Filled           int64                      `json:"cum_filled_qty"`
	Reservation      struct {
		ID           string `json:"id"`
		Resource     string `json:"resource"`
		Amount       string `json:"amount"`
		EstimatedFee string `json:"estimated_fee"`
		RemainingQty int64  `json:"remaining_qty"`
		State        string `json:"state"`
		CancelBudget string `json:"cancel_budget"`
	} `json:"reservation"`
}

func (s *SecuritiesCommandStore) lookupIntent(ctx context.Context, tx *sql.Tx, account, key, action string) (SecuritiesCommandRecord, error) {
	var empty SecuritiesCommandRecord
	if !validBaselineText(account) || !validBaselineText(key) {
		return empty, ErrLedgerCaptureBinding
	}
	if err := s.check(ctx, tx); err != nil {
		return empty, err
	}
	stream := s.conditionalStream(account)
	if s.environment == "production" {
		if err := s.matchProductionRoute(ctx, tx, account, stream); err != nil {
			return empty, err
		}
	}
	r, err := scanSecuritiesCommand(tx.QueryRowContext(ctx, securitiesCommandSelect+`WHERE i.account_id=$1 AND i.environment=$3 AND i.action=$4 AND i.idempotency_key=$2`, account, key, s.environment, action))
	if err == nil && r.StreamKey != stream {
		return empty, ErrCurrentBaselineCorrupt
	}
	return r, err
}

// CancelPublication proves the dispatch of one cancellation, never its outcome.
type CancelPublication struct {
	Action          string `json:"action"`
	AccountID       string `json:"account_id"`
	CancelID        string `json:"cancel_id"`
	IdempotencyKey  string `json:"idempotency_key"`
	RequestID       string `json:"request_id"`
	CommandID       string `json:"command_id"`
	SubmitCommandID string `json:"submit_command_id"`
	MessageID       string `json:"message_id"`
	StreamKey       string `json:"stream_key"`
	StreamID        string `json:"stream_id"`
	Publication     string `json:"publication"`
	Replayed        bool   `json:"replayed"`
	Order           struct {
		AccountID      string `json:"account_id"`
		GatewayOrderID string `json:"gateway_order_id"`
		TradeDate      string `json:"trade_date"`
	} `json:"order"`
}

func (s *SecuritiesCommandStore) LookupCancel(ctx context.Context, account, key string) (CancelPublication, error) {
	var v CancelPublication
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return v, err
	}
	defer tx.Rollback()
	r, err := s.lookupIntent(ctx, tx, account, key, "order.cancel")
	if err != nil {
		return v, err
	}
	if r.State != "published" {
		return v, ErrSecuritiesCommandUncertain
	}
	var wire struct {
		Payload   trading.CancelOrderRequest `json:"payload"`
		RequestID string                     `json:"request_id"`
	}
	if json.Unmarshal([]byte(r.Body), &wire) != nil || wire.Payload.AccountID != account || wire.Payload.IdempotencyKey != key ||
		!validBaselineText(wire.RequestID) || !validBaselineText(wire.Payload.CancelID) || !validBaselineText(wire.Payload.GatewayOrderID) {
		return v, ErrCurrentBaselineCorrupt
	}
	// The cancel wire has no date. Bind it to exactly one earlier conditional
	// order and the original command archive, not the current login or day.
	err = tx.QueryRowContext(ctx, `SELECT min(r.command_id)::text,min(r.trade_date)::text`+reservationJoin+`
 JOIN raw_stream_messages m ON m.account_id=r.account_id AND m.gateway_order_id=r.gateway_order_id
 WHERE r.account_id=$1 AND r.gateway_order_id=$2 AND r.command_id<$3::bigint
 AND i.environment=$4 AND i.stream_key=$5 AND i.action='order.submit' AND p.stream_id IS NOT NULL
 AND o.gateway_order_id IS NOT NULL AND m.stream_key=$5 AND m.stream_id=$6 AND m.body_text=$7
 AND m.action='order.cancel' AND m.direction='in' AND m.stream_role='cmd.trade'
 HAVING count(*)=1`, account, wire.Payload.GatewayOrderID, r.ID, r.Environment, r.StreamKey, *r.StreamID, r.Body).Scan(&v.SubmitCommandID, &v.Order.TradeDate)
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrSecuritiesCommandUncertain
	}
	if err != nil {
		return v, err
	}
	v.Action, v.AccountID, v.CancelID, v.IdempotencyKey = r.Action, account, wire.Payload.CancelID, key
	v.RequestID, v.CommandID, v.MessageID = wire.RequestID, r.ID, r.MessageID
	v.StreamKey, v.StreamID, v.Publication, v.Replayed = r.StreamKey, *r.StreamID, r.State, true
	v.Order.AccountID, v.Order.GatewayOrderID = account, wire.Payload.GatewayOrderID
	return v, tx.Commit()
}

func (s *SecuritiesCommandStore) LookupConditional(ctx context.Context, account, key string) (ConditionalReceipt, error) {
	var v ConditionalReceipt
	if !validBaselineText(account) || !validBaselineText(key) {
		return v, ErrLedgerCaptureBinding
	}
	if s.expectedDatabase == "" {
		return v, ErrInvalidLedgerInput
	}
	stream := s.conditionalStream(account)
	var q currentBaselineReader = s.db
	if s.environment == "production" {
		// Keep route verification and receipt on the same production snapshot.
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if err != nil {
			return v, err
		}
		defer tx.Rollback()
		if err = s.matchProductionRoute(ctx, tx, account, stream); err != nil {
			return v, err
		}
		q = tx
	}
	// One snapshot even for a miss. The guard row survives both left joins:
	// missing tracking must never be reported as an unused idempotency key.
	var database string
	var tables, protected int
	var r SecuritiesCommandRecord
	var condition []byte
	var gateway, day string
	var done, cancelled, uncertain bool
	a := &v.Reservation
	err := q.QueryRowContext(ctx, `WITH guard(db,tables,protected) AS (`+commandTrackingSQL+`),
 hit AS MATERIALIZED (
 SELECT i.*,d.dispatched_at,p.published_at,p.stream_id
 FROM securities_command_intents i LEFT JOIN securities_command_dispatches d USING(command_id,account_id)
 LEFT JOIN securities_command_publications p USING(command_id,account_id)
 WHERE i.account_id=$4 AND i.environment=$5 AND i.action='order.submit' AND i.idempotency_key=$6)
 SELECT guard.*,coalesce(c.command_id::text,''),coalesce(c.stream_key,''),coalesce(c.message_id,''),
 coalesce(c.body_text,''),coalesce(c.body_sha256,''),coalesce(c.intent_sha256,''),
 c.dispatched_at,c.published_at,c.stream_id,
 b.condition,coalesce(b.gateway_order_id,''),coalesce(b.trade_date::text,''),coalesce(b.revision_after::text,''),
 coalesce(b.counter_session_id,''),coalesce(b.connection_generation,0),coalesce(b.resource,''),
 coalesce(b.amount::text,''),coalesce(b.estimated_fee::text,''),coalesce(b.status,''),coalesce(b.cum_filled_qty,-1),
 b.done IS TRUE,b.cancelled IS TRUE,b.uncertain IS TRUE,b.managed IS TRUE
 FROM guard LEFT JOIN hit c ON true LEFT JOIN LATERAL (
 SELECT r.*,o.status,o.cum_filled_qty,`+settled+` AS done,`+cancelBudgetConsumed+` AS cancelled,
 `+unresolvedCancel+` AS uncertain,r.prior_book LIKE 'account.v1:%' AS managed
 `+reservationJoin+` WHERE r.command_id=c.command_id AND r.account_id=c.account_id LIMIT 1
 ) b ON true`, intentTable, dispatchTable, publicationTable, account, s.environment, key).Scan(
		&database, &tables, &protected, &r.ID, &r.StreamKey, &r.MessageID, &r.Body, &r.BodySHA256, &r.IntentSHA256,
		&r.DispatchedAt, &r.PublishedAt, &r.StreamID,
		&condition, &gateway, &day, &v.RevisionAfter, &v.CounterSessionID, &v.Generation, &a.Resource, &a.Amount, &a.EstimatedFee,
		&v.Status, &v.Filled, &done, &cancelled, &uncertain, &v.AccountManaged)
	if err != nil {
		return v, err
	}
	ok, err := checkedTracking(s.expectedDatabase, database, tables, protected)
	if err != nil {
		return v, err
	}
	if !ok {
		return v, ErrCurrentBaselineTracking
	}
	if r.ID == "" {
		return v, ErrSecuritiesCommandNotFound
	}
	r.AccountID, r.Environment, r.IdempotencyKey, r.Action = account, s.environment, key, "order.submit"
	r, err = verifiedSecuritiesCommand(r)
	if err != nil || r.StreamKey != stream {
		return v, ErrCurrentBaselineCorrupt
	}
	var wire struct {
		Payload   trading.SubmitOrderRequest `json:"payload"`
		RequestID string                     `json:"request_id"`
	}
	if json.Unmarshal([]byte(r.Body), &wire) != nil || wire.Payload.AccountID != account || wire.Payload.IdempotencyKey != key {
		return v, ErrCurrentBaselineCorrupt
	}
	v.AccountID, v.CommandID, v.MessageID, v.StreamID, v.Publication, v.Order = account, r.ID, r.MessageID, r.StreamID, r.State, wire.Payload
	v.Action, v.StreamKey, v.IdempotencyKey, v.RequestID = r.Action, r.StreamKey, r.IdempotencyKey, wire.RequestID
	if condition == nil || gateway != v.Order.GatewayOrderID || day != v.Order.TradeDate {
		return v, ErrSecuritiesCommandConflict
	}
	if json.Unmarshal(condition, &v.Condition) != nil || v.Filled < 0 || v.Filled > v.Order.Qty {
		return v, ErrCurrentBaselineCorrupt
	}
	v.RevisionBefore, v.Acceptance = v.Condition.LedgerRevision, "accepted"
	a.ID, a.State, a.CancelBudget = "sr-"+r.ID, "held", "reserved"
	a.RemainingQty = v.Order.Qty - v.Filled
	if cancelled {
		a.CancelBudget = "consumed"
	}
	if done {
		a.State, a.RemainingQty = "released", 0
		if !cancelled {
			a.CancelBudget = "released"
		}
	}
	if uncertain || v.Publication != "published" {
		a.State, a.CancelBudget = "unresolved", "unknown"
	}
	return v, nil
}
