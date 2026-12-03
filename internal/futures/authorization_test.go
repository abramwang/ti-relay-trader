package futures

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

func persistentTestAccount(t *testing.T) TestOrderAccount {
	t.Helper()
	scope, _ := manualScopeFixture(t)
	return TestOrderAccount{Source: TestSourceConfig{Scope: scope}, SubmitEnabled: true, CancelEnabled: true,
		AuthorizationPersistent: true, Markets: []MarketExecutionPolicy{manualPolicyFixture()}}
}

func TestPersistentTestAuthorizationScopeAndDeadline(t *testing.T) {
	now := time.Date(2035, 12, 16, 22, 0, 0, 0, time.UTC)
	a := persistentTestAccount(t)
	if !a.authorizationActive(now) || a.limitAuthorization(now.Add(5*time.Second)) != now.Add(5*time.Second) {
		t.Fatal("persistent policy expired or extended a command deadline")
	}
	for _, scenario := range []string{"manual", "production", "other_account", "no_markets", "quoted", "both", "cffex", "implicit"} {
		t.Run(scenario, func(t *testing.T) {
			p := persistentTestAccount(t)
			switch scenario {
			case "production":
				p.Source.Scope.Route.Env = "prod"
			case "other_account":
				p.Source.Scope.Route.AccountID = "600102002"
			case "no_markets":
				p.Markets = nil
			case "quoted":
				p.Markets[0].ManualTest = false
				p.Markets[0].DaySessions = []DaySession{{"09:00", "15:00"}}
			case "both":
				p.AuthorizationExpiresAt = now.Add(time.Hour)
			case "cffex":
				p.CFFEX = &CFFEXExecutionPolicy{[]string{"IF"}, 1}
			case "implicit":
				p.AuthorizationPersistent = false
			}
			if p.authorizationActive(now) != (scenario == "manual") {
				t.Fatal("authorization scope leaked")
			}
			_, err := NewTestOrderService(&CommandStore{db: &sql.DB{}}, []TestOrderAccount{p}, &orderMarketStub{},
				func(context.Context, CommandScope) (TestQueryTarget, error) {
					return TestQueryTarget{}, ErrQueryPublishGate
				})
			if (err == nil) != (scenario == "manual" || scenario == "implicit") {
				t.Fatal("constructor accepted conflicting persistent configuration", err)
			}
		})
	}
	a.AuthorizationPersistent = false
	a.AuthorizationExpiresAt = now.Add(time.Second)
	if !a.authorizationActive(now) || a.authorizationActive(a.AuthorizationExpiresAt) || a.limitAuthorization(now.Add(5*time.Second)) != a.AuthorizationExpiresAt {
		t.Fatal("timed policy no longer expires")
	}
}

func TestPersistentTestTerminalKeepsReadinessAndRevocation(t *testing.T) {
	for _, scenario := range []string{"ready", "stale", "capture", "broker", "settlement", "blocked", "recovery", "submit_disabled", "cancel_disabled", "revoked"} {
		t.Run(scenario, func(t *testing.T) {
			now := time.Date(2035, 12, 16, 22, 0, 0, 0, time.UTC)
			policy := persistentTestAccount(t)
			day, generation, recovery := "20351216", int64(1), true
			h := &AdvertisedHeartbeat{ProducedAt: now, SessionID: "test-persistent", TradeDate: &day, ConnectionGeneration: &generation,
				AuthorizationOwner: "relay", BrokerReady: true, RedisReady: true, SettlementConfirmed: true, RecoveryClear: &recovery,
				AcceptingTradeCommands: true, AcceptingCancelCommands: true}
			a := TerminalAccount{AccountID: policy.Source.Scope.Route.AccountID, Route: policy.Source.Scope.Route, Heartbeat: h, ConnectionState: "execution",
				Capture: &CaptureHealthView{Ready: true, ValidUntil: now.Add(time.Second)}}
			wantSubmit, wantCancel := false, false
			switch scenario {
			case "ready":
				wantSubmit, wantCancel = true, true
			case "stale":
				h.ProducedAt = now.Add(-5 * time.Second)
			case "capture":
				a.Capture.Ready = false
			case "broker":
				h.BrokerReady = false
			case "settlement":
				h.SettlementConfirmed = false
			case "blocked":
				h.RuntimeBlockedReason = "unknown_execution"
			case "recovery":
				recovery = false
			case "submit_disabled":
				policy.SubmitEnabled = false
				wantCancel = true
			case "cancel_disabled":
				policy.CancelEnabled = false
				wantSubmit = true
			case "revoked":
				policy.AuthorizationPersistent = false
			}
			s := &TestOrderService{accounts: map[string]TestOrderAccount{a.AccountID: policy}}
			v := s.TerminalExecution(a, now)
			if scenario == "revoked" {
				if v.SubmitAuthorized || v.CancelAuthorized || len(v.Markets) != 0 {
					t.Fatal("revocation ignored")
				}
				return
			}
			if !v.AuthorizationPersistent || len(v.Markets) != 1 || v.Markets[0].SubmitEnabled != wantSubmit || v.Markets[0].CancelEnabled != wantCancel {
				t.Fatal("persistent authorization changed readiness", v)
			}
			if (wantSubmit || wantCancel) && !v.Markets[0].ValidUntil.Equal(a.Capture.ValidUntil) {
				t.Fatal("persistent policy outlived receiver evidence")
			}
		})
	}
}

