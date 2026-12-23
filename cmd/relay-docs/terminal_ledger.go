package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/events"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/terminalquery"
)

const terminalLedgerPrefix = "/terminal-ledger"

// Use only the test account identities and database. In particular, never
// inherit its publisher, refresh policy, CTP manifest or credential admin.
func terminalLedgerConfig(live, test config.Config) (config.Config, error) {
	if live.Service.Mode != config.ModeDocs || live.Service.Environment != config.EnvironmentProduction ||
		live.Database.ExpectedName == "" || strings.HasSuffix(strings.ToLower(live.Database.ExpectedName), "_test") ||
		test.Service.Environment != config.EnvironmentTest || test.Redis.Env != "test" ||
		!strings.HasSuffix(test.Database.ExpectedName, "_test") || test.Database.DSN == "" || len(test.Accounts) == 0 {
		return config.Config{}, errors.New("terminal requires distinct production and test ledgers")
	}
	cfg := config.Config{
		Service: config.ServiceConfig{Mode: config.ModeAPI, Environment: config.EnvironmentTest},
		Redis:   config.RedisConfig{Env: "test"}, Database: test.Database, Market: live.Market,
	}
	for _, account := range test.Accounts {
		id := account.AccountID
		if id == "" || id == "." || id == ".." || strings.TrimSpace(id) != id || strings.ContainsAny(id, "/%?#") ||
			!strings.HasPrefix(account.StreamPrefix, "relay:test:v1:"+account.BrokerID+":") {
			return config.Config{}, errors.New("invalid terminal test binding")
		}
		if _, exists := live.AccountRoute(id); exists {
			return config.Config{}, errors.New("terminal account overlaps production")
		}
		if _, exists := cfg.AccountRoute(id); exists {
			return config.Config{}, errors.New("duplicate terminal test account")
		}
		account.TradingEnabled = false
		account.OrderEntrySchedule = nil
		cfg.Accounts = append(cfg.Accounts, account)
	}
	return cfg, nil
}

func (s *portalServer) bindTerminalLedger(mux *http.ServeMux, path string, notifications bool) (func(), error) {
	if path == "" {
		return func() {}, nil
	}
	if !filepath.IsAbs(path) || s.cfg.Service.Mode != config.ModeDocs || s.cfg.Service.Environment != config.EnvironmentProduction {
		return nil, errors.New("terminal ledger requires an absolute config path on the production portal")
	}
	test, err := config.Load(path)
	if err != nil {
		return nil, errors.New("cannot load terminal test ledger configuration")
	}
	cfg, err := terminalLedgerConfig(s.cfg, *test)
	if err != nil {
		return nil, err
	}
	db, err := openVerifiedDatabase(cfg, true)
	if err != nil {
		return nil, err
	}
	var listener *events.PostgresListener
	cleanup := func() {
		if listener != nil {
			listener.Close()
		}
		_ = db.Close()
	}
	db.SetMaxOpenConns(3)
	db.SetMaxIdleConns(1)
	repo := ledger.NewRepository(db)
	orders, err := orderflow.New(orderflow.Options{Config: cfg, Ledger: repo})
	if err != nil {
		cleanup()
		return nil, err
	}
	if notifications {
		listener = events.StartProfilePostgresListener(context.Background(), cfg, s.logger)
	}
	handler, err := api.NewTerminalLedger(cfg, s.logger, orders, repo, listener)
	if err != nil {
		cleanup()
		return nil, err
	}
	mux.Handle(terminalLedgerPrefix+"/", http.StripPrefix(terminalLedgerPrefix, handler))
	if listener != nil {
		s.readLedger = &api.SecuritiesProfile{Config: cfg, Dependencies: api.Dependencies{
			Orders: orders, Settlements: repo, Jobs: repo, DatabasePing: db.PingContext,
			AccountEvents: listener.AccountHub, EventBridgePing: listener.Health,
		}}
	}
	s.testAccounts = cfg.Accounts
	s.testLedgerEvents = notifications
	s.testQueryScopes = make(map[string]string)
	for _, a := range cfg.Accounts {
		s.testQueryScopes[a.AccountID] = terminalquery.Scope(*test, a.AccountID)
	}
	return cleanup, nil
}

// Only public display fields go into the page, never AccountRouteConfig.
func (s *portalServer) testDirectory() string {
	var rows []map[string]any
	for _, a := range s.testAccounts {
		rows = append(rows, map[string]any{
			"account_id": a.AccountID, "alias": a.Alias, "broker_id": a.BrokerID, "gateway_id": a.GatewayID,
			"environment": "test", "asset_class": "securities", "enabled": a.Enabled, "trading_enabled": false,
			"manual_controls": s.controls["test/"+a.AccountID] != nil, "counter_trade_date": a.CounterTradeDate,
		})
	}
	data, _ := json.Marshal(rows)
	return string(data)
}

// A bookmark is a selection, never an environment override. If the mapping
// disappeared or changed, do not reopen that bookmark on the first live account.
func (s *portalServer) terminalSelection(r *http.Request, data map[string]string) bool {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return false
	}
	pinned := q.Has("terminal_account") || q.Has("terminal_scope")
	if len(s.testAccounts) == 0 {
		return !pinned
	}
	data["TestDirectory"] = s.testDirectory()
	data["EnvironmentLabel"] = "实盘"
	if !pinned {
		return true
	}
	id := q.Get("terminal_account")
	if id == "" || len(q["terminal_account"]) != 1 || len(q["terminal_scope"]) != 1 {
		return false
	}
	data["SelectedAccount"] = id
	if q.Get("terminal_scope") == "production" {
		_, ok := s.cfg.AccountRoute(id)
		return ok
	}
	for _, a := range s.testAccounts {
		if id == a.AccountID && q.Get("terminal_scope") == "test" {
			data["TestLedger"] = "true"
			if s.standardReads[id] {
				data["StandardReads"] = "true"
			}
			if s.testLedgerEvents {
				data["TestLedgerEvents"] = "true"
			}
			data["Environment"] = "test"
			data["EnvironmentClass"] = "test"
			data["EnvironmentLabel"] = "仿真 · 只读账本"
			if s.testQuery != nil && s.testQuery.account == id && s.testQuery.authorized(r) {
				data["TestQueryMode"] = s.testQuery.mode
				if s.testQuery.mode == terminalAllowQuery {
					data["TestQuery"] = s.testQuery.origin
					data["EnvironmentLabel"] = "仿真 · 仅查询"
				}
			}
			return true
		}
	}
	return false
}
