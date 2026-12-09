package futures

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrTradingPaused             = errors.New("TEST new order submissions paused")
	ErrTradingControlConflict    = errors.New("TEST trading control revision or request conflict")
	ErrTradingControlUnavailable = errors.New("TEST trading control unavailable")
)

type TradingControlState struct {
	Paused    bool       `json:"paused"`
	Revision  int64      `json:"revision"`
	UpdatedAt *time.Time `json:"updated_at"`
}

type TradingControlRequest struct {
	AccountID        string `json:"account_id"`
	IdempotencyKey   string `json:"idempotency_key"`
	ExpectedRevision int64  `json:"expected_revision"`
	Paused           bool   `json:"paused"`
	Operator         string `json:"operator"`
	Reason           string `json:"reason"`
}

type TradingControlEvent struct {
	SchemaVersion  string                `json:"schema_version"`
	Action         string                `json:"action"`
	Routing        QueryRoute            `json:"routing"`
	Request        TradingControlRequest `json:"request"`
	OperatorSource string                `json:"operator_source"`
	PreviousPaused bool                  `json:"previous_paused"`
	State          TradingControlState   `json:"state"`
	Scope          string                `json:"scope"`
}

type TradingControlResult struct {
	State    TradingControlState `json:"state"`
	Event    TradingControlEvent `json:"event"`
	Replayed bool                `json:"replayed"`
}

func DecodeTradingControlRequest(raw []byte) (TradingControlRequest, error) {
	var r TradingControlRequest
	if len(raw) > 4096 {
		return r, ErrStreamIdentity
	}
	if _, err := parseReply(raw); err != nil {
		return r, ErrStreamIdentity
	}
	f, err := shape(raw, []string{"account_id", "idempotency_key", "expected_revision", "paused", "operator", "reason"}, nil)
	if err != nil || json.Unmarshal(raw, &r) != nil || (string(f["paused"]) != "true" && string(f["paused"]) != "false") || string(f["expected_revision"]) == "null" || !accountPattern.MatchString(r.AccountID) || !orderRequestKey.MatchString(r.IdempotencyKey) || r.ExpectedRevision < 0 || r.ExpectedRevision >= 1<<53 {
		return r, ErrStreamIdentity
	}
	for _, v := range []struct {
		s     string
		limit int
	}{{r.Operator, 80}, {r.Reason, 200}} {
		if !utf8.ValidString(v.s) || strings.TrimSpace(v.s) == "" || utf8.RuneCountInString(v.s) > v.limit || strings.IndexFunc(v.s, unicode.IsControl) >= 0 {
			return r, ErrStreamIdentity
		}
	}
	return r, nil
}

type controlReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func tradingControlLock(route QueryRoute) string {
	return "relay.test.trading-control.v1/" + string(commandRouteBytes(route))
}

func readTradingControl(ctx context.Context, db controlReader, scope CommandScope) (TradingControlState, error) {
	var raw []byte
	var digest string
	var same, paused bool
	var revision int64
	var at time.Time
	err := db.QueryRowContext(ctx, `SELECT scope_json=$2::jsonb,revision,paused,body,body_sha256,recorded_at FROM futures_trading_control_events WHERE route_key=$1 ORDER BY revision DESC LIMIT 1`, string(commandRouteBytes(scope.Route)), mustLogJSON(scope)).Scan(&same, &revision, &paused, &raw, &digest, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return TradingControlState{}, nil
	}
	var event TradingControlEvent
	if err != nil || !same || commandDigest(raw) != digest || json.Unmarshal(raw, &event) != nil || event.SchemaVersion != "relay.trading_control_event.v1" || event.Routing != scope.Route || event.State.Revision != revision || event.State.Paused != paused || event.State.UpdatedAt == nil || !event.State.UpdatedAt.Equal(at) {
		return TradingControlState{}, ErrTradingControlUnavailable
	}
	return event.State, nil
}

func (s *TestOrderService) TradingControl(ctx context.Context, account string) (TradingControlState, error) {
	a, ok := s.accounts[account]
	if !ok || !manualTestRoute(a.Source.Scope.Route) {
		return TradingControlState{}, ErrOrderExecutionOff
	}
	return readTradingControl(ctx, s.store.db, a.Source.Scope)
}

