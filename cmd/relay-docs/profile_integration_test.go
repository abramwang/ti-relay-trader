package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/credentials"
	"ti-relay-trader/internal/db/migrations"
	"ti-relay-trader/internal/events"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/worker"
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
func profileRedis(t *testing.T, binary string) (string, *redis.Client, *os.Process, func() *redis.Client) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	_, port, _ := net.SplitHostPort(addr)
	token := rand.Text()
	dir := t.TempDir()
	start := func() (*redis.Client, *os.Process) {
		cmd := exec.Command(binary, "--bind", "127.0.0.1", "--port", port, "--dir", dir, "--requirepass", token,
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
		return client, cmd.Process
	}
	client, proc := start()
	return "redis://:" + token + "@" + addr + "/0", client, proc, func() *redis.Client {
		if err := client.Save(t.Context()).Err(); err != nil {
			t.Fatal(err)
		}
		if err := proc.Kill(); err != nil {
			t.Fatal(err)
		}
		waitProfile(t, "Redis port release", func() bool {
			l, err := net.Listen("tcp", addr)
			if err != nil {
				return false
			}
			l.Close()
			return true
		})
		restarted, _ := start()
		return restarted
	}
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
	if os.Getenv("RELAY_TEST_ORDER_SERIES") == "1" && os.Getenv("RELAY_TEST_ORDER_SCHEMA") == "72" {
		for len(ms) > 0 && ms[len(ms)-1].Version > 72 {
			ms = ms[:len(ms)-1]
		}
	}
	if _, err := migrations.NewRunner(db).Up(t.Context(), ms); err != nil {
		t.Fatal(err)
	}
	return dsn, db
}

func startProfile(t *testing.T, cfg config.Config, health *worker.HealthState) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- worker.RunWithOptions(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), worker.RunOptions{
			OnReady: health.MarkReady, OnUnavailable: health.MarkUnavailable,
			OnProfileProof: health.SetProfileProof,
			PublishEvents:  true,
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
		return worker.ProfileHealthCheckURL(cfg.Worker.HealthURL, string(cfg.Service.Environment), cfg.AccountProfile())(ctx) == nil
	})
	return done
}

func isolatedPGConfig(t *testing.T) *pgx.ConnConfig {
	t.Helper()
	dsn := os.Getenv("RELAY_POSITION_BASELINE_ISOLATED_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PG harness")
	}
	pg, err := pgx.ParseConfig(dsn)
	if err != nil || !strings.HasPrefix(pg.Host, "/tmp/relay-position-baseline-pg.") || pg.User != "relay_baseline_test" ||
		len(pg.Fallbacks) != 0 {
		t.Fatal("isolated local test inputs required")
	}
	return pg
}

func profileTestInputs(t *testing.T) (*pgx.ConnConfig, string) {
	t.Helper()
	binary := os.Getenv("RELAY_BASELINE_LOCAL_REDIS_SERVER")
	if binary == "" {
		t.Skip("requires an explicit local Redis binary")
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("isolated local Redis binary required")
	}
	return isolatedPGConfig(t), binary
}

