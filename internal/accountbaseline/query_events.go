package accountbaseline

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
)

// Field agreement is not evidence that cash or positions include this event.
// Query and event Stream IDs are deliberately never compared as a causal clock.
type QueryEventComparison struct {
	Resource                  string                  `json:"resource"`
	QueryMessageID            string                  `json:"query_message_id"`
	Relation                  string                  `json:"relation"`
	Reason                    string                  `json:"reason"`
	QueryRow                  *QueryEventRowReference `json:"query_row"`
	MatchedFields             []string                `json:"matched_fields"`
	ConflictingFields         []string                `json:"conflicting_fields"`
	StateDifferences          []string                `json:"state_differences"`
	UnknownFields             []string                `json:"unknown_fields"`
	EconomicInclusionVerified bool                    `json:"economic_inclusion_verified"`
	QueryAbsenceVerified      bool                    `json:"query_absence_verified"`
}

type QueryEventRowReference struct {
	RecordID       string `json:"record_id"`
	ArchiveID      string `json:"archive_id"`
	ReplyMessageID string `json:"reply_message_id"`
	Stream         string `json:"stream"`
	EntryID        string `json:"entry_id"`
	BodySHA256     string `json:"body_sha256"`
}

type queryEventRow struct {
	fields map[string]json.RawMessage
	ref    QueryEventRowReference
}

type queryEventView struct {
	report QueryReport
	rows   map[string]queryEventRow
}

type queryEventIndex map[string]queryEventView

func indexQueryEvents(c *ledger.CurrentBaselineCandidate, reports []QueryReport) (queryEventIndex, error) {
	out := queryEventIndex{}
	for _, p := range reports {
		if p.Resource != "orders" && p.Resource != "fills" {
			continue
		}
		view := queryEventView{report: p, rows: map[string]queryEventRow{}}
		out[p.Resource] = view
		if !p.ProjectionValid || !p.RetainedPagesReceipted || !p.ContextMatched || !p.TerminalSequenceValid {
			continue
		}
		pages := map[string]Evidence{}
		for _, page := range p.Pages {
			pages[page.MessageID] = page
		}
		for _, row := range c.Resources[p.Resource] {
			var m map[string]json.RawMessage
			if json.Unmarshal(row.Document, &m) != nil {
				return nil, ledger.ErrCurrentBaselineInput
			}
			// Local unresolved observations never substitute for a query row.
			if text(m["source"]) != "broker_query" {
				continue
			}
			page, ok := pages[text(m["source_reply_message_id"])]
			if !ok || text(m["source_query_message_id"]) != p.OriginMessageID || text(m["source_stream_id"]) != page.EntryID {
				return nil, ledger.ErrCurrentBaselineInput
			}
			view.rows[row.Key] = queryEventRow{fields: m, ref: QueryEventRowReference{row.Key, page.ArchiveID, page.MessageID, page.Stream, page.EntryID, page.BodySHA256}}
		}
		out[p.Resource] = view
	}
	return out, nil
}

func (index queryEventIndex) compare(c *ledger.CurrentBaselineCandidate, item ledger.CurrentBaselineCommandOutput, w wire, receipted bool) *QueryEventComparison {
	resource := map[string]string{"order.event": "orders", "fill.event": "fills"}[w.EventType]
	if w.MessageType != "event" || resource == "" {
		return nil
	}
	v := index[resource]
	p := &QueryEventComparison{Resource: resource, QueryMessageID: v.report.OriginMessageID, Relation: "unverified", Reason: "event_evidence_unverified",
		MatchedFields: []string{}, ConflictingFields: []string{}, StateDifferences: []string{}, UnknownFields: []string{}}
	r := item.Archive
	if !receipted || (item.IndexedAccountID != nil && *item.IndexedAccountID != c.Scope.AccountID) {
		return p
	}
	env := c.Scope.Environment
	if env == "production" {
		env = "prod"
	}
	prefix := fmt.Sprintf("relay:%s:v1:%s:%s", env, c.Scope.BrokerID, c.Scope.GatewayID)
	_, _, entryOK := physicalID(r.EntryID)
	if !entryOK || r.Stream != prefix+":event" || r.Role != "event" || r.Direction != "out" ||
		w.Protocol != "relay.stream.v1" || w.MessageID == "" ||
		w.Routing != (redisstream.Routing{Env: env, BrokerID: c.Scope.BrokerID, GatewayID: c.Scope.GatewayID, AccountID: c.Scope.AccountID}) ||
		w.ProducedAt.IsZero() || w.ProducedAt.After(c.CompletedAt) || r.ReceivedAt.IsZero() || r.ReceivedAt.After(c.CompletedAt) {
		p.Reason = "event_scope_unverified"
		return p
	}
	if matched, _ := queryContext(w, c.Scope); !matched {
		p.Reason = "event_context_unverified"
		return p
	}
	if !v.report.ProjectionValid || !v.report.RetainedPagesReceipted || !v.report.ContextMatched || !v.report.TerminalSequenceValid {
		p.Reason = "query_evidence_unverified"
		return p
	}
	if !queryEventSourceMatched(c, prefix) {
		p.Reason = "query_event_source_unverified"
		return p
	}
	key, fields, err := explicitEventFacts(r, w, resource, c.Scope)
	if err != nil {
		p.Reason = "event_fields_unverified"
		return p
	}
	row, found := v.rows[key]
	if !found {
		p.Relation, p.Reason = "not_observed", "query_absence_unverified"
		return p
	}
	p.QueryRow = &row.ref
	immutable := []string{"account_id", "trade_date", "gateway_order_id", "symbol", "exchange", "trade_side", "business_type"}
	mutable := []string{}
	if resource == "orders" {
		immutable = append(immutable, "order_qty", "limit_price", "origin_message_id")
		mutable = []string{"status", "is_terminal", "cum_filled_qty", "leaves_qty"}
	} else {
		immutable = append(immutable, "fill_id", "qty", "price", "matched_at", "fee")
	}
	for _, set := range []struct {
		fields []string
		state  bool
	}{{immutable, false}, {mutable, true}} {
		for _, field := range set.fields {
			a, b := fields[field], row.fields[field]
			if len(a) == 0 || string(a) == "null" || len(b) == 0 || string(b) == "null" {
				p.UnknownFields = append(p.UnknownFields, field)
				continue
			}
			av, ae := comparisonValue(field, a)
			bv, be := comparisonValue(field, b)
			if ae != nil || be != nil {
				p.Reason = "comparison_field_invalid"
				return p
			}
			if av == bv {
				p.MatchedFields = append(p.MatchedFields, field)
			} else if set.state {
				p.StateDifferences = append(p.StateDifferences, field)
			} else {
				p.ConflictingFields = append(p.ConflictingFields, field)
			}
		}
	}
	p.Relation, p.Reason = "fields_match", "economic_inclusion_unverified"
	if len(p.ConflictingFields) > 0 {
		p.Relation = "fields_conflict"
	} else if len(p.StateDifferences) > 0 {
		p.Relation, p.Reason = "state_differs", "state_ordering_unverified"
	}
	return p
}

