package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ti-relay-trader/internal/terminalquery"
)

const terminalProxyHeader = "X-Relay-Test-Query-Access"
const terminalQueryPrefix = "/terminal-query/v1/accounts/"
const terminalModeHeader = "X-Relay-Test-Query-Mode"
const terminalVerifyOnly = "verify_only"
const terminalAllowQuery = "query"

type terminalQueryOptions struct {
	AccessMode    string `json:"access_mode"`
	Account       string `json:"account_id"`
	Origin        string `json:"origin"`
	ProxyDigest   string `json:"proxy_token_sha256"`
	Program       string `json:"relayctl"`
	ProgramDigest string `json:"relayctl_sha256"`
	Routes        string `json:"routes"`
}

type terminalQuery struct {
	account, origin, host string
	mode                  string
	tokenDigest           []byte
	run                   func(context.Context, string, string) (terminalquery.Result, error)
	mu                    sync.Mutex
}

var errTerminalQuery = errors.New("terminal TEST query configuration or tool could not be verified")

// The config is a flat, exact set of strings. Reject duplicate keys rather
// than letting a later value override the verifier's account or mode.
func (o *terminalQueryOptions) decode(r io.Reader) error {
	fields := map[string]*string{
		"access_mode": &o.AccessMode, "account_id": &o.Account, "origin": &o.Origin,
		"proxy_token_sha256": &o.ProxyDigest, "relayctl": &o.Program,
		"relayctl_sha256": &o.ProgramDigest, "routes": &o.Routes,
	}
	d := json.NewDecoder(r)
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return errTerminalQuery
	}
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		dest := fields[key]
		if err != nil || !ok || dest == nil || d.Decode(dest) != nil || *dest == "" {
			return errTerminalQuery
		}
		delete(fields, key)
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') || len(fields) != 0 || d.Decode(new(any)) != io.EOF {
		return errTerminalQuery
	}
	if o.AccessMode != terminalVerifyOnly && o.AccessMode != terminalAllowQuery {
		return errTerminalQuery
	}
	return nil
}

// Only a local authenticated proxy can grant access. A bare public portal,
// client scope flags and forwarded scheme/identity headers grant nothing.
func (q *terminalQuery) authorized(r *http.Request) bool {
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	values := r.Header.Values(terminalProxyHeader)
	if err != nil || !net.ParseIP(ip).IsLoopback() || r.Host != q.host || len(values) != 1 || len(values[0]) < 32 {
		return false
	}
	sum := sha256.Sum256([]byte(values[0]))
	return subtle.ConstantTimeCompare(q.tokenDigest, sum[:]) == 1
}

func (s *portalServer) bindTerminalQuery(mux *http.ServeMux, path string) error {
	if path == "" {
		return nil
	}
	if !s.testLedgerEvents || !filepath.IsAbs(path) {
		return errTerminalQuery
	}
	file, err := os.Open(path)
	if err != nil {
		return errTerminalQuery
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || (info.Mode().Perm() != 0400 && info.Mode().Perm() != 0600) || info.Size() > 8192 {
		return errTerminalQuery
	}
	var opt terminalQueryOptions
	if opt.decode(file) != nil {
		return errTerminalQuery
	}
	scope := s.testQueryScopes[opt.Account]
	u, err := url.Parse(opt.Origin)
	if scope == "" || err != nil || u.Hostname() == "" || u.User != nil || opt.Origin != u.Scheme+"://"+u.Host ||
		(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) ||
		!filepath.IsAbs(opt.Program) || !filepath.IsAbs(opt.Routes) {
		return errTerminalQuery
	}
	token, err := hex.DecodeString(opt.ProxyDigest)
	if err != nil || len(token) != sha256.Size {
		return errTerminalQuery
	}
	q := &terminalQuery{account: opt.Account, origin: opt.Origin, host: u.Host, tokenDigest: token, mode: opt.AccessMode}
	run := func(ctx context.Context, mode, batch string) (terminalquery.Result, error) {
		return opt.call(ctx, terminalquery.Request{Account: opt.Account, Scope: scope, Mode: mode, Batch: batch})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if result, err := run(ctx, "check", ""); err != nil || result.State != "configured" {
		return errTerminalQuery
	}
	if q.mode == terminalAllowQuery {
		q.run = run
	}
	mux.Handle(terminalQueryPrefix, q)
	s.testQuery = q
	return nil
}

// Execute the exact file just hashed, even if the tool is replaced between
// validation and exec. Pass no service credentials, inherited env or shell.
func (o terminalQueryOptions) call(ctx context.Context, req terminalquery.Request) (terminalquery.Result, error) {
	var result terminalquery.Result
	f, err := os.Open(o.Program)
	if err != nil {
		return result, errTerminalQuery
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return result, errTerminalQuery
	}
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil || hex.EncodeToString(h.Sum(nil)) != o.ProgramDigest {
		return result, errTerminalQuery
	}
	body, _ := json.Marshal(req)
	cmd := exec.CommandContext(ctx, "/proc/self/fd/3", "terminal-test-refresh", o.Routes)
	cmd.ExtraFiles = []*os.File{f}
	cmd.Env = []string{}
	cmd.Stdin = bytes.NewReader(body)
	out, err := cmd.Output()
	if err != nil || json.Unmarshal(out, &result) != nil || result.Account != req.Account ||
		result.Batch != req.Batch || result.State == "" {
		return terminalquery.Result{}, errTerminalQuery
	}
	return result, nil
}

func (q *terminalQuery) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !q.authorized(r) || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 {
		http.NotFound(w, r)
		return
	}
	base := terminalQueryPrefix + q.account
	if r.Method == http.MethodGet && r.URL.Path == base+"/access" {
		w.Header().Set(terminalModeHeader, q.mode)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	batch, ok := strings.CutPrefix(r.URL.Path, base+"/refresh/")
	if q.mode != terminalAllowQuery || q.run == nil || !ok || !terminalquery.WebBatch.MatchString(batch) {
		http.NotFound(w, r)
		return
	}
	mode := "inspect"
	switch r.Method {
	case http.MethodPost:
		if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != q.origin ||
			len(r.Header.Values("X-Relay-Intent")) != 1 || r.Header.Get("X-Relay-Intent") != "refresh-test-asset-positions" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mode = "execute"
	case http.MethodGet:
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !q.mu.TryLock() {
		http.Error(w, "refresh busy", http.StatusConflict)
		return
	}
	defer q.mu.Unlock()
	if r.Context().Err() != nil {
		return
	}
	// A lost browser connection must not kill the CLI between XADD and
	// archival. The paired operation has its own 30-second total budget.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 40*time.Second)
	defer cancel()
	result, err := q.run(ctx, mode, batch)
	if err != nil {
		http.Error(w, "refresh unverified", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
