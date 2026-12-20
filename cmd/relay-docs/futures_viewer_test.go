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
		{"POST", "/futures-test/v1/futures/order-command/reconcile", 405},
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
	for _, required := range []string{`data-terminal-prefix="/futures-test"`, `data-environment="test"`, `期货 TEST · 只读`, `href="/trade"`, `src="/futures-test/assets/trade-terminal.js`, `id="futuresCaptureStatus" role="status"`, `回报收件状态未知`} {
		if !strings.Contains(w.Body.String(), required) {
			t.Fatal("missing", required)
		}
	}
	sidebar := strings.Split(strings.Split(w.Body.String(), `<nav class="terminal-nav">`)[1], `</nav>`)[0]
	if strings.Contains(w.Body.String(), `src="/assets/`) || strings.Contains(sidebar, `data-view-link="performance"`) {
		t.Fatal("viewer linked production assets or securities controls")
	}
	for _, required := range []string{
		`id="futuresLogRead" type="submit" disabled`,
		`id="futuresLogExport" type="button" title="导出当前检索页" aria-label="导出当前检索页" disabled`,
		`id="futuresLogPrev" type="button" title="上一页日志" aria-label="上一页日志" disabled`,
		`id="futuresLogNext" type="button" title="下一页日志" aria-label="下一页日志" disabled`,
	} {
		if !strings.Contains(w.Body.String(), required) {
			t.Fatal("log controls must start disabled before account data loads", required)
		}
	}
	w = httptest.NewRecorder()
	s.handleTradeTerminal(w, httptest.NewRequest("GET", "/trade", nil))
	if strings.Contains(w.Body.String(), `/futures-test/`) || !strings.Contains(w.Body.String(), `data-terminal-prefix=""`) {
		t.Fatal("production page exposed TEST entry or used prefixed API")
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/futures-test/assets/futures-account.js", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "terminalPrefix") {
		t.Fatal("isolated asset unavailable")
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/futures-test/assets/futures-monitor.js", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "RelayFuturesMonitor") {
		t.Fatal("isolated monitoring asset unavailable")
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/futures-test/assets/futures-notices.js", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "RelayFuturesNotices") {
		t.Fatal("isolated notice controls asset unavailable")
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/futures-test/assets/futures-logs.js", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "RelayFuturesLogs") {
		t.Fatal("isolated log asset unavailable")
	}
}

func TestFuturesViewerTitleAndBrandDoNotRenameProductionTerminal(t *testing.T) {
	s, _ := viewerFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("page rendering must not contact backend")
	}))
	for _, trading := range []bool{false, true} {
		s.cfg.Service.FuturesTestTradingEnabled = trading
		h, err := s.futuresViewerHandler()
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/futures-test/", nil))
		if w.Code != 200 || !strings.Contains(w.Body.String(), "<title>relay期货量化交易系统</title>") {
			t.Fatalf("trading=%v: incorrect TEST terminal title", trading)
		}
		if !strings.Contains(w.Body.String(), "<strong>relay期货量化交易系统</strong>") || !strings.Contains(w.Body.String(), `aria-label="relay期货量化交易系统 总览"`) {
			t.Fatalf("trading=%v: incorrect TEST terminal brand", trading)
		}
	}
	w := httptest.NewRecorder()
	s.handleTradeTerminal(w, httptest.NewRequest("GET", "/trade", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "<title>Relay Trader - 交易终端</title>") {
		t.Fatal("production terminal title changed")
	}
	if !strings.Contains(w.Body.String(), "<strong>Relay Trader</strong>") || !strings.Contains(w.Body.String(), `aria-label="Relay Trader 总览"`) {
		t.Fatal("production terminal brand changed")
	}
}

