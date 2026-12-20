package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/huaxin"
	"ti-relay-trader/internal/terminalquery"
	"ti-relay-trader/internal/traffic"
	"ti-relay-trader/internal/worker"
)

const controlsPrefix = "/terminal-controls/v1/"
const operatorHeader = "X-Relay-Operator-Key"
const paperAccountHeader = "X-Relay-Test-Account"

type controlGrant struct {
	Scope          string `json:"scope"`
	Account        string `json:"account"`
	Origin         string `json:"origin"`
	IntranetOrigin string `json:"intranet_origin,omitempty"`
	Digest         string `json:"access_sha256"`
	Routes         string `json:"routes,omitempty"`
	Profile        string `json:"profile,omitempty"`
	Sender         string `json:"sender,omitempty"`
}
type accountControls struct {
	grant  controlGrant
	digest []byte
	scope  traffic.Scope
	db     *sql.DB
	paper  *hxTerminal
}

var errControls = errors.New("cannot verify account controls configuration")

func (s *portalServer) openPaper(g controlGrant) (*hxTerminal, error) {
	if !huaxin.PrivatePath(g.Routes, false) || !huaxin.PrivatePath(g.Sender, false) || !huaxin.PrivatePath(filepath.Dir(g.Sender), true) {
		return nil, errControls
	}
	f, err := os.Open(g.Routes)
	if err != nil {
		return nil, errControls
	}
	defer f.Close()
	routes, err := config.DecodeAccountRoutes(f)
	if err != nil {
		return nil, errControls
	}
	cfg, err := routes.SecuritiesReviewConfig(g.Profile)
	if err != nil || !cfg.TestReceiveOnly() || len(cfg.Accounts) != 1 || cfg.Accounts[0].AccountID != g.Account ||
		s.testQueryScopes[g.Account] == "" || terminalquery.Scope(cfg, g.Account) != s.testQueryScopes[g.Account] {
		return nil, errControls
	}
	seen := false
	for _, a := range s.testAccounts {
		if a.AccountID == g.Account {
			seen = a.CounterTradeDate == cfg.Accounts[0].CounterTradeDate
		}
	}
	if !seen {
		return nil, errControls
	}
	if _, err = huaxin.Sender(g.Sender, cfg); err != nil {
		return nil, errControls
	}
	opts, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil {
		return nil, errControls
	}
	opts.MaxRetries, opts.Protocol, opts.ContextTimeoutEnabled = -1, 2, true
	db, err := openVerifiedDatabase(cfg, false)
	if err != nil {
		return nil, errControls
	}
	db.SetMaxOpenConns(8)
	h := &hxTerminal{account: g.Account, senderFile: g.Sender, receiver: cfg, db: db, cache: redis.NewClient(opts),
		verify: worker.ProfileBindingCheckURL(cfg.Worker.HealthURL, "test", cfg.AccountProfile())}
	if err = h.openLog(filepath.Join(filepath.Dir(g.Sender), "huaxin-terminal.log")); err != nil {
		db.Close()
		h.cache.Close()
		return nil, err
	}
	return h, nil
}

type trafficSource interface {
	Traffic(string) (traffic.Scope, *sql.DB)
}

func (s *portalServer) bindControls(mux *http.ServeMux, path string, deps api.Dependencies) (func(), error) {
	if path == "" {
		return func() {}, nil
	}
	if !huaxin.PrivatePath(path, false) {
		return nil, errControls
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errControls
	}
	defer file.Close()
	var grants []controlGrant
	dec := json.NewDecoder(file)
	dec.DisallowUnknownFields()
	if dec.Decode(&grants) != nil || dec.Decode(new(any)) != io.EOF || len(grants) == 0 {
		return nil, errControls
	}
	handlers := map[string]*accountControls{}
	usedKeys := map[string]bool{}
	closeAll := func() {
		for _, c := range handlers {
			if h := c.paper; h != nil {
				h.log.Close()
				h.cache.Close()
				h.db.Close()
			}
		}
	}
	complete := false
	defer func() {
		if !complete {
			closeAll()
		}
	}()
	for _, g := range grants {
		key := g.Scope + "/" + g.Account
		if g.IntranetOrigin != "" {
			u, err := url.Parse(g.IntranetOrigin)
			if g.Scope != "test" || err != nil || u.Hostname() == "" || u.User != nil ||
				g.IntranetOrigin != "http://"+u.Host || strings.Contains(u.Host, "*") {
				return nil, errControls
			}
		}
		u, e := url.Parse(g.Origin)
		digest, err := hex.DecodeString(g.Digest)
		if e != nil || u.Hostname() == "" || u.User != nil || g.Origin != u.Scheme+"://"+u.Host ||
			(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) ||
			err != nil || len(digest) != sha256.Size || usedKeys[string(digest)] || g.Account == "" || g.Account == "." || g.Account == ".." || url.PathEscape(g.Account) != g.Account || handlers[key] != nil {
			return nil, errControls
		}
		usedKeys[string(digest)] = true
		c := &accountControls{grant: g, digest: digest}
		handlers[key] = c
		if g.Scope == "test" {
			c.paper, err = s.openPaper(g)
			if err != nil {
				return nil, err
			}
			c.scope, c.db = c.paper.scope(), c.paper.db
			c.paper.market = deps.Market
			continue
		}
		if g.Routes != "" || g.Sender != "" || g.Profile != "" {
			return nil, errControls
		}
		var src trafficSource
		switch g.Scope {
		case "production":
			if s.cfg.Service.Environment == config.EnvironmentProduction {
				src, _ = deps.Orders.(trafficSource)
			}
		case "futures":
			if s.cfg.Service.Environment == config.EnvironmentTest && deps.FuturesOrders != nil {
				src, _ = deps.FuturesTerminal.(trafficSource)
			}
		}
		if src == nil {
			return nil, errControls
		}
		c.scope, c.db = src.Traffic(g.Account)
		if c.db == nil || c.scope.Account != g.Account {
			return nil, errControls
		}
	}
	s.controls = handlers
	mux.HandleFunc(controlsPrefix, func(w http.ResponseWriter, r *http.Request) {
		c := handlers[strings.TrimPrefix(r.URL.Path, controlsPrefix)]
		if c == nil || r.URL.Path != r.URL.EscapedPath() || r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		c.serve(w, r)
	})
	complete = true
	return closeAll, nil
}

