package futures

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// Counts are reconstructed from durable, confirmed publications. No browser
// threshold is retroactively represented as a historical alert configuration.
type TerminalMonitoringCount struct {
	Scope       string `json:"scope"`
	TradeDate   string `json:"trade_date"`
	SubmitCount int64  `json:"submit_count"`
	CancelCount int64  `json:"cancel_count"`
}

func (r *TerminalReader) monitoringLogs(ctx context.Context, a TerminalAccountConfig, o TerminalLogOptions) (TerminalLogPage, error) {
	out := TerminalLogPage{Route: a.Scope.Route, Items: []TerminalLogRow{}, ReadAt: time.Now(), Coverage: "durable_publication_running_totals_not_sdk_calls"}
	filter, _ := json.Marshal([]string{string(commandRouteBytes(a.Scope.Route)), a.SourceID, "monitor", o.Date, o.Search})
	cursor := terminalLogCursor{At: time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC), Domain: "monitor", ID: 1 << 62, Filter: commandDigest(filter)}
	if o.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(o.Cursor)
		var c terminalLogCursor
		if err != nil || json.Unmarshal(raw, &c) != nil || c.Filter != cursor.Filter || c.Domain != "monitor" || c.ID < 1 || c.At.IsZero() {
			return out, ErrTerminalLogRequest
		}
		cursor = c
	}
	if r.db == nil || a.SourceID == "" {
		return out, ErrStreamIdentity
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	// Apply date/search/cursor AFTER the day-wide window counts. Pagination or
	// looking up a single order must not reset cumulative monitoring statistics.
	rows, err := tx.QueryContext(ctx, `WITH confirmed AS (
 SELECT c.command_id,p.finished_at AS at,c.body,c.body_sha256,p.entry_id,p.action,
 p.target_json->'target'->>'trade_date' AS day,p.target_json->'target'->>'counter_session_id' AS session,
 p.target_json->'target'->>'connection_generation' AS generation
 FROM futures_commands c JOIN futures_test_trade_publications p USING(command_id)
 WHERE c.route_key=$1 AND c.stream_suffix='cmd.trade' AND c.scope_json=$2::jsonb
 AND p.target_json->'target'->>'source_id'=$3 AND p.state='published'
 ), counted AS (
 SELECT *,count(*) FILTER(WHERE action='order.submit') OVER w AS submits,
 count(*) FILTER(WHERE action='order.cancel') OVER w AS cancels
 FROM confirmed WINDOW w AS (PARTITION BY day ORDER BY at,command_id ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW)
 ) SELECT command_id,at,body,body_sha256,entry_id,action,day,session,generation::bigint,submits,cancels FROM counted
 WHERE ($4='' OR (at AT TIME ZONE 'Asia/Shanghai')::date=NULLIF($4,'')::date)
 AND ($5='' OR strpos(lower(convert_from(body,'UTF8')),lower($5))>0)
 AND (at,command_id)<($6,$7) ORDER BY at DESC,command_id DESC LIMIT $8`,
		string(commandRouteBytes(a.Scope.Route)), mustLogJSON(a.Scope), a.SourceID, o.Date, o.Search, cursor.At, cursor.ID, o.Limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var last terminalLogCursor
	bytesRead := 0
	for rows.Next() {
		var row TerminalLogRow
		var id, generation int64
		var raw []byte
		count := TerminalMonitoringCount{Scope: "relay_published_commands"}
		if err = rows.Scan(&id, &row.At, &raw, &row.SHA256, &row.EntryID, &row.Action, &count.TradeDate, &row.Session, &generation, &count.SubmitCount, &count.CancelCount); err != nil {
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
		command, e := DecodeCommand(raw, a.Scope, "cmd.trade")
		_, entryErr := streamID(row.EntryID)
		if e != nil || command.Action != row.Action || commandDigest(raw) != row.SHA256 || !validDay(count.TradeDate) || generation < 1 || row.Session == "" || count.SubmitCount < 0 || count.CancelCount < 0 || entryErr != nil || row.EntryID == "0-0" {
			return out, ErrStreamIdentity
		}
		row.ID = "monitor:" + jsonNumber(id)
		row.Category = "monitor"
		row.State = "published"
		row.Stream = strings.TrimSuffix(queryReplyStream(a.Scope.Route), "reply") + "cmd.trade"
		row.Body = string(raw)
		row.Bytes = len(raw)
		row.Generation = &generation
		row.Monitoring = &count
		out.Items = append(out.Items, row)
		last = terminalLogCursor{At: row.At, Domain: "monitor", ID: id, Filter: cursor.Filter}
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
