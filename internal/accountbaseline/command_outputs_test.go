package accountbaseline

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"ti-relay-trader/internal/ledger"
)

func commandOutput(t *testing.T, id, origin, kind, status, gateway string) ledger.CurrentBaselineCommandOutput {
	t.Helper()
	role, messageType, action := "event", "event", ""
	payload := commandPayload(gateway)
	delete(payload, "price")
	delete(payload, "qty")
	payload["trade_date"] = "2026-11-18"
	switch kind {
	case "reply":
		role, messageType, action = "reply", "reply", "order.submit"
	case "order.event":
		payload["created_at"] = "2026-11-18T01:00:00Z"
		payload["order_qty"], payload["limit_price"] = 100, json.Number("10.125")
		payload["cum_filled_qty"], payload["leaves_qty"] = 0, 100
		payload["status"], payload["gateway_status"], payload["is_terminal"] = status, status, false
		if status == "filled" {
			payload["cum_filled_qty"], payload["leaves_qty"], payload["is_terminal"] = 100, 0, true
		}
	case "fill.event":
		payload["qty"], payload["price"], payload["fill_id"] = 100, json.Number("10.1200"), "fill-"+gateway
		payload["matched_at"] = "2026-11-18T01:00:01Z"
	case "order.cancel.event":
		action = "order.cancel"
		payload["cancel_id"], payload["cancel_status"], payload["order_state_changed"] = "cancel-1", status, false
	case "deadletter":
		role, messageType, action = "dlq", "deadletter", "adapter.data_quality"
	}
	w := map[string]any{"protocol": "relay.stream.v1", "message_type": messageType, "message_id": id, "origin_message_id": origin,
		"action": action, "event_type": kind, "status": status, "gateway_order_id": gateway, "produced_at": fixtureStart,
		"routing": map[string]any{"env": "test", "broker_id": "huaxin", "account_id": "00030484", "gateway_id": "old-gateway"}, "payload": payload}
	raw, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	return ledger.CurrentBaselineCommandOutput{IndexedOriginMessageID: origin, Archive: ledger.CurrentBaselineArchive{
		ArchiveID: id, Stream: "relay:test:v1:huaxin:old-gateway:" + role, EntryID: "200-0", Direction: "out", Role: role, Body: string(raw), ReceivedAt: fixtureStart}}
}

func outputObservations(t *testing.T, c ledger.CurrentBaselineCandidate) map[string]CommandOutputObservation {
	t.Helper()
	out := map[string]CommandOutputObservation{}
	for _, row := range c.Resources["commands"] {
		if !strings.HasPrefix(row.Key, "command-output:") {
			continue
		}
		var o CommandOutputObservation
		if err := json.Unmarshal(row.Document, &o); err != nil {
			t.Fatal(err)
		}
		if !o.ObservationOnly || o.QuantityAdditive || o.ExecutionVerified || o.ReplyCoverageProven || o.ClosesResponsibility {
			t.Fatal("observation became closure", o)
		}
		out[o.RecordID] = o
	}
	return out
}

func outputCandidate(t *testing.T, src *ledger.CurrentBaselineCommandSources) ledger.CurrentBaselineCandidate {
	t.Helper()
	s := fixtureSources(t, 0)
	s.TradeCommands = src
	c, err := Assemble(s, "outputs", fixtureStart)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Resources["positions"]) != 0 || len(c.Resources["fills"]) != 0 || len(c.Resources["orders"]) != 0 {
		t.Fatal("outputs added economic quantities")
	}
	return c
}

func TestCurrentAccountBaselineCommandOutputFacts(t *testing.T) {
	cmd := archivedCommand(t, "submit", "order.submit", commandPayload("gw"))
	cancel := archivedCommand(t, "cancel", "order.cancel", map[string]any{"account_id": "00030484", "gateway_order_id": "gw", "cancel_id": "cancel-1"})
	src := &ledger.CurrentBaselineCommandSources{Archives: []ledger.CurrentBaselineCommandArchive{cmd, cancel}, Outputs: []ledger.CurrentBaselineCommandOutput{}}
	cases := []struct{ id, origin, kind, status, fact string }{
		{"accepted", "submit", "reply", "accepted", "command_reply"},
		{"working", "submit", "order.event", "working", "order_state"},
		{"fill", "submit", "fill.event", "", "fill"},
		{"filled", "submit", "order.event", "filled", "order_state"},
		{"cancel-accepted", "cancel", "order.cancel.event", "accepted", "cancel_attempt"},
		{"cancel-rejected", "cancel", "order.cancel.event", "rejected", "cancel_attempt"},
	}
	for _, tc := range cases {
		r := commandOutput(t, tc.id, tc.origin, tc.kind, tc.status, "gw")
		r.Archive.Receipt = linkedReply(r.Archive)
		src.Outputs = append(src.Outputs, r)
	}
	observed := outputObservations(t, outputCandidate(t, src))
	for i, tc := range cases {
		o := observed["command-output:"+tc.id]
		if o.Association != "matched_target" || o.ObservedFact != tc.fact || !o.ReceiptLinked || len(o.Flags) != 0 {
			t.Fatalf("%s: %+v", tc.id, o)
		}
		if o.OriginalBody != string(src.Outputs[i].Archive.Receipt.OriginalBody) || o.Evidence.BodySHA256 != digest([]byte(o.OriginalBody)) || o.CommandRecordIDs[0] != "command-archive:"+tc.origin {
			t.Fatal("link or original bytes lost", o)
		}
	}
}

