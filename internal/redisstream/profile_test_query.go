package redisstream

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
)

// This one-shot tool does not expose a general CommandPublisher. The running
// TEST worker continues to own all receipt processing and projections.
type TestQueryReport struct {
	Account     string               `json:"account_id"`
	Profile     string               `json:"profile"`
	Action      string               `json:"action"`
	RequestID   string               `json:"request_id"`
	MessageID   string               `json:"message_id,omitempty"`
	State       string               `json:"state"`
	Problem     string               `json:"problem,omitempty"`
	CommandID   string               `json:"command_entry_id,omitempty"`
	ReplyID     string               `json:"last_reply_entry_id,omitempty"`
	HeartbeatID string               `json:"heartbeat_entry_id,omitempty"`
	Pages       int                  `json:"reply_pages"`
	Rows        *int                 `json:"completed_rows,omitempty"`
	Nonterminal *int                 `json:"nonterminal_order_rows,omitempty"`
	Transfers   *int                 `json:"component_transfer_rows,omitempty"`
	Published   bool                 `json:"published_this_call"`
	Receipt     *AccountQueryReceipt `json:"-"`
	session     string               // verified live intake, never reconstructed from an archived command
	counterDay  string
	generation  int64
	pageSource  sampleContext
	replays     int
	received    []time.Time
	openOrders  []testOrderKey
}

type AccountQueryReceipt struct {
	Command   CommandEnvelope
	Published CommandPublishResult
}

var testBatch = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,47}$")
var refreshID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)

func testQueryCommand(account, batch, kind string, at time.Time) CommandEnvelope {
	return querySessionGuard{}.command(account, batch, kind, at)
}

func (g querySessionGuard) command(account, batch, kind string, at time.Time) CommandEnvelope {
	request := g.requestID
	if request == "" {
		if kind == "fees" {
			return CommandEnvelope{}
		}
		request = "hx-" + batch + "-" + kind
	}
	cmd := NewAccountQuery(kind, account, "", request, g.tradeDate, at)
	if cmd.Action == "" {
		return CommandEnvelope{}
	}
	// Position cleanup uses the query's original dispatch timestamp, including
	// on an empty final page. Never derive that timestamp from caller input.
	cmd.MessageID = "msg-" + kind + "-query-" + strconv.FormatInt(at.UnixNano(), 10) + "-" + profileDigest(cmd.IdempotencyKey)[:16]
	return cmd
}

