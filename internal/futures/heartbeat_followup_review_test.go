package futures

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Full OC main-loop output is private, opt-in evidence. No live transport,
// receiver registration, authorization or SDK operation is performed here.
func TestOCPrivateHeartbeatFollowup(t *testing.T) {
	dir := os.Getenv("RELAY_OC_HEARTBEAT_FOLLOWUP_DIR")
	if dir == "" {
		t.Skip("set RELAY_OC_HEARTBEAT_FOLLOWUP_DIR to the December 3 follow-up")
	}
	read := func(name string) []byte {
		t.Helper()
		if filepath.Base(name) != name {
			t.Fatal("unsafe review filename")
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	manifest := strings.Split(strings.TrimSpace(string(read("SHA256SUMS"))), "\n")
	if len(manifest) != 13 {
		t.Fatal("unexpected follow-up inventory")
	}
	for _, line := range manifest {
		fields := strings.Fields(line)
		if len(fields) != 2 || commandDigest(read(fields[1])) != fields[0] {
			t.Fatal("checksum mismatch", line)
		}
	}
	decode := func(t *testing.T, raw []byte) Heartbeat {
		t.Helper()
		var envelope struct {
			Route QueryRoute `json:"routing"`
		}
		if json.Unmarshal(raw, &envelope) != nil || envelope.Route.Env != "test" {
			t.Fatal("not a TEST heartbeat")
		}
		h, err := DecodeHeartbeat(raw, envelope.Route)
		if err != nil || !bytes.Equal(raw, h.Raw) || h.Assessment == nil || !h.Assessment.relayExecution() {
			t.Fatal("full original runtime body rejected or changed", err)
		}
		g, queryReady := h.queryCollection()
		if !h.BrokerReady || !h.SettlementConfirmed || !queryReady || g == nil || !h.AcceptingTradeCommands || !h.AcceptingCancelCommands || !h.Assessment.TransportRecoveryClear {
			t.Fatal("normal capabilities not preserved")
		}
		if h.OrderSnapshotReady || h.Assessment.NativeOrderSnapshotReady || h.Assessment.OrderProjectionReady || h.Assessment.PositionSnapshotReady || h.Assessment.AssetScopeVerified {
			t.Fatal("snapshot or asset scope invented")
		}
		if h.ConnectionObservation == nil || h.ConnectionObservation.LastFrontDisconnected != nil || h.ConnectionObservation.LastLoginSuccess == nil || h.SDKCallCounts == nil || h.SDKCallCounts.ReqOrderInsertTotal == nil || h.SDKCallCounts.ReqOrderActionTotal == nil || *h.SDKCallCounts.ReqOrderInsertTotal != 0 || *h.SDKCallCounts.ReqOrderActionTotal != 0 {
			t.Fatal("original connection/count observations changed")
		}
		f, req := inspectFixture(t, envelope.Route, raw)
		view, err := InspectTestHeartbeats(inspectContext(t), f, req)
		if err != nil || view.BusinessAuthorized || len(view.Records) != 1 {
			t.Fatal("inspection failed or acquired authority", err)
		}
		item := view.Records[0]
		if item.Classification != "test_broker_assessment" || item.BodySHA256 != commandDigest(raw) || item.BodyBytes != len(raw) || item.Advertised == nil || !reflect.DeepEqual(item.Advertised.ConnectionObservation, h.ConnectionObservation) || !reflect.DeepEqual(item.Advertised.SDKCallCounts, h.SDKCallCounts) {
			t.Fatal("terminal diagnostic fields or source bytes lost")
		}
		// Use fixture time and scope only. These checks never publish anything.
		target := publicationTarget()
		target.CounterSessionID, target.TradeDate, target.ConnectionGeneration = h.CounterSessionID, h.TradeDate, *g
		scope := CommandScope{Route: envelope.Route, NativeBrokerID: "4900", UserID: envelope.Route.AccountID, InvestorID: envelope.Route.AccountID}
		row := StreamInput{"1-0", raw}
		for _, age := range []time.Duration{0, 4999 * time.Millisecond, 5 * time.Second, 6 * time.Second} {
			proof, err := testQueryHeartbeatProof(row, scope, target, h.ProducedAt.Add(age))
			if (err == nil) != (age < 5*time.Second) || err == nil && !proof.ExpiresAt.Equal(h.ProducedAt.Add(5*time.Second)) {
				t.Fatal("five-second gate changed", age, err)
			}
		}
		for _, mutate := range []func(*TestQueryTarget){
			func(v *TestQueryTarget) { v.CounterSessionID = "different-process" },
			func(v *TestQueryTarget) { v.ConnectionGeneration++ },
			func(v *TestQueryTarget) { v.TradeDate = "20991231" },
		} {
			wrong := target
			mutate(&wrong)
			if _, err := testQueryHeartbeatProof(row, scope, wrong, h.ProducedAt); err == nil {
				t.Fatal("foreign session/day/generation became ready")
			}
		}
		if _, err := testTradeHeartbeatProof(row, envelope.Route, target, TestTradeApproval{}, h.ProducedAt); err == nil {
			t.Fatal("advertised readiness became trade authorization")
		}
		return h
	}

	fixed := read("normal-runtime-da599a4.body.json")
	var provenance struct {
		Synthetic bool   `json:"synthetic_only"`
		RealSDK   bool   `json:"real_sdk_calls"`
		RealRedis bool   `json:"real_redis"`
		Deployed  bool   `json:"deployed"`
		Bytes     int    `json:"body_bytes"`
		SHA256    string `json:"body_sha256"`
	}
	if json.Unmarshal(read("normal-runtime-da599a4.provenance.json"), &provenance) != nil || !provenance.Synthetic || provenance.RealSDK || provenance.RealRedis || provenance.Deployed || provenance.Bytes != len(fixed) || provenance.SHA256 != commandDigest(fixed) {
		t.Fatal("fixed sample provenance mismatch")
	}
	t.Run("fixed_original", func(t *testing.T) { decode(t, fixed) })
	var previous struct {
		Synthetic bool `json:"synthetic_only"`
		RealSDK   bool `json:"real_sdk_calls"`
		RealRedis bool `json:"real_redis"`
		Cases     []struct {
			Backend string
			Body    json.RawMessage
		}
	}
	if json.Unmarshal(read("fixed-version-mainloop.json"), &previous) != nil || !previous.Synthetic || previous.RealSDK || previous.RealRedis || len(previous.Cases) != 2 {
		t.Fatal("fixed runtime scope")
	}
	backends := map[string]bool{}
	for _, c := range previous.Cases {
		if !oneOf(c.Backend, "json_snapshot.v1", "sqlite_rows.v2") || backends[c.Backend] {
			t.Fatal("unexpected or duplicate backend")
		}
		backends[c.Backend] = true
		t.Run(c.Backend, func(t *testing.T) {
			decode(t, c.Body)
			if c.Backend == "sqlite_rows.v2" {
				var extracted, source any
				if json.Unmarshal(fixed, &extracted) != nil || json.Unmarshal(c.Body, &source) != nil || !reflect.DeepEqual(extracted, source) {
					t.Fatal("fixed body was not extracted unchanged from runtime object")
				}
			}
		})
	}
	var scheduled struct {
		Synthetic bool `json:"synthetic_only"`
		RealSDK   bool `json:"real_sdk_calls"`
		RealRedis bool `json:"real_redis"`
		Deployed  bool
		Cases     []struct {
			WorkMS     int64 `json:"owner_work_ms"`
			DelayMS    int64 `json:"publication_delay_ms"`
			Commands   int64 `json:"business_commands"`
			GapMS      int64 `json:"max_publish_gap_ms"`
			BodyAgeMS  int64 `json:"max_previous_body_age_at_next_publish_ms"`
			Heartbeats []struct {
				Body   string
				Bytes  int `json:"body_bytes"`
				SHA256 string
			}
		}
	}
	if json.Unmarshal(read("scheduled-mainloop.json"), &scheduled) != nil || !scheduled.Synthetic || scheduled.RealSDK || scheduled.RealRedis || scheduled.Deployed || len(scheduled.Cases) != 3 {
		t.Fatal("scheduled runtime scope")
	}
	selected := read("scheduled-normal.body.json")
	selectedFound := false
	for i, c := range scheduled.Cases {
		t.Run(fmt.Sprintf("owner_work_%dms", c.WorkMS), func(t *testing.T) {
			if c.WorkMS != []int64{0, 200, 1800}[i] || c.DelayMS != 150 || c.Commands != 0 || len(c.Heartbeats) != 3 || c.BodyAgeMS <= 0 || c.BodyAgeMS >= 5000 {
				t.Fatal("unexpected bounded-work scenario")
			}
			var previous time.Time
			var maximum time.Duration
			var session string
			for _, item := range c.Heartbeats {
				raw := []byte(item.Body)
				if len(raw) != item.Bytes || commandDigest(raw) != item.SHA256 {
					t.Fatal("scheduled encoder bytes changed")
				}
				selectedFound = selectedFound || bytes.Equal(raw, selected)
				h := decode(t, raw)
				if session != "" && session != h.CounterSessionID {
					t.Fatal("heartbeat gap crosses process sessions")
				}
				session = h.CounterSessionID
				if !previous.IsZero() {
					gap := h.ProducedAt.Sub(previous)
					if gap <= 0 || gap >= 5*time.Second {
						t.Fatal("bounded sample violates heartbeat budget", gap)
					}
					maximum = max(maximum, gap)
				}
				previous = h.ProducedAt
			}
			// Encoded millisecond timestamps and the reported duration can round
			// differently. Receiver arrival times are not in this packet.
			difference := maximum.Milliseconds() - c.GapMS
			if difference < -2 || difference > 2 {
				t.Fatal("reported gap differs from original body timestamps", maximum, c.GapMS)
			}
			t.Logf("body timestamp max gap=%dms; OC reported max age at next publish=%dms (not independently timed)", maximum.Milliseconds(), c.BodyAgeMS)
		})
	}
	if !selectedFound {
		t.Fatal("selected normal body not found among the nine original scheduled bodies")
	}
}
