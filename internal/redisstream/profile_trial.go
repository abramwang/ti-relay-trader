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

// TestTrialBoundary describes the read-only preview, not an execution grant.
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
	if problem := query.verifyIntake(ctx, cfg, q, conn, binding, querySessionGuard{}, &queryIntake{}); problem != "" {
		return nil, errors.New("trial intake: " + problem)
	}
	b.Session, b.HeartbeatID = query.session, query.HeartbeatID
	if err := b.verifyUnchanged(ctx, conn); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *TestTrialBoundary) verifyUnchanged(ctx context.Context, conn *redis.Conn) error {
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
	h := historyBoundary(ctx, conn, s.CmdTrade, true)
	groups, gerr := conn.XInfoGroups(ctx, s.CmdTrade).Result()
	ttl, ttlErr := conn.PTTL(ctx, s.CmdTrade).Result()
	if h.Rows != b.tradeRows || h.Tail != b.tradeTail || gerr != nil || len(groups) != 1 || ttlErr != nil || ttl != -1 ||
		h.Problem != "" || h.GroupDigest != b.group {
		return errors.New("trade stream changed or not drained")
	}
	for key, id := range map[string]string{s.CmdQuery: b.queries, s.Reply: b.reply, s.Event: b.event} {
		latest, err := conn.XRevRangeN(ctx, key, "+", "-", 1).Result()
		if err != nil || (id == "" && len(latest) != 0) || (id != "" && (len(latest) != 1 || latest[0].ID != id)) {
			return errors.New("trial receipt boundary changed")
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
		!boolIsTrue(hb.AcceptingCancelCommands) || !boolIsTrue(hb.AcceptingTradeCommands) || hb.PendingQueryCount != 0 || hb.PendingTradeCount != 0 ||
		hb.ManagedAccountID != a.AccountID || hb.CredentialStatus != "loaded" || hb.CredentialVersion < 1 ||
		hb.CredentialKeyID == "" || hb.CredentialSource != "relay_redis_encrypted" {
		return errors.New("trial requires fresh OC readiness and same session")
	}
	return nil
}

// HuaxinTestOrderPublisher accepts registered bytes only. Never recreate a missing
// stream, or retry a WATCH conflict / lost EXEC response.
type HuaxinTestOrderPublisher struct {
	client  *redis.Client
	guard   ConnectionGuard
	owned   bool
	streams Streams
}

func OpenHuaxinTestOrderPublisher(cfg config.Config, guard ConnectionGuard) (*HuaxinTestOrderPublisher, error) {
	return BindHuaxinTestOrderPublisher(cfg, nil, guard)
}

// Borrow only a matching, retry-disabled account pool. The per-command
// guard still verifies the live Redis source before and inside WATCH.
func BindHuaxinTestOrderPublisher(cfg config.Config, client *redis.Client, guard ConnectionGuard) (*HuaxinTestOrderPublisher, error) {
	if guard == nil || cfg.Service.Environment != config.EnvironmentTest || cfg.Redis.Env != "test" || !cfg.ValidSecuritiesRegistrationScope() ||
		!cfg.Service.SecuritiesCommandRegistration || len(cfg.Accounts) != 1 {
		return nil, ledger.ErrLedgerCaptureBinding
	}
	a := cfg.Accounts[0]
	if !a.Enabled || !a.TradingEnabled || a.BrokerID != "huaxin" || a.AccountID == "" ||
		a.GatewayID != a.AccountID || a.StreamPrefix != "relay:test:v1:huaxin:"+a.AccountID {
		return nil, ledger.ErrLedgerCaptureBinding
	}
	opts, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil {
		return nil, err
	}
	owned := client == nil
	if owned {
		opts.MaxRetries = -1
		client = redis.NewClient(opts)
	} else if actual := client.Options(); actual.MaxRetries != 0 || actual.Network != opts.Network || actual.Addr != opts.Addr ||
		actual.DB != opts.DB || (actual.TLSConfig == nil) != (opts.TLSConfig == nil) || actual.Username != opts.Username || actual.Password != opts.Password {
		return nil, ledger.ErrLedgerCaptureBinding
	}
	return &HuaxinTestOrderPublisher{client: client, guard: guard, owned: owned, streams: NewStreams(a.StreamPrefix)}, nil
}

func (p *HuaxinTestOrderPublisher) Close() error {
	if !p.owned {
		return nil
	}
	return p.client.Close()
}

func (p *HuaxinTestOrderPublisher) Ready(ctx context.Context) error {
	// Warm the same no-retry pool used by WATCH, not a second connection.
	// The guard still runs again inside WATCH on the actual connection.
	conn := p.client.Conn()
	defer conn.Close()
	return p.guard(ctx, conn)
}

func (p *HuaxinTestOrderPublisher) PublishCommand(context.Context, string, CommandEnvelope) (CommandPublishResult, error) {
	return CommandPublishResult{}, errors.New("Huaxin TEST orders require command registration")
}

func (p *HuaxinTestOrderPublisher) PublishCommandBodyOnce(ctx context.Context, stream string, body []byte) (CommandPublishResult, error) {
	s := p.streams
	if stream != s.CmdTrade {
		return CommandPublishResult{}, ledger.ErrLedgerCaptureBinding
	}
	conn := p.client.Conn()
	defer conn.Close()
	if err := conn.Do(ctx, "WATCH", ProfileSourceKey, s.CmdTrade, s.CmdQuery, s.HB, s.Reply, s.Event).Err(); err != nil {
		return CommandPublishResult{}, err
	}
	// EXEC clears WATCH itself. An early exit must also release the watch
	// before the connection is returned, even on a cancelled HTTP request.
	executed := false
	defer func() {
		if executed {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		conn.Do(cleanup, "UNWATCH")
	}()
	if err := p.guard(ctx, conn); err != nil {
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
	executed = true
	id, err := added.Result()
	if err != nil || id == "" {
		return CommandPublishResult{}, ledger.ErrSecuritiesCommandUncertain
	}
	return CommandPublishResult{StreamKey: stream, StreamID: id, BodyBytes: len(body)}, nil
}
