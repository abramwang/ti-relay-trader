package redisstream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

type LedgerSyncLoopOptions struct {
	Prefixes       []string
	StartID        string
	Count          int64
	Block          time.Duration
	Roles          []string
	Checkpoints    LedgerCheckpointStore
	OnTradeChange  func(context.Context, LedgerTradeChange)
	OnLedgerChange func(context.Context, LedgerChange)
	OnReady        func()
	OnUnavailable  func()
}

type LedgerCheckpointStore interface {
	GetStreamCheckpoint(ctx context.Context, streamKey string) (ledger.StreamCheckpoint, error)
	UpsertStreamCheckpoint(ctx context.Context, checkpoint ledger.StreamCheckpoint) error
}

type LedgerTradeChange struct {
	Stream       string
	Role         string
	AccountIDs   []string
	OrderEvents  int
	Fills        int
	Transfers    int
	LastStreamID string
}

type LedgerChange struct {
	Stream             string
	Role               string
	AccountIDs         []string
	Orders             int
	OrderEvents        int
	CancelAttempts     int
	CancelFailures     int
	LastCancelAttempt  *ledger.OrderCancelAttempt
	CancelFailureItems []ledger.OrderCancelAttempt
	Fills              int
	Transfers          int
	Assets             int
	Positions          int
	LastStreamID       string
}

type ledgerStreamCursor struct {
	name   string
	role   string
	lastID string
}

func RunLedgerSyncLoop(ctx context.Context, cfg config.Config, writer LedgerWriter, opts LedgerSyncLoopOptions, logger *slog.Logger) error {
	scoped := cfg.AccountProfile() != ""
	if scoped && (len(opts.Prefixes) != 0 || opts.Checkpoints == nil || (opts.StartID != "" && opts.StartID != "0")) {
		return errors.New("profile worker requires configured streams and persistent checkpoints without cursor overrides")
	}
	if cfg.Worker.LedgerReceiptManifest != "" {
		return errors.New("durable ledger receipts require the dedicated external worker; legacy sync refused")
	}
	if strings.TrimSpace(cfg.Redis.URL) == "" {
		return errors.New("redis.url is required for ledger sync loop")
	}
	if writer == nil {
		return errors.New("ledger writer is required for ledger sync loop")
	}
	if logger == nil {
		logger = slog.Default()
	}

	redisOptions, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil {
		return err
	}
	client := redis.NewClient(redisOptions)
	defer client.Close()

	prefixes := opts.Prefixes
	if len(prefixes) == 0 {
		prefixes = PrefixesFromConfig(cfg)
	}
	if len(prefixes) == 0 {
		return errors.New("no stream prefixes configured")
	}
	lease, err := acquireLegacyLedgerWriter(ctx, writer, prefixes, opts.Roles)
	if err != nil {
		return err
	}
	defer lease.Close()
	if scoped {
		if err := lease.CheckDatabase(ctx, cfg.Database.ExpectedName); err != nil {
			return err
		}
	}
	writer = lease.Repository()
	if opts.Checkpoints != nil {
		opts.Checkpoints = lease.Repository()
	}
	if err := client.Ping(ctx).Err(); err != nil {
		return err
	}

	startID := strings.TrimSpace(opts.StartID)
	if startID == "" {
		startID = "0"
	}
	count := opts.Count
	if count <= 0 {
		count = 100
	}
	block := opts.Block
	if block <= 0 {
		block = time.Second
	}

	cursors := make([]ledgerStreamCursor, 0, len(prefixes)*2)
	for _, prefix := range prefixes {
		streams := NewStreams(prefix)
		for _, role := range outputRoles(opts.Roles) {
			name := streamNameForRole(streams, role)
			if name == "" {
				continue
			}
			cursorStartID := startID
			if opts.Checkpoints != nil {
				checkpoint, err := opts.Checkpoints.GetStreamCheckpoint(ctx, name)
				switch {
				case err == nil && strings.TrimSpace(checkpoint.LastStreamID) != "":
					cursorStartID = checkpoint.LastStreamID
				case err != nil && !errors.Is(err, ledger.ErrStreamCheckpointNotFound):
					if scoped {
						return fmt.Errorf("read profile checkpoint %s: %w", name, err)
					}
					logger.Warn("relay_ledger_checkpoint_read_failed",
						"stream", name,
						"role", role,
						"error", err,
						"fallback_start_id", startID,
					)
				}
			}
			cursors = append(cursors, ledgerStreamCursor{name: name, role: role, lastID: cursorStartID})
		}
	}
	if len(cursors) == 0 {
		return errors.New("no stream roles configured")
	}
	cursorIndexes := make(map[string]int, len(cursors))
	for i := range cursors {
		cursorIndexes[cursors[i].name] = i
	}

	logger.Info("relay_ledger_sync_loop_started",
		"streams", len(cursors),
		"start_id", startID,
		"count", count,
		"block", block.String(),
	)
	ready := false
	setReady := func(value bool) {
		if ready == value {
			return
		}
		ready = value
		if ready && opts.OnReady != nil {
			opts.OnReady()
		}
		if !ready && opts.OnUnavailable != nil {
			opts.OnUnavailable()
		}
	}
	defer setReady(false)
	for ctx.Err() == nil {
		if err := lease.Check(ctx); err != nil {
			return err
		}
		streams, err := readLedgerStreams(ctx, client, cursors, count, block)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			setReady(false)
			logger.Warn("relay_ledger_sync_read_failed", "error", err)
			if !waitForLedgerSyncRetry(ctx, block) {
				break
			}
			continue
		}
		for _, stream := range streams {
			if ctx.Err() != nil {
				break
			}
			i, ok := cursorIndexes[stream.Stream]
			if !ok {
				if scoped {
					return ledger.ErrLedgerCaptureBinding
				}
				logger.Warn("relay_ledger_sync_unknown_stream", "stream", stream.Stream)
				continue
			}
			cursor := cursors[i]
			var report LedgerStreamReport
			if scoped {
				report, err = applyProfileBatch(ctx, cfg, lease, cursor, stream.Messages, logger)
				if err != nil {
					return err
				}
			} else {
				report = processLedgerStreamMessages(ctx, writer, cursor.name, cursor.role, cursor.lastID, stream.Messages)
			}
			if report.Totals.LastStreamID != "" {
				cursors[i].lastID = report.Totals.LastStreamID
			}
			if !scoped {
				if err := saveLedgerCheckpoint(ctx, opts.Checkpoints, cursors[i], report, logger); err != nil {
					return err
				}
			}
			if report.Count > 0 || len(report.Errors) > 0 {
				logger.Info("relay_ledger_sync_stream_batch",
					"stream", report.Name,
					"role", report.Role,
					"count", report.Count,
					"last_stream_id", cursors[i].lastID,
					"archived", report.Totals.Archived,
					"orders", report.Totals.Orders,
					"order_events", report.Totals.OrderEvents,
					"cancel_attempts", report.Totals.CancelAttempts,
					"cancel_failures", report.Totals.CancelFailures,
					"fills", report.Totals.Fills,
					"transfers", report.Totals.Transfers,
					"assets", report.Totals.Assets,
					"positions", report.Totals.Positions,
					"skipped", report.Totals.Skipped,
					"ledger_errors", report.Totals.LedgerErrors,
					"parse_errors", report.Totals.ParseErrors,
					"dead_letters", report.Totals.DeadLetters,
					"data_quality_dead_letters", report.Totals.DataQualityDLQ,
					"gateway_status_normalized", report.Totals.GatewayStatusNormalized,
					"processing_duration_ms", report.ProcessingDuration.Milliseconds(),
				)
			}
			notifyLedgerChanges(ctx, opts, report)
		}
		if ctx.Err() == nil {
			setReady(true)
		}
	}
	logger.Info("relay_ledger_sync_loop_stopped", "reason", ctx.Err())
	return nil
}

