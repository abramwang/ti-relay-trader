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
	if err := repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{StreamRef: ledger.StreamRef{Key: trade, ID: "1-0"}, Direction: "in", Role: "cmd.trade", MessageType: "command", Action: "order.batch.submit", AccountID: "demo", Body: []byte(batch), BodyText: batch}); err != nil {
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
	t.Run("explicit_queries", func(t *testing.T) {
		checkTestReceiptQueries(t, next, db, client)
	})
}
