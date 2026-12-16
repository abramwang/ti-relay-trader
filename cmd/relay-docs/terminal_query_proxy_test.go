package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This is an operator's short-lived login at the edge, NOT the upstream
// Relay header. Never follow redirects, use the shell proxy, or log the reply.
type operatorSession struct {
	Origin        string `json:"origin"`
	Account       string `json:"account_id"`
	Authorization string `json:"authorization"`
	Cookie        string `json:"cookie"`
}

func TestTerminalQueryProxyPreflight(t *testing.T) {
	path := os.Getenv("RELAY_PREFLIGHT_OPERATOR_SESSION")
	if path == "" {
		t.Skip("requires explicit operator session for read-only edge verification")
	}
	q := preflightTerminalQuery(t)
	if !filepath.IsAbs(path) || q.mode != terminalVerifyOnly {
		t.Fatal("requires verification-only mode and an absolute session path")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal("operator session unavailable")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || (info.Mode().Perm() != 0400 && info.Mode().Perm() != 0600) || info.Size() > 8192 {
		t.Fatal("operator session must be a private regular file")
	}
	var session operatorSession
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if d.Decode(&session) != nil || d.Decode(new(any)) != io.EOF ||
		session.Origin != q.origin || session.Account != q.account || (session.Authorization == "") == (session.Cookie == "") {
		t.Fatal("operator session does not match the verified account and origin")
	}
	if err := verifyTerminalEdge(session); err != nil {
		t.Fatal(err)
	}
}

func verifyTerminalEdge(s operatorSession) error {
	client := &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	selection := "/trade?terminal_scope=test&terminal_account=" + url.QueryEscape(s.Account)
	access := terminalQueryPrefix + url.PathEscape(s.Account) + "/access"
	// Repeat anonymously after login to catch accidentally shared caches.
	for _, loggedIn := range []bool{false, true, false} {
		for _, path := range []string{selection, access, "/trade"} {
			req, err := http.NewRequest(http.MethodGet, s.Origin+path, nil)
			if err != nil {
				return fmt.Errorf("invalid operator URL")
			}
			if loggedIn {
				if s.Authorization != "" {
					req.Header.Set("Authorization", s.Authorization)
				} else {
					req.Header.Set("Cookie", s.Cookie)
				}
			}
			resp, err := client.Do(req)
			if err != nil {
				return fmt.Errorf("operator GET failed")
			}
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
			resp.Body.Close()
			h := resp.Header
			mode := h.Values(terminalModeHeader)
			page := string(raw)
			if readErr != nil || len(raw) >= 2<<20 || len(h.Values(terminalProxyHeader)) != 0 ||
				strings.Contains(page, `id="testQueryButton"`) {
				return fmt.Errorf("unsafe or incomplete verification response")
			}
			if loggedIn && path != "/trade" {
				if len(mode) != 1 || mode[0] != terminalVerifyOnly || !strings.EqualFold(h.Get("Cache-Control"), "no-store") {
					return fmt.Errorf("missing protected verification marker or cache control (access path=%t)", path == access)
				}
				if path == access && (resp.StatusCode != 204 || len(raw) != 0) {
					return fmt.Errorf("unexpected verification endpoint result")
				}
				if path == selection && (resp.StatusCode != 200 || !strings.Contains(page, `data-test-ledger="true"`) ||
					!strings.Contains(page, `data-selected-account="`+s.Account+`"`)) {
					return fmt.Errorf("wrong simulation page")
				}
				continue
			}
			denied := resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 404
			if len(mode) != 0 || (!denied && (path == access || resp.StatusCode != 200 || !strings.Contains(page, `id="accountScopes"`))) {
				return fmt.Errorf("unexpected access outside the authorized simulation route (HTTP %d)", resp.StatusCode)
			}
		}
	}
	return nil
}

func TestTerminalQueryProxyLoopback(t *testing.T) {
	live, paper := terminalConfigs()
	for _, tc := range []string{"scoped", "not_authenticated", "missing_api", "shared_cache", "wrong_mode"} {
		t.Run(tc, func(t *testing.T) {
			const login = "Bearer offline-operator"
			s := &portalServer{cfg: live, testAccounts: paper.Accounts, testLedgerEvents: true}
			mux := http.NewServeMux()
			mux.HandleFunc("/trade", s.handleTradeTerminal)
			upstream := httptest.NewServer(mux)
			defer upstream.Close()
			target, _ := url.Parse(upstream.URL)
			proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
				r.SetURL(target)
				r.Out.Host = r.In.Host
				r.Out.Header.Del("Authorization")
				r.Out.Header.Del(terminalProxyHeader)
				if r.In.Header.Get("Authorization") == login && tc != "not_authenticated" &&
					(tc != "missing_api" || r.In.URL.Path == "/trade") {
					r.Out.Header.Set(terminalProxyHeader, proxyFixture())
				}
			}, ModifyResponse: func(resp *http.Response) error {
				if tc == "shared_cache" {
					resp.Header.Set("Cache-Control", "public")
				}
				return nil
			}}
			edge := httptest.NewUnstartedServer(proxy)
			host := edge.Listener.Addr().String()
			digest := sha256.Sum256([]byte(proxyFixture()))
			mode := terminalVerifyOnly
			if tc == "wrong_mode" {
				mode = terminalAllowQuery
			}
			s.testQuery = &terminalQuery{account: "paper", mode: mode, host: host, origin: "http://" + host, tokenDigest: digest[:]}
			mux.Handle(terminalQueryPrefix, s.testQuery)
			edge.Start()
			defer edge.Close()
			err := verifyTerminalEdge(operatorSession{Origin: edge.URL, Account: "paper", Authorization: login})
			if (tc == "scoped") != (err == nil) {
				t.Fatalf("unexpected verification result: %v", err)
			}
		})
	}
}
