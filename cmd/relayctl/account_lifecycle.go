package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"ti-relay-trader/internal/ledger"
)

func runAccountLifecycleRecord(args []string) error {
	f := flag.NewFlagSet("account-lifecycle-record", flag.ContinueOnError)
	path := f.String("config", "", "explicit environment config")
	input := f.String("input", "", "private JSON array of evidence-backed lifecycle events")
	persist := f.Bool("persist", false, "record history only; never change account permissions or NAV")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *path == "" || *input == "" || f.NArg() != 0 {
		return errors.New("config and input required")
	}
	cfg, err := loadConfig(*path)
	if err != nil {
		return err
	}
	file, err := os.Open(*input)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return errors.New("lifecycle input must be a regular file of at most 1 MiB")
	}
	d := json.NewDecoder(io.LimitReader(file, 1<<20))
	d.DisallowUnknownFields()
	var items []ledger.AccountLifecycleEvent
	if err := d.Decode(&items); err != nil {
		return err
	}
	if len(items) == 0 || len(items) > 1000 {
		return errors.New("expected 1..1000 lifecycle events")
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return errors.New("trailing or oversized lifecycle input")
	}
	seen := map[string]bool{}
	for _, e := range items {
		if err := e.Validate(); err != nil {
			return err
		}
		if e.RecordedAt != nil {
			return errors.New("recorded_at is assigned at import, not backdated")
		}
		if e.Environment != string(cfg.Service.Environment) {
			return errors.New("lifecycle environment differs from selected config")
		}
		if _, ok := cfg.AccountRoute(e.AccountID); !ok {
			return fmt.Errorf("unknown configured account %s", e.AccountID)
		}
		if seen[e.EventID] {
			return errors.New("duplicate event_id in input")
		}
		seen[e.EventID] = true
	}
	if *persist {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		db, err := openPerformanceDatabase(ctx, cfg)
		if err != nil {
			return err
		}
		defer db.Close()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var name string
		if err := tx.QueryRowContext(ctx, "SELECT current_database()").Scan(&name); err != nil {
			return err
		}
		if cfg.Database.ExpectedName == "" || name != cfg.Database.ExpectedName {
			return errors.New("database identity mismatch")
		}
		repo := ledger.NewRepository(tx)
		for _, e := range items {
			if err := repo.RecordAccountLifecycleEvent(ctx, e); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return writeJSON(map[string]any{"persisted": *persist, "events": items, "changes_permissions": false, "changes_performance": false})
}
