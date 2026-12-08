package futures

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestInsufficientPositionRequestAndScope(t *testing.T) {
	scope, _ := manualScopeFixture(t)
	r := orderServiceRequest()
	r.Order.AccountID, r.Order.SecurityID, r.Order.OffsetType, r.Order.TradeSide, r.Order.Qty = "600102001", "C2703.DCE", "C", "S", 4
	r.TestInsufficientPosition = true
	raw, _ := json.Marshal(r)
	if _, err := DecodeOrderExecutionRequest(raw); err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{nil, "true", 1, map[string]any{}} {
		if _, err := DecodeOrderExecutionRequest(editBody(t, raw, func(m map[string]any) { m["test_insufficient_position"] = value })); err == nil {
			t.Fatal(value)
		}
	}
	o := SubmitIntent{Exchange: "DCE", OffsetType: "C", TradeSide: "S", HedgeType: "speculation", OrderQty: 4}
	before := CloseCapacity{Position: 1, Today: 1, Available: 1}
	if !insufficientPositionTest(scope, o, before) {
		t.Fatal("valid negative test")
	}
	for _, change := range []func(*CommandScope, *SubmitIntent, *CloseCapacity){
		func(s *CommandScope, o *SubmitIntent, b *CloseCapacity) { s.Route.Env = "prod" },
		func(s *CommandScope, o *SubmitIntent, b *CloseCapacity) { s.NativeBrokerID = "4900" },
		func(s *CommandScope, o *SubmitIntent, b *CloseCapacity) { s.Route.AccountID = "600102002" },
		func(s *CommandScope, o *SubmitIntent, b *CloseCapacity) { o.OffsetType = "O" },
		func(s *CommandScope, o *SubmitIntent, b *CloseCapacity) { o.Exchange = "SHFE" },
		func(s *CommandScope, o *SubmitIntent, b *CloseCapacity) { o.OrderQty = 1 },
		func(s *CommandScope, o *SubmitIntent, b *CloseCapacity) { o.OrderQty = 11 },
		func(s *CommandScope, o *SubmitIntent, b *CloseCapacity) { b.Available = 0 },
		func(s *CommandScope, o *SubmitIntent, b *CloseCapacity) { b.LocalReserved = 1 },
		func(s *CommandScope, o *SubmitIntent, b *CloseCapacity) { b.BrokerFrozen = 1 },
		func(s *CommandScope, o *SubmitIntent, b *CloseCapacity) { b.ClosedSinceQuery = 1 },
	} {
		s, order, b := scope, o, before
		change(&s, &order, &b)
		if insufficientPositionTest(s, order, b) {
			t.Fatal("unsafe scope/capacity")
		}
	}
	for _, produced := range []string{"", time.Now().Add(time.Minute).Format(time.RFC3339Nano), time.Now().Add(-3 * time.Minute).Format(time.RFC3339Nano)} {
		if freshPositionTestBaseline(produced) {
			t.Fatal(produced)
		}
	}
}

func TestInsufficientPositionRejectedRemainderIsNotWorking(t *testing.T) {
	f := newCloseCapacityFixture(t)
	c := f.add(t, 4, "S")
	o := closeCapacityOrder(c, "rejected", 0)
	o.LeavesQty = 4
	f.report.Orders[c.Original.Orders[0].GatewayOrderID] = &OrderRecord{Order: o}
	filled, terminal, err := closeOrderProgress(c.Original.Orders[0], f.report)
	if err != nil || filled != 0 || !terminal {
		t.Fatal(filled, terminal, err)
	}
	f.report.Orders[c.Original.Orders[0].GatewayOrderID].Order.CumFilledQty = 1
	if _, _, err := closeOrderProgress(c.Original.Orders[0], f.report); err == nil {
		t.Fatal("contradictory filled rejection")
	}
}

