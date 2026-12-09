package futures

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

type ConnectionLogCaptureStatus struct {
	State        string     `json:"state"`
	LastSampleAt *time.Time `json:"last_sample_at"`
}

// Sampling stores only distinct callback facts, not every heartbeat. It is
// independent of page visits and never changes broker or command readiness.
// OC's latest-value slots cannot prove complete SPI coverage between samples.
func (r *TerminalReader) StartConnectionLogCapture() func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			for i := range r.manifest.Accounts {
				check, stop := context.WithTimeout(ctx, 3*time.Second)
				err := r.collectConnectionLogs(check, i)
				stop()
				r.connectionLogMu.Lock()
				if r.connectionLogStatus == nil {
					r.connectionLogStatus = map[int]ConnectionLogCaptureStatus{}
				}
				status := r.connectionLogStatus[i]
				status.State = "unavailable"
				if err == nil {
					now := time.Now()
					status.State, status.LastSampleAt = "sampled", &now
				}
				r.connectionLogStatus[i] = status
				r.connectionLogMu.Unlock()
				if ctx.Err() != nil {
					return
				}
			}
			timer := time.NewTimer(5 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (r *TerminalReader) collectConnectionLogs(ctx context.Context, index int) error {
	p, err := r.retainedConnectionLogs(ctx, index, TerminalLogOptions{Kind: "connection", Limit: 100})
	if err != nil {
		return err
	}
	a := r.manifest.Accounts[index]
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, row := range p.Items {
		digest := connectionFactDigest(row)
		_, err = tx.ExecContext(ctx, `INSERT INTO futures_connection_logs
 (route_key,scope_json,source_id,epoch,event_id,event_sha256,session_id,generation,action,observed_at,reason,stream_key,entry_id,body,body_sha256)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) ON CONFLICT(route_key,source_id,epoch,event_id) DO NOTHING`,
			string(commandRouteBytes(a.Scope.Route)), mustLogJSON(a.Scope), a.SourceID, a.Epoch, row.ID, digest, row.Session, row.Generation, row.Action, row.At, row.Reason, row.Stream, row.EntryID, []byte(row.Body), row.SHA256)
		if err != nil {
			return err
		}
		var same bool
		if err = tx.QueryRowContext(ctx, `SELECT event_sha256=$5 AND scope_json=$6::jsonb FROM futures_connection_logs WHERE route_key=$1 AND source_id=$2 AND epoch=$3 AND event_id=$4`, string(commandRouteBytes(a.Scope.Route)), a.SourceID, a.Epoch, row.ID, digest, mustLogJSON(a.Scope)).Scan(&same); err != nil {
			return err
		}
		if !same {
			return ErrStreamIdentity
		}
	}
	return tx.Commit()
}

func connectionFactDigest(row TerminalLogRow) string {
	var observation any
	if row.Action == "front_disconnected" {
		observation = row.Connection.LastFrontDisconnected
	} else {
		observation = row.Connection.LastLoginSuccess
	}
	return commandDigest(mustLogJSON([]any{row.Session, row.Action, observation}))
}

// Historical logs remain readable while Redis/OC is unavailable. Source/epoch
// are the configured archive scope; reading a log never grants current ready.
func (r *TerminalReader) connectionLogs(ctx context.Context, index int, o TerminalLogOptions) (TerminalLogPage, error) {
	a := r.manifest.Accounts[index]
	out := TerminalLogPage{Route: a.Scope.Route, Items: []TerminalLogRow{}, ReadAt: time.Now(), Coverage: "persisted_connection_observations_not_full_spi_history"}
	r.connectionLogMu.RLock()
	status, ok := r.connectionLogStatus[index]
	r.connectionLogMu.RUnlock()
	if !ok {
		status.State = "not_started"
	} else if status.State == "sampled" && (status.LastSampleAt == nil || time.Since(*status.LastSampleAt) > 30*time.Second) {
		status.State = "stale"
	}
	out.ConnectionCapture = &status
	if r.db == nil {
		return out, ErrStreamIdentity
	}
	filter := commandDigest(mustLogJSON([]any{a.Scope, a.SourceID, a.Epoch, "connection", o.Date, o.Search}))
	cursor := terminalLogCursor{At: time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC), Domain: "connection", ID: 1 << 62, Filter: filter}
	if o.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(o.Cursor)
		var c terminalLogCursor
		if err != nil || json.Unmarshal(raw, &c) != nil || c.Filter != filter || c.Domain != "connection" || c.ID < 1 || c.At.IsZero() {
			return out, ErrTerminalLogRequest
		}
		cursor = c
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `WITH facts AS (SELECT l.*,
 EXISTS(SELECT 1 FROM futures_connection_logs d WHERE d.route_key=l.route_key AND d.source_id=l.source_id AND d.epoch=l.epoch AND d.scope_json=l.scope_json
 AND d.session_id=l.session_id AND d.action='front_disconnected' AND d.generation<l.generation AND d.observed_at<l.observed_at) AS reconnected
 FROM futures_connection_logs l WHERE l.route_key=$1 AND l.scope_json=$2::jsonb AND l.source_id=$3 AND l.epoch=$4)
 SELECT l.log_id,l.event_id,l.observed_at,l.action,l.reason,l.session_id,l.generation,l.stream_key,l.entry_id,l.body,l.body_sha256,l.event_sha256,l.reconnected
 FROM facts l WHERE true
 AND ($5='' OR (l.observed_at AT TIME ZONE 'Asia/Shanghai')::date=NULLIF($5,'')::date)
 AND ($6='' OR strpos(lower(convert_from(l.body,'UTF8')||l.action||CASE WHEN l.action='front_disconnected' THEN '断开连接' WHEN l.reconnected THEN '重连成功 登录成功' ELSE '连接成功 登录成功' END),lower($6))>0)
 AND (l.observed_at,l.log_id)<($7,$8) ORDER BY l.observed_at DESC,l.log_id DESC LIMIT $9`,
		string(commandRouteBytes(a.Scope.Route)), mustLogJSON(a.Scope), a.SourceID, a.Epoch, o.Date, o.Search, cursor.At, cursor.ID, o.Limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var last terminalLogCursor
	bytesRead := 0
	for rows.Next() {
		var row TerminalLogRow
		var id int64
		var eventID, factSHA string
		var raw []byte
		var reconnected bool
		if err = rows.Scan(&id, &eventID, &row.At, &row.Action, &row.Reason, &row.Session, &row.Generation, &row.Stream, &row.EntryID, &raw, &row.SHA256, &factSHA, &reconnected); err != nil {
			return out, err
		}
		if len(out.Items) == o.Limit {
			out.NextCursor = base64.RawURLEncoding.EncodeToString(mustLogJSON(last))
			break
		}
		bytesRead += len(raw)
		if bytesRead > 16<<20 {
			return out, ErrAuditCapacity
		}
		h, e := DecodeHeartbeat(raw, a.Scope.Route)
		if e != nil || !h.readOnlyNativeScopeMatches(a.Scope) || !h.assessmentNativeScopeMatches(a.Scope) || commandDigest(raw) != row.SHA256 || h.CounterSessionID != row.Session || h.ConnectionObservation == nil {
			return out, ErrStreamIdentity
		}
		row.Connection = h.ConnectionObservation
		var at string
		var generation *int64
		reason := ""
		switch row.Action {
		case "login_success":
			if row.Connection.LastLoginSuccess == nil {
				return out, ErrStreamIdentity
			}
			l := row.Connection.LastLoginSuccess
			at, generation = l.ObservedAt, &l.ConnectionGeneration
		case "front_disconnected":
			if row.Connection.LastFrontDisconnected == nil {
				return out, ErrStreamIdentity
			}
			d := row.Connection.LastFrontDisconnected
			at, generation, reason = d.ObservedAt, d.ConnectionGeneration, jsonNumber(d.ReasonCode)
		default:
			return out, ErrStreamIdentity
		}
		observed, _ := time.Parse(time.RFC3339Nano, at)
		_, entryErr := streamID(row.EntryID)
		if connectionFactDigest(row) != factSHA || eventID != commandDigest(mustLogJSON([]any{row.Session, row.Action, at, generation})) || !row.At.Equal(observed.Truncate(time.Microsecond)) || string(mustLogJSON(generation)) != string(mustLogJSON(row.Generation)) || reason != row.Reason || row.Stream != strings.TrimSuffix(queryReplyStream(a.Scope.Route), "reply")+"hb" || entryErr != nil || row.EntryID == "0-0" {
			return out, ErrStreamIdentity
		}
		row.ID = eventID
		row.Category = "connection"
		row.State = "observed"
		row.Body = string(raw)
		row.Bytes = len(raw)
		last = terminalLogCursor{At: row.At, Domain: "connection", ID: id, Filter: filter}
		if row.Action == "login_success" && reconnected {
			row.Action = "reconnect_success"
		}
		out.Items = append(out.Items, row)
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
