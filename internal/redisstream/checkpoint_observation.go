package redisstream

import (
	"encoding/json"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
)

// Counts active checkpoints, not orders or occurrences. These are diagnostics,
// never a reason to clear a checkpoint or relax the runtime status.
type CheckpointErrorSummary struct {
	HistoricalPending int `json:"historical_pending"`
	ObservedToday     int `json:"observed_today"`
	Unverified        int `json:"unverified"`
	PausedLogin       int `json:"paused_login"`
}

func (snapshot *RuntimeSnapshot) describeCheckpointErrors() {
	var counts CheckpointErrorSummary
	for i := range snapshot.Streams {
		s := &snapshot.Streams[i]
		if s.ActiveError == nil {
			s.CheckpointErrorState = ""
			continue
		}
		s.CheckpointErrorState = s.checkpointErrorState(snapshot.GeneratedAt)
		switch s.CheckpointErrorState {
		case "historical_pending":
			counts.HistoricalPending++
		case "observed_today":
			counts.ObservedToday++
		case "paused_login":
			counts.PausedLogin++
		default:
			counts.Unverified++
		}
	}
	snapshot.Summary.CheckpointErrors = counts
}

func (s StreamRuntimeStatus) checkpointErrorState(now time.Time) string {
	// The monitoring window may have replaced the status with off_hours.
	if s.CheckpointErrorState == "paused_login" && s.readOnlyLoginFailure() && s.Lag == 0 {
		return "paused_login"
	}
	code, _ := s.ActiveError["code"].(string)
	id, observed, ok := s.checkpointObservation(now)
	if !ok || code == "" || code == "MULTIPLE_CHECKPOINT_ERRORS" {
		return "unverified"
	}
	local := now.In(timeutil.Location())
	if !observed.Before(time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, local.Location())) {
		return "observed_today"
	}

	// Only a single, older error with a subsequent clean batch at the current
	// stream head qualifies. Zero lag alone also occurs on missing streams.
	if code != "CHECKPOINT_ERROR" || !s.Exists || s.Length < 1 || s.Lag != 0 || s.LagCapped ||
		s.CheckpointID != s.LatestStreamID || s.LastConsumedAt == nil ||
		!s.LastConsumedAt.After(observed) || s.LastConsumedAt.After(now) {
		return "unverified"
	}
	if cmp, err := ledger.CompareCurrentBaselineStreamIDs(id, s.CheckpointID); err != nil || cmp >= 0 {
		return "unverified"
	}
	for _, key := range []string{"last_batch_parse_errors", "last_batch_ledger_errors", "last_batch_dead_letters", "last_batch_data_quality"} {
		switch s.CheckpointMeta[key] {
		case 0, int64(0), float64(0), json.Number("0"):
		default:
			return "unverified"
		}
	}
	return "historical_pending"
}

// The checkpoint stores the first error in a batch, not all failed entries.
func (s StreamRuntimeStatus) checkpointObservation(now time.Time) (string, time.Time, bool) {
	id, _ := s.ActiveError["stream_id"].(string)
	observed, _ := s.ActiveError["observed_at"].(time.Time)
	if value, ok := s.ActiveError["observed_at"].(string); ok {
		observed, _ = time.Parse(time.RFC3339Nano, value)
	}
	ok := id != "0-0" && validCheckpointStreamID(id) && s.CheckpointMeta["last_error_stream_id"] == id &&
		s.LastError != "" && s.ActiveError["message"] == s.LastError && !observed.IsZero() && !observed.After(now)
	return id, observed, ok
}
