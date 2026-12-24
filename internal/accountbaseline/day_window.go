package accountbaseline

import (
	"encoding/json"
	"strings"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
)

// The policy describes the evidence and resource semantics, never trading authority.
const dayPolicy = "huaxin_cash_equity_day.v1"

// DayWindowBlock is a public diagnostic, not a retry instruction. Never
// forward arbitrary DayReview blockers (they can contain physical keys).
type DayWindowBlock string

func (b DayWindowBlock) Error() string { return string(b) }
func (b DayWindowBlock) Unwrap() error { return ledger.ErrCurrentBaselineUnavailable }

func reviewBlock(v DayReview) DayWindowBlock {
	for _, reason := range v.Blockers {
		switch reason {
		case "day_trade_archive_unverified", "day_or_ambiguous_obligations", "day_receiver_errors",
			"ledger_revision_changed_during_review", "activity_during_sample", "activity_after_sample",
			"sample_window_changed_or_too_long", "day_orders_differ", "day_fills_differ",
			"day_order_fill_totals_differ", "day_ledger_positions_differ", "day_position_delta_unverified",
			"day_cash_snapshot_unverified", "four_queries_required":
			return DayWindowBlock(reason)
		}
	}
	return "day_evidence_unverified"
}

type DayManifest struct {
	ledger.CurrentBaselineManifest
	Consistency struct {
		ledger.CurrentBaselineConsistency
		Watermarks []map[string]any `json:"source_watermarks"`
		Coverage   map[string]any   `json:"fill_coverage"`
	} `json:"consistency"`
	Review         *DayReview `json:"simulation_day,omitempty"` // Legacy diagnostics only.
	ExecutionReady bool       `json:"execution_ready"`
}

type DayWindow struct {
	Manifest DayManifest
	window   *ledger.BaselineWindow
	sellable map[string]int64
}

func (w *DayWindow) Page(resource, cursor string, limit int) (ledger.CurrentBaselinePage, error) {
	if w == nil || w.window == nil {
		return ledger.CurrentBaselinePage{}, ledger.ErrCurrentBaselineUnavailable
	}
	return w.window.Page(w.Manifest.CurrentBaselineManifest, resource, cursor, limit)
}

func (w *DayWindow) Matches(other *DayWindow) bool {
	return w != nil && other != nil && w.window != nil && other.window != nil && w.window.Digest() == other.window.Digest()
}

// BuildSimulationWindow is the only deployed source adapter. No caller can
// select a production account by changing an environment in a request.
func BuildSimulationWindow(r redisstream.TestBaselineSources, account, openingID string, now time.Time, carry *SimulationCarry) (*DayWindow, error) {
	if r.TradeArchiveDay.Batch.Rows != 0 {
		return nil, DayWindowBlock("batch_orders_not_supported")
	}
	evidence, checks := simulationEvidence(r)
	if carry != nil && carry.TradeDate == r.TradeDate {
		evidence.Carry = carry
	}
	return buildDayWindow(evidence, checks, account, openingID, now)
}

