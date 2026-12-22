package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

func runHuaxinQueryReview(args []string, out io.Writer) error {
	usage := errors.New("usage: relayctl huaxin-query-review -config FILE [-profile NAME] -account ID -trade-date YYYY-MM-DD")
	fs := flag.NewFlagSet("huaxin-query-review", flag.ContinueOnError)
	v := receiptFlags(fs, usage, "trade-date")
	if fs.Parse(args) != nil || fs.NArg() != 0 || v["config"] == "" || v["account"] == "" {
		return usage
	}
	day, err := time.Parse(time.DateOnly, v["trade-date"])
	if err != nil || day.Year() < 1 {
		return usage
	}

	var cfg *config.Config
	if v["profile"] != "" {
		routes, err := loadRouteCatalog(v["config"])
		if err != nil {
			return err
		}
		profile, e := routes.SecuritiesReviewConfig(v["profile"])
		if e != nil {
			return errors.New("invalid securities profile")
		}
		cfg = &profile
	} else {
		cfg, err = config.Load(v["config"])
		if err != nil {
			return errors.New("invalid service config")
		}
	}
	a, ok := cfg.AccountRoute(v["account"])
	if !ok || !a.Enabled || a.BrokerID != "huaxin" || a.CounterTradeDate || a.StreamPrefix != "relay:"+cfg.Redis.Env+":v1:huaxin:"+a.GatewayID ||
		cfg.Database.DSN == "" || cfg.Database.ExpectedName == "" {
		return errors.New("explicit enabled ordinary Huaxin account and bound ledger required")
	}
	unavailable := errors.New("Huaxin archive unavailable or ledger identity unverified")
	db, err := sql.Open("pgx", cfg.Database.DSN)
	if err != nil {
		return unavailable
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return errors.New("cannot connect to configured Huaxin ledger")
	}
	report, err := ledger.ReviewHuaxinQueries(ctx, db, cfg.Database.ExpectedName, a.AccountID, a.StreamPrefix, v["trade-date"])
	if errors.Is(err, ledger.ErrCurrentBaselineTracking) {
		return errors.New("securities command tracking unavailable")
	}
	if errors.Is(err, ledger.ErrLedgerCaptureBinding) {
		return unavailable
	}
	if err != nil {
		var pg interface{ SQLState() string }
		if errors.As(err, &pg) {
			return fmt.Errorf("Huaxin archive review failed (SQLSTATE %s)", pg.SQLState())
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Huaxin archive review failed; no source conclusion")
	}
	if err := json.NewEncoder(out).Encode(report); err != nil {
		return err
	}
	if !report.IndexedSameLogin || report.CursorProblem != "" || !report.CommandTrackingInstalled || !report.RevisionEpochPresent || !report.ReservationsPresent {
		return errors.New("incomplete Huaxin archive evidence; inspect report")
	}
	return nil
}
