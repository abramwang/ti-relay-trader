package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"ti-relay-trader/internal/terminalquery"
)

// No background daemon or public listener. Only the operator running this
// explicit preflight receives an in-memory session for the loopback check.
const localCheckHost = "127.0.0.1:19196"

func localCheckBinding(t *testing.T) (*terminalQuery, string) {
	t.Helper()
	path := os.Getenv("RELAY_PREFLIGHT_QUERY_CONFIG")
	if path == "" || os.Getenv("RELAY_PREFLIGHT_OPERATOR_SESSION") != "" {
		t.Fatal("requires the local binding without an external operator session")
	}
	q := preflightTerminalQuery(t)
	key, err := localCheckKey(path, q)
	if err != nil {
		t.Fatal(err)
	}
	return q, key
}

func TestTerminalQueryLocalOffline(t *testing.T) {
	if os.Getenv("RELAY_PREFLIGHT_LOCAL_VERIFY") != "offline" {
		t.Skip("requires explicit offline local verification")
	}
	localCheckBinding(t)
}

func TestTerminalQueryLocalPort(t *testing.T) {
	if os.Getenv("RELAY_PREFLIGHT_LOCAL_VERIFY") != "port" {
		t.Skip("requires explicit permission to check the loopback port")
	}
	localCheckBinding(t)
	listener, err := net.Listen("tcp4", localCheckHost)
	if err != nil {
		t.Fatal("local verification port unavailable; do not install the binding")
	}
	if err := listener.Close(); err != nil {
		t.Fatal("local verification port could not be released")
	}
}

func TestTerminalQueryLocalPreflight(t *testing.T) {
	if os.Getenv("RELAY_PREFLIGHT_LOCAL_VERIFY") != "installed" {
		t.Skip("requires explicit permission to verify the installed local portal")
	}
	q, key := localCheckBinding(t)
	listener, err := net.Listen("tcp4", localCheckHost)
	if err != nil {
		t.Fatal("local verification port unavailable")
	}
	if err := runLocalCheck(listener, "http://127.0.0.1:9092", q.account, key); err != nil {
		t.Fatal(err)
	}
}

func localCheckKey(path string, q *terminalQuery) (string, error) {
	invalid := errors.New("invalid private local verification binding")
	dir := filepath.Dir(path)
	if !filepath.IsAbs(path) || filepath.Base(path) != "verify.json" || q.mode != terminalVerifyOnly ||
		q.run != nil || q.host != localCheckHost || q.origin != "http://"+localCheckHost ||
		!regexp.MustCompile(`^[0-9]{1,32}$`).MatchString(q.account) {
		return "", invalid
	}
	keyPath := filepath.Join(dir, "operator.key")
	for _, p := range []string{dir, path, keyPath} {
		info, err := os.Lstat(p)
		if err != nil || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return "", invalid
		}
		if p == dir {
			if !info.IsDir() || info.Mode().Perm() != 0700 {
				return "", invalid
			}
		} else if !info.Mode().IsRegular() || info.Mode().Perm() != 0400 || (p == keyPath && info.Size() != 64) {
			return "", invalid
		}
	}
	key, err := os.ReadFile(keyPath)
	hash := sha256.Sum256(key)
	if err != nil || !regexp.MustCompile(`^[0-9a-f]{64}$`).Match(key) ||
		subtle.ConstantTimeCompare(hash[:], q.tokenDigest) != 1 {
		return "", invalid
	}
	return string(key), nil
}

func runLocalCheck(listener net.Listener, upstream, account, key string) error {
	defer listener.Close()
	host := listener.Addr().String()
	session := operatorSession{Origin: "http://" + host, Account: account,
		Authorization: "Bearer " + rand.Text()}
	server := &http.Server{ReadTimeout: 3 * time.Second, WriteTimeout: 9 * time.Second,
		IdleTimeout: 3 * time.Second, MaxHeaderBytes: 8192, Handler: localCheckHandler(session, host, upstream, key)}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	err := verifyTerminalEdge(session)
	server.Close()
	if serveErr := <-done; !errors.Is(serveErr, http.ErrServerClosed) {
		return errors.New("local verification listener failed")
	}
	return err
}

