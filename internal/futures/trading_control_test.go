package futures

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func controlFixture(t *testing.T) (*TestOrderService, CommandScope, TestQueryTarget, context.Context) {
	_, store, ctx := assessmentDB(t)
	scope, target := manualScopeFixture(t)
	m := &orderMarketStub{catalog: manualCatalogFixture(t)}
	s, err := NewTestOrderService(store, []TestOrderAccount{{Source: TestSourceConfig{Scope: scope}, SubmitEnabled: true, CancelEnabled: true, AuthorizationPersistent: true, Markets: []MarketExecutionPolicy{manualPolicyFixture()}}}, m, func(context.Context, CommandScope) (TestQueryTarget, error) { return target, nil })
	if err != nil {
		t.Fatal(err)
	}
	seedServiceCapture(t, store, scope, target)
	return s, scope, target, ctx
}

func controlRequest(paused bool, rev int64, key string) TradingControlRequest {
	return TradingControlRequest{AccountID: "600102001", IdempotencyKey: key, ExpectedRevision: rev, Paused: paused, Operator: "synthetic operator", Reason: "isolated test only"}
}

func TestTradingControlDecode(t *testing.T) {
	raw, _ := json.Marshal(controlRequest(true, 0, "request-1"))
	if _, err := DecodeTradingControlRequest(raw); err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]byte{
		[]byte(strings.Replace(string(raw), `"paused":true`, `"paused":null`, 1)),
		[]byte(strings.Replace(string(raw), `"expected_revision":0`, `"expected_revision":null`, 1)),
		[]byte(strings.Replace(string(raw), `"expected_revision":0`, `"expected_revision":-1`, 1)),
		[]byte(strings.Replace(string(raw), `"reason":"isolated test only"`, `"reason":"bad\ntext"`, 1)),
		[]byte(strings.Replace(string(raw), `"operator":"synthetic operator"`, `"operator":""`, 1)),
		append(raw, raw...),
		[]byte(strings.Replace(string(raw), `"paused":true`, `"paused":true,"paused":false`, 1)),
	} {
		if _, err := DecodeTradingControlRequest(b); err == nil {
			t.Fatal("accepted invalid request", string(b))
		}
	}
}

