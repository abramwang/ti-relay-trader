package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/traffic"
)

// OrderCondition never enters the OC payload. The client names the version;
// the account reader supplies both the revision evidence and resources.
type OrderCondition struct {
	BaselineID      string `json:"baseline_id"`
	LedgerRevision  string `json:"ledger_revision"`
	PolicyRevision  int64  `json:"policy_revision"`
	FeeRuleID       string `json:"fee_rule_id"`
	FeeRuleVersion  int64  `json:"fee_rule_version"`
	ParentCommandID string `json:"parent_command_id,omitempty"`
}

type ConditionalRegistration struct {
	Request                trading.SubmitOrderRequest
	Environment, GatewayID string
	Condition              OrderCondition
	Revision               CurrentBaselineRevisionEvidence
	// Only the server's verified account window may set this. Nil preserves
	// the explicit single-predecessor contract.
	AccountBasis                          *CurrentBaselineRevisionEvidence
	StartingSellable                      map[string]int64
	Previous                              *ReservationIndex
	closure                               *verifiedClosure
	Buffer                                CashBuffer
	bufferReached                         bool
	flow, confirmedFlow                   *submissionFlow
	usage                                 accountUsage
	extra                                 string
	exposureChanges                       int64
	trafficWarning                        string
	first, registeredRevision, totalDebit string
	BasisValidUntil                       time.Time
	ValidUntil                            time.Time
	Session                               string
	Generation                            int64
	Day, Account, InstrumentType          string
	CashAvailable                         string
	Sellable                              int64
	Order                                 trading.Order
	book, resource, amount, fee           string
}

// CashBuffer is server policy, never an order field. The floor always
// refers to the verified starting cash, not the previous reduced balance.
type CashBuffer struct {
	BasisPoints  int64 `json:"basis_points"`
	MinimumCents int64 `json:"minimum_cents"`
	Enforce      bool  `json:"enforce"`
}

func (b CashBuffer) Valid() bool {
	return b.BasisPoints >= 0 && b.BasisPoints <= 10000 && b.MinimumCents >= 0
}

func (r *ConditionalRegistration) BufferReached() bool { return r != nil && r.bufferReached }

var ErrOrderCondition = errors.New("conditional order requirements not met")

func (r *ConditionalRegistration) TrafficWarning() string { return r.trafficWarning }

// PublishedTraffic is a post-commit projection. A failed observation can
// only force the next full read; it must never change a publication result.
func (r *ConditionalRegistration) PublishedTraffic(ctx context.Context, db *sql.DB, entry string) (traffic.State, bool) {
	if r == nil || r.flow == nil || r.AccountBasis == nil || r.registeredRevision == "" {
		return traffic.State{}, false
	}
	r.confirmedFlow = nil
	before, _ := strconv.ParseInt(r.flow.revision.AccountRevision, 10, 64)
	registered, _ := strconv.ParseInt(r.registeredRevision, 10, 64)
	if registered != before+2 {
		return traffic.State{}, false
	}
	s := traffic.Scope{Environment: r.Environment, Account: r.Account, CounterTradeDate: true, Day: r.Day}
	var at time.Time
	// Adding a duplicate gateway ID on another day could change attribution
	// of a historical cancellation. Rebuild rather than carry that count.
	// Seek the unique physical entry first. A generic plan on all fields
	// can instead scan the account's command history for each publication.
	err := db.QueryRowContext(ctx, `WITH entry AS MATERIALIZED (
		SELECT received_at,account_id,gateway_order_id,origin_message_id,body,action,direction,stream_role,parse_error
		FROM raw_stream_messages WHERE stream_key=$1 AND stream_id=$2)
		SELECT received_at FROM entry WHERE account_id=$3 AND gateway_order_id=$4 AND origin_message_id=$5
		AND body#>>'{payload,trade_date}'=$6 AND action='order.submit' AND direction='in' AND stream_role='cmd.trade' AND parse_error IS NULL
		AND NOT EXISTS (SELECT FROM orders WHERE account_id=$3 AND gateway_order_id=$4 AND trade_date<>$6::text::date)`,
		"relay:test:v1:huaxin:"+r.Account+":cmd.trade", entry, r.Account, r.Order.GatewayOrderID, r.Order.OriginMessageID, r.Day).Scan(&at)
	if err != nil {
		return traffic.State{}, false
	}
	f := *r.flow
	f.window = f.window.PublishedSubmit(s, at)
	if f.window == nil {
		return traffic.State{}, false
	}
	f.active++
	r.confirmedFlow = &f
	return traffic.State{Policy: f.policy, Day: r.Day, Counts: f.window.At(s, at)}, true
}

