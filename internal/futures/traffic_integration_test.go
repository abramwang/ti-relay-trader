package futures

import (
	"errors"
	"testing"

	"ti-relay-trader/internal/traffic"
)

func TestAccountTrafficPublication(t *testing.T) {
	db, store, ctx := assessmentDB(t)
	v, e, target, a := assessmentFixture(t)
	scope := trafficScope(v.scope().Route)
	p := traffic.Policy{Limits: traffic.Limits{Daily: 1, Second: 20, CancelBP: 10000}}
	if err := scope.Save(ctx, db, p); err != nil {
		t.Fatal(err)
	}
	original := registerVector(t, store, ctx, v, e, "registered")
	f := &fakeQueryPublisher{}
	pub := func() (QueryPublication, error) {
		return store.publishTestTrade(ctx, v.scope(), original.CommandID, original.Original.MessageID, target, a, f)
	}
	if _, err := pub(); err != nil {
		t.Fatal(err)
	}
	state, err := scope.Snapshot(ctx, db)
	if err != nil || state.Counts == nil || state.Counts.Orders != 1 {
		t.Fatal(state, err)
	}
	if replay, err := pub(); err != nil || !replay.Replayed {
		t.Fatal(replay, err)
	}
	other := v
	other.Raw = string(editBody(t, []byte(v.Raw), func(m map[string]any) {
		m["message_id"], m["idempotency_key"] = "second-message", "second-idem"
		payload := m["payload"].(map[string]any)
		payload["gateway_order_id"], payload["client_order_id"] = "next-order", "next-client"
	}))
	next := registerVector(t, store, ctx, other, registrationEvidence(t, other), "registered")
	a.CommandSHA256 = commandDigest([]byte(other.Raw))
	a.AssessmentID = "other-assessment"
	if _, err = store.publishTestTrade(ctx, v.scope(), next.CommandID, next.Original.MessageID, target, a, f); !errors.Is(err, traffic.ErrBlocked) || f.appends.Load() != 1 {
		t.Fatal("shared account limit did not prevent publication", err, f.appends.Load())
	}
}
