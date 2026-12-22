// Package huaxin verifies the single-account simulation sender for the portal.
package huaxin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"syscall"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/trading"
)

var ErrSender = errors.New("a separate private trading-enabled single-account TEST sender matching the receiver is required")

func Sender(path string, receiver config.Config) (config.Config, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return config.Config{}, ErrSender
	}
	f, err := os.Open(path)
	if err != nil {
		return config.Config{}, ErrSender
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
		return config.Config{}, ErrSender
	}
	catalog, err := config.DecodeAccountRoutes(f)
	if err != nil || len(catalog.AccountIDs()) != 1 {
		return config.Config{}, ErrSender
	}
	senders, err := catalog.SecuritiesAPIConfigs()
	if err != nil || len(senders) != 1 {
		return config.Config{}, ErrSender
	}
	cfg := senders[0]
	if !receiver.TestReceiveOnly() || receiver.Service.Environment != config.EnvironmentTest || len(receiver.Accounts) != 1 ||
		cfg.Service.Environment != config.EnvironmentTest || cfg.Redis.Env != "test" || !cfg.ValidSecuritiesRegistrationScope() ||
		!cfg.Service.SecuritiesCommandRegistration || cfg.Operations.CredentialAdminEnabled || cfg.AutoRefreshEnabled() ||
		cfg.AccountProfile() != receiver.AccountProfile() || cfg.Worker.HealthURL != receiver.Worker.HealthURL ||
		cfg.Redis.ProfileSourceID != receiver.Redis.ProfileSourceID || cfg.Redis.URL != receiver.Redis.URL ||
		cfg.Database.ExpectedName != receiver.Database.ExpectedName || cfg.Database.DSN != receiver.Database.DSN || len(cfg.Accounts) != 1 {
		return config.Config{}, ErrSender
	}
	a := cfg.Accounts[0]
	if !a.Enabled || !a.TradingEnabled || a.BrokerID != "huaxin" || a.GatewayID != a.AccountID || a.AccountID == "" || a.StreamPrefix != "relay:test:v1:huaxin:"+a.AccountID {
		return config.Config{}, ErrSender
	}
	a.TradingEnabled = false
	// Snapshot provenance belongs only to the receiver. Keep the full
	// transport, identity and schedule comparison for the account sender.
	received := receiver.Accounts[0]
	received.ProfileDailySnapshotSource = ""
	if !reflect.DeepEqual(a, received) {
		return config.Config{}, ErrSender
	}
	return cfg, nil
}

// Permission belongs to the independent account sender only. Do not upsert
// its temporary settings into the worker's account or erase existing tags.
type Ledger struct{ *ledger.Repository }

func (r Ledger) UpsertAccount(ctx context.Context, a trading.Account) error {
	return r.RequireReceiptAccount(ctx, a.AccountID, a.BrokerID)
}

func PrivatePath(path string, dir bool) bool {
	info, err := os.Lstat(path)
	if err != nil || !filepath.IsAbs(path) || info.Mode().Perm()&0077 != 0 ||
		(dir && !info.IsDir()) || (!dir && !info.Mode().IsRegular()) {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}
