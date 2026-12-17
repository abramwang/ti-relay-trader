package ledger

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCoverageIdentityAndClockBoundaries(t *testing.T) {
	const day = "2026-12-16"
	at, _ := time.Parse(time.RFC3339, day+"T15:01:01+08:00")
	next := at.Add(time.Second)
	rows := []coverageFill{
		{"one", "order1", at}, {"one", "order2", next}, {"two", "order2", next},
		{"relay-summary:order3", "order3", next}, {"unknown", "order4", time.Time{}},
		{"another-day", "order4", at.Add(24 * time.Hour)}, {"", "order5", next},
	}
	fills := &capturedRows{at: next, fills: map[coverageKey]time.Time{
		{"order1", "one"}: at, {"order2", "one"}: next, {"order3", "two"}: next,
		{"order4", "unknown"}: {}, {"order4", "another-day"}: {},
	}}
	fees := &capturedRows{at: next, fees: map[string]time.Time{"order1": at, "order2": at}}
	c := summarizeCoverage(day, "batch", at, fills, fees, rows)
	if c.UnverifiedRows != 4 || c.FillCount != 3 || c.FilledOrderCount != 2 || c.Cash.LaterFills != 2 ||
		c.Cash.LaterOrders != 1 || c.LastMatchedAt != baselineTime(next) {
		t.Fatalf("unexpected coverage: %+v", c)
	}
	if c.FillReply.LaterFills != 0 || c.FillReply.LedgerOnly != 1 || c.FillReply.ReplyOnly != 1 {
		t.Fatal(c.FillReply)
	}
	if c.Fees.LaterFills != 0 || c.Fees.OrdersWithoutCompleteFee != 1 {
		t.Fatal(c.Fees)
	}
	want := CloseOrderGap{CheckCode: "4c13835ca9e2", LastMatchedAt: baselineTime(next), AfterCash: 2, FeeGap: "before_last_fill"}
	if c.TimingOrFeeOrders != 1 || len(c.OrderSamples) != 1 || c.OrderSamples[0] != want {
		t.Fatalf("one order crossing two checks: %+v", c.OrderSamples)
	}
	withoutPages := summarizeCoverage(day, "batch", at, nil, nil, rows)
	want.FeeGap = ""
	if len(withoutPages.OrderSamples) != 1 || withoutPages.OrderSamples[0] != want {
		t.Fatalf("missing pages cannot prove fee or reply gaps: %+v", withoutPages.OrderSamples)
	}
	if c := summarizeCoverage(day, "batch", at, nil, nil, nil); c.FillReply != nil || c.Fees != nil || c.LastMatchedAt != "" {
		t.Fatal(c)
	}
}

func TestCoverageOrderSamplesAreBoundedAndStable(t *testing.T) {
	const day = "2026-12-16"
	at, _ := time.Parse(time.RFC3339, day+"T15:01:01+08:00")
	rows := []coverageFill{{"only-fee", "private-fee", at}, {"bad-clock", "private-unknown", time.Time{}}}
	fees := &capturedRows{at: at}
	one := summarizeCoverage(day, "run", at, nil, fees, rows)
	if one.TimingOrFeeOrders != 1 || len(one.OrderSamples) != 1 || one.OrderSamples[0].FeeGap != "no_complete_fee" ||
		one.OrderSamples[0].AfterCash != 0 || one.UnverifiedRows != 1 {
		t.Fatalf("fee only: %+v", one)
	}
	for i := 0; i < 12; i++ {
		rows = append(rows, coverageFill{"fill", fmt.Sprintf("private-%02d", i), at.Add(time.Second)})
	}
	rows = append(rows, coverageFill{"latest", "private-11", at.Add(2 * time.Second)})
	first := summarizeCoverage(day, "run", at, nil, fees, rows)
	slices.Reverse(rows)
	second := summarizeCoverage(day, "run", at, nil, fees, rows)
	if !reflect.DeepEqual(first, second) || first.TimingOrFeeOrders != 13 || len(first.OrderSamples) != 10 ||
		first.OrderSamples[0].CheckCode != baselineHash([]byte("private-11"))[:12] || first.OrderSamples[0].AfterFees != 2 ||
		first.OrderSamples[1].CheckCode != baselineHash([]byte("private-00"))[:12] || first.Fees.OrdersWithoutCompleteFee != 13 {
		t.Fatalf("unexpected sample order or totals: %+v", first)
	}
	raw, err := json.Marshal(first)
	if err != nil || strings.Contains(string(raw), "private-") {
		t.Fatalf("raw order identity exposed: %v", err)
	}
}

func TestCoverageRepliesAreBoundToOneCompleteQuery(t *testing.T) {
	const day = "2026-12-16"
	at, _ := time.Parse(time.RFC3339, day+"T15:01:01+08:00")
	src := publishedCapture{DayOrderCapture: DayOrderCapture{StartedAt: at, CapturedAt: at.Add(time.Minute), NativeAccountID: "native"}}
	route := BrokerCloseRoute{AccountID: "acct", GatewayID: "gw", BrokerID: "huaxin"}
	page := func(id, order string, last bool, mutate func(map[string]any)) []byte {
		status := "partial"
		if last {
			status = "completed"
		}
		p := map[string]any{
			"protocol": "relay.stream.v1", "message_type": "reply", "message_id": id, "origin_message_id": "query", "request_id": "request",
			"action": "fill.list.query", "result_type": "fill_page", "status": status, "trade_date": "20261216", "produced_at": at,
			"routing": map[string]string{"env": "prod", "account_id": "acct", "broker_id": "huaxin", "gateway_id": "gw"},
			"chunk":   map[string]bool{"is_last": last},
			"payload": map[string]any{"items": []any{map[string]any{"account_id": "native", "gateway_order_id": order, "fill_id": "same", "matched_at": at}}},
		}
		if mutate != nil {
			mutate(p)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	decode := func(bodies ...[]byte) *capturedRows {
		return src.decodeCoveragePages(route, day, "fill.list.query", "fill_page", DayOrderPages{MessageID: "query", RequestID: "request", Bodies: bodies})
	}
	first := page("r1", "one", false, nil)
	last := page("r2", "two", true, nil)
	if got := decode(first, last); got == nil || len(got.fills) != 2 {
		t.Fatal("same fill ID on separate orders must survive")
	}
	for name, pages := range map[string][][]byte{
		"missing end": {first}, "early end": {last, last},
		"duplicate message": {first, page("r1", "two", true, nil)},
		"duplicate fill":    {first, page("r2", "one", true, nil)},
		"wrong day":         {page("r2", "two", true, func(p map[string]any) { p["trade_date"] = "20261215" })},
		"wrong account":     {page("r2", "two", true, func(p map[string]any) { p["routing"].(map[string]string)["account_id"] = "other" })},
		"other command":     {page("r2", "two", true, func(p map[string]any) { p["origin_message_id"] = "other" })},
		"bad timestamp":     {page("r2", "two", true, func(p map[string]any) { p["produced_at"] = at.Add(time.Hour) })},
		"failure":           {page("r2", "two", true, func(p map[string]any) { p["status"] = "failed" })},
	} {
		if decode(pages...) != nil {
			t.Errorf("%s: unexpected observation", name)
		}
	}
}
