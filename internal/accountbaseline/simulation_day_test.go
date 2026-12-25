package accountbaseline

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
)

func simulationFixture(t *testing.T) redisstream.TestBaselineSources {
	t.Helper()
	s := fixtureSources(t, 0)
	base := fixtureStart
	day := "2026-11-19"
	open := json.RawMessage(`{"cash_total":2000,"cash_available":2000}`)
	current := json.RawMessage(`{"cash_total":995.000000,"cash_available":995.000000,"captured_at":"2026-11-19T01:00:01Z"}`)
	order := orderItem()
	order["status"] = "filled"
	order["gateway_status"] = "filled"
	order["cum_filled_qty"] = 100
	fill := map[string]any{"gateway_order_id": "gw-1", "fill_id": "001", "trade_date": "20261119", "symbol": "000001", "exchange": "SZ", "trade_side": "B", "price": 10, "qty": 100}
	position := map[string]any{"symbol": "000001", "exchange": "SZ", "quantity": 100, "sellable_qty": 0}
	marshal := func(m any) json.RawMessage { b, _ := json.Marshal(m); return b }
	f := ledger.TestDayFacts{OpeningCash: open, CurrentCash: current, Orders: []json.RawMessage{marshal(order)}, Fills: []json.RawMessage{marshal(fill)}, Positions: []json.RawMessage{marshal(position)}}
	delete(order, "status")
	order["atlas_status"] = "filled"
	fill["fill_id"] = "    001"
	r := redisstream.TestBaselineSources{
		TradeDate: day, TradeArchiveDay: ledger.TestTradeArchiveDay{Date: day, Submit: ledger.TestTradeArchiveCounts{Rows: 1, Matched: 1}},
		Obligations: ledger.TestObligations{AsOf: s.ReadAt, LedgerEnabled: true, NonterminalOrders: 1, Orders: []ledger.TestOrderGroup{{Day: "2026-11-18", Status: "working", OrderEventRecorded: true, Count: 1}}},
		Commands:    &ledger.CurrentBaselineCommandInventory{ArchivedWithoutRegistration: 60}, DayFacts: &f,
		SourceSHA256: "source", HeartbeatID: "100-0", CounterSessionID: s.Scope.CounterSessionID, ConnectionGeneration: 1,
		Sample:   &redisstream.TestBaselineSample{Window: &redisstream.TestSampleWindow{FirstSentAt: base, LastReceivedAt: base.Add(2 * time.Second), AsOf: s.ReadAt}},
		Problems: []string{"trade_archive_registration_missing", "ledger_obligations_open", "reply:earlier_archive_not_in_redis"},
		History:  []redisstream.ProfileHistory{{Stream: "reply", Rows: 4, RetainedFrom: "100-0", Digest: "sha"}},
	}
	for _, k := range []string{"asset", "positions", "orders", "fills"} {
		payload := map[string]any{"items": []any{map[string]any{"orders": order, "positions": position, "fills": fill}[k]}}
		if k == "asset" {
			payload = map[string]any{"account": map[string]any{"account_id": s.Scope.AccountID, "cash_total": 995, "cash_available": 995}}
		}
		p := fixturePage(k, 0, true, payload)
		e, err := redisstream.DecodeEntry(p.Stream, p.EntryID, map[string]any{"body": p.Body})
		if err != nil {
			t.Fatal(err)
		}
		n := 1
		r.Sample.Queries = append(r.Sample.Queries, redisstream.TestSampleQuery{Resource: k, MessageID: e.OriginMessageID, Rows: &n, Pages: 1, SessionMatch: true, DayMatch: true, GenerationMatch: true, Retained: true, PageIndices: "contiguous", LogicalPages: []redisstream.EntryEnvelope{e}})
	}
	return r
}

func TestSimulationDayRealisticSample(t *testing.T) {
	r := simulationFixture(t)
	v := ReviewSimulationDay(r, fixtureStart.Add(time.Minute))
	if !v.SampleMatched || !v.Fresh || len(v.HistoryWarnings) != 3 || v.NotionalMatched || !v.CashMatched {
		t.Fatalf("%+v", v)
	}
	if r.Sample.EconomicInclusionVerified || r.ContinuityVerified || r.AllWritersVerified {
		t.Fatal("promoted all-history proof")
	}
	old := ReviewSimulationDay(r, fixtureStart.Add(3*time.Minute))
	if !old.SampleMatched || old.Fresh {
		t.Fatal("replay renewed a sample")
	}
	raw, _ := json.Marshal(r)
	for _, s := range []string{"cash_total", "gateway_order_id", "sellable_qty", "atlas_status"} {
		if strings.Contains(string(raw), s) {
			t.Fatal("private row in diagnostic", s)
		}
	}
}

