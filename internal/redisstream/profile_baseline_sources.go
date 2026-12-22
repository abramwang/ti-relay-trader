package redisstream

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
)

// This comparison describes a bounded observation, not a transaction spanning
// PG, Redis and the counter. A clean comparison never authorizes execution.
type TestBaselineSources struct {
	Obligations          ledger.TestObligations                  `json:"ledger"`
	Commands             *ledger.CurrentBaselineCommandInventory `json:"commands"`
	TradeArchiveDay      ledger.TestTradeArchiveDay              `json:"trade_archive_day"`
	RevisionBefore       ledger.CurrentBaselineRevisionEvidence  `json:"revision_before"`
	RevisionAfter        ledger.CurrentBaselineRevisionEvidence  `json:"revision_after"`
	Sample               *TestBaselineSample                     `json:"sample,omitempty"`
	History              []ProfileHistory                        `json:"history"`
	Unobserved           []string                                `json:"unobserved_outputs"`
	HeartbeatID          string                                  `json:"heartbeat_entry_id,omitempty"`
	CounterSessionID     string                                  `json:"counter_session_id,omitempty"`
	ConnectionGeneration int64                                   `json:"connection_generation,omitempty"`
	HeartbeatRechecked   bool                                    `json:"heartbeat_rechecked,omitempty"`
	TradeDate            string                                  `json:"trade_date,omitempty"`
	SourceSHA256         string                                  `json:"source_sha256"`
	Problems             []string                                `json:"problems"`
	ContinuityVerified   bool                                    `json:"continuity_verified"`
	AllWritersVerified   bool                                    `json:"all_writers_verified"`
}

func ReviewTestBaselineSources(ctx context.Context, cfg config.Config, account string, verify func(context.Context, string) error) (TestBaselineSources, error) {
	return ReviewTestBaselineSample(ctx, cfg, account, TestBaselineSampleIDs{}, verify)
}

func ReviewTestBaselineSample(ctx context.Context, cfg config.Config, account string, ids TestBaselineSampleIDs, verify func(context.Context, string) error) (TestBaselineSources, error) {
	result := TestBaselineSources{Problems: []string{}, Unobserved: []string{}}
	a, ok := cfg.ProfileJobAccount(account, false)
	if !ok || !cfg.TestReceiveOnly() || verify == nil || !ids.Valid() {
		return result, ledger.ErrLedgerCaptureBinding
	}
	q, opt, binding, closeReview, err := openTestReceiptReview(ctx, cfg, account)
	if err != nil {
		return result, err
	}
	defer closeReview()
	opt.Protocol, opt.MaxRetries, opt.ContextTimeoutEnabled = 2, -1, true
	client := redis.NewClient(opt)
	defer client.Close()
	conn := client.Conn()
	defer conn.Close()
	source := profileBinding(cfg, opt.DB, "")
	proof, err := readProfileProof(ctx, conn, cfg, source)
	if err != nil || verify(ctx, proof) != nil {
		return result, ledger.ErrLedgerCaptureBinding
	}
	result.SourceSHA256 = proof
	result.RevisionBefore, err = q.BaselineRevision(ctx)
	if err != nil {
		return TestBaselineSources{}, err
	}
	result.Obligations, err = q.ReviewObligations(ctx, binding)
	if err != nil {
		return result, err
	}
	o := result.Obligations
	result.TradeArchiveDay.Date = timeutil.InBusinessLocation(o.AsOf).Format(time.DateOnly)
	result.Commands, err = q.CommandInventory(ctx, &result.TradeArchiveDay)
	if err != nil || result.Commands == nil {
		return result, ledger.ErrCurrentBaselineTracking
	}
	result.Problems = append(result.Problems, result.Commands.Reasons()...)
	if o.PublisherBound || o.PublisherBusy {
		result.Problems = append(result.Problems, "publisher_bound_or_busy")
	}
	if o.Unpublished > 0 || o.UnresolvedCommands || o.NonterminalOrders > 0 || o.UnresolvedCancellations > 0 {
		result.Problems = append(result.Problems, "ledger_obligations_open")
	}
	var boundaries []ProfileHistory
	for _, role := range []string{SuffixCmdTrade, SuffixCmdQuery, SuffixReply, SuffixEvent, SuffixDLQ} {
		key := a.StreamPrefix + ":" + role
		command := role == SuffixCmdTrade || role == SuffixCmdQuery
		h := baselineHistoryBoundary(ctx, conn, cfg, key, command)
		boundaries = append(boundaries, h)
		h.compare(ctx, q.ProfileReview, conn, cfg, role, command)
		if h.Problem == "" && !command {
			b, e := q.Boundary(ctx, key)
			cp := b.Checkpoint
			switch {
			case e != nil || !b.WriterActive || b.Dedicated:
				h.Problem = "receiver_unverified"
			case role != SuffixReply && h.Rows == 0 && cp == nil && b.ArchiveID == "":
				result.Unobserved = append(result.Unobserved, role)
			case cp == nil || cp.Role != role || cp.LastStreamID != h.Tail || b.ArchiveID != h.Tail ||
				b.Role != role || b.Direction != "out" || b.AccountID != account || b.ParseFailed ||
				cp.Metadata["receive_only"] != true || cp.Metadata["profile_binding_sha256"] != binding || cp.Metadata["profile_body_sha256"] != profileDigest(b.Body):
				h.Problem = "checkpoint_unverified"
			case cp.LastError != "" || cp.Metadata["active_error"] != nil || cp.ErrorCount != 0:
				h.Problem = "checkpoint_has_errors"
			}
		}
		result.History = append(result.History, h)
	}
	if ids.Asset != "" {
		result.Sample, err = readBaselineSample(ctx, q, cfg, ids, o.AsOf)
		if err != nil {
			return TestBaselineSources{}, err
		}
	}
	// Heartbeats are moving, not a sixth static command/result history. Check
	// latest identity, freshness and receipt using the standard query rules.
	var hb TestQueryReport
	guard := querySessionGuard{snapshotDay: timeutil.Now().Format(time.DateOnly)}
	var observed queryBoundary
	problem := hb.verifyIntake(ctx, cfg, q, conn, binding, guard, &observed)
	// A new intent can invalidate this read even without an XADD. Reuse the
	// fresh view for heartbeat catch-up, never for replacing the observations.
	fresh, _, nextBinding, closeFresh, err := openTestReceiptReview(ctx, cfg, account)
	if err != nil {
		return TestBaselineSources{}, err
	}
	defer closeFresh()
	if nextBinding != binding || !q.SameLedger(fresh.ProfileReview) {
		return TestBaselineSources{}, ledger.ErrLedgerCaptureBinding
	}
	result.RevisionAfter, err = fresh.BaselineRevision(ctx)
	if err != nil {
		return TestBaselineSources{}, err
	}
	if result.RevisionBefore != result.RevisionAfter {
		result.Problems = append(result.Problems, "ledger_revision_changed_during_review")
	}
	if problem == "hb_not_caught_up" {
		result.HeartbeatRechecked = true
		hb, problem = recheckBaselineHeartbeat(ctx, cfg, q, fresh, conn, binding, guard, observed)
	}
	if problem != "" {
		result.Problems = append(result.Problems, problem)
	} else {
		result.HeartbeatID, result.TradeDate = hb.HeartbeatID, hb.counterDay
		result.CounterSessionID = hb.session
		view := q
		if result.HeartbeatRechecked {
			view = fresh
		}
		b, err := view.Boundary(ctx, a.StreamPrefix+":"+SuffixHB)
		identity, _, valid := sampleIdentity([]byte(b.Body))
		if err != nil || b.ArchiveID != hb.HeartbeatID || !valid || identity.Session != hb.session || identity.Day != hb.counterDay || identity.Generation != hb.generation {
			result.Problems = append(result.Problems, "heartbeat_context_unverified")
		} else {
			result.ConnectionGeneration = identity.Generation
		}
	}
	for n, b := range boundaries {
		h := &result.History[n]
		// Even a checkpoint with historical errors can have an intact raw
		// history. Recheck the boundary before reporting a byte match.
		if h.Digest != "" && baselineHistoryBoundary(ctx, conn, cfg, b.Stream, b.GroupDigest != "") != b {
			if h.Problem != "" {
				result.Problems = append(result.Problems, h.Stream+":"+h.Problem)
			}
			h.Problem = "history_changed_during_review"
		}
		if h.EarlierArchived > 0 {
			if h.Problem != "" {
				result.Problems = append(result.Problems, h.Stream+":earlier_archive_not_in_redis")
			} else {
				h.Problem = "earlier_archive_not_in_redis"
			}
		}
		if h.Problem != "" {
			result.Problems = append(result.Problems, h.Stream+":"+h.Problem)
		}
	}
	if result.Sample != nil {
		result.checkSample()
	}
	current, err := readProfileProof(ctx, conn, cfg, source)
	if err != nil || current != proof || verify(ctx, current) != nil {
		return TestBaselineSources{}, ledger.ErrLedgerCaptureBinding
	}
	return result, nil
}

