package accountbaseline

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
)

func queryEventFixture(t *testing.T, resource string) ledger.CurrentBaselineSources {
	t.Helper()
	s := fixtureSources(t, 0)
	item := orderItem()
	kind := "order.event"
	if resource == "fills" {
		kind = "fill.event"
		item = map[string]any{"gateway_order_id": "gw-1", "fill_id": "0001", "trade_date": s.Scope.TradeDate,
			"symbol": "000001", "exchange": "SZ", "trade_side": "B", "business_type": "S", "qty": 100,
			"price": json.Number("10.12500"), "matched_at": fixtureStart.Format(time.RFC3339Nano)}
	}
	q := s.Queries[resource]
	q.Replies = []ledger.CurrentBaselineArchive{fixturePage(resource, 0, true, map[string]any{"items": []any{item}})}
	q.Replies[0].Receipt = linkedReply(q.Replies[0])
	s.Queries[resource] = q
	o := commandOutput(t, "event-1", "unknown-parent", kind, "", "gw-1")
	o.Archive.Stream = "relay:test:v1:huaxin:00030484:event"
	mutate(t, &o.Archive, func(w map[string]any) {
		w["routing"].(map[string]any)["gateway_id"] = s.Scope.GatewayID
		w["payload"] = item
		w["counter_session_id"], w["connection_generation"], w["trade_date"] = s.Scope.CounterSessionID, 1, s.Scope.TradeDate
		w["produced_at"] = fixtureStart.Add(3 * time.Second)
	})
	o.Archive.Receipt = linkedReply(o.Archive)
	s.TradeCommands = &ledger.CurrentBaselineCommandSources{Outputs: []ledger.CurrentBaselineCommandOutput{o}}
	s.SourceHealth = &ledger.CurrentBaselineSourceHealth{ReceiptTrackingAvailable: true}
	for _, role := range []string{"reply", "event"} {
		b := ledger.LedgerStreamBinding{Environment: "test", AccountID: s.Scope.AccountID, BrokerID: "huaxin", GatewayID: s.Scope.GatewayID,
			Role: role, SourceID: "synthetic-only", ServerRunID: strings.Repeat("a", 40)}
		key, err := b.Stream()
		if err != nil {
			t.Fatal(err)
		}
		s.SourceHealth.Receipts = append(s.SourceHealth.Receipts, ledger.CurrentBaselineReceiptObservation{Stream: key, Role: role, Found: true, BindingMatched: true, Binding: &b})
	}
	return s
}

func changeComparisonEvent(t *testing.T, s *ledger.CurrentBaselineSources, fn func(map[string]any)) {
	t.Helper()
	r := &s.TradeCommands.Outputs[0].Archive
	mutate(t, r, fn)
	r.Receipt = linkedReply(*r)
}

func changeComparisonQuery(t *testing.T, s *ledger.CurrentBaselineSources, resource string, fn func(map[string]any)) {
	t.Helper()
	q := s.Queries[resource]
	mutate(t, &q.Replies[0], fn)
	q.Replies[0].Receipt = linkedReply(q.Replies[0])
	s.Queries[resource] = q
}

func comparisonResult(t *testing.T, s ledger.CurrentBaselineSources, resource string) (ledger.CurrentBaselineCandidate, *QueryEventComparison) {
	t.Helper()
	c, err := Assemble(s, "comparison", fixtureStart)
	if err != nil {
		t.Fatal(err)
	}
	obs := outputObservations(t, c)["command-output:event-1"]
	p := obs.QueryComparison
	if p == nil || p.Resource != resource || p.QueryMessageID != "query-"+resource || p.EconomicInclusionVerified || p.QueryAbsenceVerified {
		t.Fatal("missing comparison or invented economic coverage", obs)
	}
	if p.QueryRow != nil {
		r := s.Queries[resource].Replies[0]
		if p.QueryRow.ArchiveID != r.ArchiveID || p.QueryRow.EntryID != r.EntryID || p.QueryRow.Stream != r.Stream ||
			p.QueryRow.BodySHA256 != digest(querySourceBody(r)) || p.QueryRow.ReplyMessageID != "reply-"+resource+"-0" {
			t.Fatal("query evidence not preserved", p)
		}
	}
	return c, p
}