func queryEventSourceMatched(c *ledger.CurrentBaselineCandidate, prefix string) bool {
	if c.SourceHealth == nil || !c.SourceHealth.ReceiptTrackingAvailable {
		return false
	}
	bindings := map[string]ledger.LedgerStreamBinding{}
	for _, r := range c.SourceHealth.Receipts {
		if (r.Role != "reply" && r.Role != "event") || r.OtherRoute || !r.Found || !r.BindingMatched || r.Binding == nil || r.Stream != prefix+":"+r.Role {
			continue
		}
		b := *r.Binding
		key, err := b.Stream()
		if err != nil || key != r.Stream || b.Role != r.Role || b.AccountID != c.Scope.AccountID || b.Environment != c.Scope.Environment {
			continue
		}
		b.Role = ""
		bindings[r.Role] = b
	}
	a, aok := bindings["reply"]
	b, bok := bindings["event"]
	return aok && bok && a == b
}

func explicitEventFacts(r ledger.CurrentBaselineArchive, w wire, resource string, scope ledger.CurrentBaselineScope) (string, map[string]json.RawMessage, error) {
	bad := ledger.ErrCurrentBaselineInput
	actionOK := w.Action == "" || w.Action == "order.submit" || w.Action == "order.batch.submit" || w.Action == w.EventType || (resource == "orders" && w.Action == "order.cancel")
	if sourceItem(w.Payload, scope.AccountID) != nil || !actionOK ||
		(w.GatewayOrderID != "" && w.GatewayOrderID != text(w.Payload["gateway_order_id"])) {
		return "", nil, bad
	}
	date, err := sourceDate(w.Payload["trade_date"])
	if err != nil || date != scope.TradeDate {
		return "", nil, bad
	}
	e, err := redisstream.DecodeEntry(r.Stream, r.EntryID, map[string]any{"body": string(querySourceBody(r))})
	if err != nil {
		return "", nil, err
	}
	o, f, err := redisstream.DecodeTradeEventRecord(e)
	if err != nil {
		return "", nil, err
	}
	var values map[string]any
	var key string
	if resource == "orders" && o != nil {
		values, err = projectOrderFacts(w.Payload, *o)
		key = rowKey("order", scope.AccountID, date, o.GatewayOrderID)
	} else if resource == "fills" && f != nil {
		values, err = projectFillFacts(w.Payload, *f)
		key = rowKey("fill", scope.AccountID, date, f.GatewayOrderID, f.FillID)
	} else {
		return "", nil, bad
	}
	if err != nil {
		return "", nil, err
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return "", nil, err
	}
	var fields map[string]json.RawMessage
	err = json.Unmarshal(raw, &fields)
	return key, fields, err
}

func comparisonValue(field string, raw json.RawMessage) (string, error) {
	switch field {
	case "price", "limit_price", "fee":
		return decimal(raw)
	case "matched_at":
		at, err := time.Parse(time.RFC3339Nano, text(raw))
		return at.UTC().Format(time.RFC3339Nano), err
	default:
		// Both sides have passed the same explicit-field projection. JSON
		// canonicalization is only for scalar spelling, never float arithmetic.
		if strings.HasPrefix(string(raw), `"`) {
			return text(raw), nil
		}
		return string(raw), nil
	}
}
