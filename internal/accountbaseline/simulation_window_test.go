package accountbaseline

import (
	"bytes"
	"encoding/json"
	"errors"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
)

func windowFixture(t *testing.T) redisstream.TestBaselineSources {
	t.Helper()
	r := simulationFixture(t)
	r.RevisionBefore = ledger.CurrentBaselineRevisionEvidence{Epoch: strings.Repeat("1", 32), AccountRevision: "8", UnscopedRevision: "1"}
	r.RevisionAfter = r.RevisionBefore
	r.Problems = nil
	r.History = nil
	for _, role := range []string{"cmd.trade", "cmd.query", "reply", "event", "dlq"} {
		r.History = append(r.History, redisstream.ProfileHistory{Stream: "relay:test:v1:huaxin:00030484:" + role, Rows: 1, Tail: "100-0", Digest: "sha"})
	}
	for i := range r.Sample.Queries {
		q := &r.Sample.Queries[i]
		at := fixtureStart.Add(time.Second)
		q.SentAt, q.LastReceived, q.Received = &at, &at, []time.Time{at}
	}
	return r
}

// Exercise both wire identities without connecting a production reader.
func TestHuaxinOrdinaryDayParity(t *testing.T) {
	t.Run("after_fill", func(t *testing.T) { checkOrdinaryDay(t, windowFixture(t), 0) })
	t.Run("before_first_order", func(t *testing.T) {
		r := windowFixture(t)
		r.TradeArchiveDay.Submit = ledger.TestTradeArchiveCounts{}
		f := r.DayFacts
		f.Orders, f.Fills = nil, nil
		position := json.RawMessage(`{"symbol":"000001","exchange":"SZ","quantity":300,"sellable_qty":300}`)
		f.Positions = []json.RawMessage{position}
		f.Opening, f.OpeningCash = f.Positions, f.CurrentCash
		for i := range r.Sample.Queries {
			q := &r.Sample.Queries[i]
			if q.Resource == "asset" {
				continue
			}
			items := []json.RawMessage{}
			if q.Resource == "positions" {
				items = f.Positions
			}
			*q.Rows = len(items)
			p := fixturePage(q.Resource, 0, true, map[string]any{"items": items})
			page, err := redisstream.DecodeEntry(p.Stream, p.EntryID, map[string]any{"body": p.Body})
			if err != nil {
				t.Fatal(err)
			}
			q.LogicalPages[0] = page
		}
		live := checkOrdinaryDay(t, r, 300)
		t.Run("unexplained_prior_day_carry", func(t *testing.T) {
			// A complete live query matching the ledger cannot correct an older open.
			stale, facts := r, *f
			facts.Opening = []json.RawMessage{json.RawMessage(`{"symbol":"000001","exchange":"SZ","quantity":200,"sellable_qty":200}`)}
			stale.DayFacts = &facts
			now := fixtureStart.Add(time.Minute)
			review := ReviewSimulationDay(stale, now)
			if !review.Fresh || !review.SellableMatched || !review.CashMatched ||
				!reflect.DeepEqual(review.Blockers, []string{"day_position_delta_unverified"}) {
				t.Fatalf("unexpected day review: %+v", review)
			}
			w, err := BuildSimulationWindow(stale, "00030484", "original-open", now, nil)
			if w != nil || !errors.Is(err, DayWindowBlock("day_position_delta_unverified")) {
				t.Fatalf("unexplained position change did not block current: %v", err)
			}
			checkReviewedCarry(t, stale, now, live)
		})
	})
}

