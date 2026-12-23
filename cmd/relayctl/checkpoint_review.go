package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"time"

	"ti-relay-trader/internal/redisstream"
)

func runCheckpointReview(args []string) error {
	flags := flag.NewFlagSet("checkpoint-review", flag.ContinueOnError)
	path := flags.String("config", "", "production YAML config")
	account := flags.String("account", "", "single Huaxin account")
	entry := flags.String("entry", "", "exact event stream error entry")
	reply := flags.String("etf-reply", "", "paired ETF fill page error entry, never for a rejection")
	apply := flags.String("apply-sha256", "", "only after approval: review_sha256 from the dry run")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *path == "" || *account == "" || *entry == "" || flags.NArg() != 0 {
		return errors.New("explicit config, account and error entry required")
	}
	cfg, err := loadConfig(*path)
	if err != nil {
		return err
	}
	db, err := sql.Open("pgx", cfg.Database.DSN)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	report, err := redisstream.ReviewHistoricalCheckpoint(ctx, *cfg, db, *account, *entry, *reply, *apply)
	if err != nil {
		return err
	}
	return writeJSON(report)
}
