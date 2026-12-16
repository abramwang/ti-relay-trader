package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"strings"
	"time"

	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/worker"
)

func runTestReceiptsQuery(args []string, out io.Writer) error {
	usage := errors.New("usage: relayctl test-receipts-query -config FILE -profile NAME -account ID -batch KEY -kind asset|positions|refresh [-execute]")
	fs := flag.NewFlagSet("test-receipts-query", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	values := map[string]string{}
	for _, name := range []string{"config", "profile", "account", "batch", "kind"} {
		fs.Func(name, "", func(s string) error {
			if strings.TrimSpace(s) == "" || s != strings.TrimSpace(s) || values[name] != "" {
				return usage
			}
			values[name] = s
			return nil
		})
	}
	var execute bool
	fs.BoolFunc("execute", "", func(s string) error {
		if execute || s != "true" {
			return usage
		}
		execute = true
		return nil
	})
	if fs.Parse(args) != nil || fs.NArg() != 0 || len(values) != 5 || (values["kind"] != "asset" && values["kind"] != "positions" && values["kind"] != "refresh") {
		return usage
	}
	routes, err := loadRouteCatalog(values["config"])
	if err != nil {
		return err
	}
	cfg, err := routes.SecuritiesReviewConfig(values["profile"])
	if err != nil || !cfg.TestReceiveOnly() {
		return errors.New("an isolated TEST receipt profile is required")
	}
	verify := worker.ProfileBindingCheckURL(cfg.Worker.HealthURL, string(cfg.Service.Environment), cfg.AccountProfile())
	if values["kind"] == "refresh" {
		report := redisstream.RefreshTestReceipts(context.Background(), cfg, values["account"], values["batch"], execute, verify)
		if err := json.NewEncoder(out).Encode(report); err != nil {
			return err
		}
		if report.State == "completed" || (!execute && report.State == "ready") {
			return nil
		}
		return errors.New("refresh incomplete; inspect the same batch without -execute, do not resend")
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