func localCheckHandler(session operatorSession, host, upstream, key string) http.Handler {
	selection := "/trade?terminal_scope=test&terminal_account=" + session.Account
	access := terminalQueryPrefix + session.Account + "/access"
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 7 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		credentials := r.Header.Values("Authorization")
		if r.Method != http.MethodGet || r.Host != host || r.ContentLength != 0 || r.URL.IsAbs() ||
			(r.RequestURI != selection && r.RequestURI != access) || len(credentials) != 1 ||
			subtle.ConstantTimeCompare([]byte(credentials[0]), []byte(session.Authorization)) != 1 {
			http.NotFound(w, r)
			return
		}
		// Never proxy client headers, cookies, redirects or arbitrary URLs.
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstream+r.RequestURI, nil)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		req.Host = host
		req.Header.Set(terminalProxyHeader, key)
		resp, err := client.Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if err != nil || len(body) >= 2<<20 || bytes.Contains(body, []byte(key)) {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		mode := resp.Header.Values(terminalModeHeader)
		cache := resp.Header.Values("Cache-Control")
		if len(mode) != 1 || mode[0] != terminalVerifyOnly || len(cache) != 1 || cache[0] != "no-store" ||
			len(resp.Header.Values(terminalProxyHeader)) != 0 ||
			(r.RequestURI == access && resp.StatusCode != 204) || (r.RequestURI == selection && resp.StatusCode != 200) {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set(terminalModeHeader, terminalVerifyOnly)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(resp.StatusCode)
		if len(body) != 0 {
			_, _ = w.Write(body)
		}
	})
}

