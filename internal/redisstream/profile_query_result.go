package redisstream

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

// Return false only if the command really is absent. Once archived, even
// -execute is inspection only, independent of current OC availability.
func lookupReceipt(ctx context.Context, q *ledger.TestReceiptQuery, streams Streams, account, batch, kind string, guard querySessionGuard, r *TestQueryReport) bool {
	cmd := guard.command(account, batch, kind, time.Now())
	id, body, err := q.Find(ctx, cmd.RequestID, cmd.IdempotencyKey)
	if errors.Is(err, ledger.ErrLedgerCaptureConflict) {
		r.block("command_identity_conflict")
		return true
	}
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
	cmd = guard.command(account, batch, kind, parseTime(original.SentAt))
	expected, _ := json.Marshal(cmd)
	if string(expected) != body {
		r.block("command_identity_conflict")
		return true
	}
	r.MessageID = cmd.MessageID
	r.Receipt = &AccountQueryReceipt{cmd, CommandPublishResult{StreamKey: streams.CmdQuery, StreamID: id, BodyBytes: len(body)}}
	r.State = "archived"
	return true
}

func inspectTestQuery(ctx context.Context, q *ledger.TestReceiptQuery, cfg config.Config, streams Streams, batch, kind string, r *TestQueryReport, observe func(time.Time, EntryEnvelope) bool) bool {
	return inspectArchivedQuery(ctx, q, cfg, streams, batch, kind, querySessionGuard{}, r, observe)
}

func inspectArchivedQuery(ctx context.Context, q *ledger.TestReceiptQuery, cfg config.Config, streams Streams, batch, kind string, guard querySessionGuard, r *TestQueryReport, observe func(time.Time, EntryEnvelope) bool) bool {
	if !lookupReceipt(ctx, q, streams, cfg.Accounts[0].AccountID, batch, kind, guard, r) {
		return false
	}
	if r.Receipt == nil {
		return true
	}
	cmd := r.Receipt.Command
	status, err := q.Status(ctx, cmd.MessageID)
	if err != nil {
		r.block("reply_lookup_failed")
		return true
	}
	r.Pages = len(status.Replies)
	r.replays = status.ReplayedPages
	if status.QueryPageProblem != "" {
		r.block(status.QueryPageProblem)
		return true
	}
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
	var activity testActivityRows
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
		if r.pageSource.Generation == 0 && reply.Status != "failed" && reply.Status != "rejected" {
			if source, index, ok := sampleIdentity(raw); ok && index != nil {
				r.pageSource = source
			}
		}
		n, ok := testQueryPage(cfg, streams, cmd, reply, raw, &activity, observe)
		if !ok {
			r.block("reply_page_unverified")
			return true
		}
		count += n
		if observe != nil {
			r.received = append(r.received, reply.ReceivedAt)
		}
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
		switch cmd.Action {
		case ActionOrderList:
			n := len(activity.open)
			r.Nonterminal, r.openOrders = &n, activity.open
		case ActionFillList:
			r.Transfers = &activity.transfers
		}
	}
	return true
}

func testQueryPage(cfg config.Config, streams Streams, cmd CommandEnvelope, reply ledger.CommandReplyStatus, raw []byte, activity *testActivityRows, observe func(time.Time, EntryEnvelope) bool) (int, bool) {
	msg := redis.XMessage{ID: reply.StreamID, Values: map[string]any{"body": string(raw)}}
	a, err := validateProfileMessage(cfg, ledgerStreamCursor{name: streams.Reply, role: SuffixReply}, msg)
	if err != nil || a.AccountID != reply.AccountID {
		return 0, false
	}
	e, err := DecodeEntry(streams.Reply, msg.ID, msg.Values)
	if err != nil || e.MessageID != reply.MessageID || e.OriginMessageID != cmd.MessageID || e.RequestID != cmd.RequestID ||
		e.Action != cmd.Action || e.Status != reply.Status || e.ResultType != reply.ResultType ||
		e.ProducedAt.IsZero() || e.ProducedAt.Before(parseTime(cmd.SentAt).Add(-ledger.HuaxinClockSkew)) {
		return 0, false
	}
	if e.Status == "failed" || e.Status == "rejected" {
		return 0, true
	}
	e.nativeAccountID = a.NativeAccountID
	if observe != nil && !observe(parseTime(cmd.SentAt), e) {
		return 0, false
	}
	if cmd.Action == ActionOrderList || cmd.Action == ActionFillList {
		return activity.addPage(e, raw)
	}
	if _, err := testReceiptPage(raw); err != nil {
		return 0, false
	}
	if cmd.Action == ActionAccountAsset {
		asset, _, err := assetFromReplyEnvelope(e)
		return 1, err == nil && asset.AccountID == a.AccountID && e.ResultType == "asset_page"
	}
	rows, err := DecodePositionQueryRecords(e)
	return len(rows), err == nil
}

