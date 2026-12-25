package ledger

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"sync/atomic"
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
	return q.SubmissionTraffic(ctx, day, nil)
}

type submissionFlow struct {
	window           *traffic.Window
	revision         CurrentBaselineRevisionEvidence
	active           int64
	policy           traffic.Policy
	reused           bool
	expectedExposure int64
}

// TrafficView only remembers a complete *read*. It is not used to authorize
// a registration. An older concurrent read can at worst cause a cache miss.
type TrafficView struct{ last atomic.Pointer[trafficSample] }
type trafficSample struct {
	revision              CurrentBaselineRevisionEvidence
	day, account, session string
	generation, active    int64
	window                *traffic.Window
}

// Match the partial index raw_test_trade_exceptions, including on a cold read.
const tradeStreamException = `stream_key LIKE 'relay:test:v1:huaxin:%:cmd.trade'
			AND (stream_key IS DISTINCT FROM 'relay:test:v1:huaxin:'||account_id||':cmd.trade'
				OR parse_error IS NOT NULL OR direction IS DISTINCT FROM 'in'
				OR stream_role IS DISTINCT FROM 'cmd.trade' OR action IS NULL)`

const cleanTradeStream = `NOT EXISTS (SELECT FROM raw_stream_messages WHERE stream_key=$1 AND ` + tradeStreamException + `)`

func (q *TestReceiptQuery) ViewTraffic(ctx context.Context, day, session string, generation int64, view *TrafficView) (OrderTraffic, error) {
	if view == nil || session == "" || generation <= 0 {
		return q.OrderTraffic(ctx, day)
	}
	if q.writable || q.stream != "relay:test:v1:huaxin:"+q.account+":cmd.query" {
		return OrderTraffic{}, ErrLedgerCaptureBinding
	}
	s := view.last.Load()
	if s != nil && s.day == day && s.account == q.account && s.session == session && s.generation == generation {
		rev, e := q.BaselineRevision(ctx)
		if e != nil {
			return OrderTraffic{}, e
		}
		if rev == s.revision {
			var at time.Time
			var clean bool
			e = q.tx.QueryRowContext(ctx, "SELECT transaction_timestamp(),"+cleanTradeStream, "relay:test:v1:huaxin:"+q.account+":cmd.trade").Scan(&at, &clean)
			if e != nil {
				return OrderTraffic{}, e
			}
			scope := traffic.Scope{Environment: "test", Account: q.account, Day: day, CounterTradeDate: true}
			if n := s.window.At(scope, at); clean && n != nil {
				p, err := scope.ReadPolicy(ctx, q.tx)
				if err != nil || p.Revision <= 0 {
					return OrderTraffic{}, traffic.ErrUnavailable
				}
				left := p.Limits.Remaining(*n)
				return OrderTraffic{PolicyRevision: p.Revision, Paused: p.Paused, Limits: p.Limits, SampledAt: at,
					Revision: rev, Counts: n, Remaining: &left, ActiveOrders: s.active, Complete: true, Reasons: []string{}}, nil
			}
		}
	}
	var sample trafficSample
	out, err := q.readTraffic(ctx, day, nil, &sample)
	if err == nil && out.Complete {
		sample.session, sample.generation = session, generation
		view.last.Store(&sample)
	}
	return out, err
}

// DisplayTraffic may age the last confirmed window on an unchanged ledger.
// It never supplies a reservation or admission. A cold reader, new login or
// changed book falls back to the authoritative observation.
func (i *ReservationIndex) DisplayTraffic(ctx context.Context, db *sql.DB, scope traffic.Scope, session string, generation int64) (traffic.State, error) {
	if i != nil && i.flow != nil && i.account == scope.Account && i.environment == scope.Environment &&
		i.session == session && i.generation == generation && i.day == scope.Day {
		var now time.Time
		var rev CurrentBaselineRevisionEvidence
		err := db.QueryRowContext(ctx, `SELECT statement_timestamp(),epoch,revision::text,
			COALESCE((SELECT revision FROM account_baseline_revisions WHERE account_id=''),0)::text
			FROM account_baseline_revision_epoch CROSS JOIN account_baseline_revisions WHERE singleton AND account_id=$1`, scope.Account).
			Scan(&now, &rev.Epoch, &rev.AccountRevision, &rev.UnscopedRevision)
		if err == nil && rev == i.revision {
			if n := i.flow.window.At(scope, now); n != nil {
				p, e := scope.ReadPolicy(ctx, db)
				return traffic.State{Policy: p, Day: scope.Day, Counts: n}, e
			}
		}
	}
	return scope.Snapshot(ctx, db)
}

