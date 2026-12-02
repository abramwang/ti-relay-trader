package main

import (
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"time"

	relayconfig "ti-relay-trader/internal/config"
	"ti-relay-trader/internal/httpx"
)

const futuresViewerPrefix = "/futures-test"
const futuresViewerHeader = "X-Relay-Viewer-Mode"
const futuresViewerMode = "test-futures-readonly.v1"

func readonlyViewerMarker(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(futuresViewerHeader, futuresViewerMode)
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
	proxy := &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Path = strings.TrimPrefix(p.In.URL.Path, futuresViewerPrefix)
			p.Out.URL.RawPath = ""
			p.SetURL(target)
			p.Out.Host = target.Host
			p.Out.Header.Del("Cookie")
			p.Out.Header.Del("Authorization")
			p.Out.Header.Del(futuresViewerHeader)
		},
		Transport: &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
			ResponseHeaderTimeout: 10 * time.Second, IdleConnTimeout: 60 * time.Second, MaxIdleConnsPerHost: 4},
		FlushInterval: -1,
		ModifyResponse: func(r *http.Response) error {
			if r.Header.Get(futuresViewerHeader) != futuresViewerMode || (r.StatusCode >= 300 && r.StatusCode < 400) {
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
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path != futuresViewerPrefix && !strings.HasPrefix(r.URL.Path, futuresViewerPrefix+"/") {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			httpx.WriteError(w, r, http.StatusMethodNotAllowed, httpx.CodeUnavailable, "TEST futures viewer is read-only", nil)
			return
		}
		if r.URL.EscapedPath() != r.URL.Path {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == futuresViewerPrefix {
			http.Redirect(w, r, futuresViewerPrefix+"/", http.StatusTemporaryRedirect)
			return
		}
		if r.URL.Path == futuresViewerPrefix+"/" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = tradeTerminalTemplate.Execute(w, map[string]string{
				"Environment": "test", "EnvironmentClass": "test", "EnvironmentLabel": "期货 TEST · 只读",
				"TerminalPrefix": futuresViewerPrefix, "FuturesOnly": "true",
			})
			return
		}
		path := strings.TrimPrefix(r.URL.Path, futuresViewerPrefix)
		switch path {
		case "/assets/trade-terminal.css", "/assets/futures-account.css", "/assets/research-costs.css",
			"/assets/echarts.min.js", "/assets/research-costs.js", "/assets/futures-execution.js",
			"/assets/trade-terminal.js", "/assets/futures-command-history.js", "/assets/futures-account.js":
			files.ServeHTTP(w, r)
		case "/v1/status", "/v1/futures/terminal", "/v1/futures/commands",
			"/v1/meridian/futures/instruments", "/v1/meridian/futures/snapshots", "/v1/meridian/futures/bars",
			"/v1/meridian/stream/futures/snapshots":
			proxy.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}), nil
}
