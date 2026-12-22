package accountbaseline

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
)

func TestCurrentAccountBaselineHuaxinCandidate(t *testing.T) {
	original, err := os.ReadFile("../../testdata/fixtures/huaxin_query_source_20261222.jsonl")
	if err != nil || digest(original) != "ce2bb35806cb057c54d42dc84568fb67858d7bd202107106629699ef46ce1363" {
		t.Fatal("wrong OC fixture", err)
	}
	lines := strings.Split(strings.TrimSpace(string(original)), "\n")
	start := time.Date(2026, 12, 22, 1, 31, 0, 0, time.UTC)
	const prefix = "relay:test:v1:huaxin:00000000:"
	var gen int64 = 1
	src := ledger.CurrentBaselineSources{ReadAt: start.Add(time.Minute), Scope: ledger.CurrentBaselineScope{
		Environment: "test", BrokerID: "huaxin", AccountID: "00000000", GatewayID: "00000000",
		CounterSessionID: "hxproc-00000000000000ab", ConnectionGeneration: &gen, TradeDate: "20261222",
	}}
	build := func(command int, pages ...int) ledger.CurrentBaselineQuerySources {
		id := map[int]string{2: "example-positions-a", 8: "example-positions-b"}[command]
		q := ledger.CurrentBaselineQuerySources{MessageID: id, Commands: []ledger.CurrentBaselineArchive{{
			ArchiveID: "cmd", Stream: prefix + "cmd.query", EntryID: "1-0", Direction: "in", Role: "cmd.query", Body: lines[command-1], ReceivedAt: start.Add(11 * time.Second),
		}}}
		for i, page := range pages {
			q.Replies = append(q.Replies, ledger.CurrentBaselineArchive{ArchiveID: fmt.Sprint(i), Stream: prefix + "reply", EntryID: fmt.Sprintf("%d-0", i+2),
				Direction: "out", Role: "reply", Body: lines[page-1], ReceivedAt: start.Add(time.Duration(12+i) * time.Second)})
		}
		return q
	}
	for _, tc := range []struct {
		name   string
		gen    int64
		q      ledger.CurrentBaselineQuerySources
		change func(map[string]any)
		want   int
	}{
		{"original", 1, build(2, 3, 4, 5), nil, 2},
		{"retransmitted", 1, build(2, 3, 3, 4, 5, 3, 4, 5), nil, 2},
		{"new_empty", 2, build(8, 9), nil, 0},
		{"old_after_relogin", 2, build(2, 3, 4, 5), nil, -1},
		{"missing_middle", 1, build(2, 3, 5), nil, -1},
		{"mixed_indices", 1, build(2, 3, 4, 5), func(m map[string]any) { delete(m["chunk"].(map[string]any), "index") }, -1},
		{"changed_generation", 1, build(2, 3, 4, 5), func(m map[string]any) { m["connection_generation"] = 2 }, -1},
		{"null_mirror", 1, build(2, 3, 4, 5), func(m map[string]any) { m["payload"].(map[string]any)["connection_generation"] = nil }, -1},
		{"wrong_day", 1, build(2, 3, 4, 5), func(m map[string]any) { m["trade_date"] = "20261221" }, -1},
		{"other_body", 1, build(2, 3, 3, 4, 5), func(m map[string]any) { m["timestamp"] = "changed" }, -1},
		{"other_id", 1, build(2, 3, 3, 4, 5), func(m map[string]any) { m["message_id"] = "other" }, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gen = tc.gen
			if tc.change != nil {
				mutate(t, &tc.q.Replies[1], tc.change)
			}
			p, rows, _ := review(src, start, "positions", tc.q)
			if len(p.Pages) != len(tc.q.Replies) || p.ArchiveComplete {
				t.Fatal("physical evidence", p)
			}
			if tc.want < 0 {
				if p.TerminalSequenceValid || p.ProjectionValid || len(rows) != 0 {
					t.Fatal("conflict projected", p.Flags)
				}
			} else if !p.TerminalSequenceValid || !p.ContextMatched || p.PageIndices != "contiguous" || !p.ProjectionValid || p.ObservedRows == nil ||
				*p.ObservedRows != tc.want || len(rows) != tc.want || !hasFlag(p, "sampling_boundary_unverified") {
				t.Fatal("unexpected projection", p.Flags, p.ProjectionError, len(rows))
			}
		})
	}
}
