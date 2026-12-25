package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/trading"
)

// Use the parity fixture's two published children. Only this transaction
// models overlapping lifetimes for the explicit serial contract.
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
	// A partial buy releases only the unexecuted principal. Keep the
	// original fee, round up to cents and do not credit price improvement.
	index := ReservationIndex{account: scope.AccountID, environment: scope.Environment, day: scope.TradeDate,
		session: scope.CounterSessionID, generation: *scope.ConnectionGeneration, last: "gw-B"}
	if err := tx.QueryRowContext(ctx, `SELECT coalesce((to_jsonb(v)->>'exposure_changes')::bigint,0)
		FROM account_baseline_revisions v WHERE account_id=$1`, scope.AccountID).Scan(&index.exposureChanges); err != nil {
		t.Fatal(err)
	}
	if index.exposureChanges > 0 {
		index.usage, err = readAccountUsage(ctx, tx, scope, first)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, "SAVEPOINT partial_buy"); err != nil {
			t.Fatal(err)
		}
		exec(`UPDATE orders SET is_terminal=true,status='cancelled',cum_filled_qty=41,leaves_qty=0,cancelled_qty=59
			WHERE account_id=$1 AND gateway_order_id='gw-B'`)
		exec(`INSERT INTO fills(account_id,fill_id,gateway_order_id,symbol,exchange,trade_side,price,qty,trade_date)
			SELECT account_id,'buy-'||n,gateway_order_id,symbol,exchange,trade_side,limit_price-0.01,n,trade_date
			FROM orders CROSS JOIN (VALUES(20),(21)) x(n) WHERE account_id=$1 AND gateway_order_id='gw-B'`)
		rev, err := readCurrentBaselineRevision(ctx, tx, scope.AccountID)
		if err != nil {
			t.Fatal(err)
		}
		c, err := index.lastClosure(ctx, tx, rev)
		if err != nil || c == nil {
			t.Fatal("partial buy", err)
		}
		check("515300", "51.07", 0, 0, false)
		value, ok := new(big.Rat).SetString(c.usage.cashDebit)
		if !ok || value.Cmp(big.NewRat(5107, 100)) != 0 || c.usage.openOrders != 0 || index.usage.openOrders != 1 {
			t.Fatal("partial buy projection", c.usage)
		}
		if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT partial_buy"); err != nil {
			t.Fatal(err)
		}
	}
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

