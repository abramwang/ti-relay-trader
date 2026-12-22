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

func (s *SecuritiesCommandStore) LookupConditional(ctx context.Context, account, key string) (ConditionalReceipt, error) {
	var v ConditionalReceipt
	if !validBaselineText(account) || !validBaselineText(key) {
		return v, ErrLedgerCaptureBinding
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return v, err
	}
	defer tx.Rollback()
	if err = s.check(ctx, tx); err != nil {
		return v, err
	}
	stream := s.conditionalStream(account)
	if s.environment == "production" {
		if err = s.matchProductionRoute(ctx, tx, account, stream); err != nil {
			return v, err
		}
	}
	r, err := scanSecuritiesCommand(tx.QueryRowContext(ctx, securitiesCommandSelect+`WHERE i.account_id=$1 AND i.environment=$3 AND i.action='order.submit' AND i.idempotency_key=$2`, account, key, s.environment))
	if err != nil {
		return v, err
	}
	var wire struct {
		Payload   trading.SubmitOrderRequest `json:"payload"`
		RequestID string                     `json:"request_id"`
	}
	if r.StreamKey != stream || json.Unmarshal([]byte(r.Body), &wire) != nil || wire.Payload.AccountID != account || wire.Payload.IdempotencyKey != key {
		return v, ErrCurrentBaselineCorrupt
	}
	v.AccountID, v.CommandID, v.MessageID, v.StreamID, v.Publication, v.Order = account, r.ID, r.MessageID, r.StreamID, r.State, wire.Payload
	v.Action, v.StreamKey, v.IdempotencyKey, v.RequestID = r.Action, r.StreamKey, r.IdempotencyKey, wire.RequestID
	var condition []byte
	var done, cancelled, uncertain bool
	a := &v.Reservation
	err = tx.QueryRowContext(ctx, `SELECT r.condition,r.revision_after::text,r.counter_session_id,r.connection_generation,r.resource,
 r.amount::text,r.estimated_fee::text,o.status,o.cum_filled_qty,`+settled+`,
 EXISTS(SELECT FROM raw_stream_messages m WHERE m.account_id=r.account_id AND m.gateway_order_id=r.gateway_order_id
 AND m.direction='in' AND m.stream_role='cmd.trade' AND m.action='order.cancel' AND m.received_at>=i.registered_at),
 `+unresolvedCancel+reservationJoin+` WHERE r.command_id=$1 AND r.account_id=$2 AND r.gateway_order_id=$3 AND r.trade_date=$4`, r.ID, account, v.Order.GatewayOrderID, v.Order.TradeDate).Scan(
		&condition, &v.RevisionAfter, &v.CounterSessionID, &v.Generation, &a.Resource, &a.Amount, &a.EstimatedFee, &v.Status, &v.Filled, &done, &cancelled, &uncertain)
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrSecuritiesCommandConflict
	}
	if err != nil {
		return v, err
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
	return v, tx.Commit()
}