func TestCurrentAccountBaselineQueryEventFacts(t *testing.T) {
	for _, resource := range []string{"orders", "fills"} {
		t.Run(resource, func(t *testing.T) {
			s := queryEventFixture(t, resource)
			c, p := comparisonResult(t, s, resource)
			if p.Relation != "fields_match" || p.QueryRow == nil || len(p.ConflictingFields) != 0 || len(p.StateDifferences) != 0 {
				t.Fatal(p)
			}
			// An external event can match observed query fields without acquiring
			// a parent command, becoming another resource row or closing a duty.
			if outputObservations(t, c)["command-output:event-1"].Association != "unverified" || len(c.Resources[resource]) != 1 {
				t.Fatal("external observation promoted")
			}
			before := c.Resources[resource]
			s.TradeCommands = nil
			without, err := Assemble(s, "without-event", fixtureStart)
			if err != nil || !reflect.DeepEqual(before, without.Resources[resource]) || string(c.Cash) != string(without.Cash) {
				t.Fatal("comparison changed quantities or cash", err)
			}
		})
	}
}

func TestCurrentAccountBaselineQueryEventDifferences(t *testing.T) {
	for _, tc := range []struct {
		resource, field, relation string
		value                     any
	}{
		{"fills", "price", "fields_conflict", json.Number("10.1250000000000001")},
		{"fills", "price", "fields_match", json.Number("1.0125e1")},
		{"fills", "qty", "fields_conflict", 101},
		{"fills", "symbol", "fields_conflict", "000002"},
		{"fills", "business_type", "fields_conflict", "T"},
		{"fills", "matched_at", "fields_match", "2026-11-19T09:00:00+08:00"},
		{"fills", "matched_at", "fields_conflict", "2026-11-19T01:00:01Z"},
		{"fills", "fill_id", "not_observed", "1"},
		{"orders", "limit_price", "fields_conflict", json.Number("10.0000000000000001")},
		{"orders", "order_qty", "fields_conflict", 101},
		{"orders", "cum_filled_qty", "state_differs", 1},
	} {
		t.Run(tc.resource+"/"+tc.field+"/"+tc.relation, func(t *testing.T) {
			s := queryEventFixture(t, tc.resource)
			changeComparisonEvent(t, &s, func(w map[string]any) { w["payload"].(map[string]any)[tc.field] = tc.value })
			_, p := comparisonResult(t, s, tc.resource)
			if p.Relation != tc.relation {
				t.Fatal(p)
			}
			if tc.relation == "fields_conflict" && !reflect.DeepEqual(p.ConflictingFields, []string{tc.field}) {
				t.Fatal(p)
			}
			if tc.relation == "state_differs" && !reflect.DeepEqual(p.StateDifferences, []string{tc.field}) {
				t.Fatal(p)
			}
		})
	}
	// No event/query ID or publication ordering establishes state precedence.
	for _, id := range []string{"1-0", "999999-0"} {
		s := queryEventFixture(t, "orders")
		s.TradeCommands.Outputs[0].Archive.EntryID = id
		changeComparisonEvent(t, &s, func(w map[string]any) {
			p := w["payload"].(map[string]any)
			p["status"], p["gateway_status"], p["is_terminal"], p["leaves_qty"] = "working", "working", false, 100
		})
		_, p := comparisonResult(t, s, "orders")
		if p.Relation != "state_differs" || p.Reason != "state_ordering_unverified" {
			t.Fatal(p)
		}
	}
}