func TestCurrentAccountBaselineCommandOutputIdentityFailures(t *testing.T) {
	for _, fault := range []string{"wrong_env", "wrong_gateway", "wrong_account", "native_account", "wrong_index", "wrong_origin", "wrong_target", "wrong_action", "event_action", "malformed", "wrong_role", "wrong_request", "wrong_idempotency", "target_mirror", "command_conflict", "indexed_command_conflict", "receipt_failed", "receipt_corrupt", "missing_date", "different_intent", "wrong_cancel_id", "cancel_reply_id", "cancel_not_order"} {
		t.Run(fault, func(t *testing.T) {
			cmd := archivedCommand(t, "submit", "order.submit", commandPayload("gw"))
			mutate(t, &cmd.Archive, func(w map[string]any) { w["request_id"], w["idempotency_key"] = "req", "idem" })
			r := commandOutput(t, "output", "submit", "order.event", "working", "gw")
			src := &ledger.CurrentBaselineCommandSources{Archives: []ledger.CurrentBaselineCommandArchive{cmd}}
			if fault == "wrong_cancel_id" || fault == "cancel_not_order" || fault == "cancel_reply_id" {
				src.Archives[0] = archivedCommand(t, "submit", "order.cancel", map[string]any{"account_id": "00030484", "gateway_order_id": "gw", "cancel_id": "different"})
				if fault == "wrong_cancel_id" {
					r = commandOutput(t, "output", "submit", "order.cancel.event", "accepted", "gw")
				}
				if fault == "cancel_reply_id" {
					r = commandOutput(t, "output", "submit", "reply", "accepted", "gw")
					mutate(t, &r.Archive, func(w map[string]any) {
						w["action"] = "order.cancel"
						w["payload"].(map[string]any)["cancel_id"] = "wrong"
					})
				}
			}
			switch fault {
			case "wrong_index":
				r.IndexedOriginMessageID = "other"
			case "malformed":
				r.Archive.Body = "{"
			case "wrong_role":
				r.Archive.Role = "reply"
			case "command_conflict", "indexed_command_conflict":
				other := cmd
				other.Archive.ArchiveID = "other"
				if fault == "command_conflict" {
					other.Archive.Body = strings.Replace(other.Archive.Body, `"qty":100`, `"qty":200`, 1)
				} else {
					other.IndexedMessageID = "other-id"
				}
				src.Archives = append(src.Archives, other)
			case "receipt_failed", "receipt_corrupt":
				r.Archive.Receipt = linkedReply(r.Archive)
				if fault == "receipt_failed" {
					r.Archive.Receipt.Status = "not_applied"
				} else {
					r.Archive.Receipt.OriginalSHA256 = "bad"
				}
			default:
				mutate(t, &r.Archive, func(w map[string]any) {
					p := w["payload"].(map[string]any)
					routing := w["routing"].(map[string]any)
					switch fault {
					case "wrong_env":
						routing["env"] = "prod"
					case "wrong_gateway":
						routing["gateway_id"] = "other"
					case "wrong_account":
						routing["account_id"] = "other"
					case "native_account":
						p["account_id"] = "other"
					case "wrong_origin":
						w["origin_message_id"] = "other"
					case "wrong_target":
						w["gateway_order_id"], p["gateway_order_id"] = "other", "other"
					case "wrong_action":
						w["event_type"] = "future.event"
					case "event_action":
						w["action"] = "order.cancel"
					case "wrong_request":
						w["request_id"] = "other"
					case "wrong_idempotency":
						w["idempotency_key"] = "other"
					case "target_mirror":
						p["gateway_order_id"] = "other"
					case "missing_date":
						delete(p, "trade_date")
					case "different_intent":
						p["order_qty"] = 200
					}
				})
			}
			src.Outputs = []ledger.CurrentBaselineCommandOutput{r}
			o := outputObservations(t, outputCandidate(t, src))["command-output:output"]
			if o.Association != "unverified" || o.ObservedFact != "unverified" || len(o.Flags) == 0 {
				t.Fatal("unproven link accepted", o)
			}
		})
	}
}

