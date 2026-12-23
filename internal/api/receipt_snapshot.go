package api

import (
	"context"
	"database/sql"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/redisstream"
)

// ReceiptSnapshot is a local invocation of the grouped snapshot jobs, not
// an HTTP write capability on the portal or a new command publisher.
type ReceiptSnapshot struct {
	Account, Day, Kind, RunID, Batch, CaptureRunID string
	Publish                                        bool
	VerifyPrices                                   bool
	Scheduled                                      bool
}

func (req ReceiptSnapshot) trigger() string {
	if req.Scheduled {
		return "cron"
	}
	return "manual"
}

func RunReceiptSnapshot(ctx context.Context, cfg config.Config, db *sql.DB, req ReceiptSnapshot) (ledger.JobRun, error) {
	var empty ledger.JobRun
	day, err := time.Parse(time.DateOnly, req.Day)
	if err != nil || day.Year() < 1 || !cfg.TestReceiveOnly() || len(cfg.Accounts) != 1 || db == nil ||
		req.RunID == "" || req.Account != cfg.Accounts[0].AccountID {
		return empty, ledger.ErrInvalidLedgerInput
	}
	name := map[string]string{"open": "pre_open_init", "broker_close": "post_close_capture", "close": "post_close_settlement"}[req.Kind]
	if name == "" || (req.VerifyPrices && (req.Publish || req.Kind != "close")) ||
		(req.Kind == "close" && (req.CaptureRunID == "" || req.Batch != "")) ||
		(req.Kind != "close" && (req.Batch == "" || req.CaptureRunID != "")) {
		return empty, ledger.ErrInvalidLedgerInput
	}
	repo := ledger.NewRepository(db)
	s := &Server{cfg: cfg, jobs: repo, settles: repo}
	job, ok := resolveSecuritiesJob(map[string]*Server{req.Account: s}, name, req.Account)
	if !ok {
		return empty, ledger.ErrLedgerCaptureBinding
	}
	if req.VerifyPrices || (req.Publish && req.Kind != "broker_close") {
		s.market, err = market.NewMeridianClient(cfg.Market)
		if err != nil {
			return empty, err
		}
	}
	if req.Kind == "close" {
		view, err := ledger.BeginProfileReview(ctx, db, cfg.Database.ExpectedName)
		if err != nil {
			return empty, err
		}
		view.Close()
		b := job.closeBatch(req.Day, req.RunID, req.CaptureRunID)
		b.Trigger = req.trigger()
		if req.Publish {
			return job.valueClose(ctx, repo, b)
		}
		if req.VerifyPrices {
			_, err = job.closingQuotes(ctx, repo, b)
		} else {
			_, err = repo.CloseSymbols(ctx, b)
		}
		return empty, err
	}
	pair, start, err := redisstream.ArchivedRefresh(ctx, db, cfg, req.Account, req.Batch)
	if err != nil {
		return empty, err
	}
	run := job.captureReport(pair, start, req)
	if err := repo.CheckBrokerCapture(ctx, run, job.route(req.Account), req.Kind); err != nil || !req.Publish {
		return empty, err
	}
	if req.Kind == "open" {
		return repo.PublishSecuritiesOpen(ctx, run, job.routes(), s.openingValuation)
	}
	return repo.PublishBrokerClose(ctx, run, job.routes())
}

// ArchivedRefresh only returns a pair after verifying both terminal replies,
// command keys, page coverage and the receiver checkpoint.
func (job securitiesJob) captureReport(pair redisstream.TestRefreshReport, start time.Time, req ReceiptSnapshot) ledger.JobRun {
	terminal := func(r redisstream.TestQueryReport) map[string]any {
		return map[string]any{"account_id": r.Account, "action": r.Action, "origin_message_id": r.MessageID,
			"success": true, "terminal": true, "terminal_count": 1, "reply_count": r.Pages}
	}
	fresh := map[string]any{"ok": true, "asset_fresh": true, "positions_fresh": true, "refresh_started_at": start,
		"query_terminals": map[string]any{"asset": terminal(pair.Asset), "positions": terminal(*pair.Positions)}}
	return ledger.JobRun{RunID: req.RunID, JobName: job.name, ScopeDigest: job.digest, TargetTradeDate: req.Day,
		StartedAt: start, Status: "succeeded", Trigger: req.trigger(), Report: map[string]any{
			"job": job.name, "selected_account_ids": job.ids, "ok": true, "dry_run": false, "skip_refresh": false,
			"trading_day":   map[string]any{"target_trade_date": req.Day},
			"account_scope": map[string]any{"environment": string(job.server.cfg.Service.Environment), "asset_class": "securities", "performance_only": false},
			"accounts":      []any{map[string]any{"account_id": req.Account, "refresh_freshness": fresh}},
		}}
}
