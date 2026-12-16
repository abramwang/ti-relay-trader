package redisstream

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

// Only report identifiers, digests and stable diagnostics. In particular, no
// connection strings, native account numbers, raw payloads or driver errors.
type HandoffReview struct {
	Profile           string             `json:"profile"`
	Environment       config.Environment `json:"environment"`
	ObservedAt        time.Time          `json:"observed_at"`
	ReadOnly          bool               `json:"read_only"`
	TestReceiveOnly   bool               `json:"test_receive_only,omitempty"`
	CutoverAuthorized bool               `json:"cutover_authorized"`
	Decision          string             `json:"decision"`
	Problems          []string           `json:"problems,omitempty"`
	Accounts          []AccountReview    `json:"accounts"`
	Streams           []StreamReview     `json:"streams"`
	History           []ProfileHistory   `json:"history,omitempty"`
	ReviewSHA256      string             `json:"review_sha256,omitempty"`
	CheckpointsBound  int                `json:"checkpoints_bound,omitempty"`
}

type AccountReview struct {
	OpenOrdersRetained bool     `json:"open_orders_retained,omitempty"`
	AccountID          string   `json:"account_id"`
	AssetEntryID       string   `json:"asset_entry_id,omitempty"`
	NativeMapping      bool     `json:"native_mapping_configured"`
	Unpublished        *int     `json:"unpublished_registered_commands,omitempty"`
	Problems           []string `json:"problems,omitempty"`
}

type StreamReview struct {
	RetainedError string   `json:"retained_error_sha256,omitempty"`
	Stream        string   `json:"stream"`
	State         string   `json:"state"`
	Cursor        string   `json:"cursor,omitempty"`
	ArchiveID     string   `json:"archive_id,omitempty"`
	RedisTail     string   `json:"redis_tail,omitempty"`
	ArchiveDigest string   `json:"archive_sha256,omitempty"`
	RedisDigest   string   `json:"redis_sha256,omitempty"`
	Problems      []string `json:"problems,omitempty"`
}

func (r *HandoffReview) block(reason string) {
	r.Decision = "blocked"
	r.ReviewSHA256 = ""
	r.Problems = append(r.Problems, reason)
}

func (r *HandoffReview) compareAccounts(old, next config.Config) {
	selected := make(map[string]bool)
	for _, a := range next.Accounts {
		selected[a.StreamPrefix] = true
		row := AccountReview{AccountID: a.AccountID, NativeMapping: a.NativeAccountID != ""}
		previous, ok := old.AccountRoute(a.AccountID)
		if !ok || previous.StreamPrefix != a.StreamPrefix || previous.BrokerID != a.BrokerID || previous.GatewayID != a.GatewayID {
			row.Problems = append(row.Problems, "legacy_account_route_mismatch")
		} else if (!previous.Enabled && a.Enabled) || (!previous.TradingEnabled && a.TradingEnabled) {
			row.Problems = append(row.Problems, "account_permission_increase")
		} else if a.TradingEnabled && previous.OrderEntrySchedule != nil && !reflect.DeepEqual(previous.OrderEntrySchedule, a.OrderEntrySchedule) {
			row.Problems = append(row.Problems, "order_schedule_changed")
		}
		r.Accounts = append(r.Accounts, row)
	}
	// A shared physical cursor cannot be handed off for only some accounts.
	for _, a := range old.Accounts {
		if _, ok := next.AccountRoute(a.AccountID); !ok && selected[a.StreamPrefix] {
			r.Accounts = append(r.Accounts, AccountReview{AccountID: a.AccountID, Problems: []string{"shared_gateway_account_omitted"}})
		}
	}
	for _, a := range r.Accounts {
		if len(a.Problems) > 0 {
			r.block("account_scope_mismatch")
			break
		}
	}
}

// ReviewProfileHandoff reads the named old and new endpoints. It is not an
// activation token: PostgreSQL and Redis are not one atomic snapshot.
func ReviewProfileHandoff(ctx context.Context, old, next config.Config) HandoffReview {
	return reviewProfile(ctx, old, next, inspectProfile, "")
}

// VerifyProfileHandoff additionally walks both command streams and all four
// output histories. Like ReviewProfileHandoff it does not acquire a lease.
func VerifyProfileHandoff(ctx context.Context, old, next config.Config) HandoffReview {
	return reviewProfile(ctx, old, next, verifyProfile, "")
}

// BindReviewedProfile is for the isolated cutover rehearsal. No service or
// CLI invokes it. A matching digest pins observations, not trading permission.
func BindReviewedProfile(ctx context.Context, old, next config.Config, expected string) HandoffReview {
	if len(expected) != 64 {
		return HandoffReview{Decision: "blocked", ReadOnly: true, Problems: []string{"review_required"}}
	}
	return reviewProfile(ctx, old, next, verifyProfile, expected)
}

