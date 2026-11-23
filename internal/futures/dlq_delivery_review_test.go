package futures

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

var dlqDeliveryReviews = []struct{ Name, File, SHA256 string }{
	{"working_tree", "oc_ctp_dlq_delivery_redis_20261123.json", "bfc53c80e0b53e0c4314af63d3184f5515d12065279b29710dcbcc0d9e275d25"},
	{"fixed_release", "oc_ctp_dlq_release_redis_20261123.json", "fe812705a1de05a3ed78ba871b81a6369332fa0be198159ca361a8b8b3e549fa"},
}

type dlqDeliveryCase struct {
	Backend            string `json:"backend"`
	Checkpoint         string `json:"checkpoint"`
	CommandPending     int    `json:"command_pending"`
	RawRetained        bool   `json:"raw_retained"`
	SDKCalls           int    `json:"sdk_calls"`
	WrongEpochRejected bool   `json:"wrong_epoch_rejected"`
	Outputs            []struct {
		Body, SHA256, Stream string
		StreamID             string `json:"stream_id"`
	} `json:"outputs"`
}

func readDLQReview(t *testing.T, file, digest string) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/fixtures/" + file)
	if err != nil || commandDigest(raw) != digest {
		t.Fatal("OC delivery material bytes changed", file, err)
	}
	return raw
}

func dlqDeliveryCases(t *testing.T, file, digest string) []dlqDeliveryCase {
	t.Helper()
	raw := readDLQReview(t, file, digest)
	var report struct {
		Cases         []dlqDeliveryCase `json:"cases"`
		SyntheticOnly bool              `json:"synthetic_only"`
		RealRedis     bool              `json:"real_redis"`
		RealSDKCalls  int               `json:"real_sdk_calls"`
	}
	if err := json.Unmarshal(raw, &report); err != nil || !report.SyntheticOnly || !report.RealRedis || report.RealSDKCalls != 0 || len(report.Cases) != 4 {
		t.Fatal("invalid offline delivery provenance", err)
	}
	seen := map[string]bool{}
	for _, c := range report.Cases {
		key := c.Backend + "/" + c.Checkpoint
		if !oneOf(c.Backend, "json_snapshot.v1", "sqlite_rows.v2") ||
			!oneOf(c.Checkpoint, "after_deadletter_publish", "after_deadletter_confirm") || seen[key] ||
			!c.RawRetained || !c.WrongEpochRejected || c.SDKCalls != 0 || c.CommandPending != 0 {
			t.Fatal("invalid delivery scenario", key)
		}
		seen[key] = true
		want := 1
		if c.Checkpoint == "after_deadletter_publish" {
			want = 2
		}
		if len(c.Outputs) != want {
			t.Fatal("unexpected publication count", key)
		}
		previous := "0-0"
		for _, output := range c.Outputs {
			cmp, err := compareStreamID(output.StreamID, previous)
			if err != nil || cmp <= 0 || commandDigest([]byte(output.Body)) != output.SHA256 ||
				output.Body != c.Outputs[0].Body || output.Stream != c.Outputs[0].Stream {
				t.Fatal("replay changed body, identity or entry order", key, err)
			}
			previous = output.StreamID
			scope := dlqDeliveryScope(t, []byte(output.Body))
			if output.Stream != strings.TrimSuffix(queryReplyStream(scope.Route), "reply")+"dlq" {
				t.Fatal("output has wrong physical route", key)
			}
		}
	}
	return report.Cases
}