func TestProfileWorkerIsolated(t *testing.T) {
	pg, binary := profileTestInputs(t)
	ctx := t.Context()
	liveURL, liveRedis, _, restartLive := profileRedis(t, binary)
	paperURL, paperRedis, paperProcess, _ := profileRedis(t, binary)
	if err := liveRedis.Set(ctx, redisstream.ProfileSourceKey, "prod:fixture-live", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := paperRedis.Set(ctx, redisstream.ProfileSourceKey, "test:fixture-paper", 0).Err(); err != nil {
		t.Fatal(err)
	}
	liveDSN, liveDB := profilePG(t, pg, "scope_live")
	paperDSN, paperDB := profilePG(t, pg, "scope_paper_test")
	liveHealth := worker.NewProfileHealthState("production", "live")
	paperHealth := worker.NewProfileHealthState("test", "paper")
	liveServer := httptest.NewServer(liveHealth.Handler())
	paperServer := httptest.NewServer(paperHealth.Handler())
	t.Cleanup(liveServer.Close)
	t.Cleanup(paperServer.Close)
	liveAddr, paperAddr := liveServer.Listener.Addr().String(), paperServer.Listener.Addr().String()
	plan := fmt.Sprintf(`
redis_profiles:
  live: {source_id: fixture-live, environment: production, asset_class: securities, url: %q, database: {dsn: %q, expected_name: scope_live}, worker_health_addr: %q, credential_admin_token_env: RELAY_LIVE_CREDENTIAL_ADMIN_TOKEN}
  paper: {source_id: fixture-paper, environment: test, asset_class: securities, url: %q, database: {dsn: %q, expected_name: scope_paper_test}, worker_health_addr: %q, credential_admin_token_env: RELAY_PAPER_CREDENTIAL_ADMIN_TOKEN}
accounts:
  - {account_id: "900001", broker_account_id: "070001A", environment: production, asset_class: securities, broker_id: huaxin, gateway_id: shared, redis_profile: live, enabled: true, trading_enabled: true, performance_enabled: true}
  - {account_id: "900003", environment: production, asset_class: securities, broker_id: huaxin, gateway_id: shared, redis_profile: live, enabled: false}
  - {account_id: "900004", environment: production, asset_class: securities, broker_id: huaxin, gateway_id: shared, redis_profile: live, enabled: true, trading_enabled: false}
  - {account_id: "900002", environment: test, asset_class: securities, broker_id: huaxin, gateway_id: shared, redis_profile: paper, enabled: true, trading_enabled: true}
`, liveURL, liveDSN, liveAddr, paperURL, paperDSN, paperAddr)
	routes, err := config.DecodeAccountRoutes(strings.NewReader(plan))
	if err != nil {
		t.Fatal(err)
	}
	live, err := routes.SecuritiesWorkerConfig("live", liveAddr)
	if err != nil {
		t.Fatal(err)
	}
	paper, err := routes.SecuritiesWorkerConfig("paper", paperAddr)
	if err != nil {
		t.Fatal(err)
	}
	liveDone := startProfile(t, live, liveHealth)
	paperDone := startProfile(t, paper, paperHealth)
	liveToken, paperToken := rand.Text()+rand.Text(), rand.Text()+rand.Text()
	t.Setenv("RELAY_LIVE_CREDENTIAL_ADMIN_TOKEN", liveToken)
	t.Setenv("RELAY_PAPER_CREDENTIAL_ADMIN_TOKEN", paperToken)
	t.Setenv(credentials.ProdKeyIDEnv, "live-test-key")
	t.Setenv(credentials.TestKeyIDEnv, "paper-test-key")
	t.Setenv(credentials.ProdKeyHexEnv, strings.Repeat("a1", 32))
	t.Setenv(credentials.TestKeyHexEnv, strings.Repeat("b2", 32))
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler, cleanup, err := buildSecuritiesProfiles(routes, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	call := profileRequest(t, handler)
	t.Run("account discovery is production-only unless requested", func(t *testing.T) {
		for _, row := range []struct {
			db        *sql.DB
			id, alias string
		}{
			{liveDB, "900001", "live-alias"},
			{paperDB, "900002", "paper-alias"},
		} {
			if err := ledger.NewRepository(row.db).UpsertAccountAlias(ctx, row.id, "huaxin", row.alias); err != nil {
				t.Fatal(err)
			}
		}
		defaults := call("GET", "/v1/accounts", "", "", 200)
		if !strings.Contains(defaults, "live-alias") || !strings.Contains(defaults, "900003") ||
			!strings.Contains(defaults, `"performance_enabled":true`) || strings.Contains(defaults, "900002") ||
			strings.Contains(defaults, "070001A") || strings.Contains(defaults, `"trading_enabled":true`) {
			t.Fatal("unexpected unfiltered accounts", defaults)
		}
		paperOnly := call("GET", "/v1/accounts?environment=test", "", "", 200)
		if !strings.Contains(paperOnly, "paper-alias") || strings.Contains(paperOnly, "900001") ||
			!strings.Contains(paperOnly, `"performance_enabled":false`) {
			t.Fatal("unexpected paper accounts", paperOnly)
		}
		all := call("GET", "/v1/accounts?environment=all", "", "", 200)
		if !strings.Contains(all, "live-alias") || !strings.Contains(all, "paper-alias") {
			t.Fatal("missing explicit selection", all)
		}
		call("GET", "/v1/accounts/900001/asset?environment=test", "", "", 400)
	})
	call("GET", "/v1/accounts/070001A/asset", "", "", 404)
	t.Run("same Redis with different account mapping", func(t *testing.T) {
		other, err := config.DecodeAccountRoutes(strings.NewReader(strings.Replace(plan, "070001A", "070001B", 1)))
		if err != nil {
			t.Fatal(err)
		}
		h, closeProfiles, err := buildSecuritiesProfiles(other, logger)
		if err != nil {
			t.Fatal(err)
		}
		defer closeProfiles()
		profileRequest(t, h)("POST", "/v1/accounts/900001/asset/refresh", "", "", 503)
	})
	t.Run("same marker on another Redis does not match worker", func(t *testing.T) {
		otherURL, other, _, _ := profileRedis(t, binary)
		alternate, err := config.DecodeAccountRoutes(strings.NewReader(strings.Replace(plan, liveURL, otherURL, 1)))
		if err != nil {
			t.Fatal(err)
		}
		h, closeProfiles, err := buildSecuritiesProfiles(alternate, logger)
		if err != nil {
			t.Fatal(err)
		}
		defer closeProfiles()
		check := profileRequest(t, h)
		for _, id := range []string{"", "test:fixture-live", "prod:fixture-live"} {
			if id != "" {
				if err := other.Set(t.Context(), redisstream.ProfileSourceKey, id, 0).Err(); err != nil {
					t.Fatal(err)
				}
			}
			check("POST", "/v1/accounts/900001/asset/refresh", "", "", 503)
			check("GET", "/v1/admin/credentials?account_id=900001", "", liveToken, 503)
			check("GET", "/v1/operations/status?account_id=900001", "", "", 503)
			check("GET", "/v1/accounts/900001/readiness", "", "", 503)
		}
		if n, err := other.XLen(t.Context(), "relay:prod:v1:huaxin:shared:cmd.query").Result(); err != nil || n != 0 {
			t.Fatal("misdirected query", n, err)
		}
	})
	call("POST", "/v1/accounts/900001/asset/refresh", "", "", 202)
	call("POST", "/v1/accounts/900002/asset/refresh", "", "", 202)
	var tradingEnabled bool
	if err := paperDB.QueryRowContext(ctx, "SELECT trading_enabled FROM accounts WHERE account_id='900002'").Scan(&tradingEnabled); err != nil || tradingEnabled {
		t.Fatal("standalone refresh imported trading permission", tradingEnabled, err)
	}
	for _, pair := range []struct {
		client *redis.Client
		cfg    config.Config
		other  config.Config
	}{
		{liveRedis, live, paper}, {paperRedis, paper, live},
	} {
		if pair.client.XLen(ctx, pair.cfg.Accounts[0].StreamPrefix+":cmd.query").Val() != 1 ||
			pair.client.XLen(ctx, pair.other.Accounts[0].StreamPrefix+":cmd.query").Val() != 0 {
			t.Fatal("query published to wrong instance")
		}
	}
	verifyProfileCredentials(t, call, liveToken, paperToken, liveRedis, paperRedis, liveDB, paperDB)
	t.Run("missing key disables only its credential manager", func(t *testing.T) {
		t.Setenv(credentials.TestKeyHexEnv, "")
		t.Setenv(credentials.AdminTokenEnv, rand.Text()+rand.Text())
		h, closeProfiles, err := buildSecuritiesProfiles(routes, logger)
		if err != nil {
			t.Fatal(err)
		}
		defer closeProfiles()
		check := profileRequest(t, h)
		check("GET", "/v1/admin/credentials?account_id=900002", "", paperToken, 403)
		check("GET", "/v1/admin/credentials?account_id=900001", "", os.Getenv(credentials.AdminTokenEnv), 403)
		check("GET", "/v1/admin/credentials?account_id=900001", "", liveToken, 200)
	})
	verifyProfileOrders(t, call, liveRedis, paperRedis)
	emit := func(client *redis.Client, key, env, account, id string) {
		t.Helper()
		body := fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"reply","message_id":"reply-%s","action":"account.asset.query","result_type":"asset_page","status":"completed","chunk":{"is_last":true},"produced_at":"2026-12-14T10:00:00+08:00","routing":{"env":"%s","broker_id":"huaxin","gateway_id":"shared","account_id":"%s"},"payload":{"account":{"account_id":"%s","cash_total":12,"cash_available":10,"net_asset":12}}}`, id, env, account, account)
		body = strings.Replace(body, `"account":{"account_id":"900001"`, `"account":{"account_id":"070001A"`, 1)
		body = " " + body + "\n"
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
	call("GET", performancePath+"scope", "", "", 503)
	streams := httptest.NewServer(handler)
	t.Cleanup(streams.Close)
	liveEvent := profileSSE(t, streams, "900001", "")
	paperEvent := profileSSE(t, streams, "900002", "")
	emit(liveRedis, liveKey, "prod", "900001", "1-0")
	emit(paperRedis, paperKey, "test", "900002", "1-0")
	cursor := liveEvent(events.TypeAssetChanged, liveKey, "1-0")
	paperEvent(events.TypeAssetChanged, paperKey, "1-0")
	profileSSE(t, streams, "900002", cursor)(events.TypeGap, "", "")
	// Only the isolated paper listener is disconnected, not its worker.
	var terminated bool
	if err := paperDB.QueryRowContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE datname=current_database() AND state='idle' AND query=$1`, "LISTEN "+events.PostgresChannel).Scan(&terminated); err != nil || !terminated {
		t.Fatal("failed to interrupt isolated paper listener", err)
	}
	paperEvent(events.TypeGap, "", "")
	paperEvent(events.TypeGap, "", "")
	waitProfile(t, "independent checkpoints", func() bool { return checkpoint(liveDB, liveKey) == "1-0" && checkpoint(paperDB, paperKey) == "1-0" })
	var raw string
	if err := liveDB.QueryRowContext(ctx, "SELECT body_text FROM raw_stream_messages WHERE stream_key=$1 AND stream_id='1-0'", liveKey).Scan(&raw); err != nil || !strings.Contains(raw, `"account":{"account_id":"070001A"`) || !strings.HasPrefix(raw, " ") || !strings.HasSuffix(raw, "\n") {
		t.Fatal("missing original broker account", err)
	}
	proof := func() string {
		rec := httptest.NewRecorder()
		liveHealth.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/readyz", nil))
		var status struct {
			Proof string `json:"profile_proof"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
			t.Fatal(err)
		}
		return status.Proof
	}
	before := proof()
	if len(before) != 64 {
		t.Fatal("ready worker missing source proof")
	}
	liveRedis = restartLive()
	waitProfile(t, "automatic rebind with retained cursor", func() bool {
		current := proof()
		return len(current) == 64 && current != before
	})
	if checkpoint(liveDB, liveKey) != "1-0" {
		t.Fatal("restart moved checkpoint")
	}
	if err := paperProcess.Kill(); err != nil {
		t.Fatal(err)
	}
	waitProfile(t, "paper Redis outage", func() bool { return worker.ProfileHealthCheckURL(paper.Worker.HealthURL, "test", "paper")(ctx) != nil })
	t.Run("production job history during paper outage", func(t *testing.T) {
		verifyProfileJobs(t, profileRequest(t, handler), liveDB, paperDB)
	})
	var performanceScope string
	t.Run("production performance during paper outage", func(t *testing.T) {
		performanceScope = verifyProfilePerformance(t, profileRequest(t, handler), plan, liveDB, paperDB)
	})
	call("GET", "/v1/operations/status?account_id=900002", "", "", 503)
	call("GET", "/v1/accounts/900002/readiness", "", "", 503)
	call("POST", "/v1/accounts/900002/asset/refresh", "", "", 503)
	call("POST", "/v1/accounts/900001/asset/refresh", "", "", 202)
	emit(liveRedis, liveKey, "prod", "900001", "2-0")
	liveEvent(events.TypeAssetChanged, liveKey, "2-0")
	profileSSE(t, streams, "900001", cursor)(events.TypeAssetChanged, liveKey, "2-0")
	waitProfile(t, "continued live delivery", func() bool { return checkpoint(liveDB, liveKey) == "2-0" })
	if worker.ProfileHealthCheckURL(live.Worker.HealthURL, "production", "live")(ctx) != nil || checkpoint(paperDB, paperKey) != "1-0" || checkpoint(liveDB, paperKey) != "" || checkpoint(paperDB, liveKey) != "" {
		t.Fatal("failed isolation across outage")
	}
	select {
	case err := <-paperDone:
		t.Fatal("temporary read failure should stay offline", err)
	default:
	}
	for db, account := range map[*sql.DB]string{liveDB: "900001", paperDB: "900002"} {
		var count int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM raw_stream_messages WHERE account_id IS DISTINCT FROM $1", account).Scan(&count); err != nil || count != 0 {
			t.Fatal("foreign account archived", count, err)
		}
		if _, err := ledger.NewRepository(db).GetLatestAsset(ctx, account); err != nil {
			t.Fatal(err)
		}
		data := call("GET", "/v1/accounts/"+account+"/asset?enrich=false", "", "", 200)
		if !strings.Contains(data, `"account_id":"`+account+`"`) {
			t.Fatal("read from wrong asset ledger")
		}
	}

	t.Run("shared heartbeat and lifecycle", func(t *testing.T) {
		verifyProfileMonitoring(t, call, liveDB, liveRedis, live.Accounts[0].StreamPrefix)
	})
	// The additional capture-only account also needs independent broker
	// evidence before the shared gateway can pass the handoff review.
	emit(liveRedis, liveKey, "prod", "900004", "2-1")
	waitProfile(t, "second live account asset", func() bool { return checkpoint(liveDB, liveKey) == "2-1" })
	// An injected checkpoint error must roll back the raw receipt as well.
	if _, err := liveDB.ExecContext(ctx, "ALTER TABLE stream_checkpoints ADD CONSTRAINT fail_third CHECK (last_stream_id <> '3-0')"); err != nil {
		t.Fatal(err)
	}
	emit(liveRedis, liveKey, "prod", "900001", "3-0")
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
	if countReplies() != 3 || checkpoint(liveDB, liveKey) != "2-1" {
		t.Fatal("incomplete batch committed")
	}
	if _, err := liveDB.ExecContext(ctx, "ALTER TABLE stream_checkpoints DROP CONSTRAINT fail_third"); err != nil {
		t.Fatal(err)
	}
	// Queue a late reply for the disabled account on the same gateway. Both
	// rows will be processed by one XREAD after the worker resumes.
	disabledEvent := profileSSE(t, streams, "900003", "")
	emit(liveRedis, liveKey, "prod", "900003", "4-0")
	listener, err := pgx.Connect(ctx, liveDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close(context.Background())
	if _, err := listener.Exec(ctx, "LISTEN "+events.PostgresChannel); err != nil {
		t.Fatal(err)
	}
	old := config.Config{Service: live.Service, Redis: live.Redis, Database: live.Database, Accounts: live.Accounts}
	t.Run("bound but occupied", func(t *testing.T) {
		startProfile(t, live, liveHealth)
		r := redisstream.ReviewProfileHandoff(t.Context(), old, live)
		if r.Decision != "blocked" || len(r.Streams) != 4 || r.Streams[0].State != "bound" || !slices.Contains(r.Streams[0].Problems, "writer_active") {
			t.Fatalf("unexpected active writer review: %+v", r)
		}
	})
	if r := redisstream.ReviewProfileHandoff(ctx, old, live); r.Decision != "binding_verified" || r.CutoverAuthorized {
		t.Fatalf("unexpected quiescent review: %+v", r)
	}
	resumed := startProfile(t, live, liveHealth)
	if countReplies() != 5 || checkpoint(liveDB, liveKey) != "4-0" {
		t.Fatal("resume did not commit the missing receipt")
	}
	liveEvent(events.TypeAssetChanged, liveKey, "3-0")
	disabledEvent(events.TypeAssetChanged, liveKey, "4-0")
	for i, id := range []string{"900001", "900003"} {
		noticeCtx, stop := context.WithTimeout(ctx, 3*time.Second)
		notice, err := listener.WaitForNotification(noticeCtx)
		stop()
		if err != nil {
			t.Fatal(err)
		}
		var n struct {
			Event events.Event `json:"event"`
		}
		if err := json.Unmarshal([]byte(notice.Payload), &n); err != nil {
			t.Fatal(err)
		}
		if n.Event.Type != events.TypeAssetChanged || len(n.Event.AccountIDs) != 1 || n.Event.AccountIDs[0] != id || n.Event.LastStreamID != fmt.Sprintf("%d-0", i+3) {
			t.Fatalf("unexpected shared gateway notification: %+v", n.Event)
		}
	}
	emit(liveRedis, liveKey, "test", "900002", "5-0")
	expectStop(resumed)
	if countReplies() != 5 || checkpoint(liveDB, liveKey) != "4-0" {
		t.Fatal("wrong-scope batch advanced")
	}
	if body := call("GET", performancePath+"scope", "", "", 200); !strings.Contains(body, performanceScope) {
		t.Fatal("shared gateway cursor movement changed ledger identity")
	}
	// Keep the same marker and stream ID, replacing only the local fixture
	// body. The untrusted source must not resume or advance the checkpoint.
	if err := liveRedis.Del(ctx, liveKey).Err(); err != nil {
		t.Fatal(err)
	}
	if err := liveRedis.XAdd(ctx, &redis.XAddArgs{Stream: liveKey, ID: "4-0", Values: map[string]any{"body": raw}}).Err(); err != nil {
		t.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if err := worker.RunWithOptions(limited, live, logger, worker.RunOptions{OnReady: func() { t.Fatal("changed anchor became ready") }}); !errors.Is(err, ledger.ErrLedgerCaptureBinding) {
		t.Fatalf("unverified anchor: %v", err)
	}
	if countReplies() != 5 || checkpoint(liveDB, liveKey) != "4-0" {
		t.Fatal("changed anchor rewrote history")
	}
	// Only archived ledger inputs are needed for these reads. No running
	// worker or live Redis calls; the committed PG checkpoint is still intact.
	t.Run("broker close from archived pages", func(t *testing.T) {
		verifyProfileBrokerClose(t, profileRequest(t, handler), liveDB, paperDB)
		verifyProfileClose(t, live, liveDB, paperDB)
	})
	t.Run("pre-open from archived pages", func(t *testing.T) {
		verifyProfileOpen(t, live, liveDB, paperDB)
	})
	t.Run("scoped performance preview", func(t *testing.T) {
		verifyProfilePreview(t, live, liveDB, performanceScope)
	})
	if _, err := liveDB.ExecContext(ctx, `UPDATE stream_checkpoints
		SET metadata=metadata||jsonb_build_object('profile_body_sha256',repeat('0',64)) WHERE stream_key=$1`, liveKey); err != nil {
		t.Fatal(err)
	}
	call("GET", performancePath+"scope", "", "", 503)
	if _, err := liveDB.ExecContext(ctx, "DELETE FROM stream_checkpoints WHERE stream_key=$1", liveKey); err != nil {
		t.Fatal(err)
	}
	call("GET", performancePath+"economic-nav?trade_date=20261210", "", "", 503)
	limited, cancel = context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if err := worker.RunWithOptions(limited, live, logger, worker.RunOptions{}); !errors.Is(err, ledger.ErrLedgerCaptureBinding) || checkpoint(liveDB, liveKey) != "" {
		t.Fatalf("missing checkpoint with archived receipts treated as first boot: %v", err)
	}
}

func profileSSE(t *testing.T, server *httptest.Server, account, cursor string) func(string, string, string) string {
	t.Helper()
	return accountSSE(t, server.URL, account, cursor)
}

func accountSSE(t *testing.T, base, account, cursor string) func(string, string, string) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/v1/events/stream?account_id="+account, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cursor != "" {
		req.Header.Set("Last-Event-ID", cursor)
	}
	client := &http.Client{Timeout: 40 * time.Second}
	var resp *http.Response
	waitProfile(t, "account event bridge", func() bool {
		resp, err = client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode == 200 {
			return true
		}
		resp.Body.Close()
		if resp.StatusCode != 503 {
			t.Fatal("event stream status", resp.StatusCode)
		}
		return false
	})
	t.Cleanup(func() { resp.Body.Close() })
	scan := bufio.NewScanner(resp.Body)
	next := func(kind, key, id string) string {
		t.Helper()
		for scan.Scan() {
			data, ok := strings.CutPrefix(scan.Text(), "data: ")
			if !ok {
				continue
			}
			var e events.Event
			if json.Unmarshal([]byte(data), &e) != nil || e.Type != kind || !slices.Equal(e.AccountIDs, []string{account}) || e.Stream != key || e.LastStreamID != id {
				t.Fatalf("unexpected event for %s: %s", account, data)
			}
			if kind == events.TypeHeartbeat {
				payload, _ := e.Data.(map[string]any)
				cursor, _ := payload["current_cursor"].(string)
				return cursor
			}
			return e.ID
		}
		t.Fatalf("missing %s on %s: %v", kind, account, scan.Err())
		return ""
	}
	next(events.TypeConnected, "", "")
	return next
}

func verifyProfileMonitoring(t *testing.T, call profileCall, db *sql.DB, client *redis.Client, prefix string) {
	ctx := t.Context()
	for _, id := range []string{"900001", "900003"} {
		body := fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"heartbeat","message_id":"status-%s","produced_at":"%s","routing":{"env":"prod","broker_id":"huaxin","gateway_id":"shared","account_id":"%s"},"payload":{"state":"UP","counter_session_id":"session-%s","redis_ready":true,"broker_ready":true,"order_snapshot_ready":true,"accepting_trade_commands":true,"accepting_cancel_commands":true}}`, id, time.Now().UTC().Format(time.RFC3339Nano), id, id)
		if err := client.XAdd(ctx, &redis.XAddArgs{Stream: prefix + ":hb", Values: map[string]any{"body": body}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"/v1/operations/status?account_id=900001", "/v1/accounts/900001/readiness"} {
		status := call("GET", path, "", "", 200)
		if !strings.Contains(status, "session-900001") || !strings.Contains(status, `"order_entry_ready":false`) || strings.Contains(status, "900003") || strings.Contains(status, "checkpoint") {
			t.Fatal("wrong shared heartbeat or permission", status)
		}
	}
	if status := call("GET", "/v1/operations/status?account_id=900003", "", "", 200); !strings.Contains(status, "ACCOUNT_DISABLED") || strings.Contains(status, "session-") {
		t.Fatal(status)
	}
	record := ledger.AccountLifecycleEvent{Environment: "production", AccountID: "900001", EventID: "pause", EffectiveDate: "2026-01-01", Action: "trading_paused", Reason: "fixture", EvidenceRef: "local", RecordedBy: "test"}
	if err := ledger.NewRepository(db).RecordAccountLifecycleEvent(ctx, record); err != nil {
		t.Fatal(err)
	}
	if s := call("GET", "/v1/accounts/900001/performance/lifecycle", "", "", 200); !strings.Contains(s, "trading_paused") {
		t.Fatal(s)
	}
	for _, id := range []string{"900002", "900003"} {
		if s := call("GET", "/v1/accounts/"+id+"/performance/lifecycle", "", "", 200); !strings.Contains(s, `"events":[]`) {
			t.Fatal(s)
		}
	}
	if s := call("GET", "/v1/operations/status?account_id=900001", "", "", 200); !strings.Contains(s, "trading_paused") || strings.Contains(s, "session-") {
		t.Fatal(s)
	}
}

type profileCall func(method, path, body, token string, want int) string

func profileRequest(t *testing.T, handler http.Handler) profileCall {
	return func(method, path, body, token string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Request-ID", "same-key")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, out.Code, want, out.Body.String())
		}
		return out.Body.String()
	}
}

func verifyProfileCredentials(t *testing.T, call profileCall, liveToken, paperToken string, live, paper *redis.Client, liveDB, paperDB *sql.DB) {
	t.Helper()
	ctx := t.Context()
	for _, c := range []struct {
		account, env, token, wrong, keyID string
		client, other                     *redis.Client
		db                                *sql.DB
	}{
		{"900001", "prod", liveToken, paperToken, "live-test-key", live, paper, liveDB},
		{"900002", "test", paperToken, liveToken, "paper-test-key", paper, live, paperDB},
	} {
		body := map[string]string{"account_id": c.account, "operator": "fixture", "broker_login_user": "fixture", "broker_password": rand.Text()}
		raw, _ := json.Marshal(body)
		const rotate = "/v1/admin/credentials/rotate"
		call("POST", rotate, string(raw), c.wrong, 403)
		if c.env == "prod" {
			call("POST", rotate, string(raw), c.token, 400)
			body["confirm_account"] = c.account
			raw, _ = json.Marshal(body)
		}
		call("POST", rotate, string(raw), c.token, 201)
		resp := call("GET", "/v1/admin/credentials?account_id="+c.account, "", c.token, 200)
		if strings.Contains(resp, body["broker_password"]) || !strings.Contains(resp, c.keyID) || !strings.Contains(resp, `"decryption_verified":true`) {
			t.Fatal("wrong credential encryption context")
		}
		key, _ := credentials.CurrentKey(c.env, "huaxin", c.account)
		if c.client.Get(ctx, key).Val() != "1" || c.other.Exists(ctx, key).Val() != 0 {
			t.Fatal("wrong credential store")
		}
		var matched, foreign int
		if err := c.db.QueryRowContext(ctx, "SELECT count(*) FILTER (WHERE account_id=$1),count(*) FILTER (WHERE account_id<>$1) FROM oc_credential_audit", c.account).Scan(&matched, &foreign); err != nil || matched == 0 || foreign != 0 {
			t.Fatal("wrong credential audit ledger", err)
		}
	}
}

func verifyProfileOrders(t *testing.T, call profileCall, live, paper *redis.Client) {
	t.Helper()
	body := `{"account_id":"900002","gateway_order_id":"test-order-1","symbol":"600000","exchange":"SH","trade_side":"B","business_type":"S","price":9.67,"qty":100,"idempotency_key":"demo-key"}`
	call("POST", "/v1/orders", strings.Replace(body, "900002", "900001", 1), "", 403)
	call("POST", "/v1/orders", body, "", 403)
	call("POST", "/v1/orders/batch", `{"account_id":"900002","orders":[`+body+`]}`, "", 403)
	call("POST", "/v1/orders/test-order-1/cancel", `{"account_id":"900002","cancel_id":"c1","idempotency_key":"cancel-key"}`, "", 403)
	for env, client := range map[string]*redis.Client{"test": paper, "prod": live} {
		if n, err := client.XLen(t.Context(), "relay:"+env+":v1:huaxin:shared:cmd.trade").Result(); err != nil || n != 0 {
			t.Fatalf("%s trade stream: len=%d err=%v", env, n, err)
		}
	}
}
