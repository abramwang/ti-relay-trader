// Package huaxin shares the single-account simulation sender with the trial CLI.
package huaxin

import (
	"context"
	"database/sql"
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
	// transport, identity and schedule comparison for the manual sender.
	received := receiver.Accounts[0]
	received.ProfileDailySnapshotSource = ""
	if !reflect.DeepEqual(a, received) {
		return config.Config{}, ErrSender
	}
	return cfg, nil
}

// Permission belongs to the independent manual sender only. Do not upsert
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

func VerifyWorkingEvent(ctx context.Context, tx interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, req trading.SubmitOrderRequest, message, session string) error {
	var working bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM order_events e
		JOIN orders o USING(account_id,trade_date,gateway_order_id)
		JOIN raw_stream_messages r ON r.stream_key=e.stream_key AND r.stream_id=e.stream_id
		WHERE e.account_id=$1 AND e.trade_date=$2::date AND e.gateway_order_id=$3
		  AND e.status='working' AND e.origin_message_id=$4
		  AND r.account_id=e.account_id AND r.stream_role='event' AND r.event_type='order.event'
		  AND r.gateway_order_id=e.gateway_order_id
		  AND r.parse_error IS NULL AND r.origin_message_id=$4
		  AND o.status='working' AND NOT o.is_terminal AND o.cum_filled_qty=0
		  AND o.leaves_qty=$5 AND o.adapter_context->>'counter_session_id'=$6
	) AND NOT EXISTS (
		SELECT 1 FROM fills WHERE account_id=$1 AND trade_date=$2::date AND gateway_order_id=$3
	)`, req.AccountID, req.TradeDate, req.GatewayOrderID, message, req.Qty, session).Scan(&working)
	if err != nil || !working {
		return errors.New("no verified working event or fill already observed; no cancel issued")
	}
	return nil
}