func TestTerminalLocalBinding(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires python3")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "binding")
	file := filepath.Join(dir, "verify.json")
	tool := filepath.Join(root, "dummy")
	data := []byte("not an actual program")
	if err := os.WriteFile(tool, data, 0700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	prepare := func(account, digest string) error {
		cmd := exec.CommandContext(t.Context(), "python3", "../../scripts/prepare-terminal-local.py",
			"--directory", dir, "--account", account, "--routes", tool, "--relayctl", tool, "--sha256", digest)
		return cmd.Run()
	}
	if prepare("other", hash) == nil || prepare("0001", strings.Repeat("0", 64)) == nil {
		t.Fatal("accepted wrong account format or tool")
	}
	if err := prepare("0001", hash); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var opt terminalQueryOptions
	if opt.decode(f) != nil || opt.Account != "0001" || opt.ProgramDigest != hash || opt.AccessMode != terminalVerifyOnly {
		t.Fatal("not a pinned verification binding")
	}
	digest, _ := hex.DecodeString(opt.ProxyDigest)
	q := &terminalQuery{account: opt.Account, host: localCheckHost, mode: opt.AccessMode, origin: opt.Origin, tokenDigest: digest}
	key, err := localCheckKey(file, q)
	if err != nil || key == "" || prepare("0001", hash) == nil {
		t.Fatal("missing or replaceable key")
	}
	for _, bad := range []*terminalQuery{
		{account: q.account, host: q.host, origin: q.origin, tokenDigest: digest, mode: terminalAllowQuery},
		{account: q.account, host: q.host, origin: terminalTestOrigin, tokenDigest: digest, mode: q.mode},
		{account: q.account, host: q.host, origin: q.origin, tokenDigest: make([]byte, 32), mode: q.mode},
	} {
		if _, err := localCheckKey(file, bad); err == nil {
			t.Fatal("accepted a different mode, host or digest")
		}
	}
	for _, path := range []string{dir, file, filepath.Join(dir, "operator.key")} {
		info, err := os.Stat(path)
		if err != nil || os.Chmod(path, info.Mode().Perm()|0040) != nil {
			t.Fatal("cannot set up permission test")
		}
		if _, err := localCheckKey(file, q); err == nil || os.Chmod(path, info.Mode().Perm()) != nil {
			t.Fatal("unsafe permissions")
		}
	}
}

func TestTerminalLocalCheck(t *testing.T) {
	for _, mode := range []string{terminalVerifyOnly, terminalAllowQuery, "disabled"} {
		t.Run(mode, func(t *testing.T) {
			l, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			host := l.Addr().String()
			if other, err := net.Listen("tcp4", host); err == nil {
				other.Close()
				t.Fatal("listener is not exclusive")
			}
			live, paper := terminalConfigs()
			var log bytes.Buffer
			s := &portalServer{cfg: live, testAccounts: paper.Accounts, testLedgerEvents: true,
				logger: slog.New(slog.NewTextHandler(&log, nil))}
			mux := http.NewServeMux()
			mux.HandleFunc("/trade", s.handleTradeTerminal)
			if mode != "disabled" {
				hash := sha256.Sum256([]byte(proxyFixture()))
				s.testQuery = &terminalQuery{account: "paper", origin: "http://" + host, host: host, mode: mode, tokenDigest: hash[:]}
				mux.Handle(terminalQueryPrefix, s.testQuery)
			}
			var count atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() {
					if recover() != nil {
						t.Error("unexpected portal panic")
					}
				}()
				count.Add(1)
				if r.Method != "GET" || r.Host != host || r.Header.Get(terminalProxyHeader) != proxyFixture() ||
					r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
					t.Error("unexpected forwarded request")
				}
				mux.ServeHTTP(w, r)
			}))
			err = runLocalCheck(l, up.URL, "paper", proxyFixture())
			up.Close()
			want := int32(1)
			if mode == terminalVerifyOnly {
				want = 2
			}
			if log.Len() != 0 || (err == nil) != (mode == terminalVerifyOnly) || count.Load() != want {
				t.Fatalf("unexpected preflight result: requests=%d err=%v", count.Load(), err)
			}
			again, err := net.Listen("tcp4", host)
			if err != nil {
				t.Fatal("listener leaked")
			}
			again.Close()
		})
	}
}

func TestTerminalLocalRestrictions(t *testing.T) {
	var count atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set(terminalModeHeader, terminalVerifyOnly)
		io.WriteString(w, proxyFixture())
	}))
	defer up.Close()
	s := operatorSession{Account: "0001", Authorization: "Bearer " + rand.Text()}
	h := localCheckHandler(s, localCheckHost, up.URL, proxyFixture())
	const route = terminalQueryPrefix + "0001/access"
	for _, tc := range []struct{ method, path, host, auth string }{
		{"GET", route, localCheckHost, ""},
		{"GET", route, "localhost", s.Authorization},
		{"POST", route, localCheckHost, s.Authorization},
		{"GET", terminalQueryPrefix + "0002/access", localCheckHost, s.Authorization},
		{"GET", terminalQueryPrefix + "0001/refresh/" + terminalBatch, localCheckHost, s.Authorization},
		{"GET", "/trade?terminal_scope=production&terminal_account=0001", localCheckHost, s.Authorization},
		{"GET", route + "?a=b", localCheckHost, s.Authorization},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Host = tc.host
		r.Header.Set("Authorization", tc.auth)
		r.Header.Set(terminalProxyHeader, proxyFixture())
		out := httptest.NewRecorder()
		h.ServeHTTP(out, r)
		if out.Code != 404 || count.Load() != 0 {
			t.Fatal("invalid scope reached the portal")
		}
	}
	req := httptest.NewRequest("GET", "/trade?terminal_scope=test&terminal_account=0001", nil)
	req.Host = localCheckHost
	req.Header.Set("Authorization", s.Authorization)
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	if count.Load() != 1 || out.Code != http.StatusBadGateway || strings.Contains(out.Body.String(), proxyFixture()) {
		t.Fatal("upstream response leaked")
	}
}