func TestCurrentAccountBaselineCommandOutputDuplicatesAndBatch(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		src := &ledger.CurrentBaselineCommandSources{Archives: []ledger.CurrentBaselineCommandArchive{archivedCommand(t, "batch", "order.batch.submit", map[string]any{"account_id": "00030484", "orders": []any{commandPayload("a"), commandPayload("b")}})}}
		a := commandOutput(t, "first", "batch", "order.event", "filled", "a")
		b := a
		b.Archive.ArchiveID, b.Archive.EntryID = "duplicate", "201-0"
		if conflict {
			b.Archive.Body = strings.Replace(b.Archive.Body, `"order_qty":100`, `"order_qty":200`, 1)
		}
		// Reverse arrival order must not leave the first copy trusted on conflict.
		src.Outputs = []ledger.CurrentBaselineCommandOutput{b, a}
		c := outputCandidate(t, src)
		for _, o := range outputObservations(t, c) {
			if conflict && o.Association != "unverified" || !conflict && o.Association != "matched_target" {
				t.Fatal(o)
			}
			if !strings.Contains(strings.Join(o.Flags, ","), "repeated_output_observation") {
				t.Fatal(o)
			}
		}
		cmd := commandObservations(t, c)["command-archive:batch"]
		if len(cmd.Targets) != 2 || cmd.Targets[1].Association != "unrepresented" {
			t.Fatal("one child closed the batch", cmd)
		}
	}
}

func TestCurrentAccountBaselineCommandOutputRegistrationOnly(t *testing.T) {
	in := registrationIntent(t, "registered")
	r := ledger.SecuritiesCommandRecord{SecuritiesCommandIntent: in, ID: "registration-1", BodySHA256: digest([]byte(in.Body)), RegisteredAt: fixtureStart, State: "dispatch_unknown"}
	src := &ledger.CurrentBaselineCommandSources{Registrations: []ledger.SecuritiesCommandRecord{r}, Outputs: []ledger.CurrentBaselineCommandOutput{commandOutput(t, "reply", "registered", "reply", "accepted", "registered-gw")}}
	o := outputObservations(t, outputCandidate(t, src))["command-output:reply"]
	if o.Association != "matched_target" || len(o.CommandRecordIDs) != 1 || o.CommandRecordIDs[0] != "command-registration:registration-1" {
		t.Fatal(o)
	}
	if src.Registrations[0].State != "dispatch_unknown" {
		t.Fatal("reply rewrote publication uncertainty")
	}
}

func TestCurrentAccountBaselineCommandOutputLimits(t *testing.T) {
	for _, kind := range []string{"count", "bytes", "duplicate_id"} {
		s := fixtureSources(t, 0)
		s.TradeCommands = &ledger.CurrentBaselineCommandSources{Outputs: []ledger.CurrentBaselineCommandOutput{}}
		want := ledger.ErrCurrentBaselineLimit
		switch kind {
		case "count":
			s.TradeCommands.Outputs = make([]ledger.CurrentBaselineCommandOutput, 100001)
		case "bytes":
			s.TradeCommands.Outputs = append(s.TradeCommands.Outputs, ledger.CurrentBaselineCommandOutput{Archive: ledger.CurrentBaselineArchive{ArchiveID: "large", Body: strings.Repeat("x", 64<<20)}})
		case "duplicate_id":
			r := commandOutput(t, "same", "unknown", "reply", "accepted", "a")
			s.TradeCommands.Outputs = []ledger.CurrentBaselineCommandOutput{r, r}
			want = ledger.ErrCurrentBaselineInput
		}
		if _, err := Assemble(s, kind, fixtureStart); !errors.Is(err, want) {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	// Many separately observed outputs remain evidence, not one deduplicated row.
	src := &ledger.CurrentBaselineCommandSources{Outputs: []ledger.CurrentBaselineCommandOutput{}}
	for i := 0; i < 501; i++ {
		src.Outputs = append(src.Outputs, commandOutput(t, fmt.Sprint(i), "orphan", "reply", "accepted", "a"))
	}
	if len(outputObservations(t, outputCandidate(t, src))) != 501 {
		t.Fatal("output evidence truncated")
	}
}
