package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"strconv"
	"strings"
)

// ReservationIndex is a discardable projection of the last confirmed submit.
// Only the account publisher retains it. It is never a source of authority.
type ReservationIndex struct {
	last                                                      string
	flow                                                      *submissionFlow
	revision                                                  CurrentBaselineRevisionEvidence
	basis                                                     CurrentBaselineRevisionEvidence
	cash, extra                                               string
	exposureChanges                                           int64
	account, environment, day, session, baseline, first, book string
	generation                                                int64
	usage                                                     accountUsage
}

func (r *ConditionalRegistration) indexKey() ReservationIndex {
	return ReservationIndex{revision: r.Revision, basis: *r.AccountBasis, cash: r.CashAvailable, extra: r.extra, exposureChanges: r.exposureChanges, account: r.Account, environment: r.Environment, day: r.Day,
		session: r.Session, generation: r.Generation, baseline: r.Condition.BaselineID, first: r.first, book: r.book}
}

func (i *ReservationIndex) sameWindow(r *ConditionalRegistration) bool {
	return i != nil && r.AccountBasis != nil && i.basis == *r.AccountBasis && i.cash == r.CashAvailable &&
		i.revision.Epoch == r.Revision.Epoch && i.revision.UnscopedRevision == r.Revision.UnscopedRevision &&
		i.account == r.Account && i.environment == r.Environment &&
		i.session == r.Session && i.generation == r.Generation && i.day == r.Day && i.baseline == r.Condition.BaselineID &&
		i.first != "" && i.book != "" && i.extra != ""
}

func (i *ReservationIndex) matches(r *ConditionalRegistration) bool {
	return i.sameWindow(r) && i.revision == r.Revision
}

// ConfirmedIndex is called only after Complete committed the publication and
// its exact archive. The three watched rows since registration are dispatch,
// publication and archive. Other revisions require independent exposure proof.
func (r *ConditionalRegistration) ConfirmedIndex() *ReservationIndex {
	if r == nil || r.AccountBasis == nil || r.first == "" || r.totalDebit == "" {
		return nil
	}
	rev, err := strconv.ParseInt(r.registeredRevision, 10, 64)
	if err != nil || rev < 1 {
		return nil
	}
	next := r.indexKey()
	next.last = r.Order.GatewayOrderID
	next.flow = r.confirmedFlow
	next.revision.AccountRevision = strconv.FormatInt(rev+3, 10)
	// Intent, draft, dispatch and publication advance exposure_changes. The raw archive
	// advances only the full revision.
	next.exposureChanges += 4
	next.usage = r.usage
	next.usage.cashDebit = r.totalDebit
	next.usage.openOrders++
	next.usage.securities = maps.Clone(r.usage.securities)
	if next.usage.securities == nil {
		next.usage.securities = make(map[string]securityUsage)
	}
	key := r.Order.Symbol + "." + string(r.Order.Exchange)
	position := next.usage.securities[key]
	position.openOrders++
	if r.Order.TradeSide == "S" {
		position.sellableDebit += r.Order.OrderQty
	}
	next.usage.securities[key] = position
	return &next
}

