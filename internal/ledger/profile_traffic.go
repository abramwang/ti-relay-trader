package ledger

import (
	"context"
	"time"

	"ti-relay-trader/internal/traffic"
)

// The ledger revision and traffic policy revision are independent. Neither
// changes just because a publication ages out of the rolling second.
type OrderTraffic struct {
	SampledAt          time.Time                       `json:"sampled_at"`
	Revision           CurrentBaselineRevisionEvidence `json:"revision_evidence"`
	PolicyRevision     int64                           `json:"policy_revision"`
	Paused             bool                            `json:"paused"`
	Limits             traffic.Limits                  `json:"limits"`
	Counts             *traffic.Counts                 `json:"counts"`
	ActiveOrders       int64                           `json:"active_orders"`
	PublicationUnknown bool                            `json:"publication_unknown"`
	Complete           bool                            `json:"complete"`
	Reasons            []string                        `json:"reasons"`
	Remaining          *traffic.Remaining              `json:"remaining"`
}

func (q *TestReceiptQuery) OrderTraffic(ctx context.Context, day string) (OrderTraffic, error) {
	var out OrderTraffic
	if q.writable || q.stream != "relay:test:v1:huaxin:"+q.account+":cmd.query" {
		return out, ErrLedgerCaptureBinding
	}
	revision, err := q.BaselineRevision(ctx)
	if err != nil {
		return out, err
	}
	scope := traffic.Scope{Environment: "test", Account: q.account, Day: day, CounterTradeDate: true}
	p, counts, err := scope.Observe(ctx, q.tx)
	if err != nil {
		return out, err
	}
	out.PolicyRevision, out.Limits, out.Paused, out.Revision = p.Revision, p.Limits, p.Paused, revision
	// A registered command without a publication is not a free slot. Older
	// publishers have only an archive, so do not require the reverse join.
	// Observe checks same-account stream mismatches against the attributed
	// day, including every batch child. Keep the physical stream owner check.
	var gap bool
	err = q.tx.QueryRowContext(ctx, `SELECT transaction_timestamp(),
	    (SELECT count(*) FROM orders WHERE account_id=$1 AND trade_date=$2::date AND is_terminal IS NOT TRUE),
	    EXISTS (SELECT FROM securities_command_intents i LEFT JOIN securities_command_publications p
	        USING(command_id,account_id) WHERE i.account_id=$1 AND i.environment='test' AND p.command_id IS NULL),
	    EXISTS (SELECT FROM securities_command_intents i JOIN securities_command_publications p
	        USING(command_id,account_id) LEFT JOIN raw_stream_messages r
	        ON r.stream_key=i.stream_key AND r.stream_id=p.stream_id
	        WHERE i.account_id=$1 AND (i.environment<>'test' OR i.stream_key<>$3
	        OR r.account_id IS DISTINCT FROM i.account_id OR r.body_text IS DISTINCT FROM i.body_text))
	    OR EXISTS (SELECT FROM raw_stream_messages r
	        WHERE (r.stream_key=$3 OR (r.account_id=$1 AND r.stream_role='cmd.trade'))
	        AND (r.account_id IS DISTINCT FROM $1 OR r.parse_error IS NOT NULL
	        OR r.direction<>'in' OR r.stream_role<>'cmd.trade' OR r.action IS NULL))`,
		q.account, day, "relay:test:v1:huaxin:"+q.account+":cmd.trade").
		Scan(&out.SampledAt, &out.ActiveOrders, &out.PublicationUnknown, &gap)
	if err != nil {
		return OrderTraffic{}, err
	}
	out.Reasons = []string{}
	if out.PublicationUnknown {
		out.Reasons = append(out.Reasons, "publication_unknown")
	}
	if gap || counts == nil && !out.PublicationUnknown {
		out.Reasons = append(out.Reasons, "traffic_archive_incomplete")
	}
	out.Complete = len(out.Reasons) == 0
	if out.Complete {
		remaining := p.Limits.Remaining(*counts)
		out.Counts, out.Remaining = counts, &remaining
	}
	return out, nil
}