func TestCurrentAccountBaselineQueryEventUnknownAndAbsence(t *testing.T) {
	for _, field := range []string{"fee", "matched_at", "business_type"} {
		s := queryEventFixture(t, "fills")
		changeComparisonEvent(t, &s, func(w map[string]any) { delete(w["payload"].(map[string]any), field) })
		_, p := comparisonResult(t, s, "fills")
		if p.Relation != "fields_match" || !strings.Contains(strings.Join(p.UnknownFields, ","), field) {
			t.Fatal(p)
		}
	}
	for _, resource := range []string{"orders", "fills"} {
		s := queryEventFixture(t, resource)
		changeComparisonQuery(t, &s, resource, func(w map[string]any) { w["payload"].(map[string]any)["items"] = []any{} })
		_, p := comparisonResult(t, s, resource)
		if p.Relation != "not_observed" || p.QueryRow != nil || p.Reason != "query_absence_unverified" {
			t.Fatal(p)
		}
		if resource == "orders" {
			s.UnresolvedOrders = []ledger.CurrentBaselineRecord{localOrder("local", s.Scope.TradeDate, "gw-1")}
			_, p = comparisonResult(t, s, resource)
			if p.Relation != "not_observed" {
				t.Fatal("local row substituted for query", p)
			}
		}
	}
	s := queryEventFixture(t, "orders")
	changeComparisonEvent(t, &s, func(w map[string]any) { w["action"] = "order.cancel" })
	_, p := comparisonResult(t, s, "orders")
	if p.Relation != "fields_match" {
		t.Fatal("cancelled order state excluded", p)
	}
	changeComparisonEvent(t, &s, func(w map[string]any) { delete(w["payload"].(map[string]any), "is_terminal") })
	_, p = comparisonResult(t, s, "orders")
	if p.Relation != "unverified" {
		t.Fatal("terminal state inferred", p)
	}
}

func TestCurrentAccountBaselineQueryEventUntrusted(t *testing.T) {
	for _, fault := range []string{"query_failed", "query_unreceipted", "query_context", "query_future", "event_unreceipted", "event_hash", "event_failed", "event_context", "generation", "day", "account", "native_account", "indexed_account", "route", "future", "missing_qty", "missing_identity", "gateway_mirror", "source", "server", "db", "protection", "binding", "wrong_role", "message_conflict"} {
		t.Run(fault, func(t *testing.T) {
			s := queryEventFixture(t, "fills")
			switch fault {
			case "query_failed":
				changeComparisonQuery(t, &s, "fills", func(w map[string]any) { w["status"] = "failed" })
			case "query_unreceipted":
				s.Queries["fills"].Replies[0].Receipt = nil
			case "query_context":
				changeComparisonQuery(t, &s, "fills", func(w map[string]any) { delete(w, "adapter_context") })
			case "query_future":
				changeComparisonQuery(t, &s, "fills", func(w map[string]any) { w["produced_at"] = s.ReadAt.Add(time.Second) })
			case "event_unreceipted":
				s.TradeCommands.Outputs[0].Archive.Receipt = nil
			case "event_hash":
				s.TradeCommands.Outputs[0].Archive.Receipt.OriginalSHA256 = "bad"
			case "event_failed":
				s.TradeCommands.Outputs[0].Archive.Receipt.Status = "not_applied"
			case "event_context":
				changeComparisonEvent(t, &s, func(w map[string]any) { delete(w, "counter_session_id") })
			case "generation":
				changeComparisonEvent(t, &s, func(w map[string]any) { w["connection_generation"] = 2 })
			case "day":
				changeComparisonEvent(t, &s, func(w map[string]any) { w["payload"].(map[string]any)["trade_date"] = "20261118" })
			case "account":
				changeComparisonEvent(t, &s, func(w map[string]any) { w["routing"].(map[string]any)["account_id"] = "foreign" })
			case "native_account":
				changeComparisonEvent(t, &s, func(w map[string]any) { w["payload"].(map[string]any)["account_id"] = "native-unmapped" })
			case "indexed_account":
				wrong := "foreign"
				s.TradeCommands.Outputs[0].IndexedAccountID = &wrong
			case "route":
				changeComparisonEvent(t, &s, func(w map[string]any) { w["routing"].(map[string]any)["gateway_id"] = "old" })
				s.TradeCommands.Outputs[0].Archive.Stream = "relay:test:v1:huaxin:old:event"
			case "future":
				changeComparisonEvent(t, &s, func(w map[string]any) { w["produced_at"] = s.ReadAt.Add(time.Second) })
			case "missing_qty":
				changeComparisonEvent(t, &s, func(w map[string]any) { delete(w["payload"].(map[string]any), "qty") })
			case "missing_identity":
				changeComparisonEvent(t, &s, func(w map[string]any) { delete(w["payload"].(map[string]any), "fill_id") })
			case "gateway_mirror":
				changeComparisonEvent(t, &s, func(w map[string]any) { w["gateway_order_id"] = "other" })
			case "source":
				s.SourceHealth.Receipts[1].Binding.SourceID = "different"
			case "server":
				s.SourceHealth.Receipts[1].Binding.ServerRunID = strings.Repeat("b", 40)
			case "db":
				s.SourceHealth.Receipts[1].Binding.RedisDB = 1
			case "protection":
				s.SourceHealth.ReceiptTrackingAvailable = false
			case "binding":
				s.SourceHealth.Receipts[1].BindingMatched = false
			case "wrong_role":
				s.TradeCommands.Outputs[0].Archive.Role = "reply"
			case "message_conflict":
				o := s.TradeCommands.Outputs[0]
				o.Archive.ArchiveID = "conflicting-event"
				mutate(t, &o.Archive, func(w map[string]any) { w["payload"].(map[string]any)["qty"] = 101 })
				o.Archive.Receipt = linkedReply(o.Archive)
				s.TradeCommands.Outputs = append(s.TradeCommands.Outputs, o)
			}
			_, p := comparisonResult(t, s, "fills")
			if p.Relation != "unverified" {
				t.Fatal(fault, p)
			}
		})
	}
}

