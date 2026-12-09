package futures

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrTerminalLogRequest = errors.New("invalid terminal log request")

type TerminalLogOptions struct {
	Kind, Date, Category, Search, Cursor string
	Limit                                int
}

func (o TerminalLogOptions) Validate() error {
	if !oneOf(o.Kind, "trade", "connection", "monitor", "control") || !oneOf(o.Category, "", "command", "reply", "order", "fill") || o.Limit < 1 || o.Limit > 100 || len(o.Search) > 128 || !utf8.ValidString(o.Search) || strings.ContainsRune(o.Search, 0) || len(o.Cursor) > 1024 {
		return ErrTerminalLogRequest
	}
	if o.Date != "" {
		if d, err := time.Parse("2006-01-02", o.Date); err != nil || d.Format("2006-01-02") != o.Date {
			return ErrTerminalLogRequest
		}
	}
	if o.Kind == "connection" && o.Category != "" {
		return ErrTerminalLogRequest
	}
	if (o.Kind == "monitor" || o.Kind == "control") && o.Category != "" {
		return ErrTerminalLogRequest
	}
	return nil
}

// Body is a string, not re-encoded JSON: SHA256 refers to its original UTF-8 bytes.
// These are observations, not new execution permissions or business projections.
type TerminalLogRow struct {
	ID         string                   `json:"id"`
	At         time.Time                `json:"at"`
	Category   string                   `json:"category"`
	Action     string                   `json:"action"`
	State      string                   `json:"state"`
	Reason     string                   `json:"reason,omitempty"`
	Stream     string                   `json:"stream"`
	EntryID    string                   `json:"entry_id,omitempty"`
	Body       string                   `json:"body"`
	SHA256     string                   `json:"body_sha256"`
	Bytes      int                      `json:"body_bytes"`
	Diagnostic *TerminalOrderDiagnostic `json:"diagnostic,omitempty"`
	Connection *ConnectionObservation   `json:"connection,omitempty"`
	Session    string                   `json:"session,omitempty"`
	Generation *int64                   `json:"generation,omitempty"`
	Monitoring *TerminalMonitoringCount `json:"monitoring,omitempty"`
}

type TerminalLogPage struct {
	Route             QueryRoute                  `json:"route"`
	Items             []TerminalLogRow            `json:"items"`
	ReadAt            time.Time                   `json:"read_at"`
	NextCursor        string                      `json:"next_cursor,omitempty"`
	Coverage          string                      `json:"coverage"`
	HeartbeatSamples  int                         `json:"heartbeat_samples,omitempty"`
	WindowFirst       string                      `json:"window_first,omitempty"`
	WindowLast        string                      `json:"window_last,omitempty"`
	ConnectionCapture *ConnectionLogCaptureStatus `json:"connection_capture,omitempty"`
}

type terminalLogCursor struct {
	At     time.Time
	Domain string
	ID     int64
	Filter string
}

func (r *TerminalReader) Logs(ctx context.Context, account string, o TerminalLogOptions) (TerminalLogPage, error) {
	if !accountPattern.MatchString(account) || o.Validate() != nil {
		return TerminalLogPage{}, ErrTerminalLogRequest
	}
	for index, a := range r.manifest.Accounts {
		if a.Scope.Route.AccountID != account {
			continue
		}
		if a.Scope.validate() != nil || a.Scope.Route.Env != "test" {
			return TerminalLogPage{}, ErrStreamIdentity
		}
		if o.Kind == "control" {
			return r.tradingControlLogs(ctx, a, o)
		}
		if o.Kind == "connection" {
			return r.connectionLogs(ctx, index, o)
		}
		if o.Kind == "monitor" {
			return r.monitoringLogs(ctx, a, o)
		}
		return r.tradeLogs(ctx, a, o)
	}
	return TerminalLogPage{}, ErrOrderRequestMissing
}

