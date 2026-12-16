package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/worker"
)

func TestProfileWorkerIsolatedTestReceipts(t *testing.T) {
	pg, binary := profileTestInputs(t)
	ctx := t.Context()
	url, client, _, _ := profileRedis(t, binary)
	dsn, db := profilePG(t, pg, "hx_intake_test")
	repo := ledger.NewRepository(db)
	catalog := fmt.Sprintf(`redis_profiles:
  paper: {source_id: fixture, worker_health_addr: "127.0.0.1:19522", test_receive_only: true, environment: test, asset_class: securities, url: %q, database: {dsn: %q, expected_name: hx_intake_test}}
accounts:
  - {account_id: demo, environment: test, asset_class: securities, broker_id: huaxin, gateway_id: group, redis_profile: paper, enabled: true}
`, url, dsn)
	project := func(raw string) config.Config {
		routes, e := config.DecodeAccountRoutes(strings.NewReader(raw))
		if e != nil {
			t.Fatal(e)
		}
		cfg, e := routes.SecuritiesReviewConfig("paper")
		if e != nil {
			t.Fatal(e)
		}
		return cfg
	}
	next := project(catalog)
	normal := project(strings.Replace(catalog, "test_receive_only: true", "test_receive_only: false", 1))
	old := config.Config{Service: next.Service, Redis: next.Redis, Database: next.Database, Accounts: next.Accounts}
	const prefix = "relay:test:v1:huaxin:group"
	const reply = prefix + ":reply"
	const hb = prefix + ":hb"
	const trade = prefix + ":cmd.trade"
	const routing = `"routing":{"env":"test","broker_id":"huaxin","gateway_id":"group","account_id":"demo"}`
	const batch = `{"protocol":"relay.stream.v1","message_type":"command","message_id":"batch","action":"order.batch.submit","payload":{"account_id":"demo","orders":[{"gateway_order_id":"open"}]}}`
	const reject = `{"protocol":"relay.stream.v1","message_type":"reply","message_id":"reject","origin_message_id":"batch","action":"order.batch.submit","status":"rejected","code":"BROKER_NOT_READY",` + routing + `,"payload":{}}`
	const asset = `{"protocol":"relay.stream.v1","message_type":"reply","message_id":"result","origin_message_id":"request","action":"account.asset.query","result_type":"asset_page","status":"completed","chunk":{"is_last":true},` + routing + `,"payload":{"account":{"account_id":"demo","cash_total":120,"cash_available":100,"net_asset":120}}}`
	const pulse = `{"protocol":"relay.stream.v1","message_type":"heartbeat","message_id":"hb1",` + routing + `,"payload":{"account_id":"demo"}}`
	add := func(key, id, body string) {
		t.Helper()
		if err := client.XAdd(ctx, &redis.XAddArgs{Stream: key, ID: id, Values: map[string]any{"body": body}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.Set(ctx, redisstream.ProfileSourceKey, "test:fixture", 0).Err(); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{trade, prefix + ":cmd.query"} {
		if err := client.XGroupCreateMkStream(ctx, key, "oc", "0-0").Err(); err != nil {
			t.Fatal(err)
		}
	}
	add(trade, "1-0", batch)
	add(reply, "3-0", reject)
	add(reply, "4-0", asset)
	add(hb, "5-0", pulse)
	if err := repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{StreamRef: ledger.StreamRef{Key: trade, ID: "1-0"}, Direction: "in", Role: "cmd.trade", MessageType: "command", Action: "order.batch.submit", AccountID: "demo", Body: []byte(batch), BodyText: batch,
		ReceivedAt: time.Date(2026, 1, 4, 17, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ id, body string }{{"2-0", strings.Replace(asset, "result", "earlier", 1)}, {"3-0", reject}, {"4-0", asset}} {
		result := redisstream.ProcessLedgerEntry(ctx, repo, reply, row.id, map[string]any{"body": row.body})
		if result.Archived != 1 || result.ParseErrors != 0 {
			t.Fatal("invalid fixture", result.SkipReasons)
		}
	}
	if err := repo.CreateOrder(ctx, trading.Order{AccountID: "demo", OriginMessageID: "batch", GatewayOrderID: "open", Symbol: "600000", Exchange: "SH", TradeSide: "B", BusinessType: "S", LimitPrice: 10, OrderQty: 100, TradeDate: "20260105", Status: trading.OrderStatusCreated}); err != nil {
		t.Fatal(err)
	}
	cp := ledger.StreamCheckpoint{StreamKey: reply, Role: "reply", LastStreamID: "4-0", LastError: "broker not ready", ErrorCount: 1, ProcessedCount: 3,
		Metadata: map[string]any{"last_error_stream_id": "3-0", "active_error": map[string]any{"code": "BROKER_NOT_READY", "stream_id": "3-0", "action": "order.batch.submit"}}}
	if err := repo.UpsertStreamCheckpoint(ctx, cp); err != nil {
		t.Fatal(err)
	}
	review := func(digest string) redisstream.HandoffReview {
		return redisstream.PrepareTestReceipts(ctx, old, next, digest)
	}
	if report := redisstream.PrepareTestReceipts(ctx, old, normal, ""); report.Decision != "blocked" {
		t.Fatal("normal worker acquired receipt scope")
	}
	if report := redisstream.VerifyProfileHandoff(ctx, old, next); report.Decision != "blocked" {
		t.Fatal("receipt scope accepted by ordinary migration")
	}
	if r := review(""); r.Decision != "blocked" || r.ReviewSHA256 != "" {
		t.Fatal("undrained command bypassed")
	}
	if err := client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "oc", Consumer: "owner", Streams: []string{trade, ">"}, Count: 1}).Err(); err != nil {
		t.Fatal(err)
	}
	if n, e := client.XAck(ctx, trade, "oc", "1-0").Result(); e != nil || n != 1 {
		t.Fatal("drain command fixture")
	}
	plan := review("")
	if plan.Decision != "receipt_binding_required" || !plan.TestReceiveOnly || plan.CutoverAuthorized || !plan.Accounts[0].OpenOrdersRetained ||
		len(plan.History) != 6 || plan.History[2].EarlierArchived != 1 || !plan.History[4].FromHead || plan.Streams[0].RetainedError == "" {
		t.Fatalf("bad intake plan: %+v", plan)
	}
	add(hb, "6-0", strings.Replace(pulse, "hb1", "hb2", 1))
	if r := review(strings.Repeat("0", 64)); r.Decision != "blocked" || r.CheckpointsBound != 0 {
		t.Fatal("accepted wrong digest")
	}
	if r := review(plan.ReviewSHA256); r.Decision != "receipt_binding_verified" || r.ReadOnly || r.CheckpointsBound != 1 || r.CutoverAuthorized {
		t.Fatalf("failed to bind: %+v", r)
	}
	if r := review(plan.ReviewSHA256); r.Decision != "receipt_binding_verified" || r.CheckpointsBound != 0 {
		t.Fatal("non-idempotent receipt import", r)
	}
	if _, err := repo.GetStreamCheckpoint(ctx, hb); !errors.Is(err, ledger.ErrStreamCheckpointNotFound) {
		t.Fatal("manufactured heartbeat cursor")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	limit, end := context.WithTimeout(ctx, 15*time.Second)
	defer end()
	if err := worker.Run(limit, normal, log); !errors.Is(err, ledger.ErrLedgerCaptureBinding) {
		t.Fatal("ordinary profile reused receipt-only binding", err)
	}
	for i := 0; i < 2; i++ {
		run, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- worker.Run(run, next, log) }()
		want := int64(i + 2)
		waitProfile(t, "heartbeat persisted", func() bool {
			p, e := repo.GetStreamCheckpoint(ctx, hb)
			return e == nil && p.ProcessedCount == want && p.LastStreamID == fmt.Sprintf("%d-0", want+4)
		})
		if i == 0 {
			fresh := strings.NewReplacer(`"result"`, `"new-result"`, `"request"`, `"new-request"`).Replace(asset)
			add(reply, "8-0", fresh)
		}
		waitProfile(t, "new receipt retains old rejection", func() bool {
			p, e := repo.GetStreamCheckpoint(ctx, reply)
			return e == nil && p.LastStreamID == "8-0" && p.ProcessedCount == 4 && p.Metadata["last_error_stream_id"] == "3-0"
		})
		if err := worker.Run(limit, next, log); !errors.Is(err, ledger.ErrLedgerWriterBusy) {
			t.Fatal("duplicate writer", err)
		}
		cancel()
		if e := <-done; e != nil && !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
		if i == 0 {
			add(hb, "7-0", strings.Replace(pulse, "hb1", "hb3", 1))
		}
	}
	after, err := repo.GetStreamCheckpoint(ctx, reply)
	if err != nil || after.Metadata["receive_only"] != true || after.Metadata["active_error"] == nil || after.LastError != cp.LastError ||
		after.ErrorCount != 1 || after.ProcessedCount != 4 || after.LastStreamID != "8-0" {
		t.Fatal("business evidence changed", err)
	}
	if client.XLen(ctx, trade).Val() != 1 || client.XLen(ctx, prefix+":cmd.query").Val() != 0 {
		t.Fatal("unexpected publication")
	}
	t.Run("obligations", func(t *testing.T) {
		for _, cfg := range []config.Config{normal, next} {
			id := "demo"
			if cfg.TestReceiveOnly() {
				id = "another"
			}
			if _, err := redisstream.ReviewTestObligations(ctx, cfg, id); err == nil {
				t.Fatal("accepted ordinary profile or different account")
			}
		}
		wrong := next
		wrong.Redis.ProfileSourceID = "different"
		if _, err := redisstream.ReviewTestObligations(ctx, wrong, "demo"); err == nil {
			t.Fatal("accepted different source")
		}
		report, err := redisstream.ReviewTestObligations(ctx, next, "demo")
		if err != nil || report.NonterminalOrders != 1 || len(report.Orders) != 1 ||
			!report.Orders[0].RejectedBatchMember || report.Orders[0].OrderEventRecorded ||
			!report.KnownBatchRejection || report.ReplyErrors != 1 || report.ReplyCursor != "8-0" ||
			report.EventCursor != "" || report.UnresolvedCommands || report.UnresolvedCancellations != 0 {
			t.Fatalf("rejected submission was not retained separately: %+v, %v", report, err)
		}
		// An order sharing a batch origin is not a member unless its exact
		// ID occurs in the archived targets. Prior resolutions do not erase it.
		_, err = db.ExecContext(ctx, `INSERT INTO orders
			(account_id,trade_date,gateway_order_id,origin_message_id,symbol,exchange,trade_side,business_type,limit_price,order_qty,status)
			VALUES ('demo','2026-01-05','extra','batch','600000','SH','B','S',10,100,'working'),
				('demo','2026-01-06','open','batch','600000','SH','B','S',10,100,'created');
			INSERT INTO test_legacy_order_resolutions
				(environment,order_pk,account_id,trade_date,gateway_order_id,counter_session_id,confirmed_by,reason,order_snapshot)
			SELECT 'test',order_pk,account_id,trade_date,gateway_order_id,'old','fixture','historical','{}'
				FROM orders WHERE gateway_order_id='extra';
			INSERT INTO accounts(account_id,broker_id) VALUES ('outside','huaxin');
			INSERT INTO order_cancel_attempts
				(attempt_id,account_id,trade_date,gateway_order_id,status,reconciliation_required,occurred_at)
			VALUES ('old','demo','2026-01-05','open','accepted',true,now()),
				('unknown','demo','2026-01-05','extra','outcome_unknown',false,now()),
				('done','demo','2026-01-05','open','accepted',false,now()),
				('outside','outside','2026-01-05','open','timeout',true,now())`)
		if err != nil {
			t.Fatal(err)
		}
		report, err = redisstream.ReviewTestObligations(ctx, next, "demo")
		if err != nil || report.NonterminalOrders != 3 || len(report.Orders) != 3 ||
			report.Orders[2].RejectedBatchMember || report.Orders[2].Day != "2026-01-06" ||
			report.Orders[1].RejectedBatchMember || report.Orders[1].Status != "working" || !report.Orders[1].PriorResolution ||
			report.UnresolvedCancellations != 2 || len(report.Cancellations) != 2 || report.Cancellations[0].CommandMatched {
			t.Fatalf("wrong outstanding evidence: %+v, %v", report, err)
		}
		// "extra" exists on Jan 5, not Jan 6. Its ID must not resolve the
		// later attempt or hide differences in either native identifier.
		_, err = db.ExecContext(ctx, `UPDATE orders SET order_id=123, order_stream_id='00123'
			WHERE account_id='demo' AND gateway_order_id='extra' AND trade_date='2026-01-05';
			INSERT INTO order_cancel_attempts
				(attempt_id,account_id,trade_date,gateway_order_id,order_id,order_stream_id,status,code,reconciliation_required,occurred_at)
			VALUES ('matched','demo','2026-01-05','extra',123,'00123','accepted','OK',true,now()),
			       ('missing','demo','2026-01-06','extra',123,'00123','rejected','ORDER_NOT_FOUND',true,now()),
			       ('different','demo','2026-01-05','extra',124,'00123','accepted','OK',true,now()),
			       ('zeros','demo','2026-01-05','extra',123,'123','accepted','OK',true,now())`)
		if err != nil {
			t.Fatal(err)
		}
		report, err = redisstream.ReviewTestObligations(ctx, next, "demo")
		if err != nil || report.UnresolvedCancellations != 6 {
			t.Fatal("attempts lost", err, report.Cancellations)
		}
		counts := map[string]int64{}
		for _, g := range report.Cancellations {
			counts[g.TargetMatch] += g.Count
			if g.TargetMatch == "matched" {
				if g.TargetStatus != "working" || g.TargetTerminal == nil || *g.TargetTerminal || g.CommandMatched {
					t.Fatal("unexpected target or command match", g)
				}
			} else if g.TargetStatus != "" || g.TargetTerminal != nil || g.OrderNotFound != (g.TargetMatch == "missing") {
				t.Fatal("incorrect unmatched evidence", g)
			}
		}
		if counts["matched"] != 1 || counts["missing"] != 1 || counts["incomplete"] != 2 || counts["conflict"] != 2 {
			t.Fatal(counts)
		}
		cp, err := repo.GetStreamCheckpoint(ctx, reply)
		if err != nil || cp.LastStreamID != after.LastStreamID || cp.ErrorCount != after.ErrorCount ||
			!cp.UpdatedAt.Equal(after.UpdatedAt) || client.XLen(ctx, trade).Val() != 1 || client.XLen(ctx, prefix+":cmd.query").Val() != 0 {
			t.Fatal("read-only review changed intake or issued a command")
		}
	})
	t.Run("explicit_queries", func(t *testing.T) {
		checkTestReceiptQueries(t, next, db, client)
	})
}