func (s *SecuritiesCommandStore) validConditional(in SecuritiesCommandIntent, r *ConditionalRegistration) bool {
	return r != nil && r.Environment == s.environment && in.Environment == s.environment && r.Account == in.AccountID &&
		r.GatewayID == r.Account && in.Action == "order.submit" && in.StreamKey == s.conditionalStream(in.AccountID)
}

func (s *SecuritiesCommandStore) RegisterConditional(ctx context.Context, in SecuritiesCommandIntent, r *ConditionalRegistration) (SecuritiesCommandRecord, bool, error) {
	if !s.validConditional(in, r) {
		return SecuritiesCommandRecord{}, false, ErrLedgerCaptureBinding
	}
	return s.register(ctx, in, false, r)
}

// The ordinary-day reader is single-account only. An explicit production
// publisher binding in the same transaction is additionally mandatory.
func (s *SecuritiesCommandStore) conditionalStream(account string) string {
	scope := CurrentBaselineScope{Environment: s.environment, BrokerID: "huaxin", GatewayID: account}
	return currentBaselineStreamPrefix(scope) + ":cmd.trade"
}

// The serial submit contract requires every earlier reservation to be closed.
// Cancellation is evaluated separately against the original order.
const reservationJoin = ` FROM securities_reservations r
 JOIN securities_command_intents i USING(command_id,account_id)
 LEFT JOIN securities_command_publications p USING(command_id,account_id)
 LEFT JOIN orders o ON o.account_id=r.account_id AND o.trade_date=r.trade_date AND o.gateway_order_id=r.gateway_order_id `

const unresolvedCancel = `EXISTS(SELECT FROM securities_command_intents c LEFT JOIN securities_command_publications cp USING(command_id,account_id)
 WHERE c.account_id=r.account_id AND c.action='order.cancel' AND c.body_text::jsonb#>>'{payload,gateway_order_id}'=r.gateway_order_id
 AND cp.command_id IS NULL AND c.command_id>r.command_id)`

// A published cancellation has already consumed traffic, even while the
// broker outcome is pending. It does not release cash or inventory.
const cancelBudgetConsumed = `EXISTS(SELECT FROM raw_stream_messages m WHERE m.account_id=r.account_id AND m.gateway_order_id=r.gateway_order_id
 AND m.stream_key=i.stream_key AND m.direction='in' AND m.stream_role='cmd.trade' AND m.action='order.cancel' AND m.received_at>=i.registered_at)`

const settled = `COALESCE(p.stream_id IS NOT NULL AND NOT ` + unresolvedCancel + ` AND o.is_terminal AND o.leaves_qty=0
 AND ((o.status='filled' AND o.cum_filled_qty=o.order_qty)
 OR (o.status='cancelled' AND o.cum_filled_qty<o.order_qty)
 OR (o.status='rejected' AND o.cum_filled_qty=0))
 AND o.cum_filled_qty=(SELECT COALESCE(sum(f.qty),0) FROM fills f
 WHERE f.account_id=r.account_id AND f.trade_date=r.trade_date AND f.gateway_order_id=r.gateway_order_id),false)`

