package futures

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

func dlqCandidate(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/fixtures/ctp_dlq_candidate_20261123.json")
	if err != nil || len(raw) != 3935 || commandDigest(raw) != "e81ef892aa92ccdfde6ddaaf53249835cc3369579286b4d9b26689cc5f414b58" {
		t.Fatal("OC redacted candidate differs from supplied digest", err)
	}
	return raw
}

// This validates the shared, fictional candidate, not a live-message parser or
// a business projection. Production ingress retains the received body verbatim.
func TestDLQCandidateNullsBytesAndObservationIdentity(t *testing.T) {
	raw := dlqCandidate(t)
	var doc map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	adapter := doc["adapter_context"].(map[string]any)
	payload := doc["payload"].(map[string]any)
	original := payload["original_body"].(map[string]any)
	owner := original["owner"].(map[string]any)
	route := doc["routing"].(map[string]any)
	if doc["protocol"] != "relay.stream.v1" || doc["message_type"] != "deadletter" || doc["action"] != "adapter.data_quality" ||
		doc["code"] != "ORDER_IDENTITY_UNRESOLVED" || adapter["business_processed"] != false ||
		adapter["callback_type"] != "OnErrRtnOrderInsert" || original["format"] != "ctp.6.7.13.notification.named-member-hex.le.v1" ||
		route["env"] != "test" || route["broker_id"] != "ctp_fixture" || route["gateway_id"] != "dlq-review-only" ||
		route["account_id"] != "990000000001" || payload["account_id"] != route["account_id"] || owner["investor_id"] != route["account_id"] {
		t.Fatal("candidate semantics changed")
	}
	for _, group := range []struct {
		object map[string]any
		keys   []string
	}{
		{doc, []string{"origin_message_id", "request_id", "correlation_id", "idempotency_key"}},
		{adapter, []string{"gateway_order_id", "sdk_request_id"}},
		{payload, []string{"original_stream", "original_entry_id", "original_message_id"}},
		{original, []string{"request_id", "is_last"}},
	} {
		for _, key := range group.keys {
			if v, exists := group.object[key]; !exists || v != nil {
				t.Fatal("unknown association was removed or invented", key)
			}
		}
	}
	// Only the original_body object uses the candidate's sorted compact JSON
	// digest convention. It is not a digest of the SDK struct or server JSONL.
	canonical, err := json.Marshal(original)
	if err != nil || len(canonical) != 1863 || adapter["original_body_bytes"] != json.Number("1863") ||
		commandDigest(canonical) != adapter["original_body_sha256"] {
		t.Fatal("original-body encoding or digest changed", err)
	}
	identity, err := json.Marshal([]any{doc["counter_session_id"], original["connection_generation"], original["sequence"]})
	if err != nil || doc["message_id"] != "ctp-dlq-v1-"+commandDigest(identity) ||
		adapter["source_callback_id"] != "ctp-callback-v1-"+commandDigest(identity) ||
		owner["counter_session_id"] != doc["counter_session_id"] || adapter["connection_generation"] != original["connection_generation"] ||
		doc["trade_date"] != original["trade_date"] {
		t.Fatal("observation identity/context changed", err)
	}
	widths := map[string]int{
		"AccountID": 13, "BrokerID": 11, "BusinessUnit": 21, "ClientID": 11, "CombHedgeFlag": 5, "CombOffsetFlag": 5,
		"ContingentCondition": 1, "CurrencyID": 4, "Direction": 1, "ExchangeID": 9, "ForceCloseReason": 1,
		"GTDDate": 9, "IPAddress": 33, "InstrumentID": 81, "InvestUnitID": 17, "InvestorID": 13,
		"IsAutoSuspend": 4, "IsSwapOrder": 4, "LimitPrice": 8, "MacAddress": 21, "MinVolume": 4, "OrderMemo": 13,
		"OrderPriceType": 1, "OrderRef": 13, "RequestID": 4, "SessionReqSeq": 4, "StopPrice": 8,
		"TimeCondition": 1, "UserForceClose": 4, "UserID": 16, "VolumeCondition": 1, "VolumeTotalOriginal": 4,
	}
	fields := original["fields_hex"].(map[string]any)
	if len(fields) != len(widths) || fields["RequestID"] != "00000000" {
		t.Fatal("native fields or zero request ID changed")
	}
	for field, width := range widths {
		value, ok := fields[field].(string)
		decoded, err := hex.DecodeString(value)
		if !ok || err != nil || len(decoded) != width {
			t.Fatal("named-member encoding/width differs", field, err)
		}
	}
	nativeError := original["error"].(map[string]any)
	errorBytes, err := hex.DecodeString(nativeError["ErrorMsg_hex"].(string))
	if err != nil || len(errorBytes) != 81 || nativeError["ErrorID"] != json.Number("31") {
		t.Fatal("broker error changed", err)
	}
	if _, invented := fields["TradingDay"]; invented {
		t.Fatal("InputOrder callback gained an invented source trading day")
	}
}
