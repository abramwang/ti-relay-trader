package accountbaseline

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode/utf8"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
)

// A source observation is not a new economic row or permission to resolve a
// dispatch. In particular, accepted replies and cancel attempts are not fills
// or successful cancellations. All original observations remain non-additive.
type CommandOutputObservation struct {
	RecordID               string                `json:"record_id"`
	Source                 string                `json:"source"`
	Evidence               Evidence              `json:"evidence"`
	OriginalBody           string                `json:"original_body"`
	ArchiveParseError      string                `json:"archive_parse_error"`
	IndexedOriginMessageID string                `json:"indexed_origin_message_id"`
	IndexedAccountID       *string               `json:"indexed_account_id,omitempty"`
	OriginMessageID        string                `json:"origin_message_id"`
	CommandRecordIDs       []string              `json:"command_record_ids"`
	GatewayOrderID         string                `json:"gateway_order_id"`
	Association            string                `json:"association"`
	ObservedFact           string                `json:"observed_fact"`
	ObservedStatus         string                `json:"observed_status"`
	ReceiptLinked          bool                  `json:"receipt_linked"`
	ObservationOnly        bool                  `json:"observation_only"`
	QuantityAdditive       bool                  `json:"quantity_additive"`
	ExecutionVerified      bool                  `json:"execution_verified"`
	ReplyCoverageProven    bool                  `json:"reply_coverage_proven"`
	ClosesResponsibility   bool                  `json:"closes_responsibility"`
	QueryComparison        *QueryEventComparison `json:"query_comparison,omitempty"`
	Flags                  []string              `json:"flags"`
}

type commandDescriptor struct {
	w       wire
	stream  string
	body    string
	refs    []string
	targets map[string]map[string]json.RawMessage
	valid   bool
}

func commandDescriptors(c *ledger.CurrentBaselineCandidate, src *ledger.CurrentBaselineCommandSources) map[string]*commandDescriptor {
	index := map[string]*commandDescriptor{}
	add := func(body, stream, id, ref string, valid bool) {
		w, err := decode(ledger.CurrentBaselineArchive{Body: body})
		valid = valid && err == nil && id != "" && w.MessageID == id
		targets := map[string]map[string]json.RawMessage{}
		var items []json.RawMessage
		switch w.Action {
		case "order.submit", "order.cancel":
			var original struct {
				Payload json.RawMessage `json:"payload"`
			}
			_ = json.Unmarshal([]byte(body), &original)
			items = append(items, original.Payload)
		case "order.batch.submit":
			valid = valid && json.Unmarshal(w.Payload["orders"], &items) == nil && len(items) > 0
		default:
			valid = false
		}
		for _, item := range items {
			var m map[string]json.RawMessage
			if json.Unmarshal(item, &m) != nil {
				valid = false
			}
			gateway := text(m["gateway_order_id"])
			_, duplicate := targets[gateway]
			valid = valid && gateway != "" && !duplicate && text(m["account_id"]) == c.Scope.AccountID
			targets[gateway] = m
		}
		claims := []string{id}
		if w.MessageID != id {
			claims = append(claims, w.MessageID)
		}
		for _, claim := range claims {
			if claim == "" {
				continue
			}
			if old := index[claim]; old != nil {
				old.valid = old.valid && valid && old.stream == stream && old.body == strings.TrimSpace(body)
				old.refs = append(old.refs, ref)
			} else {
				index[claim] = &commandDescriptor{w: w, stream: stream, body: strings.TrimSpace(body), refs: []string{ref}, targets: targets, valid: valid}
			}
		}
	}
	for _, item := range src.Archives {
		r := item.Archive
		w, err := decode(r)
		add(r.Body, r.Stream, item.IndexedMessageID, "command-archive:"+r.ArchiveID,
			err == nil && commandScopeValid(r, w, c.Scope, c.CompletedAt))
	}
	for _, r := range src.Registrations {
		w, err := decode(ledger.CurrentBaselineArchive{Body: r.Body})
		valid := err == nil && r.Environment == c.Scope.Environment && r.AccountID == c.Scope.AccountID &&
			digest([]byte(r.Body)) == r.BodySHA256 && r.Action == w.Action && r.IdempotencyKey == w.IdempotencyKey &&
			!r.RegisteredAt.IsZero() && !r.RegisteredAt.After(c.CompletedAt) && commandEnvelopeScopeValid(r.StreamKey, w, c.Scope, c.CompletedAt)
		add(r.Body, r.StreamKey, r.MessageID, "command-registration:"+r.ID, valid)
	}
	for _, d := range index {
		sort.Strings(d.refs)
	}
	return index
}

