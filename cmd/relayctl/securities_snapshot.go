package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"regexp"
	"time"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/ledger"
)

var snapshotRunID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)

func runSecuritiesSnapshot(args []string, out io.Writer) error {
	usage := errors.New("usage: relayctl securities-snapshot -config FILE -profile NAME -account ID -trade-date YYYY-MM-DD -run-id ID (-kind open|broker_close -batch KEY | -kind close -capture-run-id ID) [-publish]")
	fs := flag.NewFlagSet("securities-snapshot", flag.ContinueOnError)
	v := receiptFlags(fs, usage, "trade-date", "kind", "run-id", "batch", "capture-run-id")
	var publish bool
	fs.BoolFunc("publish", "", func(value string) error {
		if publish || value != "true" {
			return usage
		}
		publish = true
		return nil
	})
	if fs.Parse(args) != nil || fs.NArg() != 0 || len(v) != 7 || v["config"] == "" || v["profile"] == "" || v["account"] == "" ||
		!snapshotRunID.MatchString(v["run-id"]) || (v["kind"] != "close" && v["kind"] != "broker_close" && v["kind"] != "open") ||
		(v["kind"] == "close" && (!snapshotRunID.MatchString(v["capture-run-id"]) || v["capture-run-id"] == v["run-id"])) ||
		(v["kind"] != "close" && v["batch"] == "") {
		return usage
	}
	if _, err := time.Parse(time.DateOnly, v["trade-date"]); err != nil {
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
		Batch: v["batch"], CaptureRunID: v["capture-run-id"], Publish: publish}
	run, err := api.RunReceiptSnapshot(ctx, cfg, db, req)
	if err != nil {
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
	result := map[string]any{"account_id": req.Account, "environment": cfg.Service.Environment, "snapshot_type": req.Kind,
		"trade_date": req.Day, "run_id": req.RunID, "check_only": !publish, "command_published": false}
	if publish {
		result["job_status"] = run.Status
	}
	if err := json.NewEncoder(out).Encode(result); err != nil {
		return err
	}
	if publish && run.Status != "succeeded" {
		return errors.New("snapshot job did not succeed; inspect the recorded run")
	}
	return nil
}
