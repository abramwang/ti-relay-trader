package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"ti-relay-trader/internal/accountbaseline"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
)

// One handler per profile owns its dependencies. Never mutate the active server
// or dispatch an account-less request into the first available profile.
type SecuritiesProfile struct {
	Config          config.Config
	Dependencies    Dependencies
	Refresh         *SecuritiesRefresh
	Trading         *SecuritiesTrading
	BaselineSource  func(context.Context) (redisstream.TestBaselineSources, error)
	SimulationCarry *accountbaseline.SimulationCarry
	ArchivedPair    ArchivedPairReader
}

type ArchivedPairReader func(context.Context, string) (redisstream.TestRefreshReport, time.Time, error)

func NewSecuritiesHandler(profiles []SecuritiesProfile, logger *slog.Logger) (http.Handler, error) {
	accounts := make(map[string]*Server)
	servers := make([]*Server, 0, len(profiles))
	seenTokens := make(map[string]bool)
	for _, p := range profiles {
		cfg := p.Config
		if cfg.AccountProfile() == "" || cfg.Service.Mode != config.ModeAPI || cfg.EmbeddedLedgerSyncEnabled() {
			return nil, errors.New("dedicated securities API profile required")
		}
		// The same catalog can also describe the portal's private sender.
		// Never inherit its permission in this standalone HTTP service.
		cfg.Accounts = slices.Clone(cfg.Accounts)
		for i := range cfg.Accounts {
			cfg.Accounts[i].TradingEnabled = false
		}
		s := newServer(cfg, logger, p.Dependencies)
		servers = append(servers, s)
		if s.credentialToken != "" {
			if seenTokens[s.credentialToken] {
				return nil, errors.New("credential administration tokens cannot be shared between profiles")
			}
			seenTokens[s.credentialToken] = true
		}
		for _, a := range cfg.Accounts {
			if accounts[a.AccountID] != nil {
				return nil, errors.New("ambiguous account across API profiles")
			}
			accounts[a.AccountID] = s
		}
	}
	if len(accounts) == 0 {
		return nil, errors.New("securities API requires at least one account")
	}

	mux := http.NewServeMux()
	// A client which predates profile routing must never discover a paper
	// account by default, even if the catalog has no production group.
	mux.HandleFunc("GET /v1/accounts", func(w http.ResponseWriter, r *http.Request) {
		writeSecuritiesAccounts(w, r, servers, config.EnvironmentProduction)
	})
	bindSecuritiesJobs(mux, accounts)
	bind := func(pattern string, handle func(*Server, http.ResponseWriter, *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			id, ok := requestAccountID(w, r)
			if !ok {
				httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "one explicit account_id and no routing overrides required", nil)
				return
			}
			s := accounts[id]
			if s == nil {
				httpx.WriteNotFound(w, r)
				return
			}
			if r.Method == http.MethodPost && strings.HasSuffix(pattern, "/refresh") {
				a, found := s.cfg.AccountRoute(id)
				if !found || !a.Enabled {
					httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeForbidden, "command disabled for this account", nil)
					return
				}
				if !s.profileSenderReady(r.Context()) {
					httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "account services unavailable; command not sent", nil)
					return
				}
			}
			handle(s, w, r)
		})
	}
	// Expose only operations with explicit account identity. In particular,
	// no implicit job, aggregate, performance or futures fallback.
	bindSecuritiesReads(bind)
	bind("GET /v1/accounts/{account}/performance/lifecycle", (*Server).handleAccountPath)
	for _, kind := range []string{"scope", "daily", "series", "economic-nav", "nav-reconciliations", "preview"} {
		bind("GET /v1/accounts/{account}/performance/"+kind, func(s *Server, w http.ResponseWriter, r *http.Request) {
			s.handleProfilePerformance(w, r, r.PathValue("account"), kind)
		})
	}
	bind(publishPerformancePath, func(s *Server, w http.ResponseWriter, r *http.Request) {
		s.handleProfilePerformance(w, r, r.PathValue("account"), "publish")
	})
	for _, path := range securitiesRefreshKinds {
		bind("POST /v1/accounts/{account}/"+path+"/refresh", (*Server).handleAccountPath)
	}
	rejectOrder := func(_ *Server, w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, r, http.StatusForbidden, httpx.CodeForbidden, "orders disabled on standalone profiles; use the main securities API", nil)
	}
	bind("POST /v1/orders", rejectOrder)
	bind("POST /v1/orders/batch", rejectOrder)
	bind("POST /v1/orders/{order}/cancel", rejectOrder)
	bind("GET /v1/admin/credentials", (*Server).handleCredentialAdmin)
	bind("POST /v1/admin/credentials/rotate", (*Server).handleCredentialRotate)
	bind("POST /v1/admin/credentials/disable", (*Server).handleCredentialDisable)
	mux.HandleFunc("/", httpx.WriteNotFound)
	return httpx.RequestLogger(logger)(mux), nil
}

