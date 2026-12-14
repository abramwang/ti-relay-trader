package worker

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/db/migrations"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
)

func waitProfile(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

// Never accept a Redis URL from the environment. Only use a local subprocess
// on loopback, with a fresh credential and a verified PID before any writes.
func profileRedis(t *testing.T, binary string) (string, *redis.Client, *os.Process) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	_, port, _ := net.SplitHostPort(addr)
	token := rand.Text()
	cmd := exec.Command(binary, "--bind", "127.0.0.1", "--port", port, "--dir", t.TempDir(), "--requirepass", token,
		"--save", "", "--appendonly", "no", "--daemonize", "no")
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(&redis.Options{Addr: addr, Password: token, MaxRetries: -1})
	t.Cleanup(func() {
		client.Close()
		cmd.Process.Kill()
		cmd.Wait()
	})
	waitProfile(t, "temporary Redis", func() bool {
		info, err := client.Info(t.Context(), "server").Result()
		return err == nil && strings.Contains(info, fmt.Sprintf("process_id:%d\r\n", cmd.Process.Pid))
	})
	return "redis://:" + token + "@" + addr + "/0", client, cmd.Process
}

func profilePG(t *testing.T, pg *pgx.ConnConfig, name string) (string, *sql.DB) {
	t.Helper()
	admin := stdlib.OpenDB(*pg)
	defer admin.Close()
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	dsn := fmt.Sprintf("postgres://relay_baseline_test@localhost:%d/%s?host=%s&sslmode=disable", pg.Port, name, url.QueryEscape(pg.Host))
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ms, err := migrations.LoadDir("../../migrations/postgres")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrations.NewRunner(db).Up(t.Context(), ms); err != nil {
		t.Fatal(err)
	}
	return dsn, db
}

func startProfile(t *testing.T, cfg config.Config) (*HealthState, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	health := NewProfileHealthState(string(cfg.Service.Environment), cfg.AccountProfile())
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- RunWithOptions(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), RunOptions{
			OnReady: health.MarkReady, OnUnavailable: health.MarkUnavailable,
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			t.Error("worker failed to stop")
		}
	})
	waitProfile(t, "ready "+cfg.AccountProfile(), func() bool {
		select {
		case err := <-done:
			t.Fatalf("unexpected startup failure: %v", err)
		default:
		}
		return health.status.Load() == ready
	})
	return health, done
}