func checkOrdinaryDay(t *testing.T, r redisstream.TestBaselineSources, sellable int64) *DayWindow {
	t.Helper()
	// The production parity leg rewrites the routing on its own pages.
	r.History = slices.Clone(r.History)
	sample := *r.Sample
	sample.Queries = slices.Clone(sample.Queries)
	for i := range sample.Queries {
		sample.Queries[i].LogicalPages = slices.Clone(sample.Queries[i].LogicalPages)
	}
	r.Sample = &sample
	const account = "00030484"
	now := fixtureStart.Add(time.Minute)
	paper, err := BuildSimulationWindow(r, account, "opening", now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if paper.Manifest.Consistency.Coverage["scope"] != "huaxin_test_ordinary_day" {
		t.Fatal("lost legacy test diagnostics")
	}
	e, checks := simulationEvidence(r)
	e.Environment = "production"
	if _, err := buildDayWindow(e, checks, account, "opening", now); err == nil {
		t.Fatal("accepted test streams under a production scope")
	}
	for i := range e.History {
		e.History[i].Stream = strings.Replace(e.History[i].Stream, "relay:test:", "relay:prod:", 1)
	}
	if _, err := buildDayWindow(e, checks, account, "opening", now); err == nil {
		t.Fatal("accepted mixed replies")
	}
	for _, q := range e.Sample.Queries {
		for i, page := range q.LogicalPages {
			a := ledger.CurrentBaselineArchive{Body: page.BodyText}
			mutate(t, &a, func(body map[string]any) {
				body["routing"].(map[string]any)["env"] = "prod"
			})
			stream := strings.Replace(page.Stream, "relay:test:", "relay:prod:", 1)
			q.LogicalPages[i], err = redisstream.DecodeEntry(stream, page.StreamID, map[string]any{"body": a.Body})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := BuildSimulationWindow(r, account, "opening", now, nil); err == nil {
		t.Fatal("public TEST adapter accepted production pages")
	}
	live, err := buildDayWindow(e, checks, account, "opening", now)
	if err != nil {
		t.Fatal(err)
	}
	a, b := paper.Manifest, live.Manifest
	if paper.Matches(live) || a.BaselineID == b.BaselineID || b.Scope.Environment != "production" || b.Review != nil {
		t.Fatal("window identities were not isolated")
	}
	if !bytes.Equal(a.Cash, b.Cash) || !reflect.DeepEqual(a.Resources, b.Resources) {
		t.Fatal("route changed cash or canonical resource summaries")
	}
	checkDaySDK(t, now, paper, live)
	for _, w := range []*DayWindow{paper, live} {
		m := w.Manifest
		if m.Consistency.Coverage["policy"] != "huaxin_cash_equity_day.v1" || m.Consistency.Coverage["fee_reconciliation_verified"] != false || m.ExecutionReady {
			t.Fatal("unexpected strategy evidence")
		}
		req := trading.SubmitOrderRequest{AccountID: account, TradeDate: r.TradeDate, TradeSide: "S", Symbol: "000001", Exchange: "SZ"}
		c := ledger.OrderCondition{BaselineID: m.BaselineID, LedgerRevision: "8"}
		p, err := w.Reservation(m.Scope.Environment, c, req, now)
		if err != nil || p.Sellable != sellable || p.CashAvailable == "" || p.Environment != m.Scope.Environment || p.GatewayID != account || p.Request != req {
			t.Fatal(p, err)
		}
		other := paper
		if w == paper {
			other = live
		}
		if _, err := w.Reservation(other.Manifest.Scope.Environment, c, req, now); err == nil {
			t.Fatal("wrong environment accepted")
		}
		if _, err := other.Reservation(other.Manifest.Scope.Environment, c, req, now); err == nil {
			t.Fatal("cross-environment baseline accepted")
		}
	}
	return live
}

func checkReviewedCarry(t *testing.T, r redisstream.TestBaselineSources, now time.Time, live *DayWindow) {
	t.Helper()
	c := SimulationCarry{AccountID: "00030484", TradeDate: r.TradeDate, OpeningID: "pb-" + strings.Repeat("a", 64),
		SecurityID: "000001.SZ", From: 200, To: 300}
	original := string(r.DayFacts.Opening[0])
	build := func(s redisstream.TestBaselineSources, carry SimulationCarry, at time.Time) (*DayWindow, error) {
		return BuildSimulationWindow(s, c.AccountID, c.OpeningID, at, &carry)
	}
	w, err := build(r, c, now)
	if err != nil {
		t.Fatal(err)
	}
	again, err := build(r, c, now.Add(time.Second))
	if err != nil || !w.Matches(again) || string(r.DayFacts.Opening[0]) != original {
		t.Fatal("carry changed the source or was applied twice", err)
	}
	m := w.Manifest
	proof := m.Consistency.Coverage
	if proof["simulation_carry"] != c || proof["position_deltas_matched"] != false || proof["position_deltas_matched_after_carry"] != true ||
		m.Review.PositionsMatched || !m.Review.SampleMatched || m.ExecutionReady {
		t.Fatal("raw and adjusted outcomes not distinguished")
	}
	page, err := w.Page("positions", "", 500)
	if err != nil || len(page.Items) != 1 || !bytes.Contains(page.Items[0], []byte("reviewed_simulation_carry_minus_sells")) {
		t.Fatal("missing sellable provenance", err)
	}
	checkDaySDK(t, now, w, live)
	req := trading.SubmitOrderRequest{AccountID: c.AccountID, TradeDate: r.TradeDate, TradeSide: "S", Symbol: "000001", Exchange: "SZ"}
	cond := ledger.OrderCondition{BaselineID: m.BaselineID, LedgerRevision: "8"}
	if p, err := w.Reservation("test", cond, req, now); err != nil || p.Sellable != 300 {
		t.Fatal("wrong sellable", err)
	}
	cond.BaselineID = "old"
	if _, err := w.Reservation("test", cond, req, now); err == nil {
		t.Fatal("accepted old baseline")
	}
	for name, change := range map[string]func(*SimulationCarry){
		"another day":                 func(x *SimulationCarry) { x.TradeDate = "2026-11-18" },
		"account":                     func(x *SimulationCarry) { x.AccountID = "other" },
		"open version":                func(x *SimulationCarry) { x.OpeningID = "pb-" + strings.Repeat("b", 64) },
		"another security":            func(x *SimulationCarry) { x.SecurityID = "600000.SH" },
		"old quantity":                func(x *SimulationCarry) { x.From = 100 },
		"unexpected current quantity": func(x *SimulationCarry) { x.To = 400 },
	} {
		x := c
		change(&x)
		if _, err := build(r, x, now); err == nil {
			t.Error("accepted", name)
		}
	}
	if _, err := build(r, c, fixtureStart.Add(3*time.Minute)); !errors.Is(err, DayWindowBlock("collection_expired")) {
		t.Fatal(err)
	}
	e, checks := simulationEvidence(r)
	e.Environment, e.Carry = "production", &c
	if _, err := buildDayWindow(e, checks, c.AccountID, c.OpeningID, now); !errors.Is(err, DayWindowBlock("simulation_carry_scope_mismatch")) {
		t.Fatal("production accepted carry", err)
	}
	bad, facts := r, *r.DayFacts
	bad.DayFacts = &facts
	facts.Opening = append([]json.RawMessage{r.DayFacts.Opening[0]}, json.RawMessage(`{"symbol":"600000","exchange":"SH","quantity":100,"sellable_qty":100}`))
	if _, err := build(bad, c, now); !errors.Is(err, DayWindowBlock("day_position_delta_unverified")) {
		t.Fatal("masked second discrepancy", err)
	}
	facts.Opening = r.DayFacts.Opening
	facts.Positions = nil
	if _, err := build(bad, c, now); !errors.Is(err, DayWindowBlock("day_ledger_positions_differ")) {
		t.Fatal("masked ledger discrepancy", err)
	}
}

func TestSimulationCarryAfterBuy(t *testing.T) {
	r := windowFixture(t)
	now := fixtureStart.Add(time.Minute)
	c := SimulationCarry{AccountID: "00030484", TradeDate: r.TradeDate, OpeningID: "pb-" + strings.Repeat("b", 64),
		SecurityID: "000001.SZ", From: 200, To: 300}
	r.DayFacts.Opening = []json.RawMessage{json.RawMessage(`{"symbol":"000001","exchange":"SZ","quantity":200,"sellable_qty":200}`)}
	for _, sellable := range []int{300, 400, 200} {
		pos, _ := json.Marshal(map[string]any{"symbol": "000001", "exchange": "SZ", "quantity": 400, "sellable_qty": sellable})
		r.DayFacts.Positions = []json.RawMessage{pos}
		for i := range r.Sample.Queries {
			q := &r.Sample.Queries[i]
			if q.Resource != "positions" {
				continue
			}
			p := fixturePage(q.Resource, 0, true, map[string]any{"items": r.DayFacts.Positions})
			page, err := redisstream.DecodeEntry(p.Stream, p.EntryID, map[string]any{"body": p.Body})
			if err != nil {
				t.Fatal(err)
			}
			q.LogicalPages[0] = page
		}
		w, err := BuildSimulationWindow(r, c.AccountID, c.OpeningID, now, &c)
		if sellable == 300 {
			if err != nil || w.Manifest.Review.LedgerFills != 1 {
				t.Fatal("expected one real buy", err)
			}
		} else if !errors.Is(err, DayWindowBlock("day_sellable_delta_unverified")) {
			t.Fatalf("incorrect sellable %d: %v", sellable, err)
		}
	}
	c.TradeDate = "2026-11-18"
	next, err := BuildSimulationWindow(windowFixture(t), c.AccountID, "new-open", now, &c)
	if err != nil || next.Manifest.Consistency.Coverage["simulation_carry"] != nil {
		t.Fatal("carried into next day", err)
	}
}

func checkDaySDK(t *testing.T, now time.Time, windows ...*DayWindow) {
	t.Helper()
	var samples []map[string]any
	for _, w := range windows {
		m := w.Manifest
		data := map[string]any{
			"manifest": m,
			"validity": ledger.CurrentBaselineValidity{BaselineID: m.BaselineID, Status: "current",
				CurrentLedgerRevision: m.LedgerRevision, CheckedAt: now, ValidUntil: m.ValidUntil, Reasons: []string{}},
		}
		for resource := range m.Resources {
			p, err := w.Page(resource, "", 500)
			if err != nil {
				t.Fatal(err)
			}
			data[resource] = p
		}
		samples = append(samples, data)
	}
	wire, err := json.Marshal(samples)
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"0.1.48", "0.1.50"} {
		cmd := exec.CommandContext(t.Context(), "python3", "-I", "-B", "-S", "../../tests/integration/sdk_account_discovery.py", version, "day")
		cmd.Stdin = bytes.NewReader(wire)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("published SDK %s day parity: %v: %s", version, err, out)
		}
	}
}

func TestDayWindowBlockReasons(t *testing.T) {
	for reason, change := range map[DayWindowBlock]func(*redisstream.TestBaselineSources){
		"day_orders_differ":                     func(r *redisstream.TestBaselineSources) { r.DayFacts.Orders = nil },
		"day_fills_differ":                      func(r *redisstream.TestBaselineSources) { r.DayFacts.Fills = nil },
		"day_ledger_positions_differ":           func(r *redisstream.TestBaselineSources) { r.DayFacts.Positions = nil },
		"day_cash_snapshot_unverified":          func(r *redisstream.TestBaselineSources) { r.DayFacts.CurrentCash = nil },
		"day_or_ambiguous_obligations":          func(r *redisstream.TestBaselineSources) { r.Obligations.Unpublished++ },
		"ledger_revision_changed_during_review": func(r *redisstream.TestBaselineSources) { r.RevisionAfter.AccountRevision = "9" },
		"day_evidence_unverified":               func(r *redisstream.TestBaselineSources) { r.Problems = []string{"relay:private:stream"} },
		"sample_window_changed_or_too_long":     func(r *redisstream.TestBaselineSources) { r.Sample.Window.After.Events++ },
		"collection_expired":                    func(r *redisstream.TestBaselineSources) {},
	} {
		t.Run(string(reason), func(t *testing.T) {
			r := windowFixture(t)
			change(&r)
			now := fixtureStart.Add(time.Minute)
			if reason == "collection_expired" {
				now = fixtureStart.Add(3 * time.Minute)
			}
			w, err := BuildSimulationWindow(r, "00030484", "opening", now, nil)
			if w != nil || !errors.Is(err, ledger.ErrCurrentBaselineUnavailable) || !errors.Is(err, reason) {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}
}

func TestSimulationWindowEvidence(t *testing.T) {
	r := windowFixture(t)
	now := fixtureStart.Add(time.Minute)
	build := func() *DayWindow {
		t.Helper()
		v, err := BuildSimulationWindow(r, "00030484", "opening", now, nil)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	w := build()
	condition := ledger.OrderCondition{BaselineID: w.Manifest.BaselineID, LedgerRevision: "8"}
	req := trading.SubmitOrderRequest{AccountID: "00030484", TradeDate: "2026-11-19", TradeSide: "S", Symbol: "000001", Exchange: "SZ"}
	proof, err := w.Reservation("test", condition, req, now)
	if err != nil || proof.Sellable != 0 || proof.CashAvailable == "" || proof.Generation != 1 {
		t.Fatal(proof, err)
	}
	if _, err := w.Reservation("test", condition, req, now.Add(3*time.Minute)); err == nil {
		t.Fatal("expired admission")
	}
	req.Symbol = "000002"
	if _, err := w.Reservation("test", condition, req, now); err == nil {
		t.Fatal("foreign sellable accepted")
	}
	req.TradeSide = "B"
	condition.LedgerRevision = "9"
	if _, err := w.Reservation("test", condition, req, now); err == nil {
		t.Fatal("different admission revision")
	}
	if w.Manifest.ExecutionReady || w.Manifest.Completeness != "complete" || !w.Manifest.MissingSecurityMeansZero || w.Manifest.Review.NotionalMatched {
		t.Fatal("unexpected scope or cash reconciliation")
	}
	coverage := w.Manifest.Consistency.Coverage
	if coverage["cash_source"] != "counter_available_after_fills" || coverage["fee_reconciliation_verified"] != false {
		t.Fatal("current buying power is not proof of fee reconciliation", coverage)
	}
	now = now.Add(time.Second)
	if !w.Matches(build()) {
		t.Fatal("fixed evidence did not reproduce")
	}
	r.RevisionBefore.AccountRevision = "9"
	r.RevisionAfter = r.RevisionBefore
	if w.Matches(build()) {
		t.Fatal("changed revision ignored")
	}
	if _, err := BuildSimulationWindow(r, "00030484", "opening", fixtureStart.Add(3*time.Minute), nil); err == nil {
		t.Fatal("expired window renewed")
	}
	if _, err := BuildSimulationWindow(r, "other", "opening", now, nil); err == nil {
		t.Fatal("wrong account accepted")
	}
	for name, change := range map[string]func(*redisstream.TestBaselineSources){
		"unknown receipt time": func(r *redisstream.TestBaselineSources) { r.Sample.Queries[0].Received = nil },
		"overlap":              func(r *redisstream.TestBaselineSources) { at := fixtureStart; r.Sample.Queries[0].SentAt = &at },
		"scope mismatch": func(r *redisstream.TestBaselineSources) {
			r.Sample.Queries[0].LogicalPages[0].Routing.AccountID = "another"
		},
		"duplicate": func(r *redisstream.TestBaselineSources) { r.Sample.Queries[0].ReplayedPages++ },
		"non-net cash": func(r *redisstream.TestBaselineSources) {
			p := &r.Sample.Queries[0].LogicalPages[0]
			p.Payload = json.RawMessage(strings.Replace(string(p.Payload), `"cash_available":`, `"available_includes_frozen_deduction":false,"cash_available":`, 1))
		},
		"frozen fee": func(r *redisstream.TestBaselineSources) {
			p := &r.Sample.Queries[0].LogicalPages[0]
			p.Payload = json.RawMessage(strings.Replace(string(p.Payload), `"cash_available":`, `"frozen_fee":5,"cash_available":`, 1))
		},
		"unexplained sellable": func(r *redisstream.TestBaselineSources) {
			p := &r.Sample.Queries[1].LogicalPages[0]
			p.Payload = json.RawMessage(strings.Replace(string(p.Payload), `"sellable_qty":0`, `"sellable_qty":100`, 1))
			r.DayFacts.Positions[0] = json.RawMessage(`{"symbol":"000001","exchange":"SZ","quantity":100,"sellable_qty":100}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := windowFixture(t)
			change(&s)
			if _, err := BuildSimulationWindow(s, "00030484", "opening", now, nil); err == nil {
				t.Fatal("missing evidence accepted")
			}
		})
	}
}

func TestSimulationWindowPaging(t *testing.T) {
	r := windowFixture(t)
	src := fixtureSources(t, 501)
	r.TradeArchiveDay.Submit = ledger.TestTradeArchiveCounts{}
	r.DayFacts.Orders, r.DayFacts.Fills, r.DayFacts.Positions = nil, nil, nil
	for i := range r.Sample.Queries {
		q := &r.Sample.Queries[i]
		if q.Resource == "asset" {
			continue
		}
		q.LogicalPages = nil
		q.Received = nil
		*q.Rows = 0
		for _, page := range src.Queries[q.Resource].Replies {
			e, err := redisstream.DecodeEntry(page.Stream, page.EntryID, map[string]any{"body": page.Body})
			if err != nil {
				t.Fatal(err)
			}
			q.LogicalPages = append(q.LogicalPages, e)
			q.Received = append(q.Received, *q.LastReceived)
			if q.Resource == "positions" {
				var p struct {
					Items []json.RawMessage `json:"items"`
				}
				if err := json.Unmarshal(e.Payload, &p); err != nil {
					t.Fatal(err)
				}
				r.DayFacts.Positions = append(r.DayFacts.Positions, p.Items...)
				*q.Rows += len(p.Items)
			}
		}
		q.Pages = len(q.LogicalPages)
	}
	r.DayFacts.Opening = r.DayFacts.Positions
	w, err := BuildSimulationWindow(r, "00030484", "opening", fixtureStart.Add(time.Minute), nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := w.Page("positions", "", 500)
	if err != nil || p.Count != 500 || p.TotalRows != 501 || p.NextCursor == "" || p.PageComplete {
		t.Fatal("first page", err)
	}
	last, err := w.Page("positions", p.NextCursor, 500)
	if err != nil || last.Offset != 500 || last.Count != 1 || !last.PageComplete || last.NextCursor != "" {
		t.Fatal("last page", err)
	}
	if _, err := w.Page("orders", p.NextCursor, 500); err == nil {
		t.Fatal("cross-resource cursor accepted")
	}
	empty, err := w.Page("orders", "", 500)
	if err != nil || !empty.PageComplete || empty.Count != 0 || empty.Items == nil {
		t.Fatal("empty page", err)
	}
}