func notifyLedgerChanges(ctx context.Context, opts LedgerSyncLoopOptions, report LedgerStreamReport) {
	if opts.OnTradeChange != nil && (report.Totals.OrderEvents > 0 || report.Totals.Fills > 0 || report.Totals.Transfers > 0) {
		accountIDs := accountIDsFromLedgerResult(report.Totals)
		if len(accountIDs) > 0 {
			opts.OnTradeChange(ctx, LedgerTradeChange{
				Stream:       report.Name,
				Role:         report.Role,
				AccountIDs:   accountIDs,
				OrderEvents:  report.Totals.OrderEvents,
				Fills:        report.Totals.Fills,
				Transfers:    report.Totals.Transfers,
				LastStreamID: report.Totals.LastStreamID,
			})
		}
	}
	if opts.OnLedgerChange != nil && (report.Totals.Orders > 0 || report.Totals.OrderEvents > 0 || report.Totals.CancelAttempts > 0 || report.Totals.Fills > 0 || report.Totals.Transfers > 0 || report.Totals.Assets > 0 || report.Totals.Positions > 0) {
		accountIDs := accountIDsFromLedgerResult(report.Totals)
		if len(accountIDs) > 0 {
			opts.OnLedgerChange(ctx, LedgerChange{
				Stream:             report.Name,
				Role:               report.Role,
				AccountIDs:         accountIDs,
				Orders:             report.Totals.Orders,
				OrderEvents:        report.Totals.OrderEvents,
				CancelAttempts:     report.Totals.CancelAttempts,
				CancelFailures:     report.Totals.CancelFailures,
				LastCancelAttempt:  report.Totals.LastCancelAttempt,
				CancelFailureItems: report.Totals.CancelFailureItems,
				Fills:              report.Totals.Fills,
				Transfers:          report.Totals.Transfers,
				Assets:             report.Totals.Assets,
				Positions:          report.Totals.Positions,
				LastStreamID:       report.Totals.LastStreamID,
			})
		}
	}
}

