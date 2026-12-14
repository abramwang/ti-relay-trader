package main

import (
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
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/credentials"
	"ti-relay-trader/internal/db/migrations"
	"ti-relay-trader/internal/ledger"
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

func startProfile(t *testing.T, cfg config.Config, health *worker.HealthState) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- worker.RunWithOptions(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), worker.RunOptions{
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
		return worker.ProfileHealthCheckURL(cfg.Worker.HealthURL, string(cfg.Service.Environment), cfg.AccountProfile())(ctx) == nil
	})
	return done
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
	liveHealth := worker.NewProfileHealthState("production", "live")
	paperHealth := worker.NewProfileHealthState("test", "paper")
	liveServer := httptest.NewServer(liveHealth.Handler())
	paperServer := httptest.NewServer(paperHealth.Handler())
	t.Cleanup(liveServer.Close)
	t.Cleanup(paperServer.Close)
	liveAddr, paperAddr := liveServer.Listener.Addr().String(), paperServer.Listener.Addr().String()
	plan := fmt.Sprintf(`
redis_profiles:
  live: {environment: production, asset_class: securities, url: %q, database: {dsn: %q, expected_name: scope_live}, worker_health_addr: %q, credential_admin_token_env: RELAY_LIVE_CREDENTIAL_ADMIN_TOKEN}
  paper: {environment: test, asset_class: securities, url: %q, database: {dsn: %q, expected_name: scope_paper_test}, worker_health_addr: %q, credential_admin_token_env: RELAY_PAPER_CREDENTIAL_ADMIN_TOKEN}
accounts:
  - {account_id: "900001", environment: production, asset_class: securities, broker_id: huaxin, gateway_id: shared, redis_profile: live, enabled: true, trading_enabled: true}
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
	call("POST", "/v1/accounts/900001/asset/refresh", "", "", 202)
	call("POST", "/v1/accounts/900002/asset/refresh", "", "", 202)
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
	emit(liveRedis, liveKey, "prod", "900001", "1-0")
	emit(paperRedis, paperKey, "test", "900002", "1-0")
	waitProfile(t, "independent checkpoints", func() bool { return checkpoint(liveDB, liveKey) == "1-0" && checkpoint(paperDB, paperKey) == "1-0" })
	if err := paperProcess.Kill(); err != nil {
		t.Fatal(err)
	}
	waitProfile(t, "paper Redis outage", func() bool { return worker.ProfileHealthCheckURL(paper.Worker.HealthURL, "test", "paper")(ctx) != nil })
	call("POST", "/v1/accounts/900002/asset/refresh", "", "", 503)
	call("POST", "/v1/accounts/900001/asset/refresh", "", "", 202)
	emit(liveRedis, liveKey, "prod", "900001", "2-0")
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
	if countReplies() != 2 || checkpoint(liveDB, liveKey) != "2-0" {
		t.Fatal("incomplete batch committed")
	}
	if _, err := liveDB.ExecContext(ctx, "ALTER TABLE stream_checkpoints DROP CONSTRAINT fail_third"); err != nil {
		t.Fatal(err)
	}
	resumed := startProfile(t, live, liveHealth)
	if countReplies() != 3 || checkpoint(liveDB, liveKey) != "3-0" {
		t.Fatal("resume did not commit the missing receipt")
	}
	emit(liveRedis, liveKey, "test", "900002", "4-0")
	expectStop(resumed)
	if countReplies() != 3 || checkpoint(liveDB, liveKey) != "3-0" {
		t.Fatal("wrong-scope batch advanced")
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
	call("POST", "/v1/orders", body, "", 202)
	call("POST", "/v1/orders", body, "", 200)
	call("POST", "/v1/orders", strings.Replace(body, "9.67", "9.68", 1), "", 409)
	if paper.XLen(t.Context(), "relay:test:v1:huaxin:shared:cmd.trade").Val() != 1 ||
		live.XLen(t.Context(), "relay:prod:v1:huaxin:shared:cmd.trade").Val() != 0 {
		t.Fatal("trade routed twice or to wrong instance")
	}
}