// The history scan can outlast a heartbeat interval. Only recheck the exact
// Redis head observed by verifyIntake, never the orders or command inventory.
func recheckBaselineHeartbeat(ctx context.Context, cfg config.Config, q, fresh *ledger.TestReceiptQuery, conn *redis.Conn, binding string, guard querySessionGuard, observed queryBoundary) (TestQueryReport, string) {
	a := cfg.Accounts[0]
	b, err := q.Boundary(ctx, a.StreamPrefix+":"+SuffixHB)
	if err != nil || b.ArchiveID == "" {
		return TestQueryReport{}, "hb_checkpoint_unverified"
	}
	// The original checkpoint and its Redis bytes were anchored before
	// hb_not_caught_up. Never borrow a replacement session's readiness.
	rows := []redis.XMessage{{ID: b.ArchiveID, Values: map[string]any{"body": b.Body}}}
	old, _, err := profileHeartbeat(cfg, a, rows, time.Now())
	if err != nil || old.CounterSessionID == "" || old.ManagedAccountID != a.AccountID || old.tradeDate != guard.snapshotDay {
		return TestQueryReport{}, "hb_checkpoint_unverified"
	}
	guard.session = old.CounterSessionID
	var hb TestQueryReport
	var current queryBoundary
	if problem := hb.verifyIntake(ctx, cfg, fresh, conn, binding, guard, &current); problem != "" {
		return TestQueryReport{}, problem
	}
	if old.loginGeneration != hb.generation {
		return TestQueryReport{}, "heartbeat_generation_changed"
	}
	if current != observed || timeutil.Now().Format(time.DateOnly) != guard.snapshotDay {
		return TestQueryReport{}, "query_boundary_changed"
	}
	return hb, ""
}

func baselineHistoryBoundary(ctx context.Context, conn *redis.Conn, cfg config.Config, key string, command bool) ProfileHistory {
	h := receiptBoundary(ctx, conn, cfg, key, command, false)
	if h.Problem != "" || h.Tail == "" {
		return h
	}
	if ttl, err := conn.PTTL(ctx, key).Result(); err != nil || ttl != -1 {
		h.Problem = "stream_ttl_unverified"
	} else if command {
		if groups, err := conn.XInfoGroups(ctx, key).Result(); err != nil || len(groups) != 1 {
			h.Problem = "command_groups_unverified"
		}
	}
	return h
}
