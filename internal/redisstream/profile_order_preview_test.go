package redisstream

import (
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/config"
)

func TestOrderPreviewScope(t *testing.T) {
	valid := TestOrderPlan{RefreshBatch: "balances", ActivityBatch: "book", SecurityID: "000001.SZ", Side: "B", Price: "0.01", Qty: 10}
	for _, change := range []func(*TestOrderPlan){
		func(p *TestOrderPlan) { p.RefreshBatch = "" },
		func(p *TestOrderPlan) { p.ActivityBatch = "other:book" },
		func(p *TestOrderPlan) { p.Side = "P" },
		func(p *TestOrderPlan) { p.SecurityID = "A2701.DCE" },
		func(p *TestOrderPlan) { p.SecurityID = "000001.SH.extra" },
		func(p *TestOrderPlan) { p.Price = "0.0" },
		func(p *TestOrderPlan) { p.Price = "1e20" },
		func(p *TestOrderPlan) { p.Price = "NaN" },
		func(p *TestOrderPlan) { p.Price = "1/2" },
		func(p *TestOrderPlan) { p.Qty = -10 },
	} {
		p := valid
		change(&p)
		if _, _, err := PreviewTestOrder(t.Context(), config.Config{}, "demo", p); err == nil || !strings.Contains(err.Error(), "invalid TEST order preview input") {
			t.Fatal("bad input reached ledger check", p, err)
		}
	}
}

func TestOrderPreviewUsesExactObservedValues(t *testing.T) {
	at := time.Date(2026, 12, 16, 16, 0, 1, 0, time.UTC)
	asset := EntryEnvelope{Action: ActionAccountAsset, ProducedAt: at, Payload: []byte(`{"account":{"cash_available":0.29999999999999999}}`)}
	p := TestOrderPreview{ObservationDay: "2026-12-17", Plan: TestOrderPlan{SecurityID: "000001.SZ", Price: "0.10", Qty: 3, Side: "B"}}
	if p.observe(at.Add(-2*time.Second), asset, at) || p.observe(at, asset, at.Add(-3*time.Second)) {
		t.Fatal("accepted another Shanghai day or a future reply")
	}
	if !p.observe(at, asset, at) || p.compare() != nil || p.Gross != "0.30" || p.Comparison != "gross_exceeds_cash" {
		t.Fatal("cash was rounded into a match", p)
	}
	for _, body := range []string{`{}`, `{"cash_available":null}`, `{"cash_available":3,"Cash_Available":0}`, `{"cash_available":1e90}`} {
		p.CashAvailable = ""
		asset.Payload = []byte(`{"account":` + body + `}`)
		if p.observe(at, asset, at) {
			t.Fatal("ambiguous cash accepted", body)
		}
	}
	p.Plan.Side, p.CashAvailable = "S", "0"
	pos := EntryEnvelope{Action: ActionAccountPositions, ProducedAt: at}
	const row = `{"symbol":"000001","exchange":"SZ","quantity":3,"sellable_qty":0}`
	for _, bad := range []string{row + "," + row, strings.Replace(row, "qty", "Qty", 1),
		strings.Replace(row, `,"sellable_qty":0`, "", 1), strings.Replace(row, ":0", ":null", 1),
		strings.Replace(row, ":0", ":4", 1), strings.Replace(row, ":0", ":-1", 1)} {
		q := p
		pos.Payload = []byte(`{"items":[` + bad + `]}`)
		if q.observe(at, pos, at) {
			t.Fatal("ambiguous position accepted", bad)
		}
	}
	pos.Payload = []byte(`{"items":[` + strings.Replace(row, "SZ", "SH", 1) + `]}`)
	if !p.observe(at, pos, at) || p.compare() != nil || p.Comparison != "position_not_observed" {
		t.Fatal("same symbol on another exchange was used", p)
	}
	pos.Payload = []byte(`{"items":[` + row + `]}`)
	if !p.observe(at, pos, at) || p.compare() != nil || p.Comparison != "qty_exceeds_sellable" || p.observe(at, pos, at) {
		t.Fatal("zero sellable or duplicate across pages mishandled", p)
	}
}
