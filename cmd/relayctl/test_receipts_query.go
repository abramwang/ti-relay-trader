package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"strconv"
	"strings"
	"time"

	"ti-relay-trader/internal/accountbaseline"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/terminalquery"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/worker"
)

// Private portal adapter. Unlike the operator CLI it cannot select individual
// steps, override the bound account's profile, or resume an interrupted pair.
func runTerminalTestRefresh(args []string, in io.Reader, out io.Writer) error {
	invalid := errors.New("invalid terminal TEST refresh scope")
	var req terminalquery.Request
	d := json.NewDecoder(in)
	d.DisallowUnknownFields()
	if len(args) != 1 || d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF || req.Scope == "" {
		return invalid
	}
	routes, err := loadRouteCatalog(args[0])
	if err != nil {
		return invalid
	}
	a, _, ok := routes.Resolve(req.Account)
	if !ok {
		return invalid
	}
	cfg, err := routes.SecuritiesReviewConfig(a.RedisProfile)
	if err != nil || !cfg.TestReceiveOnly() || len(cfg.Accounts) != 1 || a.TradingEnabled ||
		terminalquery.Scope(cfg, req.Account) != req.Scope {
		return invalid
	}
	result := terminalquery.Result{Account: req.Account, Batch: req.Batch}
	if req.Mode == "check" && req.Batch == "" {
		result.State = "configured"
		return json.NewEncoder(out).Encode(result)
	}
	if !terminalquery.WebBatch.MatchString(req.Batch) || (req.Mode != "execute" && req.Mode != "inspect") {
		return invalid
	}
	verify := worker.ProfileBindingCheckURL(cfg.Worker.HealthURL, string(cfg.Service.Environment), cfg.AccountProfile())
	r := redisstream.RefreshTestReceipts(context.Background(), cfg, req.Account, req.Batch, req.Mode == "execute", verify)
	step := func(q redisstream.TestQueryReport) terminalquery.Step {
		return terminalquery.Step{State: q.State, Problem: q.Problem, Rows: q.Rows, Published: q.Published}
	}
	result.State, result.Asset = r.State, step(r.Asset)
	if r.Positions != nil {
		p := step(*r.Positions)
		result.Positions = &p
	}
	return json.NewEncoder(out).Encode(result)
}

func receiptFlags(fs *flag.FlagSet, usage error, extra ...string) map[string]string {
	fs.SetOutput(io.Discard)
	values := make(map[string]string)
	for _, name := range append([]string{"config", "profile", "account"}, extra...) {
		fs.Func(name, "", func(value string) error {
			if value == "" || value != strings.TrimSpace(value) || values[name] != "" {
				return usage
			}
			values[name] = value
			return nil
		})
	}
	return values
}

func receiptProfile(values map[string]string) (config.Config, error) {
	routes, err := loadRouteCatalog(values["config"])
	if err != nil {
		return config.Config{}, err
	}
	cfg, err := routes.SecuritiesReviewConfig(values["profile"])
	if err != nil || !cfg.TestReceiveOnly() {
		return config.Config{}, errors.New("an isolated TEST receipt profile is required")
	}
	return cfg, nil
}

