package futures

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Private OC encoder output is opt-in review evidence, never a live message
// or committed fixture. These checks perform no Redis or broker operations.
func TestOCPrivateHeartbeatObservability(t *testing.T) {
	dir := os.Getenv("RELAY_OC_TERMINAL_OBSERVABILITY_DIR")
	if dir == "" {
		t.Skip("set RELAY_OC_TERMINAL_OBSERVABILITY_DIR to the implementation delivery")
	}
	read := func(name string) []byte {
		t.Helper()
		if filepath.Base(name) != name {
			t.Fatal("unsafe review filename")
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	manifest := strings.Split(strings.TrimSpace(string(read("SHA256SUMS"))), "\n")
	if len(manifest) != 16 {
		t.Fatal("unexpected delivery inventory")
	}
	for _, line := range manifest {
		fields := strings.Fields(line)
		if len(fields) != 2 || commandDigest(read(fields[1])) != fields[0] {
			t.Fatal("delivery checksum mismatch", line)
		}
	}
	var bundle struct {
		SyntheticOnly bool `json:"synthetic_only"`
		Deployed      bool
		RealSDKCalls  bool `json:"real_sdk_calls"`
		RealRedis     bool `json:"real_redis"`
		Cases         []struct {
			Name   string
			Body   json.RawMessage
			UTF8   string `json:"body_utf8"`
			SHA256 string
		}
	}
	if err := json.Unmarshal(read("heartbeat-examples.json"), &bundle); err != nil {
		t.Fatal(err)
	}
	if !bundle.SyntheticOnly || bundle.Deployed || bundle.RealSDKCalls || bundle.RealRedis || len(bundle.Cases) != 10 {
		t.Fatal("unexpected review scope")
	}
	for _, sample := range bundle.Cases {
		t.Run(sample.Name, func(t *testing.T) {
			raw := read(sample.Name + ".body.json")
			if !bytes.Equal(raw, []byte(sample.UTF8)) || commandDigest(raw) != sample.SHA256 {
				t.Fatal("body was changed")
			}
			var originalBody, summarizedBody any
			if json.Unmarshal(raw, &originalBody) != nil || json.Unmarshal(sample.Body, &summarizedBody) != nil || !reflect.DeepEqual(originalBody, summarizedBody) {
				t.Fatal("structured example differs from original body")
			}
			var envelope struct {
				Route   QueryRoute `json:"routing"`
				Adapter rawObject  `json:"adapter_context"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Route.Env != "test" {
				t.Fatal("invalid TEST example", err)
			}
			var parsed Heartbeat
			if err := decodeHeartbeatObservability(envelope.Adapter, &parsed); err != nil {
				t.Fatal("optional diagnostic blocks rejected", err)
			}
			for key, value := range map[string]any{
				"connection_observation": parsed.ConnectionObservation, "sdk_call_counts": parsed.SDKCallCounts,
			} {
				encoded, err := json.Marshal(value)
				var original, roundtrip any
				if err != nil || json.Unmarshal(envelope.Adapter[key], &original) != nil || json.Unmarshal(encoded, &roundtrip) != nil || !reflect.DeepEqual(original, roundtrip) {
					t.Fatal("diagnostic values/nulls changed", key, err)
				}
			}
			// The delivered examples explicitly use minimal admission evidence.
			// Only the closed fault variants meet the existing full-wire contract.
			h, err := DecodeHeartbeat(raw, envelope.Route)
			closed := sample.Name == "unknown" || sample.Name == "blocked"
			if (err == nil) != closed {
				t.Fatal("unexpected full-envelope compatibility", err)
			}
			_, queryReady := h.queryCollection()
			if closed && (!bytes.Equal(h.Raw, raw) || h.BrokerReady || queryReady || h.AcceptingTradeCommands || h.AcceptingCancelCommands) {
				t.Fatal("fault heartbeat became ready or lost its original bytes")
			}
			t.Logf("diagnostic blocks valid; complete envelope accepted=%v, error=%v", closed, err)
			for _, blocked := range []bool{false, true} {
				// Deliberate synthetic overlay, not an assertion that the original
				// OC sample was emitted by a complete live runtime.
				baseRaw := syntheticResidentHeartbeat(t, 0, blocked)
				base, err := DecodeHeartbeat(baseRaw, responsibilityRoute())
				if err != nil {
					t.Fatal(err)
				}
				overlay := editBody(t, baseRaw, func(m map[string]any) {
					a := m["adapter_context"].(map[string]any)
					a["connection_observation"] = envelope.Adapter["connection_observation"]
					a["sdk_call_counts"] = envelope.Adapter["sdk_call_counts"]
				})
				h, err := DecodeHeartbeat(overlay, responsibilityRoute())
				_, baseQueryReady := base.queryCollection()
				_, queryReady := h.queryCollection()
				if err != nil || !bytes.Equal(h.Raw, overlay) || base.BrokerReady != h.BrokerReady || baseQueryReady != queryReady || base.AcceptingTradeCommands != h.AcceptingTradeCommands || base.AcceptingCancelCommands != h.AcceptingCancelCommands {
					t.Fatal("diagnostics altered readiness or were rejected", err)
				}
				if !reflect.DeepEqual(parsed.ConnectionObservation, h.ConnectionObservation) || !reflect.DeepEqual(parsed.SDKCallCounts, h.SDKCallCounts) {
					t.Fatal("full decoder changed diagnostic values")
				}
			}
		})
	}
}