// Only skip the full snapshot digest when all watchers of migration 73
// are installed and active. Include their identities in the guard: installing,
// disabling or replacing a trigger invalidates an existing cache entry.
const extraBookFacts = `(WITH watchers AS MATERIALIZED (
 SELECT CASE WHEN count(*)=4 THEN string_agg(t.oid::text,',' ORDER BY t.oid) END AS stamp
 FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid
 JOIN pg_proc p ON p.oid=t.tgfoid AND p.pronamespace=c.relnamespace
 WHERE t.tgenabled IN ('O','A') AND t.tgqual IS NULL AND t.tgattr=''::int2vector AND p.pronargs=0
 AND ((c.oid='position_snapshots'::regclass AND p.proname='observe_account_baseline_revision'
 AND ((t.tgname='securities_snapshot_revision_watch' AND t.tgtype=29)
   OR (t.tgname='securities_snapshot_revision_truncate' AND t.tgtype=32)))
 OR (c.oid='account_baseline_revisions'::regclass AND p.proname='count_securities_exposure_changes'
 AND t.tgname='securities_exposure_changes' AND t.tgtype=23)
 OR (c.oid='orders'::regclass AND p.proname='observe_securities_order_exposure'
 AND t.tgname='securities_order_exposure' AND t.tgtype=17))
)
 SELECT coalesce((SELECT stamp FROM watchers),'rows')||':'||
 encode(sha256(coalesce(string_agg(int4send(kind)||digest,''::bytea ORDER BY kind,digest),''::bytea)),'hex')
 FROM (
 SELECT 1 AS kind,sha256(record_send(p)) AS digest FROM position_snapshots p
 WHERE (SELECT stamp FROM watchers) IS NULL AND account_id=$1 AND trade_date=$2 AND snapshot_type='open'
 UNION ALL SELECT 2,sha256(record_send(f)) FROM order_fee_records f WHERE account_id=$1 AND trade_date=$2
 UNION ALL SELECT 3,sha256(record_send(f)) FROM performance_fee_rules f WHERE account_id=$1 AND status='active'
 UNION ALL SELECT 4,sha256(record_send(ROW(stream_key,stream_id))) FROM raw_stream_messages
 WHERE account_id=$1 AND (parse_error IS NOT NULL OR stream_role IN ('dlq','cmd.query')
 OR (stream_role='reply' AND action LIKE '%.query'))
 AND received_at>=($2::date::timestamp AT TIME ZONE 'Asia/Shanghai')
 ) facts), coalesce((SELECT (to_jsonb(v)->>'exposure_changes')::bigint FROM account_baseline_revisions v WHERE account_id=$1),0)`

