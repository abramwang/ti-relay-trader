package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/terminalquery"
)

const terminalBatch = "web-0123456789abcdef0123456789abcdef"
const terminalTestOrigin = "https://operator.invalid"
const terminalTestPath = terminalQueryPrefix + "demo/refresh/" + terminalBatch

func proxyFixture() string { return strings.Repeat("fixture-", 5) }

// Check only local configuration and a pinned release. No portal, network
// connection, command preflight, or command publication is started here.
func TestTerminalQueryFilesOffline(t *testing.T) {
	path := os.Getenv("RELAY_PREFLIGHT_QUERY_CONFIG")
	if path == "" {
		t.Skip("requires a private offline query configuration")
	}
	live, err := config.Load(os.Getenv("RELAY_PREFLIGHT_PORTAL"))
	if err != nil {
		t.Fatal("invalid live file")
	}
	paper, err := config.Load(os.Getenv("RELAY_PREFLIGHT_TEST_LEDGER"))
	if err != nil {
		t.Fatal("invalid ledger file")
	}
	cfg, err := terminalLedgerConfig(*live, *paper)
	if err != nil {
		t.Fatal("incompatible ledger files")
	}
	s := &portalServer{testLedgerEvents: true, testQueryScopes: make(map[string]string)}
	for _, a := range cfg.Accounts {
		s.testQueryScopes[a.AccountID] = terminalquery.Scope(*paper, a.AccountID)
	}
	if err := s.bindTerminalQuery(http.NewServeMux(), path); err != nil || s.testQuery == nil {
		t.Fatal("offline terminal binding check failed")
	}
}

func terminalTestRequest(method string) *http.Request {
	r := httptest.NewRequest(method, terminalTestOrigin+terminalTestPath, nil)
	r.RemoteAddr = "127.0.0.1:45832"
	r.Header.Set(terminalProxyHeader, proxyFixture())
	r.Header.Set("Origin", terminalTestOrigin)
	r.Header.Set("X-Relay-Intent", "refresh-test-asset-positions")
	return r
}

func TestTerminalQueryAccess(t *testing.T) {
	digest := sha256.Sum256([]byte(proxyFixture()))
	var modes []string
	q := &terminalQuery{account: "demo", host: "operator.invalid", origin: terminalTestOrigin, tokenDigest: digest[:],
		run: func(_ context.Context, mode, batch string) (terminalquery.Result, error) {
			modes = append(modes, mode)
			return terminalquery.Result{Batch: batch}, nil
		}}
	for _, bad := range []func(*http.Request){
		func(r *http.Request) { r.Header.Del(terminalProxyHeader) },
		func(r *http.Request) { r.Header.Set(terminalProxyHeader, strings.Repeat("z", 38)) },
		func(r *http.Request) { r.Header.Add(terminalProxyHeader, proxyFixture()) },
		func(r *http.Request) { r.Header.Del("Origin") },
		func(r *http.Request) { r.Header.Set("Origin", "http://operator.invalid") },
		func(r *http.Request) { r.Header.Del("X-Relay-Intent") },
		func(r *http.Request) { r.Header.Add("X-Relay-Intent", "ambiguous") },
		func(r *http.Request) { r.Host = "public.invalid" },
		func(r *http.Request) { r.RemoteAddr = "192.0.2.1:4567"; r.Header.Set("X-Forwarded-For", "127.0.0.1") },
		func(r *http.Request) { r.URL.RawQuery = "account_id=live" },
		func(r *http.Request) { r.URL.Path = strings.Replace(r.URL.Path, "demo", "live", 1) },
		func(r *http.Request) { r.URL.Path = strings.Replace(r.URL.Path, terminalBatch, "manual", 1) },
		func(r *http.Request) { r.URL.RawPath = "/unexpected" },
		func(r *http.Request) { r.ContentLength = -1 },
		func(r *http.Request) { r.Method = http.MethodPut },
	} {
		r := terminalTestRequest("POST")
		bad(r)
		w := httptest.NewRecorder()
		q.ServeHTTP(w, r)
		if w.Code < 400 || len(modes) != 0 || strings.Contains(w.Body.String(), proxyFixture()) {
			t.Fatal("allowed invalid request", w.Code)
		}
	}
	q.mu.Lock()
	w := httptest.NewRecorder()
	q.ServeHTTP(w, terminalTestRequest("POST"))
	q.mu.Unlock()
	if w.Code != 409 || len(modes) != 0 {
		t.Fatal("concurrent request not blocked")
	}
	for _, method := range []string{"GET", "POST"} {
		w = httptest.NewRecorder()
		q.ServeHTTP(w, terminalTestRequest(method))
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Code)
		}
	}
	if strings.Join(modes, ",") != "inspect,execute" {
		t.Fatal(modes)
	}
}

