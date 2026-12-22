package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/huaxin"
	"ti-relay-trader/internal/huaxin/testfixture"
	"ti-relay-trader/internal/redisstream"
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

func TestHuaxinTrialRetiredWrites(t *testing.T) {
	base := []string{"-config", "absent-config", "-profile", "paper", "-account", "demo",
		"-refresh-batch", "a", "-activity-batch", "b", "-security-id", "600000.SH", "-date", "2026-12-16"}
	for _, flags := range [][]string{
		{"-sender", "private-file", "-execute"},
		{"--execute=true", "--sender=private-file"},
		{"-post-close-probe", "-sender=private-file", "-execute"},
		{"-execute"}, {"-sender", "private-file"},
	} {
		var out bytes.Buffer
		err := runHuaxinTrial(append(base, flags...), &out)
		if err == nil || !strings.Contains(err.Error(), "/v1/orders") ||
			strings.Contains(err.Error(), "private-file") || out.Len() != 0 {
			t.Fatalf("expected read-only usage before configuration or IO, got %v, %q", err, out.String())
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

func TestHuaxinTrialSender(t *testing.T) {
	receiver, raw := testfixture.Profile(t, "postgres://localhost/hx_trial_test?sslmode=disable")
	path := testfixture.PrivateFile(t, raw)
	cfg, err := huaxin.Sender(path, receiver)
	if err != nil || !cfg.Accounts[0].TradingEnabled || receiver.Accounts[0].TradingEnabled {
		t.Fatal("sender not explicitly isolated", err)
	}
	receiver.Accounts[0].ProfileDailySnapshotSource = "paper/0"
	cfg, err = huaxin.Sender(path, receiver)
	if err != nil || cfg.Accounts[0].ProfileDailySnapshotSource != "" || receiver.Accounts[0].ProfileDailySnapshotSource != "paper/0" {
		t.Fatal("snapshot binding must remain exclusive to the receiver", err)
	}
	crossed := testfixture.PrivateFile(t, strings.Replace(raw, "gateway_id: demo", "gateway_id: demo, counter_trade_date: true", 1))
	if _, err := huaxin.Sender(crossed, receiver); err == nil {
		t.Fatal("accepted different trading day rules")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := huaxin.Sender(path, receiver); err == nil {
		t.Fatal("publicly readable grant")
	}
	for _, change := range [][2]string{{"true", "false"}, {"source_id: fixture", "source_id: other"}, {"19522", "19523"}, {"demo", "other"}, {"localhost", "elsewhere"}, {"test_receive_only: false", "test_receive_only: true"}, {"environment: test", "environment: production"}} {
		path := testfixture.PrivateFile(t, strings.ReplaceAll(raw, change[0], change[1]))
		if _, err := huaxin.Sender(path, receiver); err == nil {
			t.Fatal("accepted", change)
		}
	}
}

func TestHuaxinTrialAccess(t *testing.T) {
	receiver, raw := testfixture.Profile(t, "postgres://localhost/hx_trial_test?sslmode=disable")
	receipts := strings.NewReplacer("test_receive_only: false", "test_receive_only: true", "trading_enabled: true", "trading_enabled: false").Replace(raw)
	receipts = strings.Replace(receipts, "account_id: demo", "account_id: demo, daily_snapshots_enabled: true", 1)
	source := testfixture.PrivateFile(t, receipts)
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
	for i, value := range map[int]string{1: testfixture.PrivateFile(t, raw), 3: "other", 5: "other", 7: source} {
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
	if _, err := huaxin.Sender(target, receiver); err != nil {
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