func TestPersistentManualSubmitCancelAndReplay(t *testing.T) {
	db, store, ctx := assessmentDB(t)
	a := persistentTestAccount(t)
	_, target := manualScopeFixture(t)
	m := &orderMarketStub{catalog: manualCatalogFixture(t)}
	s, err := NewTestOrderService(store, []TestOrderAccount{a}, m, func(context.Context, CommandScope) (TestQueryTarget, error) { return target, nil })
	if err != nil {
		t.Fatal(err)
	}
	seedServiceCapture(t, store, a.Source.Scope, target)
	f := &fakeQueryPublisher{}
	s.transport = func(_ TestSourceConfig, _ TestQueryTarget, approval TestTradeApproval) (queryPublicationTransport, func(), error) {
		deadline, err := time.Parse(time.RFC3339Nano, approval.ExpiresAt)
		if err != nil || !deadline.After(time.Now()) || deadline.After(time.Now().Add(5*time.Second)) {
			t.Fatal("unbounded command authorization", approval.ExpiresAt)
		}
		return f, func() {}, nil
	}
	r := orderServiceRequest()
	r.Order.AccountID, r.Order.SecurityID, r.Order.Price = a.Source.Scope.Route.AccountID, "C2703.DCE", "1.000"
	order, err := s.Submit(ctx, r)
	if err != nil || order.Publication.State != "published" {
		t.Fatal(order, err)
	}
	tx, err := beginFuturesTransaction(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := readRegisteredCommand(ctx, tx, string(commandRouteBytes(a.Source.Scope.Route)), order.Publication.CommandID)
	tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	assessmentOrderReceipt(t, db, ctx, reg, target, func(v map[string]any) { v["payload"].(map[string]any)["exchange"] = "DCE" })
	seedServiceCapture(t, store, a.Source.Scope, target)
	cancel := CancelExecutionRequest{"persistent-cancel", r.Order.AccountID, order.GatewayOrderID, r.Order.TradeDate}
	result, err := s.Cancel(ctx, cancel)
	if err != nil || result.Publication.State != "published" || f.appends.Load() != 2 {
		t.Fatal(result, err)
	}
	a.SubmitEnabled, a.CancelEnabled = false, false
	s.accounts[r.Order.AccountID] = a
	if replay, err := s.Submit(ctx, r); err != nil || !replay.Publication.Replayed {
		t.Fatal("submit replay after revocation", err)
	}
	if replay, err := s.Cancel(ctx, cancel); err != nil || !replay.Publication.Replayed {
		t.Fatal("cancel replay after revocation", err)
	}
	r.IdempotencyKey = "new-disabled-submit"
	if _, err := s.Submit(ctx, r); !errors.Is(err, ErrOrderExecutionOff) {
		t.Fatal("disabled submit", err)
	}
	cancel.IdempotencyKey = "new-disabled-cancel"
	if _, err := s.Cancel(ctx, cancel); !errors.Is(err, ErrOrderExecutionOff) || f.appends.Load() != 2 {
		t.Fatal("disabled cancel", err)
	}
}
