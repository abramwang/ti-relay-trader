package futures

import (
	"encoding/json"
	"testing"
)

func localFillFixture(t *testing.T, f projectionFixture) []byte {
	t.Helper()
	o := f.command.Original.Orders[0]
	payload := editBody(t, tradeFixture(t, "fill"), func(p map[string]any) {
		p["account_id"], p["gateway_order_id"], p["client_order_id"] = o.AccountID, o.GatewayOrderID, o.ClientOrderID
		p["counter_session_id"], p["trade_date"] = f.target.CounterSessionID, f.target.TradeDate
		p["symbol"], p["exchange"], p["qty"], p["price"] = o.Symbol, o.Exchange, 1, string(o.LimitPrice)
		p["trade_side"], p["offset_type"], p["hedge_type"] = o.TradeSide, o.OffsetType, o.HedgeType
		p["product_type"], p["schema_version"] = "futures", "ctp.f0.draft.2"
		p["fee"], p["fee_complete"] = nil, false
		p["native_ids"] = map[string]any{"broker_id": f.command.Scope.NativeBrokerID, "investor_id": f.command.Scope.InvestorID, "user_id": f.command.Scope.UserID, "order_ref": "000000001", "order_sys_id": "00000123", "trade_id": "0000451"}
		p["fill_id"] = nativeFillIdentityV2(TradeScope{f.command.Scope.Route, f.command.Scope.NativeBrokerID, f.command.Scope.InvestorID, f.target.TradeDate}, o.Exchange, "0000451", "00000123", o.TradeSide)
	})
	return editBody(t, f.raw, func(m map[string]any) {
		m["event_type"], m["message_id"] = "fill.event", "synthetic-local-fill"
		m["payload"] = json.RawMessage(payload)
	})
}

func TestTerminalLiveOrdersAndFills(t *testing.T) {
	f := newProjectionFixture(t)
	r := &TerminalReader{db: f.db}
	a := TerminalAccountConfig{Scope: f.command.Scope, SourceID: f.target.SourceID}
	fill := localFillFixture(t, f)
	f.capture(t, "0-0", "1-0", fill) // A real fill need not wait for an order event.
	f.capture(t, "1-0", "2-0", fill)
	view, err := r.localEventRows(f.ctx, a)
	if err != nil || len(view.fills) != 1 || len(view.orders) != 0 || view.fills[0].Fee != nil || view.fills[0].FeeComplete {
		t.Fatal(view, err)
	}
	f.capture(t, "2-0", "3-0", f.raw)
	filled := editBody(t, f.raw, func(m map[string]any) {
		m["message_id"] = "filled"
		p := m["payload"].(map[string]any)
		p["gateway_status"], p["cum_filled_qty"], p["leaves_qty"] = "filled", 1, 0
	})
	f.capture(t, "3-0", "4-0", filled)
	f.capture(t, "4-0", "5-0", f.raw) // Late working must not undo filled.
	view, err = r.localEventRows(f.ctx, a)
	if err != nil || len(view.orders) != 1 || view.orders[0].GatewayStatus != "filled" || len(view.fills) != 1 {
		t.Fatal(view, err)
	}
	f.capture(t, "5-0", "6-0", editBody(t, fill, func(m map[string]any) { m["payload"].(map[string]any)["price"] = "9999" }))
	if _, err = r.localEventRows(f.ctx, a); err == nil {
		t.Fatal("conflicting fill silently overwritten")
	}
}

func TestTerminalLocalRejectionRetainsBrokerError(t *testing.T) {
	f := newProjectionFixture(t)
	raw := editBody(t, f.raw, func(m map[string]any) {
		p := m["payload"].(map[string]any)
		p["gateway_status"], p["cum_filled_qty"], p["leaves_qty"] = "rejected", 0, 0
		p["reject_code"], p["reject_message"] = "31", "CTP:资金不足，约缺少资金[20.00]"
	})
	f.capture(t, "0-0", "1-0", raw)
	f.capture(t, "1-0", "2-0", raw)
	view, err := (&TerminalReader{db: f.db}).localEventRows(f.ctx, TerminalAccountConfig{Scope: f.command.Scope, SourceID: f.target.SourceID})
	if err != nil || len(view.orders) != 1 || len(view.fills) != 0 {
		t.Fatal(view, err)
	}
	o := view.orders[0]
	if o.GatewayStatus != "rejected" || o.RejectCode == nil || *o.RejectCode != "31" || o.RejectMessage == nil || *o.RejectMessage != "CTP:资金不足，约缺少资金[20.00]" {
		t.Fatal("broker rejection lost or rewritten", o)
	}
}

func TestTerminalLocalRejectionRetainsNativeStatusWithoutChangingWire(t *testing.T) {
	f := newProjectionFixture(t)
	e := diagnosticEvent(t, "50077:已撤单报单被拒绝DCE:资金不够")
	var native map[string]json.RawMessage
	if err := json.Unmarshal(e.Raw, &native); err != nil {
		t.Fatal(err)
	}
	raw := editBody(t, f.raw, func(m map[string]any) {
		p := m["payload"].(map[string]any)
		p["gateway_status"], p["cum_filled_qty"], p["leaves_qty"] = "rejected", 0, 0
		p["reject_code"], p["reject_message"] = nil, nil
		m["adapter_context"] = native["adapter_context"]
	})
	f.capture(t, "0-0", "1-0", raw)
	f.capture(t, "1-0", "2-0", raw)
	view, err := (&TerminalReader{db: f.db}).localEventRows(f.ctx, TerminalAccountConfig{Scope: f.command.Scope, SourceID: f.target.SourceID})
	if err != nil || len(view.orders) != 1 || len(view.diagnostics) != 1 {
		t.Fatal(view, err)
	}
	d := view.diagnostics[0]
	if d.EmbeddedCode == nil || *d.EmbeddedCode != "50077" || d.StreamEntryID != "2-0" || d.EventMessageID == "" || d.GatewayOrderID != view.orders[0].GatewayOrderID {
		t.Fatal(d)
	}
	if view.orders[0].RejectCode != nil || view.orders[0].RejectMessage != nil {
		t.Fatal("standard wire changed")
	}
}

func TestTerminalLocalFillRejectsUnpublishedOrWrongSession(t *testing.T) {
	for _, mode := range []string{"unpublished", "session", "intent", "source"} {
		t.Run(mode, func(t *testing.T) {
			f := newProjectionFixture(t)
			raw := localFillFixture(t, f)
			a := TerminalAccountConfig{Scope: f.command.Scope, SourceID: f.target.SourceID}
			switch mode {
			case "unpublished":
				if _, err := f.db.ExecContext(f.ctx, `UPDATE futures_test_trade_publications SET state='attempted',entry_id=NULL,finished_at=NULL`); err != nil {
					t.Fatal(err)
				}
			case "source":
				a.SourceID = "other"
			case "session":
				raw = editBody(t, raw, func(m map[string]any) { m["payload"].(map[string]any)["counter_session_id"] = "other" })
			case "intent":
				raw = editBody(t, raw, func(m map[string]any) { m["payload"].(map[string]any)["gateway_order_id"] = "other" })
			}
			f.capture(t, "0-0", "1-0", raw)
			view, err := (&TerminalReader{db: f.db}).localEventRows(f.ctx, a)
			if mode == "unpublished" {
				if err != nil || len(view.fills) != 0 {
					t.Fatal(view, err)
				}
			} else if err == nil {
				t.Fatal("untrusted fill accepted")
			}
		})
	}
}
