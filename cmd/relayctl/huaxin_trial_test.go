package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
)

func TestHuaxinTrialBook(t *testing.T) {
	now := time.Date(2026, 12, 16, 6, 15, 0, 0, time.UTC)
	p := redisstream.TestOrderPreview{ObservationDay: "2026-12-16", Plan: redisstream.TestOrderPlan{SecurityID: "600000.SH", Side: "B", Qty: 100, Price: "10.01"}}
	snapshot := func() trialSnapshot {
		return trialSnapshot{Security: p.Plan.SecurityID, Instrument: "stock", Schema: "market_snapshot.v1", Phase: "T", Day: 20261216,
			At: now.Add(-time.Second), Bids: []trialLevel{{1, "10.02", 300}, {2, "10.01", 100}}, Asks: []trialLevel{{1, "10.03", 100}}}
	}
	if err := checkTrialPrice(snapshot(), p, now, config.AccountRouteConfig{}); err != nil {
		t.Fatal(err)
	}
	for _, age := range []time.Duration{2500 * time.Millisecond, 3 * time.Second, 5 * time.Second, 6 * time.Second, 6448 * time.Millisecond, 8 * time.Second, 8*time.Second + time.Nanosecond} {
		s := snapshot()
		s.At = now.Add(-age)
		err := checkTrialPrice(s, p, now, config.AccountRouteConfig{})
		if (err == nil) != (age <= 8*time.Second) {
			t.Fatalf("age %s: %v", age, err)
		}
	}
	for _, mutate := range []func(*trialSnapshot){
		func(s *trialSnapshot) { s.At = now.Add(-9 * time.Second) },
		func(s *trialSnapshot) { s.At = now.Add(time.Second) },
		func(s *trialSnapshot) { s.Security = "000001.SZ" },
		func(s *trialSnapshot) { s.Day-- },
		func(s *trialSnapshot) { s.Instrument = "fund" },
		func(s *trialSnapshot) { s.Phase = "P" },
		func(s *trialSnapshot) { s.Asks = nil },
		func(s *trialSnapshot) { s.Asks[0].Price = "10.21" },
		func(s *trialSnapshot) { s.Bids[1].Volume = 0 },
		func(s *trialSnapshot) { s.Bids[1].Level = 1 },
		func(s *trialSnapshot) { s.Bids[1].Price = "10.011" },
		func(s *trialSnapshot) { s.Bids[1].Price = "10.02" },
		func(s *trialSnapshot) { s.Bids[1].Price = "10.00" },
	} {
		s := snapshot()
		mutate(&s)
		if checkTrialPrice(s, p, now, config.AccountRouteConfig{}) == nil {
			t.Fatalf("accepted %+v", s)
		}
	}
	for _, at := range []time.Time{now.Add(-2 * time.Hour), now.Add(35 * time.Minute), now.Add(24 * time.Hour), now.Add(72 * time.Hour)} {
		if trialWindow(at, p.ObservationDay, false) {
			t.Fatal(at)
		}
	}
	for _, args := range [][]string{{"-execute"}, {"-sender", "file"}, {"-price", "1"}, {"-qty", "200"}, {"-execute", "-execute"}} {
		if runHuaxinTrial(args, io.Discard) == nil {
			t.Fatal(args)
		}
	}
}

func TestHuaxinTrialPostClose(t *testing.T) {
	const day = "2026-12-16"
	closeAt := time.Date(2026, 12, 16, 7, 0, 0, 0, time.UTC)
	now := closeAt.Add(15 * time.Minute)
	s := trialSnapshot{Security: "600000.SH", Instrument: "stock", Schema: "market_snapshot.v1", Phase: "T", Day: 20261216,
		At: closeAt.Add(2 * time.Second), Level: "level1", Close: "10.4", Last: "10.4",
		Bids: []trialLevel{{1, "10.38", 300}, {2, "10.37", 100}}, Asks: []trialLevel{{1, "10.4", 100}}}
	if _, err := s.price(s.Security, day, now); err == nil {
		t.Fatal("closing quote passed as live")
	}
	s.postClose = true
	if price, err := s.price(s.Security, day, now); err != nil || price != "10.37" {
		t.Fatal(price, err)
	}
	for _, at := range []time.Time{closeAt.Add(-time.Hour), closeAt.Add(4 * time.Minute), closeAt.Add(time.Hour), now.Add(24 * time.Hour)} {
		if _, err := s.price(s.Security, day, at); err == nil {
			t.Fatal("accepted outside probe window", at)
		}
	}
	for _, change := range []func(*trialSnapshot){
		func(v *trialSnapshot) { v.At = closeAt.Add(-time.Second) },
		func(v *trialSnapshot) { v.At = v.At.Add(-24 * time.Hour) },
		func(v *trialSnapshot) { v.Day-- },
		func(v *trialSnapshot) { v.Level = "" },
		func(v *trialSnapshot) { v.Last = "10.41" },
		func(v *trialSnapshot) { v.Close, v.Last = "0.00", "0.00" },
	} {
		q := s
		change(&q)
		if _, err := q.price(q.Security, day, now); err == nil {
			t.Fatal("accepted invalid closing quote", q)
		}
	}
}