// Freeze non-attributable inputs at the first registration. Only orders
// reserved against this exact window (and their fills) may move independently.
// A new query, cash movement, fee observation or external trade requires a
// new reconciliation. No client supplies the lower command bound.
func (r *ConditionalRegistration) accountExposure(ctx context.Context, tx *sql.Tx) (accountUsage, error) {
	b := *r.AccountBasis
	if !b.valid() || b.Epoch != r.Revision.Epoch || b.UnscopedRevision != r.Revision.UnscopedRevision ||
		r.Condition.ParentCommandID != "" || r.Condition.PolicyRevision <= 0 {
		return accountUsage{}, ErrOrderCondition
	}
	var first, previous string
	var outside bool
	// prepare has fenced and checked the exact revision in this transaction.
	// A changed full revision also needs the independent economic counter.
	if i := r.Previous; i.sameWindow(r) {
		err := tx.QueryRowContext(ctx, `SELECT `+extraBookFacts, r.Account, r.Day).Scan(&r.extra, &r.exposureChanges)
		if err != nil {
			return accountUsage{}, err
		}
		unchanged := r.exposureChanges > 0 && r.exposureChanges == i.exposureChanges
		if strings.HasPrefix(r.extra, "rows:") {
			unchanged = i.matches(r)
		}
		if i.extra == r.extra && unchanged {
			r.first, r.book = i.first, i.book
			return i.usage, nil
		}
		if c := r.closure; c != nil && c.previous == i && c.revision == r.Revision &&
			i.extra == r.extra && !strings.HasPrefix(r.extra, "rows:") && r.exposureChanges == c.exposure {
			r.first, r.book = i.first, i.book
			return c.usage, nil
		}
	}
	err := tx.QueryRowContext(ctx, `WITH managed AS (
 SELECT command_id,gateway_order_id,prior_book FROM securities_reservations
 WHERE account_id=$1 AND trade_date=$2 AND condition->>'baseline_id'=$3 AND prior_book LIKE 'account.v1:%'
), others AS (
 SELECT o.* FROM orders o WHERE account_id=$1 AND trade_date=$2
 AND NOT EXISTS(SELECT FROM managed m WHERE m.gateway_order_id=o.gateway_order_id)
), facts AS (
 SELECT 'order' AS kind,to_jsonb(o) AS data FROM others o
 UNION ALL SELECT 'fill',to_jsonb(f) FROM fills f WHERE account_id=$1 AND trade_date=$2
 AND NOT EXISTS(SELECT FROM managed m WHERE m.gateway_order_id=f.gateway_order_id)
 UNION ALL SELECT 'asset',to_jsonb(a) FROM asset_snapshots a WHERE account_id=$1 AND trade_date=$2
 UNION ALL SELECT 'position',to_jsonb(p) FROM positions p WHERE account_id=$1
 UNION ALL SELECT 'opening',to_jsonb(p) FROM position_snapshots p WHERE account_id=$1 AND trade_date=$2 AND snapshot_type='open'
 UNION ALL SELECT 'cash',to_jsonb(c) FROM cash_ledger c WHERE account_id=$1 AND trade_date=$2
 UNION ALL SELECT 'transfer',to_jsonb(c) FROM etf_component_transfers c WHERE account_id=$1 AND trade_date=$2
 UNION ALL SELECT 'fee',to_jsonb(f) FROM order_fee_records f WHERE account_id=$1 AND trade_date=$2
 UNION ALL SELECT 'schedule',to_jsonb(f) FROM performance_fee_rules f WHERE account_id=$1 AND status='active'
 UNION ALL SELECT 'account',to_jsonb(a) FROM accounts a WHERE account_id=$1
 UNION ALL SELECT 'route',to_jsonb(a) FROM account_gateway_routes a WHERE account_id=$1
 UNION ALL SELECT 'stream',jsonb_build_array(stream_key,stream_id) FROM raw_stream_messages
 WHERE account_id=$1 AND received_at>=($2::date::timestamp AT TIME ZONE 'Asia/Shanghai')
 AND (parse_error IS NOT NULL OR stream_role IN ('dlq','cmd.query') OR (stream_role='reply' AND action LIKE '%.query'))
)
SELECT COALESCE((SELECT min(command_id)::text FROM managed),''),
 COALESCE((SELECT prior_book FROM managed ORDER BY command_id LIMIT 1),''),
 EXISTS(SELECT FROM others WHERE is_terminal IS NOT TRUE),
 'account.v1:'||encode(sha256(convert_to(jsonb_build_array($4::text,$5::text,$6::text,$7::text,
 (SELECT jsonb_agg(jsonb_build_array(kind,data) ORDER BY kind,data) FROM facts))::text,'UTF8')),'hex'),`+extraBookFacts,
		r.Account, r.Day, r.Condition.BaselineID, b.Epoch, b.AccountRevision, b.UnscopedRevision, r.CashAvailable).
		Scan(&first, &previous, &outside, &r.book, &r.extra, &r.exposureChanges)
	if err != nil {
		return accountUsage{}, err
	}
	if outside {
		return accountUsage{}, fmt.Errorf("%w: unreserved active order", ErrOrderCondition)
	}
	if first == "" {
		if b != r.Revision {
			return accountUsage{}, ErrCurrentBaselineStale
		}
		// Bootstrap must still be fresh. Once established, freshness belongs
		// to each new intake/traffic proof, not to the historical starting sum.
		if r.BasisValidUntil.Before(r.ValidUntil) {
			r.ValidUntil = r.BasisValidUntil
		}
		return accountUsage{cashDebit: "0"}, CheckReservedOrder(ctx, tx, r.Account)
	}
	if previous != r.book {
		return accountUsage{}, ErrCurrentBaselineStale
	}
	r.first = first
	scope := CurrentBaselineScope{Environment: r.Environment, BrokerID: "huaxin", GatewayID: r.GatewayID,
		AccountID: r.Account, TradeDate: strings.ReplaceAll(r.Day, "-", ""), CounterSessionID: r.Session, ConnectionGeneration: &r.Generation}
	u, err := readAccountUsage(ctx, tx, scope, first)
	if err == nil && u.unconfirmedOrders != 0 {
		return accountUsage{}, ErrSecuritiesCommandUncertain
	}
	return u, err
}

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