func TestCurrentAccountBaselineQueryEventDuplicateNotAdditive(t *testing.T) {
	s := queryEventFixture(t, "fills")
	o := s.TradeCommands.Outputs[0]
	o.Archive.ArchiveID, o.Archive.EntryID = "repeat", "201-0"
	s.TradeCommands.Outputs = append(s.TradeCommands.Outputs, o)
	c, _ := comparisonResult(t, s, "fills")
	for _, obs := range outputObservations(t, c) {
		if obs.QueryComparison.Relation != "fields_match" {
			t.Fatal(obs)
		}
	}
	if len(c.Resources["fills"]) != 1 || len(c.Resources["commands"]) != 2 {
		t.Fatal("repeated fill changed quantities")
	}
}

func TestCurrentAccountBaselineQueryEventMultiPage(t *testing.T) {
	s := queryEventFixture(t, "fills")
	prototype := s.TradeCommands.Outputs[0]
	s.TradeCommands.Outputs = nil
	q := s.Queries["fills"]
	q.Replies = nil
	for start := 0; start < 501; start += 500 {
		items := []map[string]json.RawMessage{}
		for i := start; i < 501 && i < start+500; i++ {
			o := prototype
			o.Archive.ArchiveID, o.Archive.EntryID = fmt.Sprint(i), fmt.Sprintf("%d-0", i+100)
			mutate(t, &o.Archive, func(w map[string]any) {
				w["message_id"] = fmt.Sprintf("event-%d", i)
				w["payload"].(map[string]any)["fill_id"] = fmt.Sprintf("%06d", i)
			})
			o.Archive.Receipt = linkedReply(o.Archive)
			s.TradeCommands.Outputs = append(s.TradeCommands.Outputs, o)
			w, err := decode(o.Archive)
			if err != nil {
				t.Fatal(err)
			}
			items = append(items, w.Payload)
		}
		r := fixturePage("fills", len(q.Replies), start+500 >= 501, map[string]any{"items": items})
		r.Receipt = linkedReply(r)
		q.Replies = append(q.Replies, r)
	}
	s.Queries["fills"] = q
	c, err := Assemble(s, "multiple-pages", fixtureStart)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Resources["fills"]) != 501 || len(c.Resources["commands"]) != 501 {
		t.Fatal("lost or double counted rows")
	}
	for _, o := range outputObservations(t, c) {
		p := o.QueryComparison
		if p == nil || p.Relation != "fields_match" || p.QueryRow == nil {
			t.Fatal(p)
		}
		want := q.Replies[0]
		if o.Evidence.EntryID == "600-0" {
			want = q.Replies[1]
		}
		if p.QueryRow.ArchiveID != want.ArchiveID || p.QueryRow.BodySHA256 != digest(querySourceBody(want)) {
			t.Fatal("wrong page linked", p)
		}
	}
}
