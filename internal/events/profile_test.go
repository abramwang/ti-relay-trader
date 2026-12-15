package events

import (
	"testing"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
)

func TestAccountEventsOwnershipAndReplay(t *testing.T) {
	const prefix = "relay:test:v1:huaxin:shared"
	a, b := NewHub(), NewHub()
	p := &profileEvents{accounts: map[string]accountFeed{
		"a": {prefix, a}, "b": {prefix, b},
	}}
	start, other := a.CurrentCursor(), b.CurrentCursor()
	event := func() Event {
		return FromLedgerChange(redisstream.LedgerChange{
			AccountIDs: []string{"a"}, Stream: prefix + ":reply", Role: "reply", LastStreamID: "1-0",
			CancelFailures: 1, CancelAttempts: 1, CancelFailureItems: []ledger.OrderCancelAttempt{
				{AccountID: "a", AttemptID: "attempt", GatewayOrderID: "ord", Status: "rejected", StreamKey: prefix + ":reply", StreamID: "1-0"},
			},
		})[0]
	}
	receive := func(e Event) bool {
		t.Helper()
		raw, err := encodePostgresEvent(e)
		if err != nil {
			t.Fatal(err)
		}
		return p.receive(raw)
	}
	for _, change := range []func(*Event){
		func(e *Event) { e.AccountIDs = nil },
		func(e *Event) { e.AccountIDs = []string{"a", "b"} },
		func(e *Event) { e.AccountIDs = []string{"b"} },
		func(e *Event) { e.AccountIDs = []string{"foreign"} },
		func(e *Event) { e.Stream = "relay:prod:v1:huaxin:shared:reply" },
		func(e *Event) { e.Type = TypeGap },
		func(e *Event) { e.Type = TypeOrderChanged },
		func(e *Event) { e.Source = "other" },
		func(e *Event) { e.Data.(map[string]any)["role"] = "event" },
		func(e *Event) {
			e.Data.(map[string]any)["cancel_attempt"].(map[string]any)["stream_key"] = prefix + ":event"
		},
	} {
		e := event()
		change(&e)
		if receive(e) {
			t.Fatalf("accepted invalid notification: %+v", e)
		}
	}
	if a.CurrentCursor() != start || !receive(event()) || !receive(event()) || b.CurrentCursor() != other {
		t.Fatal("unexpected event delivery")
	}
	_, replay, closeA := a.SubscribeFrom(t.Context(), Subscription{AccountID: "a"}, start)
	defer closeA()
	if len(replay.Events) != 1 || replay.Events[0].Type != TypeOrderCancelRejected {
		t.Fatal("expected a single deduplicated cancellation", replay)
	}
	ch, resume, closeB := b.SubscribeFrom(t.Context(), Subscription{AccountID: "b"}, start)
	defer closeB()
	if resume.Status != "gap" || !resume.ReconciliationRequired || len(resume.Events) != 0 {
		t.Fatal("other cursor resumed", resume)
	}
	p.gap("event_bridge_reconnected")
	select {
	case e := <-ch:
		if e.Type != TypeGap || len(e.AccountIDs) != 1 || e.AccountIDs[0] != "b" {
			t.Fatal("incorrect bridge gap", e)
		}
	default:
		t.Fatal("missing bridge gap")
	}
}
