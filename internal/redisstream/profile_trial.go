package redisstream

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

// TestTrialBoundary proves receipt continuity only. It has no publishing
// methods. An independent, explicitly trading-enabled TEST sender is required.
type TestTrialBoundary struct {
	Session     string
	HeartbeatID string
	tradeTail   string
	tradeRows   int64
	proof       string
	group       string
	queries     string
	reply       string
	event       string
	cfg         config.Config
	verify      func(context.Context, string) error
}

// CheckTestTrialBoundary runs against the same account and receipts as the
// four-query comparison. A newer activity query or event invalidates it.
func CheckTestTrialBoundary(ctx context.Context, db *sql.DB, cfg config.Config, account string, preview TestOrderPreview, report ledger.TestObligations, verify func(context.Context, string) error) (*TestTrialBoundary, error) {
	a, ok := testReceiptAccount(cfg, account)
	if !ok || len(cfg.Accounts) != 1 || verify == nil || len(preview.Sources) != 4 || report.ReplyCursor != preview.Sources[3].ReplyID ||
		report.Unpublished != 0 || report.UnresolvedCommands || report.EventErrors != 0 ||
		(report.ReplyErrors != 0 && !report.KnownBatchRejection) || preview.DayOpenOrders != 0 || preview.DayPendingCancels != 0 {
		return nil, errors.New("trial requires complete, isolated account evidence")
	}
	for _, group := range report.Orders {
		if !group.PriorResolution && !group.RejectedBatchMember {
			return nil, errors.New("historical order lacks review evidence")
		}
	}
	for _, group := range report.Cancellations {
		if !(group.TargetMatch == "matched" && group.TargetTerminal != nil && *group.TargetTerminal) &&
			!(group.TargetMatch == "missing" && group.Status == "rejected" && group.OrderNotFound) {
			return nil, errors.New("historical cancellation requires target review")
		}
	}
	opts, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil {
		return nil, ledger.ErrLedgerCaptureBinding
	}
	opts.MaxRetries, opts.Protocol, opts.ContextTimeoutEnabled = -1, 2, true
	client := redis.NewClient(opts)
	defer client.Close()
	conn := client.Conn()
	defer conn.Close()
	proof, err := readProfileProof(ctx, conn, cfg, profileBinding(cfg, opts.DB, ""))
	if err != nil || verify(ctx, proof) != nil {
		return nil, errors.New("trial receiver not verified")
	}
	s := NewStreams(a.StreamPrefix)
	binding := profileBinding(cfg, opts.DB, a.StreamPrefix)
	q, err := ledger.BeginTestReceiptQuery(ctx, db, cfg.Database.ExpectedName, a.StreamPrefix, account, binding, false)
	if err != nil {
		return nil, ledger.ErrLedgerCaptureBinding
	}
	defer q.Close()
	if bound, held, err := q.Publisher(ctx, account); err != nil || held || bound.StreamKey != "" {
		return nil, errors.New("trial publisher not isolated")
	}
	b := &TestTrialBoundary{cfg: cfg, verify: verify, proof: proof, reply: report.ReplyCursor, event: report.EventCursor}
	for _, role := range []string{SuffixCmdQuery, SuffixCmdTrade} {
		h := receiptBoundary(ctx, conn, cfg, a.StreamPrefix+":"+role, true, false)
		h.compare(ctx, q.ProfileReview, conn, cfg, role, true)
		if h.Problem != "" {
			return nil, errors.New("trial " + role + " history: " + h.Problem)
		}
		if role == SuffixCmdTrade {
			b.tradeTail, b.tradeRows, b.group = h.Tail, h.Rows, h.GroupDigest
		} else {
			b.queries = h.Tail
			last, err := conn.XRevRangeN(ctx, s.CmdQuery, "+", "-", 1).Result()
			var raw struct {
				ID string `json:"message_id"`
			}
			if err != nil || len(last) != 1 || last[0].ID != h.Tail {
				return nil, ledger.ErrLedgerCaptureBinding
			}
			body, _ := bodyString(last[0].Values["body"])
			if json.Unmarshal([]byte(body), &raw) != nil || raw.ID != preview.Sources[3].MessageID {
				return nil, errors.New("activity pair superseded")
			}
		}
	}
	for role, tail := range map[string]string{SuffixReply: b.reply, SuffixEvent: b.event} {
		bound, err := q.Boundary(ctx, a.StreamPrefix+":"+role)
		if err != nil || !bound.WriterActive || bound.Dedicated || bound.ArchiveID != tail {
			return nil, ledger.ErrLedgerCaptureBinding
		}
		if tail == "" && role == SuffixEvent && bound.Checkpoint == nil {
			continue
		}
		cp := bound.Checkpoint
		if cp == nil || cp.LastStreamID != tail || cp.Metadata["profile_binding_sha256"] != binding ||
			cp.Metadata["profile_body_sha256"] != profileDigest(bound.Body) {
			return nil, ledger.ErrLedgerCaptureBinding
		}
		anchor := ledgerStreamCursor{name: a.StreamPrefix + ":" + role, lastID: tail, anchor: profileDigest(bound.Body)}
		if checkProfileAnchors(ctx, conn, []ledgerStreamCursor{anchor}) != nil {
			return nil, ledger.ErrLedgerCaptureBinding
		}
	}
	var query TestQueryReport
	if problem := query.verifyIntake(ctx, cfg, q, conn, binding, querySessionGuard{}, &queryBoundary{}); problem != "" {
		return nil, errors.New("trial intake: " + problem)
	}
	b.Session, b.HeartbeatID = query.session, query.HeartbeatID
	if err := b.Check(ctx, conn, ""); err != nil {
		return nil, err
	}
	return b, nil
}