func (s *TestOrderService) ChangeTradingControl(ctx context.Context, r TradingControlRequest) (TradingControlResult, error) {
	var out TradingControlResult
	raw, _ := json.Marshal(r)
	if _, err := DecodeTradingControlRequest(raw); err != nil {
		return out, err
	}
	a, ok := s.accounts[r.AccountID]
	if !ok || !manualTestRoute(a.Source.Scope.Route) {
		return out, ErrOrderExecutionOff
	}
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, tradingControlLock(a.Source.Scope.Route)); err != nil {
		return out, err
	}
	state, err := readTradingControl(ctx, tx, a.Source.Scope)
	if err != nil {
		return out, err
	}
	key := string(commandRouteBytes(a.Source.Scope.Route))
	var old []byte
	var reqSHA, bodySHA string
	err = tx.QueryRowContext(ctx, `SELECT request_sha256,body,body_sha256 FROM futures_trading_control_events WHERE route_key=$1 AND request_key=$2`, key, r.IdempotencyKey).Scan(&reqSHA, &old, &bodySHA)
	if err == nil {
		if reqSHA != commandDigest(raw) {
			return out, ErrTradingControlConflict
		}
		if commandDigest(old) != bodySHA || json.Unmarshal(old, &out.Event) != nil {
			return out, ErrTradingControlUnavailable
		}
		out.State, out.Replayed = state, true
		return out, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if state.Revision != r.ExpectedRevision || state.Paused == r.Paused {
		return out, ErrTradingControlConflict
	}
	var now time.Time
	if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return out, err
	}
	state = TradingControlState{Paused: r.Paused, Revision: state.Revision + 1, UpdatedAt: &now}
	action := "trading.resume"
	if r.Paused {
		action = "trading.pause"
	}
	out.State = state
	out.Event = TradingControlEvent{SchemaVersion: "relay.trading_control_event.v1", Action: action, Routing: a.Source.Scope.Route, Request: r, OperatorSource: "operator_supplied_not_authenticated", PreviousPaused: !r.Paused, State: state, Scope: "new_order_submissions_only"}
	body, _ := json.Marshal(out.Event)
	_, err = tx.ExecContext(ctx, `INSERT INTO futures_trading_control_events(route_key,scope_json,request_key,request_sha256,revision,previous_paused,paused,body,body_sha256,recorded_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, key, mustLogJSON(a.Source.Scope), r.IdempotencyKey, commandDigest(raw), state.Revision, !r.Paused, r.Paused, body, commandDigest(body), now)
	if err != nil {
		return TradingControlResult{}, err
	}
	if err = tx.Commit(); err != nil {
		return TradingControlResult{}, err
	}
	return out, nil
}

// Hold a shared transaction lock only across the final Redis write, not other
// SQL work. Pause takes the exclusive lock and cannot complete during that write.
type tradingControlTransport struct {
	inner queryPublicationTransport
	db    *sql.DB
	scope CommandScope
}

func (g *tradingControlTransport) inspect(ctx context.Context) (queryPublishProof, error) {
	return g.inner.inspect(ctx)
}
func (g *tradingControlTransport) appendQuery(ctx context.Context, p queryPublishProof, raw []byte) (string, bool, error) {
	var d struct {
		Action string `json:"action"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return "", true, nil
	}
	if !manualTestRoute(g.scope.Route) || !oneOf(d.Action, "order.submit", "order.batch.submit") {
		return g.inner.appendQuery(ctx, p, raw)
	}
	tx, err := g.db.BeginTx(ctx, nil)
	if err != nil {
		return "", true, nil
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))`, tradingControlLock(g.scope.Route)); err != nil {
		return "", true, nil
	}
	state, err := readTradingControl(ctx, tx, g.scope)
	if err != nil || state.Paused {
		return "", true, nil
	}
	return g.inner.appendQuery(ctx, p, raw)
}

func (r *TerminalReader) tradingControlLogs(ctx context.Context, a TerminalAccountConfig, o TerminalLogOptions) (TerminalLogPage, error) {
	out := TerminalLogPage{Route: a.Scope.Route, Items: []TerminalLogRow{}, ReadAt: time.Now(), Coverage: "persisted_trading_control_changes"}
	filter := commandDigest(mustLogJSON([]any{a.Scope, "control", o.Date, o.Search}))
	c := terminalLogCursor{At: time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC), Domain: "control", ID: 1 << 62, Filter: filter}
	if o.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(o.Cursor)
		var v terminalLogCursor
		if err != nil || json.Unmarshal(raw, &v) != nil || v.Filter != filter || v.Domain != "control" || v.ID < 1 || v.At.IsZero() {
			return out, ErrTerminalLogRequest
		}
		c = v
	}
	rows, err := r.db.QueryContext(ctx, `SELECT log_id,recorded_at,body,body_sha256 FROM futures_trading_control_events WHERE route_key=$1 AND scope_json=$2::jsonb AND ($3='' OR (recorded_at AT TIME ZONE 'Asia/Shanghai')::date=NULLIF($3,'')::date) AND ($4='' OR strpos(lower(convert_from(body,'UTF8')||CASE WHEN paused THEN '暂停交易' ELSE '恢复交易' END),lower($4))>0) AND (recorded_at,log_id)<($5,$6) ORDER BY recorded_at DESC,log_id DESC LIMIT $7`, string(commandRouteBytes(a.Scope.Route)), mustLogJSON(a.Scope), o.Date, o.Search, c.At, c.ID, o.Limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var row TerminalLogRow
		var raw []byte
		if err = rows.Scan(&id, &row.At, &raw, &row.SHA256); err != nil {
			return out, err
		}
		if len(out.Items) == o.Limit {
			out.NextCursor = base64.RawURLEncoding.EncodeToString(mustLogJSON(c))
			break
		}
		var event TradingControlEvent
		if commandDigest(raw) != row.SHA256 || json.Unmarshal(raw, &event) != nil || event.Routing != a.Scope.Route || event.SchemaVersion != "relay.trading_control_event.v1" || event.State.UpdatedAt == nil || !event.State.UpdatedAt.Equal(row.At) {
			return out, ErrStreamIdentity
		}
		row.ID = "control:" + jsonNumber(id)
		row.Action = event.Action
		row.Category = "control"
		row.State = "applied"
		row.Body = string(raw)
		row.Bytes = len(raw)
		row.Stream = "relay.local.trading_control"
		out.Items = append(out.Items, row)
		c = terminalLogCursor{At: row.At, Domain: "control", ID: id, Filter: filter}
	}
	return out, rows.Err()
}
