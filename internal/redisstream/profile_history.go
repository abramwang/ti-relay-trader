package redisstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

// Digests only. Raw envelopes, group names and broker account numbers never
// become part of a CLI report.
type ProfileHistory struct {
	Stream          string `json:"stream"`
	RetainedFrom    string `json:"retained_from,omitempty"`
	EarlierArchived int64  `json:"earlier_archived,omitempty"`
	FromHead        bool   `json:"read_from_head,omitempty"`
	Rows            int64  `json:"rows"`
	Tail            string `json:"tail,omitempty"`
	GroupDigest     string `json:"groups_sha256,omitempty"`
	Digest          string `json:"history_sha256,omitempty"`
	Problem         string `json:"problem,omitempty"`
}

func intactHistory(info *redis.XInfoStream) bool {
	return info.Length == info.EntriesAdded && info.MaxDeletedEntryID == "0-0" &&
		(info.Length == 0 && info.LastGeneratedID == "0-0" || info.Length > 0 && info.LastGeneratedID == info.LastEntry.ID)
}

func historyBoundary(ctx context.Context, conn *redis.Conn, key string, command bool) ProfileHistory {
	h := ProfileHistory{Stream: key}
	kind, err := conn.Type(ctx, key).Result()
	if err == nil && kind == "none" && !command {
		return h
	}
	if err != nil || kind != "stream" {
		h.Problem = "stream_unavailable"
		return h
	}
	info, err := conn.XInfoStream(ctx, key).Result()
	if err != nil {
		h.Problem = "history_unverified"
		return h
	}
	h.Rows, h.Tail = info.Length, info.LastGeneratedID
	if !intactHistory(info) {
		h.Problem = "history_removed_or_unproven"
		return h
	}
	if !command {
		return h
	}
	groups, err := conn.XInfoGroups(ctx, key).Result()
	if err != nil || len(groups) == 0 || int64(len(groups)) != info.Groups {
		h.Problem = "command_groups_unverified"
		return h
	}
	var names []string
	for _, g := range groups {
		if g.Pending != 0 || g.Lag != 0 || g.LastDeliveredID != h.Tail || (h.Rows > 0 && g.EntriesRead != h.Rows) {
			h.Problem = "command_group_not_drained"
			return h
		}
		names = append(names, g.Name)
	}
	sort.Strings(names)
	raw, _ := json.Marshal(names)
	h.GroupDigest = profileDigest(string(raw))
	return h
}

func validateHistoricalBody(cfg config.Config, key, role, account string, entry ledger.LedgerStreamInput, command bool) bool {
	route, ok := cfg.AccountRoute(account)
	if !ok || key != route.StreamPrefix+":"+role {
		return false
	}
	if !command {
		owner, err := validateProfileMessage(cfg, ledgerStreamCursor{name: key, role: role}, redis.XMessage{ID: entry.EntryID, Values: map[string]any{"body": entry.Body}})
		return err == nil && owner.AccountID == account
	}
	var w struct {
		Protocol    string `json:"protocol"`
		MessageType string `json:"message_type"`
		MessageID   string `json:"message_id"`
		Action      string `json:"action"`
		Payload     struct {
			AccountID string `json:"account_id"`
		} `json:"payload"`
	}
	if ledger.ValidateCurrentBaselineSourceJSON(entry.Body) != nil || json.Unmarshal(entry.Body, &w) != nil ||
		w.Protocol != Protocol || w.MessageType != "command" || w.MessageID == "" || w.Payload.AccountID != account {
		return false
	}
	stream, err := CommandStreamForAction(NewStreams(route.StreamPrefix), w.Action)
	return err == nil && stream == key
}

// Plain XREAD never joins a consumer group or acknowledges work. Compare
// every entry with its archive, not just the latest retained message.
func (h *ProfileHistory) compare(ctx context.Context, view *ledger.ProfileReview, conn *redis.Conn, cfg config.Config, role string, command bool) string {
	if h.Problem != "" {
		return ""
	}
	direction := "out"
	if command {
		direction = "in"
	}
	const batch = 64
	var page []ledger.LedgerStreamInput
	cursor := "0-0"
	digest := sha256.New()
	retained := sha256.New()
	count, err := view.CompareHistory(ctx, h.Stream, role, direction, func(id, account, hash string) error {
		if cfg.TestReceiveOnly() && h.RetainedFrom != "" {
			cmp, e := ledger.CompareCurrentBaselineStreamIDs(id, h.RetainedFrom)
			if e != nil {
				return e
			}
			if cmp < 0 {
				// The DB predates this Redis stream. Pin the earlier archive
				// separately, without claiming it was verified against Redis.
				fmt.Fprintf(digest, "archive-only:%s:%s\n", id, hash)
				h.EarlierArchived++
				return nil
			}
		}
		if len(page) == 0 {
			response, e := conn.Do(ctx, "XREAD", "COUNT", batch, "STREAMS", h.Stream, cursor).Result()
			if e != nil {
				return e
			}
			page, e = decodeLedgerRead(h.Stream, cursor, batch, response)
			if e != nil {
				return e
			}
		}
		if len(page) == 0 || page[0].EntryID != id || profileDigest(string(page[0].Body)) != hash ||
			!validateHistoricalBody(cfg, h.Stream, role, account, page[0], command) {
			return ledger.ErrLedgerCaptureConflict
		}
		fmt.Fprintf(digest, "%s:%s\n", id, hash)
		fmt.Fprintf(retained, "%s:%s\n", id, hash)
		cursor, page = id, page[1:]
		return nil
	})
	if err != nil || count-h.EarlierArchived != h.Rows || len(page) != 0 || (h.Rows > 0 && cursor != h.Tail) {
		h.Problem = "history_archive_mismatch"
		return ""
	}
	h.Digest = hex.EncodeToString(digest.Sum(nil))
	return hex.EncodeToString(retained.Sum(nil))
}