func TestTerminalLocalBrowser(t *testing.T) {
	python := os.Getenv("RELAY_TERMINAL_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires local Playwright")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	root := t.TempDir()
	dir := filepath.Join(root, "operator")
	tool := filepath.Join(root, "dummy")
	data := []byte("not executable by the mock")
	if err := os.WriteFile(tool, data, 0700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	cmd := exec.CommandContext(ctx, python, "../../scripts/prepare-terminal-local.py",
		"--prepare-query", "--directory", dir, "--account", "0001", "--routes", tool,
		"--relayctl", tool, "--sha256", hex.EncodeToString(sum[:]))
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	opts, err := os.Open(filepath.Join(dir, "query.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer opts.Close()
	var opt terminalQueryOptions
	if opt.decode(opts) != nil || opt.AccessMode != terminalAllowQuery || opt.Account != "0001" || opt.Origin != "http://127.0.0.1:9092" {
		t.Fatal("bad local query binding")
	}
	live, paper := terminalConfigs()
	paper.Accounts[0].AccountID = opt.Account
	paper.Accounts[0].TradingEnabled = false
	s := &portalServer{cfg: live, testAccounts: paper.Accounts, testLedgerEvents: true,
		logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	mux := http.NewServeMux()
	s.bindPublicFiles(mux)
	mux.HandleFunc("/", s.handleHome)
	up := httptest.NewUnstartedServer(mux)
	defer up.Close()
	host := up.Listener.Addr().String()
	digest, _ := hex.DecodeString(opt.ProxyDigest)
	var executed, inspected atomic.Int32
	var batch atomic.Value
	s.testQuery = &terminalQuery{account: opt.Account, origin: "http://" + host, host: host,
		mode: terminalAllowQuery, tokenDigest: digest,
		run: func(_ context.Context, mode, id string) (terminalquery.Result, error) {
			switch mode {
			case "execute":
				executed.Add(1)
				batch.Store(id)
			case "inspect":
				if batch.Load() != id {
					t.Error("unexpected batch")
				}
				inspected.Add(1)
			default:
				t.Error("unexpected action")
			}
			one, zero := 1, 0
			return terminalquery.Result{Account: opt.Account, Batch: id, State: "completed",
				Asset:     terminalquery.Step{State: "completed", Rows: &one},
				Positions: &terminalquery.Step{State: "completed", Rows: &zero}}, nil
		}}
	mux.Handle(terminalQueryPrefix, s.testQuery)
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get(terminalProxyHeader) != "" {
			t.Error("unexpected credentials or write")
		}
		if r.URL.Path == "/v1/accounts" {
			io.WriteString(w, `{"ok":true,"data":{"accounts":[{"account_id":"live","environment":"production","broker_id":"huaxin","enabled":true}]}}`)
			return
		}
		io.WriteString(w, `{"ok":true,"data":{"environment":"production","status":"ok","dependencies":{}}}`)
	})
	mux.HandleFunc("/terminal-ledger/v1/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get(terminalProxyHeader) != "" {
			t.Error("unexpected ledger request")
		}
		if strings.HasSuffix(r.URL.Path, "/events/stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "event: relay.connected\ndata: {\"type\":\"relay.connected\",\"account_ids\":[\"0001\"]}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		key := filepath.Base(r.URL.Path)
		var rows any = []any{}
		if key == "asset" {
			rows = map[string]any{"account_id": "0001", "cash_available": 22}
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]any{key: rows}})
	})
	up.Start()
	cmd = exec.CommandContext(ctx, python, "-B", "../../tests/integration/terminal_local_refresh.py", dir, up.URL)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if executed.Load() != 1 || inspected.Load() != 1 {
		t.Fatalf("executed %d, inspected %d", executed.Load(), inspected.Load())
	}
}