func appendCommandOutputs(c *ledger.CurrentBaselineCandidate, src *ledger.CurrentBaselineCommandSources, reports []QueryReport, budget *int) error {
	if src == nil {
		return nil
	}
	if src.Outputs == nil {
		c.Limitations = append(c.Limitations, ledger.CurrentBaselineLimitation{Code: "command_outputs_not_collected", Resource: "commands", RecordIDs: []string{}, Detail: "No reply/event collection supplied; absence is not proof of no execution."})
		return nil
	}
	if len(src.Outputs)+len(c.Resources["commands"]) > 100000 {
		return ledger.ErrCurrentBaselineLimit
	}
	commands := commandDescriptors(c, src)
	queries, err := indexQueryEvents(c, reports)
	if err != nil {
		return err
	}
	type identity struct {
		body     string
		count    int
		conflict bool
	}
	identities := map[string]identity{}
	seen := map[string]bool{}
	comparisonRelations := map[string]bool{}
	for _, item := range src.Outputs {
		r := item.Archive
		*budget += len(r.Body) + len(querySourceBody(r))
		if *budget > 64<<20 {
			return ledger.ErrCurrentBaselineLimit
		}
		if r.ArchiveID == "" || seen[r.ArchiveID] || !utf8.ValidString(r.Body) || !utf8.Valid(querySourceBody(r)) {
			return ledger.ErrCurrentBaselineInput
		}
		seen[r.ArchiveID] = true
		w, err := decode(r)
		if w.MessageID != "" {
			key := rowKey("output", strings.TrimSuffix(r.Stream, ":"+r.Role), w.MessageID)
			old := identities[key]
			body := string(querySourceBody(r))
			old.conflict = old.conflict || err != nil || (old.count > 0 && old.body != body)
			old.body, old.count = body, old.count+1
			identities[key] = old
		}
	}
	for _, item := range src.Outputs {
		r := item.Archive
		w, err := decode(r)
		o := CommandOutputObservation{RecordID: "command-output:" + r.ArchiveID, Source: "command_output_archive", Evidence: evidence(r, w),
			OriginalBody: string(querySourceBody(r)), ArchiveParseError: r.ParseError, IndexedOriginMessageID: item.IndexedOriginMessageID,
			IndexedAccountID: item.IndexedAccountID,
			OriginMessageID:  w.OriginMessageID, CommandRecordIDs: []string{}, GatewayOrderID: w.GatewayOrderID,
			Association: "unverified", ObservedFact: "unverified", ObservationOnly: true, Flags: []string{}}
		if c.SourceHealth != nil {
			for _, inv := range c.SourceHealth.OutputInventory {
				if inv.OtherRoute && inv.Stream == r.Stream {
					o.Flags = append(o.Flags, "output_other_registered_route")
					break
				}
			}
		}
		p := QueryReport{}
		linked, usable := reviewQueryReceipt(&p, r)
		o.ReceiptLinked = linked
		for _, flag := range p.Flags {
			o.Flags = append(o.Flags, strings.Replace(flag, "reply_receipt_", "output_receipt_", 1))
		}
		if w.GatewayOrderID == "" {
			o.GatewayOrderID = text(w.Payload["gateway_order_id"])
		}
		d := commands[item.IndexedOriginMessageID]
		if d != nil {
			o.CommandRecordIDs = append(o.CommandRecordIDs, d.refs...)
		}
		id := identities[rowKey("output", strings.TrimSuffix(r.Stream, ":"+r.Role), w.MessageID)]
		if id.count > 1 {
			o.Flags = append(o.Flags, "repeated_output_observation")
		}
		switch {
		case id.conflict:
			o.Flags = append(o.Flags, "output_identity_conflict")
		case item.IndexedAccountID != nil && *item.IndexedAccountID != c.Scope.AccountID:
			o.Flags = append(o.Flags, "output_account_index_mismatch")
		case d == nil || !d.valid:
			o.Flags = append(o.Flags, "command_identity_unproven")
		case err != nil || !usable || !outputScopeValid(r, w, d, c) || item.IndexedOriginMessageID != w.OriginMessageID:
			o.Flags = append(o.Flags, "output_scope_or_evidence_unproven")
		default:
			associateCommandOutput(&o, r, w, d)
		}
		o.QueryComparison = queries.compare(c, item, w, linked && usable && !id.conflict && err == nil)
		if o.QueryComparison != nil {
			comparisonRelations[o.QueryComparison.Relation] = true
		}
		raw, err := json.Marshal(o)
		if err != nil {
			return err
		}
		*budget += len(raw)
		if *budget > 64<<20 {
			return ledger.ErrCurrentBaselineLimit
		}
		c.Resources["commands"] = append(c.Resources["commands"], ledger.CurrentBaselineRecord{Key: o.RecordID, Document: raw})
	}
	sort.Slice(c.Resources["commands"], func(i, j int) bool { return c.Resources["commands"][i].Key < c.Resources["commands"][j].Key })
	for _, relation := range []string{"fields_conflict", "state_differs", "not_observed"} {
		if comparisonRelations[relation] {
			c.Limitations = append(c.Limitations, ledger.CurrentBaselineLimitation{Code: "query_event_" + relation, Resource: "account", RecordIDs: []string{}, Detail: "See per-event query comparison and original evidence. Differences do not establish state precedence or absence; no balance, position or responsibility is adjusted."})
		}
	}
	c.Limitations = append(c.Limitations, ledger.CurrentBaselineLimitation{Code: "command_output_coverage_unverified", Resource: "commands", RecordIDs: []string{}, Detail: "Retained outputs only. Physical-route inventory does not prove pre-capture or remote continuity, old-route coverage, per-child closure or query/event inclusion. No obligation, freeze or unknown dispatch is cleared by an observation."})
	return nil
}

