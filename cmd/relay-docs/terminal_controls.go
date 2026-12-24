package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/accountbaseline"
	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/huaxin"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/terminalquery"
	"ti-relay-trader/internal/traffic"
	"ti-relay-trader/internal/worker"
)

const controlsPrefix = "/terminal-controls/v1/"
const controlAccountHeader = "X-Relay-Control-Account"

type controlGrant struct {
	Scope           string                           `json:"scope"`
	Account         string                           `json:"account"`
	Origins         []string                         `json:"origins"`
	Routes          string                           `json:"routes,omitempty"`
	Profile         string                           `json:"profile,omitempty"`
	Sender          string                           `json:"sender,omitempty"`
	UnifiedOrders   bool                             `json:"unified_orders,omitempty"`
	CashBuffer      *ledger.CashBuffer               `json:"cash_buffer,omitempty"`
	SimulationCarry *accountbaseline.SimulationCarry `json:"simulation_carry,omitempty"`
}
type accountControls struct {
	grant controlGrant
	scope traffic.Scope
	db    *sql.DB
	paper *hxTerminal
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
		if g.CashBuffer != nil && (g.Scope != "test" || !g.UnifiedOrders || !g.CashBuffer.Valid()) {
			return nil, errControls
		}
		if g.SimulationCarry != nil && (g.Scope != "test" || !g.SimulationCarry.ValidFor(g.Account)) {
			return nil, errControls
		}
		key := g.Scope + "/" + g.Account
		if len(g.Origins) == 0 || g.Account == "" || g.Account == "." || g.Account == ".." || url.PathEscape(g.Account) != g.Account || handlers[key] != nil {
			return nil, errControls
		}
		for _, origin := range g.Origins {
			u, err := url.Parse(origin)
			if err != nil || u.Hostname() == "" || u.User != nil || strings.Contains(u.Host, "*") ||
				(u.Scheme != "http" && u.Scheme != "https") || origin != u.Scheme+"://"+u.Host {
				return nil, errControls
			}
		}
		c := &accountControls{grant: g}
		handlers[key] = c
		if g.Scope == "test" {
			c.paper, err = s.openPaper(g)
			if err != nil {
				return nil, err
			}
			c.scope, c.db = c.paper.scope(), c.paper.db
			c.paper.market = deps.Market
			c.paper.buffer = ledger.CashBuffer{BasisPoints: 100}
			if g.CashBuffer != nil {
				c.paper.buffer = *g.CashBuffer
			}
			continue
		}
		if g.Routes != "" || g.Sender != "" || g.Profile != "" || g.UnifiedOrders {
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

// The network is the access boundary. A proxy must not hide an outside client
// behind a private address or turn a forwarded request into a local request.
func controlOrigin(r *http.Request) string {
	private := func(addr string) bool {
		ip := net.ParseIP(strings.TrimSpace(addr))
		return ip.IsPrivate() || ip.IsLoopback()
	}
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !private(peer) || len(r.Header.Values("Forwarded")) != 0 {
		return ""
	}
	local := net.ParseIP(peer).IsLoopback()
	for _, header := range []string{"X-Forwarded-For", "X-Real-IP"} {
		for _, value := range r.Header.Values(header) {
			local = false
			for _, addr := range strings.Split(value, ",") {
				if !private(addr) {
					return ""
				}
			}
		}
	}
	host := r.Host
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	if !local && (strings.EqualFold(host, "localhost") || net.ParseIP(strings.Trim(host, "[]")).IsLoopback()) {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else if proto := r.Header.Values("X-Forwarded-Proto"); len(proto) > 0 {
		if len(proto) != 1 || (proto[0] != "http" && proto[0] != "https") {
			return ""
		}
		scheme = proto[0]
	}
	return scheme + "://" + r.Host
}

func (c *accountControls) allows(r *http.Request) bool {
	origin := controlOrigin(r)
	return origin != "" && slices.Contains(c.grant.Origins, origin)
}

func (c *accountControls) authorized(r *http.Request) bool {
	accounts := r.Header.Values(controlAccountHeader)
	if len(accounts) != 1 || accounts[0] != c.grant.Account || !c.allows(r) {
		return false
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return false
	}
	origins := r.Header.Values("Origin")
	if r.Method == http.MethodGet && len(origins) == 0 {
		return true
	}
	return len(origins) == 1 && origins[0] == controlOrigin(r) &&
		(r.Method == http.MethodGet || r.Method == http.MethodPost && r.Header.Get("Content-Type") == "application/json")
}

func (c *accountControls) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	out := json.NewEncoder(w)
	fail := func(code int, msg string) { w.WriteHeader(code); out.Encode(hxResponse{Message: msg}) }
	if !c.authorized(r) {
		fail(403, "当前终端来源或账户未获授权")
		return
	}
	if r.Method == "GET" {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if c.paper != nil {
			view := c.paper.snapshot(ctx)
			if c.grant.UnifiedOrders && !c.paper.unifiedOrders {
				view.Problem = "统一交易服务未就绪"
			}
			out.Encode(view)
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
		if c.grant.UnifiedOrders && (a.Action == "submit" || a.Action == "cancel" || a.Action == "cancel-all" && !h.unifiedOrders) {
			fail(http.StatusForbidden, "此账户仅支持统一交易接口，请刷新终端")
			return
		}
		result, err = h.act(ctx, a)
		if err != nil {
			h.mu.Lock()
			h.note("错误", a.ID+" · "+err.Error())
			h.mu.Unlock()
		}
	} else {
		// A settings grant never authorizes production or futures orders.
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
