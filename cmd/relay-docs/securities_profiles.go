package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/events"
)

func openAPIDatabase(cfg config.Config) (*sql.DB, error) {
	if cfg.AccountProfile() == "" {
		return sql.Open("pgx", cfg.Database.DSN)
	}
	return openVerifiedDatabase(cfg, false)
}

func buildSecuritiesProfiles(routes *config.AccountRoutes, logger *slog.Logger) (http.Handler, func(), error) {
	var profiles []api.SecuritiesProfile
	var closers []func()
	closeAll := func() {
		for _, closeProfile := range closers {
			closeProfile()
		}
	}
	configs, err := routes.SecuritiesAPIConfigs()
	if err != nil {
		return nil, nil, err
	}
	for _, cfg := range configs {
		// Refresh invokes orderflow's account upsert. Use the standalone
		// service's actual permissions there, not the private sender's.
		for i := range cfg.Accounts {
			cfg.Accounts[i].TradingEnabled = false
		}
		profileLogger := logger.With("account_profile", cfg.AccountProfile())
		deps, _, cleanup, err := buildAPIDependencies(cfg, profileLogger)
		if err != nil {
			closeAll()
			return nil, nil, errors.New("failed to configure securities profile " + cfg.AccountProfile())
		}
		listener := events.StartProfilePostgresListener(context.Background(), cfg, profileLogger)
		deps.AccountEvents = listener.AccountHub
		deps.EventBridgePing = listener.Health
		closers = append(closers, listener.Close, cleanup)
		profiles = append(profiles, api.SecuritiesProfile{Config: cfg, Dependencies: deps})
	}
	handler, err := api.NewSecuritiesHandler(profiles, logger)
	if err != nil {
		closeAll()
		return nil, nil, err
	}
	return handler, closeAll, nil
}

func runSecuritiesProfiles(path, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || !net.ParseIP(host).IsLoopback() || portErr != nil || n == 0 {
		return errors.New("explicit loopback IP and port required")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	routes, err := config.DecodeAccountRoutes(f)
	f.Close()
	if err != nil {
		return err
	}
	handler, cleanup, err := buildSecuritiesProfiles(routes, slog.Default())
	if err != nil {
		return err
	}
	defer cleanup()
	server := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second}
	return server.ListenAndServe()
}
