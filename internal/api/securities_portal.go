package api

import (
	"context"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"ti-relay-trader/internal/accountbaseline"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
)

// SecuritiesTrading binds a verified single-account sender. Neither a reader
// nor a refresh grant can enable order entry by itself.
type SecuritiesTrading struct {
	Window       *atomic.Pointer[accountbaseline.DayWindow]
	Account      string
	Orders       SingleOrderService
	Traffic      func(context.Context, string) (redisstream.HuaxinOrderTraffic, error)
	Lookup       func(context.Context, string, string) (ledger.ConditionalReceipt, error)
	LookupCancel func(context.Context, string, string) (ledger.CancelPublication, error)
}

func (s *Server) handleOrderTraffic(w http.ResponseWriter, r *http.Request) {
	a, ok := s.cfg.AccountRoute(r.PathValue("account"))
	if !ok || s.singleTrades == nil || s.singleTrades.Traffic == nil || a.AccountID != s.singleTrades.Account {
		httpx.WriteNotFound(w, r)
		return
	}
	if r.URL.RawQuery != "" {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "order traffic takes no query parameters", nil)
		return
	}
	view, err := s.singleTrades.Traffic(r.Context(), a.AccountID)
	if err != nil || view.AccountID != a.AccountID || view.BrokerID != a.BrokerID || view.GatewayID != a.GatewayID ||
		view.Environment != s.cfg.Service.Environment || !time.Now().Before(view.ValidUntil) {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "account traffic source, policy or session unavailable", nil)
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, view)
}

// NewWithSecuritiesReads keeps ledger readers separate from explicitly
// authorized query and single-order publishers.
func NewWithSecuritiesReads(cfg config.Config, logger *slog.Logger, deps Dependencies, readers []SecuritiesProfile) (http.Handler, error) {
	if cfg.Service.Environment != config.EnvironmentProduction || cfg.Service.Mode != config.ModeDocs || len(readers) == 0 {
		return nil, errors.New("production portal and explicit securities readers required")
	}
	live := newServer(cfg, logger, deps)
	legacy := live.routes()
	servers := []*Server{live}
	accounts := map[string]*Server{}
	snapshotReaders := map[string]*Server{}
	hasWindows, hasFeeRules, hasTraffic := false, live.feeReader() != nil, false
	hasConditional, hasCancelLookup := false, false
	hasAccountSubmit := false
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
		if _, ok := c.ProfileJobAccount(a.AccountID, false); ok && s.jobs != nil {
			s.archivedPair = p.ArchivedPair
			snapshotReaders[a.AccountID] = s
		}
		hasFeeRules = hasFeeRules || s.feeReader() != nil
		if p.Refresh != nil {
			if _, ok := c.ProfileJobAccount(a.AccountID, false); !ok || p.Refresh.Account != a.AccountID ||
				p.Refresh.Allow == nil || p.Refresh.Query == nil {
				return nil, errors.New("invalid securities refresh binding")
			}
			s.refresh = p.Refresh
		}
		if p.Trading != nil {
			if s.refresh == nil || p.Trading.Account != a.AccountID || p.Trading.Orders == nil {
				return nil, errors.New("invalid securities trading binding")
			}
			s.singleTrades = p.Trading
			hasTraffic = hasTraffic || p.Trading.Traffic != nil
			// Expose the actual account permission without changing the
			// receiver's read-only configuration or the ledger account.
			s.cfg.Accounts[0].TradingEnabled = true
		}
		if p.SimulationCarry != nil && (p.BaselineSource == nil || !p.SimulationCarry.ValidFor(a.AccountID)) {
			return nil, errors.New("invalid simulation carry binding")
		}
		if p.BaselineSource != nil {
			if s.refresh == nil || !s.dayBaselineEnabled(a.AccountID) {
				return nil, errors.New("current baseline needs ordinary simulation reads")
			}
			s.simulationBaseline = &simulationReader{read: p.BaselineSource, carry: p.SimulationCarry}
			hasWindows = true
		}
		accounts[a.AccountID] = s
		hasConditional = hasConditional || s.conditionalEnabled(a.AccountID)
		hasAccountSubmit = hasAccountSubmit || s.accountSubmitEnabled(a.AccountID)
		hasCancelLookup = hasCancelLookup || s.conditionalEnabled(a.AccountID) && s.singleTrades.LookupCancel != nil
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
	bind := func(pattern string, handler func(*Server, http.ResponseWriter, *http.Request)) {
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
	}
	bindSecuritiesReads(bind)
	if len(snapshotReaders) > 0 {
		bindJobHistory(mux, snapshotReaders, true)
	}
	bind("GET /v1/performance/fee-rules", (*Server).handlePerformanceFeeRules)
	if hasWindows || hasFeeRules || hasTraffic {
		mux.HandleFunc("GET /v1/schema", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
				return
			}
			catalog := trading.Catalog()
			if hasWindows {
				catalog.Capabilities = append(catalog.Capabilities, trading.CapabilityCurrentAccountBaseline)
			}
			if hasFeeRules {
				catalog.Capabilities = append(catalog.Capabilities, trading.CapabilityAccountFeeRules)
			}
			if hasTraffic {
				catalog.Capabilities = append(catalog.Capabilities, trading.CapabilityOrderTraffic)
			}
			if hasConditional {
				catalog.Capabilities = append(catalog.Capabilities, trading.CapabilityConditionalSubmit, trading.CapabilityIntentLookup)
			}
			if hasAccountSubmit {
				catalog.Capabilities = append(catalog.Capabilities, trading.CapabilityAccountSubmit)
			}
			if hasCancelLookup {
				catalog.Capabilities = append(catalog.Capabilities, trading.CapabilityCancelIntentLookup)
			}
			httpx.WriteOK(w, r, http.StatusOK, catalog)
		})
	}
	if hasTraffic {
		bind("GET /v1/accounts/{account}/order-traffic", (*Server).handleOrderTraffic)
	}
	if hasWindows {
		bind("GET /v1/accounts/{account}/baselines/{baseline}", (*Server).handleSimulationBaseline)
		bind("GET /v1/accounts/{account}/baselines/{baseline}/{resource}", (*Server).handleSimulationBaseline)
	}
	if hasConditional {
		bind("GET /v1/accounts/{account}/order-intent", (*Server).handleOrderIntent)
	}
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
		s := accounts[id]
		if s == nil {
			httpx.WriteNotFound(w, r)
			return
		}
		if s == live {
			legacy.ServeHTTP(w, r)
			return
		}
		if s.singleTrades == nil || !s.refresh.Allow(r) {
			httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeForbidden, "trading disabled for this account or origin", nil)
			return
		}
		contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || contentType != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "application/json required", nil)
			return
		}
		if r.URL.RawQuery != "" || r.URL.Path != r.URL.EscapedPath() || strings.HasSuffix(r.URL.Path, "/") {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid order path or query", nil)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		if r.URL.Path == "/v1/orders" {
			s.handleOrders(w, r.WithContext(ctx))
			return
		}
		s.handleOrderPath(w, r.WithContext(ctx))
	}
	mux.HandleFunc("POST /v1/orders", orders)
	mux.HandleFunc("POST /v1/orders/", orders)
	mux.Handle("/", legacy)
	return httpx.RequestLogger(live.logger)(mux), nil
}