// Fixed-ID reads use only the immutable slice prepared here. Re-reading the
// live view for validity must reproduce the same evidence, not just the sums.
func buildDayWindow(r dayEvidence, checks DayReview, account, openingID string, now time.Time) (*DayWindow, error) {
	if r.Environment != "test" && r.Environment != "production" || r.SourceSHA256 == "" || r.CounterSessionID == "" ||
		r.ConnectionGeneration <= 0 || r.TradeDate != checks.TradeDate || openingID == "" || account == "" || r.Revision.AccountRevision == "0" || len(r.History) != 5 {
		return nil, ledger.ErrCurrentBaselineUnavailable
	}
	if c := r.Carry; c != nil {
		if r.Environment != "test" || !c.ValidFor(account) || c.TradeDate != r.TradeDate || c.OpeningID != openingID || r.DayFacts == nil {
			return nil, DayWindowBlock("simulation_carry_scope_mismatch")
		}
		adjusted, ok := c.comparison(r.DayFacts.Opening)
		if !ok {
			return nil, DayWindowBlock("simulation_carry_opening_mismatch")
		}
		facts := *r.DayFacts
		facts.Opening = adjusted
		r.DayFacts = &facts
		checks.HistoryWarnings = append(checks.HistoryWarnings, "simulation_carry_applied")
	}
	v, projected, cash := reviewDay(r, checks, now)
	if !v.SampleMatched {
		return nil, reviewBlock(v)
	}
	if !v.Fresh {
		if v.FreshUntil != nil && !now.Before(*v.FreshUntil) {
			return nil, DayWindowBlock("collection_expired")
		}
		return nil, DayWindowBlock("collection_clock_mismatch")
	}
	if !ordinarySellable(r.DayFacts.Opening, projected) {
		return nil, DayWindowBlock("day_sellable_delta_unverified")
	}
	if r.Carry != nil {
		// The adjusted comparison passed, not the original open + fills equation.
		v.PositionsMatched = false
	}
	w := r.Sample.Window
	day := strings.ReplaceAll(v.TradeDate, "-", "")
	s := ledger.CurrentBaselineScope{Environment: r.Environment, AccountID: account, BrokerID: "huaxin", GatewayID: account, CounterSessionID: r.CounterSessionID, ConnectionGeneration: &r.ConnectionGeneration, TradeDate: day}
	wireEnv, prefix := baselineRoute(s)
	c := ledger.CurrentBaselineCandidate{Scope: s, StartedAt: w.FirstSentAt, CompletedAt: w.LastReceivedAt, RevisionEvidence: &r.Revision, Resources: map[string][]ledger.CurrentBaselineRecord{}}
	var m DayManifest
	sellable := make(map[string]int64, len(projected["positions"]))
	for i, role := range []string{"cmd.trade", "cmd.query", "reply", "event", "dlq"} {
		h := r.History[i]
		if h.Stream != prefix+":"+role || h.Rows > 0 && (h.Digest == "" || h.Tail == "") {
			return nil, ledger.ErrCurrentBaselineUnavailable
		}
		m.Consistency.Watermarks = append(m.Consistency.Watermarks, map[string]any{"stream": h.Stream, "source_sha256": r.SourceSHA256, "last_entry_id": h.Tail, "history_sha256": h.Digest, "observed_rows": h.Rows})
	}
	queries := []map[string]any{}
	seen := map[string]bool{}
	byResource := map[string]redisstream.TestSampleQuery{}
	for _, q := range r.Sample.Queries {
		byResource[q.Resource] = q
	}
	prior := w.FirstSentAt
	for _, kind := range []string{"orders", "fills", "asset", "positions"} {
		q := byResource[kind]
		if q.SentAt == nil || q.LastReceived == nil || q.SentAt.Before(prior) || q.LastReceived.Before(*q.SentAt) || q.LastReceived.After(w.LastReceivedAt) ||
			q.Pages != len(q.LogicalPages) || len(q.Received) != q.Pages || q.ReplayedPages != 0 {
			return nil, DayWindowBlock("query_sequence_unverified")
		}
		prior = *q.LastReceived
		rows := projected[kind]
		var err error
		pages := []map[string]any{}
		observed := map[string]time.Time{}
		var feeVerified []bool
		count := 0
		for i, e := range q.LogicalPages {
			if e.Stream != prefix+":reply" || e.Routing.Env != wireEnv || e.Routing.AccountID != account || e.Routing.GatewayID != account || e.Routing.BrokerID != "huaxin" ||
				e.MessageID == "" || seen[e.MessageID] || e.OriginMessageID != q.MessageID || e.Action != ledger.CurrentBaselineQueryActions[kind] || q.Received[i].Before(*q.SentAt) || q.Received[i].After(*q.LastReceived) {
				return nil, ledger.ErrCurrentBaselineScope
			}
			seen[e.MessageID] = true
			observed[e.MessageID] = q.Received[i].UTC()
			var p struct {
				Items   []dayRow `json:"items"`
				Account dayRow   `json:"account"`
			}
			if json.Unmarshal(e.Payload, &p) != nil {
				return nil, ledger.ErrCurrentBaselineInput
			}
			n := len(p.Items)
			switch kind {
			case "asset":
				if !compatibleDeduction(p.Account["available_includes_frozen_deduction"]) {
					return nil, DayWindowBlock("cash_deduction_unverified")
				}
				if fee := p.Account["frozen_fee"]; len(fee) > 0 && string(fee) != "null" {
					if amount := dayAmount(fee); amount == nil || amount.Sign() != 0 {
						return nil, DayWindowBlock("cash_deduction_unverified")
					}
				}
				n = 1
			case "positions":
				for _, row := range p.Items {
					if !compatibleDeduction(row["sellable_includes_frozen_deduction"]) {
						return nil, DayWindowBlock("sellable_deduction_unverified")
					}
				}
			case "fills":
				for _, row := range p.Items {
					feeVerified = append(feeVerified, string(row["fee_complete"]) == "true")
				}
			}
			count += n
			pages = append(pages, map[string]any{"entry_id": e.StreamID, "message_id": e.MessageID, "page_index": i, "stream": e.Stream, "received_at": observed[e.MessageID], "body_sha256": digest([]byte(e.BodyText)), "row_count": n, "is_last": i == len(q.LogicalPages)-1})
		}
		if count != *q.Rows || kind == "fills" && len(feeVerified) != len(rows) {
			return nil, ledger.ErrCurrentBaselineInput
		}
		queries = append(queries, map[string]any{"resource": kind, "action": ledger.CurrentBaselineQueryActions[kind], "origin_message_id": q.MessageID, "query_id": nil, "counter_session_id": s.CounterSessionID, "connection_generation": r.ConnectionGeneration, "trade_date": day, "started_at": q.SentAt.UTC(), "completed_at": q.LastReceived.UTC(), "status": "completed", "last_page_seen": true, "page_count": len(pages), "row_count": count, "pages": pages})
		if kind == "asset" {
			c.Cash, err = dayCash(cash, q.Received[0], s)
			if err != nil {
				return nil, DayWindowBlock("cash_scope_unverified")
			}
			continue
		}
		for i := range rows {
			var fields dayRow
			if json.Unmarshal(rows[i].Document, &fields) != nil {
				return nil, ledger.ErrCurrentBaselineInput
			}
			at, ok := observed[text(fields["source_reply_message_id"])]
			if !ok {
				return nil, ledger.ErrCurrentBaselineInput
			}
			fields["source_observed_at"], _ = json.Marshal(at)
			fields["security_id"], _ = json.Marshal(text(fields["symbol"]) + "." + text(fields["exchange"]))
			switch kind {
			case "orders":
				if !closedOrdinaryOrder(fields) {
					return nil, DayWindowBlock("order_closure_unverified")
				}
			case "positions":
				key := text(fields["security_id"])
				n, err := integer(fields["sellable_qty"])
				if _, exists := sellable[key]; exists || err != nil {
					return nil, DayWindowBlock("day_sellable_delta_unverified")
				}
				sellable[key] = n
				// No active orders to reserve against. Use only the counter's actual
				// sellable amount. In particular quantity-sellable is NOT frozen_qty.
				fields["sellable_includes_frozen_deduction"] = json.RawMessage("true")
				fields["semantics_evidence"] = json.RawMessage(`["huaxin_net_sellable","no_active_day_orders","open_sellable_minus_sells","sellable_matched_to_ledger"]`)
				if r.Carry != nil && text(fields["security_id"]) == r.Carry.SecurityID {
					fields["semantics_evidence"] = json.RawMessage(`["huaxin_net_sellable","no_active_day_orders","reviewed_simulation_carry_minus_sells","sellable_matched_to_ledger"]`)
				}
			case "fills":
				if !feeVerified[i] {
					// This projection does not establish completeness of fees.
					fields["fee"] = json.RawMessage("null")
				}
			}
			rows[i].Document, err = json.Marshal(fields)
			if err != nil {
				return nil, err
			}
		}
		c.Resources[kind] = rows
	}
	c.Queries, _ = json.Marshal(queries)
	m.Consistency.Coverage = map[string]any{"trade_date": day, "policy": dayPolicy, "opening_baseline_id": openingID, "matched_fills": v.LedgerFills, "order_fill_totals_matched": v.FillTotalsMatched, "position_deltas_matched": v.PositionsMatched, "cash_source": "counter_available_after_fills", "fee_reconciliation_verified": false}
	// Keep the previous reader compatible without making its labels admission criteria.
	if r.Environment == "test" {
		m.Review = &v
		m.Consistency.Coverage["scope"] = "huaxin_test_ordinary_day"
		if r.Carry != nil {
			m.Consistency.Coverage["simulation_carry"] = *r.Carry
			m.Consistency.Coverage["position_deltas_matched_after_carry"] = true
		}
	}
	proof, err := json.Marshal([]any{dayPolicy, m.Consistency, v})
	if err != nil {
		return nil, err
	}
	c.CollectionID = digest(append(proof, c.Queries...))
	prepared, err := ledger.PrepareBaselineWindow(c)
	if err != nil {
		return nil, err
	}
	revision := r.Revision.AccountRevision
	m.CurrentBaselineManifest = ledger.CurrentBaselineManifest{
		SchemaVersion: "relay.account_baseline.v1", BaselineID: "ab-" + digest([]byte(prepared.Digest()+":"+now.UTC().Format(time.RFC3339Nano))), Scope: s,
		CollectionID: c.CollectionID, PublicationGeneration: revision, LedgerRevision: &revision, RevisionEvidence: c.RevisionEvidence,
		StartedAt: c.StartedAt.UTC(), CompletedAt: c.CompletedAt.UTC(), PublishedAt: now.UTC(), ValidUntil: v.FreshUntil, Completeness: "complete", MissingSecurityMeansZero: true,
		Cash: c.Cash, Queries: c.Queries, Resources: prepared.Summaries(), Limitations: []ledger.CurrentBaselineLimitation{},
	}
	for k, resource := range m.Resources {
		resource.Completeness = "complete"
		m.Resources[k] = resource
	}
	m.Consistency.CurrentBaselineConsistency = ledger.CurrentBaselineConsistency{Level: "reconciled_current", CoverageVerified: true, QueryEffectsReconciled: true}
	return &DayWindow{Manifest: m, window: prepared, sellable: sellable}, nil
}