type reviewPurpose int

const (
	inspectProfile reviewPurpose = iota
	verifyProfile
	prepareTestReceipts
)

// PrepareTestReceipts cannot issue a normal profile proof. It retains the old
// business blockers while moving only the TEST output reader to new ownership.
func PrepareTestReceipts(ctx context.Context, old, next config.Config, expected string) HandoffReview {
	return reviewProfile(ctx, old, next, prepareTestReceipts, expected)
}

func reviewProfile(ctx context.Context, old, next config.Config, purpose reviewPurpose, expected string) HandoffReview {
	r := HandoffReview{Profile: next.AccountProfile(), Environment: next.Service.Environment, ObservedAt: time.Now().UTC(), ReadOnly: expected == "", Decision: "blocked"}
	r.TestReceiveOnly = purpose == prepareTestReceipts
	if next.TestReceiveOnly() != r.TestReceiveOnly || (r.TestReceiveOnly &&
		(next.Service.Environment != config.EnvironmentTest || next.Service.Mode != config.ModeWorker ||
			next.AutoRefreshEnabled() || next.Redis.Env != "test" || !strings.HasSuffix(next.Database.ExpectedName, "_test"))) {
		r.block("receipt_scope_mismatch")
		return r
	}
	if old.AccountProfile() != "" || next.AccountProfile() == "" || len(next.Accounts) == 0 ||
		old.Service.Environment != next.Service.Environment || old.Redis.Env != next.Redis.Env ||
		old.Worker.LedgerReceiptManifest != "" {
		r.block("legacy_scope_or_receiver_mismatch")
		return r
	}
	r.compareAccounts(old, next)
	if len(r.Problems) != 0 {
		return r
	}
	legacyDB, e1 := pgx.ParseConfig(old.Database.DSN)
	targetDB, e2 := pgx.ParseConfig(next.Database.DSN)
	if old.Database.DSN == "" || e1 != nil || e2 != nil || legacyDB.Host != targetDB.Host || legacyDB.Port != targetDB.Port ||
		legacyDB.Database != targetDB.Database || targetDB.Database != next.Database.ExpectedName ||
		(old.Database.ExpectedName != "" && old.Database.ExpectedName != next.Database.ExpectedName) {
		r.block("ledger_configuration_mismatch")
		return r
	}
	legacyRedis, e1 := redis.ParseURL(old.Redis.URL)
	targetRedis, e2 := redis.ParseURL(next.Redis.URL)
	if e1 != nil || e2 != nil || legacyRedis.Network != targetRedis.Network || !strings.EqualFold(legacyRedis.Addr, targetRedis.Addr) ||
		legacyRedis.DB != targetRedis.DB || (legacyRedis.TLSConfig == nil) != (targetRedis.TLSConfig == nil) {
		r.block("redis_configuration_mismatch")
		return r
	}
	var run, marker string
	var current *redis.Conn
	for _, opt := range []*redis.Options{legacyRedis, targetRedis} {
		opt.MaxRetries = -1
		opt.Protocol = 2
		client := redis.NewClient(opt)
		defer client.Close()
		current = client.Conn()
		defer current.Close()
		instance, value, err := readProfileInstance(ctx, current)
		if err != nil || (run != "" && (run != instance || marker != value)) {
			r.block("redis_identity_unverified")
			return r
		}
		run, marker = instance, value
	}
	if marker == "" {
		r.block("source_marker_missing")
	} else if marker != next.Redis.Env+":"+next.Redis.ProfileSourceID {
		r.block("source_marker_mismatch")
		return r
	}
	var view *ledger.ProfileReview
	prefixes := PrefixesFromConfig(next)
	for _, dbConfig := range []*pgx.ConnConfig{legacyDB, targetDB} {
		db := stdlib.OpenDB(*dbConfig)
		defer db.Close()
		var snapshot *ledger.ProfileReview
		var err error
		if dbConfig == targetDB && expected != "" {
			var accounts []string
			for _, a := range next.Accounts {
				accounts = append(accounts, a.AccountID)
			}
			snapshot, err = ledger.BeginProfileBinding(ctx, db, next.Database.ExpectedName, accounts, prefixes)
			if err != nil {
				r.block("handoff_lock_or_ledger_unavailable")
				return r
			}
		} else {
			snapshot, err = ledger.BeginProfileReview(ctx, db, next.Database.ExpectedName)
		}
		if err != nil {
			r.block("ledger_unverified")
			return r
		}
		defer snapshot.Close()
		if view != nil && !view.SameLedger(snapshot) {
			r.block("ledger_identity_mismatch")
			return r
		}
		view = snapshot
	}
	for i, a := range next.Accounts {
		r.Accounts[i].inspect(ctx, view, next, a, targetRedis.DB)
		if purpose != inspectProfile {
			if open, err := view.HasOpenOrders(ctx, a.AccountID); err != nil || (open && !r.TestReceiveOnly) {
				r.Accounts[i].Problems = append(r.Accounts[i].Problems, "open_orders_or_state_unverified")
			} else {
				r.Accounts[i].OpenOrdersRetained = open
			}
		}
	}
	for _, prefix := range prefixes {
		binding := profileBinding(next, targetRedis.DB, prefix)
		for _, role := range []string{SuffixReply, SuffixEvent, SuffixHB, SuffixDLQ} {
			s := StreamReview{Stream: prefix + ":" + role}
			s.inspect(ctx, view, current, next, role, binding)
			r.Streams = append(r.Streams, s)
		}
	}
	r.finish()
	if purpose != inspectProfile && r.Decision != "blocked" {
		r.verifyHistory(ctx, view, current, next, targetRedis.DB, run, expected)
	}
	after, value, err := readProfileInstance(ctx, current)
	if err != nil || run != after || marker != value {
		r.block("redis_changed_during_review")
	}
	if expected != "" && r.Decision != "blocked" {
		if err := view.CommitBinding(); err != nil {
			r.block("commit_unconfirmed_recheck")
		} else {
			for i := range r.Streams {
				if r.Streams[i].State == "legacy" {
					r.Streams[i].State = "bound"
					r.CheckpointsBound++
				}
			}
			r.Decision = "binding_verified"
		}
	}
	if r.TestReceiveOnly && r.Decision != "blocked" {
		r.Decision = "receipt_" + r.Decision
	}
	return r
}

