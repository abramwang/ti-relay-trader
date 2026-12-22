package ledger

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

func (q *TestReceiptQuery) BaselineRevision(ctx context.Context) (CurrentBaselineRevisionEvidence, error) {
	if q.writable {
		return CurrentBaselineRevisionEvidence{}, ErrLedgerCaptureBinding
	}
	return readCurrentBaselineRevision(ctx, q.tx, q.account)
}

// Resolve a pinned message, not the most recent successful reply for an
// action. Count physical pages even if the origin or role index is damaged.
type TestSampleArchive struct {
	RequestID, TradeDate string
	CommandArchivedAt    time.Time
	FirstReceivedAt      time.Time
	LastReceivedAt       time.Time
	Pages                int
	Bytes                int64
}

func (q *TestReceiptQuery) SampleArchive(ctx context.Context, id string) (TestSampleArchive, bool, error) {
	var a TestSampleArchive
	if q.writable || !validBaselineText(id) {
		return a, false, ErrLedgerCaptureBinding
	}
	var unique bool
	err := q.tx.QueryRowContext(ctx, `SELECT COALESCE(count(*) OVER ()=1 AND account_id=$3 AND origin_message_id=$2
		AND body->>'message_id'=$2 AND direction='in' AND stream_role='cmd.query' AND parse_error IS NULL,false),
		COALESCE(request_id,''),COALESCE(body#>>'{payload,trade_date}',''),received_at
		FROM raw_stream_messages WHERE stream_key=$1 AND (origin_message_id=$2 OR body->>'message_id'=$2)
		LIMIT 1`, q.stream, id, q.account).Scan(&unique, &a.RequestID, &a.TradeDate, &a.CommandArchivedAt)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!unique || !validBaselineText(a.RequestID)) {
		return TestSampleArchive{}, false, nil
	}
	if err != nil {
		return TestSampleArchive{}, false, err
	}
	var first, last sql.NullTime
	reply := strings.TrimSuffix(q.stream, ":cmd.query") + ":reply"
	err = q.tx.QueryRowContext(ctx, `SELECT count(*),min(received_at),max(received_at),
		COALESCE(sum(octet_length(body_text)),0)
		FROM raw_stream_messages WHERE stream_key=$1 AND (origin_message_id=$2 OR body->>'origin_message_id'=$2)`,
		reply, id).Scan(&a.Pages, &first, &last, &a.Bytes)
	if err != nil {
		return TestSampleArchive{}, false, err
	}
	a.FirstReceivedAt, a.LastReceivedAt = first.Time, last.Time
	return a, true, nil
}

// Separate observations; never sum stages to estimate a number of orders.
type TestSampleActivity struct {
	Registrations int `json:"registrations"`
	Dispatches    int `json:"dispatches"`
	Publications  int `json:"publications"`
	TradeArchives int `json:"trade_archives"`
	TradeReplies  int `json:"trade_replies"`
	Events        int `json:"events"`
	DeadLetters   int `json:"deadletters"`
}

// Observe even a dispatch with no published command, or a trade event from
// another route for this account. Use recorded timestamps, not ID comparisons
// across streams. A quiet interval does not prove broker-side atomicity.
func (q *TestReceiptQuery) SampleActivity(ctx context.Context, start, end time.Time) (during, after TestSampleActivity, err error) {
	if q.writable || start.IsZero() || end.Before(start) {
		return during, after, ErrLedgerCaptureBinding
	}
	prefix := strings.TrimSuffix(q.stream, ":cmd.query")
	rows, err := q.tx.QueryContext(ctx, `WITH observed AS (
		SELECT t.at, t.kind FROM securities_command_intents i
		LEFT JOIN securities_command_dispatches d USING(command_id,account_id)
		LEFT JOIN securities_command_publications p USING(command_id,account_id)
		CROSS JOIN LATERAL (VALUES (i.registered_at,'registered'),(d.dispatched_at,'dispatched'),
			(p.published_at,'published')) t(at,kind)
		WHERE i.account_id=$1 OR i.stream_key=$2||':cmd.trade'
		UNION ALL
		SELECT received_at,CASE
			WHEN stream_key=$2||':cmd.trade' OR stream_role='cmd.trade' THEN 'trade'
			WHEN stream_key=$2||':event' OR stream_role='event' THEN 'event'
			WHEN stream_key=$2||':dlq' OR stream_role='dlq' THEN 'dlq'
			WHEN action IN ('order.submit','order.batch.submit','order.cancel')
				OR body->>'action' IN ('order.submit','order.batch.submit','order.cancel') THEN 'reply'
		END FROM raw_stream_messages
		WHERE received_at >= $3 AND ((account_id=$1 AND stream_role IN ('cmd.trade','event','reply','dlq')) OR stream_key IN
			($2||':cmd.trade',$2||':event',$2||':reply',$2||':dlq'))
	)
	SELECT at>$4,count(*) FILTER (WHERE kind='registered'),count(*) FILTER (WHERE kind='dispatched'),
		count(*) FILTER (WHERE kind='published'),count(*) FILTER (WHERE kind='trade'),
		count(*) FILTER (WHERE kind='reply'),count(*) FILTER (WHERE kind='event'),count(*) FILTER (WHERE kind='dlq')
	FROM observed WHERE at >= $3 AND kind IS NOT NULL GROUP BY 1`, q.account, prefix, start, end)
	if err != nil {
		return during, after, err
	}
	defer rows.Close()
	for rows.Next() {
		var later bool
		var v TestSampleActivity
		if err = rows.Scan(&later, &v.Registrations, &v.Dispatches, &v.Publications, &v.TradeArchives, &v.TradeReplies, &v.Events, &v.DeadLetters); err != nil {
			return during, after, err
		}
		if later {
			after = v
		} else {
			during = v
		}
	}
	return during, after, rows.Err()
}
