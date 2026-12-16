package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/events"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/worker"
)

// Continue the already bound TEST history with a real receiver, the portal
// listener, and a synthetic OC consumer on the harness's private Redis only.
func checkTestReceiptQueries(t *testing.T, cfg config.Config, db *sql.DB, client *redis.Client) {
	ctx := t.Context()
	const prefix = "relay:test:v1:huaxin:group"
	const routing = `"routing":{"env":"test","broker_id":"huaxin","gateway_id":"group","account_id":"demo"}`
	s := redisstream.NewStreams(prefix)
	repo := ledger.NewRepository(db)
	if _, err := db.ExecContext(ctx, `UPDATE accounts SET simulated=true, tags='{"origin":"keep"}' WHERE account_id='demo'`); err != nil {
		t.Fatal(err)
	}
	health := worker.NewProfileHealthState("test", "paper")
	srv := httptest.NewServer(health.Handler())
	t.Cleanup(srv.Close)
	cfg.Worker.HealthURL = srv.URL + "/readyz"
	cfg.Worker.HealthAddr = srv.Listener.Addr().String()
	startProfile(t, cfg, health)
	verify := worker.ProfileBindingCheckURL(cfg.Worker.HealthURL, "test", "paper")
	run := func(batch, kind string, send bool, want string) redisstream.TestQueryReport {
		t.Helper()
		r := redisstream.ProbeTestQuery(ctx, cfg, "demo", batch, kind, send, verify)
		if r.State != want || r.Published != (want == "published") {
			t.Fatalf("expected %s: %+v", want, r)
		}
		return r
	}
	add := func(key, body string) string {
		t.Helper()
		id, err := client.XAdd(ctx, &redis.XAddArgs{Stream: key, Values: map[string]any{"body": body}}).Result()
		if err != nil {
			t.Fatal(err)
		}
		waitProfile(t, "checkpoint "+id, func() bool {
			cp, err := repo.GetStreamCheckpoint(ctx, key)
			return err == nil && cp.LastStreamID == id
		})
		return id
	}
	pulse := func(at time.Time) {
		t.Helper()
		add(s.HB, fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"heartbeat","message_id":"hb-%d","produced_at":%q,%s,"payload":{"state":"UP","counter_session_id":"test-session","broker_ready":true,"redis_ready":true,"accepting_trade_commands":false,"managed_account_id":"demo","pending_query_count":0}}`, at.UnixNano(), at.Format(time.RFC3339Nano), routing))
	}
	pulse(time.Now().Add(-time.Minute))
	if run("round1", "asset", true, "blocked").Problem != "gateway_not_query_ready" {
		t.Fatal("stale heartbeat not rejected")
	}
	pulse(time.Now())
	run("round1", "positions", true, "blocked")
	run("round1", "order.submit", true, "blocked")
	wrong := worker.ProfileBindingCheckURL(cfg.Worker.HealthURL, "production", "paper")
	if r := redisstream.ProbeTestQuery(ctx, cfg, "demo", "round1", "asset", true, wrong); r.Problem != "receiver_binding_unverified" {
		t.Fatal(r)
	}
	mismatch := func(ctx context.Context, _ string) error {
		return verify(ctx, strings.Repeat("1", 64))
	}
	if r := redisstream.ProbeTestQuery(ctx, cfg, "demo", "round1", "asset", true, mismatch); r.Problem != "receiver_binding_unverified" {
		t.Fatal(r)
	}
	run("round1", "asset", false, "ready")
	// Even a same-value rewrite of the marker during verification must
	// abort EXEC. Simulate this without touching a real source.
	checks := 0
	change := func(ctx context.Context, proof string) error {
		checks++
		if checks == 2 {
			if err := client.Set(ctx, redisstream.ProfileSourceKey, "test:fixture", 0).Err(); err != nil {
				t.Fatal(err)
			}
		}
		return verify(ctx, proof)
	}
	if r := redisstream.ProbeTestQuery(ctx, cfg, "demo", "race", "asset", true, change); r.Problem != "query_boundary_changed" || r.Published {
		t.Fatal(r)
	}
	if client.XLen(ctx, s.CmdQuery).Val() != 0 {
		t.Fatal("preflight published a command")
	}
	next, get := testQueryPortal(t, cfg)
	consume := func(batch, kind string) redisstream.TestQueryReport {
		t.Helper()
		var r redisstream.TestQueryReport
		if batch == "concurrent" {
			ch := make(chan redisstream.TestQueryReport, 2)
			for range 2 {
				go func() { ch <- redisstream.ProbeTestQuery(ctx, cfg, "demo", batch, kind, true, verify) }()
			}
			first, second := <-ch, <-ch
			if !first.Published {
				first, second = second, first
			}
			if first.State != "published" || !first.Published || second.Published || (second.State != "blocked" && second.State != "pending") {
				t.Fatal(first, second)
			}
			r = first
		} else {
			r = run(batch, kind, true, "published")
		}
		streams, err := client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "oc", Consumer: "owner", Streams: []string{s.CmdQuery, ">"}, Count: 1, Block: -1}).Result()
		if err != nil || len(streams) != 1 || len(streams[0].Messages) != 1 {
			t.Fatal("query not delivered", err)
		}
		m := streams[0].Messages[0]
		var cmd redisstream.CommandEnvelope
		if len(m.Values) != 1 || m.ID != r.CommandID || json.Unmarshal([]byte(m.Values["body"].(string)), &cmd) != nil ||
			cmd.Action != r.Action || cmd.MessageID != r.MessageID || cmd.RequestID != r.RequestID || cmd.Payload.(map[string]any)["account_id"] != "demo" {
			t.Fatal("unexpected query envelope")
		}
		if run(batch, kind, true, "pending").CommandID != m.ID {
			t.Fatal("request key was not reused")
		}
		return r
	}
	reply := func(r redisstream.TestQueryReport, name, status, result, payload string) string {
		t.Helper()
		return add(s.Reply, fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"reply","message_id":%q,"origin_message_id":%q,"request_id":%q,"produced_at":%q,"action":%q,"result_type":%q,"status":%q,"chunk":{"is_last":%t},%s,"payload":%s}`,
			name, r.MessageID, r.RequestID, time.Now().Format(time.RFC3339Nano), r.Action, result, status, status == "completed", routing, payload))
	}
	ack := func(r redisstream.TestQueryReport) {
		t.Helper()
		if n, e := client.XAck(ctx, s.CmdQuery, "oc", r.CommandID).Result(); e != nil || n != 1 {
			t.Fatal("fixture ACK", e)
		}
	}
	const funds = `{"account":{"account_id":"demo","cash_total":800,"cash_available":701,"net_asset":889}}`
	asset := consume("round1", "asset")
	run("round1", "positions", true, "blocked")
	run("round2", "asset", true, "blocked")
	id := reply(asset, "a1", "completed", "asset_page", funds)
	next(events.TypeAssetChanged, s.Reply, id)
	get("asset", `"cash_available":701`)
	run("round1", "positions", true, "blocked") // not yet acknowledged by OC
	ack(asset)
	if r := run("round1", "asset", true, "completed"); r.Rows == nil || *r.Rows != 1 || r.ReplyID != id {
		t.Fatal(r)
	}
	pos := consume("round1", "positions")
	id = reply(pos, "p1", "partial", "position_page", `{"items":[{"account_id":"demo","symbol":"600001","exchange":"SH","quantity":12,"sellable_qty":10}]}`)
	next(events.TypePositionsChanged, s.Reply, id)
	if run("round1", "positions", false, "pending").Rows != nil {
		t.Fatal("partial reported a complete position count")
	}
	id = reply(pos, "p2", "completed", "position_page", `{"items":[]}`)
	next(events.TypePositionsChanged, s.Reply, id)
	ack(pos)
	if r := run("round1", "positions", true, "completed"); r.Pages != 2 || r.Rows == nil || *r.Rows != 1 || r.ReplyID != id {
		t.Fatal(r)
	}
	get("positions?enrich=false", `"symbol":"600001"`)

	asset = consume("round2", "asset")
	next(events.TypeAssetChanged, s.Reply, reply(asset, "a2", "completed", "asset_page", funds))
	ack(asset)
	pos = consume("round2", "positions")
	next(events.TypePositionsChanged, s.Reply, reply(pos, "p3", "completed", "position_page", `{"items":[]}`))
	ack(pos)
	if r := run("round2", "positions", false, "completed"); r.Rows == nil || *r.Rows != 0 {
		t.Fatal(r)
	}
	get("positions?enrich=false", `"count":0`)
	var kept bool
	if err := db.QueryRowContext(ctx, `SELECT simulated AND tags->>'origin'='keep' FROM accounts WHERE account_id='demo'`).Scan(&kept); err != nil || !kept {
		t.Fatal("account settings overwritten", err)
	}
	cp, err := repo.GetStreamCheckpoint(ctx, s.Reply)
	if err != nil || cp.Metadata["last_error_stream_id"] != "3-0" || cp.Metadata["active_error"] == nil {
		t.Fatal("old business error lost", err)
	}
	if client.XLen(ctx, s.CmdTrade).Val() != 1 || client.XLen(ctx, s.CmdQuery).Val() != 4 {
		t.Fatal("unexpected dispatch count")
	}
	failed := consume("concurrent", "asset")
	reply(failed, "failure", "failed", "error_result", `{"code":"QUERY_FAILED"}`)
	ack(failed)
	run("concurrent", "asset", true, "failed")
	run("concurrent", "positions", true, "blocked")
	if client.XLen(ctx, s.CmdQuery).Val() != 5 || client.XLen(ctx, s.CmdTrade).Val() != 1 {
		t.Fatal("failed query was resent")
	}
	// A delivery without an archive, even when acknowledged, cannot be
	// bypassed by choosing a new request key.
	lost, e := client.XAdd(ctx, &redis.XAddArgs{Stream: s.CmdQuery, Values: map[string]any{"body": "{}"}}).Result()
	if e != nil {
		t.Fatal(e)
	}
	if e = client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "oc", Consumer: "owner", Streams: []string{s.CmdQuery, ">"}, Count: 1, Block: -1}).Err(); e != nil {
		t.Fatal(e)
	}
	ack(redisstream.TestQueryReport{CommandID: lost})
	if r := run("new-key", "asset", true, "blocked"); r.Problem != "history_archive_mismatch" {
		t.Fatal(r)
	}
}

func testQueryPortal(t *testing.T, cfg config.Config) (func(string, string, string) string, func(string, string)) {
	t.Helper()
	live, _ := terminalConfigs()
	portal := &portalServer{cfg: live, logger: slog.Default()}
	path := filepath.Join(t.TempDir(), "reader.yaml")
	raw := fmt.Sprintf(`service: {environment: test, mode: docs}
database: {dsn: %q, expected_name: hx_intake_test}
redis: {env: test}
accounts:
  - {account_id: demo, broker_id: huaxin, gateway_id: group, enabled: true, stream_prefix: "relay:test:v1:huaxin:group"}
`, cfg.Database.DSN)
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	cleanup, err := portal.bindTerminalLedger(mux, path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	read := func(key, want string) {
		t.Helper()
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, httptest.NewRequest("GET", terminalLedgerPrefix+"/v1/accounts/demo/"+key, nil))
		if out.Code != 200 || !strings.Contains(out.Body.String(), want) {
			t.Fatalf("terminal %s: %d %s", key, out.Code, out.Body.String())
		}
	}
	return accountSSE(t, server.URL+terminalLedgerPrefix, "demo", ""), read
}