func compatibleDeduction(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null" || string(raw) == "true"
}

// Only the T+1 case is supported. A zero position may be absent from a
// complete broker response. Sales may not consume purchases from this day.
func ordinarySellable(open []json.RawMessage, rows dayRows) bool {
	left := map[daySecurity]int64{}
	for _, raw := range open {
		var p struct {
			daySecurity
			Sellable *int64 `json:"sellable_qty"`
		}
		if json.Unmarshal(raw, &p) != nil || p.Sellable == nil || *p.Sellable < 0 {
			return false
		}
		left[p.daySecurity] = *p.Sellable
	}
	for _, row := range rows["fills"] {
		var f struct {
			daySecurity
			Side string `json:"trade_side"`
			Qty  int64  `json:"qty"`
		}
		if json.Unmarshal(row.Document, &f) != nil {
			return false
		}
		if f.Side == "S" {
			if f.Qty > left[f.daySecurity] {
				return false
			}
			left[f.daySecurity] -= f.Qty
		}
	}
	for _, row := range rows["positions"] {
		var p struct {
			daySecurity
			Sellable *int64 `json:"sellable_qty"`
			Frozen   *int64 `json:"frozen_qty"`
		}
		if json.Unmarshal(row.Document, &p) != nil || p.Sellable == nil || *p.Sellable != left[p.daySecurity] || p.Frozen != nil && *p.Frozen != 0 {
			return false
		}
		delete(left, p.daySecurity)
	}
	for _, n := range left {
		if n != 0 {
			return false
		}
	}
	return true
}

