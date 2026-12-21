package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

// DayOrderCapture is read-only evidence, not a new order event. Read the
// final query pages, current fill ledger and cancel attempts in one snapshot.
type DayOrderCapture struct {
	RunID                 string
	NativeAccountID       string
	StartedAt, CapturedAt time.Time
	Orders, Fills         DayOrderPages
	Trades                map[string][]DayOrderTrade
	Blocked               map[string]bool
	PaperEvents           map[string]PaperWorkingEvent
}

type PaperWorkingEvent struct {
	ID    string
	Order trading.Order
}

type DayOrderTrade struct {
	ID, Symbol, Exchange, Side string
	Qty                        int64
	Price                      float64
}

type DayOrderPages struct {
	MessageID, RequestID string
	Bodies               [][]byte
}

// A terminal reply to a filtered query does not prove that no fills exist.
// Require the original account-wide command, not just a success flag in a job.
func (c DayOrderCapture) readPages(ctx context.Context, tx *sql.Tx, route BrokerCloseRoute, day, action string, t baselineQueryTerminal) (DayOrderPages, error) {
	var p DayOrderPages
	if t.AccountID != route.AccountID || t.Action != action || !t.Success || !t.Terminal ||
		t.Contradictory || t.TerminalCount != 1 || t.MessageID == "" || t.ReplyCount < 1 || t.ReplyCount > positionBaselineMaxReplies {
		return p, nil
	}
	var requestID, sent string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(body->>'request_id',''), COALESCE(body->>'sent_at','')
		FROM raw_stream_messages WHERE account_id=$1 AND origin_message_id=$2 AND direction='in'
		AND stream_key=$3 AND stream_role='cmd.query' AND action=$4 AND COALESCE(parse_error,'')=''
		AND body->>'message_type'='command' AND body->>'message_id'=$2 AND body->>'action'=$4
		AND body->>'protocol'='relay.stream.v1' AND received_at BETWEEN $5 AND $6
		AND body->'payload'->>'account_id'=$1
		AND ((body->'payload') - 'account_id' - 'trade_date')='{}'::jsonb
		AND (NOT (body->'payload' ? 'trade_date') OR body->'payload'->>'trade_date' IN ($7,$8))`,
		route.AccountID, t.MessageID, strings.TrimSuffix(route.ReplyStream, ":reply")+":cmd.query", action,
		c.StartedAt, c.CapturedAt, day, strings.ReplaceAll(day, "-", "")).Scan(&requestID, &sent)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil || requestID == "" {
		return p, err
	}
	sentAt, err := time.Parse(time.RFC3339Nano, sent)
	if err != nil || sentAt.Before(c.StartedAt) || sentAt.After(c.CapturedAt) {
		return p, nil
	}
	replies, err := loadRoutedBaselineReplies(ctx, tx, route.AccountID, t.MessageID, route.ReplyStream)
	if err != nil || len(replies) != t.ReplyCount {
		return p, err
	}
	for _, r := range replies {
		if r.ParseError != "" || r.ReceivedAt.Before(sentAt) || r.ReceivedAt.After(c.CapturedAt) {
			return DayOrderPages{}, nil
		}
		p.Bodies = append(p.Bodies, r.Body)
	}
	p.MessageID, p.RequestID = t.MessageID, requestID
	return p, nil
}

// Legacy Huaxin uses the logical account on the envelope but the native
// securities account in each row. Only the same capture's routed asset
// receipt can establish this alias; never guess it from an account suffix.
func (c DayOrderCapture) nativeAccount(ctx context.Context, tx *sql.Tx, route BrokerCloseRoute, day string, at time.Time, t baselineQueryTerminal) (string, error) {
	// Use the same two-second clock allowance as the legacy refresh job
	// only for OC's observation timestamp. Local command/receipt times stay
	// inside the batch, and the broker_close timestamp must match exactly.
	if !captureBusinessTime("broker_close", day, at) ||
		at.Before(c.StartedAt.Add(-2*time.Second)) || at.After(c.CapturedAt) || t.ReplyCount != 1 {
		return "", nil
	}
	p, err := c.readPages(ctx, tx, route, day, "account.asset.query", t)
	if err != nil || len(p.Bodies) != 1 {
		return "", err
	}
	var e baselineReplyEnvelope
	if ValidateCurrentBaselineSourceJSON(p.Bodies[0]) != nil || json.Unmarshal(p.Bodies[0], &e) != nil ||
		e.Protocol != "relay.stream.v1" || e.MessageType != "reply" || e.Action != t.Action || e.ResultType != "asset_page" ||
		e.Status != "completed" || !e.Chunk.IsLast || e.MessageID == "" || e.OriginMessageID != t.MessageID ||
		e.Route.Env != "prod" || e.Route.AccountID != route.AccountID || e.Route.BrokerID != route.BrokerID ||
		e.Route.GatewayID != route.GatewayID || !e.ProducedAt.Equal(at) || e.Payload.Account == nil {
		return "", nil
	}
	return e.Payload.Account.AccountID, nil
}

type publishedCapture struct {
	DayOrderCapture
	cashAt time.Time
	terms  captureQueryTerminals
}

// Both day-order expiry and the read-only close review must use the
// published capture, not the latest successful refresh for this account.
func (repo *Repository) publishedDayCapture(ctx context.Context, tx *sql.Tx, route BrokerCloseRoute, day string) (publishedCapture, error) {
	var c, empty publishedCapture
	var observed string
	var raw []byte
	// Only the published account/day capture, never a newer ad-hoc query or
	// a report from a different account group, can expire a legacy order.
	err := tx.QueryRowContext(ctx, `SELECT a.raw_payload->>'run_id',a.captured_at,j.report_json,COALESCE(a.raw_payload#>>'{broker_asset,updated_at}','')
	FROM asset_snapshots a JOIN job_runs j ON j.trade_date=a.trade_date
	AND j.report_json->'broker_close_snapshot'->'result'->>'run_id'=a.raw_payload->>'run_id'
	WHERE a.account_id=$1 AND a.trade_date=$2::date AND a.snapshot_type='broker_close'
	AND a.raw_payload->>'source'='post_close_capture' AND NOT (a.raw_payload ? 'relay_job_scope')
	AND j.job_name='post_close_capture' AND j.finished_at IS NOT NULL AND NOT j.skipped
	AND j.report_json#>'{trading_day,is_trading_day}'='true'::jsonb
	AND NOT (j.report_json ? 'relay_job_scope') AND j.report_json->'dry_run'='false'::jsonb
	AND j.report_json->'skip_refresh'='false'::jsonb
	ORDER BY j.updated_at DESC LIMIT 1`, route.AccountID, day).Scan(&c.RunID, &c.CapturedAt, &raw, &observed)
	if errors.Is(err, sql.ErrNoRows) {
		return empty, nil
	}
	if err != nil {
		return empty, err
	}
	var report baselineJobReport
	if json.Unmarshal(raw, &report) != nil {
		// An incompatible historical job report cannot prove expiry, but
		// must not make the underlying broker orders unreadable.
		return empty, nil
	}
	result := report.Capture.Result
	completed, err := time.Parse(time.RFC3339Nano, result.CompletedAt)
	if err != nil || c.RunID == "" || !captureBusinessTime("broker_close", day, c.CapturedAt) ||
		completed.Before(c.CapturedAt) || completed.After(repo.now()) || result.SnapshotType != "broker_close" ||
		strings.ReplaceAll(result.TradeDate, "-", "") != strings.ReplaceAll(day, "-", "") || (result.DryRun != nil && *result.DryRun) {
		return empty, nil
	}
	published := false
	for _, a := range result.Accounts {
		if a.AccountID == route.AccountID {
			if published || !a.AssetWritten || len(a.Errors) > 0 {
				return empty, nil
			}
			published = true
		}
	}
	if !published {
		return empty, nil
	}
	for _, account := range report.Accounts {
		if account.AccountID != route.AccountID {
			continue
		}
		f := account.Freshness
		if !c.StartedAt.IsZero() || account.SnapshotBlocked || !f.OK || len(account.Errors) > 0 {
			return empty, nil
		}
		c.StartedAt, err = time.Parse(time.RFC3339Nano, f.StartedAt)
		if err != nil || !captureBusinessTime("broker_close", day, c.StartedAt) || c.StartedAt.After(c.CapturedAt) {
			return empty, nil
		}
		if !f.AssetFresh {
			return empty, nil
		}
		c.cashAt, err = time.Parse(time.RFC3339Nano, observed)
		if err != nil {
			return empty, nil
		}
		c.NativeAccountID, err = c.nativeAccount(ctx, tx, route, day, c.cashAt, f.Terminals.Asset)
		if err != nil || c.NativeAccountID == "" || (route.NativeAccountID != "" && route.NativeAccountID != c.NativeAccountID) {
			return empty, err
		}
		c.terms = f.Terminals
	}
	if c.NativeAccountID == "" {
		return empty, nil
	}
	return c, nil
}

// There is no production close job on the exchange-hours simulator. Bind
// the last actual order event to its raw archive before inferring expiry.
// Never fall back to an older working event when the latest update conflicts.
func paperWorkingEvents(ctx context.Context, tx *sql.Tx, route BrokerCloseRoute, day string, ids []string) (map[string]PaperWorkingEvent, error) {
	rows, err := tx.QueryContext(ctx, `WITH latest AS (
		SELECT DISTINCT ON (gateway_order_id) *
		FROM order_events WHERE account_id=$1 AND trade_date=$2::date
		AND gateway_order_id=ANY($3::text[]) AND event_type='order.event'
		ORDER BY gateway_order_id,received_at DESC,order_event_pk DESC
	)
	SELECT e.gateway_order_id,COALESCE(e.event_id,''),e.payload->'order'
	FROM latest e JOIN raw_stream_messages m USING (stream_key,stream_id)
	WHERE e.stream_key=$4 AND e.gateway_status='working' AND NOT e.is_terminal
	AND m.direction='out' AND m.stream_role='event' AND m.event_type='order.event'
	AND m.parse_error IS NULL AND m.account_id=$1 AND m.origin_message_id=e.origin_message_id
	AND e.origin_message_id=e.payload#>>'{order,origin_message_id}'
	AND m.body#>>'{routing,env}'='test' AND m.body#>>'{routing,broker_id}'='huaxin'
	AND m.body#>>'{routing,account_id}'=$1 AND m.body#>>'{routing,gateway_id}'=$1
	AND m.body#>>'{payload,gateway_order_id}'=e.gateway_order_id
	AND m.body#>>'{payload,order_id}'=e.payload#>>'{order,order_id}'
	AND m.body#>>'{payload,order_stream_id}'=e.payload#>>'{order,order_stream_id}'
	AND m.body#>>'{payload,symbol}'=e.payload#>>'{order,symbol}'
	AND m.body#>>'{payload,exchange}'=e.payload#>>'{order,exchange}'
	AND m.body#>>'{payload,trade_side}'=e.payload#>>'{order,trade_side}'
	AND m.body#>>'{payload,business_type}'='S'
	AND m.body#>>'{payload,order_qty}'=e.payload#>>'{order,order_qty}'
	AND m.body#>>'{payload,cum_filled_qty}'=e.payload#>>'{order,cum_filled_qty}'
	AND m.body#>>'{payload,leaves_qty}'=e.payload#>>'{order,leaves_qty}'
	AND m.body#>>'{payload,trade_date}' IN (to_char(e.trade_date,'YYYYMMDD'),to_char(e.trade_date,'YYYY-MM-DD'))
	AND m.body#>'{payload,is_terminal}'='false'::jsonb
	AND m.body#>>'{payload,gateway_status}' IN ('working','partially_filled')
	AND (NOT (m.body->'payload' ? 'time_in_force') OR lower(m.body#>>'{payload,time_in_force}')='day')
	AND NOT EXISTS (SELECT 1 FROM securities_command_intents i
		WHERE i.environment='test' AND i.account_id=e.account_id AND i.action='order.cancel'
		AND i.body_text::jsonb#>>'{payload,gateway_order_id}'=e.gateway_order_id
		AND (i.registered_at AT TIME ZONE 'Asia/Shanghai')::date=e.trade_date
		AND NOT EXISTS (SELECT 1 FROM order_cancel_attempts a WHERE a.account_id=e.account_id
			AND a.trade_date=e.trade_date AND a.gateway_order_id=e.gateway_order_id
			AND a.origin_message_id=i.message_id AND a.status='rejected' AND NOT a.reconciliation_required))`,
		route.AccountID, day, ids, strings.TrimSuffix(route.ReplyStream, ":reply")+":event")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make(map[string]PaperWorkingEvent)
	for rows.Next() {
		var id string
		var raw []byte
		var event PaperWorkingEvent
		if err := rows.Scan(&id, &event.ID, &raw); err != nil {
			return nil, err
		}
		if json.Unmarshal(raw, &event.Order) == nil && event.ID != "" && event.Order.GatewayOrderID == id && event.Order.TradeDate == day {
			events[id] = event
		}
	}
	return events, rows.Err()
}

func (repo *Repository) dayOrderSource(ctx context.Context, tx *sql.Tx, route BrokerCloseRoute, day string, ids []string) (DayOrderCapture, error) {
	var empty DayOrderCapture
	if !route.valid() {
		if route.AccountID == "" || route.GatewayID != route.AccountID || route.ReplyStream != "relay:test:v1:huaxin:"+route.AccountID+":reply" {
			return empty, ErrInvalidLedgerInput
		}
		c := DayOrderCapture{StartedAt: timeutil.AShareTradingDayClose(day), CapturedAt: repo.now()}
		if c.StartedAt.IsZero() || c.CapturedAt.Before(c.StartedAt) {
			return empty, nil
		}
		events, err := paperWorkingEvents(ctx, tx, route, day, ids)
		c.PaperEvents = events
		return c, err
	}
	src, err := repo.publishedDayCapture(ctx, tx, route, day)
	if err != nil || src.RunID == "" {
		return empty, err
	}
	c := src.DayOrderCapture
	c.Orders, err = c.readPages(ctx, tx, route, day, "order.list.query", src.terms.Orders)
	if err != nil {
		return empty, err
	}
	c.Fills, err = c.readPages(ctx, tx, route, day, "fill.list.query", src.terms.Fills)
	if err != nil {
		return empty, err
	}
	if c.Orders.MessageID == "" || c.Fills.MessageID == "" || c.Orders.MessageID == c.Fills.MessageID {
		return empty, nil
	}
	return c, nil
}

func (repo *Repository) DayOrderEvidence(ctx context.Context, route BrokerCloseRoute, day string, ids []string) (DayOrderCapture, error) {
	var empty DayOrderCapture
	db, ok := repo.exec.(*sql.DB)
	if !ok || route.BrokerID != "huaxin" || len(ids) == 0 {
		return empty, ErrInvalidLedgerInput
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	c, err := repo.dayOrderSource(ctx, tx, route, day, ids)
	if err != nil || (c.RunID == "" && len(c.PaperEvents) == 0) {
		return empty, err
	}
	c.Blocked = map[string]bool{}
	year, month, date := c.StartedAt.In(timeutil.Location()).Date()
	start := time.Date(year, month, date, 0, 0, 0, 0, timeutil.Location())
	rows, err := tx.QueryContext(ctx, `SELECT gateway_order_id FROM order_cancel_attempts
	WHERE account_id=$1 AND trade_date=$2::date AND gateway_order_id=ANY($3::text[])
	AND (status<>'rejected' OR reconciliation_required)
	UNION SELECT gateway_order_id FROM raw_stream_messages
	WHERE account_id=$1 AND gateway_order_id=ANY($3::text[]) AND direction='out'
	AND received_at >= $4 AND received_at < $4::timestamptz + interval '24 hours'
	AND (code='COMMAND_OUTCOME_UNKNOWN' OR status IN ('timeout','outcome_unknown','unknown')
		OR body#>>'{payload,reconciliation_required}'='true')
	UNION SELECT COALESCE(m.gateway_order_id,m.body->'payload'->>'gateway_order_id') FROM raw_stream_messages m
	WHERE m.account_id=$1 AND m.direction='in' AND m.message_type='command' AND m.action='order.cancel'
	AND m.received_at >= $4 AND m.received_at < $4::timestamptz + interval '24 hours'
	AND COALESCE(m.gateway_order_id,m.body->'payload'->>'gateway_order_id')=ANY($3::text[])
	AND NOT EXISTS (SELECT 1 FROM order_cancel_attempts x WHERE x.account_id=m.account_id AND x.trade_date=$2::date
	AND x.gateway_order_id=COALESCE(m.gateway_order_id,m.body->'payload'->>'gateway_order_id')
	AND x.origin_message_id=m.body->>'message_id' AND x.status='rejected' AND NOT x.reconciliation_required)`, route.AccountID, day, ids, start)
	if err != nil {
		return empty, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return empty, err
		}
		c.Blocked[id] = true
	}
	if err = rows.Err(); err != nil {
		return empty, err
	}
	c.Trades = map[string][]DayOrderTrade{}
	rows, err = tx.QueryContext(ctx, `SELECT gateway_order_id,fill_id,symbol,exchange,trade_side,qty,price FROM fills
	WHERE account_id=$1 AND trade_date=$2::date AND gateway_order_id=ANY($3::text[])`, route.AccountID, day, ids)
	if err != nil {
		return empty, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var f DayOrderTrade
		if err = rows.Scan(&id, &f.ID, &f.Symbol, &f.Exchange, &f.Side, &f.Qty, &f.Price); err != nil {
			return empty, err
		}
		if strings.HasPrefix(f.ID, "relay-summary:") {
			c.Blocked[id] = true
		}
		c.Trades[id] = append(c.Trades[id], f)
	}
	return c, rows.Err()
}
