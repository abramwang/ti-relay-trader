package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"ti-relay-trader/internal/config"
)

// Explicit opt-in only. Do not start the portal, its worker, or any publisher.
func TestTerminalLedgerReadPreflight(t *testing.T) {
	livePath, testPath := os.Getenv("RELAY_PREFLIGHT_PORTAL"), os.Getenv("RELAY_PREFLIGHT_TEST_LEDGER")
	if livePath == "" || testPath == "" {
		t.Skip("requires both portal and test ledger preflight paths")
	}
	live, err := config.Load(livePath)
	if err != nil {
		t.Fatal("invalid portal config")
	}
	s := &portalServer{cfg: *live, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	mux := http.NewServeMux()
	closeDB, err := s.bindTerminalLedger(mux, testPath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	t.Logf("directory: live=%d test=%d", len(live.Accounts), len(s.testAccounts))
	for i, a := range s.testAccounts {
		id := url.PathEscape(a.AccountID)
		for _, item := range []struct{ kind, path string }{
			{"asset", "accounts/" + id + "/asset?enrich=false"},
			{"positions", "accounts/" + id + "/positions?enrich=false&limit=1"},
			{"orders", "orders?account_id=" + url.QueryEscape(a.AccountID) + "&limit=1"},
			{"fills", "fills?account_id=" + url.QueryEscape(a.AccountID) + "&limit=1"},
			{"transfers", "transfers?account_id=" + url.QueryEscape(a.AccountID) + "&limit=1"},
		} {
			out := httptest.NewRecorder()
			mux.ServeHTTP(out, httptest.NewRequestWithContext(ctx, "GET", terminalLedgerPrefix+"/v1/"+item.path, nil))
			if out.Code == http.StatusNotFound && item.kind == "asset" {
				t.Logf("test[%d]: no asset record", i)
				continue
			}
			var result struct {
				OK   bool                       `json:"ok"`
				Data map[string]json.RawMessage `json:"data"`
			}
			if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &result) != nil || !result.OK {
				t.Errorf("test[%d] %s: HTTP %d", i, item.kind, out.Code)
				continue
			}
			raw := result.Data[item.kind]
			if item.kind == "asset" {
				raw = append(append([]byte{'['}, raw...), ']')
			}
			var rows []struct {
				AccountID string `json:"account_id"`
			}
			if json.Unmarshal(raw, &rows) != nil {
				t.Errorf("test[%d]: malformed %s", i, item.kind)
				continue
			}
			for _, row := range rows {
				if row.AccountID != a.AccountID {
					t.Fatalf("test[%d]: wrong account in %s", i, item.kind)
				}
			}
			t.Logf("test[%d] %s: HTTP 200, sample rows=%d", i, item.kind, len(rows))
		}
	}
}