// The portal and the standalone profile server share the same read contract.
// Snapshot publication and the scope of a close baseline are separate concerns.
func bindSecuritiesReads(bind func(string, func(*Server, http.ResponseWriter, *http.Request))) {
	bindLedgerReads(bind, true)
	bind("GET /v1/operations/status", (*Server).handleProfileOperations)
	bind("GET /v1/accounts/{account}/status", (*Server).handleProfileAccountStatus)
	for _, path := range []string{"fees", "readiness", "positions/baseline"} {
		bind("GET /v1/accounts/{account}/"+path, (*Server).handleAccountPath)
	}
	bind("GET /v1/command-status/{message}", (*Server).handleCommandStatus)
	bind("GET /v1/order-cancel-attempts", (*Server).handleOrderCancelAttempts)
}

// The terminal compatibility prefix is restricted to this subset.
func bindLedgerReads(bind func(string, func(*Server, http.ResponseWriter, *http.Request)), notifications bool) {
	for _, path := range []string{"asset", "positions", "positions/history"} {
		bind("GET /v1/accounts/{account}/"+path, (*Server).handleAccountPath)
	}
	bind("GET /v1/orders", (*Server).handleOrders)
	if notifications {
		bind("GET /v1/events/stream", (*Server).handleEventsStream)
	}
	bind("GET /v1/fills", (*Server).handleFills)
	bind("GET /v1/transfers", (*Server).handleComponentTransfers)
	bind("GET /v1/history/orders", (*Server).handleHistoryOrders)
	bind("GET /v1/history/fills", (*Server).handleHistoryFills)
	bind("GET /v1/history/transfers", (*Server).handleHistoryComponentTransfers)
}

// This is an account's service contract, not an order authorization or a
// broker heartbeat. Never reuse the global catalog (it includes futures).
func (s *Server) handleProfileAccountStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.RawQuery != "" {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "account status takes no query parameters", nil)
		return
	}
	account, ok := s.cfg.AccountRoute(r.PathValue("account"))
	if !ok {
		httpx.WriteNotFound(w, r)
		return
	}
	checks := map[string]HealthCheckFunc{
		"database": s.health.Database, "redis": s.health.Redis,
		"worker": s.health.Worker, "event_bridge": s.health.EventBridge,
	}
	deps := make(map[string]DependencyStatus, len(checks))
	status := "ok"
	for name, check := range checks {
		deps[name] = s.pingDependency(r.Context(), true, check)
		if deps[name].Status != "ok" {
			status = "degraded"
		}
	}
	capabilities := []string{
		trading.CapabilityLedgerCursorPagination, trading.CapabilityEventCursorResume,
		trading.CapabilityAccountOrderReadiness, trading.CapabilityCancelAttemptLedger,
	}
	if !s.readOnlyProfile {
		if s.cfg.AccountProfile() == "" {
			capabilities = append(capabilities, trading.CapabilityBatchChildOutcomes, trading.CapabilityExplicitCommandIDs)
		}
		capabilities = append(capabilities, trading.CapabilityAssetReadinessErrors, trading.CapabilityManagedCredentialState)
	} else if s.singleTrades != nil {
		capabilities = append(capabilities, trading.CapabilityExplicitCommandIDs)
	}
	if s.refresh != nil || (!s.readOnlyProfile && s.orders != nil) {
		capabilities = append(capabilities, trading.CapabilityAccountQueryRefresh)
	}
	if s.cfg.Service.Environment == config.EnvironmentProduction || s.dayBaselineEnabled(account.AccountID) {
		capabilities = append(capabilities, trading.CapabilityPositionCloseBaseline, trading.CapabilityPositionOpenBaseline)
	}
	if s.simulationBaseline != nil {
		capabilities = append(capabilities, trading.CapabilityCurrentAccountBaseline)
	}
	if (s.cfg.Service.Mode == config.ModeDocs || s.readOnlyProfile) && s.feeReader() != nil {
		capabilities = append(capabilities, trading.CapabilityAccountFeeRules)
	}
	if s.singleTrades != nil && s.singleTrades.Traffic != nil {
		capabilities = append(capabilities, trading.CapabilityOrderTraffic)
	}
	if s.conditionalEnabled(account.AccountID) {
		capabilities = append(capabilities, trading.CapabilityConditionalSubmit, trading.CapabilityIntentLookup)
		if s.accountSubmitEnabled(account.AccountID) {
			capabilities = append(capabilities, trading.CapabilityAccountSubmit)
		}
		if s.singleTrades.LookupCancel != nil {
			capabilities = append(capabilities, trading.CapabilityCancelIntentLookup)
		}
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{
		"account": s.securitiesAccountView(account, ""), "status": status, "dependencies": deps,
		"version": trading.SchemaVersion, "capabilities": capabilities,
	})
}