func CheckReservedOrder(ctx context.Context, q currentBaselineReader, account string) error {
	var blocked bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 `+reservationJoin+` WHERE r.account_id=$1
 AND NOT `+settled+`)`, account).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return fmt.Errorf("%w: outstanding protected order", ErrOrderCondition)
	}
	return nil
}

// CheckReservedCancel runs after replay detection, while the publisher holds
// the account traffic lock. It does not replace the live order/session check.
func (s *SecuritiesCommandStore) CheckReservedCancel(ctx context.Context, scope CurrentBaselineScope, order trading.Order) error {
	if scope.validate() != nil || scope.Environment != s.environment || scope.AccountID != order.AccountID ||
		currentBaselineStreamPrefix(scope)+":cmd.trade" != s.conditionalStream(order.AccountID) ||
		scope.TradeDate != strings.ReplaceAll(order.TradeDate, "-", "") || order.GatewayOrderID == "" {
		return ErrLedgerCaptureBinding
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var open, matched, otherSlots int64
	err = tx.QueryRowContext(ctx, `SELECT count(*),
 count(*) FILTER (WHERE r.gateway_order_id<>$2 AND NOT `+cancelBudgetConsumed+`),
 count(*) FILTER (WHERE
 r.gateway_order_id=$2 AND r.trade_date=$3 AND i.environment=$4 AND i.stream_key=$5
 AND r.counter_session_id=$6 AND r.connection_generation=$7
 AND p.stream_id IS NOT NULL AND NOT `+unresolvedCancel+`
 AND NOT o.is_terminal AND o.status IN ('working','partially_filled') AND o.gateway_status='working'
 AND o.leaves_qty>0 AND o.order_qty>o.cum_filled_qty)
 `+reservationJoin+` WHERE r.account_id=$1 AND NOT `+settled, order.AccountID, order.GatewayOrderID,
		order.TradeDate, scope.Environment, s.conditionalStream(order.AccountID), scope.CounterSessionID, *scope.ConnectionGeneration).Scan(&open, &otherSlots, &matched)
	if err != nil || open == 0 {
		return err
	}
	if matched != 1 {
		return fmt.Errorf("%w: cancellation target does not own a verified reservation", ErrOrderCondition)
	}
	if otherSlots == 0 {
		return nil // ordinary admission already covers the target's own slot
	}
	// Only this cancellation counts against the rolling second. Keep
	// one daily and ratio slot for each other unused reservation.
	flow := traffic.Scope{Environment: scope.Environment, Account: order.AccountID, Day: order.TradeDate, CounterTradeDate: scope.Environment == "test"}
	policy, counts, err := flow.Observe(ctx, tx)
	if err != nil || counts == nil {
		return traffic.ErrUnavailable
	}
	left := policy.Limits.Remaining(*counts)
	if left.Daily <= otherSlots || left.CancelRatio <= otherSlots || left.Second < 1 {
		return fmt.Errorf("%w: insufficient cancellation budget for other open orders", ErrOrderCondition)
	}
	return nil
}

// Compare the closed book before the preceding child to today's closed book
// excluding only that child. Query receipt timestamps and page IDs can change.
func bookFingerprint(ctx context.Context, tx *sql.Tx, account, day, except string) (string, error) {
	var result string
	err := tx.QueryRowContext(ctx, `SELECT encode(sha256(convert_to(jsonb_build_array(
 (SELECT jsonb_agg(jsonb_build_array(gateway_order_id,symbol,exchange,trade_side,business_type,order_qty,limit_price,cum_filled_qty,status)
 ORDER BY gateway_order_id) FROM orders WHERE account_id=$1 AND trade_date=$2 AND gateway_order_id IS DISTINCT FROM $3),
 (SELECT jsonb_agg(jsonb_build_array(fill_id,gateway_order_id,symbol,exchange,trade_side,qty,price)
 ORDER BY fill_id) FROM fills WHERE account_id=$1 AND trade_date=$2 AND gateway_order_id IS DISTINCT FROM $3)
 )::text,'UTF8')),'hex')`, account, day, except).Scan(&result)
	return result, err
}

func (r *ConditionalRegistration) prepare(ctx context.Context, tx *sql.Tx, in SecuritiesCommandIntent) error {
	c, o := r.Condition, r.Order
	// The book, fee and sellable capacity were selected for this request.
	// Neither the outgoing command nor the draft may price a different child.
	var wire struct {
		Payload   trading.SubmitOrderRequest `json:"payload"`
		RequestID string                     `json:"request_id"`
	}
	req := r.Request
	if json.Unmarshal([]byte(in.Body), &wire) != nil || wire.Payload != req || wire.RequestID != o.RequestID ||
		req.AccountID != r.Account || req.TradeDate != r.Day || req.IdempotencyKey != in.IdempotencyKey ||
		req.GatewayOrderID != o.GatewayOrderID || req.ClientOrderID != o.ClientOrderID || strings.TrimSpace(req.BasketID) != o.BasketID ||
		req.Symbol != o.Symbol || req.Exchange != o.Exchange || req.TradeSide != o.TradeSide || req.BusinessType != o.BusinessType ||
		req.OffsetType != o.OffsetType || req.Price != o.LimitPrice || req.Qty != o.OrderQty || o.LeavesQty != o.OrderQty ||
		o.CumFilledQty != 0 || o.IsTerminal || o.Status != trading.OrderStatusCreated {
		return ErrOrderCondition
	}
	if r.Account != in.AccountID || o.AccountID != in.AccountID || o.OriginMessageID != in.MessageID || o.IdempotencyKey != in.IdempotencyKey ||
		o.TradeDate != r.Day || r.Session == "" || r.Generation <= 0 || c.LedgerRevision != r.Revision.AccountRevision ||
		c.BaselineID == "" || !r.Revision.valid() || o.OrderQty <= 0 || (o.TradeSide != "B" && o.TradeSide != "S") ||
		(r.InstrumentType != "stock" && r.InstrumentType != "etf") || !time.Now().Before(r.ValidUntil) {
		return ErrOrderCondition
	}
	// registerIntent holds the baseline locks and has checked all command
	// observers on this transaction. Check the remaining source observers.
	actual, err := readTrackedRevision(ctx, tx, r.Account)
	if err != nil {
		return err
	}
	if actual != r.Revision {
		return ErrCurrentBaselineStale
	}
	usage := accountUsage{cashDebit: "0"}
	if r.AccountBasis != nil {
		r.first, r.registeredRevision, r.totalDebit = "", "", ""
		usage, err = r.accountExposure(ctx, tx)
		r.usage = usage
	} else {
		err = CheckReservedOrder(ctx, tx, r.Account)
	}
	if err != nil {
		return err
	}
	// Match orderflow's day basis: the ordinary simulator uses the verified
	// login date, production retains the Shanghai trading-day clock.
	scope := traffic.Scope{Environment: in.Environment, Account: r.Account, CounterTradeDate: in.Environment == "test", Day: r.Day}
	var policy traffic.Policy
	var n *traffic.Counts
	r.confirmedFlow = nil
	// If any watcher was replaced or the economic proof changed since
	// preflight, also rebuild the attribution of historical cancellations.
	if r.flow != nil && r.flow.reused && (r.Previous == nil || r.Previous.extra != r.extra || r.flow.expectedExposure != r.exposureChanges) {
		r.flow = nil
	}
	if r.flow != nil && r.AccountBasis != nil && r.flow.revision == r.Revision {
		policy, n, err = scope.Recheck(ctx, tx, r.flow.window)
	} else {
		r.flow = nil
		policy, n, err = scope.Observe(ctx, tx)
	}
	if r.AccountBasis != nil && err == nil && n != nil {
		warning, blocked := policy.Limits.Check(*n, false, policy.Paused, 1)
		if blocked != nil {
			return fmt.Errorf("%w：%v", traffic.ErrBlocked, blocked)
		}
		r.trafficWarning = warning
	}
	if err != nil || n == nil || policy.Paused || policy.Revision != c.PolicyRevision ||
		!policy.Limits.CanReserveSubmit(*n, usage.openOrders) {
		return fmt.Errorf("%w: unverified policy or insufficient submission/cancel budget", ErrOrderCondition)
	}
	if r.AccountBasis == nil {
		if err := r.checkParent(ctx, tx); err != nil {
			return err
		}
		r.book, err = bookFingerprint(ctx, tx, r.Account, r.Day, "")
		if err != nil {
			return err
		}
	}
	// Keep decimal fee math in PG; round the required cash up to the next cent.
	if !r.Buffer.Valid() {
		return ErrOrderCondition
	}
	var ok bool
	err = tx.QueryRowContext(ctx, `WITH applicable AS (
 SELECT *, $6::numeric*$7::bigint AS gross FROM performance_fee_rules
 WHERE account_id=$1 AND status='active' AND effective_from<=$2::date AND (effective_to IS NULL OR effective_to>=$2::date)
 AND market=$3 AND instrument_type=$4 AND business_type='S' AND trade_side=$5
 ), costs AS (
 SELECT *,ceil(100*(greatest(gross*commission_rate,minimum_commission)
 +gross*(stamp_duty_rate+transfer_fee_rate+handling_fee_rate+other_rate+estimated_friction_rate)+fixed_fee))/100 AS fee
 FROM applicable), projected AS (
 SELECT *, $13::numeric + CASE WHEN trade_side='S' THEN fee ELSE ceil((gross+fee)*100)/100 END AS debit,
 greatest(ceil($8::numeric*$14::numeric/100),$15::numeric)/100 AS cushion FROM costs)
 SELECT fee::text,(ceil((gross+fee)*100)/100)::text,
 CASE WHEN trade_side='S' THEN NOT $12 OR fee+$13::numeric<=$8::numeric
 ELSE ceil((gross+fee)*100)/100+$13::numeric<=$8::numeric END,rule_id,version,
 debit::text, $12 AND cushion>0 AND debit>greatest(0,$8::numeric-cushion)
 FROM projected WHERE ($12 OR (rule_id=$9 AND version=$10)) AND (SELECT count(*) FROM applicable)=1 AND fee>=0
 AND (clock_timestamp() AT TIME ZONE 'Asia/Shanghai')::date=$2::date AND clock_timestamp()<$11
 AND NOT EXISTS (SELECT FROM fills WHERE account_id=$1 AND trade_date=$2 AND gateway_order_id=$16)`,
		r.Account, r.Day, o.Exchange, r.InstrumentType, o.TradeSide, strconv.FormatFloat(o.LimitPrice, 'f', -1, 64), o.OrderQty, r.CashAvailable, c.FeeRuleID, c.FeeRuleVersion, r.ValidUntil,
		r.AccountBasis != nil, usage.cashDebit, r.Buffer.BasisPoints, r.Buffer.MinimumCents, o.GatewayOrderID).Scan(&r.fee, &r.amount, &ok, &r.Condition.FeeRuleID, &r.Condition.FeeRuleVersion, &r.totalDebit, &r.bufferReached)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: fee, day or version mismatch", ErrOrderCondition)
	}
	if err != nil {
		return err
	}
	used := usage.securities[o.Symbol+"."+string(o.Exchange)].sellableDebit
	if !ok || o.TradeSide == "S" && (r.Sellable < used || o.OrderQty > r.Sellable-used) {
		return fmt.Errorf("%w: insufficient cash or sellable quantity", ErrOrderCondition)
	}
	if r.Buffer.Enforce && r.bufferReached {
		return fmt.Errorf("%w: cash buffer reserved", ErrOrderCondition)
	}
	r.resource = "cash"
	if o.TradeSide == "S" {
		r.resource = "sellable_qty"
		r.amount = strconv.FormatInt(o.OrderQty, 10)
	}
	return nil
}

func (r *ConditionalRegistration) checkParent(ctx context.Context, tx *sql.Tx) error {
	o, c := r.Order, r.Condition
	if o.BasketID == "" {
		return fmt.Errorf("%w: basket_id required", ErrOrderCondition)
	}
	var last, prior, gateway string
	var closed bool
	err := tx.QueryRowContext(ctx, `SELECT r.command_id::text,r.prior_book,r.gateway_order_id,
 r.counter_session_id=$4 AND r.connection_generation=$5 AND `+settled+reservationJoin+`
 WHERE r.account_id=$1 AND r.trade_date=$2 AND i.body_text::jsonb#>>'{payload,basket_id}'=$3
 ORDER BY r.command_id DESC LIMIT 1`, r.Account, r.Day, o.BasketID, r.Session, r.Generation).Scan(&last, &prior, &gateway, &closed)
	if errors.Is(err, sql.ErrNoRows) && c.ParentCommandID == "" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !closed || last != c.ParentCommandID {
		return fmt.Errorf("%w: parent missing, active or superseded", ErrOrderCondition)
	}
	before, err := bookFingerprint(ctx, tx, r.Account, r.Day, gateway)
	if err != nil {
		return err
	}
	if before != prior {
		return fmt.Errorf("%w: unrelated book change", ErrOrderCondition)
	}
	return nil
}

func (r *ConditionalRegistration) save(ctx context.Context, tx *sql.Tx, record SecuritiesCommandRecord) error {
	if err := NewRepository(tx).CreateOrder(ctx, r.Order); err != nil {
		return err
	}
	next, err := revisionValues(ctx, tx, r.Account)
	if err != nil {
		return err
	}
	if next.AccountRevision == r.Revision.AccountRevision || !time.Now().Before(r.ValidUntil) {
		return ErrOrderCondition
	}
	if r.AccountBasis != nil {
		r.registeredRevision = next.AccountRevision
		if r.first == "" {
			r.first = record.ID
		}
	}
	condition, err := r.storedCondition(record.ID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO securities_reservations(command_id,account_id,trade_date,gateway_order_id,
 condition,revision_after,counter_session_id,connection_generation,prior_book,resource,amount,estimated_fee)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, record.ID, r.Account, r.Day, r.Order.GatewayOrderID, string(condition), next.AccountRevision, r.Session, r.Generation, r.book, r.resource, r.amount, r.fee)
	return err
}
