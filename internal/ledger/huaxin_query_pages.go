package ledger

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// HuaxinClockSkew applies to OC timestamps compared with Relay's clock.
// It never extends local receipt or trading windows.
const HuaxinClockSkew = time.Second

// HuaxinFillOrderKey identifies the exact native order, not just a gateway ID
// that might be reused on another simulation day.
type HuaxinFillOrderKey struct {
	Gateway, Stream, Symbol, Exchange, Side, ReportedDay string
	OrderID                                              int64
}

// TestFillOrderDays reads one page's candidate orders in the receipt transaction.
// Require the broker day and the original divergent calendar day on the order.
func (repo *Repository) TestFillOrderDays(ctx context.Context, account string, gateways []string) (map[HuaxinFillOrderKey]string, error) {
	q, err := repo.queryer()
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT gateway_order_id, order_stream_id, order_id, symbol, exchange, trade_side,
		adapter_context->>'relay_reported_trade_date', trade_date::text
	FROM orders WHERE account_id=$1 AND gateway_order_id=ANY($2::text[])
		AND order_id>0 AND order_stream_id<>''
		AND adapter_context->>'relay_trade_date_source'='broker_trade_date'
		AND replace(adapter_context->>'broker_trade_date','-','')=to_char(trade_date,'YYYYMMDD')
		AND adapter_context->>'relay_reported_trade_date' IS NOT NULL`, account, gateways)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	days := make(map[HuaxinFillOrderKey]string)
	for rows.Next() {
		var k HuaxinFillOrderKey
		var day string
		if err := rows.Scan(&k.Gateway, &k.Stream, &k.OrderID, &k.Symbol, &k.Exchange, &k.Side, &k.ReportedDay, &day); err != nil {
			return nil, err
		}
		k.ReportedDay, err = normalizeTradeDate(k.ReportedDay)
		if err != nil || k.ReportedDay == "" {
			continue
		}
		if _, ok := days[k]; ok {
			days[k] = "" // ambiguous; reject only a fill that needs this identity
		} else {
			days[k] = day
		}
	}
	return days, rows.Err()
}

// HuaxinQueryPages tracks logical pages of ONE origin on ONE reply stream.
// A second XADD of the same bytes is still a separate physical observation.
type HuaxinQueryPages struct {
	first huaxinPageKey
	seen  map[string][32]byte
	final bool
}

type huaxinPageKey struct {
	Action      string `json:"action"`
	Origin      string `json:"origin_message_id"`
	Request     string `json:"request_id"`
	Correlation string `json:"correlation_id"`
	Idempotency string `json:"idempotency_key"`
	Session     string `json:"counter_session_id"`
	Generation  int64  `json:"connection_generation"`
	Day         string `json:"trade_date"`
	Routing     struct {
		Env     string `json:"env"`
		Broker  string `json:"broker_id"`
		Gateway string `json:"gateway_id"`
		Account string `json:"account_id"`
	} `json:"routing"`
}

// ObserveIndexed accepts only the new envelope. Legacy unnumbered replies
// remain readable separately, but cannot fill a hole in a numbered series.
func (s *HuaxinQueryPages) ObserveIndexed(raw []byte, replyStream string) (replayed, valid bool) {
	var p struct {
		huaxinPageKey
		Protocol   string    `json:"protocol"`
		Type       string    `json:"message_type"`
		ID         string    `json:"message_id"`
		Status     string    `json:"status"`
		Result     string    `json:"result_type"`
		Code       string    `json:"code"`
		ProducedAt time.Time `json:"produced_at"`
		Chunk      struct {
			Index *int64 `json:"index"`
			Last  *bool  `json:"is_last"`
		} `json:"chunk"`
		Payload map[string]json.RawMessage `json:"payload"`
		Adapter map[string]json.RawMessage `json:"adapter_context"`
	}
	if ValidateCurrentBaselineSourceJSON(raw) != nil || json.Unmarshal(raw, &p) != nil ||
		p.Protocol != "relay.stream.v1" || p.Type != "reply" || p.Routing.Broker != "huaxin" ||
		(p.Routing.Env != "test" && p.Routing.Env != "prod") ||
		replyStream != "relay:"+p.Routing.Env+":v1:huaxin:"+p.Routing.Gateway+":reply" ||
		!validBaselineText(p.Routing.Account) || !validBaselineText(p.Routing.Gateway) ||
		!validBaselineText(p.ID) || !validBaselineText(p.Origin) || !validBaselineText(p.Request) ||
		!validBaselineText(p.Session) || p.Generation <= 0 || p.ProducedAt.IsZero() ||
		p.Chunk.Index == nil || p.Chunk.Last == nil || p.Payload == nil ||
		p.Result == "" || p.Result != expectedCommandResultType(p.Action) || p.Code != "" && p.Code != "OK" ||
		!(*p.Chunk.Last && p.Status == "completed" || !*p.Chunk.Last && p.Status == "partial") {
		return false, false
	}
	if day, err := time.Parse("20060102", p.Day); err != nil || day.Year() == 0 {
		return false, false
	}
	// The decoder has already validated the JSON. A missing or null
	// collection is not evidence of a complete empty result.
	switch p.Result {
	case "position_page", "order_page", "fill_page":
		if items := p.Payload["items"]; len(items) == 0 || items[0] != '[' {
			return false, false
		}
	case "asset_page":
		if account := p.Payload["account"]; len(account) == 0 || account[0] != '{' {
			return false, false
		}
	}
	// Mirrors, when present, cannot contradict or supply a missing header.
	for _, m := range []map[string]json.RawMessage{p.Payload, p.Adapter} {
		for key, want := range map[string]string{"counter_session_id": p.Session, "trade_date": p.Day} {
			var got string
			if v, ok := m[key]; ok && (json.Unmarshal(v, &got) != nil || got != want) {
				return false, false
			}
		}
		var generation int64
		if v, ok := m["connection_generation"]; ok && (json.Unmarshal(v, &generation) != nil || generation != p.Generation) {
			return false, false
		}
	}
	if s.seen == nil {
		s.first, s.seen = p.huaxinPageKey, make(map[string][32]byte)
	}
	sum := sha256.Sum256(raw)
	if prior, ok := s.seen[p.ID]; ok {
		return prior == sum, prior == sum
	}
	if s.final || s.first != p.huaxinPageKey || *p.Chunk.Index != int64(len(s.seen)) {
		return false, false
	}
	s.seen[p.ID], s.final = sum, *p.Chunk.Last
	return false, true
}

type HuaxinQueryPage struct {
	EntryID, Body string
	SentAt        time.Time
}

// Position snapshots compare the job's logical terminal count to the
// archive. Only exact, numbered retransmissions may be removed from that
// comparison. Missing evidence is not an empty successful query.
func (s *HuaxinQueryPages) logicalArchive(rows []baselineRawReply, stream string) []baselineRawReply {
	var result []baselineRawReply
	for i, row := range rows {
		var page struct {
			Chunk struct {
				Index json.RawMessage `json:"index"`
			} `json:"chunk"`
		}
		if row.ParseError != "" || json.Unmarshal(row.Body, &page) != nil {
			return nil
		}
		if page.Chunk.Index == nil {
			if s.seen != nil {
				return nil
			}
			continue
		}
		if i > 0 && s.seen == nil {
			return nil
		}
		replay, valid := s.ObserveIndexed(row.Body, stream)
		if !valid {
			return nil
		}
		if !replay {
			row.login = &s.first
			result = append(result, row)
		}
	}
	if s.seen == nil {
		return rows
	}
	if !s.final {
		return nil
	}
	return result
}

// Look up the actual query, not a timestamp embedded in a later reply ID.
func (s HuaxinQueryPages) commandTime(ctx context.Context, db currentBaselineReader, stream string) (time.Time, error) {
	k := s.first
	var raw string
	var unique bool
	err := db.QueryRowContext(ctx, `SELECT COALESCE(body_text,''), count(*) OVER ()=1
		FROM raw_stream_messages WHERE stream_key=$1 AND origin_message_id=$2
		AND direction='in' AND stream_role='cmd.query' AND message_type='command'
		AND account_id=$3 AND parse_error IS NULL AND body=body_text::jsonb LIMIT 1`,
		strings.TrimSuffix(stream, ":reply")+":cmd.query", k.Origin, k.Routing.Account).Scan(&raw, &unique)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, err
	}
	var cmd struct {
		Protocol    string    `json:"protocol"`
		Type        string    `json:"message_type"`
		ID          string    `json:"message_id"`
		Action      string    `json:"action"`
		Request     string    `json:"request_id"`
		Correlation string    `json:"correlation_id"`
		Idempotency string    `json:"idempotency_key"`
		Sent        time.Time `json:"sent_at"`
		Payload     struct {
			Account string `json:"account_id"`
		} `json:"payload"`
	}
	if !unique || ValidateCurrentBaselineSourceJSON([]byte(raw)) != nil || json.Unmarshal([]byte(raw), &cmd) != nil ||
		cmd.Protocol != "relay.stream.v1" || cmd.Type != "command" || cmd.ID != k.Origin || cmd.Request != k.Request ||
		cmd.Action != k.Action || cmd.Payload.Account != k.Routing.Account ||
		k.Idempotency != "" && cmd.Idempotency != k.Idempotency {
		return time.Time{}, nil
	}
	// Relay's account queries correlate by request ID; Huaxin may reply
	// with the original command ID instead. Both IDs were verified above.
	if k.Correlation != "" && k.Correlation != cmd.Correlation &&
		!(cmd.Correlation == cmd.Request && k.Correlation == cmd.ID) {
		return time.Time{}, nil
	}
	return cmd.Sent, nil
}

// HuaxinQueryProjection runs in the receiver's current transaction. On an
// unnumbered legacy result pages is empty. Never return an incomplete set
// for projection, or reapply a terminal page already delivered earlier.
func (repo *Repository) HuaxinQueryProjection(ctx context.Context, origin, stream, entry string) (pages []HuaxinQueryPage, replayed bool, err error) {
	if _, ok := repo.exec.(*sql.Tx); !ok || !strings.HasSuffix(stream, ":reply") ||
		(!strings.HasPrefix(stream, "relay:test:v1:huaxin:") && !strings.HasPrefix(stream, "relay:prod:v1:huaxin:")) {
		return nil, false, ErrLedgerCaptureBinding
	}
	status, err := repo.readCommandStatus(ctx, origin, &pages)
	if err != nil {
		return nil, false, err
	}
	if status.QueryPageProblem != "" {
		return nil, false, ErrLedgerCaptureConflict
	}
	if len(pages) == 0 {
		return nil, false, nil
	}
	if !status.Success || status.TerminalCount != 1 || len(status.Replies) != len(pages) ||
		status.Replies[0].StreamKey != stream {
		return nil, false, ErrLedgerCaptureConflict
	}
	if pages[len(pages)-1].EntryID != entry {
		return nil, true, nil
	}
	return pages, false, nil
}
