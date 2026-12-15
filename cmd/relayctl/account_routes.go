package main

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"strings"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
)

// Project only routing metadata. Never serialize the profile or its addresses.
type accountRouteCheck struct {
	AccountID          string             `json:"account_id"`
	Environment        config.Environment `json:"environment"`
	AssetClass         config.AssetClass  `json:"asset_class"`
	BrokerID           string             `json:"broker_id"`
	GatewayID          string             `json:"gateway_id"`
	RedisProfile       string             `json:"redis_profile"`
	StreamPrefix       string             `json:"stream_prefix"`
	Enabled            bool               `json:"enabled"`
	TradingEnabled     bool               `json:"trading_enabled"`
	PerformanceEnabled bool               `json:"performance_enabled"`
}

func loadRouteCatalog(path string) (*config.AccountRoutes, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open account routing catalog")
	}
	defer f.Close()
	routes, err := config.DecodeAccountRoutes(f)
	if err != nil {
		return nil, errors.New("invalid account routing catalog")
	}
	return routes, nil
}

func runPerformanceScopeCheck(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("performance-scope-check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	usage := errors.New("usage: relayctl performance-scope-check -config FILE -account ID -expect-scope SHA256")
	values := make(map[string]string)
	for _, name := range []string{"config", "account", "expect-scope"} {
		fs.Func(name, "", func(v string) error {
			if v == "" || values[name] != "" {
				return usage
			}
			values[name] = v
			return nil
		})
	}
	if fs.Parse(args) != nil || fs.NArg() != 0 || fs.NFlag() != 3 {
		return usage
	}
	id, expected := values["account"], values["expect-scope"]
	if b, err := hex.DecodeString(expected); err != nil || len(b) != 32 || strings.ToLower(expected) != expected {
		return usage
	}
	routes, err := loadRouteCatalog(values["config"])
	if err != nil {
		return err
	}
	a, _, ok := routes.Resolve(id)
	if !ok || !a.PerformanceEnabled {
		return errors.New("performance scope requires an eligible production account")
	}
	cfg, err := routes.SecuritiesReviewConfig(a.RedisProfile)
	if err != nil {
		return errors.New("invalid securities profile for performance")
	}
	unverified := errors.New("performance ledger binding not verified")
	db, err := sql.Open("pgx", cfg.Database.DSN)
	if err != nil {
		return unverified
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	read, err := redisstream.BeginPerformanceRead(ctx, cfg, ledger.NewRepository(db), id)
	if err != nil {
		return unverified
	}
	defer read.Close()
	if read.Scope.ScopeSHA256 != expected {
		return errors.New("API and local performance scopes differ")
	}
	return json.NewEncoder(out).Encode(map[string]any{"scope": read.Scope, "matched": true, "read_only": true})
}

func runAccountHandoffCheck(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("account-handoff-check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("config", "", "account routing catalog")
	profile := fs.String("profile", "", "one securities group")
	legacy := fs.String("legacy-config", "", "existing service configuration")
	history := fs.Bool("verify-history", false, "compare full retained histories and command groups")
	if fs.Parse(args) != nil || fs.NArg() != 0 || *path == "" || *profile == "" || *legacy == "" {
		return errors.New("usage: relayctl account-handoff-check -config FILE -profile NAME -legacy-config FILE [-verify-history]")
	}
	routes, err := loadRouteCatalog(*path)
	if err != nil {
		return err
	}
	next, err := routes.SecuritiesReviewConfig(*profile)
	if err != nil {
		return errors.New("invalid securities profile, source or worker address")
	}
	old, err := config.Load(*legacy)
	if err != nil {
		return errors.New("invalid legacy service configuration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	review := redisstream.ReviewProfileHandoff
	if *history {
		review = redisstream.VerifyProfileHandoff
	}
	report := review(ctx, *old, next)
	if err := json.NewEncoder(out).Encode(report); err != nil {
		return err
	}
	if report.Decision == "blocked" {
		return errors.New("handoff review blocked; see report")
	}
	return nil
}

func runAccountRoutesCheck(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("account-routes-check", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	usage := errors.New("usage: relayctl account-routes-check -config FILE | -production-config FILE -test-config FILE")
	paths := make(map[string]string)
	for _, name := range []string{"config", "production-config", "test-config"} {
		flags.Func(name, "", func(path string) error {
			if strings.TrimSpace(path) == "" || paths[name] != "" {
				return usage
			}
			paths[name] = path
			return nil
		})
	}
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return usage
	}
	if len(paths) == 2 && paths["production-config"] != "" && paths["test-config"] != "" {
		live, err := os.Open(paths["production-config"])
		if err != nil {
			return errors.New("cannot open production configuration")
		}
		defer live.Close()
		paper, err := os.Open(paths["test-config"])
		if err != nil {
			return errors.New("cannot open test configuration")
		}
		defer paper.Close()
		summary, err := config.CheckLegacySecuritiesPair(live, paper)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{
			"offline_only": true, "cutover_authorized": false, "legacy_securities": summary,
		})
	}
	if len(paths) != 1 || paths["config"] == "" {
		return usage
	}
	routes, err := loadRouteCatalog(paths["config"])
	if err != nil {
		return err
	}
	var rows []accountRouteCheck
	for _, id := range routes.AccountIDs() {
		a, _, ok := routes.Resolve(id)
		if !ok {
			return errors.New("account binding missing from routing plan")
		}
		rows = append(rows, accountRouteCheck{
			AccountID: a.AccountID, Environment: a.Environment, AssetClass: a.AssetClass,
			BrokerID: a.BrokerID, GatewayID: a.GatewayID, RedisProfile: a.RedisProfile,
			StreamPrefix: a.StreamPrefix, Enabled: a.Enabled, TradingEnabled: a.TradingEnabled,
			PerformanceEnabled: a.PerformanceEnabled,
		})
	}
	return json.NewEncoder(out).Encode(map[string]any{"offline_only": true, "accounts": rows})
}
