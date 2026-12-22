package redisstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/trading"
)

// Only used after route validation, inside an archive + projection + checkpoint transaction.
type queryReceiptWriter struct {
	*ledger.Repository
	requireExistingAccount bool
}

const queryIdentityConflict = "Huaxin query page sequence or login identity conflict"

func (w queryReceiptWriter) UpsertAccount(ctx context.Context, a trading.Account) error {
	if w.requireExistingAccount {
		return w.RequireReceiptAccount(ctx, a.AccountID, a.BrokerID)
	}
	return w.Repository.UpsertAccount(ctx, a)
}

// Numbered Huaxin replies are staged in the existing raw archive. Apply the
// logical pages together at the first valid terminal, even across XREADs or
// receiver restarts. Replaying a previously applied query only adds evidence.
func (w queryReceiptWriter) queryReply(ctx context.Context, e EntryEnvelope, r LedgerProcessResult) LedgerProcessResult {
	var header struct {
		Generation json.RawMessage `json:"connection_generation"`
		Chunk      struct {
			Index json.RawMessage `json:"index"`
		} `json:"chunk"`
	}
	if json.Unmarshal([]byte(e.BodyText), &header) != nil {
		r.LedgerErrors++
		return r
	}
	if e.OriginMessageID == "" && !w.requireExistingAccount && header.Generation == nil && header.Chunk.Index == nil {
		return processReplyEnvelope(ctx, w, e, r)
	}
	if e.OriginMessageID == "" {
		r.LedgerErrors++
		return r
	}
	if e.Status == "partial" {
		if header.Chunk.Index != nil {
			return r
		}
		// A stripped index in a new series must not sneak through the
		// legacy incremental projection. Old OC has neither field.
		if header.Generation == nil {
			return processReplyEnvelope(ctx, w, e, r)
		}
	}
	pages, replay, err := w.HuaxinQueryProjection(ctx, e.OriginMessageID, e.Stream, e.StreamID)
	if errors.Is(err, ledger.ErrLedgerCaptureConflict) {
		r.Skipped++
		r.SkipReasons = append(r.SkipReasons, queryIdentityConflict)
		return r
	}
	if err != nil {
		r.LedgerErrors++
		return r
	}
	if replay {
		return r
	}
	r.positionRefresh = e.Action == ActionAccountPositions && e.Status == "completed"
	if len(pages) == 0 {
		return processReplyEnvelope(ctx, w, e, r)
	}
	for _, page := range pages {
		if _, err := testReceiptPage([]byte(page.Body)); err != nil {
			r.LedgerErrors++
			return r
		}
		part, err := DecodeEntry(e.Stream, page.EntryID, map[string]any{"body": page.Body})
		if err != nil || part.Routing != e.Routing {
			r.LedgerErrors++
			return r
		}
		part.nativeAccountID = e.nativeAccountID
		part.positionCutoff = page.SentAt
		r = processReplyEnvelope(ctx, w, part, r)
		if r.Skipped > 0 && r.LedgerErrors == 0 {
			r.LedgerErrors++
		}
		if r.LedgerErrors > 0 {
			return r
		}
	}
	return r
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
		writer := queryReceiptWriter{Repository: repo, requireExistingAccount: cfg.TestReceiveOnly()}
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
			if refresh && result.positionRefresh && result.Skipped != 0 {
				return ledger.ErrLedgerCaptureBinding
			}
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
