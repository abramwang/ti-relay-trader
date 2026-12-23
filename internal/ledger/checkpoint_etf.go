package ledger

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"ti-relay-trader/internal/timeutil"
)

type ETFPurchaseObservation struct {
	Order     string `json:"order"`
	Fill      string `json:"fill"`
	Symbol    string `json:"parent_symbol"`
	Price     string `json:"price"`
	Event     string `json:"event"`
	Transfers int    `json:"transfers"`
	Quantity  int64  `json:"parent_qty"`
	Matched   int64  `json:"match_timestamp"`
}

// ETFDebitReview verifies an actual broker debit, not a final settlement.
type ETFDebitReview func(account, day string, rows []ETFPurchaseObservation) (map[string]any, error)

// ReviewETFArchive proves only that a page is accounted for by existing
// ordinary fills and paired, non-booked ETF observations. Price is raw
// evidence, never a cash amount or a calculation of settlement.
func ReviewETFArchive(ctx context.Context, tx *sql.Tx, prefix, account, event, reply string, now time.Time, review ETFDebitReview) (map[string]any, error) {
	invalid := errors.New("ETF archive identity or coverage unverified")
	var day, eventBody, replyBody string
	err := tx.QueryRowContext(ctx, `SELECT e.body#>>'{payload,trade_date}',e.body_text,r.body_text
 FROM raw_stream_messages e CROSS JOIN raw_stream_messages r
 WHERE e.stream_key=$1||':event' AND e.stream_id=$3 AND r.stream_key=$1||':reply' AND r.stream_id=$4
 AND e.account_id=$2 AND r.account_id=$2 AND e.direction='out' AND r.direction='out'
 AND e.stream_role='event' AND r.stream_role='reply' AND e.event_type='fill.event' AND r.action='fill.list.query'
 AND coalesce(e.parse_error,'')='' AND coalesce(r.parse_error,'')=''
 AND e.body_text::jsonb=e.body AND r.body_text::jsonb=r.body
 AND e.body @> '{"protocol":"relay.stream.v1","message_type":"event","event_type":"fill.event"}'
 AND r.body @> '{"protocol":"relay.stream.v1","message_type":"reply","action":"fill.list.query",
   "result_type":"fill_page","status":"completed","chunk":{"is_last":true}}'
 AND r.origin_message_id=r.body->>'origin_message_id' AND r.origin_message_id<>''
 AND EXISTS (SELECT FROM raw_stream_messages q WHERE q.origin_message_id=r.origin_message_id
   AND q.stream_key=$1||':cmd.query' AND q.stream_role='cmd.query' AND q.direction='in'
   AND q.account_id=$2 AND q.body#>>'{payload,account_id}'=$2 AND q.body->>'message_id'=r.origin_message_id
   AND q.body @> '{"protocol":"relay.stream.v1","message_type":"command","action":"fill.list.query"}')
 AND NOT EXISTS (SELECT FROM raw_stream_messages other WHERE other.origin_message_id=r.origin_message_id
   AND other.stream_key=r.stream_key AND other.stream_id<>r.stream_id)
 AND r.body#>'{payload,item_count}'=to_jsonb(jsonb_array_length(r.body#>'{payload,items}'))
 AND r.body#>'{payload,component_transfer_count}'=to_jsonb(jsonb_array_length(r.body#>'{payload,component_transfers}'))
 AND e.body->'routing'=r.body->'routing'
 AND e.body->'routing'=jsonb_build_object('env','prod','broker_id','huaxin','account_id',$2::text,'gateway_id',$2::text)
 AND e.gateway_order_id=e.body->>'gateway_order_id' AND e.gateway_order_id=e.body#>>'{payload,gateway_order_id}'
 AND e.received_at<=r.received_at`, prefix, account, event, reply).Scan(&day, &eventBody, &replyBody)
	if err != nil {
		return nil, err
	}
	date, err := time.Parse("20060102", day)
	if err != nil || day >= now.In(timeutil.Location()).Format("20060102") ||
		ValidateCurrentBaselineSourceJSON([]byte(eventBody)) != nil || ValidateCurrentBaselineSourceJSON([]byte(replyBody)) != nil {
		return nil, invalid
	}
	var ordinary, total, paired, identities, transfers, matched int
	var candidates []byte
	err = tx.QueryRowContext(ctx, etfArchiveCoverage, account, date.Format(time.DateOnly), replyBody, event, prefix).
		Scan(&total, &identities, &ordinary, &transfers, &matched, &paired, &candidates)
	if err != nil {
		return nil, err
	}
	var retained []ETFPurchaseObservation
	if paired != 1 || total != identities || transfers != matched || json.Unmarshal(candidates, &retained) != nil ||
		len(retained) == 0 || len(retained)+ordinary != total {
		return nil, invalid
	}
	for _, row := range retained {
		matched -= row.Transfers
	}
	if matched != 0 {
		return nil, invalid
	}
	facts := map[string]any{"trade_date": day, "ordinary_matched": ordinary, "rows": total, "transfers_matched": transfers,
		"event_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(eventBody))), "reply_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(replyBody)))}
	if review != nil {
		debits, err := review(account, day, retained)
		if err != nil {
			return nil, err
		}
		if len(debits) == 0 {
			return nil, invalid
		}
		facts["broker_debits"] = debits
	}
	for i := range retained {
		retained[i].Order = OrderCheckCode(retained[i].Order)
	}
	facts["observations"] = retained
	return facts, nil
}