// Both the point check and full reconstruction use the same command, fill
// and fee rules. A gateway ID alone does not prove a release.
const boundReservation = ` (i.environment=$3 AND r.trade_date=$4 AND r.counter_session_id=$5 AND r.connection_generation=$6
  AND i.stream_key=$7 AND i.action='order.submit'
  AND o.trade_side=i.body_text::jsonb#>>'{payload,trade_side}'
  AND o.business_type='S' AND o.business_type=i.body_text::jsonb#>>'{payload,business_type}'
  AND o.gateway_order_id=i.body_text::jsonb#>>'{payload,gateway_order_id}'
  AND o.origin_message_id=i.message_id
  AND o.symbol=i.body_text::jsonb#>>'{payload,symbol}' AND o.exchange=i.body_text::jsonb#>>'{payload,exchange}'
  AND o.order_qty=(i.body_text::jsonb#>>'{payload,qty}')::bigint
  AND o.limit_price=(i.body_text::jsonb#>>'{payload,price}')::numeric
  AND ((o.trade_side='B' AND r.resource='cash') OR (o.trade_side='S' AND r.resource='sellable_qty'))
  AND o.cum_filled_qty BETWEEN 0 AND o.order_qty
  AND NOT EXISTS (SELECT FROM fills f WHERE f.account_id=r.account_id AND f.trade_date=r.trade_date
   AND f.gateway_order_id=r.gateway_order_id AND (NULLIF(f.fill_id,'') IS NULL OR f.fill_id LIKE 'relay-summary:%'
    OR (f.symbol,f.exchange,f.trade_side) IS DISTINCT FROM (o.symbol,o.exchange,o.trade_side)
    OR f.qty<=0 OR f.price<=0
    OR (o.trade_side='B' AND f.price>o.limit_price) OR (o.trade_side='S' AND f.price<o.limit_price))))`

const reservationDebit = `CASE WHEN debit_qty=0 THEN 0 WHEN resource='sellable_qty' THEN estimated_fee
                   WHEN NOT closed THEN amount ELSE ceil((limit_price*debit_qty+estimated_fee)*100)/100 END`

type verifiedClosure struct {
	previous *ReservationIndex
	revision CurrentBaselineRevisionEvidence
	exposure int64
	usage    accountUsage
}

// The last registered draft started open and without fills. Closing it must
// advance the exposure counter at least once, plus once per new fill. Require
// exact coverage: any other economic change forces full reconstruction.
func (i *ReservationIndex) lastClosure(ctx context.Context, q currentBaselineReader, rev CurrentBaselineRevisionEvidence) (*verifiedClosure, error) {
	var cash, security string
	var released, changes int64
	err := q.QueryRowContext(ctx, `WITH target AS (
 SELECT o.symbol||'.'||o.exchange AS security,r.resource,r.amount,r.estimated_fee,o.limit_price,
 o.order_qty,o.cum_filled_qty AS debit_qty,true AS closed,
 (SELECT count(*) FROM fills f WHERE f.account_id=r.account_id AND f.trade_date=r.trade_date
  AND f.gateway_order_id=r.gateway_order_id) AS executions
 `+reservationJoin+`
 WHERE r.account_id=$1 AND r.gateway_order_id=$2 AND r.trade_date=$4
 AND `+boundReservation+` AND `+settled+`
)
SELECT security, CASE WHEN resource='sellable_qty' THEN order_qty-debit_qty ELSE 0 END,
 ($8::numeric - CASE WHEN resource='sellable_qty' THEN estimated_fee ELSE amount END
  + (`+reservationDebit+`))::text,1+executions
 FROM target CROSS JOIN account_baseline_revisions v
 WHERE v.account_id=$1 AND (to_jsonb(v)->>'exposure_changes')::bigint=$9::bigint+1+executions`,
		i.account, i.last, i.environment, i.day, i.session, i.generation,
		currentBaselineStreamPrefix(CurrentBaselineScope{Environment: i.environment, BrokerID: "huaxin", GatewayID: i.account})+":cmd.trade",
		i.usage.cashDebit, i.exposureChanges).
		Scan(&security, &released, &cash, &changes)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	u := i.usage
	s := u.securities[security]
	if u.openOrders <= 0 || s.openOrders <= 0 || released < 0 || released > s.sellableDebit || strings.HasPrefix(cash, "-") {
		return nil, nil
	}
	u.openOrders--
	u.cashDebit = cash
	s.openOrders--
	s.sellableDebit -= released
	u.securities = maps.Clone(u.securities)
	u.securities[security] = s
	return &verifiedClosure{i, rev, i.exposureChanges + changes, u}, nil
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
 `+boundReservation+` AS bound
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
 COALESCE(sum(`+reservationDebit+`),0)::text,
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
