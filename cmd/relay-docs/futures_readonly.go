package main

import (
	"database/sql"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"ti-relay-trader/internal/api"
	relayconfig "ti-relay-trader/internal/config"
	"ti-relay-trader/internal/futures"
)

func openFuturesTerminal(cfg relayconfig.Config) (*futures.TerminalReader, *sql.DB, func(), error) {
	noop := func() {}
	if cfg.FuturesTerminal.Database.DSN == "" {
		return nil, nil, noop, errors.New("futures observation database required")
	}
	parsed, err := pgx.ParseConfig(cfg.FuturesTerminal.Database.DSN)
	if err != nil {
		return nil, nil, noop, errors.New("invalid futures observation database")
	}
	db := stdlib.OpenDB(*parsed)
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(1)
	terminal, err := futures.NewTerminalReader(db, cfg.Redis.URL, cfg.FuturesTerminal.ManifestFile)
	if err != nil {
		db.Close()
		return nil, nil, noop, errors.New("invalid futures observation manifest or source")
	}
	return terminal, db, func() { terminal.Close(); db.Close() }, nil
}

// A futures-only viewer must not acquire command authority from a manifest.
// It needs no securities database, publisher, scheduler or ledger writer.
func buildReadonlyFuturesDependencies(cfg relayconfig.Config) (api.Dependencies, func(), error) {
	deps, noop := api.Dependencies{}, func() {}
	if cfg.Service.Environment != relayconfig.EnvironmentTest || cfg.FuturesTerminal.ManifestFile == "" {
		return deps, noop, nil
	}
	if cfg.FuturesTerminal.ExecutionEnabled {
		return deps, noop, errors.New("standalone futures observation cannot enable execution")
	}
	terminal, db, cleanup, err := openFuturesTerminal(cfg)
	if err != nil {
		return deps, noop, err
	}
	if terminal.HasOrderPolicy() {
		cleanup()
		return deps, noop, errors.New("standalone futures observation cannot contain execution policies")
	}
	deps.FuturesTerminal = terminal
	deps.DatabasePing = db.PingContext
	return deps, cleanup, nil
}