func readLedgerStreams(
	ctx context.Context,
	client *redis.Client,
	cursors []ledgerStreamCursor,
	count int64,
	block time.Duration,
) ([]redis.XStream, error) {
	streams := xReadStreams(cursors)
	if len(streams) == 0 {
		return nil, nil
	}
	result, err := client.XRead(ctx, &redis.XReadArgs{
		Streams: streams,
		Count:   count,
		Block:   block,
	}).Result()
	if err != nil {
		if err == redis.Nil {
			return nil, nil
		}
		return nil, err
	}

	return result, nil
}

func xReadStreams(cursors []ledgerStreamCursor) []string {
	streams := make([]string, 0, len(cursors)*2)
	for _, cursor := range cursors {
		streams = append(streams, cursor.name)
	}
	for _, cursor := range cursors {
		streams = append(streams, cursor.lastID)
	}
	return streams
}

func waitForLedgerSyncRetry(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func saveLedgerCheckpoint(ctx context.Context, store LedgerCheckpointStore, cursor ledgerStreamCursor, report LedgerStreamReport, logger *slog.Logger) error {
	if store == nil || (report.Count == 0 && len(report.Errors) == 0) {
		return nil
	}
	now := time.Now().UTC()
	checkpoint := ledger.StreamCheckpoint{
		StreamKey:      cursor.name,
		Role:           cursor.role,
		LastStreamID:   cursor.lastID,
		LastError:      ledgerCheckpointError(report.Errors),
		ProcessedCount: int64(report.Count),
		ErrorCount:     int64(len(report.Errors)),
		Metadata: map[string]any{
			"last_batch_archived":                  report.Totals.Archived,
			"last_batch_orders":                    report.Totals.Orders,
			"last_batch_order_events":              report.Totals.OrderEvents,
			"last_batch_fills":                     report.Totals.Fills,
			"last_batch_transfers":                 report.Totals.Transfers,
			"last_batch_assets":                    report.Totals.Assets,
			"last_batch_positions":                 report.Totals.Positions,
			"last_batch_parse_errors":              report.Totals.ParseErrors,
			"last_batch_ledger_errors":             report.Totals.LedgerErrors,
			"last_batch_dead_letters":              report.Totals.DeadLetters,
			"last_batch_data_quality":              report.Totals.DataQualityDLQ,
			"last_batch_gateway_status_normalized": report.Totals.GatewayStatusNormalized,
		},
	}
	if len(report.Errors) > 0 {
		last := report.Errors[0]
		code := firstNonEmpty(last.Code, "CHECKPOINT_ERROR")
		if len(report.Errors) != 1 {
			code = "MULTIPLE_CHECKPOINT_ERRORS"
		}
		checkpoint.Metadata["active_error"] = map[string]any{
			"code": code, "message": checkpoint.LastError,
			"action":    last.Action,
			"stream_id": last.StreamID, "observed_at": now,
		}
		checkpoint.Metadata["last_error_stream_id"] = last.StreamID
	} else if previous, err := store.GetStreamCheckpoint(ctx, cursor.name); err == nil && previous.LastError != "" {
		checkpoint.LastError = previous.LastError
		// An unrelated successful batch cannot prove recovery of this command.
		checkpoint.Metadata["last_error_stream_id"] = checkpointErrorStreamID(previous.Metadata, previous.LastError)
	}
	if report.Count > 0 {
		checkpoint.LastSeenAt = now
		checkpoint.LastProcessedAt = now
	}
	if checkpoint.LastStreamID == "" {
		checkpoint.LastStreamID = "0"
	}
	if err := store.UpsertStreamCheckpoint(ctx, checkpoint); err != nil {
		logger.Error("relay_ledger_checkpoint_write_failed",
			"stream", cursor.name,
			"role", cursor.role,
			"last_stream_id", cursor.lastID,
			"error", err,
		)
		return err
	}
	return nil
}

func ledgerCheckpointError(errors []LedgerEntryError) string {
	if len(errors) == 0 {
		return ""
	}
	errText := strings.TrimSpace(errors[0].Error)
	if errors[0].StreamID != "" {
		errText = errors[0].StreamID + ": " + errText
	}
	if len(errText) > 500 {
		return errText[:500]
	}
	return errText
}

func accountIDsFromLedgerResult(result LedgerProcessResult) []string {
	accountIDs := result.AccountIDs
	if len(accountIDs) == 0 && strings.TrimSpace(result.LastAccountID) != "" {
		accountIDs = []string{result.LastAccountID}
	}
	return accountIDs
}
