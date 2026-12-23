package redisstream

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
)

// This comparison describes a bounded observation, not a transaction spanning
// PG, Redis and the counter. A clean comparison never authorizes execution.
type TestBaselineSources struct {
	ReusedHistory         bool                                    `json:"-"`
	Obligations           ledger.TestObligations                  `json:"ledger"`
	Commands              *ledger.CurrentBaselineCommandInventory `json:"commands"`
	TradeArchiveDay       ledger.TestTradeArchiveDay              `json:"trade_archive_day"`
	RevisionBefore        ledger.CurrentBaselineRevisionEvidence  `json:"revision_before"`
	RevisionAfter         ledger.CurrentBaselineRevisionEvidence  `json:"revision_after"`
	Sample                *TestBaselineSample                     `json:"sample,omitempty"`
	History               []ProfileHistory                        `json:"history"`
	Unobserved            []string                                `json:"unobserved_outputs"`
	HeartbeatID           string                                  `json:"heartbeat_entry_id,omitempty"`
	CounterSessionID      string                                  `json:"counter_session_id,omitempty"`
	ConnectionGeneration  int64                                   `json:"connection_generation,omitempty"`
	HeartbeatRechecked    bool                                    `json:"heartbeat_rechecked,omitempty"`
	HeartbeatRechecks     int                                     `json:"heartbeat_recheck_attempts,omitempty"`
	TradeDate             string                                  `json:"trade_date,omitempty"`
	SourceSHA256          string                                  `json:"source_sha256"`
	Problems              []string                                `json:"problems"`
	ContinuityVerified    bool                                    `json:"continuity_verified"`
	AllWritersVerified    bool                                    `json:"all_writers_verified"`
	DayFacts              *ledger.TestDayFacts                    `json:"-"`
	ActiveCheckpointError bool                                    `json:"-"`
	SupersededAssetError  string                                  `json:"superseded_asset_error_entry,omitempty"`
}

func ReviewTestBaselineSources(ctx context.Context, cfg config.Config, account string, verify func(context.Context, string) error) (TestBaselineSources, error) {
	return ReviewTestBaselineSample(ctx, cfg, account, TestBaselineSampleIDs{}, verify)
}

func ReviewTestBaselineSample(ctx context.Context, cfg config.Config, account string, ids TestBaselineSampleIDs, verify func(context.Context, string) error) (TestBaselineSources, error) {
	return reviewBaselineSources(ctx, cfg, account, ids, false, verify, nil)
}

func ReviewLatestSimulationDay(ctx context.Context, cfg config.Config, account string, verify func(context.Context, string) error) (TestBaselineSources, error) {
	return reviewBaselineSources(ctx, cfg, account, TestBaselineSampleIDs{}, true, verify, nil)
}