func TestSimulationDayFillSourcePrice(t *testing.T) {
	for _, tc := range []struct {
		name, query, source, stored string
		match                       bool
	}{
		{"SH tail", "0.9560000000000001", "0.9560000000000001", "0.956000", true},
		{"SZ tail", "1.2610000000000001", "1.2610000000000001", "1.261000", true},
		{"decimal spelling", "1.26100", "1.261", "1.261000", true},
		{"different original", "0.9560000000000001", "0.9560000000000002", "0.956000", false},
		{"query matches only rounded price", "0.956", "0.9560000000000001", "0.956000", false},
		{"ledger mismatch", "1.2610000000000001", "1.2610000000000001", "1.261001", false},
		{"unproven tail", "1.2610000000000001", "null", "1.261000", false},
		{"legacy exact", "1.261", "null", "1.261000", true},
		{"bad source", "1.261", `"invalid"`, "1.261000", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := simulationFixture(t)
			p := &r.Sample.Queries[3].LogicalPages[0]
			p.Payload = json.RawMessage(strings.Replace(string(p.Payload), `"price":10`, `"price":`+tc.query, 1))
			f := &r.DayFacts.Fills[0]
			*f = json.RawMessage(strings.Replace(string(*f), `"price":10`, `"price":`+tc.stored+`,"source_price":`+tc.source, 1))
			v := ReviewSimulationDay(r, fixtureStart.Add(time.Minute))
			if v.FillsMatched != tc.match || v.SampleMatched != tc.match || !v.FillTotalsMatched || !v.CashMatched {
				t.Fatal(v)
			}
		})
	}
}

func TestSimulationDayRejectsGaps(t *testing.T) {
	for name, mutate := range map[string]func(*redisstream.TestBaselineSources){
		"missing IDs":        func(r *redisstream.TestBaselineSources) { r.Sample.Queries = r.Sample.Queries[:2] },
		"same day working":   func(r *redisstream.TestBaselineSources) { r.Obligations.Orders[0].Day = r.TradeDate },
		"missing day":        func(r *redisstream.TestBaselineSources) { r.Obligations.Orders[0].Day = "" },
		"unknown submission": func(r *redisstream.TestBaselineSources) { r.Obligations.Unpublished = 1 },
		"unregistered today": func(r *redisstream.TestBaselineSources) { r.TradeArchiveDay.Submit.Matched = 0 },
		"gap today":          func(r *redisstream.TestBaselineSources) { r.History[0].RetainedFrom = "1999999999999-0" },
		"revision":           func(r *redisstream.TestBaselineSources) { r.RevisionAfter.AccountRevision = "2" },
		"receiver":           func(r *redisstream.TestBaselineSources) { r.ActiveCheckpointError = true },
		"day parse":          func(r *redisstream.TestBaselineSources) { r.DayFacts.Errors++ },
		"delayed":            func(r *redisstream.TestBaselineSources) { r.Sample.Window.After.Events++ },
		"during":             func(r *redisstream.TestBaselineSources) { r.Sample.Window.During.Dispatches++ },
		"query replacement":  func(r *redisstream.TestBaselineSources) { r.Sample.Queries[0].GenerationMatch = false },
		"holding": func(r *redisstream.TestBaselineSources) {
			r.DayFacts.Opening = []json.RawMessage{json.RawMessage(`{"symbol":"000001","exchange":"SZ","quantity":100}`)}
		},
		"sellable": func(r *redisstream.TestBaselineSources) {
			r.DayFacts.Positions[0] = json.RawMessage(`{"symbol":"000001","exchange":"SZ","quantity":100,"sellable_qty":100}`)
		},
		"no fills": func(r *redisstream.TestBaselineSources) { r.DayFacts.Fills = nil },
		"cash time": func(r *redisstream.TestBaselineSources) {
			r.DayFacts.CurrentCash = json.RawMessage(`{"cash_available":995,"cash_total":995}`)
		},
		"zeroes": func(r *redisstream.TestBaselineSources) {
			r.DayFacts.Fills[0] = json.RawMessage(strings.Replace(string(r.DayFacts.Fills[0]), `"001"`, `"1"`, 1))
		},
		"conflicting status": func(r *redisstream.TestBaselineSources) {
			p := &r.Sample.Queries[2].LogicalPages[0]
			p.Payload = json.RawMessage(strings.Replace(string(p.Payload), `"atlas_status":`, `"status":"working","atlas_status":`, 1))
		},
		"fill total": func(r *redisstream.TestBaselineSources) {
			p := &r.Sample.Queries[3].LogicalPages[0]
			p.Payload = json.RawMessage(strings.Replace(string(p.Payload), `"qty":100`, `"qty":99`, 1))
			r.DayFacts.Fills[0] = json.RawMessage(strings.Replace(string(r.DayFacts.Fills[0]), `"qty":100`, `"qty":99`, 1))
			r.DayFacts.Opening = []json.RawMessage{json.RawMessage(`{"symbol":"000001","exchange":"SZ","quantity":1}`)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := simulationFixture(t)
			mutate(&r)
			v := ReviewSimulationDay(r, fixtureStart.Add(time.Minute))
			if v.SampleMatched || len(v.Blockers) == 0 {
				t.Fatal(v)
			}
		})
	}
}