func (r *TerminalReader) tradeLogs(ctx context.Context, a TerminalAccountConfig, o TerminalLogOptions) (TerminalLogPage, error) {
	out := TerminalLogPage{Route: a.Scope.Route, Items: []TerminalLogRow{}, ReadAt: time.Now(), Coverage: "persisted_route_trade_records_page"}
	filter, _ := json.Marshal([]string{string(commandRouteBytes(a.Scope.Route)), o.Date, o.Category, o.Search})
	cursor := terminalLogCursor{At: time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC), Domain: "z", ID: 1 << 62, Filter: commandDigest(filter)}
	if o.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(o.Cursor)
		var c terminalLogCursor
		if err != nil || json.Unmarshal(raw, &c) != nil || c.Filter != cursor.Filter || !oneOf(c.Domain, "command", "inbox") || c.ID < 1 || c.At.IsZero() {
			return out, ErrTerminalLogRequest
		}
		cursor = c
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	prefix := strings.TrimSuffix(queryReplyStream(a.Scope.Route), "reply")
	rows, err := tx.QueryContext(ctx, `WITH records AS (
	 SELECT 'command' AS domain,c.command_id AS id,c.registered_at AS at,c.body,c.body_sha256 AS digest,
	 'command' AS category,COALESCE(p.state,'registered') AS state,COALESCE(p.reason,'') AS reason,
	 $2||'cmd.trade' AS stream,COALESCE(p.entry_id,'') AS entry,NULL::jsonb AS source
	 FROM futures_commands c LEFT JOIN futures_test_trade_publications p USING(command_id)
	 WHERE c.route_key=$1 AND c.stream_suffix='cmd.trade'
	 UNION ALL
	 SELECT 'inbox',i.receipt_id,i.received_at,i.body,encode(i.body_sha256,'hex'),
	 CASE WHEN i.stream_key=$2||'reply' THEN 'reply' WHEN convert_from(i.body,'UTF8')::jsonb->>'event_type'='fill.event' THEN 'fill' ELSE 'order' END,
	 i.state,i.reason,i.stream_key,i.entry_id,s.config_json
	 FROM futures_stream_inbox i JOIN futures_stream_receivers s USING(stream_key)
	 WHERE i.stream_key IN ($2||'event',$2||'reply')
	 AND COALESCE(convert_from(i.body,'UTF8')::jsonb->>'event_type',convert_from(i.body,'UTF8')::jsonb->>'action') IN ('order.submit','order.batch.submit','order.cancel','order.event','fill.event','order.cancel.event')
	 ) SELECT domain,id,at,body,digest,category,state,reason,stream,entry,source FROM records
	 WHERE ($3='' OR category=$3) AND ($4='' OR (at AT TIME ZONE 'Asia/Shanghai')::date=NULLIF($4,'')::date)
	 AND ($5='' OR strpos(lower(convert_from(body,'UTF8')),lower($5))>0)
	 AND (at,domain,id)<($6,$7,$8) ORDER BY at DESC,domain DESC,id DESC LIMIT $9`,
		string(commandRouteBytes(a.Scope.Route)), prefix, o.Category, o.Date, o.Search, cursor.At, cursor.Domain, cursor.ID, o.Limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var last terminalLogCursor
	bytesRead := 0
	for rows.Next() {
		var row TerminalLogRow
		var id int64
		var domain string
		var raw, source []byte
		if err = rows.Scan(&domain, &id, &row.At, &raw, &row.SHA256, &row.Category, &row.State, &row.Reason, &row.Stream, &row.EntryID, &source); err != nil {
			return out, err
		}
		if len(out.Items) == o.Limit {
			b, _ := json.Marshal(last)
			out.NextCursor = base64.RawURLEncoding.EncodeToString(b)
			break
		}
		bytesRead += len(raw)
		if bytesRead > 16<<20 {
			return out, ErrAuditCapacity
		}
		if commandDigest(raw) != row.SHA256 {
			return out, ErrStreamIdentity
		}
		var doc struct {
			Action    string     `json:"action"`
			EventType string     `json:"event_type"`
			Routing   QueryRoute `json:"routing"`
			Payload   struct {
				AccountID string `json:"account_id"`
				TradeDate string `json:"trade_date"`
			} `json:"payload"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			return out, ErrStreamIdentity
		}
		if domain == "command" {
			if _, err = DecodeCommand(raw, a.Scope, "cmd.trade"); err != nil {
				return out, err
			}
		} else {
			var config StreamConfig
			if json.Unmarshal(source, &config) != nil || config.Scope != a.Scope || config.SourceID != a.SourceID || doc.Routing != a.Scope.Route || doc.Payload.AccountID != a.Scope.Route.AccountID {
				return out, ErrStreamIdentity
			}
			stream, e1 := config.stream()
			if e1 != nil || stream != row.Stream {
				return out, ErrStreamIdentity
			}
			if doc.EventType == "order.event" {
				e, e1 := DecodeTradeEvent(raw, EventContext{Scope: TradeScope{Route: a.Scope.Route, NativeBrokerID: a.Scope.NativeBrokerID, InvestorID: a.Scope.InvestorID, TradeDate: doc.Payload.TradeDate}})
				if e1 == nil {
					row.Diagnostic = terminalOrderDiagnostic(e, row.EntryID)
				}
			}
		}
		row.ID = domain + ":" + jsonNumber(id)
		row.Action = doc.Action
		if doc.EventType != "" {
			row.Action = doc.EventType
		}
		row.Body = string(raw)
		row.Bytes = len(raw)
		out.Items = append(out.Items, row)
		last = terminalLogCursor{row.At, domain, id, cursor.Filter}
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	if err = tx.Commit(); err != nil {
		return out, err
	}
	return out, nil
}

func (r *TerminalReader) retainedConnectionLogs(ctx context.Context, index int, o TerminalLogOptions) (TerminalLogPage, error) {
	a := r.manifest.Accounts[index]
	out := TerminalLogPage{Route: a.Scope.Route, Items: []TerminalLogRow{}, ReadAt: time.Now(), Coverage: "latest_256_retained_heartbeats_not_full_connection_history"}
	if index >= len(r.sources) {
		return out, ErrStreamIdentity
	}
	current, err := r.currentAccount(ctx, index)
	if err != nil {
		return out, err
	}
	a = current
	client := r.sources[index].reader.client
	prefix := strings.TrimSuffix(queryReplyStream(a.Scope.Route), "reply")
	check := func() error {
		info, e := client.Info(ctx, "server").Result()
		if e != nil {
			return e
		}
		epoch, e := client.Get(ctx, prefix+"cmd.trade:transport-epoch").Result()
		if e != nil || epoch != a.Epoch || !strings.Contains("\n"+info, "\nrun_id:"+a.ServerRunID+"\r\n") {
			return ErrStreamIdentity
		}
		return nil
	}
	if err := check(); err != nil {
		return out, err
	}
	rows, err := client.XRevRangeN(ctx, prefix+"hb", "+", "-", 256).Result()
	if err != nil {
		return out, err
	}
	if len(rows) == 0 {
		return out, ErrStreamIdentity
	}
	if err = check(); err != nil {
		return out, err
	}
	seen := map[string]string{}
	for _, entry := range rows {
		raw, ok := entry.Values["body"].(string)
		if !ok || len(entry.Values) != 1 {
			return out, ErrStreamIdentity
		}
		h, err := DecodeHeartbeat([]byte(raw), a.Scope.Route)
		if err != nil || !h.readOnlyNativeScopeMatches(a.Scope) || !h.assessmentNativeScopeMatches(a.Scope) {
			return out, ErrStreamIdentity
		}
		out.HeartbeatSamples++
		if out.WindowLast == "" {
			out.WindowLast = entry.ID
		}
		out.WindowFirst = entry.ID
		if h.ConnectionObservation == nil {
			continue
		}
		var conflict bool
		add := func(action, at string, generation *int64, reason string) {
			id := commandDigest(mustLogJSON([]any{h.CounterSessionID, action, at, generation}))
			fact := TerminalLogRow{Session: h.CounterSessionID, Action: action, Connection: h.ConnectionObservation}
			digest := connectionFactDigest(fact)
			if previous, ok := seen[id]; ok {
				conflict = conflict || previous != digest
				return
			}
			seen[id] = digest
			t, _ := time.Parse(time.RFC3339Nano, at)
			if o.Date != "" && t.In(time.FixedZone("Asia/Shanghai", 8*3600)).Format("2006-01-02") != o.Date {
				return
			}
			if o.Search != "" && !strings.Contains(strings.ToLower(raw+action), strings.ToLower(o.Search)) {
				return
			}
			out.Items = append(out.Items, TerminalLogRow{ID: id, At: t, Category: "connection", Action: action, State: "observed", Reason: reason, Stream: prefix + "hb", EntryID: entry.ID, Body: raw, SHA256: commandDigest([]byte(raw)), Bytes: len(raw), Connection: h.ConnectionObservation, Session: h.CounterSessionID, Generation: generation})
		}
		if d := h.ConnectionObservation.LastFrontDisconnected; d != nil {
			add("front_disconnected", d.ObservedAt, d.ConnectionGeneration, jsonNumber(d.ReasonCode))
		}
		if l := h.ConnectionObservation.LastLoginSuccess; l != nil {
			add("login_success", l.ObservedAt, &l.ConnectionGeneration, "")
		}
		if conflict {
			return out, ErrStreamIdentity
		}
	}
	sort.Slice(out.Items, func(i, j int) bool {
		if out.Items[i].At.Equal(out.Items[j].At) {
			return out.Items[i].ID > out.Items[j].ID
		}
		return out.Items[i].At.After(out.Items[j].At)
	})
	return out, nil
}

func mustLogJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// decimal IDs stay strings in exported log identities.
func jsonNumber(v int64) string { return strconv.FormatInt(v, 10) }
