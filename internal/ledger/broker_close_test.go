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
		var obs brokerObservation
		return obs.collect(raw, "broker_close", "2026-10-09", start, start.Add(time.Minute))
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
	if read(start.Add(-time.Second), asset) || read(start.Add(2*time.Minute), positions) || captureBusinessTime("broker_close", "2026-10-10", start) {
		t.Fatal("accepted evidence outside collection window")
	}
}

func TestOpeningEvidenceCutoff(t *testing.T) {
	cutoff := time.Date(2026, 10, 12, 9, 15, 0, 0, timeutil.Location())
	const day = "2026-10-12"
	for _, tc := range []struct {
		produced, received time.Time
		valid              bool
	}{
		{cutoff.Add(-time.Second), cutoff.Add(-time.Microsecond), true},
		{cutoff, cutoff.Add(-time.Millisecond), false},
		{cutoff.Add(-time.Second), cutoff, false},
		{cutoff.AddDate(0, 0, -1), cutoff.Add(-time.Millisecond), false},
		{cutoff.Add(-time.Second), cutoff.AddDate(0, 0, 1), false},
	} {
		var obs brokerObservation
		raw := baselineRawReply{ReceivedAt: tc.received.UTC(), Body: []byte(`{"produced_at":"` + tc.produced.UTC().Format(time.RFC3339Nano) + `","chunk":{"is_last":true},"payload":{"items":[]}}`)}
		if obs.collect(raw, "open", day, cutoff.Add(-time.Minute), cutoff.Add(time.Minute)) != tc.valid {
			t.Fatal("opening boundary", tc)
		}
	}
}

func TestOpeningCaptureExplicitTradeDate(t *testing.T) {
	at := time.Date(2026, 10, 12, 9, 1, 0, 0, timeutil.Location())
	const doc = `{"trade_date":"20261012","produced_at":"2026-10-12T09:01:00+08:00","chunk":{"is_last":true},"payload":{"items":[{"quantity":5,"sellable_qty":3,"trade_date":"2026-10-12"}]}}`
	for _, body := range []string{doc, strings.Replace(doc, "20261012", "20261009", 1), strings.Replace(doc, `"trade_date":"2026-10-12"`, `"trade_date":"2026-10-09"`, 1)} {
		var obs brokerObservation
		raw := baselineRawReply{ReceivedAt: at, Body: []byte(body)}
		if obs.collect(raw, "open", "2026-10-12", at, at) != (body == doc) {
			t.Fatal("inconsistent date accepted or valid date refused", body)
		}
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