func checkTrafficArchive(t *testing.T, ctx context.Context, db *sql.DB, scope CurrentBaselineScope, day string) {
	t.Helper()
	stream := currentBaselineStreamPrefix(scope) + ":cmd.trade"
	for _, tc := range []struct {
		name, key, account, role, parseError string
	}{
		{"wrong_owner", stream, "00099999", "cmd.trade", ""},
		{"missing_owner", stream, "", "cmd.trade", ""},
		{"wrong_role", stream, scope.AccountID, "cmd.query", ""},
		{"malformed_history", "legacy:cmd.trade", scope.AccountID, "cmd.trade", "invalid body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, "SET LOCAL plan_cache_mode=force_generic_plan"); err != nil {
				t.Fatal(err)
			}
			q := TestReceiptQuery{ProfileReview: &ProfileReview{tx: tx}, stream: currentBaselineStreamPrefix(scope) + ":cmd.query", account: scope.AccountID}
			if v, err := q.OrderTraffic(ctx, day); err != nil || !v.Complete {
				t.Fatal("clean traffic", err, v)
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO raw_stream_messages
				(stream_key,stream_id,account_id,stream_role,direction,action,parse_error,received_at)
				VALUES ($1,'119-0',nullif($2,''),$3,'in','order.submit',nullif($4,''),now()-interval '7 days')`,
				tc.key, tc.account, tc.role, tc.parseError)
			if err != nil {
				t.Fatal(err)
			}
			v, err := q.OrderTraffic(ctx, day)
			if err != nil || v.Complete || v.Remaining != nil || !reflect.DeepEqual(v.Reasons, []string{"traffic_archive_incomplete"}) {
				t.Fatal("archive exception", err, v)
			}
		})
	}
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
	proof.Condition.ParentCommandID = ""
	proof.Condition.BaselineID = "shared-sellable"
	basis := revisionNow(t, ctx, db, scope.AccountID)
	proof.AccountBasis = &basis
	proof.BasisValidUntil = proof.ValidUntil
	proof.Sellable = 400
	proof.StartingSellable = map[string]int64{"510300.SH": 400}
	var view TrafficView
	observe := func() {
		t.Helper()
		if scope.Environment != "test" {
			return
		}
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		q := TestReceiptQuery{ProfileReview: &ProfileReview{tx: tx}, stream: currentBaselineStreamPrefix(scope) + ":cmd.query", account: scope.AccountID}
		full, err := q.OrderTraffic(ctx, proof.Day)
		if err != nil || !full.Complete {
			t.Fatal("full traffic", err, full)
		}
		for read := 0; read < 2; read++ {
			display, err := q.ViewTraffic(ctx, proof.Day, proof.Session, proof.Generation, &view)
			if err != nil || !reflect.DeepEqual(full, display) {
				t.Fatal("traffic view diverged", read, err, full, display)
			}
		}
		indexed, err := q.SubmissionTraffic(ctx, proof.Day, &proof)
		if err != nil || !reflect.DeepEqual(full, indexed) {
			t.Fatal("traffic diverged", err, full, indexed)
		}
		if i := proof.Previous; i != nil {
			actual, e := readAccountUsage(ctx, tx, scope, i.first)
			if e != nil || actual.openOrders != i.usage.openOrders || !reflect.DeepEqual(i.usage.securities, actual.securities) {
				t.Fatal("usage diverged", e, i.usage, actual)
			}
			want, _ := new(big.Rat).SetString(actual.cashDebit)
			have, _ := new(big.Rat).SetString(i.usage.cashDebit)
			if want.Cmp(have) != 0 {
				t.Fatal("cash diverged", have, want)
			}
		}
	}
	publish := func(key string, qty int64) trading.Order {
		t.Helper()
		proof.Revision = revisionNow(t, ctx, db, scope.AccountID)
		proof.Condition.LedgerRevision = proof.Revision.AccountRevision
		proof.Order.OrderQty, proof.Order.LeavesQty, proof.Request.Qty = qty, qty, qty
		in := makeIntent(key, "basket-"+key)
		observe()
		rec, created, err := store.RegisterAndClaim(ctx, in, &proof)
		if err != nil || !created {
			t.Fatal("independent submit", err)
		}
		if err := store.Claim(ctx, rec); !errors.Is(err, ErrSecuritiesCommandUncertain) {
			t.Fatal("duplicate claim", err)
		}
		if err := store.Complete(ctx, rec, rec.ID+"-0"); err != nil {
			t.Fatal(err)
		}
		if scope.Environment == "test" {
			if _, ok := proof.PublishedTraffic(ctx, db, rec.ID+"-0"); !ok {
				t.Fatal("missing archived publication")
			}
		}
		proof.Previous = proof.ConfirmedIndex()
		proof.Revision = revisionNow(t, ctx, db, scope.AccountID)
		if !proof.Previous.matches(&proof) {
			t.Fatalf("confirmed projection does not match %v: %+v", proof.Revision, proof.Previous)
		}
		return proof.Order
	}
	a := publish("first-sell", 100)
	// The confirmed account book continues beyond the bootstrap deadline.
	proof.BasisValidUntil = time.Now().Add(-time.Minute)
	b := publish("other-sell", 300)
	observe()
	if scope.Environment == "test" {
		checkTrafficArchive(t, ctx, db, scope, proof.Day)
	}
	if scope.Environment == "test" && !strings.HasPrefix(proof.Previous.extra, "rows:") {
		checkClosureProjection(t, db, scope, proof)
	}
	recovered, err := store.LoadReservationStart(ctx, scope.AccountID)
	if err != nil || recovered.Sellable["510300.SH"] != 400 || recovered.Basis != basis || recovered.Environment != scope.Environment {
		t.Fatal("account starting resources lost across children", err)
	}
	digest := recovered.checksum()
	recovered.Sellable["510300.SH"]++
	if recovered.checksum() == digest {
		t.Fatal("inventory change not covered by digest")
	}
	proof.Revision = revisionNow(t, ctx, db, scope.AccountID)
	proof.Condition.LedgerRevision = proof.Revision.AccountRevision
	if _, created, err := store.RegisterConditional(ctx, makeIntent("over-sell", ""), &proof); created || !errors.Is(err, ErrOrderCondition) || !strings.Contains(err.Error(), "insufficient cash or sellable") {
		t.Fatal("sellable capacity was not shared", created, err)
	}
	proof.Order = b
	execRevision(t, ctx, db, `UPDATE orders SET status='working',gateway_status='working'
 WHERE account_id=$1 AND gateway_order_id IN ($2,$3)`, scope.AccountID, a.GatewayOrderID, b.GatewayOrderID)
	proof.Revision = revisionNow(t, ctx, db, scope.AccountID)
	if proof.Previous.matches(&proof) {
		t.Fatal("new report did not invalidate cached exposure")
	}
	u, err := readAccountUsage(ctx, db, scope, first)
	if err != nil || u.openOrders != 2 || u.securities["510300.SH"] != (securityUsage{sellableDebit: 400, openOrders: 2}) {
		t.Fatal("sells did not share the account's inventory", u, err)
	}
	t.Run("independent_cancel", func(t *testing.T) {
		checkReservedCancellation(t, ctx, db, store, scope, a, b)
	})
	t.Run("late_fill_during_cancel", func(t *testing.T) {
		checkLateFill(t, ctx, db, store, scope, first, proof.Order)
	})
	// An ordinary unreserved submit cannot be treated as zero consumption.
	if _, created, err := store.Register(ctx, makeIntent("manual", "")); err != nil || !created {
		t.Fatal("ordinary submit", err)
	}
	if _, err := readAccountUsage(ctx, db, scope, first); !errors.Is(err, ErrOrderCondition) {
		t.Fatal("ordinary submit omitted", err)
	}
}

func checkClosureProjection(t *testing.T, db *sql.DB, scope CurrentBaselineScope, original ConditionalRegistration) {
	for _, name := range []string{"cancel", "partial", "filled", "missing_fill", "wrong_price", "second_order"} {
		t.Run("closure_"+name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			p := original
			i := p.Previous
			q := TestReceiptQuery{ProfileReview: &ProfileReview{tx: tx}, account: p.Account, stream: currentBaselineStreamPrefix(scope) + ":cmd.query"}
			exec := func(statement string, args ...any) {
				t.Helper()
				if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
					t.Fatal(err)
				}
			}
			shares := 41
			switch name {
			case "cancel":
				shares = 0
			case "filled":
				shares = 300
			case "second_order":
				exec("UPDATE orders SET limit_price=limit_price+1 WHERE account_id=$1 AND gateway_order_id='first-sell'", p.Account)
			}
			exec(`UPDATE orders SET is_terminal=true,status=CASE WHEN order_qty=$3 THEN 'filled' ELSE 'cancelled' END,
				leaves_qty=0,cum_filled_qty=$3,cancelled_qty=order_qty-$3 WHERE account_id=$1 AND gateway_order_id=$2`, p.Account, i.last, shares)
			if shares > 0 && name != "missing_fill" {
				exec(`INSERT INTO fills(account_id,fill_id,gateway_order_id,symbol,exchange,trade_side,price,qty,trade_date)
				SELECT account_id,'execution',gateway_order_id,symbol,exchange,trade_side,
				limit_price-CASE WHEN $3 THEN 0.01 ELSE 0 END,cum_filled_qty,trade_date
				FROM orders WHERE account_id=$1 AND gateway_order_id=$2`, p.Account, i.last, name == "wrong_price")
			}
			full, err := q.OrderTraffic(ctx, p.Day)
			if err != nil || !full.Complete {
				t.Fatal(err, full)
			}
			got, err := q.SubmissionTraffic(ctx, p.Day, &p)
			if err != nil || !reflect.DeepEqual(full, got) {
				t.Fatal("traffic disagreement", err, full, got)
			}
			p.Revision = got.Revision
			want, fullErr := readAccountUsage(ctx, tx, scope, i.first)
			u, err := p.accountExposure(ctx, tx)
			if name == "missing_fill" || name == "wrong_price" || name == "second_order" {
				if p.closure != nil || !errors.Is(fullErr, ErrOrderCondition) || !errors.Is(err, ErrOrderCondition) {
					t.Fatal("unverified release", p.closure, fullErr, err)
				}
				return
			}
			if err != nil || fullErr != nil || p.closure == nil || !p.flow.reused {
				t.Fatal("missing verified release", err, fullErr)
			}
			cash, ok := new(big.Rat).SetString(u.cashDebit)
			expected, valid := new(big.Rat).SetString(want.cashDebit)
			u.cashDebit = want.cashDebit
			if !ok || !valid || cash.Cmp(expected) != 0 || !reflect.DeepEqual(u, want) || i.usage.openOrders != 2 || i.usage.securities["510300.SH"].sellableDebit != 400 {
				t.Fatal("release diverged or mutated prior reservation", u, want, i.usage)
			}
		})
	}
}

func checkReservedCancellation(t *testing.T, ctx context.Context, db *sql.DB, store *SecuritiesCommandStore, scope CurrentBaselineScope, a, b trading.Order) {
	t.Helper()
	check := func(binding CurrentBaselineScope, order trading.Order, want error) {
		t.Helper()
		if err := store.CheckReservedCancel(ctx, binding, order); !errors.Is(err, want) {
			t.Fatalf("target %s: got %v, want %v", order.GatewayOrderID, err, want)
		}
	}
	policy := func(daily, bp int) {
		t.Helper()
		execRevision(t, ctx, db, `UPDATE order_traffic_settings SET daily=$2,cancel_bp=$3,paused=true
 WHERE scope=$1`, "securities:"+scope.Environment+":"+scope.AccountID, daily, bp)
	}
	// Four published submits and two cancellations. Pausing new orders
	// must not block either target when exactly two cancel slots remain.
	policy(8, 10000)
	check(scope, a, nil)
	check(scope, b, nil)
	if err := CheckReservedOrder(ctx, db, scope.AccountID); !errors.Is(err, ErrOrderCondition) {
		t.Fatal("serial submit admitted", err)
	}
	wrong := scope
	wrong.CounterSessionID = "stale"
	check(wrong, a, ErrOrderCondition)
	wrong = scope
	next := *scope.ConnectionGeneration + 1
	wrong.ConnectionGeneration = &next
	check(wrong, b, ErrOrderCondition)
	unrelated := a
	unrelated.GatewayOrderID = "not-protected"
	check(scope, unrelated, ErrOrderCondition)
	policy(7, 10000)
	check(scope, a, ErrOrderCondition)
	policy(8, 9999)
	check(scope, b, ErrOrderCondition)
	policy(20, 10000)
}

func checkLateFill(t *testing.T, ctx context.Context, db *sql.DB, store *SecuritiesCommandStore, scope CurrentBaselineScope, first string, order trading.Order) {
	t.Helper()
	repo := NewRepository(db)
	fill := func(id string, qty int64) {
		t.Helper()
		f := trading.Fill{AccountID: scope.AccountID, GatewayOrderID: order.GatewayOrderID, TradeDate: order.TradeDate,
			Symbol: order.Symbol, Exchange: order.Exchange, TradeSide: order.TradeSide, Price: order.LimitPrice, FillID: id, Qty: qty}
		if err := repo.InsertFill(ctx, f, StreamRef{}, SourceRef{}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(debit, open int64) {
		t.Helper()
		u, err := readAccountUsage(ctx, db, scope, first)
		// The other working sell retains 100 shares throughout.
		want := securityUsage{sellableDebit: 100 + debit, openOrders: 1 + open}
		if err != nil || u.securities["510300.SH"] != want {
			t.Fatal("unexpected sell exposure", u, err)
		}
	}
	execRevision(t, ctx, db, `UPDATE orders SET status='partially_filled',cum_filled_qty=100,leaves_qty=200
 WHERE account_id=$1 AND gateway_order_id=$2`, scope.AccountID, order.GatewayOrderID)
	fill("trade-100", 100)
	cancel := trading.CancelOrderRequest{AccountID: scope.AccountID, GatewayOrderID: order.GatewayOrderID,
		CancelID: "cancel-remainder", IdempotencyKey: "cancel-remainder-key"}
	body, err := json.Marshal(map[string]any{"protocol": "relay.stream.v1", "message_type": "command",
		"action": "order.cancel", "sent_at": order.CreatedAt, "payload": cancel, "message_id": "cancel-remainder-msg",
		"idempotency_key": cancel.IdempotencyKey, "request_id": "cancel-remainder-req"})
	if err != nil {
		t.Fatal(err)
	}
	rec, created, err := store.Register(ctx, SecuritiesCommandIntent{Environment: scope.Environment, AccountID: scope.AccountID,
		StreamKey: currentBaselineStreamPrefix(scope) + ":cmd.trade", Action: "order.cancel", MessageID: "cancel-remainder-msg",
		IdempotencyKey: cancel.IdempotencyKey, Body: string(body)})
	if err != nil || !created {
		t.Fatal("cancel registration", err)
	}
	if err := store.Claim(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if err := store.Complete(ctx, rec, rec.ID+"-0"); err != nil {
		t.Fatal(err)
	}
	check(300, 1)
	execRevision(t, ctx, db, `UPDATE orders SET status='cancelled',is_terminal=true,cum_filled_qty=150,cancelled_qty=150,leaves_qty=0
 WHERE account_id=$1 AND gateway_order_id=$2`, scope.AccountID, order.GatewayOrderID)
	fill("relay-summary:missing-detail", 50)
	if _, err := readAccountUsage(ctx, db, scope, first); !errors.Is(err, ErrOrderCondition) {
		t.Fatal("summary substituted for missing execution", err)
	}
	fill("trade-50", 50)
	check(150, 0)
	fill("trade-50", 50)
	check(150, 0)
}
