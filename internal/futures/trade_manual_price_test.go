package futures

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

func manualCatalogFixture(t *testing.T) []byte {
	t.Helper()
	catalog, err := os.ReadFile("../../testdata/fixtures/meridian_futures_catalog.synthetic.json")
	if err != nil {
		t.Fatal(err)
	}
	quote, _ := meridianPriceFixture(t, time.Now())
	m := &orderMarketStub{catalog: catalog, quote: quote}
	marketFixture(t, m, "DCE", "c2703")
	return m.catalog
}

func manualPolicyFixture() MarketExecutionPolicy {
	return MarketExecutionPolicy{Exchange: "DCE", MaxOrderQty: 10, CloseModel: "combined", ManualTest: true}
}

func manualScopeFixture(t *testing.T) (CommandScope, TestQueryTarget) {
	v, _, target, _, _ := executionTradeFixture(t, time.Now())
	s := v.scope()
	s.Route = QueryRoute{"test", "ctp_1022", "600102001", "600102001"}
	s.NativeBrokerID, s.UserID, s.InvestorID = "1022", "600102001", "600102001"
	return s, target
}

func TestManualTestCatalogPriceAndRouteIsolation(t *testing.T) {
	now, _ := time.Parse(time.RFC3339, "2026-12-06T22:00:00+08:00")
	prepared, err := prepareManualTestPrice(manualCatalogFixture(t), "C2703.DCE", "20261204", now)
	if err != nil || verifyManualTestMarket(prepared.Market) != nil {
		t.Fatal(prepared, err)
	}
	for _, change := range []func(*TestTradeMarket){
		func(m *TestTradeMarket) { m.PriceTick = "0.1" },
		func(m *TestTradeMarket) { m.SourceInstrumentID = "C2703" },
		func(m *TestTradeMarket) { m.LowerLimit = "1" },
		func(m *TestTradeMarket) { m.MeridianSnapshot = []byte(`{}`) },
		func(m *TestTradeMarket) { m.ManualCatalog = nil },
	} {
		bad := prepared.Market
		change(&bad)
		if verifyManualTestMarket(bad) == nil {
			t.Fatal("forged manual facts accepted")
		}
	}
	scope, target := manualScopeFixture(t)
	target.TradeDate = "20261204"
	r := orderServiceRequest()
	r.Order.AccountID, r.Order.SecurityID, r.Order.TradeDate, r.Order.Price, r.Order.Qty = "600102001", "C2703.DCE", target.TradeDate, "1.000", 2
	b, _, _ := ResolveMeridianPriceCatalog(manualCatalogFixture(t), r.Order.SecurityID)
	raw, e := buildServiceOrder(scope, r, b, now)
	p := manualPolicyFixture()
	a := TestTradeApproval{AssessmentID: "manual-test", PermissionProfile: relayTestExecutionProfile, ExecutionPermission: &TestExecutionPermission{Submit: true}, CommandSHA256: commandDigest(raw), ExpiresAt: assessmentTime(now.Add(5 * time.Second)), Market: &prepared.Market, MarketPolicy: &p}
	if _, err := ValidateTestTradePreparation(raw, scope, target, e, a); err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(a)
	if _, err := DecodeTestTradeApproval(encoded); err != nil {
		t.Fatal(string(encoded), err)
	}
	if _, ok := p.sessionEnd(now); !ok {
		t.Fatal("manual TEST closed on weekend")
	}
	v, _, _, _, hb := executionTradeFixture(t, now)
	h, err := DecodeHeartbeat(hb.Raw, v.scope().Route)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := relayExecutionTradeGate(scope.Route, target, a, h, now); err != nil {
		t.Fatal("off-hours counter day rejected", err)
	}
	for _, route := range []QueryRoute{{"prod", "ctp_1022", "600102001", "600102001"}, {"test", "ctp_4900", "600102001", "600102001"}, {"test", "ctp_1022", "600102002", "600102002"}} {
		bad := scope
		bad.Route = route
		if manualTestRoute(route) {
			t.Fatal("foreign route allowed")
		}
		if _, err := ValidateTestTradePreparation(raw, bad, target, e, a); err == nil {
			t.Fatal("manual permission leaked")
		}
	}
	p.ManualTest = false
	p.DaySessions = []DaySession{{"09:00", "15:00"}}
	if _, err := ValidateTestTradePreparation(raw, scope, target, e, a); err == nil {
		t.Fatal("manual source without explicit policy")
	}
}

func TestManualOrderServiceDoesNotFetchQuoteOrRepeatPublication(t *testing.T) {
	db, store, ctx := assessmentDB(t)
	scope, target := manualScopeFixture(t)
	m := &orderMarketStub{catalog: manualCatalogFixture(t)} // Snapshot intentionally unavailable.
	s, err := NewTestOrderService(store, []TestOrderAccount{{Source: TestSourceConfig{Scope: scope}, SubmitEnabled: true, CancelEnabled: true, AuthorizationExpiresAt: time.Now().Add(time.Hour), Markets: []MarketExecutionPolicy{manualPolicyFixture()}}}, m, func(context.Context, CommandScope) (TestQueryTarget, error) { return target, nil })
	if err != nil {
		t.Fatal(err)
	}
	seedServiceCapture(t, store, scope, target)
	f := &fakeQueryPublisher{}
	s.transport = func(TestSourceConfig, TestQueryTarget, TestTradeApproval) (queryPublicationTransport, func(), error) {
		return f, func() {}, nil
	}
	r := orderServiceRequest()
	r.Order.AccountID, r.Order.SecurityID, r.Order.Price, r.Order.Qty = "600102001", "C2703.DCE", "1.000", 2
	preview, err := s.PrepareOrderPrice(ctx, r.Order)
	if err != nil || preview.Market.PriceSource != manualTestPriceSource || m.calls.Load() != 1 {
		t.Fatal(preview, err)
	}
	out, err := s.Submit(ctx, r)
	if err != nil || out.Publication.State != "published" || out.Order.Price != "1.000" || m.calls.Load() != 2 {
		t.Fatal(out, err, m.calls.Load())
	}
	_, err = s.Submit(ctx, r)
	if err != nil || f.appends.Load() != 1 || m.calls.Load() != 2 || storedCount(t, db, "futures_commands") != 1 {
		t.Fatal("duplicate submission", err)
	}
	r.IdempotencyKey = "off-tick"
	for _, price := range []Price{"1.1", "1.000000001", "5195.500"} {
		r.Order.Price = price
		for attempt := 0; attempt < 2; attempt++ {
			_, err = s.Submit(ctx, r)
			var rejected *OrderPriceTickError
			if !errors.As(err, &rejected) || !errors.Is(err, ErrStreamIdentity) || rejected.Price != price || rejected.Tick != "1" ||
				f.appends.Load() != 1 || storedCount(t, db, "futures_commands") != 1 || storedCount(t, db, "futures_test_trade_publications") != 1 {
				t.Fatal("off tick must reject before registration/publication without changing price", err)
			}
		}
	}
	r.IdempotencyKey = "no-position"
	r.Order.Price = "1"
	r.Order.OffsetType = "C"
	if _, err = s.Submit(ctx, r); err == nil || f.appends.Load() != 1 {
		t.Fatal("manual pricing bypassed close capacity")
	}
}
