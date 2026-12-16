package redisstream

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

// Return false only if the command really is absent. Once archived, even
// -execute is inspection only, independent of current OC availability.
func inspectTestQuery(ctx context.Context, q *ledger.TestReceiptQuery, cfg config.Config, streams Streams, batch, kind string, r *TestQueryReport) bool {
	cmd := testQueryCommand(cfg.Accounts[0].AccountID, batch, kind, time.Now())
	id, body, err := q.Find(ctx, cmd.RequestID, cmd.IdempotencyKey)
	if err != nil {
		r.block("command_lookup_failed")
		return true
	}
	if id == "" {
		return false
	}
	r.CommandID = id
	var original CommandEnvelope
	if json.Unmarshal([]byte(body), &original) != nil || parseTime(original.SentAt).IsZero() {
		r.block("command_archive_invalid")
		return true
	}
	cmd = testQueryCommand(cfg.Accounts[0].AccountID, batch, kind, parseTime(original.SentAt))
	expected, _ := json.Marshal(cmd)
	if string(expected) != body {
		r.block("command_identity_conflict")
		return true
	}
	r.MessageID = cmd.MessageID
	status, err := q.Status(ctx, cmd.MessageID)
	if err != nil {
		r.block("reply_lookup_failed")
		return true
	}
	r.Pages = len(status.Replies)
	if len(status.Replies) == 0 {
		r.State = "pending"
		return true
	}
	account := cfg.Accounts[0]
	b, err := q.Boundary(ctx, streams.Reply)
	if err != nil || b.Checkpoint == nil {
		r.block("reply_checkpoint_missing")
		return true
	}
	seen := make(map[string]bool)
	count := 0
	lastID := "0-0"
	for _, reply := range status.Replies {
		order, e1 := ledger.CompareCurrentBaselineStreamIDs(reply.StreamID, lastID)
		covered, e2 := ledger.CompareCurrentBaselineStreamIDs(b.Checkpoint.LastStreamID, reply.StreamID)
		if e1 != nil || e2 != nil || order <= 0 || covered < 0 || reply.StreamKey != streams.Reply || reply.AccountID != account.AccountID ||
			reply.Action != cmd.Action || reply.RequestID != cmd.RequestID || reply.MessageID == "" || seen[reply.MessageID] {
			r.block("reply_identity_conflict")
			return true
		}
		seen[reply.MessageID] = true
		lastID = reply.StreamID
		raw, err := q.Reply(ctx, reply.StreamID)
		if err != nil {
			r.block("reply_archive_missing")
			return true
		}
		n, ok := testQueryPage(cfg, streams, cmd, reply, raw)
		if !ok {
			r.block("reply_page_unverified")
			return true
		}
		count += n
	}
	r.ReplyID = lastID
	switch {
	case !status.Terminal:
		r.State = "pending"
	case status.State == "failed" && status.TerminalCount == 1:
		r.State = "failed"
	case validateRecoveryQuery(status, account.AccountID, cmd.Action) != nil || (cmd.Action == ActionAccountAsset && count != 1):
		r.block("query_completion_unverified")
	default:
		r.State, r.Rows = "completed", &count
	}
	return true
}

func testQueryPage(cfg config.Config, streams Streams, cmd CommandEnvelope, reply ledger.CommandReplyStatus, raw []byte) (int, bool) {
	msg := redis.XMessage{ID: reply.StreamID, Values: map[string]any{"body": string(raw)}}
	a, err := validateProfileMessage(cfg, ledgerStreamCursor{name: streams.Reply, role: SuffixReply}, msg)
	if err != nil || a.AccountID != reply.AccountID {
		return 0, false
	}
	e, err := DecodeEntry(streams.Reply, msg.ID, msg.Values)
	if err != nil || e.MessageID != reply.MessageID || e.OriginMessageID != cmd.MessageID || e.RequestID != cmd.RequestID ||
		e.Action != cmd.Action || e.Status != reply.Status || e.ResultType != reply.ResultType ||
		e.ProducedAt.IsZero() || e.ProducedAt.Before(parseTime(cmd.SentAt).Add(-time.Second)) {
		return 0, false
	}
	if e.Status == "failed" || e.Status == "rejected" {
		return 0, true
	}
	if _, err := testReceiptPage(raw); err != nil {
		return 0, false
	}
	e.nativeAccountID = a.NativeAccountID
	if cmd.Action == ActionAccountAsset {
		asset, _, err := assetFromReplyEnvelope(e)
		return 1, err == nil && asset.AccountID == a.AccountID && e.ResultType == "asset_page"
	}
	rows, err := DecodePositionQueryRecords(e)
	return len(rows), err == nil
}

// The worker and the inspector must agree on page shape. A final position
// page signals a refresh even if it contains zero rows. Missing/null items
// cannot authorize stale-row deletion.
func testReceiptPage(raw []byte) (bool, error) {
	var page struct {
		Action string `json:"action"`
		Status string `json:"status"`
		Code   string `json:"code"`
		Result string `json:"result_type"`
		Origin string `json:"origin_message_id"`
		Chunk  struct {
			Last *bool `json:"is_last"`
		} `json:"chunk"`
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(raw, &page) != nil {
		return false, ledger.ErrLedgerCaptureBinding
	}
	if page.Status == "failed" || page.Status == "rejected" {
		return false, nil
	}
	switch page.Action {
	case ActionAccountAsset:
		if page.Result != "asset_page" {
			return false, ledger.ErrLedgerCaptureBinding
		}
	case ActionAccountPositions:
		var payload positionPagePayload
		if page.Result != "position_page" || json.Unmarshal(page.Payload, &payload) != nil || payload.Items == nil {
			return false, ledger.ErrLedgerCaptureBinding
		}
		for _, item := range payload.Items {
			if strings.TrimSpace(item.Symbol) == "" || strings.TrimSpace(item.Exchange) == "" {
				return false, ledger.ErrLedgerCaptureBinding
			}
		}
	default:
		if page.Result == "asset_page" || page.Result == "position_page" {
			return false, ledger.ErrLedgerCaptureBinding
		}
		return false, nil
	}
	if page.Origin == "" || (page.Code != "" && page.Code != "OK") || page.Chunk.Last == nil ||
		!((page.Status == "partial" && !*page.Chunk.Last) || (page.Status == "completed" && *page.Chunk.Last)) {
		return false, ledger.ErrLedgerCaptureBinding
	}
	return page.Action == ActionAccountPositions && *page.Chunk.Last, nil
}