func TestProfileWorkerIsolated(t *testing.T) {
	dsn, binary := os.Getenv("RELAY_POSITION_BASELINE_ISOLATED_DATABASE_URL"), os.Getenv("RELAY_BASELINE_LOCAL_REDIS_SERVER")
	if dsn == "" || binary == "" {
		t.Skip("requires isolated PG harness and an explicit local Redis binary")
	}
	pg, err := pgx.ParseConfig(dsn)
	if err != nil || !strings.HasPrefix(pg.Host, "/tmp/relay-position-baseline-pg.") || pg.User != "relay_baseline_test" ||
		len(pg.Fallbacks) != 0 || !filepath.IsAbs(binary) {
		t.Fatal("isolated local test inputs required")
	}
	ctx := t.Context()
	liveURL, liveRedis, _ := profileRedis(t, binary)
	paperURL, paperRedis, paperProcess := profileRedis(t, binary)
	liveDSN, liveDB := profilePG(t, pg, "scope_live")
	paperDSN, paperDB := profilePG(t, pg, "scope_paper_test")
	plan := fmt.Sprintf(`
redis_profiles:
  live: {environment: production, asset_class: securities, url: %q, database: {dsn: %q, expected_name: scope_live}}
  paper: {environment: test, asset_class: securities, url: %q, database: {dsn: %q, expected_name: scope_paper_test}}
accounts:
  - {account_id: A, environment: production, asset_class: securities, broker_id: huaxin, gateway_id: shared, redis_profile: live, enabled: true}
  - {account_id: B, environment: test, asset_class: securities, broker_id: huaxin, gateway_id: shared, redis_profile: paper, enabled: true}
`, liveURL, liveDSN, paperURL, paperDSN)
	routes, err := config.DecodeAccountRoutes(strings.NewReader(plan))
	if err != nil {
		t.Fatal(err)
	}
	live, err := routes.SecuritiesWorkerConfig("live", "127.0.0.1:19002")
	if err != nil {
		t.Fatal(err)
	}
	paper, err := routes.SecuritiesWorkerConfig("paper", "127.0.0.1:19003")
	if err != nil {
		t.Fatal(err)
	}
	liveHealth, liveDone := startProfile(t, live)
	paperHealth, paperDone := startProfile(t, paper)
	publish := func(cfg config.Config, db *sql.DB, client *redis.Client, other string) {
		t.Helper()
		publisher, err := redisstream.OpenRedisCommandPublisher(cfg.Redis)
		if err != nil {
			t.Fatal(err)
		}
		defer publisher.Close()
		service, err := orderflow.New(orderflow.Options{Config: cfg, Ledger: ledger.NewRepository(db), Publisher: publisher})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.RefreshAsset(ctx, other, orderflow.RefreshOptions{}); !errors.Is(err, orderflow.ErrRouteNotFound) {
			t.Fatal("wrong account accepted", err)
		}
		a := cfg.Accounts[0]
		r, err := service.RefreshAsset(ctx, a.AccountID, orderflow.RefreshOptions{RequestID: "same-key"})
		if err != nil || r.StreamKey != a.StreamPrefix+":cmd.query" || client.XLen(ctx, r.StreamKey).Val() != 1 {
			t.Fatal("scoped query", err)
		}
	}
	publish(live, liveDB, liveRedis, "B")
	publish(paper, paperDB, paperRedis, "A")
	emit := func(client *redis.Client, key, env, account, id string) {
		t.Helper()
		body := fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"reply","message_id":"reply-%s","action":"account.asset.query","result_type":"asset_page","status":"completed","produced_at":"2026-12-14T10:00:00+08:00","routing":{"env":"%s","broker_id":"huaxin","gateway_id":"shared","account_id":"%s"},"payload":{"account":{"account_id":"%s","cash_total":12,"cash_available":10,"net_asset":12}}}`, id, env, account, account)
		if err := client.XAdd(ctx, &redis.XAddArgs{Stream: key, ID: id, Values: map[string]any{"body": body}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	checkpoint := func(db *sql.DB, key string) string {
		t.Helper()
		cp, err := ledger.NewRepository(db).GetStreamCheckpoint(ctx, key)
		if err != nil && !errors.Is(err, ledger.ErrStreamCheckpointNotFound) {
			t.Fatal(err)
		}
		return cp.LastStreamID
	}
	liveKey, paperKey := live.Accounts[0].StreamPrefix+":reply", paper.Accounts[0].StreamPrefix+":reply"
	emit(liveRedis, liveKey, "prod", "A", "1-0")
	emit(paperRedis, paperKey, "test", "B", "1-0")
	waitProfile(t, "independent checkpoints", func() bool { return checkpoint(liveDB, liveKey) == "1-0" && checkpoint(paperDB, paperKey) == "1-0" })
	if err := paperProcess.Kill(); err != nil {
		t.Fatal(err)
	}
	waitProfile(t, "paper Redis outage", func() bool { return paperHealth.status.Load() == unavailable })
	emit(liveRedis, liveKey, "prod", "A", "2-0")
	waitProfile(t, "continued live delivery", func() bool { return checkpoint(liveDB, liveKey) == "2-0" })
	if liveHealth.status.Load() != ready || checkpoint(paperDB, paperKey) != "1-0" || checkpoint(liveDB, paperKey) != "" || checkpoint(paperDB, liveKey) != "" {
		t.Fatal("failed isolation across outage")
	}
	select {
	case err := <-paperDone:
		t.Fatal("temporary read failure should stay offline", err)
	default:
	}
	for db, account := range map[*sql.DB]string{liveDB: "A", paperDB: "B"} {
		var count int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM raw_stream_messages WHERE account_id IS DISTINCT FROM $1", account).Scan(&count); err != nil || count != 0 {
			t.Fatal("foreign account archived", count, err)
		}
		if _, err := ledger.NewRepository(db).GetLatestAsset(ctx, account); err != nil {
			t.Fatal(err)
		}
	}

	// An injected checkpoint error must roll back the raw receipt as well.
	if _, err := liveDB.ExecContext(ctx, "ALTER TABLE stream_checkpoints ADD CONSTRAINT fail_third CHECK (last_stream_id <> '3-0')"); err != nil {
		t.Fatal(err)
	}
	emit(liveRedis, liveKey, "prod", "A", "3-0")
	expectStop := func(done <-chan error) {
		t.Helper()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("expected fail-closed stop")
			}
		case <-time.After(8 * time.Second):
			t.Fatal("worker did not stop")
		}
	}
	expectStop(liveDone)
	countReplies := func() int {
		t.Helper()
		var n int
		if err := liveDB.QueryRowContext(ctx, "SELECT count(*) FROM raw_stream_messages WHERE stream_key=$1", liveKey).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if countReplies() != 2 || checkpoint(liveDB, liveKey) != "2-0" {
		t.Fatal("incomplete batch committed")
	}
	if _, err := liveDB.ExecContext(ctx, "ALTER TABLE stream_checkpoints DROP CONSTRAINT fail_third"); err != nil {
		t.Fatal(err)
	}
	_, resumed := startProfile(t, live)
	if countReplies() != 3 || checkpoint(liveDB, liveKey) != "3-0" {
		t.Fatal("resume did not commit the missing receipt")
	}
	emit(liveRedis, liveKey, "test", "B", "4-0")
	expectStop(resumed)
	if countReplies() != 3 || checkpoint(liveDB, liveKey) != "3-0" {
		t.Fatal("wrong-scope batch advanced")
	}
}
