package redisstream

import (
	"testing"
	"time"

	"ti-relay-trader/internal/timeutil"
)

func TestBaselineSampleArchivedAssetDay(t *testing.T) {
	at := time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC)
	a := sampleContext{Session: "original", Generation: 1, Day: "2026-12-22"}
	b := sampleContext{Session: "next", Generation: 1, Day: "2026-12-23"}
	if !replacesAssetSource(a, a, at, a.Day) || !replacesAssetSource(a, b, at, b.Day) {
		t.Fatal("cannot review archived asset on original Shanghai day")
	}
	if replacesAssetSource(a, b, at, b.Day+"0") || replacesAssetSource(a, b, at.Add(24*time.Hour), b.Day) {
		t.Fatal("wrong business day accepted")
	}
	b.Day = a.Day
	if replacesAssetSource(a, b, at, a.Day) {
		t.Fatal("same day cross-session replacement")
	}
	a.Generation = 0
	if replacesAssetSource(a, a, at, a.Day) {
		t.Fatal("missing generation accepted")
	}
}

func TestBaselineSampleRecheckPinsOriginalHead(t *testing.T) {
	today := timeutil.Now().Format(time.DateOnly)
	target := queryBoundary{replyID: "2-0", heartbeatID: "3-0", heartbeatSHA: "a"}
	for _, problem := range []string{"", "hb_not_caught_up"} {
		if got := target.recheckProblem(target, today, problem); got != problem {
			t.Fatalf("same head: %q", got)
		}
		for _, next := range []queryBoundary{
			{replyID: "2-0", heartbeatID: "4-0", heartbeatSHA: "a"},
			{replyID: "2-0", heartbeatID: "3-0", heartbeatSHA: "b"},
			{replyID: "2-1", heartbeatID: "3-0", heartbeatSHA: "a"},
		} {
			if got := target.recheckProblem(next, today, problem); got != "query_boundary_changed" {
				t.Fatalf("moving target treated as %q", got)
			}
		}
		if target.recheckProblem(target, "", problem) != "query_boundary_changed" {
			t.Fatal("recheck crossed the snapshot day")
		}
	}
	if got := target.recheckProblem(queryBoundary{}, today, "hb_head_unverified"); got != "hb_head_unverified" {
		t.Fatal("lost original verification failure", got)
	}
}

func TestBaselineSamplePageContext(t *testing.T) {
	x := TestSampleQuery{}
	if !x.observePage(EntryEnvelope{BodyText: `{"counter_session_id":"one","trade_date":"20261222","payload":{"trade_date":"2026-12-22"}}`}) {
		t.Fatal("same date in two supported formats")
	}
	x.FirstID = "1-0"
	if !x.observePage(EntryEnvelope{BodyText: `{"adapter_context":{"trade_date":"20261222","counter_session_id":"one"}}`}) {
		t.Fatal("same context on subsequent page")
	}
	for _, body := range []string{
		`{"trade_date":"20261222"}`,
		`{"counter_session_id":"two","trade_date":"20261222"}`,
		`{"counter_session_id":"one","trade_date":"20261223"}`,
		`{"counter_session_id":"one","trade_date":"20261222","connection_generation":2}`,
		`{"counter_session_id":"one","trade_date":"20261222","payload":{"counter_session_id":"two"}}`,
		`{"counter_session_id":"one","trade_date":"20261222","adapter_context":{"trade_date":"20261221"}}`,
		`{"counter_session_id":"two","counter_session_id":"one","trade_date":"20261222"}`,
	} {
		if x.observePage(EntryEnvelope{BodyText: body}) {
			t.Fatal("inconsistent page", body)
		}
	}
}

func TestBaselineSampleOnlyMatchesRetainedRange(t *testing.T) {
	for _, tc := range []struct{ command, first, last, problem string }{
		{"9-0", "10-1", "11-0", ""},
		{"8-1", "10-1", "11-0", "sample_history_unverified"},
		{"9-0", "10-0", "11-0", "sample_history_unverified"},
		{"9-0", "10-1", "12-0", "sample_history_unverified"},
	} {
		r := TestBaselineSources{CounterSessionID: "one", TradeDate: "2026-12-22", ConnectionGeneration: 3,
			History: []ProfileHistory{
				{Stream: "a:cmd.query", RetainedFrom: "9-0", Tail: "9-0", Rows: 1, Digest: "digest"},
				{Stream: "a:reply", RetainedFrom: "10-1", Tail: "11-0", Rows: 2, Digest: "digest", EarlierArchived: 3, Problem: "earlier_archive_not_in_redis"},
			},
			Sample: &TestBaselineSample{Queries: []TestSampleQuery{{CommandID: tc.command, FirstID: tc.first, LastID: tc.last, PageIndices: "contiguous", source: sampleContext{Session: "one", Day: "2026-12-22", Generation: 3}}}}}
		r.checkSample()
		if x := r.Sample.Queries[0]; x.Problem != tc.problem || x.Retained != (tc.problem == "") {
			t.Fatal(tc, x)
		}
	}
}

func TestBaselineSampleHistoricalCheckpointErrorDoesNotEraseByteComparison(t *testing.T) {
	for _, problem := range []string{"checkpoint_has_errors", "history_changed_during_review", "history_archive_mismatch"} {
		r := TestBaselineSources{
			Problems: []string{"a:reply:" + problem},
			History: []ProfileHistory{
				{Stream: "a:cmd.query", RetainedFrom: "1-0", Tail: "1-0", Rows: 1, Digest: "digest"},
				{Stream: "a:reply", RetainedFrom: "2-0", Tail: "3-0", Rows: 2, Digest: "digest", Problem: problem},
			},
			Sample: &TestBaselineSample{Queries: []TestSampleQuery{{Resource: "positions", CommandID: "1-0", FirstID: "2-0", LastID: "3-0"}}},
		}
		r.checkSample()
		x := r.Sample.Queries[0]
		if x.Retained != (problem == "checkpoint_has_errors") || len(r.Problems) != 2 || r.Problems[0] != "a:reply:"+problem || x.SessionMatch || x.DayMatch {
			t.Fatal(problem, x, r.Problems)
		}
	}
}