// With a live OC, heartbeats keep arriving during review. Anchor only the
// intact head when neither PG archive nor checkpoint exists. Appends are OK;
// a different head, truncation or deletion invalidates the digest.
func receiptBoundary(ctx context.Context, conn *redis.Conn, cfg config.Config, key string, command, fromHead bool) ProfileHistory {
	h := historyBoundary(ctx, conn, key, command)
	if !cfg.TestReceiveOnly() || h.Problem != "" {
		return h
	}
	if h.Rows == 0 {
		if fromHead {
			h.Problem = "heartbeat_head_missing"
		}
		return h
	}
	info, err := conn.XInfoStream(ctx, key).Result()
	if err != nil || info.Length != info.EntriesAdded || info.MaxDeletedEntryID != "0-0" || info.FirstEntry.ID == "" {
		h.Problem = "history_removed_or_unproven"
		return h
	}
	h.RetainedFrom = info.FirstEntry.ID
	if fromHead {
		_, err := validateProfileMessage(cfg, ledgerStreamCursor{name: key, role: SuffixHB}, info.FirstEntry)
		if err != nil {
			h.Problem = "heartbeat_head_invalid"
			return h
		}
		body, _ := bodyString(info.FirstEntry.Values["body"])
		h.Rows, h.Tail, h.FromHead, h.Digest = 0, "", true, profileDigest(body)
	}
	return h
}

func (r *HandoffReview) verifyHistory(ctx context.Context, view *ledger.ProfileReview, conn *redis.Conn, cfg config.Config, db int, run, expected string) {
	outputTails := make(map[string]string, len(r.Streams))
	fromHead := make(map[string]bool)
	retainedErrors := make(map[string]string)
	for _, s := range r.Streams {
		outputTails[s.Stream] = s.RedisTail
		fromHead[s.Stream] = s.State == "heartbeat_backlog"
		if s.RetainedError != "" {
			retainedErrors[s.Stream] = s.RetainedError
		}
	}
	var boundaries []ProfileHistory
	for _, prefix := range PrefixesFromConfig(cfg) {
		for _, role := range []string{SuffixCmdTrade, SuffixCmdQuery, SuffixReply, SuffixEvent, SuffixHB, SuffixDLQ} {
			key := prefix + ":" + role
			command := role == SuffixCmdTrade || role == SuffixCmdQuery
			h := receiptBoundary(ctx, conn, cfg, key, command, fromHead[key])
			if !command && !h.FromHead && h.Problem == "" && h.Tail != outputTails[key] {
				r.block("history_changed_during_review")
				return
			}
			boundaries = append(boundaries, h)
			if !h.FromHead {
				h.compare(ctx, view, conn, cfg, role, command)
			}
			r.History = append(r.History, h)
			if h.Problem != "" {
				r.block("history_not_verified")
				return
			}
		}
		if open, err := view.UnresolvedCommands(ctx, prefix); err != nil || open {
			r.block("command_results_unverified")
			return
		}
	}
	// Only the addition of the binding metadata may differ on replay.
	evidence := []any{"profile-review.v1", view.IdentityDigest(), run, profileBinding(cfg, db, ""), cfg.Accounts, r.Accounts, r.History}
	if cfg.TestReceiveOnly() {
		evidence = append(evidence, retainedErrors)
	}
	raw, _ := json.Marshal(evidence)
	digest := profileDigest(string(raw))
	if expected != "" {
		if expected != digest {
			r.block("review_changed")
			return
		}
		for _, s := range r.Streams {
			if s.State != "legacy" {
				continue
			}
			prefix := s.Stream[:strings.LastIndexByte(s.Stream, ':')]
			bind := view.BindCheckpoint
			if cfg.TestReceiveOnly() {
				bind = view.BindTestReceipt
			}
			if err := bind(ctx, s.Stream, s.Cursor, profileBinding(cfg, db, prefix), s.ArchiveDigest); err != nil {
				r.block("checkpoint_bind_failed")
				return
			}
		}
	}
	for _, b := range boundaries {
		if receiptBoundary(ctx, conn, cfg, b.Stream, b.GroupDigest != "", b.FromHead) != b {
			r.block("history_changed_during_review")
			return
		}
	}
	r.ReviewSHA256 = digest
}
