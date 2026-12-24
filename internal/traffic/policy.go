package traffic

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type Scope struct {
	Environment, Account string
	// For CTP this is the server's canonical route key, never a browser value.
	FuturesRoute     string
	CounterTradeDate bool
	Day              string
}

func (s Scope) key() string {
	product := "securities"
	if s.FuturesRoute != "" {
		product = "futures"
	}
	return product + ":" + s.Environment + ":" + s.Account
}

type Policy struct {
	Limits   Limits `json:"limits"`
	Paused   bool   `json:"paused"`
	Revision int64  `json:"revision"`
}

type State struct {
	Policy
	Day     string  `json:"day"`
	Counts  *Counts `json:"counts"`
	Problem string  `json:"problem,omitempty"`
}

type reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

var ErrBlocked = errors.New("申报拦截")
var ErrUnavailable = errors.New("申报统计或发布结果待核对，未发送新指令")
var ErrChanged = errors.New("设置已被修改，请重新读取")

func (s Scope) ReadPolicy(ctx context.Context, db reader) (Policy, error) {
	var p Policy
	err := db.QueryRowContext(ctx, `SELECT daily,per_second,cancel_bp,paused,revision FROM order_traffic_settings WHERE scope=$1`, s.key()).Scan(&p.Limits.Daily, &p.Limits.Second, &p.Limits.CancelBP, &p.Paused, &p.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		// Suggested values only. Never silently activate a test policy in production.
		return Policy{Limits: Limits{Daily: 1000, Second: 20, CancelBP: 10000}}, nil
	}
	if err != nil || !p.Limits.Valid() {
		return Policy{}, ErrUnavailable
	}
	return p, nil
}

func (s Scope) Snapshot(ctx context.Context, db *sql.DB) (State, error) {
	p, err := s.ReadPolicy(ctx, db)
	if err != nil {
		return State{}, err
	}
	day, c, err := s.counts(ctx, db)
	v := State{Policy: p, Day: day}
	if err != nil {
		v.Problem = err.Error()
	} else {
		v.Counts = &c
	}
	return v, nil
}

// Observe reads the same publication counters as admission, from the caller's
// repeatable-read snapshot. A missing policy must not expose suggested limits.
func (s Scope) Observe(ctx context.Context, tx *sql.Tx) (Policy, *Counts, error) {
	p, err := s.ReadPolicy(ctx, tx)
	if err != nil || p.Revision <= 0 {
		return Policy{}, nil, ErrUnavailable
	}
	day, c, uncertain, err := s.readCounts(ctx, tx, true)
	if err != nil || day != s.Day {
		return Policy{}, nil, ErrUnavailable
	}
	if uncertain {
		return p, nil, nil
	}
	return p, &c, nil
}

// Window is a discardable observation of attributed units on one snapshot.
// Only ledger can prove that nothing else was published since that snapshot.
type Window struct {
	scope  Scope
	at     time.Time
	counts Counts
	recent []int64 // database microseconds, one per child, ascending
}

func (s Scope) ObserveWindow(ctx context.Context, tx *sql.Tx) (Policy, *Window, error) {
	if !s.CounterTradeDate || s.Environment != "test" || s.FuturesRoute != "" {
		return Policy{}, nil, ErrUnavailable
	}
	if day, err := time.Parse(time.DateOnly, s.Day); err != nil || day.Year() == 0 {
		return Policy{}, nil, ErrUnavailable
	}
	p, err := s.ReadPolicy(ctx, tx)
	if err != nil || p.Revision <= 0 {
		return Policy{}, nil, ErrUnavailable
	}
	w := &Window{scope: s}
	var recent []byte
	var uncertain bool
	err = tx.QueryRowContext(ctx, `WITH t AS (SELECT transaction_timestamp() AS now),`+counterUnits+totalsSelect+`,
	t.now, coalesce(json_agg((extract(epoch FROM at)*1000000)::bigint ORDER BY at)
	FILTER (WHERE at>t.now-interval '1 second'),'[]'::json)
	`+totalsFrom, s.Account, s.Environment, s.Day).Scan(new(string), &w.counts.Orders, &w.counts.Cancels, &w.counts.Second, &uncertain, &w.at, &recent)
	if err != nil || json.Unmarshal(recent, &w.recent) != nil || int64(len(w.recent)) != w.counts.Second {
		return Policy{}, nil, ErrUnavailable
	}
	if uncertain {
		return p, nil, nil
	}
	return p, w, nil
}