// Check the actual Redis connection again before a single publication.
// Cancellation permits the new submit's own reply/event and does not require
// the ability to open another order.
func (b *TestTrialBoundary) Check(ctx context.Context, conn *redis.Conn, submittedID string) error {
	if b == nil || conn == nil || b.verify == nil || len(b.cfg.Accounts) != 1 {
		return ledger.ErrLedgerCaptureBinding
	}
	cfg := b.cfg
	a := cfg.Accounts[0]
	s := NewStreams(a.StreamPrefix)
	opt, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil {
		return ledger.ErrLedgerCaptureBinding
	}
	proof, err := readProfileProof(ctx, conn, cfg, profileBinding(cfg, opt.DB, ""))
	if err != nil || proof != b.proof || b.verify(ctx, proof) != nil {
		return ledger.ErrLedgerCaptureBinding
	}
	cancel := submittedID != ""
	tail, rows := b.tradeTail, b.tradeRows
	if cancel {
		tail, rows = submittedID, rows+1
	}
	h := historyBoundary(ctx, conn, s.CmdTrade, true)
	groups, gerr := conn.XInfoGroups(ctx, s.CmdTrade).Result()
	ttl, ttlErr := conn.PTTL(ctx, s.CmdTrade).Result()
	if h.Rows != rows || h.Tail != tail || gerr != nil || len(groups) != 1 || ttlErr != nil || ttl != -1 {
		return errors.New("trade stream changed or not drained")
	}
	if cancel && h.Problem == "command_group_not_drained" {
		return ErrTrialAwaitingAck
	}
	if h.Problem != "" || h.GroupDigest != b.group {
		return errors.New("trade stream changed or not drained")
	}
	if !cancel {
		for key, id := range map[string]string{s.CmdQuery: b.queries, s.Reply: b.reply, s.Event: b.event} {
			latest, err := conn.XRevRangeN(ctx, key, "+", "-", 1).Result()
			if err != nil || (id == "" && len(latest) != 0) || (id != "" && (len(latest) != 1 || latest[0].ID != id)) {
				return errors.New("trial receipt boundary changed")
			}
		}
	}
	latest, err := conn.XRevRangeN(ctx, s.HB, "+", "-", 1).Result()
	if err != nil || len(latest) != 1 {
		return ledger.ErrLedgerCaptureBinding
	}
	now := time.Now()
	hb, at, err := profileHeartbeat(cfg, a, latest, now)
	cmp, cmpErr := ledger.CompareCurrentBaselineStreamIDs(latest[0].ID, b.HeartbeatID)
	if err != nil || cmpErr != nil || cmp < 0 || now.Sub(at) > time.Duration(cfg.Operations.HeartbeatStaleSeconds)*time.Second ||
		hb.CounterSessionID != b.Session || strings.TrimSpace(b.Session) == "" || hb.State != "UP" || hb.StateText != "running" ||
		!boolIsTrue(hb.RedisReady) || !boolIsTrue(hb.BrokerReady) || !boolIsTrue(hb.OrderSnapshotReady) ||
		!boolIsTrue(hb.AcceptingCancelCommands) || (!cancel && (!boolIsTrue(hb.AcceptingTradeCommands) || hb.PendingQueryCount != 0 || hb.PendingTradeCount != 0)) ||
		hb.ManagedAccountID != a.AccountID || hb.CredentialStatus != "loaded" || hb.CredentialVersion < 1 ||
		hb.CredentialKeyID == "" || hb.CredentialSource != "relay_redis_encrypted" {
		return errors.New("trial requires fresh OC readiness and same session")
	}
	return nil
}