func reviewBaselineSources(ctx context.Context, cfg config.Config, account string, ids TestBaselineSampleIDs, latest bool, verify func(context.Context, string) error, cache *baselineHistoryProof) (TestBaselineSources, error) {
	var prior baselineHistoryProof
	if cache != nil {
		prior, *cache = *cache, baselineHistoryProof{}
	}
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
	if latest {
		keys, err := q.LatestDayCommands(ctx)
		if err != nil {
			return result, err
		}
		ids = TestBaselineSampleIDs{Positions: keys["positions"], Asset: keys["asset"], Fills: keys["fills"], Orders: keys["orders"]}
		if !ids.Valid() {
			return result, ledger.ErrCurrentBaselineInput
		}
	}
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
	next := baselineHistoryProof{source: proof, ids: ids, streams: make(map[string]streamHistoryProof, 5), samples: make(sampleSummaries)}
	if cache != nil {
		if prior.source != proof || prior.ids != ids {
			prior = baselineHistoryProof{}
		}
		result.Obligations, next.archive, err = q.ReviewBaselineObligations(ctx, binding, prior.archive)
		result.ReusedHistory = next.archive != (ledger.TestArchiveProof{}) && prior.archive == next.archive
		if result.ReusedHistory {
			next.samples = prior.samples
		}
	} else {
		result.Obligations, err = q.ReviewObligations(ctx, binding)
	}
	if err != nil {
		return result, err
	}
	o := result.Obligations
	result.TradeArchiveDay.Date = timeutil.InBusinessLocation(o.AsOf).Format(time.DateOnly)
	// Only the digest pass uses Redis while the owner reads the PG snapshot.
	// Join before touching the connection again, even on SQL failure.
	var verified chan bool
	if result.ReusedHistory {
		verified = make(chan bool, 1)
		go func() { verified <- prior.recheck(ctx, conn, cfg) }()
	}
	err = result.readDayArchive(ctx, q, cfg, ids, next.samples)
	if verified != nil && !<-verified {
		return TestBaselineSources{}, ledger.ErrLedgerCaptureConflict
	}
	if err != nil {
		return TestBaselineSources{}, err
	}
	result.Problems = append(result.Problems, result.Commands.Reasons()...)
	if o.PublisherBound || o.PublisherBusy {
		result.Problems = append(result.Problems, "publisher_bound_or_busy")
	}
	if o.Unpublished > 0 || o.UnresolvedCommands || o.NonterminalOrders > 0 || o.UnresolvedCancellations > 0 {
		result.Problems = append(result.Problems, "ledger_obligations_open")
	}
	var boundaries []ProfileHistory
	var assetErrorID string
	for _, role := range []string{SuffixCmdTrade, SuffixCmdQuery, SuffixReply, SuffixEvent, SuffixDLQ} {
		key := a.StreamPrefix + ":" + role
		command := role == SuffixCmdTrade || role == SuffixCmdQuery
		var h ProfileHistory
		if result.ReusedHistory {
			p := prior.streams[key]
			h = p.boundary
			boundaries = append(boundaries, h)
			h.Digest, h.EarlierArchived = p.digest, p.earlier
			next.streams[key] = p
		} else {
			h = baselineHistoryBoundary(ctx, conn, cfg, key, command)
			boundaries = append(boundaries, h)
			boundary := h
			retained := h.compare(ctx, q.ProfileReview, conn, cfg, role, command)
			if retained != "" {
				next.streams[key] = streamHistoryProof{boundary, h.Digest, retained, h.EarlierArchived}
			}
		}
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
				if cp.LastError != "" || cp.Metadata["active_error"] != nil {
					result.ActiveCheckpointError = true
					active, _ := cp.Metadata["active_error"].(map[string]any)
					id, _ := active["stream_id"].(string)
					if role == SuffixReply && id != "" && cp.Metadata["last_error_stream_id"] == id &&
						active["code"] == "CHECKPOINT_ERROR" && cp.LastError == id+": "+queryIdentityConflict {
						assetErrorID = id
					} else {
						assetErrorID = ""
					}
				}
				h.Problem = "checkpoint_has_errors"
			}
		}
		result.History = append(result.History, h)
	}
	if err := result.reviewBaselineIntake(ctx, cfg, q, conn, binding); err != nil {
		return TestBaselineSources{}, err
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
		if result.DayFacts != nil && assetErrorID != "" &&
			result.supersedesAssetError(ctx, cfg, q, assetErrorID, next.samples) {
			result.SupersededAssetError = assetErrorID
			result.ActiveCheckpointError = false
		}
	}
	current, err := readProfileProof(ctx, conn, cfg, source)
	if err != nil || current != proof || verify(ctx, current) != nil {
		return TestBaselineSources{}, ledger.ErrLedgerCaptureBinding
	}
	if cache != nil && len(next.streams) == 5 && result.RevisionBefore == result.RevisionAfter &&
		result.ConnectionGeneration > 0 && result.DayFacts != nil && result.Sample.Window != nil &&
		!result.ActiveCheckpointError && !o.PublisherBound && !o.PublisherBusy && o.Unpublished == 0 {
		complete := true
		for _, x := range result.Sample.Queries {
			if x.Problem != "" {
				complete = false
			}
		}
		if complete {
			*cache = next
		}
	}
	return result, nil
}

func (r *TestBaselineSources) readDayArchive(ctx context.Context, q *ledger.TestReceiptQuery, cfg config.Config, ids TestBaselineSampleIDs, summaries sampleSummaries) error {
	var err error
	r.Commands, err = q.CommandInventory(ctx, &r.TradeArchiveDay)
	if err != nil || r.Commands == nil {
		return ledger.ErrCurrentBaselineTracking
	}
	if ids.Asset == "" {
		return nil
	}
	r.Sample, err = readBaselineSample(ctx, q, cfg, ids, r.Obligations.AsOf, summaries)
	if err != nil {
		return err
	}
	if ids.Orders != "" && !cfg.Accounts[0].CounterTradeDate && r.Sample.Window != nil {
		facts, err := q.DayFacts(ctx, r.Obligations.AsOf)
		if err != nil {
			return err
		}
		r.DayFacts = &facts
	}
	return nil
}

// Only a prior single-page cash query may be superseded. Re-validate the
// original command and reply with the corrected reader; leave PG untouched.
func (r TestBaselineSources) supersedesAssetError(ctx context.Context, cfg config.Config, q *ledger.TestReceiptQuery, id string, summaries sampleSummaries) bool {
	raw, err := q.Reply(ctx, id)
	var body struct {
		Origin string `json:"origin_message_id"`
	}
	if err != nil || json.Unmarshal(raw, &body) != nil || body.Origin == "" {
		return false
	}
	a, found, err := summaries.lookup(ctx, q, body.Origin)
	if err != nil || !found || a.Pages != 1 || a.Bytes > 64<<20 || !a.LastReceivedAt.Before(r.Sample.Window.FirstSentAt) {
		return false
	}
	old := TestSampleQuery{Resource: "asset", MessageID: body.Origin}
	// Check the archived page on its original business date, not against
	// today's login. A new day still requires its own verified query group.
	at := timeutil.InBusinessLocation(a.LastReceivedAt)
	end := time.Date(at.Year(), at.Month(), at.Day()+1, 0, 0, 0, -1, at.Location())
	if r.Obligations.AsOf.Before(end) {
		end = r.Obligations.AsOf
	}
	old.inspect(ctx, q, cfg, a, end)
	if old.Problem != "" || old.FirstID != id || old.LastID != id || old.PageIndices != "contiguous" {
		return false
	}
	for _, x := range r.Sample.Queries {
		if x.Resource == "asset" && x.Problem == "" && x.MessageID != body.Origin &&
			replacesAssetSource(old.source, x.source, at, r.TradeDate) {
			for _, h := range r.History {
				if strings.HasSuffix(h.Stream, ":reply") {
					cmp, e := ledger.CompareCurrentBaselineStreamIDs(h.RetainedFrom, id)
					return e == nil && cmp <= 0
				}
			}
		}
	}
	return false
}