func trialFixture(t *testing.T, dsn string) (config.Config, string) {
	t.Helper()
	raw := fmt.Sprintf(`redis_profiles:
  paper: {source_id: fixture, worker_health_addr: "127.0.0.1:19522", test_receive_only: true, environment: test, asset_class: securities, url: "redis://127.0.0.1:1/0", database: {dsn: %q, expected_name: hx_trial_test}}
accounts:
  - {account_id: demo, environment: test, asset_class: securities, broker_id: huaxin, gateway_id: demo, redis_profile: paper, enabled: true, trading_enabled: false}
`, dsn)
	catalog, err := config.DecodeAccountRoutes(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := catalog.SecuritiesReviewConfig("paper")
	if err != nil {
		t.Fatal(err)
	}
	return cfg, strings.NewReplacer("test_receive_only: true", "test_receive_only: false", "trading_enabled: false", "trading_enabled: true").Replace(raw)
}

func trialPrivateFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "private.yaml")
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHuaxinTrialSender(t *testing.T) {
	receiver, raw := trialFixture(t, "postgres://localhost/hx_trial_test?sslmode=disable")
	path := trialPrivateFile(t, raw)
	cfg, err := trialSender(path, receiver)
	if err != nil || !cfg.Accounts[0].TradingEnabled || receiver.Accounts[0].TradingEnabled {
		t.Fatal("sender not explicitly isolated", err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := trialSender(path, receiver); err == nil {
		t.Fatal("publicly readable grant")
	}
	for _, change := range [][2]string{{"true", "false"}, {"source_id: fixture", "source_id: other"}, {"19522", "19523"}, {"demo", "other"}, {"localhost", "elsewhere"}, {"test_receive_only: false", "test_receive_only: true"}, {"environment: test", "environment: production"}} {
		path := trialPrivateFile(t, strings.ReplaceAll(raw, change[0], change[1]))
		if _, err := trialSender(path, receiver); err == nil {
			t.Fatal("accepted", change)
		}
	}
}

func TestHuaxinTrialAccess(t *testing.T) {
	receiver, raw := trialFixture(t, "postgres://localhost/hx_trial_test?sslmode=disable")
	receipts := strings.NewReplacer("test_receive_only: false", "test_receive_only: true", "trading_enabled: true", "trading_enabled: false").Replace(raw)
	source := trialPrivateFile(t, receipts)
	dir := filepath.Join(t.TempDir(), "access")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "private.yaml")
	base := []string{"-config", source, "-profile", "paper", "-account", "demo", "-sender", target}
	run := func(wantError bool, args ...string) map[string]any {
		t.Helper()
		var out bytes.Buffer
		err := runHuaxinTrialAccess(args, &out)
		if (err != nil) != wantError {
			t.Fatalf("unexpected access result: %v", err)
		}
		if wantError {
			if out.Len() != 0 || strings.Contains(err.Error(), "localhost") {
				t.Fatal("private configuration leaked")
			}
			return nil
		}
		var result map[string]any
		if json.Unmarshal(out.Bytes(), &result) != nil || strings.Contains(out.String(), "localhost") ||
			result["command_published"] != false || result["broker_ready"] != nil || result["environment"] != "test" {
			t.Fatal("unexpected grant claims")
		}
		return result
	}
	if run(false, base...)["sender_enabled"] != false {
		t.Fatal("check implicitly created a grant")
	}
	for i, value := range map[int]string{1: trialPrivateFile(t, raw), 3: "other", 5: "other", 7: source} {
		args := append([]string(nil), base...)
		args[i] = value
		run(true, append(args, "-enable")...)
	}
	run(true, append(base, "-execute")...)
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	run(true, append(base, "-enable")...)
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(source, target); err != nil {
		t.Fatal(err)
	}
	run(true, append(base, "-enable")...)
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if r := run(false, append(base, "-enable")...); r["sender_enabled"] != true || r["created"] != true {
		t.Fatal("grant missing")
	}
	first, err := os.Stat(target)
	if err != nil || first.Mode().Perm() != 0600 {
		t.Fatal("sender must be private")
	}
	if _, err := trialSender(target, receiver); err != nil {
		t.Fatal(err)
	}
	if run(false, base...)["sender_enabled"] != true || run(false, append(base, "-enable")...)["created"] != false {
		t.Fatal("existing grant was not recognized")
	}
	if current, err := os.Stat(target); err != nil || !os.SameFile(first, current) {
		t.Fatal("replaced existing grant")
	}
	if err := os.WriteFile(target, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	run(true, append(base, "-enable")...)
	if b, err := os.ReadFile(target); err != nil || string(b) != "unrelated" {
		t.Fatal("overwrote unrelated file")
	}
	if b, err := os.ReadFile(source); err != nil || string(b) != receipts {
		t.Fatal("mutated receipt config")
	}
}

type trialObserver struct {
	orders []trading.Order
	sent   []trading.CancelOrderRequest
	fail   bool
}

func (o *trialObserver) GetOrder(context.Context, string, string) (trading.Order, error) {
	if len(o.orders) == 0 {
		return trading.Order{}, errors.New("no further observations")
	}
	v := o.orders[0]
	o.orders = o.orders[1:]
	return v, nil
}
func (o *trialObserver) CancelOrder(_ context.Context, req trading.CancelOrderRequest, _ orderflow.CancelOptions) (orderflow.CancelOrderResult, error) {
	o.sent = append(o.sent, req)
	if o.fail {
		return orderflow.CancelOrderResult{}, errors.New("response lost")
	}
	return orderflow.CancelOrderResult{StreamID: "2-0", MessageID: "cancel"}, nil
}

func TestHuaxinTrialFollow(t *testing.T) {
	req := trading.SubmitOrderRequest{AccountID: "demo", GatewayOrderID: "trial", TradeDate: "2026-12-16", Symbol: "600000", Exchange: "SH", TradeSide: "B", Qty: 100, Price: 10}
	working := trading.Order{AccountID: "demo", GatewayOrderID: "trial", TradeDate: req.TradeDate, Symbol: req.Symbol, Exchange: "SH", TradeSide: "B", OrderQty: 100, LimitPrice: 10,
		OriginMessageID: "submit", CounterSessionID: "current", Status: "working", OrderID: 42, OrderStreamID: "entry", LeavesQty: 100}
	accepted, filled, cancelled, other := working, working, working, working
	accepted.Status = "accepted"
	filled.Status, filled.CumFilledQty, filled.LeavesQty, filled.IsTerminal = "filled", 100, 0, true
	cancelled.Status, cancelled.LeavesQty, cancelled.IsTerminal = "cancelled", 0, true
	other.CounterSessionID = "prior"
	t.Run("accepted then broker rejection", func(t *testing.T) {
		rejected := accepted
		rejected.Status, rejected.IsTerminal, rejected.RejectCode = "rejected", true, "BROKER_REJECTED"
		rejected.AdapterStatusCode, rejected.RejectMessage = -10, "counter not accepting orders"
		obs := &trialObserver{orders: []trading.Order{accepted, rejected}}
		var buf bytes.Buffer
		err := followTrial(t.Context(), obs, obs, req, "submit", "current", func(context.Context) error {
			t.Fatal("accepted receipt is not a working order")
			return nil
		}, json.NewEncoder(&buf))
		var got map[string]any
		if err != nil || len(obs.sent) != 0 || json.Unmarshal(buf.Bytes(), &got) != nil || got["status"] != "rejected" || got["message"] != rejected.RejectMessage || got["adapter_status_code"] != float64(-10) || got["cancel_published"] != false {
			t.Fatal(err, obs.sent, buf.String())
		}
	})
	for _, tc := range []struct {
		name                string
		orders              []trading.Order
		busy, fail, wantErr bool
		wantCancels         int
	}{
		{"working then terminal", []trading.Order{accepted, working, working, working, cancelled}, true, false, false, 1},
		{"filled before cancel", []trading.Order{accepted, filled}, false, false, false, 0},
		{"fill before ACK", []trading.Order{working, filled}, true, false, false, 0},
		{"prior session", []trading.Order{other}, false, false, true, 0},
		{"unknown outcome", []trading.Order{working, working}, false, true, true, 1},
		{"no event", []trading.Order{accepted}, false, false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs := &trialObserver{orders: tc.orders, fail: tc.fail}
			var buf bytes.Buffer
			ready := func(context.Context) error {
				if tc.busy {
					tc.busy = false
					return redisstream.ErrTrialAwaitingAck
				}
				return nil
			}
			err := followTrial(t.Context(), obs, obs, req, "submit", "current", ready, json.NewEncoder(&buf))
			if (err != nil) != tc.wantErr || len(obs.sent) != tc.wantCancels {
				t.Fatal(err, obs.sent, buf.String())
			}
			if len(obs.sent) > 0 && (obs.sent[0].GatewayOrderID != req.GatewayOrderID || obs.sent[0].CancelID != "trial-cancel") {
				t.Fatal(obs.sent)
			}
		})
	}
}
