package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/events"
	"ti-relay-trader/internal/httpx"
)

// NewTerminalLedger exposes only the account-bound reads needed by /trade.
// Never mount a full API here: even a GET could expose unrelated services.
func NewTerminalLedger(cfg config.Config, logger *slog.Logger, orders OrderService, snapshots SettlementStore, listener *events.PostgresListener) (http.Handler, error) {
	if cfg.Service.Environment != config.EnvironmentTest || cfg.Redis.Env != "test" || len(cfg.Accounts) == 0 {
		return nil, errors.New("test ledger required")
	}
	for _, a := range cfg.Accounts {
		if a.TradingEnabled {
			return nil, errors.New("terminal ledger must be read-only")
		}
	}
	deps := Dependencies{Orders: orders, Settlements: snapshots}
	if listener != nil {
		deps.AccountEvents, deps.EventBridgePing = listener.AccountHub, listener.Health
	}
	s := newServer(cfg, logger, deps)
	mux := http.NewServeMux()
	bind := func(path string, handler http.HandlerFunc) {
		mux.HandleFunc("GET /v1/"+path, func(w http.ResponseWriter, r *http.Request) {
			id, ok := requestAccountID(w, r)
			if !ok || r.URL.RawPath != "" {
				httpx.WriteError(w, r, http.StatusBadRequest, httpx.CodeBadRequest, "one explicit account is required", nil)
				return
			}
			if _, found := cfg.AccountRoute(id); !found {
				httpx.WriteNotFound(w, r)
				return
			}
			if path == "events/stream" {
				handler(w, r)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			defer cancel()
			handler(w, r.WithContext(ctx))
		})
	}
	for _, path := range []string{"asset", "positions", "positions/history"} {
		bind("accounts/{account}/"+path, s.handleAccountPath)
	}
	bind("orders", s.handleOrders)
	bind("fills", s.handleFills)
	bind("transfers", s.handleComponentTransfers)
	bind("history/orders", s.handleHistoryOrders)
	bind("history/fills", s.handleHistoryFills)
	bind("history/transfers", s.handleHistoryComponentTransfers)
	if listener != nil {
		bind("events/stream", s.handleEventsStream)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			httpx.WriteMethodNotAllowed(w, r, http.MethodGet)
			return
		}
		mux.ServeHTTP(w, r)
	}), nil
}
