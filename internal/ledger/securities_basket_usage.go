package ledger

import (
	"context"
	"fmt"
)

// basketUsage is a debit against the resources *before* the first protected
// submit. Cash is account-wide; sales and the open-order flag are per security.
// It is not a balance, a target quantity, or permission to publish.
type basketUsage struct {
	cashDebit     string
	sellableDebit int64
	openOrders    int64
	securityOpen  bool
}

// protectedUsage projects registered children only. The caller must separately
// fence the account revision, foreign orders/fills and non-order cash changes.
// Not wired into conditional_submit.v1: that contract still requires closure.
func (r *ConditionalRegistration) protectedUsage(ctx context.Context, q currentBaselineReader, firstID string) (basketUsage, error) {
	o := r.Order
	if firstID == "" || o.BasketID == "" || r.Session == "" || r.Generation <= 0 || o.Symbol == "" || o.Exchange == "" {
		return basketUsage{}, ErrOrderCondition
	}
	// Retain full exposure while working (also during cancellation). After
	// closure, charge executed buys at the limit plus the original fee budget.
	// Never add sale proceeds or today's purchases to the starting resources.
	var u basketUsage
	var verified bool
	err := q.QueryRowContext(ctx, `WITH children AS (
 SELECT r.command_id, r.resource, r.amount, r.estimated_fee, o.limit_price,
 o.order_qty, o.cum_filled_qty, o.is_terminal, o.symbol=$8 AND o.exchange=$9 AS target,
 `+settled+` AS closed,
 (i.environment=$3 AND r.trade_date=$4 AND r.counter_session_id=$5 AND r.connection_generation=$6
  AND i.body_text::jsonb#>>'{payload,basket_id}'=$7
  AND p.stream_id IS NOT NULL AND NOT `+unresolvedCancel+`
  AND o.symbol=i.body_text::jsonb#>>'{payload,symbol}' AND o.exchange=i.body_text::jsonb#>>'{payload,exchange}'
  AND o.order_qty=(i.body_text::jsonb#>>'{payload,qty}')::bigint
  AND o.limit_price=(i.body_text::jsonb#>>'{payload,price}')::numeric
  AND ((o.trade_side='B' AND r.resource='cash') OR (o.trade_side='S' AND r.resource='sellable_qty'))
  AND o.cum_filled_qty BETWEEN 0 AND o.order_qty
  AND NOT EXISTS (SELECT FROM fills f WHERE f.account_id=r.account_id AND f.trade_date=r.trade_date
   AND f.gateway_order_id=r.gateway_order_id AND (NULLIF(f.fill_id,'') IS NULL
    OR (f.symbol,f.exchange,f.trade_side) IS DISTINCT FROM (o.symbol,o.exchange,o.trade_side)
    OR (o.trade_side='B' AND f.price>o.limit_price) OR (o.trade_side='S' AND f.price<o.limit_price)))) AS bound
 `+reservationJoin+`
 WHERE r.account_id=$1 AND r.command_id >= $2
), exposure AS (
 SELECT *, CASE WHEN closed THEN cum_filled_qty ELSE order_qty END AS debit_qty FROM children
)
SELECT count(*) FILTER (WHERE command_id=$2)=1
 AND NOT EXISTS (SELECT 1 `+reservationJoin+` WHERE r.account_id=$1 AND r.command_id<$2 AND NOT `+settled+`)
 AND bool_and((bound AND (NOT is_terminal OR closed)) IS TRUE),
 COALESCE(sum(CASE WHEN debit_qty=0 THEN 0 WHEN resource='sellable_qty' THEN estimated_fee
                   WHEN NOT closed THEN amount ELSE ceil((limit_price*debit_qty+estimated_fee)*100)/100 END),0)::text,
 COALESCE(sum(debit_qty) FILTER (WHERE target AND resource='sellable_qty'),0),
 count(*) FILTER (WHERE NOT closed), COALESCE(bool_or(target AND NOT closed),false)
FROM exposure`, r.Account, firstID, r.Environment, r.Day, r.Session, r.Generation, o.BasketID, o.Symbol, o.Exchange).
		Scan(&verified, &u.cashDebit, &u.sellableDebit, &u.openOrders, &u.securityOpen)
	if err != nil {
		return basketUsage{}, err
	}
	if !verified {
		return basketUsage{}, fmt.Errorf("%w: unverified basket exposure", ErrOrderCondition)
	}
	return u, nil
}
