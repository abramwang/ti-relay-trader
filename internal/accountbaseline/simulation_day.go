package accountbaseline

import (
	"encoding/json"
	"math/big"
	"strings"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
)

// DayReview is an independent comparison, not a replacement for
// the all-history report or a trading permission. Never emit broker payloads.
type DayReview struct {
	TradeDate         string     `json:"trade_date"`
	HistoryWarnings   []string   `json:"history_warnings"`
	Blockers          []string   `json:"blockers"`
	LedgerOrders      int        `json:"ledger_orders"`
	LedgerFills       int        `json:"ledger_fills"`
	OpeningPositions  int        `json:"opening_positions"`
	OrdersMatched     bool       `json:"orders_matched"`
	FillsMatched      bool       `json:"fills_matched"`
	FillTotalsMatched bool       `json:"order_fill_totals_matched"`
	SellableMatched   bool       `json:"positions_and_sellable_match_ledger"`
	PositionsMatched  bool       `json:"opening_plus_fills_matches_positions"`
	CashMatched       bool       `json:"queried_cash_matches_intraday_snapshot"`
	NotionalMatched   bool       `json:"opening_plus_notional_matches_cash"`
	SampleMatched     bool       `json:"sample_matched"`
	FreshUntil        *time.Time `json:"fresh_until"`
	Fresh             bool       `json:"fresh"`
}

func previousDay(day, today string) bool {
	_, err := time.Parse(time.DateOnly, day)
	return err == nil && day < today
}

func priorObligationsOnly(o ledger.TestObligations, day string) bool {
	if o.Unpublished != 0 || o.UnresolvedCommands != (o.UnresolvedCommandRows > 0) {
		return false
	}
	var commands, orders, cancels int64
	for _, g := range o.CommandGroups {
		if !previousDay(g.ArchiveDay, day) || g.Role != "cmd.trade" || g.Action != "order.submit" || !g.ReplyObserved {
			return false
		}
		commands += g.Count
	}
	for _, g := range o.Orders {
		if !previousDay(g.Day, day) || !(g.PriorResolution || g.RejectedBatchMember || g.Status == "working" && g.OrderEventRecorded) {
			return false
		}
		orders += g.Count
	}
	for _, g := range o.Cancellations {
		closed := g.TargetMatch == "matched" && g.TargetTerminal != nil && *g.TargetTerminal
		absent := g.TargetMatch == "missing" && g.Status == "rejected" && g.OrderNotFound
		if !previousDay(g.Day, day) || !closed && !absent {
			return false
		}
		cancels += g.Count
	}
	return commands == o.UnresolvedCommandRows && orders == o.NonterminalOrders && cancels == o.UnresolvedCancellations
}

func (v *DayReview) checkSimulationSources(r redisstream.TestBaselineSources) {
	d := r.TradeArchiveDay
	day := d.Date
	start, err := time.ParseInLocation(time.DateOnly, day, timeutil.InBusinessLocation(r.Obligations.AsOf).Location())
	if err != nil || day != r.TradeDate || r.CounterSessionID == "" || r.ConnectionGeneration <= 0 || r.HeartbeatID == "" ||
		r.SourceSHA256 == "" || r.Commands == nil || !r.Obligations.LedgerEnabled ||
		r.Obligations.LedgerTradingEnabled || r.Obligations.PublisherBound || r.Obligations.PublisherBusy {
		v.Blockers = append(v.Blockers, "simulation_source_unverified")
		return
	}
	if r.RevisionBefore != r.RevisionAfter {
		v.Blockers = append(v.Blockers, "ledger_revision_changed_during_review")
		return
	}
	for _, c := range []ledger.TestTradeArchiveCounts{d.Submit, d.Batch, d.Cancel} {
		if c.Rows != c.Matched || c.Unregistered != 0 || c.Conflicts != 0 || d.Unclassified != 0 {
			v.Blockers = append(v.Blockers, "day_trade_archive_unverified")
			break
		}
	}
	if !priorObligationsOnly(r.Obligations, day) {
		v.Blockers = append(v.Blockers, "day_or_ambiguous_obligations")
	}
	if r.DayFacts.Errors != 0 || r.ActiveCheckpointError {
		v.Blockers = append(v.Blockers, "day_receiver_errors")
	}
	// A truncated prefix is historical only if even the oldest retained
	// entry precedes this business day. Never compare IDs between streams.
	older := map[string]bool{}
	for _, h := range r.History {
		if h.Rows > 0 && h.Digest != "" {
			ms, _, ok := physicalID(h.RetainedFrom)
			if ok && ms < uint64(start.UnixMilli()) {
				older[h.Stream+":earlier_archive_not_in_redis"] = true
			}
		}
		if h.Problem == "checkpoint_has_errors" && !r.ActiveCheckpointError && r.DayFacts.Errors == 0 {
			older[h.Stream+":"+h.Problem] = true
		}
	}
	for _, p := range r.Problems {
		if older[p] || p == "trade_archive_registration_missing" || p == "ledger_obligations_open" && priorObligationsOnly(r.Obligations, day) {
			v.HistoryWarnings = append(v.HistoryWarnings, p)
		} else {
			v.Blockers = append(v.Blockers, p)
		}
	}
}