func bindTestTerminalQuery(t *testing.T, s *portalServer, mux *http.ServeMux, cfg config.Config) func(string) terminalquery.Result {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "relayctl")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-o", bin, "../relayctl").CombinedOutput(); err != nil {
		t.Fatalf("build relayctl: %v: %s", err, out)
	}
	code, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	catalog := fmt.Sprintf(`redis_profiles:
  paper: {source_id: fixture, worker_health_addr: %q, test_receive_only: true, environment: test, asset_class: securities, url: %q, database: {dsn: %q, expected_name: hx_intake_test}}
accounts:
  - {account_id: demo, environment: test, asset_class: securities, broker_id: huaxin, gateway_id: group, redis_profile: paper, enabled: true}
`, cfg.Worker.HealthAddr, cfg.Redis.URL, cfg.Database.DSN)
	path := filepath.Join(dir, "query.json")
	opt := terminalQueryOptions{Account: "demo", Origin: terminalTestOrigin, ProxyDigest: fmt.Sprintf("%x", sha256.Sum256([]byte(proxyFixture()))),
		Program: bin, ProgramDigest: fmt.Sprintf("%x", sha256.Sum256(code)), Routes: filepath.Join(dir, "routes.yaml")}
	save := func(file string, body []byte) {
		t.Helper()
		if err := os.WriteFile(file, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	save(opt.Routes, []byte(catalog))
	for _, change := range []func(*terminalQueryOptions){
		func(o *terminalQueryOptions) { o.Origin = "http://public.invalid" },
		func(o *terminalQueryOptions) { o.Account = "live" },
		func(o *terminalQueryOptions) { o.ProgramDigest = strings.Repeat("0", 64) },
		func(o *terminalQueryOptions) { o.ProxyDigest = "" },
	} {
		bad := opt
		change(&bad)
		body, _ := json.Marshal(bad)
		save(path, body)
		if err := s.bindTerminalQuery(mux, path); err == nil || s.testQuery != nil {
			t.Fatal("invalid configuration mounted")
		}
	}
	body, _ := json.Marshal(opt)
	save(path, body)
	if err := s.bindTerminalQuery(mux, path); err != nil {
		t.Fatal(err)
	}
	request := func(method string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, terminalTestRequest(method))
		return w
	}
	// A route file can change after startup. The tool must recheck the
	// portal's ledger and account scope before any network access.
	save(opt.Routes, []byte(strings.Replace(catalog, "gateway_id: group", "gateway_id: other", 1)))
	if w := request("POST"); w.Code != 503 || strings.Contains(w.Body.String(), dir) {
		t.Fatal("changed route not rejected", w.Code)
	}
	save(opt.Routes, []byte(catalog))
	return func(method string) terminalquery.Result {
		w := request(method)
		var r terminalquery.Result
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &r) != nil || strings.Contains(w.Body.String(), "message_id") {
			t.Errorf("private CLI response rejected: %d", w.Code)
		}
		return r
	}
}
