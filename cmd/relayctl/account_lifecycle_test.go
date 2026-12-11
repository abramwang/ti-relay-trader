package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

func TestLifecycleCLIDryRunNoDatabaseAndInputGuards(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Database.DSN = "postgres://invalid.invalid:1/offline?connect_timeout=1"
	cfg.Database.ExpectedName = "offline"
	cfg.Accounts = []config.AccountRouteConfig{{AccountID: "a", BrokerID: "huaxin", GatewayID: "a", StreamPrefix: "relay:test:v1:huaxin:a", Enabled: false}}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(dir, "events.json")
	e := ledger.AccountLifecycleEvent{Environment: "test", EventID: "e", AccountID: "a", EffectiveDate: "2026-12-08", Action: "trading_paused", Reason: "test", EvidenceRef: "fixture", RecordedBy: "test"}
	write := func(items []ledger.AccountLifecycleEvent) {
		t.Helper()
		body, err := json.Marshal(items)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(input, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"-config", path, "-input", input}
	write([]ledger.AccountLifecycleEvent{e})
	if err := runAccountLifecycleRecord(args); err != nil {
		t.Fatalf("dry-run contacted DB or rejected disabled account: %v", err)
	}
	write([]ledger.AccountLifecycleEvent{e, e})
	if err := runAccountLifecycleRecord(args); err == nil {
		t.Fatal("duplicate accepted")
	}
	e.Environment = "production"
	write([]ledger.AccountLifecycleEvent{e})
	if err := runAccountLifecycleRecord(args); err == nil {
		t.Fatal("environment mismatch accepted")
	}
	e.Environment = "test"
	e.AccountID = "unknown"
	write([]ledger.AccountLifecycleEvent{e})
	if err := runAccountLifecycleRecord(args); err == nil {
		t.Fatal("unknown account accepted")
	}
	e.AccountID = "a"
	write([]ledger.AccountLifecycleEvent{e})
	f, err := os.OpenFile(input, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("[]")
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := runAccountLifecycleRecord(args); err == nil {
		t.Fatal("trailing JSON accepted")
	}
}