type dayRows map[string][]ledger.CurrentBaselineRecord

// Transport and historical continuity checks belong to the source adapter.
// Only a verified reader can supply the day facts to the shared calculation.
type dayEvidence struct {
	Environment          string
	Carry                *SimulationCarry
	TradeDate            string
	CounterSessionID     string
	ConnectionGeneration int64
	SourceSHA256         string
	Revision             ledger.CurrentBaselineRevisionEvidence
	History              []redisstream.ProfileHistory
	DayFacts             *ledger.TestDayFacts
	Sample               *redisstream.TestBaselineSample
}

func simulationEvidence(r redisstream.TestBaselineSources) (dayEvidence, DayReview) {
	v := DayReview{TradeDate: r.TradeDate, HistoryWarnings: []string{}, Blockers: []string{}}
	if r.DayFacts != nil {
		v.checkSimulationSources(r)
	}
	return dayEvidence{
		Environment: "test",
		TradeDate:   r.TradeDate, CounterSessionID: r.CounterSessionID, ConnectionGeneration: r.ConnectionGeneration,
		SourceSHA256: r.SourceSHA256, Revision: r.RevisionBefore, History: r.History, DayFacts: r.DayFacts, Sample: r.Sample,
	}, v
}

func ReviewSimulationDay(r redisstream.TestBaselineSources, now time.Time) DayReview {
	evidence, checks := simulationEvidence(r)
	v, _, _ := reviewDay(evidence, checks, now)
	return v
}

func reviewDay(r dayEvidence, v DayReview, now time.Time) (DayReview, dayRows, json.RawMessage) {
	if r.Sample == nil || r.Sample.Window == nil || r.DayFacts == nil || len(r.Sample.Queries) != 4 {
		v.Blockers = append(v.Blockers, "four_queries_required")
		return v, nil, nil
	}
	w := r.Sample.Window
	until := w.FirstSentAt.Add(3 * time.Minute)
	v.FreshUntil = &until
	v.Fresh = !now.Before(w.LastReceivedAt) && now.Before(until) && timeutil.InBusinessLocation(now).Format(time.DateOnly) == r.TradeDate
	if w.During != (ledger.TestSampleActivity{}) || w.After != (ledger.TestSampleActivity{}) || w.LastReceivedAt.Before(w.FirstSentAt) || !w.LastReceivedAt.Before(until) {
		v.Blockers = append(v.Blockers, "sample_window_changed_or_too_long")
	}
	facts := r.DayFacts
	v.LedgerOrders, v.LedgerFills, v.OpeningPositions = len(facts.Orders), len(facts.Fills), len(facts.Opening)
	rows := dayRows{}
	var cash json.RawMessage
	for _, q := range r.Sample.Queries {
		if q.Problem != "" || q.Rows == nil || !q.SessionMatch || !q.DayMatch || !q.GenerationMatch || !q.Retained || q.PageIndices != "contiguous" || len(q.LogicalPages) == 0 {
			v.Blockers = append(v.Blockers, q.Resource+":unverified_pages")
			continue
		}
		projected, asset, err := project(q.Resource, q.LogicalPages)
		if err != nil || q.Resource != "asset" && len(projected) != *q.Rows {
			v.Blockers = append(v.Blockers, q.Resource+":projection_failed")
			continue
		}
		rows[q.Resource] = projected
		if q.Resource == "asset" {
			cash = asset
			v.CashMatched = matchingCash(facts.CurrentCash, asset, q.LogicalPages[0].ProducedAt)
		}
	}
	if len(rows) != 4 {
		return v, nil, nil
	}
	day := strings.ReplaceAll(r.TradeDate, "-", "")
	v.OrdersMatched = dayRowsMatch(day, rows["orders"], facts.Orders, "gateway_order_id", "order_qty", "cum_filled_qty", "leaves_qty", "is_terminal", "status", "limit_price")
	v.FillsMatched = dayRowsMatch(day, rows["fills"], facts.Fills, "fill_id", "gateway_order_id", "qty", "price")
	v.FillTotalsMatched = matchFillTotals(rows)
	v.SellableMatched = matchSellable(rows["positions"], facts.Positions)
	v.PositionsMatched, v.NotionalMatched = balanceChanges(facts.Opening, facts.OpeningCash, rows, cash)
	if !v.OrdersMatched {
		v.Blockers = append(v.Blockers, "day_orders_differ")
	}
	if !v.FillsMatched {
		v.Blockers = append(v.Blockers, "day_fills_differ")
	}
	if !v.FillTotalsMatched {
		v.Blockers = append(v.Blockers, "day_order_fill_totals_differ")
	}
	if !v.SellableMatched {
		v.Blockers = append(v.Blockers, "day_ledger_positions_differ")
	}
	if !v.PositionsMatched {
		v.Blockers = append(v.Blockers, "day_position_delta_unverified")
	}
	if !v.CashMatched {
		v.Blockers = append(v.Blockers, "day_cash_snapshot_unverified")
	}
	v.SampleMatched = len(v.Blockers) == 0
	return v, rows, cash
}