func TestTradingControlDurableIdempotentCASAndLogs(t *testing.T) {
	s, scope, _, ctx := controlFixture(t)
	initial, err := s.TradingControl(ctx, "600102001")
	if err != nil || initial.Paused || initial.Revision != 0 {
		t.Fatal(initial, err)
	}
	pause := controlRequest(true, 0, "pause-1")
	one, err := s.ChangeTradingControl(ctx, pause)
	if err != nil || !one.State.Paused || one.State.Revision != 1 || one.Event.OperatorSource != "operator_supplied_not_authenticated" {
		t.Fatal(one, err)
	}
	copy := *s
	state, err := copy.TradingControl(ctx, "600102001")
	if err != nil || !state.Paused {
		t.Fatal("new service lost pause", err)
	}
	replay, err := copy.ChangeTradingControl(ctx, pause)
	if err != nil || !replay.Replayed || replay.Event.State.Revision != 1 {
		t.Fatal(replay, err)
	}
	for _, r := range []TradingControlRequest{controlRequest(false, 0, "stale"), controlRequest(true, 1, "noop"), controlRequest(false, 1, "pause-1")} {
		if _, err := s.ChangeTradingControl(ctx, r); !errors.Is(err, ErrTradingControlConflict) {
			t.Fatal(r, err)
		}
	}
	two, err := s.ChangeTradingControl(ctx, controlRequest(false, 1, "resume-1"))
	if err != nil || two.State.Paused || two.State.Revision != 2 {
		t.Fatal(two, err)
	}
	replay, err = s.ChangeTradingControl(ctx, pause)
	if err != nil || !replay.Event.State.Paused || replay.State.Paused {
		t.Fatal("old request must not reapply pause", replay, err)
	}
	if n := storedCount(t, s.store.db, "futures_trading_control_events"); n != 2 {
		t.Fatal(n)
	}
	a := TerminalAccountConfig{Scope: scope}
	reader := &TerminalReader{db: s.store.db, manifest: TerminalManifest{Accounts: []TerminalAccountConfig{a}}}
	p, err := reader.Logs(ctx, "600102001", TerminalLogOptions{Kind: "control", Limit: 1})
	if err != nil || len(p.Items) != 1 || p.Items[0].Action != "trading.resume" || p.NextCursor == "" {
		t.Fatal(p, err)
	}
	next, err := reader.Logs(ctx, "600102001", TerminalLogOptions{Kind: "control", Limit: 1, Cursor: p.NextCursor})
	if err != nil || len(next.Items) != 1 || next.Items[0].Action != "trading.pause" || next.NextCursor != "" {
		t.Fatal(next, err)
	}
	if p.Items[0].SHA256 != commandDigest([]byte(p.Items[0].Body)) {
		t.Fatal("body mismatch")
	}
	if _, err = reader.Logs(ctx, "600102001", TerminalLogOptions{Kind: "control", Limit: 1, Cursor: p.NextCursor, Search: "other"}); !errors.Is(err, ErrTerminalLogRequest) {
		t.Fatal(err)
	}
	next, err = reader.Logs(ctx, "600102001", TerminalLogOptions{Kind: "control", Limit: 10, Date: "2000-01-01"})
	if err != nil || len(next.Items) != 0 {
		t.Fatal(next, err)
	}
	down, _ := os.ReadFile("../../migrations/postgres/000068_futures_trading_control.down.sql")
	if _, err = s.store.db.ExecContext(ctx, string(down)); err == nil {
		t.Fatal("removed audit")
	}
	if _, err = s.store.db.ExecContext(ctx, `UPDATE futures_trading_control_events SET body_sha256='bad' WHERE revision=2`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.TradingControl(ctx, "600102001"); !errors.Is(err, ErrTradingControlUnavailable) {
		t.Fatal("tamper allowed", err)
	}
}

type controlTransportStub struct {
	inspectFn func()
	appendFn  func()
	calls     atomic.Int64
}

func (f *controlTransportStub) inspect(context.Context) (queryPublishProof, error) {
	if f.inspectFn != nil {
		f.inspectFn()
	}
	return queryPublishProof{EntryID: "1-0", Body: []byte(`{}`), ExpiresAt: time.Now().Add(time.Second)}, nil
}
func (f *controlTransportStub) appendQuery(context.Context, queryPublishProof, []byte) (string, bool, error) {
	f.calls.Add(1)
	if f.appendFn != nil {
		f.appendFn()
	}
	return "2-0", false, nil
}

func TestTradingControlPausesBeforeMarketAndPreservesCancelQuery(t *testing.T) {
	s, scope, target, ctx := controlFixture(t)
	if _, err := s.ChangeTradingControl(ctx, controlRequest(true, 0, "pause")); err != nil {
		t.Fatal(err)
	}
	r := orderServiceRequest()
	r.Order.AccountID = "600102001"
	r.Order.SecurityID = "C2703.DCE"
	r.Order.TradeDate = target.TradeDate
	r.Order.Price = "1"
	r.Order.Qty = 2
	if _, err := s.Submit(ctx, r); !errors.Is(err, ErrTradingPaused) {
		t.Fatal(err)
	}
	if s.market.(*orderMarketStub).calls.Load() != 0 || storedCount(t, s.store.db, "futures_commands") != 0 {
		t.Fatal("paused intention reached registration or market")
	}
	inner := &controlTransportStub{}
	g := &tradingControlTransport{inner: inner, db: s.store.db, scope: scope}
	for _, action := range []string{"order.submit", "order.batch.submit"} {
		if _, rejected, err := g.appendQuery(ctx, queryPublishProof{}, []byte(`{"action":"`+action+`"}`)); err != nil || !rejected {
			t.Fatal(action, rejected, err)
		}
	}
	if inner.calls.Load() != 0 {
		t.Fatal("paused Redis call")
	}
	for _, action := range []string{"order.cancel", "account.positions.query"} {
		if _, rejected, err := g.appendQuery(ctx, queryPublishProof{}, []byte(`{"action":"`+action+`"}`)); err != nil || rejected {
			t.Fatal(action, rejected, err)
		}
	}
	if inner.calls.Load() != 2 {
		t.Fatal("cancel/query blocked")
	}
	if _, err := s.ChangeTradingControl(ctx, controlRequest(false, 1, "resume")); err != nil {
		t.Fatal(err)
	}
	a := s.accounts["600102001"]
	a.SubmitEnabled = false
	s.accounts["600102001"] = a
	if _, err := s.Submit(ctx, r); !errors.Is(err, ErrOrderExecutionOff) {
		t.Fatal("resume bypassed policy", err)
	}
	if _, err := s.TradingControl(ctx, "300052141"); !errors.Is(err, ErrOrderExecutionOff) {
		t.Fatal("foreign account", err)
	}
}

func TestTradingControlFinalPublishRaceAndIdempotency(t *testing.T) {
	s, _, target, ctx := controlFixture(t)
	f := &controlTransportStub{inspectFn: func() {
		if _, err := s.ChangeTradingControl(ctx, controlRequest(true, 0, "during-prepare")); err != nil {
			t.Error(err)
		}
	}}
	s.transport = func(TestSourceConfig, TestQueryTarget, TestTradeApproval) (queryPublicationTransport, func(), error) {
		return f, func() {}, nil
	}
	r := orderServiceRequest()
	r.Order.AccountID = "600102001"
	r.Order.SecurityID = "C2703.DCE"
	r.Order.TradeDate = target.TradeDate
	r.Order.Price = "1"
	r.Order.Qty = 2
	out, err := s.Submit(ctx, r)
	if !errors.Is(err, ErrQueryPublishGate) || out.Publication.State != "not_published" || f.calls.Load() != 0 {
		t.Fatal(out, err, f.calls.Load())
	}
	if _, err = s.ChangeTradingControl(ctx, controlRequest(false, 1, "resume")); err != nil {
		t.Fatal(err)
	}
	replay, err := s.Submit(ctx, r)
	if err != nil || replay.Publication.State != "not_published" || f.calls.Load() != 0 {
		t.Fatal("resume replayed old order", replay, err)
	}
}

func TestTradingControlTerminalPauseKeepsCancelAndResumeKeepsReadiness(t *testing.T) {
	s, scope, target, ctx := controlFixture(t)
	now, ready, generation := time.Now(), true, int64(1)
	h := &AdvertisedHeartbeat{ProducedAt: now, SessionID: "synthetic", TradeDate: &target.TradeDate, ConnectionGeneration: &generation,
		AuthorizationOwner: "relay", RedisReady: true, BrokerReady: true, SettlementConfirmed: true, RecoveryClear: &ready,
		AcceptingTradeCommands: true, AcceptingCancelCommands: true}
	a := TerminalAccount{AccountID: scope.Route.AccountID, Route: scope.Route, Heartbeat: h, ConnectionState: "execution",
		Capture: &CaptureHealthView{Ready: true, ValidUntil: now.Add(time.Minute)}}
	initial := s.TerminalExecution(a, now)
	if !initial.Markets[0].SubmitEnabled || !initial.Markets[0].CancelEnabled {
		t.Fatal(initial)
	}
	if _, err := s.ChangeTradingControl(ctx, controlRequest(true, 0, "pause")); err != nil {
		t.Fatal(err)
	}
	paused := s.TerminalExecution(a, now)
	if paused.SubmitAuthorized || paused.Markets[0].SubmitEnabled || !paused.Markets[0].CancelEnabled || paused.Reason != "trading_paused" {
		t.Fatal(paused)
	}
	if _, err := s.ChangeTradingControl(ctx, controlRequest(false, 1, "resume")); err != nil {
		t.Fatal(err)
	}
	h.BrokerReady = false
	resumed := s.TerminalExecution(a, now)
	if resumed.TradingControl.Paused || resumed.Markets[0].SubmitEnabled || resumed.Reason != "broker_not_ready" {
		t.Fatal(resumed)
	}
}

func TestTradingControlPauseWaitsForInFlightPublication(t *testing.T) {
	s, scope, _, ctx := controlFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	inner := &controlTransportStub{appendFn: func() { close(entered); <-release }}
	g := &tradingControlTransport{inner: inner, db: s.store.db, scope: scope}
	sent := make(chan error, 1)
	go func() {
		_, _, err := g.appendQuery(ctx, queryPublishProof{}, []byte(`{"action":"order.submit"}`))
		sent <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	paused := make(chan error, 1)
	go func() { _, err := s.ChangeTradingControl(ctx, controlRequest(true, 0, "pause")); paused <- err }()
	select {
	case err := <-paused:
		close(release)
		t.Fatal("pause completed before pending Redis write", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if err := <-paused; err != nil {
		t.Fatal(err)
	}
	if _, rejected, err := g.appendQuery(ctx, queryPublishProof{}, []byte(`{"action":"order.submit"}`)); err != nil || !rejected || inner.calls.Load() != 1 {
		t.Fatal(rejected, err)
	}
}
