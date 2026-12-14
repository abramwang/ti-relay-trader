package redisstream

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

func validateProfileMessage(cfg config.Config, cursor ledgerStreamCursor, message redis.XMessage) error {
	body, ok := bodyString(message.Values["body"])
	if !ok || len(message.Values) != 1 {
		return ledger.ErrLedgerCaptureBinding
	}
	routing, err := validatedLedgerRouting([]byte(body), cursor.role)
	if err != nil {
		return err
	}
	account, ok := cfg.AccountRoute(routing.AccountID)
	if !ok || routing.Env != cfg.Redis.Env || routing.BrokerID != account.BrokerID ||
		routing.GatewayID != account.GatewayID || cursor.name != account.StreamPrefix+":"+cursor.role {
		return ledger.ErrLedgerCaptureBinding
	}
	return nil
}

func applyProfileBatch(ctx context.Context, cfg config.Config, lease *ledger.LedgerStreamWriter, cursor ledgerStreamCursor, messages []redis.XMessage, logger *slog.Logger) (LedgerStreamReport, error) {
	for _, message := range messages {
		if err := validateProfileMessage(cfg, cursor, message); err != nil {
			return LedgerStreamReport{}, fmt.Errorf("profile %s stream %s entry %s: %w", cfg.AccountProfile(), cursor.name, message.ID, err)
		}
	}
	var report LedgerStreamReport
	err := lease.ApplyBatch(ctx, func(repo *ledger.Repository) error {
		report = processLedgerStreamMessages(ctx, repo, cursor.name, cursor.role, cursor.lastID, messages)
		if report.Totals.Archived != len(messages) || report.Totals.ParseErrors != 0 || report.Totals.LedgerErrors != 0 || report.Totals.Unsupported != 0 {
			return fmt.Errorf("profile %s stream %s after %s: incomplete projection, batch rolled back", cfg.AccountProfile(), cursor.name, cursor.lastID)
		}
		cursor.lastID = report.Totals.LastStreamID
		return saveLedgerCheckpoint(ctx, repo, cursor, report, logger)
	})
	return report, err
}