type dayRow map[string]json.RawMessage

type daySecurity struct {
	Symbol   string `json:"symbol"`
	Exchange string `json:"exchange"`
}

func matchSellable(rows []ledger.CurrentBaselineRecord, persisted []json.RawMessage) bool {
	type holding struct {
		daySecurity
		Qty      int64 `json:"quantity"`
		Sellable int64 `json:"sellable_qty"`
	}
	index := map[daySecurity]holding{}
	for _, raw := range persisted {
		var p holding
		if json.Unmarshal(raw, &p) != nil || p.Qty <= 0 || index[p.daySecurity].Qty != 0 {
			return false
		}
		index[p.daySecurity] = p
	}
	for _, row := range rows {
		var p holding
		if json.Unmarshal(row.Document, &p) != nil {
			return false
		}
		if p.Qty == 0 && p.Sellable == 0 {
			continue
		}
		if index[p.daySecurity] != p {
			return false
		}
		delete(index, p.daySecurity)
	}
	return len(index) == 0
}

func matchFillTotals(rows dayRows) bool {
	type trade struct {
		daySecurity
		Order string `json:"gateway_order_id"`
		Side  string `json:"trade_side"`
	}
	left := map[trade]int64{}
	for _, row := range rows["orders"] {
		var o struct {
			trade
			Cumulative int64 `json:"cum_filled_qty"`
		}
		if json.Unmarshal(row.Document, &o) != nil {
			return false
		}
		if _, ok := left[o.trade]; ok {
			return false
		}
		left[o.trade] = o.Cumulative
	}
	for _, row := range rows["fills"] {
		var f struct {
			trade
			Qty int64 `json:"qty"`
		}
		if json.Unmarshal(row.Document, &f) != nil || f.Qty <= 0 || f.Qty > left[f.trade] {
			return false
		}
		left[f.trade] -= f.Qty
	}
	for _, qty := range left {
		if qty != 0 {
			return false
		}
	}
	return true
}

func matchingCash(current, projected json.RawMessage, produced time.Time) bool {
	var a, b dayRow
	if json.Unmarshal(current, &a) != nil || json.Unmarshal(projected, &b) != nil {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, text(a["captured_at"]))
	if err != nil || !t.Equal(produced) {
		return false
	}
	for _, k := range []string{"cash_total", "cash_available"} {
		p, q := dayAmount(a[k]), dayAmount(b[k])
		// Ledger amounts are numeric(20,6); the wire can carry extra decimals.
		if p == nil || q == nil || p.FloatString(6) != q.FloatString(6) {
			return false
		}
	}
	return true
}