func directLoopback(r *http.Request) bool {
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	return err == nil && net.ParseIP(ip).IsLoopback() && r.Header.Get("Forwarded") == "" && r.Header.Get("X-Forwarded-For") == ""
}

// This grant trusts the private network, not a browser-supplied address.
// Forwarding headers can only disqualify a connection, never admit one.
func (c *accountControls) intranet(r *http.Request) bool {
	if c.paper == nil || c.grant.Scope != "test" || r.TLS != nil ||
		c.grant.IntranetOrigin != "http://"+r.Host || len(r.Header.Values("Forwarded")) != 0 {
		return false
	}
	private := func(addr string) bool {
		ip := net.ParseIP(strings.TrimSpace(addr))
		return ip.IsPrivate() || ip.IsLoopback()
	}
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !private(peer) {
		return false
	}
	for _, header := range []string{"X-Forwarded-For", "X-Real-IP"} {
		for _, value := range r.Header.Values(header) {
			for _, addr := range strings.Split(value, ",") {
				if !private(addr) {
					return false
				}
			}
		}
	}
	return true
}

func (c *accountControls) authorized(r *http.Request) bool {
	if accounts := r.Header.Values(paperAccountHeader); len(accounts) != 0 {
		if len(accounts) != 1 || accounts[0] != c.grant.Account || len(r.Header.Values(operatorHeader)) != 0 || !c.intranet(r) {
			return false
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
			return false
		}
		origins := r.Header.Values("Origin")
		if r.Method == http.MethodGet && len(origins) == 0 {
			return true
		}
		return len(origins) == 1 && origins[0] == c.grant.IntranetOrigin &&
			(r.Method == http.MethodGet || r.Method == http.MethodPost && r.Header.Get("Content-Type") == "application/json")
	}
	u, err := url.Parse(c.grant.Origin)
	if err != nil || r.Host != u.Host || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return false
	}
	if u.Scheme == "http" && !directLoopback(r) {
		return false
	}
	if r.Method == "POST" && (r.Header.Get("Origin") != c.grant.Origin || r.Header.Get("Content-Type") != "application/json") {
		return false
	}
	keys := r.Header.Values(operatorHeader)
	if len(keys) != 1 || len(keys[0]) < 32 || len(keys[0]) > 256 {
		return false
	}
	sum := sha256.Sum256([]byte(keys[0]))
	return subtle.ConstantTimeCompare(c.digest, sum[:]) == 1
}

func (c *accountControls) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	out := json.NewEncoder(w)
	fail := func(code int, msg string) { w.WriteHeader(code); out.Encode(hxResponse{Message: msg}) }
	if !c.authorized(r) {
		fail(403, "操作凭证或终端来源不匹配")
		return
	}
	if r.Method == "GET" {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if c.paper != nil {
			out.Encode(c.paper.snapshot(ctx))
			return
		}
		state, err := c.scope.Snapshot(ctx, c.db)
		if err != nil {
			fail(503, err.Error())
			return
		}
		out.Encode(hxView{Account: c.scope.Account, State: state})
		return
	}
	if r.Method != "POST" {
		fail(405, "不支持的操作")
		return
	}
	var a hxAction
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	d.DisallowUnknownFields()
	if d.Decode(&a) != nil || d.Decode(new(any)) != io.EOF || !hxID.MatchString(a.ID) || (c.paper == nil && a.Day != hxToday()) {
		fail(400, "请求或业务日期错误")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 65*time.Second)
	defer cancel()
	var result hxResponse
	var err error
	if h := c.paper; h != nil {
		result, err = h.act(ctx, a)
		if err != nil {
			h.mu.Lock()
			h.note("错误", a.ID+" · "+err.Error())
			h.mu.Unlock()
		}
	} else {
		// A settings credential never grants production or futures order authority.
		if a.Action != "limits" {
			fail(403, "此入口仅允许更新申报阈值")
			return
		}
		v, e := c.scope.Snapshot(ctx, c.db)
		if e != nil {
			fail(503, e.Error())
			return
		}
		v.Policy.Revision = a.Revision
		v.Policy.Limits = a.Limits
		err = c.scope.Save(ctx, c.db, v.Policy)
		result.Message = "账户申报阈值已保存"
	}
	if err != nil {
		fail(409, err.Error())
		return
	}
	out.Encode(result)
}
