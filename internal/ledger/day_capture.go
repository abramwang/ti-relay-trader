package ledger

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"ti-relay-trader/internal/timeutil"
)

// Verify the login covering the original command pair, never today's login.
// Numbered replies must additionally match the archived heartbeat generation.
func verifyDayCapture(ctx context.Context, db Queryer, route BrokerCloseRoute, kind, day string, start time.Time, meta PositionBaseline, assets, positions []baselineRawReply) (string, error) {
	inWindow := func(at time.Time) bool {
		t := at.In(timeutil.Location())
		return captureBusinessTime(kind, day, at) && (kind != "broker_close" || t.Hour()*60+t.Minute() < 15*60+30)
	}
	if !inWindow(start) || len(assets) != 1 || len(positions) == 0 {
		return "", nil
	}
	prefix := strings.TrimSuffix(route.ReplyStream, ":reply")
	rows, err := db.QueryContext(ctx, `SELECT body_text,received_at,
		COALESCE(stream_role='cmd.query' AND account_id=$2 AND direction='in' AND parse_error IS NULL
		AND message_type='command' AND origin_message_id=body->>'message_id' AND action=body->>'action'
		AND request_id=body->>'request_id' AND idempotency_key=body->>'idempotency_key' AND body=body_text::jsonb,false)
		FROM raw_stream_messages WHERE stream_key=$1 AND origin_message_id IN ($3,$4)
		ORDER BY received_at,raw_message_pk LIMIT 3`, prefix+":cmd.query", route.AccountID, meta.AssetQueryMessageID, meta.PositionQueryMessageID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var first, last time.Time
	for _, step := range []struct {
		action, message string
		pages           []baselineRawReply
	}{
		{"account.asset.query", meta.AssetQueryMessageID, assets},
		{"account.positions.query", meta.PositionQueryMessageID, positions},
	} {
		if !rows.Next() {
			return "", rows.Err()
		}
		var raw []byte
		var at time.Time
		var valid bool
		if err := rows.Scan(&raw, &at, &valid); err != nil {
			return "", err
		}
		var cmd struct {
			Protocol string            `json:"protocol"`
			Request  string            `json:"request_id"`
			Type     string            `json:"message_type"`
			Message  string            `json:"message_id"`
			Action   string            `json:"action"`
			Sent     time.Time         `json:"sent_at"`
			Payload  map[string]string `json:"payload"`
		}
		if !valid || ValidateCurrentBaselineSourceJSON(raw) != nil || json.Unmarshal(raw, &cmd) != nil ||
			cmd.Protocol != "relay.stream.v1" || cmd.Type != "command" || cmd.Message != step.message ||
			cmd.Action != step.action || len(cmd.Payload) != 1 || cmd.Payload["account_id"] != route.AccountID ||
			!inWindow(cmd.Sent) || !inWindow(at) || cmd.Sent.Before(start) || cmd.Sent.Before(last) ||
			at.Before(cmd.Sent.Truncate(time.Microsecond)) || at.After(step.pages[0].ReceivedAt) {
			return "", nil
		}
		if first.IsZero() {
			first = cmd.Sent.Truncate(time.Microsecond)
		}
		for _, page := range step.pages {
			if page.login != nil && page.login.Request != cmd.Request {
				return "", nil
			}
			var header struct {
				Produced time.Time `json:"produced_at"`
				Date     string    `json:"trade_date"`
			}
			if !inWindow(page.ReceivedAt) || page.ReceivedAt.Before(at) || json.Unmarshal(page.Body, &header) != nil ||
				!inWindow(header.Produced) || !page.withinQueryWindow(cmd.Sent, header.Produced) ||
				(page.login != nil && !page.observedBy(header.Produced, page.ReceivedAt)) ||
				(header.Date != "" && header.Date != day && header.Date != strings.ReplaceAll(day, "-", "")) {
				return "", nil
			}
			last = page.ReceivedAt
		}
	}
	if rows.Next() || rows.Err() != nil {
		return "", rows.Err()
	}
	var generation int64
	if login := assets[0].login; login != nil {
		generation = login.Generation
	}
	return captureLogin(ctx, db, prefix+":hb", route, day, first, last, meta.CounterSessionID, generation)
}

func captureLogin(ctx context.Context, db Queryer, key string, route BrokerCloseRoute, day string, first, last time.Time, session string, generation int64) (string, error) {
	const gap = 30 * time.Second
	rows, err := db.QueryContext(ctx, `SELECT body_text,received_at,
		COALESCE(account_id=$2 AND direction='out' AND parse_error IS NULL AND body=body_text::jsonb,false)
		FROM raw_stream_messages WHERE stream_key=$1 AND stream_role='hb' AND received_at BETWEEN $3 AND $4
		ORDER BY received_at DESC,raw_message_pk DESC`, key, route.AccountID, first.Add(-gap), last)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	date := strings.ReplaceAll(day, "-", "")
	clockLead := time.Microsecond // legacy receipt precision
	if generation > 0 {
		clockLead = HuaxinClockSkew
	}
	next := last
	for rows.Next() {
		var raw []byte
		var at time.Time
		var valid bool
		if err := rows.Scan(&raw, &at, &valid); err != nil {
			return "", err
		}
		var hb struct {
			captureReplyHeader
			Date       string `json:"trade_date"`
			Generation int64  `json:"connection_generation"`
			Payload    struct {
				Generation int64  `json:"connection_generation"`
				Date       string `json:"trade_date"`
				Session    string `json:"counter_session_id"`
				Managed    string `json:"managed_account_id"`
				State      string `json:"state"`
				Broker     bool   `json:"broker_ready"`
				Redis      bool   `json:"redis_ready"`
			} `json:"payload"`
		}
		if !valid || next.Sub(at) > gap || ValidateCurrentBaselineSourceJSON(raw) != nil || json.Unmarshal(raw, &hb) != nil ||
			hb.Protocol != "relay.stream.v1" || hb.MessageType != "heartbeat" || hb.MessageID == "" ||
			hb.Route.Env != "test" || hb.Route.BrokerID != route.BrokerID || hb.Route.GatewayID != route.GatewayID ||
			hb.Route.AccountID != route.AccountID || hb.Payload.Managed != route.AccountID ||
			hb.ProducedAt.After(at.Add(clockLead)) || next.Sub(hb.ProducedAt) > gap ||
			hb.Date != date || hb.Payload.Date != date || hb.Payload.State != "UP" || !hb.Payload.Broker || !hb.Payload.Redis ||
			hb.Generation != generation || hb.Payload.Generation != generation ||
			generation > 0 && hb.CounterSessionID != session ||
			strings.TrimSpace(hb.Payload.Session) == "" || (hb.CounterSessionID != "" && hb.CounterSessionID != hb.Payload.Session) ||
			(session != "" && hb.Payload.Session != session) {
			return "", nil
		}
		session, next = hb.Payload.Session, at
		if !at.After(first) {
			return session, nil
		}
	}
	return "", rows.Err()
}
