package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	relayconfig "ti-relay-trader/internal/config"
)

func viewerFixture(t *testing.T, backend http.Handler) (*portalServer, http.Handler) {
	t.Helper()
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)
	cfg := relayconfig.Default()
	cfg.Service.Environment = relayconfig.EnvironmentProduction
	cfg.Service.FuturesTestViewerURL = upstream.URL
	s := &portalServer{cfg: cfg, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h, err := s.futuresViewerHandler()
	if err != nil {
		t.Fatal(err)
	}
	return s, h
}

func TestFuturesViewerRoutesOnlyExplicitReadPaths(t *testing.T) {
	var calls atomic.Int32
	_, h := viewerFixture(t, readonlyViewerMarker(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/futures/terminal" || r.URL.RawQuery != "account_id=fixture" {
			t.Errorf("wrong request: %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("production browser credentials forwarded")
		}
		w.Header().Set("Set-Cookie", "unwanted=true")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true,"data":{"mode":"query_observation_only"}}`)
	})))
	req := httptest.NewRequest("GET", "/futures-test/v1/futures/terminal?account_id=fixture", nil)
	req.Header.Set("Cookie", "production-session=private")
	req.Header.Set("Authorization", "Bearer production-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || w.Header().Get("Set-Cookie") != "" || w.Header().Get("Cache-Control") != "no-store" || calls.Load() != 1 {
		t.Fatal(w.Code, w.Body.String(), w.Header(), calls.Load())
	}
	for _, c := range []struct {
		method, path string
		status       int
	}{
		{"POST", "/futures-test/v1/futures/orders", 405},
		{"POST", "/futures-test/v1/futures/cancels", 405},
		{"POST", "/futures-test/v1/accounts/fixture/asset/refresh", 405},
		{"DELETE", "/futures-test/v1/futures/terminal", 405},
		{"GET", "/futures-test/v1/accounts", 404},
		{"GET", "/futures-test/v1/orders", 404},
		{"GET", "/futures-test/raw/config/private.yaml", 404},
		{"GET", "/futures-test/assets/", 404},
		{"GET", "/futures-test/assets/../main.go", 404},
		{"GET", "/futures-test/v1/%66utures/terminal", 404},
		{"GET", "/v1/futures/terminal", 404},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
		if w.Code != c.status || calls.Load() != 1 {
			t.Fatalf("%s %s: %d calls=%d", c.method, c.path, w.Code, calls.Load())
		}
	}
}

func TestFuturesViewerRejectsUnmarkedOrRedirectingUpstream(t *testing.T) {
	for _, scenario := range []string{"production", "missing_marker", "redirect"} {
		t.Run(scenario, func(t *testing.T) {
			_, h := viewerFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if scenario == "production" {
					w.Header().Set(futuresViewerHeader, "production")
				}
				if scenario == "redirect" {
					w.Header().Set(futuresViewerHeader, futuresViewerMode)
					w.Header().Set("Location", "/v1/accounts")
					w.WriteHeader(302)
				}
				io.WriteString(w, "production-body-secret")
			}))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/futures-test/v1/status", nil))
			if w.Code != 502 || strings.Contains(w.Body.String(), "production-body-secret") || w.Header().Get("Location") != "" {
				t.Fatal(w.Code, w.Body.String(), w.Header())
			}
		})
	}
}

func TestFuturesViewerPageAndProductionLinkRemainSeparate(t *testing.T) {
	s, h := viewerFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("HTML/assets must not contact backend") }))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/futures-test/", nil))
	for _, required := range []string{`data-terminal-prefix="/futures-test"`, `data-environment="test"`, `期货 TEST · 只读`, `href="/trade"`, `src="/futures-test/assets/trade-terminal.js`} {
		if !strings.Contains(w.Body.String(), required) {
			t.Fatal("missing", required)
		}
	}
	sidebar := strings.Split(strings.Split(w.Body.String(), `<nav class="terminal-nav">`)[1], `</nav>`)[0]
	if strings.Contains(w.Body.String(), `src="/assets/`) || strings.Contains(sidebar, `data-view-link="performance"`) {
		t.Fatal("viewer linked production assets or securities controls")
	}
	w = httptest.NewRecorder()
	s.handleTradeTerminal(w, httptest.NewRequest("GET", "/trade", nil))
	if !strings.Contains(w.Body.String(), `id="isolatedFuturesLink"`) || !strings.Contains(w.Body.String(), `data-terminal-prefix=""`) {
		t.Fatal("production page missing isolated entry or using prefixed API")
	}
	s.cfg.Service.FuturesTestViewerURL = ""
	w = httptest.NewRecorder()
	s.handleTradeTerminal(w, httptest.NewRequest("GET", "/trade", nil))
	if strings.Contains(w.Body.String(), `id="isolatedFuturesLink"`) {
		t.Fatal("disabled temporary mount still has a production entry")
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/futures-test/assets/futures-account.js", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "terminalPrefix") {
		t.Fatal("isolated asset unavailable")
	}
}