func outputScopeValid(r ledger.CurrentBaselineArchive, w wire, d *commandDescriptor, c *ledger.CurrentBaselineCandidate) bool {
	_, _, physical := physicalID(r.EntryID)
	prefix := strings.TrimSuffix(d.stream, ":cmd.trade")
	parts := strings.Split(prefix, ":")
	if len(parts) != 5 || !physical || r.Direction != "out" || r.Stream != prefix+":"+r.Role ||
		w.Protocol != "relay.stream.v1" || w.MessageID == "" || w.OriginMessageID != d.w.MessageID ||
		w.ProducedAt.IsZero() || w.ProducedAt.After(c.CompletedAt) || r.ReceivedAt.IsZero() || r.ReceivedAt.After(c.CompletedAt) ||
		w.Routing != (redisstream.Routing{Env: parts[1], BrokerID: parts[3], GatewayID: parts[4], AccountID: c.Scope.AccountID}) {
		return false
	}
	if w.RequestID != "" && d.w.RequestID != "" && w.RequestID != d.w.RequestID {
		return false
	}
	if w.IdempotencyKey != "" && d.w.IdempotencyKey != "" && w.IdempotencyKey != d.w.IdempotencyKey {
		return false
	}
	if w.GatewayOrderID != "" && text(w.Payload["gateway_order_id"]) != "" && w.GatewayOrderID != text(w.Payload["gateway_order_id"]) {
		return false
	}
	return true
}

