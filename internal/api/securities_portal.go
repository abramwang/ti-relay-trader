package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/httpx"
)

// NewWithSecuritiesReads composes the existing production service with
// account-bound readers. Only a separate explicit binding can publish a query;
// it never grants trading, jobs, or access to credentials.
func NewWithSecuritiesReads(cfg config.Config, logger *slog.Logger, deps Dependencies, readers []SecuritiesProfile) (http.Handler, error) {
	if cfg.Service.Environment != config.EnvironmentProduction || cfg.Service.Mode != config.ModeDocs || len(readers) == 0 {
		return nil, errors.New("production portal and explicit securities readers required")
	}
	live := newServer(cfg, logger, deps)
	legacy := live.routes()
	servers := []*Server{live}
	accounts := map[string]*Server{}
	for _, a := range cfg.Accounts {
		accounts[a.AccountID] = live
	}
	for _, p := range readers {
		c, d := p.Config, p.Dependencies
		if c.Service.Environment != config.EnvironmentTest || c.Redis.Env != "test" ||
			len(c.Accounts) != 1 || c.Service.SecuritiesCommandRegistration || c.TestReceiveOnly() ||
			d.Orders == nil || d.Settlements == nil || d.AccountEvents == nil || d.AccountGateway == nil ||
			d.DatabasePing == nil || d.RedisPing == nil || d.WorkerPing == nil || d.EventBridgePing == nil {
			return nil, errors.New("incomplete securities reader")
		}
		a := c.Accounts[0]
		if !a.Enabled || a.TradingEnabled || a.BrokerID != "huaxin" || a.AccountID == "" || a.AccountID == "." || a.AccountID == ".." || a.GatewayID != a.AccountID ||
			strings.TrimSpace(a.AccountID) != a.AccountID || strings.ContainsAny(a.AccountID, "/%?#") ||
			a.StreamPrefix != "relay:test:v1:huaxin:"+a.AccountID || accounts[a.AccountID] != nil {
			return nil, errors.New("invalid or overlapping securities reader")
		}
		a.ProfilePerformanceEnabled = new(bool)
		c.Accounts = []config.AccountRouteConfig{a}
		s := newServer(c, live.logger, d)
		s.readOnlyProfile = true
		if p.Refresh != nil {
			if _, ok := c.ProfileJobAccount(a.AccountID, false); !ok || p.Refresh.Account != a.AccountID ||
				p.Refresh.Allow == nil || p.Refresh.Query == nil {
				return nil, errors.New("invalid securities refresh binding")
			}
			s.refresh = p.Refresh
		}
		accounts[a.AccountID] = s
		servers = append(servers, s)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/accounts", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeSecuritiesAccounts(w, r, servers, config.EnvironmentProduction)
	})
	bindSecuritiesReads(func(pattern string, handler func(*Server, http.ResponseWriter, *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
				return
			}
			// Existing production clients can use an unscoped SSE subscription
			// or command lookup. Neither may include a simulation ledger.
			q, err := url.ParseQuery(r.URL.RawQuery)
			if err == nil && r.PathValue("account") == "" && !q.Has("account_id") {
				for key := range q {
					if routingOverride(key) || strings.EqualFold(key, "account_id") {
						httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid routing override", nil)
						return
					}
				}
				legacy.ServeHTTP(w, r)
				return
			}
			id, ok := requestAccountID(w, r)
			if !ok {
				httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "one explicit account required", nil)
				return
			}
			s := accounts[id]
			if s == nil {
				httpx.WriteNotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			if s.readOnlyProfile && pattern != "GET /v1/events/stream" {
				ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
				defer cancel()
				r = r.WithContext(ctx)
			}
			handler(s, w, r)
		})
	})
	// An unsupported account operation cannot
	// fall through to the production store. Keep the existing production
	// handlers for accounts owned by that service.
	mux.HandleFunc("/v1/accounts/{account}/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("account")
		if s := accounts[id]; s != live {
			if s != nil && s.refresh != nil && r.Method == http.MethodPost {
				s.refresh.serve(w, r)
				return
			}
			httpx.WriteNotFound(w, r)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/refresh") {
			if _, ok := requestAccountID(w, r); !ok {
				httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid account refresh scope", nil)
				return
			}
		}
		legacy.ServeHTTP(w, r)
	})
	orders := func(w http.ResponseWriter, r *http.Request) {
		id, ok := requestAccountID(w, r)
		if !ok {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "one explicit account required", nil)
			return
		}
		if accounts[id] == nil {
			httpx.WriteNotFound(w, r)
			return
		}
		if accounts[id] != live {
			httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeForbidden, "strategy trading disabled for this account", nil)
			return
		}
		legacy.ServeHTTP(w, r)
	}
	mux.HandleFunc("POST /v1/orders", orders)
	mux.HandleFunc("POST /v1/orders/", orders)
	mux.Handle("/", legacy)
	return httpx.RequestLogger(live.logger)(mux), nil
}
