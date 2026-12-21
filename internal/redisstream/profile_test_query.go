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
)

// This one-shot tool does not expose a general CommandPublisher. The running
// TEST worker continues to own all receipt processing and projections.
type TestQueryReport struct {
	Account     string `json:"account_id"`
	Profile     string `json:"profile"`
	Action      string `json:"action"`
	RequestID   string `json:"request_id"`
	MessageID   string `json:"message_id,omitempty"`
	State       string `json:"state"`
	Problem     string `json:"problem,omitempty"`
	CommandID   string `json:"command_entry_id,omitempty"`
	ReplyID     string `json:"last_reply_entry_id,omitempty"`
	HeartbeatID string `json:"heartbeat_entry_id,omitempty"`
	Pages       int    `json:"reply_pages"`
	Rows        *int   `json:"completed_rows,omitempty"`
	Nonterminal *int   `json:"nonterminal_order_rows,omitempty"`
	Transfers   *int   `json:"component_transfer_rows,omitempty"`
	Published   bool   `json:"published_this_call"`
	session     string // verified live intake, never reconstructed from an archived command
	counterDay  string
	openOrders  []testOrderKey
}

var testBatch = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,47}$")

func testQueryCommand(account, batch, kind string, at time.Time) CommandEnvelope {
	var action string
	switch kind {
	case "asset":
		action = ActionAccountAsset
	case "positions":
		action = ActionAccountPositions
	case "orders":
		action = ActionOrderList
	case "fills":
		action = ActionFillList
	default:
		return CommandEnvelope{}
	}
	request := "hx-" + batch + "-" + kind
	key := kind + ":query:" + account + ":" + request
	// Position cleanup uses the query's original dispatch timestamp, including
	// on an empty final page. Never derive that timestamp from caller input.
	id := "msg-" + kind + "-query-" + strconv.FormatInt(at.UnixNano(), 10) + "-" + profileDigest(key)[:16]
	return NewCommandEnvelope(action, id, request, request, key, map[string]string{"account_id": account}, at)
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
	a, ok := testReceiptAccount(cfg, account)
	if !ok || cfg.Database.DSN == "" || !strings.HasSuffix(cfg.Database.ExpectedName, "_test") {
		return ledger.TestObligations{}, ledger.ErrLedgerCaptureBinding
	}
	pg, err := pgx.ParseConfig(cfg.Database.DSN)
	opt, redisErr := redis.ParseURL(cfg.Redis.URL)
	if err != nil || pg.Database != cfg.Database.ExpectedName || redisErr != nil {
		return ledger.TestObligations{}, ledger.ErrLedgerCaptureBinding
	}
	db := stdlib.OpenDB(*pg)
	defer db.Close()
	binding := profileBinding(cfg, opt.DB, a.StreamPrefix)
	q, err := ledger.BeginTestReceiptQuery(ctx, db, pg.Database, a.StreamPrefix, account, binding, false)
	if err != nil {
		return ledger.TestObligations{}, err
	}
	defer q.Close()
	report, err := q.ReviewObligations(ctx, binding)
	if err == nil && preview != nil {
		err = preview.readArchive(ctx, cfg, q, report)
	}
	return report, err
}

type querySessionGuard struct {
	session         string
	ordersHeartbeat string
	snapshotDay     string
}

type queryBoundary struct {
	source                    string
	commands                  ProfileHistory
	replyID                   string
	heartbeatID, heartbeatSHA string
}

func probeTestQuery(ctx context.Context, cfg config.Config, account, batch, kind string, execute bool, verify func(context.Context, string) error, guard querySessionGuard) TestQueryReport {
	var boundary queryBoundary
	r := probeTestQueryOnce(ctx, cfg, account, batch, kind, execute, verify, guard, &boundary)
	// A newer heartbeat can arrive between the PG snapshot and WATCH.
	// Reopen the snapshot once, only before ReserveArchive or EXEC. Never
	// retry a transaction conflict or an unconfirmed publication.
	if execute && guard.session != "" && r.State == "blocked" && r.Problem == "hb_not_caught_up" &&
		boundary.source != "" && r.MessageID == "" && !r.Published && waitRefresh(ctx) {
		return probeTestQueryOnce(ctx, cfg, account, batch, kind, execute, verify, guard, &boundary)
	}
	return r
}

func probeTestQueryOnce(ctx context.Context, cfg config.Config, account, batch, kind string, execute bool, verify func(context.Context, string) error, guard querySessionGuard, priorBoundary *queryBoundary) TestQueryReport {
	r := TestQueryReport{Account: account, Profile: cfg.AccountProfile()}
	a, ok := testReceiptAccount(cfg, account)
	if !ok || verify == nil || !testBatch.MatchString(batch) {
		return r.block("invalid_test_query_scope")
	}
	cmd := testQueryCommand(account, batch, kind, time.Now())
	if cmd.Action == "" || (execute && kind == "fills" && guard.session == "") || (guard.ordersHeartbeat != "" && kind != "fills") {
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
	if inspectTestQuery(ctx, q, cfg, streams, batch, kind, &r, nil) {
		return r
	}
	var prior TestQueryReport
	priorKind := map[string]string{"positions": "asset", "fills": "orders"}[kind]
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
	boundary := queryBoundary{source: proof, commands: history}
	problem := r.verifyIntake(ctx, cfg, q, conn, binding, guard, &boundary)
	if problem != "" {
		if problem == "hb_not_caught_up" && priorBoundary.source == "" {
			*priorBoundary = boundary
		}
		return r.block(problem)
	}
	if priorBoundary.source != "" && *priorBoundary != boundary {
		return r.block("query_boundary_changed")
	}
	if guard.ordersHeartbeat != "" && !sameOrdersSession(ctx, cfg, conn, streams.HB, prior.CommandID, guard.ordersHeartbeat, r) {
		return r.block("batch_orders_heartbeat_unverified")
	}
	if !execute {
		r.State = "ready"
		return r
	}
	return r.publish(ctx, q, conn, streams, testQueryCommand(account, batch, kind, time.Now()))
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
		if err != nil || h.CounterSessionID != current.session || h.State != "UP" || h.BrokerReady == nil || !*h.BrokerReady {
			return false
		}
	}
	return true
}

func (r *TestQueryReport) verifyIntake(ctx context.Context, cfg config.Config, q *ledger.TestReceiptQuery, conn *redis.Conn, binding string, guard querySessionGuard, boundary *queryBoundary) string {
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
			hb.State != "UP" || strings.TrimSpace(hb.CounterSessionID) == "" || hb.PendingQueryCount != 0 ||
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
		r.counterDay = huaxinCounterDate(body)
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
	return r
}
