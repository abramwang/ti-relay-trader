package ledger

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"ti-relay-trader/internal/timeutil"
)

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
	err := q.tx.QueryRowContext(ctx, `SELECT count(*) FROM raw_stream_messages
        WHERE received_at >= ($1::date::timestamp AT TIME ZONE 'Asia/Shanghai')
        AND (account_id=$2 OR stream_key IN ($3||':cmd.query',$3||':cmd.trade',$3||':reply',$3||':event',$3||':dlq'))
        AND (parse_error IS NOT NULL OR stream_role='dlq')`, date, q.account, prefix).Scan(&f.Errors)
	if err != nil {
		return f, err
	}
	// Match the original query decimals, not float64 values in display DTOs.
	rows, err := q.tx.QueryContext(ctx, `SELECT 'order',to_jsonb(o) FROM
        (SELECT gateway_order_id,symbol,exchange,trade_side,order_qty,cum_filled_qty,leaves_qty,
                is_terminal,status,limit_price FROM orders WHERE account_id=$1 AND trade_date=$2::date) o
        UNION ALL SELECT 'fill',to_jsonb(f) FROM
        (SELECT fill_id,gateway_order_id,symbol,exchange,trade_side,qty,price FROM fills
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