func replacesAssetSource(old, current sampleContext, received time.Time, today string) bool {
	if old.Session == "" || old.Generation <= 0 || current.Session == "" || current.Generation <= 0 ||
		old.Day != timeutil.InBusinessLocation(received).Format(time.DateOnly) || current.Day != today {
		return false
	}
	return old == current || old.Day < current.Day
}

// Keep the history snapshot pinned. Only the revision and the exact observed
// heartbeat may be checked in a new read-only transaction.
func (r *TestBaselineSources) reviewBaselineIntake(ctx context.Context, cfg config.Config, q *ledger.TestReceiptQuery, conn *redis.Conn, binding string) error {
	var hb TestQueryReport
	var observed queryIntake
	guard := querySessionGuard{snapshotDay: timeutil.Now().Format(time.DateOnly)}
	problem := hb.verifyIntake(ctx, cfg, q, conn, binding, guard, &observed)
	archive := observed.archivedHeartbeat
	readFresh := func() error {
		// A new intent can invalidate the review even without an XADD.
		fresh, _, nextBinding, closeFresh, err := openTestReceiptReview(ctx, cfg, cfg.Accounts[0].AccountID)
		if err != nil {
			return err
		}
		defer closeFresh()
		if nextBinding != binding || !q.SameLedger(fresh.ProfileReview) {
			return ledger.ErrLedgerCaptureBinding
		}
		r.RevisionAfter, err = fresh.BaselineRevision(ctx)
		if err != nil {
			return err
		}
		if problem == "hb_not_caught_up" {
			r.HeartbeatRechecked = true
			r.HeartbeatRechecks++
			hb, archive, problem = recheckBaselineHeartbeat(ctx, cfg, fresh, conn, binding, guard, observed)
		}
		return nil
	}
	if err := readFresh(); err != nil {
		return err
	}
	// The receiver may still be committing this exact entry. Release the
	// fresh view before waiting once; never chase a moving Redis tail.
	if problem == "hb_not_caught_up" && r.RevisionBefore == r.RevisionAfter && waitRefresh(ctx) {
		if err := readFresh(); err != nil {
			return err
		}
	}
	if r.RevisionBefore != r.RevisionAfter {
		r.Problems = append(r.Problems, "ledger_revision_changed_during_review")
	}
	if problem != "" {
		r.Problems = append(r.Problems, problem)
		return nil
	}
	identity, _, valid := sampleIdentity([]byte(archive.Body))
	if archive.ArchiveID != hb.HeartbeatID || !valid || identity.Session != hb.session || identity.Day != hb.counterDay || identity.Generation != hb.generation {
		r.Problems = append(r.Problems, "heartbeat_context_unverified")
		return nil
	}
	r.HeartbeatID, r.TradeDate = hb.HeartbeatID, hb.counterDay
	r.CounterSessionID, r.ConnectionGeneration = hb.session, identity.Generation
	return nil
}

func recheckBaselineHeartbeat(ctx context.Context, cfg config.Config, fresh *ledger.TestReceiptQuery, conn *redis.Conn, binding string, guard querySessionGuard, observed queryIntake) (TestQueryReport, ledger.ProfileBoundary, string) {
	a := cfg.Accounts[0]
	b := observed.archivedHeartbeat
	// The original checkpoint and its Redis bytes were anchored before
	// hb_not_caught_up. Never borrow a replacement session's readiness.
	rows := []redis.XMessage{{ID: b.ArchiveID, Values: map[string]any{"body": b.Body}}}
	old, _, err := profileHeartbeat(cfg, a, rows, time.Now())
	if err != nil || b.ArchiveID == "" || old.CounterSessionID == "" || old.ManagedAccountID != a.AccountID || old.tradeDate != guard.snapshotDay {
		return TestQueryReport{}, ledger.ProfileBoundary{}, "hb_checkpoint_unverified"
	}
	guard.session = old.CounterSessionID
	var hb TestQueryReport
	var current queryIntake
	problem := hb.verifyIntake(ctx, cfg, fresh, conn, binding, guard, &current)
	if problem == "" && old.loginGeneration != hb.generation {
		problem = "heartbeat_generation_changed"
	}
	return hb, current.archivedHeartbeat, observed.recheckProblem(current.queryBoundary, guard.snapshotDay, problem)
}

func (target queryBoundary) recheckProblem(current queryBoundary, day, problem string) string {
	if (problem == "" || problem == "hb_not_caught_up") && (current != target || timeutil.Now().Format(time.DateOnly) != day) {
		return "query_boundary_changed"
	}
	return problem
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
