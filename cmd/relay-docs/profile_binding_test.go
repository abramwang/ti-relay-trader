package main

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/worker"
)

func TestProfileWorkerIsolatedBinding(t *testing.T) {
	pg, binary := profileTestInputs(t)
	ctx := t.Context()
	url, client, _, _ := profileRedis(t, binary)
	dsn, db := profilePG(t, pg, "binding_test")
	repo := ledger.NewRepository(db)
	health := worker.NewProfileHealthState("test", "paper")
	server := httptest.NewServer(health.Handler())
	t.Cleanup(server.Close)
	catalog, err := config.DecodeAccountRoutes(strings.NewReader(fmt.Sprintf(`redis_profiles:
  paper: {source_id: binding-fixture, environment: test, asset_class: securities, url: %q, database: {dsn: %q, expected_name: binding_test}, worker_health_addr: %q}
accounts:
  - {account_id: demo, environment: test, asset_class: securities, broker_id: huaxin, gateway_id: group, redis_profile: paper, enabled: true}
`, url, dsn, server.Listener.Addr().String())))
	if err != nil {
		t.Fatal(err)
	}
	next, err := catalog.SecuritiesReviewConfig("paper")
	if err != nil {
		t.Fatal(err)
	}
	old := config.Config{Service: next.Service, Redis: next.Redis, Database: next.Database, Accounts: next.Accounts}
	const prefix = "relay:test:v1:huaxin:group"
	const reply = prefix + ":reply"
	const hb = prefix + ":hb"
	const query = prefix + ":cmd.query"
	const routing = `"routing":{"env":"test","broker_id":"huaxin","gateway_id":"group","account_id":"demo"}`
	const asset = `{"protocol":"relay.stream.v1","message_type":"reply","message_id":"result","origin_message_id":"request","action":"account.asset.query","result_type":"asset_page","status":"completed","chunk":{"is_last":true},` + routing + `,"payload":{"account":{"account_id":"demo","cash_total":120,"cash_available":100,"net_asset":120}}}`
	const heartbeat = `{"protocol":"relay.stream.v1","message_type":"heartbeat","message_id":"pulse",` + routing + `,"payload":{"account_id":"demo"}}`
	const command = `{"protocol":"relay.stream.v1","message_type":"command","message_id":"request","action":"account.asset.query","payload":{"account_id":"demo"}}`
	add := func(key, id, body string) {
		t.Helper()
		if err := client.XAdd(ctx, &redis.XAddArgs{Stream: key, ID: id, Values: map[string]any{"body": body}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	checkpoint := func(key string) ledger.StreamCheckpoint {
		t.Helper()
		cp, err := repo.GetStreamCheckpoint(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		return cp
	}
	if err := client.Set(ctx, redisstream.ProfileSourceKey, "test:binding-fixture", 0).Err(); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{query, prefix + ":cmd.trade"} {
		if err := client.XGroupCreateMkStream(ctx, key, "oc", "0-0").Err(); err != nil {
			t.Fatal(err)
		}
	}
	add(query, "1-0", command)
	add(reply, "9-0", asset)
	add(hb, "10-0", heartbeat)
	if err := repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{
		StreamRef: ledger.StreamRef{Key: query, ID: "1-0"}, SourceRef: ledger.SourceRef{OriginMessageID: "request"},
		Direction: "in", Role: "cmd.query", MessageType: "command", Action: "account.asset.query", AccountID: "demo",
		Body: []byte(command), BodyText: command,
	}); err != nil {
		t.Fatal(err)
	}
	opts := redisstream.LedgerSyncLoopOptions{Roles: []string{"reply", "event", "hb", "dlq"}, Checkpoints: repo, Block: 50 * time.Millisecond}
	oldCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- redisstream.RunLedgerSyncLoop(oldCtx, old, repo, opts, nil) }()
	waitProfile(t, "original receipts", func() bool {
		c, e := repo.GetStreamCheckpoint(ctx, hb)
		return e == nil && c.LastStreamID == "10-0"
	})
	if r := redisstream.VerifyProfileHandoff(ctx, old, next); r.Decision != "blocked" || !slices.Contains(r.Streams[0].Problems, "writer_active") {
		t.Fatalf("old worker not fenced: %+v", r)
	}
	stop()
	select {
	case e := <-done:
		if e != nil && !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("old worker did not stop")
	}
	before := checkpoint(reply)
	checkGroup := func() {
		t.Helper()
		r := redisstream.VerifyProfileHandoff(ctx, old, next)
		if r.Decision != "blocked" || len(r.History) != 2 || r.History[1].Problem != "command_group_not_drained" {
			t.Fatalf("expected outstanding command: %+v", r)
		}
	}
	checkGroup()
	if err := client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "oc", Consumer: "fixture", Streams: []string{query, ">"}, Count: 1}).Err(); err != nil {
		t.Fatal(err)
	}
	checkGroup()
	if n, err := client.XAck(ctx, query, "oc", "1-0").Result(); err != nil || n != 1 {
		t.Fatal("test owner did not retain PEL", err)
	}
	plan := redisstream.VerifyProfileHandoff(ctx, old, next)
	if plan.Decision != "binding_required" || len(plan.ReviewSHA256) != 64 || !plan.ReadOnly || len(plan.History) != 6 {
		t.Fatalf("invalid plan: %+v", plan)
	}
	bind := func(hash string) redisstream.HandoffReview {
		return redisstream.BindReviewedProfile(ctx, old, next, hash)
	}
	refused := func(reason string, r redisstream.HandoffReview) {
		t.Helper()
		if r.Decision != "blocked" || !slices.Contains(r.Problems, reason) || r.CheckpointsBound != 0 || r.CutoverAuthorized {
			t.Fatalf("want %s, got %+v", reason, r)
		}
	}
	refused("review_changed", bind(strings.Repeat("a", 64)))
	lease, err := repo.AcquireStreamWriter(ctx, []string{prefix + ":dlq"}, false)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer lease.Close()
		refused("handoff_lock_or_ledger_unavailable", bind(plan.ReviewSHA256))
	}()
	if err := repo.WithLegacySecuritiesPublication(ctx, "demo", query, func(*ledger.Repository) error {
		refused("handoff_lock_or_ledger_unavailable", bind(plan.ReviewSHA256))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE stream_checkpoints ADD CONSTRAINT reject_second CHECK (stream_role <> 'hb' OR NOT metadata ? 'profile_binding_sha256')`); err != nil {
		t.Fatal(err)
	}
	refused("checkpoint_bind_failed", bind(plan.ReviewSHA256))
	if cp := checkpoint(reply); cp.Metadata["profile_binding_sha256"] != nil || !cp.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatal("failed bind was not atomic")
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE stream_checkpoints DROP CONSTRAINT reject_second"); err != nil {
		t.Fatal(err)
	}
	if r := bind(plan.ReviewSHA256); r.Decision != "binding_verified" || r.CheckpointsBound != 2 || r.ReadOnly || r.CutoverAuthorized {
		t.Fatalf("binding failed: %+v", r)
	}
	bound := checkpoint(reply)
	if bound.ProcessedCount != before.ProcessedCount || bound.LastStreamID != before.LastStreamID || !bound.LastProcessedAt.Equal(before.LastProcessedAt) || bound.Metadata["last_batch_assets"] != before.Metadata["last_batch_assets"] {
		t.Fatal("binding changed receipt facts")
	}
	if r := bind(plan.ReviewSHA256); r.Decision != "binding_verified" || r.CheckpointsBound != 0 || !checkpoint(reply).UpdatedAt.Equal(bound.UpdatedAt) {
		t.Fatalf("binding replay: %+v", r)
	}
	if _, err := repo.GetStreamCheckpoint(ctx, prefix+":dlq"); !errors.Is(err, ledger.ErrStreamCheckpointNotFound) {
		t.Fatal("created empty checkpoint", err)
	}
	pub, err := redisstream.OpenRedisCommandPublisher(old.Redis)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	legacy, err := orderflow.New(orderflow.Options{Config: old, Ledger: repo, Publisher: pub})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.RefreshAsset(ctx, "demo", orderflow.RefreshOptions{}); !errors.Is(err, ledger.ErrLedgerCaptureBinding) {
		t.Fatal("retired account query allowed", err)
	}
	if n, err := client.XLen(ctx, query).Result(); err != nil || n != 1 {
		t.Fatal("unexpected query after handoff", n, err)
	}
	const trade = prefix + ":cmd.trade"
	for _, key := range []string{query, trade} {
		if err := repo.WithLegacySecuritiesPublication(ctx, "demo", key, func(*ledger.Repository) error {
			return errors.New("retired sender reached publication")
		}); !errors.Is(err, ledger.ErrLedgerCaptureBinding) {
			t.Fatal("retired publication allowed", err)
		}
	}
	store, err := repo.SecuritiesCommandStore(next.Database.ExpectedName)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.RegisterLegacy(ctx, ledger.SecuritiesCommandIntent{
		Environment: "test", AccountID: "demo", StreamKey: trade, Action: "order.submit", MessageID: "retired", IdempotencyKey: "retired",
		Body: `{"protocol":"relay.stream.v1","message_type":"command","message_id":"retired","idempotency_key":"retired","action":"order.submit","sent_at":"2026-01-01T00:00:00Z","payload":{"account_id":"demo"}}`,
	}); !errors.Is(err, ledger.ErrLedgerCaptureBinding) {
		t.Fatal("retired registration allowed", err)
	}
	if _, err := redisstream.SyncLedger(ctx, old, repo, redisstream.LedgerSyncOptions{Roles: []string{"dlq"}}); !errors.Is(err, ledger.ErrLedgerCaptureBinding) {
		t.Fatal("legacy manual sync allowed", err)
	}
	timeout, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := redisstream.RunLedgerSyncLoop(timeout, old, repo, opts, nil); !errors.Is(err, ledger.ErrLedgerCaptureBinding) {
		t.Fatal("old worker could reclaim stream", err)
	}
	add(reply, "11-0", strings.NewReplacer(`"result"`, `"new-result"`, `"request"`, `"new-request"`).Replace(asset))
	for i := range 2 {
		t.Run(fmt.Sprintf("resume-%d", i), func(t *testing.T) {
			startProfile(t, next, health)
			waitProfile(t, "continued checkpoint", func() bool { return checkpoint(reply).LastStreamID == "11-0" })
		})
		if checkpoint(reply).ProcessedCount != before.ProcessedCount+1 || checkpoint(hb).ProcessedCount != 1 {
			t.Fatal("duplicate projection")
		}
	}
	refused("review_changed", bind(plan.ReviewSHA256))
	if err := client.XDel(ctx, reply, "9-0").Err(); err != nil {
		t.Fatal(err)
	}
	r := redisstream.VerifyProfileHandoff(ctx, old, next)
	if r.Decision != "blocked" || len(r.History) != 3 || r.History[2].Problem != "history_removed_or_unproven" {
		t.Fatalf("missed deleted historical row: %+v", r)
	}
}

func TestProfileWorkerIsolatedBindingOutcomes(t *testing.T) {
	pg, _ := profileTestInputs(t)
	_, db := profilePG(t, pg, "outcomes_test")
	repo := ledger.NewRepository(db)
	ctx := t.Context()
	const prefix = "relay:test:v1:huaxin:group"
	if err := repo.UpsertAccount(ctx, trading.Account{AccountID: "demo", BrokerID: "huaxin"}); err != nil {
		t.Fatal(err)
	}
	archive := func(id, action, origin, status, body string) {
		t.Helper()
		role, direction, kind := "cmd.trade", "in", "command"
		if status != "" {
			role, direction, kind = "reply", "out", "reply"
		} else if action == "account.positions.query" {
			role = "cmd.query"
		}
		if err := repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{
			StreamRef: ledger.StreamRef{Key: prefix + ":" + role, ID: id}, SourceRef: ledger.SourceRef{OriginMessageID: origin},
			Direction: direction, Role: role, MessageType: kind, Action: action, AccountID: "demo", Status: status,
			Body: []byte(body), BodyText: body,
		}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool) {
		t.Helper()
		view, err := ledger.BeginProfileReview(ctx, db, "outcomes_test")
		if err != nil {
			t.Fatal(err)
		}
		defer view.Close()
		if open, err := view.UnresolvedCommands(ctx, prefix); err != nil || open != want {
			t.Fatal("unresolved", open, "want", want, err)
		}
	}
	archive("1-0", "order.batch.submit", "batch", "", `{"message_id":"batch","payload":{"orders":[{"gateway_order_id":"one"},{"gateway_order_id":"two"}]}}`)
	check(true)
	archive("2-0", "order.batch.submit", "batch", "accepted", `{"origin_message_id":"batch","status":"accepted"}`)
	check(true)
	for _, target := range []string{"one", "two"} {
		if err := repo.CreateOrder(ctx, trading.Order{
			AccountID: "demo", OriginMessageID: "batch", GatewayOrderID: target, Symbol: "600000",
			TradeDate: "20260105", Exchange: "SH", TradeSide: "B", BusinessType: "S",
			LimitPrice: 10, OrderQty: 100, CumFilledQty: 100, Status: trading.OrderStatusFilled,
		}); err != nil {
			t.Fatal(err)
		}
		check(target == "one")
	}
	const positions = "account.positions.query"
	archive("10-0", positions, "positions", "", `{"message_id":"positions","payload":{}}`)
	archive("11-0", positions, "positions", "partial", `{"origin_message_id":"positions","status":"partial","chunk":{"is_last":false}}`)
	check(true)
	archive("12-0", positions, "positions", "completed", `{"origin_message_id":"positions","status":"partial","chunk":{"is_last":true}}`)
	check(true)
	archive("13-0", positions, "positions", "completed", `{"origin_message_id":"positions","status":"completed","chunk":{"is_last":true}}`)
	check(false)
	archive("3-0", "order.cancel", "cancel", "", `{"message_id":"cancel","payload":{"gateway_order_id":"one"}}`)
	archive("4-0", "order.cancel", "cancel", "failed", `{"origin_message_id":"cancel","status":"failed","code":"COMMAND_OUTCOME_UNKNOWN"}`)
	check(true)
}

func TestProfileWorkerIsolatedBindingCancelEvidence(t *testing.T) {
	pg, _ := profileTestInputs(t)
	_, db := profilePG(t, pg, "cancel_evidence_test")
	ctx, repo := t.Context(), ledger.NewRepository(db)
	for _, tc := range []struct {
		name, change string
	}{
		{"confirmed", ""},
		{"no terminal event", "missing"},
		{"unrelated attempt", "origin"},
		{"different native order", "native"},
		{"another trading day", "day"},
		{"still awaiting reconciliation", "pending"},
		{"unknown outcome", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := "demo-" + strings.ReplaceAll(tc.name, " ", "-")
			prefix := "relay:test:v1:huaxin:" + account
			origin := "cancel-" + account
			common := fmt.Sprintf(`"protocol":"relay.stream.v1","produced_at":"2026-01-05T02:05:00Z",
				"routing":{"env":"test","broker_id":"huaxin","gateway_id":%q,"account_id":%q}`, account, account)
			target := fmt.Sprintf(`"account_id":%q,"gateway_order_id":"one","order_id":123,"order_stream_id":"00123"`, account)
			cmd := `{` + common + `,"message_type":"command","message_id":"` + origin + `","action":"order.cancel","payload":{` + target + `}}`
			if err := repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{
				StreamRef: ledger.StreamRef{Key: prefix + ":cmd.trade", ID: "1-0"}, Direction: "in", Role: "cmd.trade",
				MessageType: "command", Action: "order.cancel", AccountID: account, Body: []byte(cmd), BodyText: cmd,
			}); err != nil {
				t.Fatal(err)
			}
			apply := func(role, id, body string) {
				t.Helper()
				got := redisstream.ProcessLedgerEntry(ctx, repo, prefix+":"+role, id, map[string]any{"body": body})
				if got.Archived != 1 || got.ParseErrors+got.LedgerErrors+got.Skipped != 0 {
					t.Fatalf("invalid fixture %s: %+v", id, got.SkipReasons)
				}
			}
			check := func(want bool) {
				t.Helper()
				view, err := ledger.BeginProfileReview(ctx, db, "cancel_evidence_test")
				if err != nil {
					t.Fatal(err)
				}
				defer view.Close()
				if open, err := view.UnresolvedCommands(ctx, prefix); err != nil || open != want {
					t.Fatalf("unresolved=%v want %v: %v", open, want, err)
				}
			}
			reply := `{` + common + `,"message_id":"receipt","message_type":"reply","origin_message_id":"` + origin + `",
				"action":"order.cancel","status":"accepted","code":"OK","result_type":"order_action_receipt",
				"payload":{` + target + `,"cancel_status":"accepted","code":"OK","reconciliation_required":true}}`
			if tc.change == "unknown" {
				reply = strings.Replace(reply, `"code":"OK"`, `"code":"COMMAND_OUTCOME_UNKNOWN"`, 1)
			}
			apply("reply", "2-0", reply)
			check(true)
			// A projected terminal order alone cannot resolve an outstanding attempt.
			if tc.change != "missing" {
				apply("event", "3-0", `{`+common+`,"message_type":"event","message_id":"order","event_type":"order.event",
				"event_name":"order.event","payload":{`+target+`,"symbol":"600000","exchange":"SH","trade_side":"B",
				"business_type":"S","order_qty":100,"limit_price":10,"cancelled_qty":100,"gateway_status":"cancelled","is_terminal":true}}`)
			}
			check(true)
			event := `{` + common + `,"message_type":"event","message_id":"result","event_type":"order.cancel.event",
				"origin_message_id":"` + origin + `","event_name":"order.cancel.accepted","action":"order.cancel",
				"payload":{` + target + `,"cancel_status":"accepted","code":"OK","reconciliation_required":false}}`
			switch tc.change {
			case "origin":
				event = strings.Replace(event, origin, "other-attempt", 1)
			case "native":
				event = strings.Replace(event, `"order_id":123`, `"order_id":124`, 1)
			case "day":
				event = strings.Replace(event, "2026-01-05", "2026-01-06", 1)
			case "pending":
				event = strings.Replace(event, "false", "true", 1)
			}
			apply("event", "4-0", event)
			check(tc.change != "")
		})
	}
}
