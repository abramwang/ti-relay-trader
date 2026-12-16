package redisstream

import (
	"testing"
	"time"
)

func TestCheckpointObservationRequiresProgressAndCleanEvidence(t *testing.T) {
	// 00:05 in Shanghai. A UTC date comparison would misclassify yesterday.
	now := time.Date(2026, 12, 16, 16, 5, 0, 0, time.UTC)
	consumed := now.Add(-time.Minute)
	sample := func() StreamRuntimeStatus {
		return StreamRuntimeStatus{
			Role: SuffixEvent, Exists: true, Length: 20, LastConsumedAt: &consumed,
			Status: "error", LatestStreamID: "1797436200000-10", CheckpointID: "1797436200000-10",
			LastError: "original error",
			ActiveError: map[string]any{
				"stream_id": "1797436200000-9", "code": "CHECKPOINT_ERROR", "message": "original error",
				"observed_at": now.Add(-10 * time.Minute).Format(time.RFC3339Nano),
			},
			CheckpointMeta: map[string]any{
				"last_error_stream_id": "1797436200000-9", "last_batch_parse_errors": 0,
				"last_batch_ledger_errors": float64(0), "last_batch_dead_letters": int64(0), "last_batch_data_quality": 0,
			},
		}
	}
	for name, change := range map[string]func(*StreamRuntimeStatus){
		"same cursor": func(s *StreamRuntimeStatus) { s.CheckpointID = "1797436200000-9"; s.LatestStreamID = s.CheckpointID },
		"reversed":    func(s *StreamRuntimeStatus) { s.CheckpointID = "1797436200000-8"; s.LatestStreamID = s.CheckpointID },
		"overflow": func(s *StreamRuntimeStatus) {
			s.CheckpointID = "18446744073709551616-0"
			s.LatestStreamID = s.CheckpointID
		},
		"missing stream":       func(s *StreamRuntimeStatus) { s.Exists = false },
		"empty stream":         func(s *StreamRuntimeStatus) { s.Length = 0 },
		"probe failure":        func(s *StreamRuntimeStatus) { s.Lag = -1 },
		"backlog":              func(s *StreamRuntimeStatus) { s.Lag = 1 },
		"different head":       func(s *StreamRuntimeStatus) { s.LatestStreamID = "1797436200001-0" },
		"identity mismatch":    func(s *StreamRuntimeStatus) { s.CheckpointMeta["last_error_stream_id"] = "123-0" },
		"multiple":             func(s *StreamRuntimeStatus) { s.ActiveError["code"] = "MULTIPLE_CHECKPOINT_ERRORS" },
		"missing observation":  func(s *StreamRuntimeStatus) { delete(s.ActiveError, "observed_at") },
		"future observation":   func(s *StreamRuntimeStatus) { s.ActiveError["observed_at"] = now.Add(time.Hour) },
		"no later consumption": func(s *StreamRuntimeStatus) { s.LastConsumedAt = nil },
		"partial metadata":     func(s *StreamRuntimeStatus) { delete(s.CheckpointMeta, "last_batch_ledger_errors") },
		"parse failure":        func(s *StreamRuntimeStatus) { s.CheckpointMeta["last_batch_parse_errors"] = 1 },
		"new dead letter":      func(s *StreamRuntimeStatus) { s.CheckpointMeta["last_batch_dead_letters"] = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			s := sample()
			change(&s)
			if got := s.checkpointErrorState(now); got != "unverified" {
				t.Fatalf("unexpected classification: %s", got)
			}
		})
	}
	today, missing, recovered := sample(), sample(), sample()
	today.ActiveError["observed_at"] = now.Add(-5 * time.Minute)
	missing.Exists = false
	recovered.ActiveError = nil
	recovered.Status = "ok"
	snapshot := RuntimeSnapshot{GeneratedAt: now, Summary: RuntimeSummary{StreamsAttention: 3},
		Streams: []StreamRuntimeStatus{sample(), today, missing, recovered}}
	snapshot.describeCheckpointErrors()
	snapshot.describeCheckpointErrors()
	if got := snapshot.Summary.CheckpointErrors; got != (CheckpointErrorSummary{HistoricalPending: 1, ObservedToday: 1, Unverified: 1}) {
		t.Fatalf("diagnostic counts: %+v", got)
	}
	s := snapshot.Streams[0]
	if snapshot.Summary.StreamsAttention != 3 || s.Status != "error" || s.ActiveError["message"] != "original error" ||
		s.CheckpointErrorState != "historical_pending" || snapshot.Streams[3].CheckpointErrorState != "" {
		t.Fatalf("diagnostics changed operational status: %+v", snapshot)
	}
}
