package main

import (
	"context"
	"database/sql"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ti-relay-trader/internal/config"
)

func openVerifiedDatabase(cfg config.Config, readOnly bool) (*sql.DB, error) {
	conn, err := pgx.ParseConfig(cfg.Database.DSN)
	if err != nil || conn.Database != cfg.Database.ExpectedName {
		return nil, errors.New("invalid profile database")
	}
	if readOnly {
		conn.RuntimeParams["default_transaction_read_only"] = "on"
	}
	return stdlib.OpenDB(*conn, stdlib.OptionAfterConnect(func(ctx context.Context, c *pgx.Conn) error {
		var actual string
		if err := c.QueryRow(ctx, "SELECT current_database()").Scan(&actual); err != nil || actual != cfg.Database.ExpectedName {
			return errors.New("profile database identity not verified")
		}
		if readOnly {
			var mode string
			if err := c.QueryRow(ctx, "SHOW transaction_read_only").Scan(&mode); err != nil || mode != "on" {
				return errors.New("read-only ledger connection required")
			}
		}
		return nil
	})), nil
}
