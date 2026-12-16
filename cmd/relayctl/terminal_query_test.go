package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ti-relay-trader/internal/terminalquery"
)

func TestTerminalTestRefreshConfig(t *testing.T) {
	raw, err := os.ReadFile("../../config/account-routes.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "routes.yaml")
	catalog := strings.Replace(string(raw), "  securities-paper:\n", "  securities-paper:\n    test_receive_only: true\n", 1)
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(catalog)
	routes, err := loadRouteCatalog(file)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := routes.SecuritiesReviewConfig("securities-paper")
	if err != nil {
		t.Fatal(err)
	}
	req := terminalquery.Request{Account: "paper-001", Mode: "check", Scope: terminalquery.Scope(cfg, "paper-001")}
	body, _ := json.Marshal(req)
	var out bytes.Buffer
	if err := runTerminalTestRefresh([]string{file}, bytes.NewReader(body), &out); err != nil ||
		!strings.Contains(out.String(), `"state":"configured"`) || strings.Contains(out.String(), req.Scope) {
		t.Fatal("offline check or output scope failed", err)
	}
	reject := func(input string) {
		t.Helper()
		out.Reset()
		if err := runTerminalTestRefresh([]string{file}, strings.NewReader(input), &out); err == nil || out.Len() != 0 {
			t.Fatal("unexpected terminal grant")
		}
	}
	for _, bad := range []string{
		string(body) + "{}", strings.Replace(string(body), "check", "order.submit", 1),
		strings.Replace(string(body), "check", "execute", 1), strings.Replace(string(body), "paper-001", "live-001", 1),
		strings.Replace(string(body), req.Scope, "", 1), strings.Replace(string(body), "check", "inspect", 1),
	} {
		reject(bad)
	}
	for _, other := range []string{
		string(raw), strings.Replace(catalog, "paper-redis.invalid", "other.invalid", 1),
		strings.Replace(catalog, "paper-db.invalid", "other.invalid", 1),
		strings.Replace(catalog, "gateway_id: paper-001", "gateway_id: another", 1),
		strings.Replace(catalog, "redis_profile: securities-paper\n    enabled: true", "redis_profile: securities-paper\n    enabled: false", 1),
	} {
		write(other)
		reject(string(body))
	}
}
