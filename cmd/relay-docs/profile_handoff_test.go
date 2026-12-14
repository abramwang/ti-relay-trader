package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
)

func TestProfileWorkerIsolatedHandoff(t *testing.T) {
	pg, binary := profileTestInputs(t)
	ctx := t.Context()
	url, client, _, _ := profileRedis(t, binary)
	dsn, db := profilePG(t, pg, "handoff_test")
	dir := t.TempDir()
	ctl := filepath.Join(dir, "relayctl")
	if output, err := exec.CommandContext(ctx, "go", "build", "-o", ctl, "../relayctl").CombinedOutput(); err != nil {
		t.Fatalf("build relayctl: %v: %s", err, output)
	}
	const prefix = "relay:test:v1:huaxin:group"
	const key = prefix + ":reply"
	const native = "paper-00301"
	const account = "paper-003"
	catalog := fmt.Sprintf(`redis_profiles:
  paper:
    source_id: fixture-handoff
    worker_health_addr: "127.0.0.1:19000"
    environment: test
    asset_class: securities
    url: %q
    database: {dsn: %q, expected_name: handoff_test}
accounts:
  - {account_id: %s, broker_account_id: "%s", broker_id: huaxin, gateway_id: group, environment: test, asset_class: securities, redis_profile: paper, enabled: true}
`, url, dsn, account, native)
	legacy := fmt.Sprintf(`service: {environment: test}
redis: {env: test, url: %q}
database: {dsn: %q, expected_name: handoff_test}
accounts:
  - {account_id: %s, broker_id: huaxin, gateway_id: group, stream_prefix: "%s", enabled: true}
`, url, dsn, account, prefix)
	target, previous := filepath.Join(dir, "routes.yaml"), filepath.Join(dir, "legacy.yaml")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(target, catalog)
	write(previous, legacy)
	check := func(want, reason string, flags ...string) redisstream.HandoffReview {
		t.Helper()
		limit, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		args := []string{"account-handoff-check", "-config", target, "-profile", "paper", "-legacy-config", previous}
		cmd := exec.CommandContext(limit, ctl, append(args, flags...)...)
		out, err := cmd.Output()
		var exit *exec.ExitError
		if (want == "blocked" && (!errors.As(err, &exit) || exit.ExitCode() != 1)) || (want != "blocked" && err != nil) {
			t.Fatalf("unexpected command status: %v", err)
		}
		var report redisstream.HandoffReview
		if json.Unmarshal(out, &report) != nil || !report.ReadOnly || report.CutoverAuthorized || report.Decision != want || !strings.Contains(string(out), reason) {
			t.Fatalf("want %s %s, got %+v", want, reason, report)
		}
		for _, private := range []string{url, dsn, native, "cash_available", "fixture-handoff", "redis://", "postgres://", client.Options().Password} {
			if strings.Contains(string(out), private) || (exit != nil && strings.Contains(string(exit.Stderr), private)) {
				t.Fatal("sensitive data in handoff report")
			}
		}
		return report
	}

	check("blocked", "source_marker_missing")
	if v, err := client.Exists(ctx, redisstream.ProfileSourceKey).Result(); err != nil || v != 0 {
		t.Fatal("marker created by review")
	}
	if err := client.Set(ctx, redisstream.ProfileSourceKey, "test:fixture-handoff", 0).Err(); err != nil {
		t.Fatal(err)
	}
	check("blocked", "asset_evidence_missing")
	raw := fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"reply","message_id":"history-1","action":"account.asset.query","result_type":"asset_page","status":"completed","chunk":{"is_last":true},"routing":{"env":"test","broker_id":"huaxin","gateway_id":"group","account_id":"%s"},"payload":{"account":{"account_id":"%s","cash_total":120,"cash_available":100,"net_asset":120}}}`, account, native)
	add := func(id, body string) {
		t.Helper()
		if err := client.XAdd(ctx, &redis.XAddArgs{Stream: key, ID: id, Values: map[string]any{"body": body}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	add("100-0", raw)
	check("blocked", "redis_history_without_cursor")
	repo := ledger.NewRepository(db)
	missingLast := strings.NewReplacer(`"chunk":{"is_last":true},`, "", "history-1", "no-last").Replace(raw)
	if result := redisstream.ProcessLedgerEntry(ctx, repo, key, "99-0", map[string]any{"body": missingLast}); result.Archived != 1 {
		t.Fatal("failed to seed incomplete asset")
	}
	check("blocked", "asset_account_unverified")
	result := redisstream.ProcessLedgerEntry(ctx, repo, key, "100-0", map[string]any{"body": raw})
	if result.Archived != 1 {
		t.Fatal("failed to seed archived asset")
	}
	check("blocked", "checkpoint_missing")
	if err := repo.UpsertStreamCheckpoint(ctx, ledger.StreamCheckpoint{StreamKey: key, Role: "reply", LastStreamID: "100-0", ProcessedCount: 1}); err != nil {
		t.Fatal(err)
	}
	before, err := repo.GetStreamCheckpoint(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	report := check("binding_required", "legacy")
	if len(report.Streams) != 4 || len(report.Accounts) != 1 || report.Accounts[0].AssetEntryID != "100-0" || report.Streams[0].RedisDigest == "" || report.Streams[0].RedisDigest != report.Streams[0].ArchiveDigest {
		t.Fatal("incomplete legacy review")
	}
	check("blocked", "stream_unavailable", "-verify-history")
	for _, role := range []string{"cmd.trade", "cmd.query"} {
		if err := client.XGroupCreateMkStream(ctx, prefix+":"+role, "fixture", "0-0").Err(); err != nil {
			t.Fatal(err)
		}
	}
	// Redis and PG agree at 100-0, but only PG contains 99-0.
	if r := check("blocked", "history_archive_mismatch", "-verify-history"); r.ReviewSHA256 != "" {
		t.Fatal("history gap produced a review digest")
	}
	if err := client.Del(ctx, key).Err(); err != nil {
		t.Fatal(err)
	}
	add("99-0", missingLast)
	add("100-0", raw)
	if r := check("binding_required", "review_sha256", "-verify-history"); len(r.History) != 6 || len(r.ReviewSHA256) != 64 {
		t.Fatal("incomplete full review")
	}
	writer, err := repo.AcquireStreamWriter(ctx, []string{key}, false)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer writer.Close()
		check("blocked", "writer_active")
		if err := writer.Check(ctx); err != nil {
			t.Fatal("writer interrupted", err)
		}
	}()
	write(target, strings.Replace(catalog, native, "00030001B", 1))
	check("blocked", "asset_account_unverified")
	write(target, strings.Replace(catalog, "enabled: true", "enabled: true, trading_enabled: true", 1))
	check("blocked", "account_permission_increase")
	write(target, catalog)
	write(previous, strings.Replace(legacy, "enabled: true", "enabled: false", 1))
	check("blocked", "account_permission_increase")
	write(previous, legacy+"  - {account_id: omitted, broker_id: huaxin, gateway_id: group, stream_prefix: "+prefix+"}\n")
	check("blocked", "shared_gateway_account_omitted")
	write(previous, legacy)
	if err := client.Del(ctx, key).Err(); err != nil {
		t.Fatal(err)
	}
	check("blocked", "redis_stream_missing")
	if err := client.Do(ctx, "XADD", key, "100-0", "body", raw, "body", raw).Err(); err != nil {
		t.Fatal(err)
	}
	check("blocked", "redis_anchor_missing_or_invalid")
	if err := client.Del(ctx, key).Err(); err != nil {
		t.Fatal(err)
	}
	add("100-0", raw+" ")
	check("blocked", "anchor_body_mismatch")
	add("101-0", raw)
	check("blocked", "redis_tail_differs")
	after, err := repo.GetStreamCheckpoint(ctx, key)
	if err != nil || !before.UpdatedAt.Equal(after.UpdatedAt) || after.LastStreamID != "100-0" || after.ProcessedCount != 1 || len(after.Metadata) != 0 {
		t.Fatal("review mutated the checkpoint")
	}
	if err := client.Del(ctx, key).Err(); err != nil {
		t.Fatal(err)
	}
	add("100-0", raw)
	check("binding_required", "legacy")
	store, err := repo.SecuritiesCommandStore("handoff_test")
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"command","action":"order.submit","message_id":"fixture-unconfirmed","idempotency_key":"fixture-unknown","sent_at":"2026-12-14T10:00:00+08:00","payload":{"account_id":"%s"}}`, account)
	record, created, err := store.Register(ctx, ledger.SecuritiesCommandIntent{
		Environment: "test", AccountID: account, StreamKey: prefix + ":cmd.trade", Action: "order.submit",
		MessageID: "fixture-unconfirmed", IdempotencyKey: "fixture-unknown", Body: body,
	})
	if err != nil || !created {
		t.Fatal("register fixture", err)
	}
	if err := store.Claim(ctx, record); err != nil {
		t.Fatal(err)
	}
	check("blocked", "registered_publication_unresolved")
	if got, err := store.Get(ctx, account, record.Action, record.IdempotencyKey); err != nil || got.State != "dispatch_unknown" {
		t.Fatal("review changed unknown publication", err)
	}
	if n, err := client.DBSize(ctx).Result(); err != nil || n != 4 {
		t.Fatal("unexpected Redis writes")
	}
}
