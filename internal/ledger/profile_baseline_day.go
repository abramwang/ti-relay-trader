package ledger

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"ti-relay-trader/internal/timeutil"
)

var ErrDayQueryGroupMissing = fmt.Errorf("%w: latest four commands are not a single group", ErrCurrentBaselineUnavailable)

// Never search backwards for four successful results. An interleaved, failed,
// or unfinished refresh must break the collection.
func (q *TestReceiptQuery) LatestDayCommands(ctx context.Context) (map[string]string, error) {
	ids := map[string]string{}
	if q.writable || q.stream != "relay:test:v1:huaxin:"+q.account+":cmd.query" {
		return nil, ErrLedgerCaptureBinding
	}
	rows, err := q.tx.QueryContext(ctx, `SELECT coalesce(body->>'message_id',''),coalesce(request_id,''),coalesce(action,'')
		FROM raw_stream_messages WHERE stream_key=$1 ORDER BY raw_message_pk DESC LIMIT 4`, q.stream)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var group string
	for i, k := range []string{"positions", "asset", "fills", "orders"} {
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return nil, ErrDayQueryGroupMissing
		}
		var message, request, action string
		if err := rows.Scan(&message, &request, &action); err != nil {
			return nil, err
		}
		g, ok := strings.CutSuffix(request, "-"+k)
		if !ok || g == "" || i > 0 && g != group || action != CurrentBaselineQueryActions[k] || message == "" {
			return nil, ErrDayQueryGroupMissing
		}
		group = g
		ids[k] = message
	}
	return ids, rows.Err()
}

// TestDayFacts is private input to the ordinary simulation comparison. Keep
// rows in the same repeatable-read view as the pinned queries, never in CLI logs.
type TestDayFacts struct {
	Orders, Fills, Opening, Positions []json.RawMessage
	OpeningCash                       json.RawMessage
	CurrentCash                       json.RawMessage
	Errors                            int
}

func (q *TestReceiptQuery) DayFacts(ctx context.Context, asOf time.Time) (TestDayFacts, error) {
	var f TestDayFacts
	if q.writable || asOf.IsZero() || q.stream != "relay:test:v1:huaxin:"+q.account+":cmd.query" {
		return f, ErrLedgerCaptureBinding
	}
	date := timeutil.InBusinessLocation(asOf).Format(time.DateOnly)
	prefix := strings.TrimSuffix(q.stream, ":cmd.query")
	err := q.tx.QueryRowContext(ctx, `SELECT count(*) FROM raw_stream_messages m
        WHERE received_at >= ($1::date::timestamp AT TIME ZONE 'Asia/Shanghai')
        AND (account_id=$2 OR stream_key IN ($3||':cmd.query',$3||':cmd.trade',$3||':reply',$3||':event',$3||':dlq'))
        AND (parse_error IS NOT NULL OR stream_role='dlq' OR
           (stream_role='cmd.trade' AND action IN ('order.submit','order.cancel') AND NOT EXISTS (
              SELECT 1 FROM orders o WHERE o.account_id=$2 AND o.trade_date=$1::date
              AND o.gateway_order_id=m.body#>>'{payload,gateway_order_id}')))`, date, q.account, prefix).Scan(&f.Errors)
	if err != nil {
		return f, err
	}
	// Match the original query decimals, not float64 values in display DTOs.
	rows, err := q.tx.QueryContext(ctx, `SELECT 'order',to_jsonb(o) FROM
        (SELECT gateway_order_id,symbol,exchange,trade_side,order_qty,cum_filled_qty,leaves_qty,
                is_terminal,status,limit_price FROM orders WHERE account_id=$1 AND trade_date=$2::date) o
        UNION ALL SELECT 'fill',to_jsonb(f) FROM
        (SELECT fill_id,gateway_order_id,symbol,exchange,trade_side,qty,price,raw_payload->'price' AS source_price FROM fills
            WHERE account_id=$1 AND trade_date=$2::date) f
        UNION ALL SELECT 'opening',to_jsonb(p) FROM
        (SELECT symbol,exchange,quantity,sellable_qty FROM position_snapshots
            WHERE account_id=$1 AND trade_date=$2::date AND snapshot_type='open') p
        UNION ALL SELECT 'cash',to_jsonb(a) FROM
        (SELECT cash_available,cash_total FROM asset_snapshots
            WHERE account_id=$1 AND trade_date=$2::date AND snapshot_type='open') a
        UNION ALL SELECT 'current',to_jsonb(a) FROM
        (SELECT cash_available,cash_total,captured_at FROM asset_snapshots
            WHERE account_id=$1 AND trade_date=$2::date AND snapshot_type='intraday') a
        UNION ALL SELECT 'position',to_jsonb(p) FROM
        (SELECT symbol,exchange,quantity,sellable_qty FROM positions
            WHERE account_id=$1 AND (quantity<>0 OR sellable_qty<>0)) p
        LIMIT 400003`, q.account, date)
	if err != nil {
		return f, err
	}
	defer rows.Close()
	size := 0
	for rows.Next() {
		var kind string
		var row json.RawMessage
		if err = rows.Scan(&kind, &row); err != nil {
			return f, err
		}
		size += len(row)
		if size > currentBaselineMaxBytes {
			return f, ErrCurrentBaselineLimit
		}
		switch kind {
		case "order":
			f.Orders = append(f.Orders, row)
		case "fill":
			f.Fills = append(f.Fills, row)
		case "opening":
			f.Opening = append(f.Opening, row)
		case "position":
			f.Positions = append(f.Positions, row)
		case "cash":
			f.OpeningCash = row
		case "current":
			f.CurrentCash = row
		}
		if len(f.Orders) > currentBaselineMaxRows || len(f.Fills) > currentBaselineMaxRows || len(f.Opening) > currentBaselineMaxRows || len(f.Positions) > currentBaselineMaxRows {
			return f, ErrCurrentBaselineLimit
		}
	}
	return f, rows.Err()
}