// RefreshSecuritiesAccount publishes one explicit query, never a snapshot or
// an implicit second command. Paired probes reserve the hx- request namespace.
func RefreshSecuritiesAccount(ctx context.Context, cfg config.Config, account, kind, request, date string, verify func(context.Context, string) error) TestQueryReport {
	r := TestQueryReport{Account: account, RequestID: request}
	if _, ok := cfg.ProfileJobAccount(account, false); !ok || !cfg.TestReceiveOnly() {
		return r.block("invalid_test_query_scope")
	}
	if !refreshID.MatchString(request) || strings.HasPrefix(request, "hx-") {
		return r.block("invalid_refresh_request_id")
	}
	if date != "" {
		if d, err := time.Parse("20060102", date); err != nil || d.Year() == 0 {
			return r.block("invalid_refresh_trade_date")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	guard := querySessionGuard{requestID: request, tradeDate: date, snapshotDay: timeutil.Now().Format(time.DateOnly)}
	return probeTestQuery(ctx, cfg, account, "", kind, true, verify, guard)
}

func (r *TestQueryReport) block(reason string) TestQueryReport {
	r.State, r.Problem = "blocked", reason
	return *r
}

// ProbeTestQuery defaults to inspecting an existing request or validating the
// next one. Only asset and positions have a standalone dispatch path.
func ProbeTestQuery(ctx context.Context, cfg config.Config, account, batch, kind string, execute bool, verify func(context.Context, string) error) TestQueryReport {
	if kind != "asset" && kind != "positions" {
		r := TestQueryReport{Account: account, Profile: cfg.AccountProfile()}
		return r.block("invalid_test_query_scope")
	}
	return probeTestQuery(ctx, cfg, account, batch, kind, execute, verify, querySessionGuard{})
}

func testReceiptAccount(cfg config.Config, account string) (config.AccountRouteConfig, bool) {
	a, ok := cfg.AccountRoute(account)
	return a, ok && cfg.TestReceiveOnly() && cfg.Service.Mode == config.ModeWorker && cfg.Service.Environment == config.EnvironmentTest &&
		cfg.Redis.Env == "test" && cfg.AccountProfile() != "" && !cfg.AutoRefreshEnabled() && len(cfg.Accounts) == 1 &&
		account == a.AccountID && a.Enabled && !a.TradingEnabled && a.BrokerID == "huaxin" && a.StreamPrefix == "relay:test:v1:huaxin:"+a.GatewayID
}

// ReviewTestObligations never opens a Redis connection or requires a running
// receiver. The configured DB number is part of the existing ledger binding.
func ReviewTestObligations(ctx context.Context, cfg config.Config, account string) (ledger.TestObligations, error) {
	return reviewTestObligations(ctx, cfg, account, nil)
}

func reviewTestObligations(ctx context.Context, cfg config.Config, account string, preview *TestOrderPreview) (ledger.TestObligations, error) {
	q, _, binding, closeReview, err := openTestReceiptReview(ctx, cfg, account)
	if err != nil {
		return ledger.TestObligations{}, err
	}
	defer closeReview()
	report, err := q.ReviewObligations(ctx, binding)
	if err == nil && preview != nil {
		err = preview.readArchive(ctx, cfg, q, report)
	}
	return report, err
}

func openTestReceiptReview(ctx context.Context, cfg config.Config, account string) (*ledger.TestReceiptQuery, *redis.Options, string, func(), error) {
	a, ok := testReceiptAccount(cfg, account)
	if !ok || cfg.Database.DSN == "" || !strings.HasSuffix(cfg.Database.ExpectedName, "_test") {
		return nil, nil, "", nil, ledger.ErrLedgerCaptureBinding
	}
	pg, err := pgx.ParseConfig(cfg.Database.DSN)
	opt, redisErr := redis.ParseURL(cfg.Redis.URL)
	if err != nil || pg.Database != cfg.Database.ExpectedName || redisErr != nil {
		return nil, nil, "", nil, ledger.ErrLedgerCaptureBinding
	}
	db := stdlib.OpenDB(*pg)
	binding := profileBinding(cfg, opt.DB, a.StreamPrefix)
	q, err := ledger.BeginTestReceiptQuery(ctx, db, pg.Database, a.StreamPrefix, account, binding, false)
	if err != nil {
		db.Close()
		return nil, nil, "", nil, err
	}
	return q, opt, binding, func() { q.Close(); db.Close() }, nil
}

type querySessionGuard struct {
	session         string
	ordersHeartbeat string
	snapshotDay     string
	requestID       string // nonempty only for an independent standard refresh
	tradeDate       string
}

type queryBoundary struct {
	source                    string
	commands                  ProfileHistory
	replyID                   string
	heartbeatID, heartbeatSHA string
}

// Keep the PG observation separate from the Redis target. An intake recheck
// may see the checkpoint catch up, but must never substitute a new target.
type queryIntake struct {
	queryBoundary
	archivedHeartbeat ledger.ProfileBoundary
}

func probeTestQuery(ctx context.Context, cfg config.Config, account, batch, kind string, execute bool, verify func(context.Context, string) error, guard querySessionGuard) TestQueryReport {
	var boundary queryBoundary
	r := probeTestQueryOnce(ctx, cfg, account, batch, kind, execute, verify, guard, &boundary)
	// A completed reply can arrive just after OC sampled one pending query.
	// Wait outside WATCH and the ledger transaction, only for an unsent
	// standard refresh. Pin the next pulse and redo all checks exactly once.
	if execute && guard.requestID != "" && r.State == "blocked" && r.Problem == "gateway_not_query_ready" &&
		boundary.source != "" && r.MessageID == "" && !r.Published && r.generation > 0 &&
		awaitIdleQueryPulse(ctx, cfg, r, &boundary) && waitRefresh(ctx) {
		return probeTestQueryOnce(ctx, cfg, account, batch, kind, execute, verify, guard, &boundary)
	}
	// A newer heartbeat can arrive between the PG snapshot and WATCH.
	// Reopen the snapshot once, only before ReserveArchive or EXEC. Never
	// retry a transaction conflict or an unconfirmed publication.
	if execute && (guard.session != "" || guard.requestID != "") && r.State == "blocked" && r.Problem == "hb_not_caught_up" &&
		boundary.source != "" && r.MessageID == "" && !r.Published && waitRefresh(ctx) {
		return probeTestQueryOnce(ctx, cfg, account, batch, kind, execute, verify, guard, &boundary)
	}
	return r
}

func awaitIdleQueryPulse(ctx context.Context, cfg config.Config, prior TestQueryReport, target *queryBoundary) bool {
	opt, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil {
		return false
	}
	opt.MaxRetries, opt.Protocol, opt.ContextTimeoutEnabled = -1, 2, true
	client := redis.NewClient(opt)
	defer client.Close()
	a := cfg.Accounts[0]
	key := NewStreams(a.StreamPrefix).HB
	rows, err := client.XRead(ctx, &redis.XReadArgs{
		Streams: []string{key, target.heartbeatID}, Count: 1, Block: 6 * time.Second,
	}).Result()
	if err != nil || len(rows) != 1 || rows[0].Stream != key || len(rows[0].Messages) != 1 {
		return false
	}
	next := rows[0].Messages[0]
	hb, _, err := profileHeartbeat(cfg, a, rows[0].Messages, time.Now())
	if err != nil || hb.PendingQueryCount != 0 || hb.CounterSessionID != prior.session ||
		hb.loginGeneration != prior.generation || hb.tradeDate != prior.counterDay {
		return false
	}
	body, _ := bodyString(next.Values["body"])
	target.heartbeatID, target.heartbeatSHA = next.ID, profileDigest(body)
	return true
}

func probeTestQueryOnce(ctx context.Context, cfg config.Config, account, batch, kind string, execute bool, verify func(context.Context, string) error, guard querySessionGuard, priorBoundary *queryBoundary) TestQueryReport {
	r := TestQueryReport{Account: account, Profile: cfg.AccountProfile()}
	a, ok := testReceiptAccount(cfg, account)
	independent := guard.requestID != ""
	if !ok || verify == nil || (!independent && !testBatch.MatchString(batch)) {
		return r.block("invalid_test_query_scope")
	}
	cmd := guard.command(account, batch, kind, time.Now())
	if cmd.Action == "" || (!independent && execute && kind == "fills" && guard.session == "") || (guard.ordersHeartbeat != "" && kind != "fills") {
		return r.block("invalid_test_query_scope")
	}
	r.Action, r.RequestID = cmd.Action, cmd.RequestID
	pg, err := pgx.ParseConfig(cfg.Database.DSN)
	opt, redisErr := redis.ParseURL(cfg.Redis.URL)
	if cfg.Database.DSN == "" || err != nil || pg.Database != cfg.Database.ExpectedName || !strings.HasSuffix(pg.Database, "_test") || redisErr != nil {
		return r.block("invalid_test_endpoints")
	}
	db := stdlib.OpenDB(*pg)
	defer db.Close()
	binding := profileBinding(cfg, opt.DB, a.StreamPrefix)
	begin := ledger.BeginTestReceiptQuery
	if cfg.AllowFirstAssetQuery() && kind == "asset" {
		begin = ledger.BeginTestAssetProbe
	}
	q, err := begin(ctx, db, pg.Database, a.StreamPrefix, account, binding, execute)
	if err != nil {
		return r.block("receipt_ledger_unverified")
	}
	defer q.Close()
	streams := NewStreams(a.StreamPrefix)
	var prior TestQueryReport
	var priorKind string
	if independent {
		if lookupReceipt(ctx, q, streams, account, batch, kind, guard, &r) {
			return r
		}
		if guard.tradeDate != "" && guard.tradeDate != strings.ReplaceAll(guard.snapshotDay, "-", "") {
			return r.block("invalid_refresh_trade_date")
		}
	} else {
		if inspectTestQuery(ctx, q, cfg, streams, batch, kind, &r, nil) {
			return r
		}
		priorKind = map[string]string{"positions": "asset", "fills": "orders"}[kind]
	}
	if priorKind != "" {
		if !inspectTestQuery(ctx, q, cfg, streams, batch, priorKind, &prior, nil) || prior.State != "completed" {
			return r.block("batch_" + priorKind + "_not_completed")
		}
	}
	if busy, err := q.CommandsBlockQuery(ctx); err != nil {
		return r.block("command_history_unverified")
	} else if busy {
		return r.block("command_result_unresolved")
	}
	if bound, held, err := q.Publisher(ctx, account); err != nil || held || bound.StreamKey != "" {
		return r.block("publisher_not_isolated")
	}
	if n, err := q.Unpublished(ctx, account); err != nil || n != 0 {
		return r.block("registered_publication_unresolved")
	}
	opt.MaxRetries, opt.Protocol = -1, 2
	opt.ContextTimeoutEnabled = true
	client := redis.NewClient(opt)
	defer client.Close()
	conn := client.Conn()
	defer conn.Close()
	proof, err := readProfileProof(ctx, conn, cfg, profileBinding(cfg, opt.DB, ""))
	if err != nil || verify(ctx, proof) != nil {
		return r.block("receiver_binding_unverified")
	}
	// Reconcile *all* retained queries before sending, including the window
	// between a successful XADD and loss of the local command archive write.
	history := receiptBoundary(ctx, conn, cfg, streams.CmdQuery, true, false)
	history.compare(ctx, q.ProfileReview, conn, cfg, SuffixCmdQuery, true)
	if history.Problem != "" {
		return r.block(history.Problem)
	}
	if n, err := conn.XInfoGroups(ctx, streams.CmdQuery).Result(); err != nil || len(n) != 1 {
		return r.block("ambiguous_query_group")
	}
	if priorKind != "" {
		stamp, _, _ := strings.Cut(prior.CommandID, "-")
		ms, err := strconv.ParseInt(stamp, 10, 64)
		age := time.Since(time.UnixMilli(ms))
		if err != nil || age < -time.Second || age > 5*time.Minute || history.Tail != prior.CommandID {
			return r.block("batch_" + priorKind + "_superseded_or_stale")
		}
	}
	if execute {
		// Conn is pinned for WATCH, verification and EXEC. Never retry a
		// transaction conflict or create a missing command stream.
		watched := []any{"WATCH", ProfileSourceKey, streams.CmdQuery, streams.Reply, streams.HB}
		if cfg.AllowFirstAssetQuery() && history.Rows == 0 {
			watched = append(watched, streams.CmdTrade)
		}
		if conn.Do(ctx, watched...).Err() != nil {
			return r.block("query_watch_failed")
		}
	}
	current, err := readProfileProof(ctx, conn, cfg, profileBinding(cfg, opt.DB, ""))
	if err != nil || current != proof || verify(ctx, current) != nil {
		return r.block("receiver_binding_changed")
	}
	before := receiptBoundary(ctx, conn, cfg, streams.CmdQuery, true, false)
	if before.Problem != "" || before.Tail != history.Tail || before.Rows != history.Rows || before.GroupDigest != history.GroupDigest ||
		conn.PTTL(ctx, streams.CmdQuery).Val() != -1 {
		return r.block("command_boundary_changed")
	}
	intake := queryIntake{queryBoundary: queryBoundary{source: proof, commands: history}}
	problem := r.verifyIntake(ctx, cfg, q, conn, binding, guard, &intake)
	if problem != "" {
		if priorBoundary.source == "" && (problem == "hb_not_caught_up" ||
			(problem == "gateway_not_query_ready" && r.generation > 0)) {
			*priorBoundary = intake.queryBoundary
		}
		return r.block(problem)
	}
	if priorBoundary.source != "" && *priorBoundary != intake.queryBoundary {
		return r.block("query_boundary_changed")
	}
	if p := prior.pageSource; p.Generation != 0 && (p.Generation != r.generation || p.Session != r.session || p.Day != r.counterDay) {
		return r.block("batch_query_login_changed")
	}
	if guard.ordersHeartbeat != "" && !sameOrdersSession(ctx, cfg, conn, streams.HB, prior.CommandID, guard.ordersHeartbeat, r) {
		return r.block("batch_orders_heartbeat_unverified")
	}
	if !execute {
		r.State = "ready"
		return r
	}
	now := timeutil.Now()
	if independent && now.Format(time.DateOnly) != guard.snapshotDay {
		return r.block("refresh_day_changed")
	}
	return r.publish(ctx, q, conn, streams, guard.command(account, batch, kind, now))
}

// An explicit fills-only continuation must name the last heartbeat before
// the orders XADD. Reject ambiguous same-millisecond IDs across streams.
func sameOrdersSession(ctx context.Context, cfg config.Config, conn *redis.Conn, key, command, original string, current TestQueryReport) bool {
	if cmp, err := ledger.CompareCurrentBaselineStreamIDs(original, command); err != nil || cmp >= 0 {
		return false
	}
	ms, _, _ := strings.Cut(command, "-")
	prev, err := conn.XRevRangeN(ctx, key, ms, "-", 1).Result()
	if err != nil || len(prev) != 1 || prev[0].ID != original || strings.HasPrefix(original, ms+"-") {
		return false
	}
	rows, err := conn.XRangeN(ctx, key, original, current.HeartbeatID, 512).Result()
	if err != nil || len(rows) == 0 || rows[0].ID != original || rows[len(rows)-1].ID != current.HeartbeatID {
		return false
	}
	now := time.Now()
	for _, row := range rows {
		h, _, err := profileHeartbeat(cfg, cfg.Accounts[0], []redis.XMessage{row}, now)
		if err != nil || h.CounterSessionID != current.session || h.loginGeneration != current.generation || h.State != "UP" || h.BrokerReady == nil || !*h.BrokerReady {
			return false
		}
	}
	return true
}

func (r *TestQueryReport) verifyIntake(ctx context.Context, cfg config.Config, q *ledger.TestReceiptQuery, conn *redis.Conn, binding string, guard querySessionGuard, boundary *queryIntake) string {
	a := cfg.Accounts[0]
	for _, role := range []string{SuffixReply, SuffixHB} {
		key := a.StreamPrefix + ":" + role
		b, err := q.Boundary(ctx, key)
		// A newly provisioned TEST account has no reply until the first
		// query. Never treat a missing checkpoint on a used route as new.
		if cfg.AllowFirstAssetQuery() && role == SuffixReply && err == nil && b.WriterActive && !b.Dedicated &&
			b.Checkpoint == nil && b.ArchiveID == "" && boundary.commands.Rows == 0 && boundary.commands.Tail == "0-0" {
			reply := historyBoundary(ctx, conn, key, false)
			trade := historyBoundary(ctx, conn, NewStreams(a.StreamPrefix).CmdTrade, true)
			if reply.Problem != "" || reply.Rows != 0 || trade.Problem != "" || trade.Rows != 0 {
				return "reply_checkpoint_unverified"
			}
			trade.compare(ctx, q.ProfileReview, conn, cfg, SuffixCmdTrade, true)
			if trade.Problem != "" {
				return "trade_history_unverified"
			}
			continue
		}
		if err != nil || !b.WriterActive || b.Dedicated || b.ParseFailed || b.Checkpoint == nil ||
			b.Role != role || b.Direction != "out" || b.AccountID != a.AccountID || b.ArchiveID == "" || b.ArchiveID != b.Checkpoint.LastStreamID ||
			b.Checkpoint.Metadata["profile_binding_sha256"] != binding || b.Checkpoint.Metadata["profile_body_sha256"] != profileDigest(b.Body) {
			return role + "_checkpoint_unverified"
		}
		rows, err := conn.XRevRangeN(ctx, key, "+", "-", 1).Result()
		if err != nil || len(rows) != 1 || len(rows[0].Values) != 1 {
			return role + "_head_unverified"
		}
		if role == SuffixReply {
			if rows[0].ID != b.ArchiveID || rows[0].Values["body"] != b.Body {
				return "reply_not_caught_up"
			}
			boundary.replyID = b.ArchiveID
			continue
		}
		now := time.Now()
		hb, at, err := profileHeartbeat(cfg, a, rows, now)
		if err != nil || now.Sub(at) > time.Duration(cfg.Operations.HeartbeatStaleSeconds)*time.Second ||
			strings.Contains(strings.ToLower(hb.StateText), "reconnect") || hb.StateText == "broker_not_ready" ||
			hb.StateText == "credential_not_ready" || (hb.CredentialStatus != "" && hb.CredentialStatus != "loaded") ||
			hb.State != "UP" || strings.TrimSpace(hb.CounterSessionID) == "" ||
			(hb.PendingQueryCount != 0 && (guard.requestID == "" || hb.PendingQueryCount != 1 || hb.loginGeneration <= 0)) ||
			hb.RedisReady == nil || !*hb.RedisReady || hb.BrokerReady == nil || !*hb.BrokerReady {
			return "gateway_not_query_ready"
		}
		if guard.session != "" && hb.CounterSessionID != guard.session {
			return "batch_gateway_session_changed"
		}
		if guard.snapshotDay != "" && (hb.tradeDate != guard.snapshotDay || hb.ManagedAccountID != a.AccountID) {
			return "snapshot_day_or_account_unverified"
		}
		body, _ := bodyString(rows[0].Values["body"])
		boundary.heartbeatID, boundary.heartbeatSHA = rows[0].ID, profileDigest(body)
		boundary.archivedHeartbeat = b
		if rows[0].ID != b.ArchiveID {
			order, err := ledger.CompareCurrentBaselineStreamIDs(rows[0].ID, b.ArchiveID)
			anchor := ledgerStreamCursor{name: key, lastID: b.ArchiveID, anchor: profileDigest(b.Body)}
			if err != nil || order <= 0 || checkProfileAnchors(ctx, conn, []ledgerStreamCursor{anchor}) != nil {
				return "hb_head_unverified"
			}
			return "hb_not_caught_up"
		}
		if body != b.Body {
			return "hb_head_unverified"
		}
		r.HeartbeatID = b.ArchiveID
		r.session = hb.CounterSessionID
		r.generation = hb.loginGeneration
		r.counterDay = huaxinCounterDate(body)
		if hb.PendingQueryCount != 0 {
			return "gateway_not_query_ready"
		}
	}
	return ""
}

func (r TestQueryReport) publish(ctx context.Context, q *ledger.TestReceiptQuery, conn *redis.Conn, streams Streams, cmd CommandEnvelope) TestQueryReport {
	r.MessageID = cmd.MessageID
	body, err := json.Marshal(cmd)
	if err != nil {
		return r.block("command_encoding_failed")
	}
	if err := q.ReserveArchive(ctx); err != nil {
		return r.block("command_archive_busy")
	}
	var added *redis.StringCmd
	_, err = conn.TxPipelined(ctx, func(p redis.Pipeliner) error {
		added = p.XAdd(ctx, &redis.XAddArgs{Stream: streams.CmdQuery, NoMkStream: true, Values: map[string]any{"body": string(body)}})
		return nil
	})
	if err == redis.TxFailedErr {
		return r.block("query_boundary_changed")
	}
	if err != nil || added == nil || added.Val() == "" {
		r.State, r.Problem = "unknown", "publication_unverified"
		return r
	}
	r.Published, r.CommandID = true, added.Val()
	ref := ledger.SourceRef{OriginMessageID: cmd.MessageID, RequestID: cmd.RequestID, CorrelationID: cmd.CorrelationID, IdempotencyKey: cmd.IdempotencyKey}
	if err := q.Record(ctx, r.CommandID, cmd.Action, ref, string(body)); err != nil {
		r.State, r.Problem = "unknown", "command_archive_unverified"
		var dbErr interface{ SQLState() string }
		if errors.As(err, &dbErr) && dbErr.SQLState() == "40001" {
			r.Problem = "command_archive_serialization_failure"
		}
		return r
	}
	r.State = "published"
	r.Receipt = &AccountQueryReceipt{cmd, CommandPublishResult{StreamKey: streams.CmdQuery, StreamID: r.CommandID, BodyBytes: len(body)}}
	return r
}