// At ages the rolling window without mutating a snapshot shared by readers.
func (w *Window) At(s Scope, now time.Time) *Counts {
	if w == nil || w.scope != s || now.Before(w.at) {
		return nil
	}
	c := w.counts
	for _, us := range w.recent {
		if us > now.Add(-time.Second).UnixMicro() {
			break
		}
		c.Second--
	}
	return &c
}

func (w *Window) PublishedSubmit(s Scope, received time.Time) *Window {
	c := w.At(s, received)
	if c == nil {
		return nil
	}
	recent := make([]int64, c.Second+1)
	copy(recent, w.recent[int64(len(w.recent))-c.Second:])
	recent[c.Second] = received.UnixMicro()
	c.Orders++
	c.Second++
	return &Window{scope: s, at: received, counts: *c, recent: recent}
}

// Recheck policy after the publication lock. A cached count never carries
// permission, and a clock regression cannot free a slot.
func (s Scope) Recheck(ctx context.Context, tx *sql.Tx, w *Window) (Policy, *Counts, error) {
	p, err := s.ReadPolicy(ctx, tx)
	var now time.Time
	if err != nil || p.Revision <= 0 || tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now) != nil {
		return Policy{}, nil, ErrUnavailable
	}
	return p, w.At(s, now), nil
}

