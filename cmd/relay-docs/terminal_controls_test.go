package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/huaxin/testfixture"
	"ti-relay-trader/internal/terminalquery"
	"ti-relay-trader/internal/traffic"
)

func TestTerminalControlsBinding(t *testing.T) {
	cfg, sender := testfixture.Profile(t, "postgres://localhost/hx_trial_test?sslmode=disable")
	receiver := strings.NewReplacer("test_receive_only: false", "test_receive_only: true", "trading_enabled: true", "trading_enabled: false").Replace(sender)
	digest := sha256.Sum256([]byte(strings.Repeat("fixture-", 5)))
	g := controlGrant{Scope: "test", Account: "demo", Origin: "http://127.0.0.1:9092", Profile: "paper",
		IntranetOrigin: "http://terminal.test",
		Digest:         hex.EncodeToString(digest[:]), Routes: testfixture.PrivateFile(t, receiver), Sender: testfixture.PrivateFile(t, sender)}
	if err := os.Chmod(filepath.Dir(g.Sender), 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal([]controlGrant{g})
	if err != nil {
		t.Fatal(err)
	}
	s := &portalServer{logger: slog.Default(), testAccounts: cfg.Accounts, testQueryScopes: map[string]string{"demo": terminalquery.Scope(cfg, "demo")}}
	s.cfg.Service.Environment = config.EnvironmentProduction
	mux := http.NewServeMux()
	closeAll, err := s.bindControls(mux, testfixture.PrivateFile(t, string(raw)), api.Dependencies{})
	if err != nil {
		t.Fatal(err)
	}
	defer closeAll()
	for path, paper := range map[string]bool{"/trade": false, "/trade?terminal_scope=test&terminal_account=demo": true} {
		w := httptest.NewRecorder()
		s.handleTradeTerminal(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || strings.Contains(w.Body.String(), `id="paperCancelAll"`) != paper {
			t.Fatalf("controls mismatch for %s: status %d", path, w.Code)
		}
	}
	r := httptest.NewRequest("GET", g.Origin+controlsPrefix+"test/demo", nil)
	r.RemoteAddr = "127.0.0.1:40000"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("controls exposed without key: %d", w.Code)
	}
	for _, tc := range []struct {
		path   string
		peer   string
		direct bool
	}{
		{"/trade", "10.0.0.2:80", false},
		{"/trade?terminal_scope=test&terminal_account=demo", "10.0.0.2:80", true},
		{"/trade?terminal_scope=test&terminal_account=demo", "203.0.113.4:80", false},
	} {
		r := httptest.NewRequest("GET", g.IntranetOrigin+tc.path, nil)
		r.RemoteAddr = tc.peer
		w := httptest.NewRecorder()
		s.handleTradeTerminal(w, r)
		html := w.Body.String()
		if w.Code != 200 || strings.Contains(html, `data-intranet="true"`) != tc.direct ||
			strings.Contains(html, `id="trafficCredential"`) == tc.direct || strings.Contains(html, g.Digest) {
			t.Errorf("incorrect intranet UI for %v", tc)
		}
	}
	for _, bad := range []struct{ scope, origin string }{
		{"production", g.IntranetOrigin}, {"futures", g.IntranetOrigin}, {"test", "http://*"},
		{"test", "http://user@terminal.test"}, {"test", "http://terminal.test/other"},
	} {
		copy := g
		copy.Scope, copy.IntranetOrigin = bad.scope, bad.origin
		b, _ := json.Marshal([]controlGrant{copy})
		if close, err := s.bindControls(http.NewServeMux(), testfixture.PrivateFile(t, string(b)), api.Dependencies{}); err == nil {
			close()
			t.Errorf("accepted invalid intranet grant: %v", bad)
		}
	}
}

func TestTerminalControlsIntranet(t *testing.T) {
	const origin = "http://terminal.test"
	c := accountControls{grant: controlGrant{Scope: "test", Account: "000001", IntranetOrigin: origin}, paper: &hxTerminal{}}
	request := func(method string) *http.Request {
		r := httptest.NewRequest(method, origin+controlsPrefix+"test/000001", nil)
		r.RemoteAddr = "172.18.0.3:9092"
		r.Header.Set("X-Forwarded-For", "192.168.3.23, 10.0.0.4")
		r.Header.Set("X-Real-IP", "192.168.3.23")
		r.Header.Set(paperAccountHeader, c.grant.Account)
		if method == "POST" {
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", "application/json")
		}
		return r
	}
	for _, method := range []string{"GET", "POST"} {
		if !c.authorized(request(method)) {
			t.Fatalf("same-origin intranet %s rejected", method)
		}
		for _, change := range []func(*http.Request){
			func(r *http.Request) { r.Host = "other.test" },
			func(r *http.Request) { r.RemoteAddr = "203.0.113.4:8080" },
			func(r *http.Request) { r.Header.Add("X-Forwarded-For", "192.0.2.1") },
			func(r *http.Request) { r.Header.Set("X-Real-IP", "invalid") },
			func(r *http.Request) { r.Header.Set("Forwarded", "for=192.0.2.1") },
			func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
			func(r *http.Request) { r.Header.Set("Origin", "http://other.test") },
			func(r *http.Request) { r.Header.Del(paperAccountHeader) },
			func(r *http.Request) { r.Header.Set(paperAccountHeader, "000002") },
			func(r *http.Request) { r.Header.Add(paperAccountHeader, "000001") },
			func(r *http.Request) { r.Header.Set(operatorHeader, "unexpected") },
		} {
			r := request(method)
			change(r)
			if c.authorized(r) {
				t.Errorf("unexpected access: %v", r)
			}
		}
	}
	for _, header := range []string{"Origin", "Content-Type"} {
		r := request("POST")
		r.Header.Del(header)
		if c.authorized(r) {
			t.Errorf("POST accepted without %s", header)
		}
	}
	for _, scope := range []string{"production", "futures"} {
		c.grant.Scope = scope
		if c.authorized(request("POST")) {
			t.Errorf("granted %s access", scope)
		}
	}
}

func TestTerminalControlsAccess(t *testing.T) {
	secret := strings.Repeat("fixture-", 5)
	digest := sha256.Sum256([]byte(secret))
	c := accountControls{grant: controlGrant{Origin: "http://127.0.0.1:9092"}, digest: digest[:], scope: traffic.Scope{Environment: "production", Account: "demo"}}
	issue := func(change func(*http.Request)) int {
		r := httptest.NewRequest("POST", c.grant.Origin+controlsPrefix+"production/demo",
			strings.NewReader(`{"id":"`+strings.Repeat("a", 32)+`","day":"`+hxToday()+`","action":"cancel-all"}`))
		r.RemoteAddr = "127.0.0.1:1111"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", c.grant.Origin)
		r.Header.Set(operatorHeader, secret)
		if !c.authorized(r) {
			t.Fatal("local rejected")
		}
		if change != nil {
			change(r)
			if c.authorized(r) {
				t.Fatal("unsafe authorization")
			}
		}
		w := httptest.NewRecorder()
		c.serve(w, r)
		return w.Code
	}
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.Host = "other.invalid" },
		func(r *http.Request) { r.RemoteAddr = "192.0.2.1:4455" },
		func(r *http.Request) { r.Header.Set("Origin", "https://other.invalid") },
		func(r *http.Request) { r.Header.Set("X-Forwarded-For", "127.0.0.1") },
		func(r *http.Request) { r.Header.Del(operatorHeader) },
		func(r *http.Request) { r.Header.Set(operatorHeader, strings.Repeat("x", 40)) },
		func(r *http.Request) { r.Header.Add(operatorHeader, secret) },
		func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
	} {
		if issue(change) != 403 {
			t.Fatal("unsafe request passed")
		}
	}
	if issue(nil) != 403 {
		t.Fatal("settings authority became production order authority")
	}
}
