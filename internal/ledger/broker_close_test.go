package ledger

import (
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/timeutil"
)

func TestBrokerCloseRequiresExplicitWireValues(t *testing.T) {
	start := time.Date(2026, 10, 9, 15, 0, 0, 0, timeutil.Location())
	read := func(at time.Time, payload string) bool {
		raw := baselineRawReply{ReceivedAt: at, Body: []byte(`{"produced_at":"` + baselineTime(at) + `","chunk":{"is_last":true},"payload":` + payload + `}`)}
		var obs brokerCloseObservation
		return obs.collect(raw, "2026-10-09", start, start.Add(time.Minute))
	}
	const asset = `{"account":{"cash_total":2,"cash_available":0,"net_asset":3,"market_value":0}}`
	const positions = `{"items":[{"quantity":4,"sellable_qty":0}]}`
	for _, doc := range []string{asset, positions, `{"items":[]}`} {
		if !read(start, doc) {
			t.Fatal("explicit zero or full empty refused", doc)
		}
	}
	for _, doc := range []string{
		strings.Replace(asset, `"cash_available":0,`, "", 1),
		strings.Replace(asset, `"market_value":0`, `"market_value":null`, 1),
		strings.Replace(positions, `"quantity":4,`, "", 1),
		strings.Replace(positions, `"sellable_qty":0`, `"sellable_qty":null`, 1),
		strings.Replace(positions, `"sellable_qty":0`, `"sellable_qty":5`, 1),
		`{"items":null}`, `{"items":[],"items":[]}`, `{}`,
	} {
		if read(start, doc) {
			t.Fatal("ambiguous or contradictory value accepted", doc)
		}
	}
	if read(start.Add(-time.Second), asset) || read(start.Add(2*time.Minute), positions) || closeBusinessTime("2026-10-10", start) {
		t.Fatal("accepted evidence outside collection window")
	}
}

func TestBrokerCloseCannotSupplyLegacyPublication(t *testing.T) {
	f := newBaselineFixture(t, 1)
	f.broker.Raw.JobScope = "scoped-job"
	p, err := f.assemble()
	if err != nil || p.Baseline.MissingSecurityMeansZero || p.Baseline.Proof["broker_snapshot_published"] ||
		p.Baseline.Completeness == "complete" || !strings.Contains(strings.Join(p.Baseline.QualityFlags, ","), "snapshot_job_scope_mismatch") {
		t.Fatal("legacy report used grouped data", p.Baseline, err)
	}
}
