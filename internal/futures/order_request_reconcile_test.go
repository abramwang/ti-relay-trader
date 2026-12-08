package futures

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
)

func TestOrderRequestReconcileAbsentAndDelayedSubmit(t *testing.T) {
	db, store, ctx := assessmentDB(t)
	transport := &fakeQueryPublisher{}
	s, market, targets := serviceFixture(t, store, transport)
	r := orderServiceRequest()
	closed, err := s.ReconcileOrder(ctx, r)
	if err != nil || !closed.RequestClosed || closed.Publication.CommandID != 0 || closed.Publication.State != "not_published" || closed.MessageID != "" || closed.GatewayOrderID != "" || closed.RetrySafe {
		t.Fatal(closed, err)
	}
	if market.calls.Load() != 0 || targets.Load() != 0 || transport.appends.Load() != 0 {
		t.Fatal("reconciliation contacted market or broker transport")
	}
	for i := 0; i < 2; i++ {
		fresh, _ := NewCommandStore(db)
		s.store = fresh
		v, err := s.Submit(ctx, r)
		if err != nil || !v.RequestClosed {
			t.Fatal(v, err)
		}
		v, err = s.Lookup(ctx, r.Order.AccountID, r.IdempotencyKey)
		if err != nil || !v.RequestClosed {
			t.Fatal(v, err)
		}
	}
	changed := r
	changed.Order.Qty = 2
	if _, err = s.ReconcileOrder(ctx, changed); !errors.Is(err, ErrOrderRequestConflict) {
		t.Fatal(err)
	}
	if storedCount(t, db, "futures_commands") != 0 || storedCount(t, db, "futures_closed_order_requests") != 1 || transport.appends.Load() != 0 {
		t.Fatal("closed request became a command")
	}
}

func TestOrderRequestReconcileKeepsExistingUnknown(t *testing.T) {
	for _, mode := range []string{"published", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			db, store, ctx := assessmentDB(t)
			transport := &fakeQueryPublisher{appendError: mode == "unknown"}
			s, _, _ := serviceFixture(t, store, transport)
			r := orderServiceRequest()
			first, _ := s.Submit(ctx, r)
			if first.Publication.CommandID == 0 {
				t.Fatal(first)
			}
			out, err := s.ReconcileOrder(ctx, r)
			if err != nil || out.RequestClosed || out.Publication.State != first.Publication.State || out.MessageID != first.MessageID || storedCount(t, db, "futures_closed_order_requests") != 0 || transport.appends.Load() != 1 {
				t.Fatal(out, err)
			}
		})
	}
}

func TestOrderRequestReconcileRegistrationRace(t *testing.T) {
	db, store, ctx := assessmentDB(t)
	transport := &fakeQueryPublisher{}
	s, _, _ := serviceFixture(t, store, transport)
	r := orderServiceRequest()
	// Submit has passed its first lookup and pauses while gathering facts.
	entered, release := make(chan struct{}), make(chan struct{})
	original := s.target
	s.target = func(ctx context.Context, scope CommandScope) (TestQueryTarget, error) {
		close(entered)
		<-release
		return original(ctx, scope)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _, _ = s.Submit(ctx, r) }()
	<-entered
	closed, err := s.ReconcileOrder(ctx, r)
	close(release)
	wg.Wait()
	if err != nil || !closed.RequestClosed || transport.appends.Load() != 0 || storedCount(t, db, "futures_commands") != 0 {
		t.Fatal(closed, err)
	}
	got, err := s.Lookup(ctx, r.Order.AccountID, r.IdempotencyKey)
	if err != nil || !got.RequestClosed {
		t.Fatal(got, err)
	}
}

func TestOrderRequestReconcileRetainsClosureOnCorruptionAndRollback(t *testing.T) {
	db, store, ctx := assessmentDB(t)
	s, _, _ := serviceFixture(t, store, &fakeQueryPublisher{})
	r := orderServiceRequest()
	if _, err := s.ReconcileOrder(ctx, r); err != nil {
		t.Fatal(err)
	}
	down, err := os.ReadFile("../../migrations/postgres/000066_futures_closed_order_requests.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, string(down)); err == nil {
		t.Fatal("rollback removed a closed request fence")
	}
	if _, err = db.ExecContext(ctx, `UPDATE futures_closed_order_requests SET request_sha256='corrupted'`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Lookup(ctx, r.Order.AccountID, r.IdempotencyKey); !errors.Is(err, ErrOrderRequestConflict) {
		t.Fatal(err)
	}
	if _, err = s.Submit(ctx, r); !errors.Is(err, ErrOrderRequestConflict) || storedCount(t, db, "futures_commands") != 0 {
		t.Fatal(err)
	}
}