// This inspects synthetic delivery evidence, never trusts a live body to choose
// a configured receiver scope, and does not create a business event/command.
func dlqDeliveryScope(t *testing.T, raw []byte) CommandScope {
	t.Helper()
	obj, err := parseReply(raw)
	if err != nil || textField(obj, "protocol") != "relay.stream.v1" || textField(obj, "message_type") != "deadletter" ||
		textField(obj, "action") != "adapter.data_quality" || textField(obj, "code") != "ORDER_IDENTITY_UNRESOLVED" {
		t.Fatal("invalid raw diagnostic envelope", err)
	}
	adapter, err := parseReply(obj["adapter_context"])
	if err != nil || !literal(adapter["business_processed"], "false") {
		t.Fatal("DLQ claimed business processing", err)
	}
	payload, err := parseReply(obj["payload"])
	if err != nil {
		t.Fatal(err)
	}
	original, err := parseReply(payload["original_body"])
	if err != nil || textField(original, "format") != "ctp.6.7.13.notification.named-member-hex.le.v1" {
		t.Fatal("original callback changed", err)
	}
	for _, group := range []struct {
		object rawObject
		keys   []string
	}{
		{obj, []string{"origin_message_id", "request_id", "correlation_id", "idempotency_key"}},
		{adapter, []string{"gateway_order_id", "sdk_request_id"}},
		{payload, []string{"original_entry_id", "original_message_id", "original_stream"}},
		{original, []string{"request_id", "is_last"}},
	} {
		for _, key := range group.keys {
			if !literal(group.object[key], "null") {
				t.Fatal("invented callback parent/request identity", key)
			}
		}
	}
	var decoded any
	d := json.NewDecoder(bytes.NewReader(payload["original_body"]))
	d.UseNumber()
	if err := d.Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	canonical, err := json.Marshal(decoded)
	var count int
	if err != nil || json.Unmarshal(adapter["original_body_bytes"], &count) != nil || count != len(canonical) ||
		commandDigest(canonical) != textField(adapter, "original_body_sha256") {
		t.Fatal("inner raw digest/length mismatch", err)
	}
	identity, err := json.Marshal([]json.RawMessage{obj["counter_session_id"], original["connection_generation"], original["sequence"]})
	if err != nil || textField(obj, "message_id") != "ctp-dlq-v1-"+commandDigest(identity) ||
		textField(adapter, "source_callback_id") != "ctp-callback-v1-"+commandDigest(identity) {
		t.Fatal("observation identity mismatch", err)
	}
	owner, err := parseReply(original["owner"])
	if err != nil || textField(owner, "counter_session_id") != textField(obj, "counter_session_id") ||
		textField(obj, "trade_date") != textField(original, "trade_date") ||
		!bytes.Equal(adapter["connection_generation"], original["connection_generation"]) {
		t.Fatal("callback sampling context changed", err)
	}
	var scope CommandScope
	if err := json.Unmarshal(obj["routing"], &scope.Route); err != nil {
		t.Fatal(err)
	}
	scope.NativeBrokerID, scope.UserID, scope.InvestorID = textField(owner, "broker_id"), textField(owner, "user_id"), textField(owner, "investor_id")
	if !validTestCommandScope(scope) || !oneOf(scope.Route.GatewayID, "fixture-gw-1", "fixture-gw-2", "fixture-gw-3", "fixture-gw-4") ||
		scope.Route.AccountID != "99000000000"+strings.TrimPrefix(scope.Route.GatewayID, "fixture-gw-") || !strings.HasPrefix(scope.Route.BrokerID, "ctp_oc_it_") ||
		scope.NativeBrokerID != "9999" || scope.UserID != "FIXTURE_USER" || scope.InvestorID != "FIXTURE_INV" ||
		textField(owner, "environment") != "test" || textField(payload, "account_id") != scope.Route.AccountID {
		t.Fatal("not the expected fictional fixture scope", scope)
	}
	return scope
}

func TestDLQDeliveryOCOutputs(t *testing.T) {
	for _, review := range dlqDeliveryReviews {
		t.Run(review.Name, func(t *testing.T) { dlqDeliveryCases(t, review.File, review.SHA256) })
	}
}

func TestDLQDeliveryFixedReleaseProvenance(t *testing.T) {
	raw := readDLQReview(t, "oc_ctp_dlq_release_summary_20261123.json", "429f4dd70720683bb52720c59c69fabbef6f7d39047f139c265fc33fbace6a01")
	obj, err := parseReply(raw)
	if err != nil || textField(obj, "source_commit") != "872187121517d32866b02b99e63705f82da671e2" || !literal(obj["source_dirty"], "false") {
		t.Fatal("fixed version provenance changed", err)
	}
	wire, err := parseReply(obj["wire"])
	if err != nil || textField(wire, "candidate_sha256") != commandDigest(dlqCandidate(t)) {
		t.Fatal("fixed build changed shared encoding", err)
	}
	deploy, err := parseReply(obj["deployment"])
	if err != nil || !literal(deploy["deployed"], "false") || !literal(deploy["remote_checked"], "false") || !literal(deploy["new_settlement_or_trades"], "false") {
		t.Fatal("offline review cannot claim remote deployment", err)
	}
}