func associateCommandOutput(o *CommandOutputObservation, r ledger.CurrentBaselineArchive, w wire, d *commandDescriptor) {
	target, found := d.targets[o.GatewayOrderID]
	if o.GatewayOrderID != "" && !found {
		o.Flags = append(o.Flags, "output_target_conflict")
		return
	}
	if a := text(w.Payload["account_id"]); a != "" && a != w.Routing.AccountID {
		// Preserve native/logical differences without inventing a mapping here.
		o.Flags = append(o.Flags, "output_native_account_unverified")
		return
	}
	if found && d.w.Action == "order.cancel" {
		if cancel := text(w.Payload["cancel_id"]); cancel != "" && cancel != text(target["cancel_id"]) {
			o.Flags = append(o.Flags, "cancel_identity_conflict")
			return
		}
	}
	if w.MessageType == "reply" && r.Role == "reply" && w.Action == d.w.Action {
		switch w.Status {
		case "accepted", "completed", "partial", "failed", "rejected":
			o.Association, o.ObservedFact, o.ObservedStatus = "matched_command", "command_reply", w.Status
			if found {
				o.Association = "matched_target"
			}
			return
		}
	}
	if w.MessageType == "event" && r.Role == "event" && found {
		if w.Action != "" && w.Action != d.w.Action && w.Action != w.EventType {
			o.Flags = append(o.Flags, "event_action_conflict")
			return
		}
		if w.EventType == "order.cancel.event" && d.w.Action == "order.cancel" && w.Action == "order.cancel" {
			switch status := text(w.Payload["cancel_status"]); status {
			case "accepted", "rejected", "failed":
				o.Association, o.ObservedFact, o.ObservedStatus = "matched_target", "cancel_attempt", status
				return
			}
		}
		if d.w.Action == "order.submit" || d.w.Action == "order.batch.submit" {
			env, err := redisstream.DecodeEntry(r.Stream, r.EntryID, map[string]any{"body": string(querySourceBody(r))})
			if err == nil {
				order, fill, e := redisstream.DecodeTradeEventRecord(env)
				if e == nil && eventIntentMatches(w, target) {
					if order != nil {
						o.Association, o.ObservedFact, o.ObservedStatus = "matched_target", "order_state", string(order.Status)
						return
					}
					if fill != nil {
						o.Association, o.ObservedFact = "matched_target", "fill"
						return
					}
				}
			}
			o.Flags = append(o.Flags, "event_intent_or_projection_unproven")
			return
		}
	}
	o.Flags = append(o.Flags, "output_kind_or_action_unverified")
}

func eventIntentMatches(w wire, target map[string]json.RawMessage) bool {
	if commandIntentKey(target) == "" {
		return false
	}
	for _, k := range []string{"symbol", "exchange", "trade_side", "business_type"} {
		if text(w.Payload[k]) != text(target[k]) {
			return false
		}
	}
	day := strings.ReplaceAll(text(w.Payload["trade_date"]), "-", "")
	if day == "" || day != strings.ReplaceAll(text(target["trade_date"]), "-", "") {
		return false
	}
	if w.TradeDate != "" && strings.ReplaceAll(w.TradeDate, "-", "") != day {
		return false
	}
	if w.EventType == "order.event" {
		fields := make(map[string]json.RawMessage, len(w.Payload))
		for k, v := range w.Payload {
			fields[k] = v
		}
		fields["trade_date"], _ = json.Marshal(day)
		return orderMatchKey(fields) == commandIntentKey(target)
	}
	if w.EventType == "fill.event" {
		qty, err := integer(w.Payload["qty"])
		limit, e := integer(target["qty"])
		return err == nil && e == nil && qty > 0 && qty <= limit
	}
	return false
}