func runTestReceiptsReview(args []string, out io.Writer) error {
	usage := errors.New("usage: relayctl test-receipts-review -config FILE -profile NAME -account ID [-baseline-sources [-asset-id MSG -positions-id MSG [-orders-id MSG -fills-id MSG [-simulation-day]]] | -refresh-batch KEY -activity-batch KEY -security-id SYMBOL.EXCHANGE -side B|S -price DECIMAL -qty N]")
	fs := flag.NewFlagSet("test-receipts-review", flag.ContinueOnError)
	baseline := false
	dayOnly := false
	fs.BoolFunc("simulation-day", "", func(value string) error {
		if value != "true" || dayOnly {
			return usage
		}
		dayOnly = true
		return nil
	})
	fs.BoolFunc("baseline-sources", "", func(value string) error {
		if value != "true" || baseline {
			return usage
		}
		baseline = true
		return nil
	})
	previewFlags := []string{"refresh-batch", "activity-batch", "security-id", "side", "price", "qty"}
	values := receiptFlags(fs, usage, append(previewFlags, "asset-id", "positions-id", "orders-id", "fills-id")...)
	if fs.Parse(args) != nil || fs.NArg() != 0 ||
		values["config"] == "" || values["profile"] == "" || values["account"] == "" {
		return usage
	}
	ids := redisstream.TestBaselineSampleIDs{
		Asset: values["asset-id"], Positions: values["positions-id"], Orders: values["orders-id"], Fills: values["fills-id"],
	}
	if dayOnly && (!baseline || ids.Orders == "") {
		return usage
	}
	if baseline {
		if !ids.Valid() {
			return usage
		}
		for _, name := range previewFlags {
			if values[name] != "" {
				return usage
			}
		}
	} else if ids != (redisstream.TestBaselineSampleIDs{}) || len(values) != 3 && len(values) != 9 {
		return usage
	}
	cfg, err := receiptProfile(values)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result := map[string]any{
		"account_id": values["account"], "profile": cfg.AccountProfile(), "environment": "test",
		"read_only": true, "execution_authorized": false,
	}
	if baseline {
		verify := worker.ProfileBindingCheckURL(cfg.Worker.HealthURL, string(cfg.Service.Environment), cfg.AccountProfile())
		r, err := redisstream.ReviewTestBaselineSample(ctx, cfg, values["account"], ids, verify)
		if err != nil {
			return errors.New("TEST baseline source binding or evidence unavailable; no action taken")
		}
		result["baseline_sources"] = r
		var day accountbaseline.SimulationDayReview
		if ids.Orders != "" {
			day = accountbaseline.ReviewSimulationDay(r, time.Now())
			result["simulation_day"] = day
		}
		if err := json.NewEncoder(out).Encode(result); err != nil {
			return err
		}
		if dayOnly {
			if !day.Fresh || !day.SampleMatched {
				return errors.New("TEST day sample stale or unmatched; no action taken")
			}
			return nil
		}
		if len(r.Problems) > 0 {
			return errors.New("TEST baseline source review found gaps; no action taken")
		}
		return nil
	}
	if len(values) == 9 {
		qty, err := strconv.ParseInt(values["qty"], 10, 64)
		if err != nil || qty < 1 || strconv.FormatInt(qty, 10) != values["qty"] {
			return usage
		}
		report, preview, err := redisstream.PreviewTestOrder(ctx, cfg, values["account"], redisstream.TestOrderPlan{
			RefreshBatch: values["refresh-batch"], ActivityBatch: values["activity-batch"],
			SecurityID: values["security-id"], Side: trading.TradeSide(values["side"]), Price: values["price"], Qty: qty,
		})
		if err != nil {
			return err
		}
		result["ledger"], result["archive_preview"] = report, preview
	} else {
		report, err := redisstream.ReviewTestObligations(ctx, cfg, values["account"])
		if err != nil {
			return errors.New("TEST ledger obligations could not be verified; no action taken")
		}
		result["ledger"] = report
	}
	return json.NewEncoder(out).Encode(result)
}

func runTestReceiptsQuery(args []string, out io.Writer) error {
	usage := errors.New("usage: relayctl test-receipts-query -config FILE -profile NAME -account ID -batch KEY -kind asset|positions|refresh|activity [-after-orders-heartbeat ID] [-execute]")
	fs := flag.NewFlagSet("test-receipts-query", flag.ContinueOnError)
	values := receiptFlags(fs, usage, "batch", "kind", "after-orders-heartbeat")
	var execute bool
	fs.BoolFunc("execute", "", func(s string) error {
		if execute || s != "true" {
			return usage
		}
		execute = true
		return nil
	})
	if fs.Parse(args) != nil || fs.NArg() != 0 {
		return usage
	}
	heartbeat := values["after-orders-heartbeat"]
	if (heartbeat == "" && len(values) != 5) || (heartbeat != "" && (len(values) != 6 || values["kind"] != "activity")) {
		return usage
	}
	switch values["kind"] {
	case "asset", "positions", "refresh", "activity":
	default:
		return usage
	}
	cfg, err := receiptProfile(values)
	if err != nil {
		return err
	}
	verify := worker.ProfileBindingCheckURL(cfg.Worker.HealthURL, string(cfg.Service.Environment), cfg.AccountProfile())
	pair := func(report any, state string) error {
		if err := json.NewEncoder(out).Encode(report); err != nil {
			return err
		}
		if state == "completed" || (!execute && state == "ready") {
			return nil
		}
		return errors.New("refresh incomplete; inspect the same batch without -execute, do not resend")
	}
	switch values["kind"] {
	case "refresh":
		report := redisstream.RefreshTestReceipts(context.Background(), cfg, values["account"], values["batch"], execute, verify)
		return pair(report, report.State)
	case "activity":
		if heartbeat != "" {
			report := redisstream.ContinueTestActivity(context.Background(), cfg, values["account"], values["batch"], heartbeat, execute, verify)
			return pair(report, report.State)
		}
		report := redisstream.QueryTestActivity(context.Background(), cfg, values["account"], values["batch"], execute, verify)
		return pair(report, report.State)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	report := redisstream.ProbeTestQuery(ctx, cfg, values["account"], values["batch"], values["kind"], execute, verify)
	if err := json.NewEncoder(out).Encode(report); err != nil {
		return err
	}
	switch report.State {
	case "ready", "published", "completed":
		return nil
	default:
		return errors.New("query not verified; inspect the same batch without -execute, do not resend")
	}
}