type testOrderKey struct{ day, id string }

// TestWorkingMatch compares identifiers only. A missing row is not a terminal event.
type TestWorkingMatch struct {
	Matched, LedgerOnly, ReplyOnly, UnmatchedDay int
}

// CompareWorkingOrders requires the intake heartbeat of this actual publication.
// Archived batches, partial pages and an unavailable baseline cannot prove zero.
func (r TestQueryReport) CompareWorkingOrders(account, session, day string, before map[string]bool) (TestWorkingMatch, bool) {
	var m TestWorkingMatch
	if before == nil || account == "" || session == "" || day == "" ||
		r.Account != account || r.session != session || r.counterDay != day ||
		!r.Published || r.Action != ActionOrderList || r.State != "completed" ||
		r.Nonterminal == nil || *r.Nonterminal != len(r.openOrders) {
		return m, false
	}
	for _, key := range r.openOrders {
		switch {
		case key.day != day:
			m.UnmatchedDay++
		case before[key.id]:
			m.Matched++
		default:
			m.ReplyOnly++
		}
	}
	m.LedgerOnly = len(before) - m.Matched
	return m, true
}

type testActivityRows struct {
	seen      map[[3]string]bool
	open      []testOrderKey
	transfers int
}

func (a *testActivityRows) first(day, order, fill string) bool {
	if a.seen == nil {
		a.seen = make(map[[3]string]bool)
	}
	key := [3]string{strings.ReplaceAll(strings.TrimSpace(day), "-", ""), strings.TrimSpace(order), strings.TrimSpace(fill)}
	if key[1] == "" || a.seen[key] {
		return false
	}
	a.seen[key] = true
	return true
}

// Inspect broker rows, not derived ledger entries (which can include
// summary fills). Missing rows and repeated identities cannot prove a page.
func (a *testActivityRows) addPage(e EntryEnvelope, raw []byte) (int, bool) {
	var page struct {
		Chunk struct {
			Last *bool `json:"is_last"`
		} `json:"chunk"`
		Payload struct {
			Items []json.RawMessage `json:"items"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &page) != nil || page.Chunk.Last == nil || *page.Chunk.Last != (e.Status == "completed") ||
		page.Payload.Items == nil || (e.Code != "" && e.Code != "OK") {
		return 0, false
	}
	orders, fills, transfers, err := DecodeTradeQueryRecords(e)
	if err != nil || len(orders)+len(fills) != len(page.Payload.Items) {
		return 0, false
	}
	for _, order := range orders {
		if order.AccountID != e.Routing.AccountID || !a.first(order.TradeDate, order.GatewayOrderID, "") {
			return 0, false
		}
		if !order.IsTerminal {
			key := testOrderKey{id: strings.TrimSpace(order.GatewayOrderID)}
			if d, err := parseCompactTradeDate(order.TradeDate); err == nil && d.Year() > 0 {
				key.day = d.Format(time.DateOnly)
			}
			a.open = append(a.open, key)
		}
	}
	for _, fill := range fills {
		if fill.AccountID != e.Routing.AccountID || strings.TrimSpace(fill.FillID) == "" || !a.first(fill.TradeDate, fill.GatewayOrderID, fill.FillID) {
			return 0, false
		}
	}
	for _, transfer := range transfers {
		if transfer.AccountID != e.Routing.AccountID {
			return 0, false
		}
	}
	a.transfers += len(transfers)
	return len(page.Payload.Items), true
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
