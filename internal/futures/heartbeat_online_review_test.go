package futures

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Review a private capture without connecting to Redis, changing receiver
// ownership or treating OC's readiness as Relay trading authorization.
func TestOCPrivateOnlineHeartbeatReview(t *testing.T) {
	dir := os.Getenv("RELAY_OC_ONLINE_HEARTBEAT_DIR")
	if dir == "" {
		t.Skip("set RELAY_OC_ONLINE_HEARTBEAT_DIR to the r31 online capture")
	}
	read := func(name string) []byte {
		t.Helper()
		if name != filepath.Base(name) {
			t.Fatal("unsafe packet filename")
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	manifest := strings.Split(strings.TrimSpace(string(read("SHA256SUMS"))), "\n")
	if len(manifest) != 5 {
		t.Fatal("unexpected packet inventory")
	}
	seen := map[string]bool{}
	for _, line := range manifest {
		fields := strings.Fields(line)
		if len(fields) != 2 || seen[fields[1]] || commandDigest(read(fields[1])) != fields[0] {
			t.Fatal("duplicate entry or checksum mismatch")
		}
		seen[fields[1]] = true
	}
	var summary struct {
		Route       QueryRoute `json:"route"`
		Session     string     `json:"session"`
		Day         string     `json:"trade_date"`
		Generation  int64      `json:"connection_generation"`
		Count       int        `json:"heartbeat_count"`
		QueryReady  int        `json:"broker_and_query_ready_count"`
		AllReady    int        `json:"all_accepting_heartbeat_count"`
		ReadyGapMS  float64    `json:"max_ready_generation_gap_ms"`
		LatestEntry string     `json:"latest_entry_id"`
		Commands    bool       `json:"commands_issued"`
		FullDay     bool       `json:"full_day_acceptance"`
		RemoteRead  bool       `json:"remote_binary_independently_read"`
		PGVerified  bool       `json:"receiver_binding_or_pg_independently_verified"`
	}
	if err := json.Unmarshal(read("summary.json"), &summary); err != nil {
		t.Fatal("summary decode", err)
	}
	if summary.Route.Env != "test" ||
		summary.Count != 54 || summary.Commands || summary.FullDay || summary.RemoteRead || summary.PGVerified {
		t.Fatal("unexpected scope or overstated verification")
	}
	var records []struct {
		Body    string
		Bytes   int    `json:"body_bytes"`
		SHA256  string `json:"body_sha256"`
		EntryID string `json:"entry_id"`
	}
	if json.Unmarshal(read("heartbeats.json"), &records) != nil || len(records) != summary.Count {
		t.Fatal("heartbeat count mismatch")
	}
	queryReady, allReady := 0, 0
	var previous, previousReady time.Time
	var maxReadyGap time.Duration
	var latest Heartbeat
	entries := map[string]bool{}
	for _, record := range records {
		raw := []byte(record.Body)
		if entries[record.EntryID] || record.Bytes != len(raw) || record.SHA256 != commandDigest(raw) {
			t.Fatal("duplicate entry or original bytes changed")
		}
		entries[record.EntryID] = true
		h, err := DecodeHeartbeat(raw, summary.Route)
		if err != nil || !bytes.Equal(h.Raw, raw) || h.CounterSessionID != summary.Session || h.Assessment == nil || !h.Assessment.relayExecution() {
			t.Fatal("original startup heartbeat rejected or identity changed", err)
		}
		if !previous.IsZero() && !h.ProducedAt.After(previous) {
			t.Fatal("heartbeat time did not advance")
		}
		previous = h.ProducedAt
		generation, ready := h.queryCollection()
		if ready {
			if generation == nil || *generation != summary.Generation || h.TradeDate != summary.Day || !h.BrokerReady {
				t.Fatal("ready before login identity established")
			}
			queryReady++
			if !previousReady.IsZero() {
				maxReadyGap = max(maxReadyGap, h.ProducedAt.Sub(previousReady))
			}
			previousReady = h.ProducedAt
		}
		if h.AcceptingTradeCommands && h.AcceptingCancelCommands {
			if !ready || !h.SettlementConfirmed {
				t.Fatal("trade capabilities before query/settlement readiness")
			}
			allReady++
		}
		if h.OrderSnapshotReady || h.Assessment.NativeOrderSnapshotReady || h.Assessment.OrderProjectionReady || h.Assessment.AssetScopeVerified {
			t.Fatal("startup facts incorrectly upgraded")
		}
		if h.ConnectionObservation == nil || h.SDKCallCounts == nil || h.ConnectionObservation.LastFrontDisconnected != nil ||
			h.SDKCallCounts.ReqOrderInsertTotal == nil || h.SDKCallCounts.ReqOrderActionTotal == nil ||
			*h.SDKCallCounts.ReqOrderInsertTotal != 0 || *h.SDKCallCounts.ReqOrderActionTotal != 0 {
			t.Fatal("startup observation/count facts changed")
		}
		fixture, request := inspectFixture(t, summary.Route, raw)
		view, err := InspectTestHeartbeats(inspectContext(t), fixture, request)
		if err != nil || view.BusinessAuthorized || len(view.Records) != 1 || view.Records[0].BodySHA256 != record.SHA256 {
			t.Fatal("read-only inspection changed evidence or granted authority", err)
		}
		latest = h
	}
	last := records[len(records)-1]
	if last.EntryID != summary.LatestEntry || !bytes.Equal(read("latest-heartbeat.body.json"), []byte(last.Body)) ||
		queryReady != summary.QueryReady || allReady != summary.AllReady || float64(maxReadyGap.Milliseconds()) != summary.ReadyGapMS {
		t.Fatal("derived readiness/gaps or last original differ from report")
	}
	if latest.ConnectionObservation.LastLoginSuccess == nil || latest.Assessment.RuntimeBlockedReason != "" {
		t.Fatal("last record has no successful login or remains blocked")
	}
	t.Logf("verified %d original bodies; query-ready=%d, all-ready=%d, maximum ready gap=%dms; no live IO", len(records), queryReady, allReady, maxReadyGap.Milliseconds())
}
