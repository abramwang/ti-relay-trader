package futures

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

func TestTerminalActivityDailyDurablePublications(t *testing.T) {
	db, store, ctx := assessmentDB(t)
	v, _, target, _ := assessmentFixture(t)
	a := TerminalAccountConfig{Scope: v.scope(), SourceID: target.SourceID}
	reader := &TerminalReader{db: db}
	h := &AdvertisedHeartbeat{TradeDate: &target.TradeDate}
	// More than a history page: no truncation to the visible 20/100 records.
	for i := 0; i < 105; i++ {
		row := v
		name := fmt.Sprintf("activity-%d", i)
		row.Raw = string(editBody(t, []byte(v.Raw), func(m map[string]any) {
			m["message_id"], m["idempotency_key"] = name, name
			p := m["payload"].(map[string]any)
			p["gateway_order_id"], p["client_order_id"] = name+"-order", name+"-client"
		}))
		reg := registerVector(t, store, ctx, row, registrationEvidence(t, row), "registered")
		registerVector(t, store, ctx, row, RegistrationEvidence{}, "replayed")
		if i == 104 { // Registered but never attempted is not a sent order.
			continue
		}
		binding := target
		binding.CounterSessionID = fmt.Sprintf("session-%d", i%2)
		state := "published"
		var entry any = "1-0"
		if i == 100 {
			state, entry = "attempted", nil
		} else if i == 101 {
			state, entry = "not_published", nil
		} else if i == 102 {
			binding.TradeDate = "20260101"
		} else if i == 103 {
			binding.SourceID = "another-source"
		}
		raw, _ := json.Marshal(map[string]any{"target": binding})
		_, err := db.ExecContext(ctx, `INSERT INTO futures_test_trade_publications(command_id,assessment_key,action,target_json,proof_json,state,entry_id,finished_at)
			VALUES($1,$2,'order.submit',$3,'{}',$4,$5,CASE WHEN $4='attempted' THEN NULL ELSE clock_timestamp() END)`, reg.CommandID, name, raw, state, entry)
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		got := reader.activity(ctx, a, h)
		if got.Error != "" || got.TradeDate != target.TradeDate || *got.SubmitCount != 100 || *got.CancelCount != 0 || *got.PublicationUnknown != 1 {
			t.Fatalf("incorrect durable counts: %+v", got)
		}
		reader = &TerminalReader{db: db} // Restart does not reset counters.
	}
	other := a
	other.Scope.Route.AccountID = "990000000002"
	if got := reader.activity(ctx, other, h); got.Error != "" || *got.SubmitCount != 0 {
		t.Fatal("foreign account leaked", got)
	}
	day := "20260102"
	if got := reader.activity(ctx, a, &AdvertisedHeartbeat{TradeDate: &day}); got.Error != "" || *got.SubmitCount != 0 || *got.PublicationUnknown != 0 {
		t.Fatal("previous trading day leaked", got)
	}
	got := reader.activity(ctx, a, nil)
	if got.Error != "" || got.DaySource != "last_publication" || got.TradeDate != "20260101" || *got.SubmitCount != 1 {
		t.Fatal("last-known day must be explicit", got)
	}
	if storedCount(t, db, "futures_test_trade_publications") != 104 {
		t.Fatal("observation wrote publications")
	}
}

func TestTerminalActivityCancelNotOrderOutcome(t *testing.T) {
	f := cancelRejectionDB(t)
	r := f.register(t)
	f.publishFixture(t, r.CommandID, "published")
	got := (&TerminalReader{db: f.db}).activity(f.ctx, TerminalAccountConfig{Scope: r.Scope, SourceID: f.target.SourceID}, &AdvertisedHeartbeat{TradeDate: &f.target.TradeDate})
	if got.Error != "" || *got.CancelCount != 1 || *got.SubmitCount != 0 {
		t.Fatal(got)
	}
}

func TestTerminalActivityUnavailableIsNotZero(t *testing.T) {
	db, _, ctx := assessmentDB(t)
	v, _, target, _ := assessmentFixture(t)
	a := TerminalAccountConfig{Scope: v.scope(), SourceID: target.SourceID}
	for _, got := range []*TerminalActivity{
		(&TerminalReader{}).activity(ctx, a, nil),
		(&TerminalReader{db: db}).activity(ctx, a, nil),
	} {
		if got.Error == "" || got.SubmitCount != nil || got.CancelCount != nil || got.PublicationUnknown != nil {
			t.Fatal(got)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if got := (&TerminalReader{db: db}).activity(cancelled, a, &AdvertisedHeartbeat{TradeDate: &target.TradeDate}); got.Error == "" || got.SubmitCount != nil {
		t.Fatal(got)
	}
}