var ErrTrialAwaitingAck = errors.New("trial submission not yet acknowledged")

// TrialPublisher accepts registered bytes only. Never recreate a missing
// stream, or retry a WATCH conflict / lost EXEC response.
type TrialPublisher struct {
	pub     *RedisCommandPublisher
	streams Streams
}

func OpenTestTrialPublisher(cfg config.Config, guard ConnectionGuard) (*TrialPublisher, error) {
	if cfg.Service.Environment != config.EnvironmentTest || cfg.Redis.Env != "test" || !cfg.ValidSecuritiesRegistrationScope() ||
		!cfg.Service.SecuritiesCommandRegistration || len(cfg.Accounts) != 1 {
		return nil, ledger.ErrLedgerCaptureBinding
	}
	a := cfg.Accounts[0]
	if !a.Enabled || !a.TradingEnabled || a.BrokerID != "huaxin" || a.AccountID == "" ||
		a.GatewayID != a.AccountID || a.StreamPrefix != "relay:test:v1:huaxin:"+a.AccountID {
		return nil, ledger.ErrLedgerCaptureBinding
	}
	pub, err := OpenProfileCommandPublisher(cfg.Redis, guard)
	if err != nil {
		return nil, err
	}
	return &TrialPublisher{pub: pub, streams: NewStreams(a.StreamPrefix)}, nil
}

func (p *TrialPublisher) Close() error                    { return p.pub.Close() }
func (p *TrialPublisher) Ready(ctx context.Context) error { return p.pub.Ping(ctx) }

func (p *TrialPublisher) PublishCommand(context.Context, string, CommandEnvelope) (CommandPublishResult, error) {
	return CommandPublishResult{}, errors.New("trial requires command registration")
}

func (p *TrialPublisher) PublishCommandBodyOnce(ctx context.Context, stream string, body []byte) (CommandPublishResult, error) {
	s := p.streams
	if stream != s.CmdTrade {
		return CommandPublishResult{}, ledger.ErrLedgerCaptureBinding
	}
	conn := p.pub.onceClient.Conn()
	defer conn.Close()
	if err := conn.Do(ctx, "WATCH", ProfileSourceKey, s.CmdTrade, s.CmdQuery, s.HB, s.Reply, s.Event).Err(); err != nil {
		return CommandPublishResult{}, err
	}
	defer conn.Do(ctx, "UNWATCH")
	if err := p.pub.guard(ctx, conn); err != nil {
		return CommandPublishResult{}, err
	}
	var added *redis.StringCmd
	_, err := conn.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		added = pipe.XAdd(ctx, &redis.XAddArgs{Stream: stream, NoMkStream: true, Values: map[string]any{"body": string(body)}})
		return nil
	})
	if err != nil {
		return CommandPublishResult{}, err
	}
	id, err := added.Result()
	if err != nil || id == "" {
		return CommandPublishResult{}, ledger.ErrSecuritiesCommandUncertain
	}
	return CommandPublishResult{StreamKey: stream, StreamID: id, BodyBytes: len(body)}, nil
}