func closedOrdinaryOrder(m dayRow) bool {
	if string(m["is_terminal"]) != "true" || text(m["business_type"]) != "S" || string(m["leaves_qty"]) != "0" {
		return false
	}
	qty, e := integer(m["order_qty"])
	filled, f := integer(m["cum_filled_qty"])
	if e != nil || f != nil || qty <= 0 {
		return false
	}
	switch text(m["status"]) {
	case "filled":
		return qty == filled
	case "cancelled":
		return filled < qty
	case "rejected":
		return filled == 0
	}
	return false
}

func dayCash(raw json.RawMessage, at time.Time, s ledger.CurrentBaselineScope) (json.RawMessage, error) {
	var m dayRow
	if json.Unmarshal(raw, &m) != nil {
		return nil, ledger.ErrCurrentBaselineInput
	}
	a, b := dayAmount(m["cash_available"]), dayAmount(m["cash_total"])
	if a == nil || b == nil || a.Sign() < 0 || a.Cmp(b) != 0 || string(m["currency"]) != "null" && text(m["currency"]) != "CNY" {
		return nil, ledger.ErrCurrentBaselineUnavailable
	}
	if string(m["frozen_cash"]) != "null" && text(m["frozen_cash"]) != "0" {
		return nil, ledger.ErrCurrentBaselineUnavailable
	}
	// This policy is limited to the CNY-only ordinary cash account with no
	// outstanding orders and no difference between available and total cash.
	delete(m, "cash_scope")
	m["scope"], _ = json.Marshal(map[string]any{"kind": "counter", "broker_id": s.BrokerID, "account_id": s.AccountID, "gateway_id": s.GatewayID, "currency": "CNY"})
	m["currency"] = json.RawMessage(`"CNY"`)
	m["source_observed_at"], _ = json.Marshal(at.UTC())
	m["available_includes_frozen_deduction"] = json.RawMessage("true")
	m["semantics_evidence"] = json.RawMessage(`["huaxin_cny_cash_policy","counter_available_equals_total","no_active_day_orders","matched_intraday_cash_snapshot"]`)
	return json.Marshal(m)
}
