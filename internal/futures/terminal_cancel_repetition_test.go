package futures

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestTerminalCancelRepetitionOriginalIntentAndScope(t *testing.T) {
	db, store, ctx := assessmentDB(t)
	v, _, target, _ := assessmentFixture(t)
	a := TerminalAccountConfig{Scope: v.scope(), SourceID: target.SourceID}
	var corruptID int64
	for i := 0; i < 110; i++ {
		name := fmt.Sprintf("cancel-repeat-%d", i)
		row := v
		row.Raw = string(editBody(t, []byte(v.Raw), func(m map[string]any) {
			m["message_id"], m["idempotency_key"] = name, name
			p := m["payload"].(map[string]any)
			p["gateway_order_id"], p["client_order_id"] = name+"-order", name+"-client"
			p["order_qty"], p["limit_price"] = 2, "3000"
			if i%2 == 0 {
				p["limit_price"] = "3000.000"
			}
			switch i {
			case 100:
				p["trade_side"] = "S"
			case 101:
				p["order_qty"] = 3
			case 102:
				p["limit_price"] = "3000.000000001"
			case 103:
				p["symbol"] = "rb2703"
			case 104:
				p["offset_type"] = "C"
			case 105:
				p["trade_date"] = "20260101"
			}
		}))
		parent := registerVector(t, store, ctx, row, registrationEvidence(t, row), "registered")
		binding := target
		binding.CounterSessionID = fmt.Sprintf("session-%d", i%2)
		if i == 105 {
			binding.TradeDate = "20260101"
		}
		if i == 106 {
			binding.SourceID = "another-source"
		}
		publish := func(id int64, action, state string) {
			t.Helper()
			var entry any = "1-0"
			if state != "published" {
				entry = nil
			}
			body, _ := json.Marshal(map[string]any{"target": binding})
			if _, err := db.ExecContext(ctx, `INSERT INTO futures_test_trade_publications(command_id,assessment_key,action,target_json,proof_json,state,entry_id,finished_at)
				VALUES($1,$2,$3,$4,'{}',$5,$6,CASE WHEN $5='attempted' THEN NULL ELSE clock_timestamp() END)`, id, name, action, body, state, entry); err != nil {
				t.Fatal(err)
			}
		}
		publish(parent.CommandID, "order.submit", "published")
		r := CancelExecutionRequest{name, a.Scope.Route.AccountID, name + "-order", binding.TradeDate}
		raw, evidence := buildServiceCancel(a.Scope, r, time.Now())
		cancel, err := store.Register(ctx, a.Scope, "cmd.trade", raw, evidence)
		if err != nil || cancel.Outcome != "registered" {
			t.Fatal(cancel, err)
		}
		if replay, err := store.Register(ctx, a.Scope, "cmd.trade", raw, evidence); err != nil || replay.Outcome != "replayed" {
			t.Fatal(replay, err)
		}
		state := "published"
		if i == 107 {
			state = "attempted"
		} else if i == 108 {
			state = "not_published"
		} else if i == 109 {
			continue
		}
		publish(cancel.CommandID, "order.cancel", state)
		if i == 0 {
			corruptID = cancel.CommandID
		}
	}
	for i := 0; i < 2; i++ {
		got := (&TerminalReader{db: db}).activity(ctx, a, &AdvertisedHeartbeat{TradeDate: &target.TradeDate})
		c := got.CancelRepetition
		if got.Error != "" || c == nil || c.Error != "" || *got.CancelCount != 105 || c.RepeatedCount != 99 || len(c.Groups) != 6 {
			t.Fatalf("bad cancel statistics: %+v / %+v", got, c)
		}
		g := c.Groups[5]
		if len(g.Cancels) != 100 || g.OrderQty != 2 || g.LimitPrice != "3000" || g.Cancels[0].CommandID <= g.Cancels[99].CommandID {
			t.Fatal(g)
		}
	}
	other := a
	other.Scope.Route.AccountID = "990000000002"
	if got := (&TerminalReader{db: db}).activity(ctx, other, &AdvertisedHeartbeat{TradeDate: &target.TradeDate}); got.Error != "" || len(got.CancelRepetition.Groups) != 0 {
		t.Fatal(got)
	}
	day := "20260101"
	if got := (&TerminalReader{db: db}).activity(ctx, a, &AdvertisedHeartbeat{TradeDate: &day}); got.Error != "" || got.CancelRepetition.RepeatedCount != 0 || len(got.CancelRepetition.Groups) != 1 {
		t.Fatal(got)
	}
	if _, err := db.ExecContext(ctx, `UPDATE futures_commands SET body_sha256='broken' WHERE command_id=$1`, corruptID); err != nil {
		t.Fatal(err)
	}
	got := (&TerminalReader{db: db}).activity(ctx, a, &AdvertisedHeartbeat{TradeDate: &target.TradeDate})
	if got.Error != "" || got.CancelRepetition.Error == "" || len(got.CancelRepetition.Groups) != 0 || *got.CancelCount != 105 {
		t.Fatal("bad duplicate evidence must not reset total publications", got)
	}
}

func TestTerminalCancelRepetitionMissingParentNotZero(t *testing.T) {
	f := cancelRejectionDB(t)
	c := f.register(t)
	f.publishFixture(t, c.CommandID, "published")
	got := (&TerminalReader{db: f.db}).activity(f.ctx, TerminalAccountConfig{Scope: c.Scope, SourceID: f.target.SourceID}, &AdvertisedHeartbeat{TradeDate: &f.target.TradeDate})
	if got.Error != "" || got.CancelRepetition == nil || got.CancelRepetition.Error == "" || *got.CancelCount != 1 {
		t.Fatal(got)
	}
}