func TestInsufficientPositionOptInPublication(t *testing.T) {
	for _, scenario := range []string{"publish", "unknown", "atomic_unsent", "ordinary", "missing", "stale", "enough", "frozen", "policy_off"} {
		t.Run(scenario, func(t *testing.T) {
			db, store, ctx := assessmentDB(t)
			scope, target := manualScopeFixture(t)
			m := &orderMarketStub{catalog: manualCatalogFixture(t)}
			policy := manualPolicyFixture()
			s, err := NewTestOrderService(store, []TestOrderAccount{{Source: TestSourceConfig{Scope: scope}, SubmitEnabled: true, AuthorizationExpiresAt: time.Now().Add(time.Hour), Markets: []MarketExecutionPolicy{policy}}}, m, func(context.Context, CommandScope) (TestQueryTarget, error) { return target, nil })
			if err != nil {
				t.Fatal(err)
			}
			f := &fakeQueryPublisher{appendError: scenario == "unknown", rejected: scenario == "atomic_unsent"}
			s.transport = func(TestSourceConfig, TestQueryTarget, TestTradeApproval) (queryPublicationTransport, func(), error) {
				return f, func() {}, nil
			}
			p := Position{PosiDirection: "2", HedgeFlag: "1", PositionDate: "1", Position: 1, TodayPosition: 1, PositionCost: "0", OpenCost: "0", UseMargin: "0"}
			if scenario == "enough" {
				p.Position, p.TodayPosition = 5, 5
			}
			if scenario == "frozen" {
				p.ShortFrozen = 1
			}
			produced := time.Now().Add(-time.Second)
			if scenario == "stale" {
				produced = produced.Add(-3 * time.Minute)
			}
			if scenario != "missing" {
				seedMarketServicePositionForAccount(t, s, ctx, "DCE", "c2703", "600102001", produced.Format(time.RFC3339Nano), &p)
			} else {
				seedServiceCapture(t, store, scope, target)
			}
			if scenario == "policy_off" {
				a := s.accounts[scope.Route.AccountID]
				a.Markets[0].ManualTest = false
				s.accounts[scope.Route.AccountID] = a
			}
			r := orderServiceRequest()
			r.Order.AccountID, r.Order.SecurityID, r.Order.OffsetType, r.Order.TradeSide, r.Order.Qty, r.Order.Price = "600102001", "C2703.DCE", "C", "S", 4, "1"
			r.TestInsufficientPosition = scenario != "ordinary"
			before := storedCount(t, db, "futures_commands")
			out, err := s.Submit(ctx, r)
			if scenario != "publish" && scenario != "unknown" && scenario != "atomic_unsent" {
				if err == nil || f.appends.Load() != 0 || storedCount(t, db, "futures_commands") != before {
					t.Fatal(out, err)
				}
				return
			}
			want := "published"
			if scenario == "atomic_unsent" {
				want = "not_published"
			}
			if scenario == "unknown" {
				want = "attempted"
			}
			if out.Publication.State != want || f.appends.Load() != 1 || out.Order.Qty != 4 || out.Order.Price != "1" {
				t.Fatal(out, err)
			}
			var evidence []byte
			if err := db.QueryRowContext(ctx, "select evidence from futures_close_reservations where command_id=$1", out.Publication.CommandID).Scan(&evidence); err != nil {
				t.Fatal(err)
			}
			var reservation CloseReservation
			if json.Unmarshal(evidence, &reservation) != nil || !reservation.TestInsufficientPosition || reservation.Before.Available != 1 || reservation.Quantity != 4 {
				t.Fatal(string(evidence))
			}
			// Neither repeats nor toggling the opt-in can grant another publication.
			r.TestInsufficientPosition = false
			again, err := s.Submit(ctx, r)
			if err != nil || again.MessageID != out.MessageID || f.appends.Load() != 1 {
				t.Fatal(again, err)
			}
			r.IdempotencyKey = "another-close"
			r.TestInsufficientPosition = true
			if scenario == "atomic_unsent" {
				f.rejected = false
				out, err := s.Submit(ctx, r)
				if err != nil || out.Publication.State != "published" || f.appends.Load() != 2 {
					t.Fatal(out, err)
				}
				return
			}
			if _, err := s.Submit(ctx, r); !errors.Is(err, ErrCloseReservation) || f.appends.Load() != 1 {
				t.Fatal("unresolved negative test must block", err)
			}
		})
	}
}
