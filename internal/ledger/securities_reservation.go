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
	Request                      trading.SubmitOrderRequest
	Environment, GatewayID       string
	Condition                    OrderCondition
	Revision                     CurrentBaselineRevisionEvidence
	ValidUntil                   time.Time
	Session                      string
	Generation                   int64
	Day, Account, InstrumentType string
	CashAvailable                string
	Sellable                     int64
	Order                        trading.Order
	book, resource, amount, fee  string
}

var ErrOrderCondition = errors.New("conditional order requirements not met")

func (s *SecuritiesCommandStore) RegisterConditional(ctx context.Context, in SecuritiesCommandIntent, r *ConditionalRegistration) (SecuritiesCommandRecord, bool, error) {
	if r == nil || r.Environment != s.environment || in.Environment != s.environment || r.Account != in.AccountID ||
		r.GatewayID != r.Account || in.Action != "order.submit" || in.StreamKey != s.conditionalStream(in.AccountID) {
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

// A single protected child owns this account until a proven terminal outcome.
// Only its own cancellation can spend the reserved last daily/cancel slot.
const reservationJoin = ` FROM securities_reservations r
 JOIN securities_command_intents i USING(command_id,account_id)
 LEFT JOIN securities_command_publications p USING(command_id,account_id)
 LEFT JOIN orders o ON o.account_id=r.account_id AND o.trade_date=r.trade_date AND o.gateway_order_id=r.gateway_order_id `

const unresolvedCancel = `EXISTS(SELECT FROM securities_command_intents c LEFT JOIN securities_command_publications cp USING(command_id,account_id)
 WHERE c.account_id=r.account_id AND c.action='order.cancel' AND c.body_text::jsonb#>>'{payload,gateway_order_id}'=r.gateway_order_id
 AND cp.command_id IS NULL AND c.command_id>r.command_id)`

const settled = `COALESCE(p.stream_id IS NOT NULL AND NOT ` + unresolvedCancel + ` AND o.is_terminal AND o.leaves_qty=0
 AND ((o.status='filled' AND o.cum_filled_qty=o.order_qty)
 OR (o.status='cancelled' AND o.cum_filled_qty<o.order_qty)
 OR (o.status='rejected' AND o.cum_filled_qty=0))
 AND o.cum_filled_qty=(SELECT COALESCE(sum(f.qty),0) FROM fills f
 WHERE f.account_id=r.account_id AND f.trade_date=r.trade_date AND f.gateway_order_id=r.gateway_order_id),false)`

func CheckReservedOrder(ctx context.Context, q currentBaselineReader, account, cancelTarget string) error {
	var blocked bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 `+reservationJoin+` WHERE r.account_id=$1
 AND r.gateway_order_id<>$2 AND NOT `+settled+`)`, account, cancelTarget).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return fmt.Errorf("%w: outstanding protected order", ErrOrderCondition)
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
	if err := checkCurrentBaselineRevisionForPublication(ctx, tx, r.Account, &r.Revision); err != nil {
		return err
	}
	if err := CheckReservedOrder(ctx, tx, r.Account, ""); err != nil {
		return err
	}
	// Match orderflow's day basis: the ordinary simulator uses the verified
	// login date, production retains the Shanghai trading-day clock.
	scope := traffic.Scope{Environment: in.Environment, Account: r.Account, CounterTradeDate: in.Environment == "test", Day: r.Day}
	policy, n, err := scope.Observe(ctx, tx)
	if err != nil || n == nil || policy.Paused || policy.Revision != c.PolicyRevision ||
		n.Orders+n.Cancels+2 > policy.Limits.Daily || (n.Cancels+1)*10000 > (n.Orders+1)*policy.Limits.CancelBP || n.Second >= policy.Limits.Second {
		return fmt.Errorf("%w: unverified policy or insufficient submission/cancel budget", ErrOrderCondition)
	}
	if err := r.checkParent(ctx, tx); err != nil {
		return err
	}
	r.book, err = bookFingerprint(ctx, tx, r.Account, r.Day, "")
	if err != nil {
		return err
	}
	// Keep decimal fee math in PG; round the required cash up to the next cent.
	var ok bool
	err = tx.QueryRowContext(ctx, `WITH applicable AS (
 SELECT *, $6::numeric*$7::bigint AS gross FROM performance_fee_rules
 WHERE account_id=$1 AND status='active' AND effective_from<=$2::date AND (effective_to IS NULL OR effective_to>=$2::date)
 AND market=$3 AND instrument_type=$4 AND business_type='S' AND trade_side=$5
 ), costs AS (
 SELECT *,ceil(100*(greatest(gross*commission_rate,minimum_commission)
 +gross*(stamp_duty_rate+transfer_fee_rate+handling_fee_rate+other_rate+estimated_friction_rate)+fixed_fee))/100 AS fee
 FROM applicable)
 SELECT fee::text,(ceil((gross+fee)*100)/100)::text, (ceil((gross+fee)*100)/100<=$8::numeric OR trade_side='S')
 FROM costs WHERE rule_id=$9 AND version=$10 AND (SELECT count(*) FROM applicable)=1 AND fee>=0
 AND (clock_timestamp() AT TIME ZONE 'Asia/Shanghai')::date=$2::date AND clock_timestamp()<$11`,
		r.Account, r.Day, o.Exchange, r.InstrumentType, o.TradeSide, strconv.FormatFloat(o.LimitPrice, 'f', -1, 64), o.OrderQty, r.CashAvailable, c.FeeRuleID, c.FeeRuleVersion, r.ValidUntil).Scan(&r.fee, &r.amount, &ok)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: fee, day or version mismatch", ErrOrderCondition)
	}
	if err != nil {
		return err
	}
	if !ok || o.TradeSide == "S" && o.OrderQty > r.Sellable {
		return fmt.Errorf("%w: insufficient cash or sellable quantity", ErrOrderCondition)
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
	next, err := readCurrentBaselineRevision(ctx, tx, r.Account)
	if err != nil {
		return err
	}
	if next.AccountRevision == r.Revision.AccountRevision || !time.Now().Before(r.ValidUntil) {
		return ErrOrderCondition
	}
	condition, err := json.Marshal(r.Condition)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO securities_reservations(command_id,account_id,trade_date,gateway_order_id,
 condition,revision_after,counter_session_id,connection_generation,prior_book,resource,amount,estimated_fee)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, record.ID, r.Account, r.Day, r.Order.GatewayOrderID, string(condition), next.AccountRevision, r.Session, r.Generation, r.book, r.resource, r.amount, r.fee)
	return err
}
