package ledger

import (
	"context"
	"database/sql"
	"errors"
	"math/big"
	"testing"
)

// Use the parity fixture's two published children. Only this transaction
// models overlapping lifetimes; the actual v1 publisher remains serial.
func checkBasketUsage(t *testing.T, ctx context.Context, db *sql.DB, r ConditionalRegistration, first string) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(query string) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, query, r.Account); err != nil {
			t.Fatal(err)
		}
	}
	check := func(symbol, cash string, sold, open int64, busy bool) {
		t.Helper()
		r.Order.Symbol = symbol
		u, err := r.protectedUsage(ctx, tx, first)
		got, ok := new(big.Rat).SetString(u.cashDebit)
		want, valid := new(big.Rat).SetString(cash)
		if err != nil || !ok || !valid || got.Cmp(want) != 0 ||
			u.sellableDebit != sold || u.openOrders != open || u.securityOpen != busy {
			t.Fatalf("symbol %s: %+v, %v", symbol, u, err)
		}
	}
	deny := func(bad ConditionalRegistration, anchor string) {
		t.Helper()
		if _, err := bad.protectedUsage(ctx, tx, anchor); !errors.Is(err, ErrOrderCondition) {
			t.Fatal("unverified projection", err)
		}
	}
	deny(r, "999999")
	bad := r
	bad.Generation++
	deny(bad, first)
	bad = r
	bad.Session = "another"
	deny(bad, first)
	bad = r
	bad.Order.BasketID = "another"
	deny(bad, first)
	bad = r
	bad.Environment = "wrong"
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
	if err := tx.QueryRowContext(ctx, `SELECT command_id FROM securities_reservations WHERE account_id=$1 AND gateway_order_id='gw-S'`, r.Account).Scan(&second); err != nil {
		t.Fatal(err)
	}
	deny(r, second) // cannot skip the earlier working buy
	exec(`UPDATE orders SET status='partially_filled',leaves_qty=59,cum_filled_qty=41 WHERE account_id=$1`)
	check("510300", "124.5", 100, 2, true)
	exec(`UPDATE orders SET status='cancelled',is_terminal=true,leaves_qty=0,cancelled_qty=59,cum_filled_qty=41
 WHERE account_id=$1`)
	deny(r, first)
	exec(`INSERT INTO fills(account_id,fill_id,gateway_order_id,symbol,exchange,trade_side,price,qty,trade_date)
 SELECT account_id,'fill-'||gateway_order_id,gateway_order_id,symbol,exchange,trade_side,limit_price,41,trade_date
 FROM orders WHERE account_id=$1`)
	check("510300", "51.17", 41, 0, false)
	check("515300", "51.17", 0, 0, false)
}
