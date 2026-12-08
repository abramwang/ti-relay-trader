package futures

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestTerminalCloseRepetitionDurableScopeAndDecimals(t *testing.T) {
	db, store, ctx := assessmentDB(t)
	v, _, target, _ := assessmentFixture(t)
	a := TerminalAccountConfig{Scope: v.scope(), SourceID: target.SourceID}
	for i := 0; i < 110; i++ {
		row := v
		name := fmt.Sprintf("close-repeat-%d", i)
		row.Raw = string(editBody(t, []byte(v.Raw), func(m map[string]any) {
			m["message_id"], m["idempotency_key"] = name, name
			p := m["payload"].(map[string]any)
			p["gateway_order_id"], p["client_order_id"] = name+"-order", name+"-client"
			p["offset_type"], p["trade_side"], p["order_qty"], p["limit_price"] = "C", "S", 1, "3000"
			if i%2 == 0 {
				p["limit_price"] = "3000.000"
			}
			switch i {
			case 100:
				p["offset_type"] = "O"
			case 101:
				p["trade_side"] = "B"
			case 102:
				p["order_qty"] = 2
			case 103:
				p["limit_price"] = "3000.000000001"
			case 104:
				p["symbol"] = "rb2703"
			case 105:
				p["offset_type"] = "CT"
			case 106:
				p["trade_date"] = "20260101"
			}
		}))
		reg := registerVector(t, store, ctx, row, registrationEvidence(t, row), "registered")
		registerVector(t, store, ctx, row, RegistrationEvidence{}, "replayed")
		binding, state := target, "published"
		var entry any = "1-0"
		if i == 106 {
			binding.TradeDate = "20260101"
		}
		if i == 107 {
			binding.SourceID = "another-source"
		}
		if i == 108 {
			state, entry = "attempted", nil
		}
		if i == 109 {
			state, entry = "not_published", nil
		}
		raw, _ := json.Marshal(map[string]any{"target": binding})
		_, err := db.ExecContext(ctx, `INSERT INTO futures_test_trade_publications(command_id,assessment_key,action,target_json,proof_json,state,entry_id,finished_at)
			VALUES($1,$2,'order.submit',$3,'{}',$4,$5,CASE WHEN $4='attempted' THEN NULL ELSE clock_timestamp() END)`, reg.CommandID, name, raw, state, entry)
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		got := (&TerminalReader{db: db}).activity(ctx, a, &AdvertisedHeartbeat{TradeDate: &target.TradeDate})
		if got.Error != "" || got.CloseRepetition == nil || got.CloseRepetition.RepeatedCount != 99 || len(got.CloseRepetition.Groups) != 6 {
			t.Fatalf("incorrect repeated closes: %+v / %+v", got, got.CloseRepetition)
		}
		group := got.CloseRepetition.Groups[5]
		if len(group.Orders) != 100 || group.LimitPrice != "3000" || group.TradeSide != "S" || group.Orders[0].CommandID <= group.Orders[99].CommandID {
			t.Fatal(group)
		}
	}
	other := a
	other.Scope.Route.AccountID = "990000000002"
	if got := (&TerminalReader{db: db}).activity(ctx, other, &AdvertisedHeartbeat{TradeDate: &target.TradeDate}); got.Error != "" || len(got.CloseRepetition.Groups) != 0 {
		t.Fatal(got)
	}
	day := "20260101"
	if got := (&TerminalReader{db: db}).activity(ctx, a, &AdvertisedHeartbeat{TradeDate: &day}); got.Error != "" || got.CloseRepetition.RepeatedCount != 0 || len(got.CloseRepetition.Groups) != 1 {
		t.Fatal(got)
	}
	// Damaged retained intent must not turn into a false zero or duplicate.
	if _, err := db.ExecContext(ctx, `UPDATE futures_commands SET body_sha256='broken' WHERE idempotency_key='close-repeat-0'`); err != nil {
		t.Fatal(err)
	}
	if got := (&TerminalReader{db: db}).activity(ctx, a, &AdvertisedHeartbeat{TradeDate: &target.TradeDate}); got.Error == "" || got.CloseRepetition != nil {
		t.Fatal(got)
	}
}
