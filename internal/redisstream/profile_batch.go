package redisstream

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/trading"
)

type testReceiptWriter struct{ *ledger.Repository }

func (w testReceiptWriter) UpsertAccount(ctx context.Context, a trading.Account) error {
	return w.RequireReceiptAccount(ctx, a.AccountID, a.BrokerID)
}

func validateProfileMessage(cfg config.Config, cursor ledgerStreamCursor, message redis.XMessage) (config.AccountRouteConfig, error) {
	body, ok := bodyString(message.Values["body"])
	if !ok || len(message.Values) != 1 {
		return config.AccountRouteConfig{}, ledger.ErrLedgerCaptureBinding
	}
	routing, err := validatedRoutingForProfile([]byte(body), cursor.role, &cfg)
	if err != nil {
		return config.AccountRouteConfig{}, err
	}
	account, ok := cfg.AccountRoute(routing.AccountID)
	if !ok || routing.Env != cfg.Redis.Env || routing.BrokerID != account.BrokerID ||
		routing.GatewayID != account.GatewayID || cursor.name != account.StreamPrefix+":"+cursor.role {
		return config.AccountRouteConfig{}, ledger.ErrLedgerCaptureBinding
	}
	return account, nil
}

func applyProfileBatch(ctx context.Context, cfg config.Config, lease *ledger.LedgerStreamWriter, cursor *ledgerStreamCursor, messages []redis.XMessage, opts LedgerSyncLoopOptions, logger *slog.Logger) (LedgerStreamReport, error) {
	started := time.Now()
	if len(messages) == 0 {
		return LedgerStreamReport{}, ledger.ErrLedgerCaptureBinding
	}
	accounts := make([]config.AccountRouteConfig, len(messages))
	for i, message := range messages {
		a, err := validateProfileMessage(cfg, *cursor, message)
		if err != nil {
			return LedgerStreamReport{}, fmt.Errorf("profile %s stream %s entry %s: %w", cfg.AccountProfile(), cursor.name, message.ID, err)
		}
		accounts[i] = a
	}
	// One shared gateway can report on several accounts in a single XREAD.
	// Never fan out the aggregate (including another account's cancel reason).
	byAccount := make(map[string]*LedgerProcessResult)
	var ids []string
	report := LedgerStreamReport{Name: cursor.name, Role: cursor.role, StartID: cursor.lastID}
	next := *cursor
	err := lease.ApplyBatch(ctx, func(repo *ledger.Repository) error {
		var writer LedgerWriter = repo
		if cfg.TestReceiveOnly() {
			writer = testReceiptWriter{repo}
		}
		for i, m := range messages {
			a := accounts[i]
			var refresh bool
			if cfg.TestReceiveOnly() && cursor.role == SuffixReply {
				body, _ := bodyString(m.Values["body"])
				var err error
				refresh, err = testReceiptPage([]byte(body))
				if err != nil {
					return err
				}
			}
			result := processLedgerEntry(ctx, writer, cursor.name, m.ID, m.Values, a.NativeAccountID)
			if refresh && result.Skipped != 0 {
				return ledger.ErrLedgerCaptureBinding
			}
			result.positionRefresh = refresh
			if len(result.AccountIDs) != 1 || result.AccountIDs[0] != a.AccountID {
				return ledger.ErrLedgerCaptureBinding
			}
			report.addResult(m, result)
			if byAccount[a.AccountID] == nil {
				ids = append(ids, a.AccountID)
				byAccount[a.AccountID] = &LedgerProcessResult{}
			}
			byAccount[a.AccountID].add(result)
		}
		if report.Totals.Archived != len(messages) || report.Totals.ParseErrors != 0 || report.Totals.LedgerErrors != 0 || report.Totals.Unsupported != 0 {
			return fmt.Errorf("profile %s stream %s after %s: incomplete projection, batch rolled back", cfg.AccountProfile(), cursor.name, cursor.lastID)
		}
		last := messages[len(messages)-1]
		body, _ := bodyString(last.Values["body"])
		next.lastID, next.anchor = last.ID, profileDigest(body)
		return saveLedgerCheckpoint(ctx, repo, next, report, logger)
	})
	if err != nil {
		return LedgerStreamReport{}, err
	}
	*cursor = next
	report.ProcessingDuration = time.Since(started)
	for _, id := range ids {
		notifyLedgerChanges(ctx, opts, LedgerStreamReport{Name: cursor.name, Role: cursor.role, Totals: *byAccount[id]})
	}
	return report, nil
}