// A verified submit adds exactly one active order and one archived message.
// An acknowledgement or verified final report can follow the submit.
// Reuse traffic only if no unrelated raw messages could have intervened.
func (q *TestReceiptQuery) reuseFlow(ctx context.Context, r *ConditionalRegistration, rev CurrentBaselineRevisionEvidence, day string) (*submissionFlow, time.Time, error) {
	i := r.Previous
	if i == nil || i.flow == nil || i.account != q.account || i.environment != "test" || i.day != day ||
		i.session != r.Session || i.generation != r.Generation || i.revision.Epoch != rev.Epoch ||
		i.revision.UnscopedRevision != rev.UnscopedRevision || strings.HasPrefix(i.extra, "rows:") {
		return nil, time.Time{}, nil
	}
	before, _ := strconv.ParseInt(i.revision.AccountRevision, 10, 64)
	current, _ := strconv.ParseInt(rev.AccountRevision, 10, 64)
	if current < before {
		return nil, time.Time{}, nil
	}
	expected := i.exposureChanges
	if current-before > 1 {
		c, err := i.lastClosure(ctx, q.tx, rev)
		if err != nil || c == nil {
			return nil, time.Time{}, err
		}
		r.closure = c
		// The terminal order update also advanced the base order observer.
		// Extra revisions require fresh traffic even when debits are proven.
		if current-before != 1+c.exposure-i.exposureChanges || i.flow.active <= 0 {
			return nil, time.Time{}, nil
		}
		expected = c.exposure
	}
	var at time.Time
	var ok bool
	// A command with a damaged account index may not advance this account's
	// revision. Verify physical ownership separately, even on a cache hit.
	err := q.tx.QueryRowContext(ctx, `SELECT transaction_timestamp(),
		(v.revision=$2 OR (v.source_table='orders' AND v.source_operation='UPDATE') OR $5::boolean)
		AND coalesce((to_jsonb(v)->>'exposure_changes')::bigint,0)=$3
		AND `+cleanTradeStream+`
		FROM account_baseline_revisions v WHERE account_id=$4`, "relay:test:v1:huaxin:"+q.account+":cmd.trade", before, expected,
		q.account, r.closure != nil).Scan(&at, &ok)
	if err != nil || !ok {
		return nil, time.Time{}, err
	}
	f := *i.flow
	f.expectedExposure = expected
	if r.closure != nil {
		f.active--
	}
	f.revision = rev
	f.reused = true
	return &f, at, nil
}

func (q *TestReceiptQuery) SubmissionTraffic(ctx context.Context, day string, r *ConditionalRegistration) (OrderTraffic, error) {
	return q.readTraffic(ctx, day, r, nil)
}

func (q *TestReceiptQuery) readTraffic(ctx context.Context, day string, r *ConditionalRegistration, sample *trafficSample) (OrderTraffic, error) {
	var out OrderTraffic
	if q.writable || q.stream != "relay:test:v1:huaxin:"+q.account+":cmd.query" {
		return out, ErrLedgerCaptureBinding
	}
	revision, err := q.BaselineRevision(ctx)
	if err != nil {
		return out, err
	}
	scope := traffic.Scope{Environment: "test", Account: q.account, Day: day, CounterTradeDate: true}
	if r != nil {
		r.flow = nil
		r.closure = nil
		f, at, e := q.reuseFlow(ctx, r, revision, day)
		if e != nil {
			return out, e
		}
		if f != nil {
			p, e := scope.ReadPolicy(ctx, q.tx)
			if e != nil || p.Revision <= 0 {
				return out, traffic.ErrUnavailable
			}
			// Preflight describes the pinned transaction, not a later instant.
			if n := f.window.At(scope, at); n != nil {
				f.policy = p
				r.flow = f
				remaining := p.Limits.Remaining(*n)
				return OrderTraffic{PolicyRevision: p.Revision, Paused: p.Paused, Limits: p.Limits, SampledAt: at,
					Revision: revision, Counts: n, Remaining: &remaining, ActiveOrders: f.active, Complete: true, Reasons: []string{}}, nil
			}
		}
	}
	p, window, err := scope.ObserveWindow(ctx, q.tx)
	if err != nil {
		return out, err
	}
	out.PolicyRevision, out.Limits, out.Paused, out.Revision = p.Revision, p.Limits, p.Paused, revision
	// A registered command without a publication is not a free slot. Older
	// publishers have only an archive, so do not require the reverse join.
	// Observe checks same-account stream mismatches against the attributed
	// day, including every batch child. Probe the physical stream separately
	// from attributed history: a combined OR can scan the entire archive
	// when PostgreSQL switches a prepared statement to a generic plan.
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
	    OR EXISTS (SELECT FROM raw_stream_messages WHERE stream_key=$3 AND `+tradeStreamException+`)
	    OR EXISTS (SELECT FROM raw_stream_messages r
	        WHERE r.account_id=$1 AND r.stream_role='cmd.trade'
	        AND (r.parse_error IS NOT NULL OR r.direction<>'in' OR r.action IS NULL))`,
		q.account, day, "relay:test:v1:huaxin:"+q.account+":cmd.trade").
		Scan(&out.SampledAt, &out.ActiveOrders, &out.PublicationUnknown, &gap)
	if err != nil {
		return OrderTraffic{}, err
	}
	out.Reasons = []string{}
	counts := window.At(scope, out.SampledAt)
	if out.PublicationUnknown {
		out.Reasons = append(out.Reasons, "publication_unknown")
	}
	if gap || counts == nil && !out.PublicationUnknown {
		out.Reasons = append(out.Reasons, "traffic_archive_incomplete")
	}
	out.Complete = len(out.Reasons) == 0
	if out.Complete {
		if sample != nil {
			*sample = trafficSample{revision: revision, day: day, account: q.account, window: window, active: out.ActiveOrders}
		}
		if r != nil {
			r.flow = &submissionFlow{window: window, revision: revision, active: out.ActiveOrders, policy: p}
		}
		remaining := p.Limits.Remaining(*counts)
		out.Counts, out.Remaining = counts, &remaining
	}
	return out, nil
}
