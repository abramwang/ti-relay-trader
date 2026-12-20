package main

import (
	"context"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	relayconfig "ti-relay-trader/internal/config"
	"ti-relay-trader/internal/httpx"
)

const futuresViewerPrefix = "/futures-test"
const futuresViewerHeader = "X-Relay-Viewer-Mode"
const futuresViewerMode = "test-futures-readonly.v1"
const futuresExecutionMode = "test-futures-execution.v1"

var futuresRuntimeLogsTemplate = template.Must(template.ParseFS(portalAssets, "web/templates/futures_runtime_logs.html"))

func isFuturesSettingsPath(path string) bool {
	account, ok := strings.CutPrefix(path, futuresViewerPrefix+controlsPrefix+"futures/")
	return ok && account != "" && account != "." && account != ".." && !strings.Contains(account, "/")
}

func readonlyViewerMarker(next http.Handler) http.Handler {
	return futuresViewerMarker(next, false)
}

func futuresViewerMarker(next http.Handler, execution bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mode := futuresViewerMode
		if execution {
			mode = futuresExecutionMode
		}
		w.Header().Set(futuresViewerHeader, mode)
		next.ServeHTTP(w, r)
	})
}

func (s *portalServer) futuresViewerHandler() (http.Handler, error) {
	target, err := relayconfig.ParseFuturesTestViewerURL(s.cfg.Service.FuturesTestViewerURL)
	if err != nil {
		return nil, err
	}
	assets, err := fs.Sub(portalAssets, "web/static")
	if err != nil {
		return nil, err
	}
	files := http.StripPrefix(futuresViewerPrefix+"/assets/", http.FileServer(http.FS(assets)))
	execution := s.cfg.Service.FuturesTestTradingEnabled
	modeAllowed := func(mode string) bool { return mode == futuresViewerMode || execution && mode == futuresExecutionMode }
	proxy := &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Path = strings.TrimPrefix(p.In.URL.Path, futuresViewerPrefix)
			p.Out.URL.RawPath = ""
			p.SetURL(target)
			p.Out.Host = target.Host
			p.Out.Header.Del("X-Relay-Operator-Key")
			if isFuturesSettingsPath(p.In.URL.Path) {
				p.Out.Host = p.In.Host
				// Preserve the original request boundary across the loopback hop.
				peer, _, _ := net.SplitHostPort(p.In.RemoteAddr)
				if !net.ParseIP(peer).IsLoopback() || len(p.In.Header.Values("X-Forwarded-For")) != 0 {
					p.SetXForwarded()
				}
				scheme, _, _ := strings.Cut(controlOrigin(p.In), "://")
				p.Out.Header.Set("X-Forwarded-Proto", scheme)
			} else {
				p.Out.Header.Del(controlAccountHeader)
			}
			p.Out.Header.Del("Cookie")
			p.Out.Header.Del("Authorization")
			p.Out.Header.Del(terminalProxyHeader)
			p.Out.Header.Del(futuresViewerHeader)
			if !isFuturesSettingsPath(p.In.URL.Path) && p.In.Method == http.MethodPost && p.In.Header.Get("Origin") != "" {
				p.Out.Header.Set("Origin", target.String())
			}
		},
		Transport: &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
			ResponseHeaderTimeout: 10 * time.Second, IdleConnTimeout: 60 * time.Second, MaxIdleConnsPerHost: 4},
		FlushInterval: -1,
		ModifyResponse: func(r *http.Response) error {
			if !modeAllowed(r.Header.Get(futuresViewerHeader)) || (r.StatusCode >= 300 && r.StatusCode < 400) {
				return errors.New("TEST read-only viewer identity missing")
			}
			r.Header.Del("Set-Cookie")
			r.Header.Set("Cache-Control", "no-store")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, _ error) {
			httpx.WriteError(w, r, http.StatusBadGateway, httpx.CodeUnavailable, "independent TEST futures viewer unavailable", nil)
		},
	}
	probe := &http.Client{Transport: proxy.Transport, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path != futuresViewerPrefix && !strings.HasPrefix(r.URL.Path, futuresViewerPrefix+"/") {
			http.NotFound(w, r)
			return
		}
		writePath := isFuturesSettingsPath(r.URL.Path) || r.URL.Path == futuresViewerPrefix+"/v1/futures/orders" || r.URL.Path == futuresViewerPrefix+"/v1/futures/cancels" || r.URL.Path == futuresViewerPrefix+"/v1/futures/orders/preview" || r.URL.Path == futuresViewerPrefix+"/v1/futures/order-command/reconcile" || r.URL.Path == futuresViewerPrefix+"/v1/futures/trading-control"
		write := execution && writePath && r.Method == http.MethodPost
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !write {
			w.Header().Set("Allow", "GET, HEAD")
			httpx.WriteError(w, r, http.StatusMethodNotAllowed, httpx.CodeUnavailable, "TEST futures viewer is read-only", nil)
			return
		}
		if r.URL.EscapedPath() != r.URL.Path {
			http.NotFound(w, r)
			return
		}
		if isFuturesSettingsPath(r.URL.Path) && controlOrigin(r) == "" {
			httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeBadRequest, "terminal origin not allowed", nil)
			return
		}
		if write {
			typ, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
			origin, originErr := url.Parse(r.Header.Get("Origin"))
			if mediaErr != nil || typ != "application/json" || r.URL.RawQuery != "" || r.Header.Get("Sec-Fetch-Site") == "cross-site" ||
				(r.Header.Get("Origin") != "" && (originErr != nil || origin.Host != r.Host || (origin.Scheme != "http" && origin.Scheme != "https"))) {
				httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "same-origin JSON TEST intention required", nil)
				return
			}
			// Verify the dedicated execution backend BEFORE forwarding a write.
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			check, _ := http.NewRequestWithContext(ctx, http.MethodGet, target.String()+"/v1/status", nil)
			res, err := probe.Do(check)
			valid := err == nil && res.StatusCode == 200 && res.Header.Get(futuresViewerHeader) == futuresExecutionMode
			if res != nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 32768))
				res.Body.Close()
			}
			if !valid {
				httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "dedicated TEST execution backend unavailable; no command forwarded", nil)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			proxy.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == futuresViewerPrefix {
			http.Redirect(w, r, futuresViewerPrefix+"/", http.StatusTemporaryRedirect)
			return
		}
		if r.URL.Path == futuresViewerPrefix+"/" || r.URL.Path == futuresViewerPrefix+"/logs" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			data := map[string]string{
				"Environment": "test", "EnvironmentClass": "test", "EnvironmentLabel": "期货 TEST · 只读",
				"TerminalPrefix": futuresViewerPrefix, "FuturesOnly": "true",
			}
			if execution {
				data["FuturesTrading"], data["EnvironmentLabel"] = "true", "期货 TEST"
			}
			if r.URL.Path == futuresViewerPrefix+"/logs" {
				_ = futuresRuntimeLogsTemplate.Execute(w, data)
			} else {
				_ = tradeTerminalTemplate.Execute(w, data)
			}
			return
		}
		path := strings.TrimPrefix(r.URL.Path, futuresViewerPrefix)
		if execution && isFuturesSettingsPath(r.URL.Path) {
			proxy.ServeHTTP(w, r)
			return
		}
		switch path {
		case "/assets/trade-terminal.css", "/assets/futures-account.css", "/assets/research-costs.css",
			"/assets/futures-trading-control.js",
			"/assets/futures-runtime-logs.css", "/assets/futures-runtime-logs.js",
			"/assets/lucide-refresh-cw.svg", "/assets/lucide-download.svg", "/assets/lucide-chevron-left.svg", "/assets/lucide-chevron-right.svg", "/assets/lucide-LICENSE.txt",
			"/assets/echarts.min.js", "/assets/research-costs.js", "/assets/futures-execution.js",
			"/assets/trade-terminal.js", "/assets/trade-controls.js", "/assets/futures-command-history.js", "/assets/futures-account.js", "/assets/futures-monitor.js", "/assets/futures-notices.js", "/assets/futures-logs.js":
			files.ServeHTTP(w, r)
		case "/v1/status", "/v1/futures/terminal", "/v1/futures/commands", "/v1/futures/logs",
			"/v1/meridian/futures/instruments", "/v1/meridian/futures/snapshots", "/v1/meridian/futures/bars",
			"/v1/meridian/stream/futures/snapshots":
			proxy.ServeHTTP(w, r)
		case "/v1/futures/order-command", "/v1/futures/cancel-command", "/v1/futures/trading-control":
			if execution {
				proxy.ServeHTTP(w, r)
			} else {
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}), nil
}
