package ledger

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/trading"
)

// Use separate schemas even for identical account/order keys. Publication
// below records a synthetic stream ID in PG only; there is no Redis sender.
func TestCurrentAccountBaselineConditionalParity(t *testing.T) {
	for _, tc := range []struct{ env, schema string }{
		{"test", "v72"}, {"test", "v73"}, {"test", "rollback"},
		{"production", "v72"}, {"production", "v73"}, {"production", "rollback"},
	} {
		t.Run(tc.env+"/"+tc.schema, func(t *testing.T) {
			env, schema := tc.env, tc.schema
			db, ctx := baselineRevisionDatabase(t)
			files, err := os.ReadDir("../../migrations/postgres")
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				name := file.Name()
				if name < "000054" || name >= "000074" || (schema == "v72" && name >= "000073") || !strings.HasSuffix(name, ".up.sql") {
					continue
				}
				raw, err := os.ReadFile("../../migrations/postgres/" + name)
				if err != nil {
					t.Fatal(err)
				}
				execRevision(t, ctx, db, string(raw))
			}
			if schema == "rollback" {
				down, err := os.ReadFile("../../migrations/postgres/000073_securities_snapshot_revision.down.sql")
				if err != nil {
					t.Fatal(err)
				}
				execRevision(t, ctx, db, string(down))
			}
			var name, day string
			if err := db.QueryRowContext(ctx, `SELECT current_database(),(clock_timestamp() AT TIME ZONE 'Asia/Shanghai')::date::text`).Scan(&name, &day); err != nil {
				t.Fatal(err)
			}
			const id = "00011122"
			repo := NewRepository(db)
			stream := "relay:test:v1:huaxin:" + id + ":cmd.trade"
			store, err := repo.SecuritiesCommandStore(name)
			binding := strings.Repeat("a", 64)
			if env == "production" {
				stream = strings.Replace(stream, ":test:", ":prod:", 1)
				store, err = repo.ProductionSecuritiesCommandStore(name, map[string]SecuritiesProductionRoute{id: {StreamKey: stream, BindingSHA256: binding}})
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := repo.UpsertAccount(ctx, trading.Account{AccountID: id, BrokerID: "huaxin", Status: trading.AccountStatusEnabled, Enabled: true, TradingEnabled: true, Simulated: env == "test"}); err != nil {
				t.Fatal(err)
			}
			execRevision(t, ctx, db, `INSERT INTO performance_fee_rules
   (rule_id,account_id,version,status,effective_from,market,instrument_type,business_type,trade_side,commission_rate,minimum_commission)
   VALUES ('buy',$1,1,'active',current_date-2,'SH','etf','S','B',0.00005,0.1),
    ('sell',$1,2,'active',current_date-2,'SH','etf','S','S',0.00005,0.1)`, id)
			now := time.Now().UTC()
			generation := int64(1)
			scope := CurrentBaselineScope{Environment: env, AccountID: id, BrokerID: "huaxin", GatewayID: id,
				TradeDate: strings.ReplaceAll(day, "-", ""), CounterSessionID: "login", ConnectionGeneration: &generation}
			var parent string
			for _, side := range []string{"B", "S"} {
				key := "key-" + side
				o := trading.Order{AccountID: id, TradeDate: day, TradeSide: trading.TradeSide(side), Symbol: "515300", Exchange: "SH", OffsetType: "O", BusinessType: "S",
					GatewayOrderID: "gw-" + side, ClientOrderID: "gw-" + side, IdempotencyKey: key, OriginMessageID: "msg-" + side, RequestID: "req-" + side, BasketID: "basket",
					OrderQty: 100, LeavesQty: 100, LimitPrice: 1.243, Status: trading.OrderStatusCreated, GatewayStatus: trading.GatewayStatusAccepted, CreatedAt: now, LastUpdatedAt: now}
				if side == "S" {
					o.Symbol = "510300"
				}
				payload := trading.SubmitOrderRequest{AccountID: id, TradeDate: day, TradeSide: o.TradeSide, Symbol: o.Symbol, Exchange: o.Exchange, OffsetType: o.OffsetType, BusinessType: o.BusinessType,
					GatewayOrderID: o.GatewayOrderID, ClientOrderID: o.ClientOrderID, IdempotencyKey: key, BasketID: o.BasketID, Qty: o.OrderQty, Price: o.LimitPrice}
				raw, err := json.Marshal(map[string]any{"protocol": "relay.stream.v1", "message_type": "command", "action": "order.submit", "sent_at": now,
					"message_id": o.OriginMessageID, "idempotency_key": key, "request_id": o.RequestID, "payload": payload})
				if err != nil {
					t.Fatal(err)
				}
				in := SecuritiesCommandIntent{Environment: env, AccountID: id, StreamKey: stream, Action: "order.submit", MessageID: o.OriginMessageID, IdempotencyKey: key, Body: string(raw)}
				rev := revisionNow(t, ctx, db, id)
				proof := ConditionalRegistration{Environment: env, GatewayID: id, Account: id, Request: payload, Order: o, Revision: rev, ValidUntil: now.Add(time.Minute), Session: "login", Generation: 1,
					Day: day, CashAvailable: "125", Sellable: 100, InstrumentType: "etf",
					Condition: OrderCondition{LedgerRevision: rev.AccountRevision, BaselineID: "ab", PolicyRevision: 1, FeeRuleID: "buy", FeeRuleVersion: 1, ParentCommandID: parent}}
				deny := func(bad ConditionalRegistration, want error) {
					t.Helper()
					if _, created, e := store.RegisterConditional(ctx, in, &bad); created || !errors.Is(e, want) {
						t.Fatal("unexpected admission", created, e)
					}
				}
				if side == "B" {
					if env == "production" {
						deny(proof, ErrLedgerCaptureBinding)
						if _, e := store.LookupConditional(ctx, id, key); !errors.Is(e, ErrLedgerCaptureBinding) {
							t.Fatal(e)
						}
						execRevision(t, ctx, db, "INSERT INTO securities_production_publishers VALUES ($1,$2,$3)", id, stream, binding)
					}
					if _, e := store.LookupConditional(ctx, id, key); !errors.Is(e, ErrSecuritiesCommandNotFound) {
						t.Fatal("clean miss", e)
					}
					execRevision(t, ctx, db, "ALTER TABLE securities_command_intents DISABLE TRIGGER securities_command_immutable")
					if _, e := store.LookupConditional(ctx, id, key); !errors.Is(e, ErrCurrentBaselineTracking) {
						t.Fatal("unprotected miss", e)
					}
					execRevision(t, ctx, db, "ALTER TABLE securities_command_intents ENABLE TRIGGER securities_command_immutable")
					// Only the configured account's own policy applies.
					execRevision(t, ctx, db, `INSERT INTO order_traffic_settings(scope,daily,per_second,cancel_bp,paused)
      VALUES ('securities:'||$1||':'||$2,20,20,10000,true)`, map[string]string{"production": "test", "test": "production"}[env], id)
					deny(proof, ErrOrderCondition)
					execRevision(t, ctx, db, `INSERT INTO order_traffic_settings(scope,daily,per_second,cancel_bp) VALUES ($1,20,20,10000)`, "securities:"+env+":"+id)
					bad := proof
					bad.CashAvailable = "124.30"
					deny(bad, ErrOrderCondition)
				} else {
					proof.Condition.FeeRuleID, proof.Condition.FeeRuleVersion = "sell", 2
					bad := proof
					bad.Sellable = 99
					deny(bad, ErrOrderCondition)
					bad = proof
					bad.Condition.ParentCommandID = ""
					deny(bad, ErrOrderCondition)
				}
				bad := proof
				bad.Environment = map[string]string{"production": "test", "test": "production"}[env]
				deny(bad, ErrLedgerCaptureBinding)
				bad = proof
				bad.GatewayID = "other"
				deny(bad, ErrLedgerCaptureBinding)
				bad = proof
				bad.Request.Symbol = "510500"
				deny(bad, ErrOrderCondition)
				bad = proof
				bad.Order.LimitPrice = 1
				deny(bad, ErrOrderCondition)
				record, created, err := store.RegisterConditional(ctx, in, &proof)
				if err != nil || !created {
					t.Fatal("registration", side, err)
				}
				if err = store.Claim(ctx, record); err != nil {
					t.Fatal(err)
				}
				if err = store.Claim(ctx, record); !errors.Is(err, ErrSecuritiesCommandUncertain) {
					t.Fatal(err)
				}
				receipt, err := store.LookupConditional(ctx, id, key)
				if err != nil || receipt.Reservation.State != "unresolved" || receipt.Publication != "dispatch_unknown" || receipt.Order != payload {
					t.Fatal(receipt, err)
				}
				checkExposure := func(unconfirmed int64) {
					t.Helper()
					if err := CheckReservedOrder(ctx, db, id); !errors.Is(err, ErrOrderCondition) {
						t.Fatal("serial admission no longer blocked", err)
					}
					u, err := readAccountUsage(ctx, db, scope, record.ID)
					s := u.securities[o.Symbol+".SH"]
					if err != nil || u.openOrders != 1 || s.openOrders != 1 ||
						u.unconfirmedOrders != unconfirmed || s.unconfirmedOrders != unconfirmed ||
						side == "B" && strings.TrimRight(u.cashDebit, "0") != "124.4" ||
						side == "S" && s.sellableDebit != o.OrderQty {
						t.Fatal("unexpected original order exposure", u, err)
					}
				}
				checkExposure(1)
				if err = store.Complete(ctx, record, record.ID+"-0"); err != nil {
					t.Fatal(err)
				}
				if err = store.Complete(ctx, record, record.ID+"-0"); err != nil {
					t.Fatal("identical publication", err)
				}
				if err = store.Complete(ctx, record, record.ID+"-1"); !errors.Is(err, ErrSecuritiesCommandConflict) {
					t.Fatal("changed publication", err)
				}
				checkExposure(0)
				receipt, err = store.LookupConditional(ctx, id, key)
				if err != nil || receipt.StreamKey != stream || receipt.Reservation.State != "held" || receipt.Condition != proof.Condition ||
					side == "B" && (receipt.Reservation.Resource != "cash" || strings.TrimRight(receipt.Reservation.Amount, "0") != "124.4") ||
					side == "S" && (receipt.Reservation.Resource != "sellable_qty" || receipt.Reservation.Amount != "100") {
					t.Fatal(receipt, err)
				}
				// Deliberately reuse the submit key in the separate cancel action.
				if _, e := store.LookupCancel(ctx, id, key); !errors.Is(e, ErrSecuritiesCommandNotFound) {
					t.Fatal("submit satisfied cancel lookup", e)
				}
				cancel := trading.CancelOrderRequest{AccountID: id, GatewayOrderID: o.GatewayOrderID, CancelID: "attempt-" + side, IdempotencyKey: key}
				raw, err = json.Marshal(map[string]any{"protocol": "relay.stream.v1", "message_type": "command", "action": "order.cancel", "sent_at": now,
					"message_id": "cancel-" + side, "request_id": "cancel-req-" + side, "idempotency_key": key, "payload": cancel})
				if err != nil {
					t.Fatal(err)
				}
				in.Action, in.MessageID, in.Body = "order.cancel", "cancel-"+side, string(raw)
				c, created, err := store.Register(ctx, in)
				if err != nil || !created {
					t.Fatal("cancel registration", err)
				}
				if original, again, e := store.Register(ctx, in); e != nil || again || original.ID != c.ID || original.Body != c.Body {
					t.Fatal("cancel replay", again, e)
				}
				alias := in
				alias.MessageID = record.MessageID
				var envelope map[string]json.RawMessage
				if err = json.Unmarshal(raw, &envelope); err != nil {
					t.Fatal(err)
				}
				envelope["message_id"], _ = json.Marshal(alias.MessageID)
				other, err := json.Marshal(envelope)
				if err != nil {
					t.Fatal(err)
				}
				alias.Body = string(other)
				if _, again, e := store.Register(ctx, alias); again || !errors.Is(e, ErrSecuritiesCommandConflict) {
					t.Fatal("cancel borrowed the submit message ID", again, e)
				}
				for _, claim := range []bool{false, true} {
					if claim {
						if err := store.Claim(ctx, c); err != nil {
							t.Fatal(err)
						}
					}
					if _, e := store.LookupCancel(ctx, id, key); !errors.Is(e, ErrSecuritiesCommandUncertain) {
						t.Fatal("unconfirmed cancel treated as published", claim, e)
					}
				}
				checkExposure(1)
				if err := store.Complete(ctx, c, c.ID+"-0"); err != nil {
					t.Fatal(err)
				}
				checkExposure(0)
				pub, err := store.LookupCancel(ctx, id, key)
				if err != nil || pub.CommandID != c.ID || pub.MessageID != c.MessageID || pub.StreamKey != stream ||
					pub.SubmitCommandID != record.ID || pub.Order.TradeDate != day || pub.Order.GatewayOrderID != o.GatewayOrderID ||
					pub.CancelID != cancel.CancelID || pub.Publication != "published" || !pub.Replayed {
					t.Fatal(pub, err)
				}
				execRevision(t, ctx, db, `UPDATE orders SET status='cancelled',is_terminal=true,leaves_qty=0,cancelled_qty=order_qty WHERE account_id=$1 AND gateway_order_id=$2`, id, o.GatewayOrderID)
				if next, err := store.LookupCancel(ctx, id, key); err != nil || next != pub {
					t.Fatal("original publication changed", next, err)
				}
				receipt, err = store.LookupConditional(ctx, id, key)
				if err != nil || receipt.Reservation.State != "released" {
					t.Fatal(receipt, err)
				}
				if side == "S" {
					t.Run("account_usage", func(t *testing.T) {
						checkAccountUsage(t, ctx, db, scope, parent)
					})
					t.Run("independent_sources", func(t *testing.T) {
						checkIndependentSources(t, ctx, db, store, scope, proof, parent)
					})
				}
				parent = record.ID
			}
		})
	}
}
