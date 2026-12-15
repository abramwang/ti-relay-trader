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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/events"
)

func openAPIDatabase(cfg config.Config) (*sql.DB, error) {
	if cfg.AccountProfile() == "" {
		return sql.Open("pgx", cfg.Database.DSN)
	}
	conn, err := pgx.ParseConfig(cfg.Database.DSN)
	if err != nil || conn.Database != cfg.Database.ExpectedName {
		return nil, errors.New("invalid profile database")
	}
	return stdlib.OpenDB(*conn, stdlib.OptionAfterConnect(func(ctx context.Context, c *pgx.Conn) error {
		var actual string
		if err := c.QueryRow(ctx, "SELECT current_database()").Scan(&actual); err != nil || actual != cfg.Database.ExpectedName {
			return errors.New("profile database identity not verified")
		}
		return nil
	})), nil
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
