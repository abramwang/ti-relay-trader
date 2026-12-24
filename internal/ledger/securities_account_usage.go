package ledger

import (
	"context"
	"fmt"
)

// Debits relative to the reconciled account state, not a balance or permission
// to publish. No caller, strategy or basket owns a separate pool.
type accountUsage struct {
	cashDebit         string
	openOrders        int64
	unconfirmedOrders int64
	securities        map[string]securityUsage
}

type securityUsage struct {
	sellableDebit     int64
	openOrders        int64
	unconfirmedOrders int64
}

// firstID must be the server's first protected submit after reconciliation,
// not a client-selected order. The caller must still fence the revision,
// external orders/fills and non-order cash changes before using these debits.
// The serial v1 publisher does not use this projection.
func readAccountUsage(ctx context.Context, q Queryer, scope CurrentBaselineScope, firstID string) (accountUsage, error) {
	if firstID == "" || scope.validate() != nil {
		return accountUsage{}, ErrOrderCondition
	}
	// Missing submit/cancel publication evidence marks the original order once,
	// not one new trade per attempt. It never grants dispatch or retry rights.
	// Retain full exposure while working (also during cancellation). After
	// closure, charge executed buys at the limit plus the original fee budget.
	// Never add sale proceeds or today's purchases to the starting resources.
	rows, err := q.QueryContext(ctx, `WITH protected AS (
 SELECT r.command_id, r.resource, r.amount, r.estimated_fee, o.limit_price,
 o.order_qty, o.cum_filled_qty, o.is_terminal, o.symbol, o.exchange,
 `+settled+` AS closed,
 (p.stream_id IS NULL OR `+unresolvedCancel+`) AS unconfirmed,
 (i.environment=$3 AND r.trade_date=$4 AND r.counter_session_id=$5 AND r.connection_generation=$6
  AND i.stream_key=$7 AND i.action='order.submit'
  AND o.symbol=i.body_text::jsonb#>>'{payload,symbol}' AND o.exchange=i.body_text::jsonb#>>'{payload,exchange}'
  AND o.order_qty=(i.body_text::jsonb#>>'{payload,qty}')::bigint
  AND o.limit_price=(i.body_text::jsonb#>>'{payload,price}')::numeric
  AND ((o.trade_side='B' AND r.resource='cash') OR (o.trade_side='S' AND r.resource='sellable_qty'))
  AND o.cum_filled_qty BETWEEN 0 AND o.order_qty
  AND NOT EXISTS (SELECT FROM fills f WHERE f.account_id=r.account_id AND f.trade_date=r.trade_date
   AND f.gateway_order_id=r.gateway_order_id AND (NULLIF(f.fill_id,'') IS NULL OR f.fill_id LIKE 'relay-summary:%'
    OR (f.symbol,f.exchange,f.trade_side) IS DISTINCT FROM (o.symbol,o.exchange,o.trade_side)
    OR (o.trade_side='B' AND f.price>o.limit_price) OR (o.trade_side='S' AND f.price<o.limit_price)))) AS bound
 `+reservationJoin+`
 WHERE r.account_id=$1 AND r.command_id >= $2
), exposure AS (
 SELECT *, CASE WHEN closed THEN cum_filled_qty ELSE order_qty END AS debit_qty FROM protected
)
SELECT GROUPING(symbol)=1, COALESCE(symbol,'') AS code, COALESCE(exchange,'') AS market,
 CASE WHEN GROUPING(symbol)=1 THEN count(*) FILTER (WHERE command_id=$2)=1
 AND NOT EXISTS (SELECT 1 `+reservationJoin+` WHERE r.account_id=$1 AND r.command_id<$2 AND NOT `+settled+`)
 AND NOT EXISTS (SELECT FROM securities_command_intents c
  WHERE c.account_id=$1 AND c.command_id>=$2 AND c.action IN ('order.submit','order.batch.submit')
  AND NOT EXISTS (SELECT FROM securities_reservations r WHERE r.command_id=c.command_id))
 AND bool_and((bound AND (NOT is_terminal OR closed)) IS TRUE) ELSE true END,
 COALESCE(sum(CASE WHEN debit_qty=0 THEN 0 WHEN resource='sellable_qty' THEN estimated_fee
                   WHEN NOT closed THEN amount ELSE ceil((limit_price*debit_qty+estimated_fee)*100)/100 END),0)::text,
 COALESCE(sum(debit_qty) FILTER (WHERE resource='sellable_qty'),0),
 count(*) FILTER (WHERE NOT closed), count(*) FILTER (WHERE unconfirmed)
FROM exposure GROUP BY GROUPING SETS ((), (symbol,exchange))`, scope.AccountID, firstID, scope.Environment,
		scope.TradeDate, scope.CounterSessionID, *scope.ConnectionGeneration, currentBaselineStreamPrefix(scope)+":cmd.trade")
	if err != nil {
		return accountUsage{}, err
	}
	defer rows.Close()
	u := accountUsage{securities: make(map[string]securityUsage)}
	var verified bool
	for rows.Next() {
		var total, valid bool
		var symbol, exchange, cash string
		var s securityUsage
		if err := rows.Scan(&total, &symbol, &exchange, &valid, &cash, &s.sellableDebit, &s.openOrders, &s.unconfirmedOrders); err != nil {
			return accountUsage{}, err
		}
		if total {
			verified, u.cashDebit, u.openOrders = valid, cash, s.openOrders
			u.unconfirmedOrders = s.unconfirmedOrders
		} else {
			u.securities[symbol+"."+exchange] = s
		}
	}
	if err := rows.Err(); err != nil {
		return accountUsage{}, err
	}
	if !verified {
		return accountUsage{}, fmt.Errorf("%w: unverified account exposure", ErrOrderCondition)
	}
	return u, nil
}
