package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"regexp"
	"time"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/worker"
)

var snapshotRunID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)

func runSecuritiesSnapshot(args []string, out io.Writer) error {
	usage := errors.New("usage: relayctl securities-snapshot -config FILE -profile NAME -account ID -trade-date YYYY-MM-DD -run-id ID (-kind open|broker_close (-batch KEY | -collect) [-publish] | -kind close -capture-run-id ID [-verify-prices | -publish])")
	fs := flag.NewFlagSet("securities-snapshot", flag.ContinueOnError)
	v := receiptFlags(fs, usage, "trade-date", "kind", "run-id", "batch", "capture-run-id")
	var publish, collect, verifyPrices bool
	for name, target := range map[string]*bool{"publish": &publish, "collect": &collect, "verify-prices": &verifyPrices} {
		fs.BoolFunc(name, "", func(value string) error {
			if *target || value != "true" {
				return usage
			}
			*target = true
			return nil
		})
	}
	if fs.Parse(args) != nil || fs.NArg() != 0 || v["config"] == "" || v["profile"] == "" || v["account"] == "" || !snapshotRunID.MatchString(v["run-id"]) {
		return usage
	}
	switch v["kind"] {
	case "open", "broker_close":
		if verifyPrices || v["capture-run-id"] != "" || collect == (v["batch"] != "") {
			return usage
		}
	case "close":
		if collect || (publish && verifyPrices) || v["batch"] != "" || !snapshotRunID.MatchString(v["capture-run-id"]) || v["capture-run-id"] == v["run-id"] {
			return usage
		}
	default:
		return usage
	}
	day, err := time.ParseInLocation(time.DateOnly, v["trade-date"], timeutil.Location())
	if err != nil || day.Year() < 1 {
		return usage
	}
	cfg, err := receiptProfile(v)
	if err != nil {
		return err
	}
	if _, ok := cfg.ProfileJobAccount(v["account"], false); !ok || len(cfg.Accounts) != 1 {
		return errors.New("daily snapshots not enabled for this ordinary TEST account")
	}
	db, err := sql.Open("pgx", cfg.Database.DSN)
	if err != nil {
		return errors.New("cannot open the configured snapshot ledger")
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	req := api.ReceiptSnapshot{Account: v["account"], Day: v["trade-date"], Kind: v["kind"], RunID: v["run-id"],
		Batch: v["batch"], CaptureRunID: v["capture-run-id"], Publish: publish, VerifyPrices: verifyPrices,
		Scheduled: publish && os.Getenv("RELAY_SNAPSHOT_TRIGGER") == "cron"}
	result := map[string]any{"account_id": req.Account, "environment": cfg.Service.Environment, "snapshot_type": req.Kind,
		"trade_date": req.Day, "run_id": req.RunID, "check_only": !publish, "command_published": false}
	if req.Kind == "close" {
		result["capture_run_id"] = req.CaptureRunID
	}
	if collect {
		req.Batch = "daily-" + day.Format("20060102") + "-" + req.Kind
		result["batch"] = req.Batch
		report, e := collectSnapshot(ctx, db, cfg, req, day)
		if report.State != "" {
			result["collection"] = report
			result["command_published"] = publicationStatus(report)
		}
		if e != nil || !publish {
			result["ready"] = e == nil
			result["job_status"] = "not_started"
			return errors.Join(e, json.NewEncoder(out).Encode(result))
		}
	}
	run, err := api.RunReceiptSnapshot(ctx, cfg, db, req)
	if err != nil {
		if collect {
			result["job_status"] = "unconfirmed"
			if e := json.NewEncoder(out).Encode(result); e != nil {
				return e
			}
		}
		switch {
		case errors.Is(err, ledger.ErrBrokerCloseConflict):
			return errors.New("snapshot or run already exists; inspect the original run")
		case errors.Is(err, ledger.ErrClosePriceUnavailable):
			return errors.New("historical valuation price unavailable")
		case errors.Is(err, ledger.ErrJobRunScopeConflict), errors.Is(err, ledger.ErrLedgerCaptureConflict), errors.Is(err, ledger.ErrLedgerCaptureBinding):
			return errors.New("snapshot source, day, session or complete query pair not verified")
		}
		return errors.New("snapshot operation failed; verify original run before retrying")
	}
	if publish {
		result["job_status"] = run.Status
		result["trigger"] = run.Trigger
	} else if verifyPrices {
		result["price_check_passed"] = true
	}
	if err := json.NewEncoder(out).Encode(result); err != nil {
		return err
	}
	if publish && run.Status != "succeeded" {
		return errors.New("snapshot job did not succeed; inspect the recorded run")
	}
	return nil
}

// An unknown EXEC is not evidence that no command was published.
func publicationStatus(r redisstream.TestRefreshReport) any {
	if r.Asset.Published || (r.Positions != nil && r.Positions.Published) {
		return true
	}
	if r.State == "unknown" {
		return nil
	}
	return false
}

func collectionDeadline(day time.Time, kind string, now time.Time) (time.Time, error) {
	var start, end time.Duration
	switch kind {
	case "open":
		start, end = 8*time.Hour+55*time.Minute, 9*time.Hour+15*time.Minute
	case "broker_close":
		start, end = 15*time.Hour, 15*time.Hour+30*time.Minute
	default:
		return time.Time{}, ledger.ErrInvalidLedgerInput
	}
	if now.Before(day.Add(start)) || !now.Before(day.Add(end)) {
		return time.Time{}, errors.New("outside ordinary Huaxin snapshot collection window")
	}
	return day.Add(end), nil
}

func collectSnapshot(ctx context.Context, db *sql.DB, cfg config.Config, req api.ReceiptSnapshot, day time.Time) (redisstream.TestRefreshReport, error) {
	var empty redisstream.TestRefreshReport
	end, err := collectionDeadline(day, req.Kind, time.Now())
	if err != nil {
		return empty, err
	}
	ctx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	view, err := ledger.BeginProfileReview(ctx, db, cfg.Database.ExpectedName)
	if err != nil {
		return empty, errors.New("unverified collection ledger")
	}
	err = view.CheckCaptureSlot(ctx, req.Account, req.Day, req.Kind, req.RunID)
	view.Close()
	if err != nil {
		return empty, errors.New("capture slot unavailable; inspect original publication")
	}
	client, err := market.NewMeridianClient(cfg.Market)
	if err != nil {
		return empty, errors.New("collection calendar unavailable")
	}
	calendar, err := client.VerifiedTradingDayStatus(ctx, req.Day)
	if err != nil || !calendar.IsTradingDay {
		return empty, errors.New("calendar did not confirm a trading day")
	}
	verify := worker.ProfileBindingCheckURL(cfg.Worker.HealthURL, "test", cfg.AccountProfile())
	r := redisstream.RefreshDayReceipts(ctx, cfg, req.Account, req.Batch, req.Day, req.Publish, verify)
	if !req.Publish && r.State == "ready" {
		return r, nil
	}
	// An existing or interrupted pair is inspection-only. To materialize an
	// existing complete pair the operator must explicitly select -batch.
	if !req.Publish || r.State != "completed" || !r.Asset.Published || r.Positions == nil || !r.Positions.Published {
		return r, errors.New("fresh pair not completed; inspect the original batch, no snapshot published")
	}
	return r, nil
}
