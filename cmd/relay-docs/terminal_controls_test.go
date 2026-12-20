package main

import (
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
)

func TestTerminalControlsBinding(t *testing.T) {
	cfg, sender := testfixture.Profile(t, "postgres://localhost/hx_trial_test?sslmode=disable")
	receiver := strings.NewReplacer("test_receive_only: false", "test_receive_only: true", "trading_enabled: true", "trading_enabled: false").Replace(sender)
	g := controlGrant{Scope: "test", Account: "demo", Profile: "paper",
		Origins: []string{"http://127.0.0.1:9092", "http://terminal.test"},
		Routes:  testfixture.PrivateFile(t, receiver), Sender: testfixture.PrivateFile(t, sender)}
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
		r := httptest.NewRequest("GET", g.Origins[1]+path, nil)
		r.RemoteAddr = "10.0.0.2:40000"
		s.handleTradeTerminal(w, r)
		if w.Code != 200 || strings.Contains(w.Body.String(), `id="paperCancelAll"`) != paper {
			t.Fatalf("controls mismatch for %s: status %d", path, w.Code)
		}
	}
	r := httptest.NewRequest("GET", g.Origins[0]+controlsPrefix+"test/demo", nil)
	r.RemoteAddr = "127.0.0.1:40000"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("controls exposed without matching account header: %d", w.Code)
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
		r := httptest.NewRequest("GET", g.Origins[1]+tc.path, nil)
		r.RemoteAddr = tc.peer
		w := httptest.NewRecorder()
		s.handleTradeTerminal(w, r)
		html := w.Body.String()
		if w.Code != 200 || strings.Contains(html, `id="paperCancelAll"`) != tc.direct ||
			strings.Contains(html, `id="trafficCredential"`) || strings.Contains(html, "解锁") {
			t.Errorf("incorrect intranet UI for %v", tc)
		}
	}
	for _, bad := range [][]string{nil, {"file://test"}, {"http://*"}, {"http://user@terminal.test"}, {"http://terminal.test/other"}} {
		invalid := g
		invalid.Origins = bad
		b, _ := json.Marshal([]controlGrant{invalid})
		if cleanup, err := s.bindControls(http.NewServeMux(), testfixture.PrivateFile(t, string(b)), api.Dependencies{}); err == nil {
			cleanup()
			t.Errorf("accepted invalid intranet grant: %v", bad)
		}
	}
}

func TestTerminalControlsIntranet(t *testing.T) {
	const origin = "http://terminal.test"
	c := accountControls{grant: controlGrant{Scope: "test", Account: "000001", Origins: []string{origin}}, paper: &hxTerminal{}}
	request := func(method string) *http.Request {
		r := httptest.NewRequest(method, origin+controlsPrefix+"test/000001", nil)
		r.RemoteAddr = "172.18.0.3:9092"
		r.Header.Set("X-Forwarded-For", "192.168.3.23, 10.0.0.4")
		r.Header.Set("X-Real-IP", "192.168.3.23")
		r.Header.Set(controlAccountHeader, c.grant.Account)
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
			func(r *http.Request) { r.Header.Del(controlAccountHeader) },
			func(r *http.Request) { r.Header.Set(controlAccountHeader, "000002") },
			func(r *http.Request) { r.Header.Add(controlAccountHeader, "000001") },
			func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") },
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
}

func TestTerminalSettingsOnly(t *testing.T) {
	const origin = "http://terminal.test"
	for _, scope := range []string{"production", "futures"} {
		c := accountControls{grant: controlGrant{Scope: scope, Account: "demo", Origins: []string{origin}}}
		body := `{"id":"` + strings.Repeat("a", 32) + `","day":"` + hxToday() + `","action":"cancel-all"}`
		r := httptest.NewRequest("POST", origin+controlsPrefix+scope+"/demo", strings.NewReader(body))
		r.RemoteAddr = "192.168.1.1:4000"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		r.Header.Set(controlAccountHeader, "demo")
		if !c.authorized(r) {
			t.Fatalf("%s settings rejected", scope)
		}
		w := httptest.NewRecorder()
		c.serve(w, r)
		if w.Code != 403 || !strings.Contains(w.Body.String(), "仅允许更新申报阈值") {
			t.Fatal("settings authority became order authority", scope)
		}
		r.Header.Del(controlAccountHeader)
		r.Header.Set("X-Relay-Operator-Key", "fixture")
		if c.authorized(r) {
			t.Fatal("legacy key granted access")
		}
	}
}
