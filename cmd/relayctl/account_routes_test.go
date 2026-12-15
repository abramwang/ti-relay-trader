package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAccountRoutesCheckExample(t *testing.T) {
	example, err := os.ReadFile("../../config/account-routes.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.NewReplacer("redis://", "redis://user:redacted@", "postgres://", "postgres://user:redacted@").Replace(string(example))
	path := filepath.Join(t.TempDir(), "routes.yaml")
	if err := os.WriteFile(path, []byte(plan), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runAccountRoutesCheck([]string{"-config", path}, &out); err != nil {
		t.Fatal(err)
	}
	var report struct {
		OfflineOnly bool                `json:"offline_only"`
		Accounts    []accountRouteCheck `json:"accounts"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if !report.OfflineOnly || len(report.Accounts) != 3 || strings.Contains(out.String(), ".invalid") || strings.Contains(out.String(), "redacted") {
		t.Fatalf("unexpected offline report: %s", out.String())
	}
	for i, a := range report.Accounts {
		if a.TradingEnabled || a.PerformanceEnabled != (i == 0) {
			t.Fatalf("unexpected permissions: %+v", a)
		}
	}
	if a := report.Accounts[2]; a.AccountID != "paper-002" || a.Environment != "test" || a.AssetClass != "futures" ||
		a.RedisProfile != "futures-paper" || a.StreamPrefix != "relay:test:v1:ctp_example:paper-002" {
		t.Fatalf("unexpected futures route: %+v", a)
	}
}

func TestAccountRoutesCheckNoFallbackOrPartialOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid.yaml")
	if err := os.WriteFile(path, []byte("redis_profiles: redacted\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"-config", path}, {"-config", path, "unexpected"}} {
		var out bytes.Buffer
		err := runAccountRoutesCheck(args, &out)
		if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "redacted") {
			t.Fatalf("unexpected output or error: %d bytes, %v", out.Len(), err)
		}
	}
}

func TestAccountHandoffCheckRequiresExplicitSecuritiesInputs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid.yaml")
	if err := os.WriteFile(path, []byte("service: [redacted"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RELAY_CONFIG_PATH", path)
	const catalog = "../../config/account-routes.example.yaml"
	for _, args := range [][]string{
		nil,
		{"-config", catalog, "-profile", "securities-paper"},
		{"-config", catalog, "-profile", "futures-paper", "-legacy-config", path},
		{"-config", catalog, "-profile", "securities-paper", "-legacy-config", path},
		{"-config", path, "-profile", "securities-paper", "-legacy-config", path},
		{"-config", catalog, "-profile", "securities-paper", "-legacy-config", path, "redacted"},
	} {
		var out bytes.Buffer
		err := runAccountHandoffCheck(args, &out)
		if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "redacted") {
			t.Fatalf("unexpected output or error: %d bytes, %v", out.Len(), err)
		}
	}
}

func TestPerformanceScopeCheckRejectsAmbiguousOrIneligibleSelection(t *testing.T) {
	const catalog = "../../config/account-routes.example.yaml"
	t.Setenv("RELAY_CONFIG_PATH", catalog)
	digest := strings.Repeat("a", 64)
	for _, args := range [][]string{
		nil,
		{"-account", "live-001", "-expect-scope", digest},
		{"-config", catalog, "-account", "live-001"},
		{"-config", catalog, "-account", "live-001", "-expect-scope", "redacted"},
		{"-config", catalog, "-account", "live-001", "-account", "paper-001", "-expect-scope", digest},
		{"-config", catalog, "-account", "live-001", "-expect-scope", digest, "-persist"},
		{"-config", catalog, "-account", "paper-001", "-expect-scope", digest},
		{"-config", catalog, "-account", "paper-002", "-expect-scope", digest},
		{"-config", catalog, "-account", "live-001-funds", "-expect-scope", digest},
	} {
		var out bytes.Buffer
		err := runPerformanceScopeCheck(args, &out)
		if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "redacted") || strings.Contains(err.Error(), "binding not verified") {
			t.Fatalf("unexpected output or late rejection: %d bytes, %v", out.Len(), err)
		}
	}
}
