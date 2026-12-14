package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"

	"ti-relay-trader/internal/config"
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

func runAccountRoutesCheck(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("account-routes-check", flag.ContinueOnError)
	path := flags.String("config", "", "account routing YAML (required)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *path == "" || flags.NArg() != 0 {
		return errors.New("usage: relayctl account-routes-check -config FILE")
	}
	f, err := os.Open(*path)
	if err != nil {
		return err
	}
	defer f.Close()
	routes, err := config.DecodeAccountRoutes(f)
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
