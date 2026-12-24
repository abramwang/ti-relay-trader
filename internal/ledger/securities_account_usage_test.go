package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"testing"
)

// Use the parity fixture's two published children. Only this transaction
// models overlapping lifetimes; the actual v1 publisher remains serial.
func checkAccountUsage(t *testing.T, ctx context.Context, db *sql.DB, scope CurrentBaselineScope, first string) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(query string) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, query, scope.AccountID); err != nil {
			t.Fatal(err)
		}
	}
	check := func(symbol, cash string, sold, open int64, busy bool) {
		t.Helper()
		u, err := readAccountUsage(ctx, tx, scope, first)
		s, found := u.securities[symbol+".SH"]
		got, ok := new(big.Rat).SetString(u.cashDebit)
		want, valid := new(big.Rat).SetString(cash)
		if err != nil || !ok || !valid || got.Cmp(want) != 0 ||
			!found || s.sellableDebit != sold || u.openOrders != open || (s.openOrders > 0) != busy {
			t.Fatalf("symbol %s: %+v, %v", symbol, u, err)
		}
	}
	deny := func(bad CurrentBaselineScope, anchor string) {
		t.Helper()
		if _, err := readAccountUsage(ctx, tx, bad, anchor); !errors.Is(err, ErrOrderCondition) {
			t.Fatal("unverified projection", err)
		}
	}
	deny(scope, "999999")
	bad := scope
	next := *scope.ConnectionGeneration + 1
	bad.ConnectionGeneration = &next
	deny(bad, first)
	bad = scope
	bad.CounterSessionID = "another"
	deny(bad, first)
	bad = scope
	bad.GatewayID = "another"
	deny(bad, first)
	bad = scope
	bad.Environment = map[string]string{"production": "test", "test": "production"}[scope.Environment]
	deny(bad, first)
	check("510300", "0", 0, 0, false)
	exec(`UPDATE orders SET status='working',is_terminal=false,leaves_qty=order_qty,cancelled_qty=0
 WHERE account_id=$1 AND gateway_order_id='gw-B'`)
	check("510300", "124.4", 0, 1, false)
	check("515300", "124.4", 0, 1, true)
	exec(`UPDATE orders SET status='working',is_terminal=false,leaves_qty=order_qty,cancelled_qty=0
 WHERE account_id=$1 AND gateway_order_id='gw-S'`)
	check("510300", "124.5", 100, 2, true)
	check("515300", "124.5", 0, 2, true)
	var second string
	if err := tx.QueryRowContext(ctx, `SELECT command_id FROM securities_reservations WHERE account_id=$1 AND gateway_order_id='gw-S'`, scope.AccountID).Scan(&second); err != nil {
		t.Fatal(err)
	}
	deny(scope, second) // cannot skip the earlier working buy
	exec(`UPDATE orders SET status='partially_filled',leaves_qty=59,cum_filled_qty=41 WHERE account_id=$1`)
	check("510300", "124.5", 100, 2, true)
	exec(`UPDATE orders SET status='cancelled',is_terminal=true,leaves_qty=0,cancelled_qty=59,cum_filled_qty=41
 WHERE account_id=$1`)
	deny(scope, first)
	exec(`INSERT INTO fills(account_id,fill_id,gateway_order_id,symbol,exchange,trade_side,price,qty,trade_date)
 SELECT account_id,'fill-'||gateway_order_id,gateway_order_id,symbol,exchange,trade_side,limit_price,41,trade_date
 FROM orders WHERE account_id=$1`)
	check("510300", "51.17", 41, 0, false)
	check("515300", "51.17", 0, 0, false)
}

func checkIndependentSources(t *testing.T, ctx context.Context, db *sql.DB, store *SecuritiesCommandStore, scope CurrentBaselineScope, proof ConditionalRegistration, first string) {
	t.Helper()
	makeIntent := func(key, basket string) SecuritiesCommandIntent {
		t.Helper()
		o, p := &proof.Order, &proof.Request
		o.BasketID, p.BasketID = basket, basket
		o.GatewayOrderID, p.GatewayOrderID = key, key
		o.ClientOrderID, p.ClientOrderID = key, key
		o.IdempotencyKey, p.IdempotencyKey = key, key
		o.OriginMessageID, o.RequestID = "msg-"+key, "req-"+key
		body, err := json.Marshal(map[string]any{"protocol": "relay.stream.v1", "message_type": "command",
			"action": "order.submit", "sent_at": o.CreatedAt, "payload": p, "message_id": o.OriginMessageID,
			"idempotency_key": key, "request_id": o.RequestID})
		if err != nil {
			t.Fatal(err)
		}
		return SecuritiesCommandIntent{Environment: scope.Environment, AccountID: scope.AccountID,
			StreamKey: currentBaselineStreamPrefix(scope) + ":cmd.trade", Action: "order.submit", MessageID: o.OriginMessageID,
			IdempotencyKey: key, Body: string(body)}
	}
	proof.Revision = revisionNow(t, ctx, db, scope.AccountID)
	proof.Condition.LedgerRevision = proof.Revision.AccountRevision
	proof.Condition.ParentCommandID = ""
	in := makeIntent("other-sell", "independent")
	rec, created, err := store.RegisterConditional(ctx, in, &proof)
	if err != nil || !created {
		t.Fatal("second basket", err)
	}
	if err := store.Claim(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if err := store.Complete(ctx, rec, rec.ID+"-0"); err != nil {
		t.Fatal(err)
	}
	u, err := readAccountUsage(ctx, db, scope, first)
	if err != nil || u.openOrders != 1 || u.securities["510300.SH"].sellableDebit != 100 {
		t.Fatal("different basket omitted", u, err)
	}
	// Model overlapping sells of the same security from separate baskets.
	execRevision(t, ctx, db, `UPDATE orders SET status='working',is_terminal=false,leaves_qty=order_qty,cancelled_qty=0
 WHERE account_id=$1 AND gateway_order_id='gw-S'`, scope.AccountID)
	u, err = readAccountUsage(ctx, db, scope, first)
	if err != nil || u.openOrders != 2 || u.securities["510300.SH"] != (securityUsage{sellableDebit: 200, openOrders: 2}) {
		t.Fatal("sells did not share the account's inventory", u, err)
	}
	// An ordinary unreserved submit cannot be treated as zero consumption.
	if _, created, err := store.Register(ctx, makeIntent("manual", "")); err != nil || !created {
		t.Fatal("ordinary submit", err)
	}
	if _, err := readAccountUsage(ctx, db, scope, first); !errors.Is(err, ErrOrderCondition) {
		t.Fatal("ordinary submit omitted", err)
	}
}