func (s Scope) Save(ctx context.Context, db *sql.DB, p Policy) error {
	if !p.Limits.Valid() || p.Revision < 0 {
		return errors.New("阈值无效：单日 1–1000000，速率 1–1000，撤单比例 0.01%–100%")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	if err = s.lock(ctx, tx); err != nil {
		return err
	}
	prev, err := s.ReadPolicy(ctx, tx)
	if err != nil {
		return err
	}
	if p.Revision != prev.Revision {
		return ErrChanged
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO order_traffic_settings(scope,daily,per_second,cancel_bp,paused)
 VALUES($1,$2,$3,$4,$5) ON CONFLICT(scope) DO UPDATE SET daily=excluded.daily,per_second=excluded.per_second,
 cancel_bp=excluded.cancel_bp,paused=excluded.paused,revision=order_traffic_settings.revision+1,updated_at=clock_timestamp()`, s.key(), p.Limits.Daily, p.Limits.Second, p.Limits.CancelBP, p.Paused)
	if err != nil || tx.Commit() != nil {
		return errors.New("设置保存未确认，请核对后再操作")
	}
	return nil
}

// Both the legacy publisher and the registered path archive a single confirmed
// stream entry. Never add intent and archive counts together. An unresolved
// registration is not a confirmed publication or spare capacity.
const securitiesFlow = `WITH t AS (SELECT statement_timestamp() AS now),
flow AS (
 SELECT action,received_at AS at,CASE WHEN action='order.batch.submit'
 THEN jsonb_array_length(body#>'{payload,orders}') ELSE 1 END AS n
 FROM raw_stream_messages,t WHERE account_id=$1 AND stream_role='cmd.trade' AND direction='in'
 AND received_at>=date_trunc('day',t.now,'Asia/Shanghai')
),
unknown AS (
 SELECT EXISTS (SELECT 1 FROM securities_command_intents i CROSS JOIN t
 WHERE i.environment=$2 AND i.account_id=$1 AND i.registered_at>=date_trunc('day',t.now,'Asia/Shanghai')
 AND NOT EXISTS(SELECT FROM securities_command_publications p WHERE p.command_id=i.command_id AND p.account_id=i.account_id)) AS pending
)`

// A simulated day can span midnight or be years away from wall time.
// New orders carry their verified date; a cancel belongs to its original
// order. Ambiguous attribution cannot be counted as spare capacity.
// A TEST archive can contain legacy prod-prefixed imports. Only disregard
// those when both receipt and every attributed unit predate this day's scope.
const counterUnits = `
units AS (
 SELECT r.stream_key,r.action,r.received_at AS at,
 CASE WHEN r.action='order.cancel' THEN (
   SELECT CASE WHEN count(*)=1 THEN min(o.trade_date)::text END FROM orders o
   WHERE o.account_id=r.account_id AND o.gateway_order_id=r.gateway_order_id
 ) WHEN r.action='order.batch.submit' THEN item->>'trade_date'
 ELSE r.body#>>'{payload,trade_date}' END AS day
 FROM raw_stream_messages r
 LEFT JOIN LATERAL jsonb_array_elements(CASE WHEN r.action='order.batch.submit'
 THEN r.body#>'{payload,orders}' END) item ON true
 WHERE r.account_id=$1 AND r.stream_role='cmd.trade' AND r.direction='in'
),
flow AS (SELECT action,at,1 AS n FROM units WHERE day=$3),
unknown AS (
 SELECT EXISTS(SELECT FROM units CROSS JOIN t
 WHERE day IS NULL OR (day<>$3 AND day !~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$')
 OR (stream_key <> 'relay:test:v1:huaxin:'||$1||':cmd.trade' AND (
     stream_key <> 'relay:prod:v1:huaxin:'||$1||':cmd.trade'
     OR day >= $3 OR at >= date_trunc('day',t.now,'Asia/Shanghai')
     OR action IS NULL OR action NOT IN ('order.submit','order.batch.submit','order.cancel'))))
 OR EXISTS(SELECT FROM securities_command_intents i WHERE i.environment=$2 AND i.account_id=$1
 AND NOT EXISTS(SELECT FROM securities_command_publications p WHERE p.command_id=i.command_id AND p.account_id=i.account_id)) AS pending
)`

const futuresFlow = `WITH t AS (SELECT statement_timestamp() AS now),
pub AS (
 SELECT p.action,p.finished_at,p.state FROM futures_test_trade_publications p
 JOIN futures_commands c USING(command_id) CROSS JOIN t WHERE c.route_key=$1
 AND coalesce(p.finished_at,p.attempted_at)>=date_trunc('day',t.now,'Asia/Shanghai')
),
flow AS (SELECT action,finished_at AS at,1 AS n FROM pub WHERE state='published'),
unknown AS (SELECT EXISTS(SELECT FROM pub WHERE state='attempted') AS pending)`

const totalsSelect = `
SELECT (t.now AT TIME ZONE 'Asia/Shanghai')::date::text,
 coalesce(sum(n) FILTER(WHERE action IN ('order.submit','order.batch.submit')),0),
 count(*) FILTER(WHERE action='order.cancel'),
 coalesce(sum(n) FILTER(WHERE at>t.now-interval '1 second'),0),
 unknown.pending OR coalesce(bool_or(at>t.now OR n IS NULL OR n<1 OR action NOT IN ('order.submit','order.batch.submit','order.cancel')) FILTER(WHERE at IS NOT NULL),false)`
const totalsFrom = `
 FROM t CROSS JOIN unknown LEFT JOIN flow ON true GROUP BY t.now,unknown.pending`
const totals = totalsSelect + totalsFrom

func (s Scope) counts(ctx context.Context, db reader) (string, Counts, error) {
	day, c, uncertain, err := s.readCounts(ctx, db, false)
	if err != nil || uncertain {
		return day, Counts{}, ErrUnavailable
	}
	return day, c, nil
}

func (s Scope) readCounts(ctx context.Context, db reader, pinned bool) (string, Counts, bool, error) {
	var day string
	var c Counts
	var uncertain bool
	query, args := securitiesFlow, []any{s.Account, s.Environment}
	if s.CounterTradeDate {
		d, err := time.Parse(time.DateOnly, s.Day)
		if err != nil || d.Year() == 0 || s.Environment != "test" || s.FuturesRoute != "" {
			return "", Counts{}, false, ErrUnavailable
		}
		// The reader timestamps its snapshot at transaction start. A sender
		// must continue to evaluate its own instant after taking the lock.
		query, args = `WITH t AS (SELECT statement_timestamp() AS now),`+counterUnits, append(args, s.Day)
		if pinned {
			query = `WITH t AS (SELECT transaction_timestamp() AS now),` + counterUnits
		}
	} else if s.FuturesRoute != "" {
		query, args = futuresFlow, []any{s.FuturesRoute}
	}
	err := db.QueryRowContext(ctx, query+totals, args...).Scan(&day, &c.Orders, &c.Cancels, &c.Second, &uncertain)
	if s.CounterTradeDate {
		day = s.Day
	}
	return day, c, uncertain, err
}

func (s Scope) lock(ctx context.Context, tx *sql.Tx) error {
	var ok bool
	if tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('relay.traffic:'||$1,0))`, s.key()).Scan(&ok) != nil {
		return ErrUnavailable
	}
	if !ok {
		return fmt.Errorf("%w：同账户正在提交，请核对后再操作", ErrBlocked)
	}
	return nil
}

// CheckTx runs after idempotent replay detection. Keep the lock through the
// confirmed archive (securities) or the durable attempted marker (CTP).
func (s Scope) CheckTx(ctx context.Context, tx *sql.Tx, cancel bool, n int64) (string, error) {
	// Accounts with no policy must not contend with concurrent publications.
	p, err := s.ReadPolicy(ctx, tx)
	if err != nil || p.Revision == 0 {
		return "", err
	}
	return s.checkConfigured(ctx, tx, cancel, n)
}

func (s Scope) checkConfigured(ctx context.Context, tx *sql.Tx, cancel bool, n int64) (string, error) {
	if err := s.lock(ctx, tx); err != nil {
		return "", err
	}
	return s.Check(ctx, tx, cancel, n)
}

// Check is also used before CTP registration to reject an over-limit
// request before allocating a close reservation. Publication rechecks it.
func (s Scope) Check(ctx context.Context, tx reader, cancel bool, n int64) (string, error) {
	p, err := s.ReadPolicy(ctx, tx)
	if err != nil || p.Revision == 0 {
		return "", err
	}
	_, c, err := s.counts(ctx, tx)
	if err != nil {
		return "", err
	}
	warn, err := p.Limits.Check(c, cancel, p.Paused, n)
	if err != nil {
		return "", fmt.Errorf("%w：%s", ErrBlocked, err)
	}
	return warn, nil
}

func (s Scope) Acquire(ctx context.Context, db *sql.DB, cancel bool, n int64) (func(), string, error) {
	// Avoid reserving a second pool connection on accounts with no policy.
	p, err := s.ReadPolicy(ctx, db)
	if err != nil {
		return nil, "", err
	}
	if p.Revision == 0 {
		return func() {}, "", nil
	}
	tx, err := s.LockPublisher(ctx, db)
	if err != nil {
		return nil, "", err
	}
	warn, err := s.Check(ctx, tx, cancel, n)
	if err != nil {
		tx.Rollback()
		return nil, "", err
	}
	return func() { tx.Rollback() }, warn, nil
}

// LockPublisher serializes policy changes and publications through archive
// completion. Locking alone never authorizes sending. Account reservations
// check traffic and future cancellation capacity on one observation.
func (s Scope) LockPublisher(ctx context.Context, db *sql.DB) (*sql.Tx, error) {
	if db == nil || db.Stats().MaxOpenConnections == 1 {
		return nil, ErrUnavailable
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, ErrUnavailable
	}
	if err := s.lock(ctx, tx); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}