func (r *HandoffReview) finish() {
	if len(r.Accounts) == 0 || len(r.Streams) == 0 {
		r.block("handoff_evidence_missing")
	}
	if len(r.Problems) > 0 {
		return
	}
	for _, a := range r.Accounts {
		if len(a.Problems) > 0 {
			return
		}
	}
	decision := "binding_verified"
	for _, s := range r.Streams {
		if len(s.Problems) > 0 {
			return
		}
		switch s.State {
		case "legacy":
			decision = "binding_required"
		case "bound", "unused", "heartbeat_backlog":
		default:
			r.block("stream_state_unverified")
			return
		}
	}
	r.Decision = decision
}

func (a *AccountReview) inspect(ctx context.Context, view *ledger.ProfileReview, cfg config.Config, route config.AccountRouteConfig, db int) {
	bound, busy, err := view.Publisher(ctx, a.AccountID)
	if err != nil {
		a.Problems = append(a.Problems, "publisher_unverified")
	} else if busy {
		a.Problems = append(a.Problems, "publisher_busy")
	}
	if bound.StreamKey != "" {
		if bound.StreamKey != route.StreamPrefix+":"+SuffixCmdTrade || bound.BindingSHA256 != profileBinding(cfg, db, route.StreamPrefix) {
			a.Problems = append(a.Problems, "publisher_binding_mismatch")
		} else {
			a.Problems = append(a.Problems, "publisher_already_assigned")
		}
	}
	n, err := view.Unpublished(ctx, a.AccountID)
	if err != nil {
		a.Problems = append(a.Problems, "command_history_unverified")
		return
	}
	a.Unpublished = &n
	if n != 0 {
		a.Problems = append(a.Problems, "registered_publication_unresolved")
	}
	stream := route.StreamPrefix + ":" + SuffixReply
	id, raw, err := view.LatestAsset(ctx, stream, a.AccountID)
	if err != nil {
		a.Problems = append(a.Problems, "asset_evidence_unreadable")
		return
	}
	if id == "" {
		a.Problems = append(a.Problems, "asset_evidence_missing")
		return
	}
	if cmp, err := ledger.CompareCurrentBaselineStreamIDs(id, "0"); err != nil || cmp <= 0 {
		a.Problems = append(a.Problems, "asset_entry_invalid")
		return
	}
	a.AssetEntryID = id
	owner, err := validateProfileMessage(cfg, ledgerStreamCursor{name: stream, role: SuffixReply}, redis.XMessage{ID: id, Values: map[string]any{"body": raw}})
	expected := route.NativeAccountID
	if expected == "" {
		expected = route.AccountID
	}
	var result struct {
		Action     string `json:"action"`
		ResultType string `json:"result_type"`
		Status     string `json:"status"`
		Chunk      struct {
			Last bool `json:"is_last"`
		} `json:"chunk"`
		Payload assetPagePayload `json:"payload"`
	}
	if err != nil || owner.AccountID != a.AccountID || json.Unmarshal([]byte(raw), &result) != nil ||
		result.Action != ActionAccountAsset || result.Status != "completed" || result.ResultType != "asset_page" ||
		!result.Chunk.Last || result.Payload.Account.AccountID != expected {
		a.Problems = append(a.Problems, "asset_account_unverified")
	}
}