func (s *Server) profileGateway(w http.ResponseWriter, r *http.Request, account config.AccountRouteConfig) (redisstream.GatewayRuntimeStatus, bool) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	var g redisstream.GatewayRuntimeStatus
	if s.accountGateway != nil {
		var err error
		if g, err = s.accountGateway(ctx, account.AccountID); err != nil {
			g = redisstream.GatewayRuntimeStatus{}
		}
	} else if s.cfg.AccountProfile() == "" && !s.readOnlyProfile && s.ops != nil {
		// The legacy portal has a shared operations snapshot. Never expose
		// its other gateways, checkpoints or aggregated errors here.
		force, _ := strconv.ParseBool(r.URL.Query().Get("force"))
		if snapshot, err := s.ops.Snapshot(ctx, force); err == nil {
			for _, candidate := range snapshot.Gateways {
				if candidate.AccountID == account.AccountID {
					g = candidate
					break
				}
			}
		}
	}
	if g.AccountID != "" && g.AccountID == account.AccountID && g.BrokerID == account.BrokerID && g.GatewayID == account.GatewayID &&
		(g.ManagedAccountID == "" || g.ManagedAccountID == account.AccountID) {
		if (s.readOnlyProfile || s.cfg.AccountProfile() != "") && s.singleTrades == nil {
			g.OrderEntryReady = false
			if g.OrderEntryBlockReason == "" {
				g.OrderEntryBlockReason = "STRATEGY_TRADING_DISABLED"
			}
		}
		return g, true
	}
	httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "account gateway unavailable", nil)
	return redisstream.GatewayRuntimeStatus{}, false
}

func (s *Server) handleProfileOperations(w http.ResponseWriter, r *http.Request) {
	account, _ := s.cfg.AccountRoute(r.URL.Query().Get("account_id"))
	gateway, ok := s.profileGateway(w, r, account)
	if !ok {
		return
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{
		"account_id": account.AccountID, "environment": s.cfg.Service.Environment, "asset_class": config.AssetSecurities,
		"enabled": account.Enabled, "trading_enabled": account.TradingEnabled, "actions_write_enabled": false,
		"generated_at": gateway.OrderEntryObservedAt, "gateways": []redisstream.GatewayRuntimeStatus{gateway},
		"event_bridge_ready": s.health.EventBridge != nil && s.health.EventBridge(r.Context()) == nil,
	})
}

// These are discovery filters only. Account-scoped endpoints still reject
// routing overrides and use the server-side binding of the logical ID.
func writeSecuritiesAccounts(w http.ResponseWriter, r *http.Request, servers []*Server, defaultEnv config.Environment) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	env := string(defaultEnv)
	if q.Has("environment") {
		env = q.Get("environment")
	}
	for key, values := range q {
		if len(values) != 1 || (key != "environment" && key != "asset_class") {
			httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "invalid account list filter", nil)
			return
		}
	}
	if err != nil || (q.Has("environment") && env != "all" && !config.Environment(env).Valid()) ||
		(q.Has("asset_class") && q.Get("asset_class") != string(config.AssetSecurities)) {
		httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "expected production, test or all and securities", nil)
		return
	}
	accounts := make([]AccountView, 0)
	profiled := servers[0].cfg.AccountProfile() != "" || servers[0].readOnlyProfile
	source := "config"
	for _, s := range servers {
		if env != "all" && env != string(s.cfg.Service.Environment) {
			continue
		}
		if env != "all" {
			profiled = s.cfg.AccountProfile() != "" || s.readOnlyProfile
		}
		aliases, aliasSource := s.accountAliasOverrides(r.Context())
		if aliasSource != "config" {
			source = aliasSource
		}
		for _, a := range s.cfg.Accounts {
			if s.cfg.AccountProfile() != "" && env == string(config.EnvironmentProduction) && a.Simulated {
				continue
			}
			accounts = append(accounts, s.securitiesAccountView(a, effectiveAccountAlias(a, aliases)))
		}
	}
	if len(servers) > 1 && (profiled || env == "all") {
		sort.Slice(accounts, func(i, j int) bool { return accounts[i].AccountID < accounts[j].AccountID })
	}
	httpx.WriteOK(w, r, http.StatusOK, map[string]any{
		"source": source, "accounts": accounts,
		"scope": map[string]any{"environment": env, "asset_class": config.AssetSecurities, "profiled": profiled},
	})
}

func (s *Server) profileSenderReady(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, check := range []HealthCheckFunc{s.health.Worker, s.health.Database, s.health.Redis} {
		if check == nil || check(ctx) != nil {
			return false
		}
	}
	return true
}

func commandBelongsTo(result ledger.CommandStatus, id string) bool {
	if id == "" || (result.AccountID != "" && result.AccountID != id) {
		return false
	}
	if result.AccountID == "" {
		return result.State == "pending" && !result.Terminal && !result.Success && !result.Contradictory &&
			result.ReplyCount == 0 && result.TerminalCount == 0 && len(result.Replies) == 0 && len(result.CancelAttempts) == 0
	}
	for _, reply := range result.Replies {
		if reply.AccountID != id {
			return false
		}
	}
	for _, attempt := range result.CancelAttempts {
		if attempt.AccountID != id {
			return false
		}
	}
	return true
}