func dayRowsMatch(day string, rows []ledger.CurrentBaselineRecord, persisted []json.RawMessage, key string, fields ...string) bool {
	if len(rows) != len(persisted) {
		return false
	}
	index := map[string]dayRow{}
	identity := func(m dayRow) string {
		id := text(m[key])
		if key == "fill_id" {
			// The Huaxin query space-pads the matching number; the event
			// does not. Preserve zeroes and reject ambiguous matches.
			id = strings.Trim(id, " ")
		}
		return id
	}
	for _, raw := range persisted {
		var m dayRow
		if json.Unmarshal(raw, &m) != nil || identity(m) == "" || index[identity(m)] != nil {
			return false
		}
		index[identity(m)] = m
	}
	fields = append(fields, "symbol", "exchange", "trade_side")
	for _, row := range rows {
		var m dayRow
		if json.Unmarshal(row.Document, &m) != nil || text(m["trade_date"]) != day {
			return false
		}
		id := identity(m)
		p := index[id]
		if p == nil {
			return false
		}
		delete(index, id)
		for _, k := range fields {
			if key == "fill_id" && k == "price" {
				if !dayFillPriceMatches(m[k], p) {
					return false
				}
				continue
			}
			a, e1 := comparisonValue(k, m[k])
			b, e2 := comparisonValue(k, p[k])
			if e1 != nil || e2 != nil || a == "" || a == "null" || a != b {
				return false
			}
		}
	}
	return len(index) == 0
}

// The query and the persisted fill payload must agree before applying
// PostgreSQL numeric(20,6) rounding. A rounded match alone is not evidence.
func dayFillPriceMatches(query json.RawMessage, fill dayRow) bool {
	price, stored := dayAmount(query), dayAmount(fill["price"])
	if price == nil || stored == nil || price.Sign() <= 0 || stored.Sign() <= 0 {
		return false
	}
	raw := fill["source_price"]
	if len(raw) == 0 || string(raw) == "null" {
		return price.Cmp(stored) == 0
	}
	source := dayAmount(raw)
	if source == nil || price.Cmp(source) != 0 {
		return false
	}
	rounded, _ := new(big.Rat).SetString(source.FloatString(6))
	return rounded.Cmp(stored) == 0
}

func dayAmount(raw json.RawMessage) *big.Rat {
	s, err := decimal(raw)
	if err != nil {
		return nil
	}
	n, _ := new(big.Rat).SetString(s)
	return n
}

// No residual tolerance: fees, transfers or unexplained adjustments must be
// identified separately. This checks broker cash; it never estimates buying power.
func balanceChanges(open []json.RawMessage, initial json.RawMessage, rows dayRows, cash json.RawMessage) (bool, bool) {
	var a, b dayRow
	if json.Unmarshal(initial, &a) != nil || json.Unmarshal(cash, &b) != nil {
		return false, false
	}
	quantities := map[string]*big.Int{}
	apply := func(m dayRow, qty int64) bool {
		s, e := text(m["symbol"]), text(m["exchange"])
		if s == "" || e != "SH" && e != "SZ" {
			return false
		}
		id := s + "." + e
		if quantities[id] == nil {
			quantities[id] = new(big.Int)
		}
		quantities[id].Add(quantities[id], big.NewInt(qty))
		return true
	}
	for _, raw := range open {
		var m dayRow
		if json.Unmarshal(raw, &m) != nil {
			return false, false
		}
		q, err := integer(m["quantity"])
		if err != nil || !apply(m, q) {
			return false, false
		}
	}
	delta := new(big.Rat)
	for _, row := range rows["fills"] {
		var m dayRow
		if json.Unmarshal(row.Document, &m) != nil {
			return false, false
		}
		q, err := integer(m["qty"])
		price := dayAmount(m["price"])
		if err != nil || q <= 0 || price == nil || price.Sign() <= 0 {
			return false, false
		}
		switch text(m["trade_side"]) {
		case "B":
		case "S":
			q = -q
		default:
			return false, false
		}
		if !apply(m, q) {
			return false, false
		}
		delta.Sub(delta, price.Mul(price, big.NewRat(q, 1)))
	}
	for _, row := range rows["positions"] {
		var m dayRow
		if json.Unmarshal(row.Document, &m) != nil {
			return false, false
		}
		q, err := integer(m["quantity"])
		sellable, err2 := integer(m["sellable_qty"])
		if err != nil || err2 != nil || sellable > q || !apply(m, -q) {
			return false, false
		}
	}
	positions := true
	for _, v := range quantities {
		if v.Sign() != 0 {
			positions = false
		}
	}
	for _, key := range []string{"cash_total", "cash_available"} {
		before, after := dayAmount(a[key]), dayAmount(b[key])
		if before == nil || after == nil || after.Sub(after, before).Cmp(delta) != 0 {
			return positions, false
		}
	}
	return positions, true
}