func (s *StreamReview) inspect(ctx context.Context, view *ledger.ProfileReview, conn *redis.Conn, cfg config.Config, role, binding string) {
	s.State = "unverified"
	fail := func(code string) { s.Problems = append(s.Problems, code) }
	b, err := view.Boundary(ctx, s.Stream)
	if err != nil {
		fail("ledger_boundary_unavailable")
		return
	}
	if b.WriterActive {
		fail("writer_active")
	}
	if b.Dedicated {
		fail("dedicated_receiver")
	}
	if b.ArchiveID != "" {
		if cmp, err := ledger.CompareCurrentBaselineStreamIDs(b.ArchiveID, "0"); err != nil || cmp <= 0 {
			fail("archive_id_invalid")
			return
		}
		s.ArchiveID = b.ArchiveID
		s.ArchiveDigest = profileDigest(b.Body)
		a, err := validateProfileMessage(cfg, ledgerStreamCursor{name: s.Stream, role: role}, redis.XMessage{ID: b.ArchiveID, Values: map[string]any{"body": b.Body}})
		if err != nil || b.AccountID != a.AccountID || b.ParseFailed || b.Role != role || b.Direction != "out" {
			fail("archive_routing_invalid")
		}
	}
	if cp := b.Checkpoint; cp != nil {
		if cmp, err := ledger.CompareCurrentBaselineStreamIDs(cp.LastStreamID, "0"); err != nil || cmp <= 0 {
			fail("checkpoint_id_invalid")
			return
		}
		s.Cursor = cp.LastStreamID
		if cp.Role != role {
			fail("checkpoint_not_clean")
		}
		if active, exists := cp.Metadata["active_error"]; cp.LastError != "" || cp.ErrorCount != 0 || exists {
			if !cfg.TestReceiveOnly() || role != SuffixReply || !view.KnownBatchRejection(ctx, *cp) {
				fail("checkpoint_not_clean")
			} else {
				raw, _ := json.Marshal([]any{active, cp.LastError, cp.ErrorCount, cp.LastStreamID})
				s.RetainedError = profileDigest(string(raw))
			}
		}
		if s.Cursor != s.ArchiveID {
			fail("archive_cursor_mismatch")
		}
		source, hasSource := cp.Metadata["profile_binding_sha256"]
		digest, hasDigest := cp.Metadata["profile_body_sha256"]
		switch {
		case !hasSource && !hasDigest:
			s.State = "legacy"
		case source == binding && digest == s.ArchiveDigest && s.ArchiveDigest != "":
			s.State = "bound"
		default:
			fail("checkpoint_binding_mismatch")
		}
	} else if s.ArchiveID != "" {
		fail("checkpoint_missing")
	} else {
		s.State = "unused"
	}
	kind, err := conn.Type(ctx, s.Stream).Result()
	if err != nil || (kind != "none" && kind != "stream") {
		fail("redis_stream_unverified")
		return
	}
	if kind == "none" {
		if s.Cursor != "" || s.ArchiveID != "" {
			fail("redis_stream_missing")
		}
		return
	}
	info, err := conn.XInfoStream(ctx, s.Stream).Result()
	if err != nil {
		fail("redis_stream_unverified")
		return
	}
	s.RedisTail = info.LastGeneratedID
	if s.Cursor == "" {
		if cfg.TestReceiveOnly() && role == SuffixHB && s.State == "unused" && info.Length > 0 &&
			info.Length == info.EntriesAdded && info.MaxDeletedEntryID == "0-0" {
			// No archive and no checkpoint. The worker must start at 0, not at the tail.
			s.State = "heartbeat_backlog"
			return
		}
		if info.Length != 0 || info.LastGeneratedID != "0-0" {
			fail("redis_history_without_cursor")
		}
		return
	}
	if s.RedisTail != s.Cursor {
		fail("redis_tail_differs")
	}
	response, err := conn.Do(ctx, "XRANGE", s.Stream, s.Cursor, s.Cursor, "COUNT", 1).Result()
	if err != nil {
		fail("redis_anchor_unavailable")
		return
	}
	body, err := decodeLedgerAnchor(response, s.Cursor)
	if err != nil {
		fail("redis_anchor_missing_or_invalid")
		return
	}
	s.RedisDigest = profileDigest(string(body))
	if s.RedisDigest != s.ArchiveDigest {
		fail("anchor_body_mismatch")
	}
}