func TestFuturesRuntimeLogsPageIsReadOnlyAndIndependent(t *testing.T) {
	s, h := viewerFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("runtime log HTML/assets must not call backend")
	}))
	for _, path := range []string{"/futures-test/logs", "/futures-test/assets/futures-runtime-logs.js", "/futures-test/assets/futures-runtime-logs.css", "/futures-test/assets/lucide-refresh-cw.svg", "/futures-test/assets/lucide-download.svg", "/futures-test/assets/lucide-chevron-left.svg", "/futures-test/assets/lucide-chevron-right.svg", "/futures-test/assets/lucide-LICENSE.txt"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(path, w.Code)
		}
		if path == "/futures-test/logs" {
			for _, value := range []string{`<title>系统运行日志 - relay期货量化交易系统</title>`, `data-terminal-prefix="/futures-test"`, `aria-current="page"`, `id="runtimeRefresh"`, `id="runtimeQueryRows"`, `id="futuresLogView"`, `非 OC 主机完整日志`} {
				if !strings.Contains(w.Body.String(), value) {
					t.Fatal("missing", value)
				}
			}
			for _, value := range []string{`/assets/trade-terminal.js`, `/assets/futures-execution.js`, `id="orderForm"`, `data-futures-test-trading="true"`} {
				if strings.Contains(w.Body.String(), value) {
					t.Fatal("runtime page must not load trading or market polling", value)
				}
			}
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/futures-test/logs", nil))
	if w.Code != 405 {
		t.Fatal(w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/futures-test/", nil))
	if !strings.Contains(w.Body.String(), `id="futuresRuntimeLogsLink"`) {
		t.Fatal("missing TEST navigation")
	}
	w = httptest.NewRecorder()
	s.handleTradeTerminal(w, httptest.NewRequest("GET", "/trade", nil))
	if strings.Contains(w.Body.String(), `id="futuresRuntimeLogsLink"`) {
		t.Fatal("TEST navigation leaked into production securities sidebar")
	}
}

func TestFuturesViewerLogsStayReadOnlyAndScopedToTestBackend(t *testing.T) {
	calls := 0
	_, h := viewerFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "GET" || r.URL.Path != "/v1/futures/logs" || r.URL.RawQuery != "account_id=600102001&kind=trade" {
			t.Error("wrong log forwarding")
		}
		w.Header().Set(futuresViewerHeader, futuresViewerMode)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"items":[]}}`))
	}))
	for _, method := range []string{"GET", "POST", "DELETE"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, "/futures-test/v1/futures/logs?account_id=600102001&kind=trade", nil))
		want := 405
		if method == "GET" {
			want = 200
		}
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}

func TestFuturesViewerWriteChecksBackendBeforeForwarding(t *testing.T) {
	for _, mode := range []string{futuresExecutionMode, futuresViewerMode, "production", ""} {
		t.Run(mode, func(t *testing.T) {
			var writes, probes atomic.Int32
			s, _ := viewerFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(futuresViewerHeader, mode)
				if r.Method == "GET" && r.URL.Path == "/v1/status" {
					probes.Add(1)
					return
				}
				writes.Add(1)
				raw, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.Path != "/v1/futures/orders" || string(raw) != `{"original":"1.000"}` || r.Header.Get("Origin") != "http://"+r.Host || r.Header.Get("Cookie") != "" {
					t.Error("incorrect TEST forwarding")
				}
				w.WriteHeader(202)
			}))
			s.cfg.Service.FuturesTestTradingEnabled = true
			h, err := s.futuresViewerHandler()
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", "http://relay.test/futures-test/v1/futures/orders", strings.NewReader(`{"original":"1.000"}`))
			r.Header.Set("Origin", "http://relay.test")
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Cookie", "prod=secret")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			want := 0
			status := 503
			if mode == futuresExecutionMode {
				want = 1
				status = 202
			}
			if w.Code != status || writes.Load() != int32(want) || probes.Load() != 1 {
				t.Fatal(w.Code, writes.Load(), probes.Load())
			}
		})
	}
}

func TestFuturesViewerWriteRejectsCrossOriginAndNonFutures(t *testing.T) {
	s, _ := viewerFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unsafe request contacted backend") }))
	s.cfg.Service.FuturesTestTradingEnabled = true
	h, err := s.futuresViewerHandler()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, origin, content, site string
		status                      int
	}{
		{"/v1/futures/orders", "http://evil.test", "application/json", "", 400},
		{"/v1/futures/orders", "http://relay.test", "text/plain", "", 400},
		{"/v1/futures/orders?override=true", "http://relay.test", "application/json", "", 400},
		{"/v1/futures/cancels", "", "application/json", "cross-site", 400},
		{"/v1/futures/order-command/reconcile", "http://evil.test", "application/json", "", 400},
		{"/v1/futures/trading-control", "http://evil.test", "application/json", "", 400},
		{"/v1/orders", "http://relay.test", "application/json", "", 405},
		{"/v1/accounts/600102001/asset/refresh", "http://relay.test", "application/json", "", 405},
	} {
		r := httptest.NewRequest("POST", "http://relay.test/futures-test"+tc.path, strings.NewReader(`{}`))
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Content-Type", tc.content)
		r.Header.Set("Sec-Fetch-Site", tc.site)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatal(tc, w.Code)
		}
	}
}

func TestFuturesSettingsPreserveOriginAndAccount(t *testing.T) {
	path := controlsPrefix + "futures/demo"
	s, _ := viewerFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(futuresViewerHeader, futuresExecutionMode)
		if r.URL.Path == "/v1/status" {
			return
		}
		c := accountControls{grant: controlGrant{Scope: "futures", Account: "demo", Origins: []string{"http://127.0.0.1:9092", "http://terminal.test"}}}
		if r.URL.Path != path || r.Header.Get("X-Relay-Operator-Key") != "" || !c.authorized(r) {
			w.WriteHeader(403)
		}
	}))
	s.cfg.Service.FuturesTestTradingEnabled = true
	h, err := s.futuresViewerHandler()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		host, addr, via string
		want            int
	}{
		{"127.0.0.1:9092", "127.0.0.1:9999", "", 200},
		{"127.0.0.1:9092", "127.0.0.1:9999", "192.168.0.2", 403},
		{"127.0.0.1:9092", "192.168.1.9:9999", "", 403},
		{"terminal.test", "192.168.1.9:9999", "10.1.2.3", 200},
		{"terminal.test", "192.168.1.9:9999", "192.0.2.1", 403},
		{"terminal.test", "192.0.2.1:9999", "", 403},
		{"other.test", "192.168.1.9:9999", "", 403},
	} {
		r := httptest.NewRequest("POST", "http://"+tc.host+futuresViewerPrefix+path, strings.NewReader("{}"))
		r.RemoteAddr = tc.addr
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://"+tc.host)
		r.Header.Set(controlAccountHeader, "demo")
		r.Header.Set("X-Relay-Operator-Key", "stale")
		if tc.via != "" {
			r.Header.Set("X-Forwarded-For", tc.via)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatal(tc, w.Code)
		}
	}
}

func TestFuturesViewerTradingControlRemainsTestScoped(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		var calls atomic.Int32
		s, _ := viewerFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(futuresViewerHeader, futuresExecutionMode)
			if r.Method == "GET" && r.URL.Path == "/v1/status" {
				return
			}
			raw, _ := io.ReadAll(r.Body)
			if r.URL.Path != "/v1/futures/trading-control" || string(raw) != `{"paused":true}` {
				t.Error("control forwarding changed")
			}
			calls.Add(1)
		}))
		s.cfg.Service.FuturesTestTradingEnabled = enabled
		h, err := s.futuresViewerHandler()
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "http://relay.test/futures-test/v1/futures/trading-control", strings.NewReader(`{"paused":true}`))
		r.Header.Set("Origin", "http://relay.test")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if enabled && (w.Code != 200 || calls.Load() != 1) || !enabled && (w.Code != 405 || calls.Load() != 0) {
			t.Fatal(enabled, w.Code, calls.Load())
		}
	}
}

func TestFuturesViewerForwardsOnlyReconciliationToTestBackend(t *testing.T) {
	var reconciles atomic.Int32
	s, _ := viewerFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(futuresViewerHeader, futuresExecutionMode)
		if r.Method == "GET" && r.URL.Path == "/v1/status" {
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.Path != "/v1/futures/order-command/reconcile" || string(raw) != `{"idempotency_key":"original"}` {
			t.Error("reconciliation changed into another request")
		}
		reconciles.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	s.cfg.Service.FuturesTestTradingEnabled = true
	h, err := s.futuresViewerHandler()
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "http://relay.test/futures-test/v1/futures/order-command/reconcile", strings.NewReader(`{"idempotency_key":"original"}`))
	r.Header.Set("Origin", "http://relay.test")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || reconciles.Load() != 1 {
		t.Fatal(w.Code, reconciles.Load())
	}
}