// Both identifiers are required. Each exceptional row needs its own
// matching event, final ETF parent and component transfers. A missing
// ordinary fill or duplicate identity invalidates the entire disposition.
const etfArchiveCoverage = `WITH items AS MATERIALIZED (
 SELECT p,p->>'gateway_order_id' g,p->>'fill_id' f
 FROM jsonb_array_elements($3::jsonb#>'{payload,items}') p
 WHERE p IS NOT NULL
), checked AS (
 SELECT *,p->>'trade_date'=to_char($2::date,'YYYYMMDD') AND g<>'' AND f<>''
  AND p @> '{"record_type":"trade_fill","is_transfer":false}' AS valid FROM items
), normal AS (
 SELECT i.g,i.f FROM checked i JOIN fills b ON b.account_id=$1 AND b.trade_date=$2
  AND b.gateway_order_id=i.g AND b.fill_id=i.f
 WHERE valid AND p->>'business_type'='S' AND p->>'trade_side' IN ('B','S')
  AND b.symbol=p->>'symbol' AND b.exchange=p->>'exchange' AND b.trade_side=p->>'trade_side'
  AND b.business_type='S' AND b.qty=(p->>'qty')::numeric AND b.price=(p->>'price')::numeric
), candidates AS MATERIALIZED (
 SELECT g,f,p FROM checked WHERE valid AND p @> '{"business_type":"E","trade_side":"P","symbol":"","exchange":"SH","qty":1}'
 AND (p->>'price')::numeric>0 AND (p->>'match_timestamp')::bigint>0
 AND g='external-huaxin-'||(p->>'account_id')||'-'||(p->>'order_stream_id')
 AND (p->>'order_stream_id')<>'' AND (p->>'account_id')<>''
), components AS MATERIALIZED (
 SELECT p FROM jsonb_array_elements($3::jsonb#>'{payload,component_transfers}') p
), matched AS MATERIALIZED (
 SELECT t.gateway_order_id g,t.fill_id,t.component_symbol,t.component_exchange,t.component_qty
 FROM components JOIN etf_component_transfers t ON t.account_id=$1 AND t.trade_date=$2
 AND t.gateway_order_id=p->>'gateway_order_id' AND t.fill_id=p->>'fill_id'
 WHERE p @> '{"record_type":"etf_component_transfer","is_transfer":true,"trade_side":"P","business_type":"E"}'
 AND p->>'trade_date'=to_char($2::date,'YYYYMMDD') AND t.trade_side='P' AND t.business_type='E'
 AND t.component_symbol=p->>'component_symbol' AND t.component_exchange=p->>'component_exchange'
 AND t.component_qty=(p->>'component_qty')::numeric AND t.qty=(p->>'qty')::numeric AND t.price=(p->>'price')::numeric
), paired AS (
 SELECT c.g,c.f,o.symbol,o.order_qty,m.stream_id,c.p->>'price' price,(c.p->>'match_timestamp')::bigint matched_at,
  (SELECT count(*) FROM matched t WHERE t.g=c.g) AS transfers
 FROM candidates c JOIN orders o ON o.account_id=$1 AND o.trade_date=$2 AND o.gateway_order_id=c.g
 JOIN raw_stream_messages m ON m.account_id=$1 AND m.gateway_order_id=c.g
  AND m.stream_key=$5||':event' AND m.event_type='fill.event' AND m.body#>>'{payload,fill_id}'=c.f
 WHERE o.business_type='E' AND o.trade_side='P' AND o.exchange='SH' AND o.symbol<>''
  AND o.is_terminal AND o.status='filled' AND o.order_qty>0 AND o.cum_filled_qty=o.order_qty AND o.leaves_qty=0
  AND o.order_stream_id=c.p->>'order_stream_id' AND o.order_id::text=c.p->>'order_id'
  AND 1=(SELECT count(*) FROM matched t WHERE t.g=c.g AND t.component_symbol=o.symbol
    AND t.component_exchange=o.exchange AND t.component_qty=o.order_qty)
  AND m.body @> '{"protocol":"relay.stream.v1","message_type":"event","event_type":"fill.event"}'
  AND m.body_text::jsonb=m.body AND coalesce(m.parse_error,'')='' AND m.direction='out'
  AND m.body->'routing'=jsonb_build_object('env','prod','broker_id','huaxin','account_id',$1::text,'gateway_id',$1::text)
  AND m.body->>'gateway_order_id'=c.g
  AND NOT EXISTS (SELECT FROM unnest(ARRAY['gateway_order_id','order_stream_id','order_id','fill_id','account_id',
      'trade_date','symbol','exchange','trade_side','business_type','qty','price','match_timestamp','is_transfer','record_type']) k
    WHERE m.body->'payload'->k IS DISTINCT FROM c.p->k)
  AND NOT EXISTS (SELECT FROM fills b WHERE b.account_id=$1 AND b.trade_date=$2 AND (b.gateway_order_id=c.g OR b.fill_id=c.f))
  AND NOT EXISTS (SELECT FROM cash_ledger l WHERE l.account_id=$1 AND l.trade_date=$2 AND (l.gateway_order_id=c.g OR l.fill_id=c.f))
  AND NOT EXISTS (SELECT FROM reconciliation_breaks b WHERE b.account_id=$1 AND b.status='open' AND b.object_id IN (c.g,c.f))
)
SELECT (SELECT count(*) FROM items),(SELECT count(DISTINCT (g,f)) FROM items),
 (SELECT count(*) FROM normal),(SELECT count(*) FROM components),(SELECT count(DISTINCT (g,fill_id)) FROM matched),
 count(*) FILTER(WHERE stream_id=$4),
 CASE WHEN count(*)=count(DISTINCT (g,f)) AND min(transfers)>0 THEN
 jsonb_agg(jsonb_build_object('order',g,'fill',f,'event',stream_id,'parent_symbol',symbol,
 'price',price,'transfers',transfers,'parent_qty',order_qty,'match_timestamp',matched_at) ORDER BY g,f) END FROM paired`
