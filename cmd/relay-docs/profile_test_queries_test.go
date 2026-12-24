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
	"ti-relay-trader/internal/huaxin/testfixture"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/terminalquery"
	"ti-relay-trader/internal/worker"
)

func TestHuaxinTrialIsolatedFirstQuery(t *testing.T) {
	pg, binary := profileTestInputs(t)
	ctx := t.Context()
	url, client, _, _ := profileRedis(t, binary)
	dsn, db := profilePG(t, pg, "new_account_test")
	if err := client.Set(ctx, redisstream.ProfileSourceKey, "test:fixture", 0).Err(); err != nil {
		t.Fatal(err)
	}
	type account struct {
		cfg     config.Config
		streams redisstream.Streams
		verify  func(context.Context, string) error
	}
	senderFiles := make(map[string]string)
	start := func(id string, counter bool) account {
		profile := "p" + id
		health := worker.NewProfileHealthState("test", profile)
		srv := httptest.NewServer(health.Handler())
		t.Cleanup(srv.Close)
		catalog := fmt.Sprintf(`redis_profiles:
  %s: {source_id: fixture, worker_health_addr: %q, test_receive_only: true, allow_first_asset_query: true, environment: test, asset_class: securities, url: %q, database: {dsn: %q, expected_name: new_account_test}}
accounts:
  - {account_id: %q, environment: test, asset_class: securities, broker_id: huaxin, gateway_id: %q, redis_profile: %s, enabled: true, counter_trade_date: %t, daily_snapshots_enabled: %t}
`, profile, srv.Listener.Addr().String(), url, dsn, id, id, profile, counter, !counter)
		senderFiles[id] = testfixture.PrivateFile(t, strings.NewReplacer(
			"test_receive_only: true, allow_first_asset_query: true", "test_receive_only: false",
			"daily_snapshots_enabled: true", "trading_enabled: true").Replace(catalog))
		r, e := config.DecodeAccountRoutes(strings.NewReader(catalog))
		if e != nil {
			t.Fatal(e)
		}
		cfg, e := r.SecuritiesReviewConfig(profile)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = db.ExecContext(ctx, "INSERT INTO accounts(account_id,broker_id,enabled,trading_enabled) VALUES($1,'huaxin',true,false)", id); e != nil {
			t.Fatal(e)
		}
		s := redisstream.NewStreams(cfg.Accounts[0].StreamPrefix)
		for _, k := range []string{s.CmdTrade, s.CmdQuery} {
			if err := client.XGroupCreateMkStream(ctx, k, "oc", "0-0").Err(); err != nil {
				t.Fatal(err)
			}
		}
		startProfile(t, cfg, health)
		date := "20261218"
		if counter {
			date = "20460816"
		}
		body := fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"heartbeat","message_id":"hb-%s","produced_at":%q,
			"routing":{"env":"test","broker_id":"huaxin","gateway_id":%q,"account_id":%q},"trade_date":%q,
			"payload":{"state":"UP","state_text":"running","counter_session_id":%q,"trade_date":%q,"broker_ready":true,"redis_ready":true,
			"order_snapshot_ready":true,"accepting_trade_commands":true,"accepting_cancel_commands":true,
			"credential_status":"loaded","credential_version":1,"credential_source":"relay_redis_encrypted","credential_key_id":"local",
			"managed_account_id":%q,"pending_query_count":0}}`, id, time.Now().Format(time.RFC3339Nano), id, id, date, "s"+id, date, id)
		entry, e := client.XAdd(ctx, &redis.XAddArgs{Stream: s.HB, Values: map[string]any{"body": body}}).Result()
		if e != nil {
			t.Fatal(e)
		}
		waitProfile(t, "heartbeat "+id, func() bool {
			cp, err := ledger.NewRepository(db).GetStreamCheckpoint(ctx, s.HB)
			return err == nil && cp.LastStreamID == entry
		})
		return account{cfg, s, worker.ProfileBindingCheckURL(cfg.Worker.HealthURL, "test", profile)}
	}
	day := start("00000001", false)
	all := start("00000002", true)
	terminal := func(a account) *hxTerminal {
		h := &hxTerminal{db: db, receiver: a.cfg, account: a.cfg.Accounts[0].AccountID, cache: client, verify: a.verify}
		if err := h.openLog(filepath.Join(t.TempDir(), "terminal.log")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { h.log.Close() })
		return h
	}
	regular, anytime := terminal(day), terminal(all)
	t.Run("simulation_gateways", func(t *testing.T) {
		s := portalServer{testAccounts: []config.AccountRouteConfig{day.cfg.Accounts[0], all.cfg.Accounts[0], {AccountID: "unbound", Enabled: true}},
			controls:      map[string]*accountControls{"test/" + regular.account: {paper: regular}, "test/" + anytime.account: {paper: anytime}},
			standardReads: map[string]bool{regular.account: true}}
		mux := http.NewServeMux()
		mux.HandleFunc("GET /operations/simulation", s.handleSimulationGateways)
		call := profileRequest(t, mux)
		call("GET", "/operations/simulation?environment=production", "", "", 400)
		call("POST", "/operations/simulation", "", "", 405)
		raw := call("GET", "/operations/simulation", "", "", 200)
		var response struct {
			Data struct{ Gateways []simulationGateway }
		}
		if json.Unmarshal([]byte(raw), &response) != nil || len(response.Data.Gateways) != 3 || strings.Contains(raw, "credential") || strings.Contains(raw, "redis://") {
			t.Fatal("unexpected simulation gateway response")
		}
		rows := response.Data.Gateways
		if !rows[0].Daily || rows[1].Daily || rows[0].TradeDate != "2026-12-18" || rows[1].TradeDate != "2046-08-16" ||
			rows[0].Session != "s"+regular.account || rows[1].Session != "s"+anytime.account ||
			rows[0].Status != "online" || rows[1].Status != "online" || rows[2].Status != "unavailable" || rows[2].Broker != nil {
			t.Fatal("simulation accounts not isolated", rows)
		}
		if client.XLen(ctx, day.streams.CmdQuery).Val() != 0 || client.XLen(ctx, all.streams.CmdQuery).Val() != 0 || len(regular.records)+len(anytime.records) != 0 {
			t.Fatal("monitor touched account controls")
		}
	})
	check := func(h *hxTerminal, date, problem string) {
		t.Helper()
		v := h.snapshot(ctx)
		if v.Day != date || v.Gateway.TradeDate != date || v.Gateway.Session != "s"+h.account || !v.Gateway.Submit ||
			!v.Gateway.Cancel || (problem == "" && v.Problem != "") || !strings.Contains(v.Problem, problem) {
			t.Fatalf("%s: day=%s gateway=%+v problem=%q", h.account, v.Day, v.Gateway, v.Problem)
		}
	}
	check(regular, "2026-12-18", "查询资券")
	check(anytime, "2046-08-16", "查询资券")
	if r := redisstream.ProbeTestQuery(ctx, day.cfg, "00000001", "initial", "positions", false, day.verify); r.Problem != "receipt_ledger_unverified" {
		t.Fatal(r)
	}
	if r := redisstream.ProbeTestQuery(ctx, all.cfg, "00000002", "initial", "asset", false, day.verify); r.Problem != "receiver_binding_unverified" {
		t.Fatal(r)
	}
	first := redisstream.ProbeTestQuery(ctx, all.cfg, "00000002", "initial", "asset", true, all.verify)
	if !first.Published {
		t.Fatal(first)
	}
	check(anytime, "2046-08-16", "等待首笔")
	if r := redisstream.ProbeTestQuery(ctx, all.cfg, "00000002", "again", "asset", true, all.verify); r.Published || r.State != "blocked" {
		t.Fatal(r)
	}
	if client.XLen(ctx, day.streams.CmdQuery).Val() != 0 || client.XLen(ctx, all.streams.CmdQuery).Val() != 1 || client.Exists(ctx, all.streams.Reply).Val() != 0 {
		t.Fatal("unexpected side effects")
	}
	// Only a real response may establish the normal reply checkpoint.
	s := all.streams
	reads, err := client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "oc", Consumer: "owner", Streams: []string{s.CmdQuery, ">"}, Count: 1, Block: -1}).Result()
	if err != nil || len(reads) != 1 || len(reads[0].Messages) != 1 || reads[0].Messages[0].ID != first.CommandID {
		t.Fatal("first command not delivered", err)
	}
	body := fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"reply","message_id":"new-asset","origin_message_id":%q,"request_id":%q,"produced_at":%q,"action":%q,"result_type":"asset_page","status":"completed","chunk":{"is_last":true},"routing":{"env":"test","broker_id":"huaxin","gateway_id":"00000002","account_id":"00000002"},"payload":{"account":{"account_id":"00000002","cash_total":800,"cash_available":701,"net_asset":889}}}`,
		first.MessageID, first.RequestID, time.Now().Format(time.RFC3339Nano), first.Action)
	entry, err := client.XAdd(ctx, &redis.XAddArgs{Stream: s.Reply, Values: map[string]any{"body": body}}).Result()
	if err != nil || client.XAck(ctx, s.CmdQuery, "oc", first.CommandID).Val() != 1 {
		t.Fatal("first reply/ACK", err)
	}
	waitProfile(t, "first reply", func() bool {
		cp, err := ledger.NewRepository(db).GetStreamCheckpoint(ctx, s.Reply)
		return err == nil && cp.LastStreamID == entry && cp.Metadata["receive_only"] == true
	})
	if r := redisstream.ProbeTestQuery(ctx, all.cfg, "00000002", "initial", "positions", false, all.verify); r.State != "ready" {
		t.Fatal(r)
	}
	check(anytime, "2046-08-16", "")
	check(regular, "2026-12-18", "查询资券")
	t.Run("query_with_active_order", func(t *testing.T) {
		checkHuaxinActiveOrderQuery(t, db, client, anytime)
	})
	t.Run("scheduled_asset_positions", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		const batch = "daily-20261218-broker_close"
		run := func(a account, b, date string, send bool) redisstream.TestRefreshReport {
			return redisstream.RefreshDayReceipts(ctx, a.cfg, a.cfg.Accounts[0].AccountID, b, date, send, a.verify)
		}
		if r := run(all, batch, "2046-08-16", true); r.Asset.Problem != "invalid_snapshot_scope" {
			t.Fatal("7x24 accepted for daily capture", r)
		}
		if r := run(day, batch, "2026-12-17", true); r.Asset.Problem != "snapshot_day_or_account_unverified" {
			t.Fatal("wrong broker day", r)
		}
		s := day.streams
		if r := run(day, batch, "2026-12-18", false); r.State != "ready" || client.XLen(ctx, s.CmdQuery).Val() != 0 {
			t.Fatal("preflight side effect or rejection", r)
		}
		send := func(b string) <-chan redisstream.TestRefreshReport {
			result := make(chan redisstream.TestRefreshReport, 1)
			go func() { result <- run(day, b, "2026-12-18", true) }()
			return result
		}
		respond := func(b, kind, result, payload string, switchDay bool) {
			t.Helper()
			rows, e := client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "oc", Consumer: "owner", Streams: []string{s.CmdQuery, ">"}, Count: 1, Block: 3 * time.Second}).Result()
			if e != nil || len(rows) != 1 || len(rows[0].Messages) != 1 {
				t.Fatal("query not delivered", kind, e)
			}
			m := rows[0].Messages[0]
			var cmd redisstream.CommandEnvelope
			if json.Unmarshal([]byte(m.Values["body"].(string)), &cmd) != nil || cmd.RequestID != "hx-"+b+"-"+kind {
				t.Fatal("unexpected command", kind)
			}
			if switchDay {
				hb, e := client.XRevRangeN(ctx, s.HB, "+", "-", 1).Result()
				if e != nil || len(hb) != 1 {
					t.Fatal(e)
				}
				raw := strings.ReplaceAll(hb[0].Values["body"].(string), "20261218", "20261221")
				raw = strings.Replace(raw, "hb-00000001", "hb-changed-day", 1)
				if err := client.XAdd(ctx, &redis.XAddArgs{Stream: s.HB, Values: map[string]any{"body": raw}}).Err(); err != nil {
					t.Fatal(err)
				}
			}
			reply := fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"reply","message_id":%q,
				"origin_message_id":%q,"request_id":%q,"action":%q,"result_type":%q,"produced_at":%q,
				"routing":{"env":"test","broker_id":"huaxin","gateway_id":"00000001","account_id":"00000001"},
				"status":"completed","chunk":{"is_last":true},"payload":%s}`, "r-"+cmd.MessageID, cmd.MessageID, cmd.RequestID, cmd.Action, result, time.Now().Format(time.RFC3339Nano), payload)
			if client.XAdd(ctx, &redis.XAddArgs{Stream: s.Reply, Values: map[string]any{"body": reply}}).Err() != nil ||
				client.XAck(ctx, s.CmdQuery, "oc", m.ID).Val() != 1 {
				t.Fatal("query reply/ACK", kind)
			}
		}
		const funds = `{"account":{"account_id":"00000001","cash_total":100,"cash_available":80,"market_value":0,"net_asset":100}}`
		done := send(batch)
		respond(batch, "asset", "asset_page", funds, false)
		respond(batch, "positions", "position_page", `{"items":[]}`, false)
		r := <-done
		if r.State != "completed" || !r.Asset.Published || r.Positions == nil || !r.Positions.Published {
			t.Fatal("missing pair", r)
		}
		archive, _, err := redisstream.ArchivedRefresh(ctx, db, day.cfg, "00000001", batch)
		if err != nil || archive.Positions.MessageID != r.Positions.MessageID || archive.Asset.MessageID != r.Asset.MessageID {
			t.Fatal("wrong archive", err)
		}
		if seen := run(day, batch, "2026-12-18", true); seen.State != "completed" || seen.Asset.Published || seen.Positions.Published {
			t.Fatal("replayed query", seen)
		}
		done = send("switch")
		respond("switch", "asset", "asset_page", funds, true)
		if r := <-done; r.State != "blocked" || r.Positions == nil || r.Positions.Problem != "snapshot_day_or_account_unverified" ||
			client.XLen(ctx, s.CmdQuery).Val() != 3 || client.XLen(ctx, s.CmdTrade).Val() != 0 {
			t.Fatal("did not stop before second leg", r, r.Positions)
		}
	})
	t.Run("standard_account_refresh", func(t *testing.T) {
		checkSecuritiesRefresh(t, terminal(start("00000003", false)), anytime)
	})
	t.Run("unified_orders", func(t *testing.T) {
		h := terminal(start("00000004", false))
		h.senderFile = senderFiles[h.account]
		checkSecuritiesOrders(t, h, anytime, nil)
	})
	t.Run("conditional_orders", func(t *testing.T) {
		h := terminal(start("00000005", false))
		h.senderFile = senderFiles[h.account]
		checkSecuritiesOrders(t, h, anytime, checkConditionalOrders)
	})
	t.Run("account_orders", func(t *testing.T) {
		h := terminal(start("00000006", false))
		h.senderFile = senderFiles[h.account]
		if os.Getenv("RELAY_TEST_DUAL_ACCOUNTS") == "1" {
			if os.Getenv("RELAY_TEST_ORDER_SERIES") != "1" {
				t.Fatal("dual account test requires the SDK series")
			}
			second := terminal(start("00000007", false))
			second.senderFile = senderFiles[second.account]
			for _, a := range []*hxTerminal{h, second} {
				pool, err := sql.Open("pgx", dsn)
				if err != nil {
					t.Fatal(err)
				}
				pool.SetMaxOpenConns(8)
				t.Cleanup(func() { pool.Close() })
				a.db = pool
			}
			checkDualSDKSeries(t, h, second)
			return
		}
		checkSecuritiesOrders(t, h, anytime, checkAccountOrders)
	})
	t.Run("indexed_query_replay", func(t *testing.T) {
		checkIndexedQueryReplay(t, db, client, start("00000000", false).streams)
	})
}

func checkIndexedQueryReplay(t *testing.T, db *sql.DB, client *redis.Client, streams redisstream.Streams) {
	raw, err := os.ReadFile("../../testdata/fixtures/huaxin_query_source_20261222.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	ctx, repo := t.Context(), ledger.NewRepository(db)
	archive := func(id, body string) {
		t.Helper()
		var cmd redisstream.CommandEnvelope
		if err := json.Unmarshal([]byte(body), &cmd); err != nil {
			t.Fatal(err)
		}
		err := repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{
			StreamRef: ledger.StreamRef{Key: streams.CmdQuery, ID: id},
			SourceRef: ledger.SourceRef{OriginMessageID: cmd.MessageID, RequestID: cmd.RequestID, CorrelationID: cmd.CorrelationID, IdempotencyKey: cmd.IdempotencyKey},
			Direction: "in", Role: "cmd.query", MessageType: "command", AccountID: "00000000", Action: cmd.Action, BodyText: body, Body: json.RawMessage(body),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	archive("1-0", lines[1])
	archive("2-0", lines[7])
	archive("3-0", strings.ReplaceAll(lines[1], "example-positions-a", "example-positions-gap"))
	archive("4-0", strings.ReplaceAll(lines[1], "example-positions-a", "example-positions-mixed"))
	receive := func(key, body string) {
		t.Helper()
		id, err := client.XAdd(ctx, &redis.XAddArgs{Stream: key, Values: map[string]any{"body": body}}).Result()
		if err != nil {
			t.Fatal(err)
		}
		waitProfile(t, "receive "+id, func() bool {
			cp, err := repo.GetStreamCheckpoint(ctx, key)
			return err == nil && cp.LastStreamID == id
		})
	}
	positions := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM positions WHERE account_id='00000000'").Scan(&n); err != nil || n != want {
			t.Fatalf("positions=%d want=%d: %v", n, want, err)
		}
	}
	receive(streams.HB, lines[0])
	receive(streams.Reply, lines[2])
	receive(streams.Reply, lines[3])
	positions(0)
	receive(streams.Reply, lines[4])
	positions(2)
	// A correct page number and origin do not excuse a foreign correlation,
	// request or intent. An invalid empty page must not erase positions.
	for i, field := range []string{"correlation_id", "request_id", "idempotency_key"} {
		origin := "foreign-" + field
		command := strings.ReplaceAll(lines[7], "example-positions-b", origin)
		archive(fmt.Sprintf("%d-0", 5+i), command)
		var reply map[string]any
		if err := json.Unmarshal([]byte(lines[8]), &reply); err != nil {
			t.Fatal(err)
		}
		reply["origin_message_id"], reply["message_id"] = origin, "reply-"+origin
		reply["correlation_id"], reply["request_id"], reply["idempotency_key"] = origin, origin+"-request", origin+"-intent"
		reply[field] = "another-query"
		body, err := json.Marshal(reply)
		if err != nil {
			t.Fatal(err)
		}
		receive(streams.Reply, string(body))
		if s, err := repo.GetCommandStatus(ctx, origin); err != nil || s.Success || !s.Contradictory || s.QueryPageProblem != "reply_command_unverified" {
			t.Fatal("foreign query identity accepted", field, s, err)
		}
		positions(2)
	}
	receive(streams.HB, lines[5])
	receive(streams.HB, lines[6])
	receive(streams.Reply, lines[8])
	positions(0)
	for _, body := range lines[2:5] {
		receive(streams.Reply, body)
		positions(0)
	}
	var physical int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM raw_stream_messages WHERE stream_key=$1 AND origin_message_id='example-positions-a'", streams.Reply).Scan(&physical); err != nil || physical != 6 {
		t.Fatal(physical, err)
	}
	status, err := repo.GetCommandStatus(ctx, "example-positions-a")
	if err != nil || !status.Success || status.ReplyCount != 3 || status.TerminalCount != 1 {
		t.Fatal("duplicate changed logical status", status, err)
	}
	receive(streams.Reply, strings.Replace(lines[2], `"quantity":100`, `"quantity":101`, 1))
	positions(0)
	if s, err := repo.GetCommandStatus(ctx, "example-positions-a"); err != nil || s.Success || !s.Contradictory {
		t.Fatal("conflicting replay accepted", s, err)
	}
	// A terminal page alone cannot turn a missing middle page into an empty portfolio.
	for _, i := range []int{2, 4} {
		receive(streams.Reply, strings.ReplaceAll(lines[i], "example-positions-a", "example-positions-gap"))
	}
	positions(0)
	if s, err := repo.GetCommandStatus(ctx, "example-positions-gap"); err != nil || s.Success || !s.Contradictory || s.QueryPageProblem != "page_index_conflict" {
		t.Fatal("gap accepted", s, err)
	}
	for _, line := range lines[2:5] {
		mixed := strings.ReplaceAll(line, "example-positions-a", "example-positions-mixed")
		receive(streams.Reply, strings.Replace(mixed, `"index":1,`, "", 1))
		positions(0)
	}
	if s, err := repo.GetCommandStatus(ctx, "example-positions-mixed"); err != nil || s.Success || !s.Contradictory {
		t.Fatal("mixed page numbering accepted", s, err)
	}
}

func checkHuaxinActiveOrderQuery(t *testing.T, db *sql.DB, client *redis.Client, terminal *hxTerminal) {
	ctx, repo := t.Context(), ledger.NewRepository(db)
	cfg, verify := terminal.receiver, terminal.verify
	account := cfg.Accounts[0].AccountID
	s := redisstream.NewStreams(cfg.Accounts[0].StreamPrefix)
	common := fmt.Sprintf(`"protocol":"relay.stream.v1","produced_at":%q,
		"routing":{"env":"test","broker_id":"huaxin","gateway_id":%q,"account_id":%q}`,
		time.Now().Format(time.RFC3339Nano), account, account)
	target := fmt.Sprintf(`"account_id":%q,"gateway_order_id":"local"`, account)
	cmd := `{` + common + `,"message_type":"command","message_id":"submit","action":"order.submit","payload":{` + target + `}}`
	if err := repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{
		StreamRef: ledger.StreamRef{Key: s.CmdTrade, ID: "1-0"}, SourceRef: ledger.SourceRef{OriginMessageID: "submit"},
		Direction: "in", Role: "cmd.trade", MessageType: "command", Action: "order.submit",
		ReceivedAt: time.Date(2026, 12, 21, 16, 0, 0, 0, time.UTC), // midnight in Shanghai, not the simulated trade date
		AccountID:  account, Body: []byte(cmd), BodyText: cmd,
	}); err != nil {
		t.Fatal(err)
	}
	add := func(key, body string) {
		t.Helper()
		id, err := client.XAdd(ctx, &redis.XAddArgs{Stream: key, Values: map[string]any{"body": body}}).Result()
		if err != nil {
			t.Fatal(err)
		}
		waitProfile(t, key, func() bool {
			cp, err := repo.GetStreamCheckpoint(ctx, key)
			return err == nil && cp.LastStreamID == id && cp.ErrorCount == 0
		})
	}
	probe := func(ready bool) {
		t.Helper()
		r := redisstream.RefreshTestReceipts(ctx, cfg, account, "fresh", false, verify)
		if r.Asset.Published || r.Positions != nil || (ready && r.State != "ready") ||
			(!ready && (r.State != "blocked" || r.Asset.Problem != "command_result_unresolved")) {
			t.Fatal(r)
		}
	}
	probe(false)
	group := ledger.TestCommandGroup{ArchiveDay: "2026-12-22", Role: "cmd.trade", Action: "order.submit", Count: 1}
	before, err := redisstream.ReviewTestObligations(ctx, cfg, account)
	if err != nil || !before.UnresolvedCommands || before.UnresolvedCommandRows != 1 ||
		len(before.CommandGroups) != 1 || before.CommandGroups[0] != group {
		t.Fatal("missing reply or wrong archive day", before.CommandGroups, err)
	}
	add(s.Reply, `{`+common+`,"message_type":"reply","message_id":"received","origin_message_id":"submit",
		"action":"order.submit","status":"accepted","code":"OK","result_type":"order_action_receipt","payload":{`+target+`}}`)
	probe(false) // An accepted command alone does not prove the order is working.
	for i, event := range []struct {
		state  string
		filled int
	}{{"accepted", 0}, {"working", 0}, {"working", 100}} {
		add(s.Event, fmt.Sprintf(`{%s,"message_type":"event","message_id":"obs-%d","event_type":"order.event",
			"origin_message_id":"submit","gateway_order_id":"local","payload":{%s,"trade_date":"20460816",
			"order_id":21,"order_stream_id":"0021","symbol":"600000","exchange":"SH","trade_side":"B",
			"business_type":"S","limit_price":10,"order_qty":200,"gateway_status":%q,
			"cum_filled_qty":%d,"leaves_qty":%d,"is_terminal":false}}`, common, i, target, event.state, event.filled, 200-event.filled))
		probe(event.state == "working")
	}
	if r := redisstream.ProbeTestQuery(ctx, cfg, account, "initial", "positions", false, verify); r.State != "ready" {
		t.Fatal("active order blocked positions after a completed asset query", r)
	}
	if r := redisstream.QueryTestActivity(ctx, cfg, account, "activity", false, verify); r.State != "ready" {
		t.Fatal("active order blocked order inquiry", r)
	}
	report, err := redisstream.ReviewTestObligations(ctx, cfg, account)
	group.ReplyObserved = true
	if err != nil || !report.UnresolvedCommands || report.NonterminalOrders != 1 || report.UnresolvedCommandRows != 1 ||
		len(report.CommandGroups) != 1 || report.CommandGroups[0] != group {
		t.Fatal("queries must not settle the open order", report, err)
	}
	// The query introduces a new order, but omits the pre-existing one. A
	// comparison against the already projected book would hide the new row.
	a := hxAction{ID: strings.Repeat("a", 32), Action: "activity", Day: "2046-08-16", Session: "s" + account}
	result := make(chan string, 1)
	go func() {
		r, err := terminal.act(ctx, a)
		if err != nil {
			result <- err.Error()
			return
		}
		result <- r.Message
	}()
	for _, page := range []struct{ action, kind, items string }{
		{redisstream.ActionOrderList, "order_page", `[{"gateway_order_id":"external","trade_date":"20261220",
			"adapter_context":{"broker_trade_date":"20460816"},"symbol":"600001","exchange":"SH","trade_side":"B",
			"business_type":"S","limit_price":10,"order_qty":100,"leaves_qty":100,"gateway_status":"working"}]`},
		{redisstream.ActionFillList, "fill_page", "[]"},
	} {
		reads, err := client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "oc", Consumer: "owner", Streams: []string{s.CmdQuery, ">"}, Count: 1, Block: 3 * time.Second}).Result()
		if err != nil || len(reads) != 1 || len(reads[0].Messages) != 1 {
			t.Fatal("activity query not delivered", page.action, err)
		}
		m := reads[0].Messages[0]
		var sent redisstream.CommandEnvelope
		if json.Unmarshal([]byte(m.Values["body"].(string)), &sent) != nil || sent.Action != page.action {
			t.Fatal("unexpected activity command", sent.Action)
		}
		add(s.Reply, fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"reply","message_id":%q,
			"origin_message_id":%q,"request_id":%q,"produced_at":%q,"action":%q,"result_type":%q,
			"routing":{"env":"test","broker_id":"huaxin","gateway_id":%q,"account_id":%q},
			"adapter_context":{"counter_session_id":%q},
			"status":"completed","chunk":{"is_last":true},"payload":{"items":%s}}`,
			"reply-"+page.kind, sent.MessageID, sent.RequestID, time.Now().Format(time.RFC3339Nano), sent.Action, page.kind, account, account, a.Session, page.items))
		if client.XAck(ctx, s.CmdQuery, "oc", m.ID).Val() != 1 {
			t.Fatal("activity ACK")
		}
	}
	msg := <-result
	if !strings.Contains(msg, "柜台日 2046-08-16 查询前挂单 1 笔，回包未完结 1 笔") ||
		!strings.Contains(msg, "同日同号 0，仅账本 1，仅回包 1，日期未匹配 0") ||
		!strings.Contains(msg, "差异待核对") || terminal.records[len(terminal.records)-1].Message != msg {
		t.Fatal(msg)
	}
	if ids := terminal.workingIDs(ctx, a); len(ids) != 2 || !ids["local"] || !ids["external"] {
		t.Fatal("incorrect working set after query", ids)
	}
	if view := terminal.snapshot(ctx); len(view.Targets) != 0 || view.Excluded["external"] != "missing_session" {
		t.Fatal("query session alone must not authorize cancellation", view.Targets, view.Excluded)
	}
	sent := redisstream.ProbeTestQuery(ctx, cfg, account, "fresh", "asset", true, verify)
	if !sent.Published || sent.State != "published" {
		t.Fatal(sent)
	}
	next := redisstream.ProbeTestQuery(ctx, cfg, account, "another", "asset", true, verify)
	if next.Problem != "command_result_unresolved" || next.Published || client.XLen(ctx, s.CmdQuery).Val() != 4 ||
		client.XLen(ctx, s.CmdTrade).Val() != 0 {
		t.Fatal("pending query must still prevent a second publication", next)
	}
	if msg := hxQuerySummary("资金、持仓", next.State, next, nil); !strings.Contains(msg, "本项查询未发送") {
		t.Fatal(msg)
	}
}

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
	ocSession := "test-session"
	heartbeatBody := func(at time.Time) string {
		return fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"heartbeat","message_id":"hb-%d","produced_at":%q,%s,"payload":{"state":"UP","counter_session_id":%q,"broker_ready":true,"redis_ready":true,"accepting_trade_commands":false,"managed_account_id":"demo","pending_query_count":0}}`, at.UnixNano(), at.Format(time.RFC3339Nano), routing, ocSession)
	}
	pulse := func(at time.Time) {
		t.Helper()
		add(s.HB, heartbeatBody(at))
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
	// A business update after the repeatable-read snapshot would cause
	// the archive insert's revision trigger to fail *after* XADD.
	checks = 0
	advance := func(ctx context.Context, proof string) error {
		checks++
		if checks == 2 {
			if _, err := db.ExecContext(ctx, "SELECT advance_account_baseline_revision('demo','raw_stream_messages','INSERT')"); err != nil {
				t.Fatal(err)
			}
		}
		return verify(ctx, proof)
	}
	if r := redisstream.ProbeTestQuery(ctx, cfg, "demo", "stale", "asset", true, advance); r.Problem != "command_archive_busy" || r.Published || client.XLen(ctx, s.CmdQuery).Val() != 0 {
		t.Fatal("dispatched with stale command archive", r)
	}
	busy, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Rollback()
	if _, err := busy.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('relay.account-baseline:demo',0))`); err != nil {
		t.Fatal(err)
	}
	if r := run("busy", "asset", true, "blocked"); r.Problem != "command_archive_busy" || client.XLen(ctx, s.CmdQuery).Val() != 0 {
		t.Fatal(r)
	}
	if err := busy.Rollback(); err != nil {
		t.Fatal(err)
	}
	next, get, portal, checkPreview := testQueryPortal(t, cfg)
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
	refresh := func(batch string, execute bool) redisstream.TestRefreshReport {
		return redisstream.RefreshTestReceipts(ctx, cfg, "demo", batch, execute, verify)
	}
	readQuery := func(batch, kind string) redisstream.TestQueryReport {
		t.Helper()
		got, err := client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "oc", Consumer: "owner", Streams: []string{s.CmdQuery, ">"}, Count: 1, Block: 4 * time.Second}).Result()
		if err != nil || len(got) != 1 || len(got[0].Messages) != 1 {
			t.Fatal("paired command missing", kind, err)
		}
		m := got[0].Messages[0]
		var cmd redisstream.CommandEnvelope
		action := map[string]string{"asset": "account.asset.query", "positions": "account.positions.query", "orders": "order.list.query", "fills": "fill.list.query"}[kind]
		if json.Unmarshal([]byte(m.Values["body"].(string)), &cmd) != nil || cmd.RequestID != "hx-"+batch+"-"+kind || cmd.Action != action {
			t.Fatal("wrong paired query", cmd)
		}
		return redisstream.TestQueryReport{CommandID: m.ID, MessageID: cmd.MessageID, RequestID: cmd.RequestID, Action: cmd.Action}
	}
	pulse(time.Now())
	if r := refresh("pair", false); r.State != "ready" || r.Positions != nil || client.XLen(ctx, s.CmdQuery).Val() != 5 {
		t.Fatal(r)
	}
	results := make(chan redisstream.TestRefreshReport, 1)
	go func() { results <- refresh("pair", true) }()
	asset = readQuery("pair", "asset")
	// XREADGROUP may return before the publisher has committed its archive.
	// In that gap the outstanding delivery must prevent another publication.
	r := refresh("pair", true)
	if r.Asset.Published || r.Positions != nil || (r.State != "pending" && !(r.State == "blocked" && r.Asset.Problem == "command_group_not_drained")) {
		t.Fatal(r)
	}
	waitProfile(t, "paired command committed", func() bool {
		seen := refresh("pair", false)
		return seen.State == "pending" && seen.Asset.CommandID == asset.CommandID && !seen.Asset.Published
	})
	if r := refresh("pair", true); r.State != "pending" || r.Asset.Published || r.Positions != nil {
		t.Fatal(r)
	}
	reply(asset, "paired-asset", "completed", "asset_page", funds)
	// A completed asset reply without an ACK must not release positions.
	run("pair", "positions", false, "blocked")
	if client.XLen(ctx, s.CmdQuery).Val() != 6 {
		t.Fatal("position query preceded asset ACK")
	}
	ack(asset)
	pos = readQuery("pair", "positions")
	reply(pos, "paired-p1", "partial", "position_page", `{"items":[{"account_id":"demo","symbol":"600001","exchange":"SH","quantity":12,"sellable_qty":10}]}`)
	final := reply(pos, "paired-p2", "completed", "position_page", `{"items":[]}`)
	ack(pos)
	validate := func(r redisstream.TestRefreshReport, published bool) {
		t.Helper()
		p := r.Positions
		if r.State != "completed" || r.Asset.Published != published || r.Asset.CommandID != asset.CommandID ||
			p == nil || p.Published != published || p.CommandID != pos.CommandID || p.ReplyID != final || p.Pages != 2 || p.Rows == nil || *p.Rows != 1 {
			t.Fatal(r, p)
		}
	}
	validate(<-results, true)
	validate(refresh("pair", true), false)
	if r := refresh("concurrent", true); r.State != "failed" || r.Positions != nil {
		t.Fatal(r)
	}
	// A new healthy OC session must not silently complete a prior session's pair.
	go func() { results <- refresh("changed", true) }()
	asset = readQuery("changed", "asset")
	ocSession = "another-session"
	pulse(time.Now())
	reply(asset, "changed-a", "completed", "asset_page", funds)
	ack(asset)
	if r := <-results; r.State != "blocked" || r.Positions == nil || r.Positions.Problem != "batch_gateway_session_changed" {
		t.Fatal(r, r.Positions)
	}
	if r := refresh("changed", true); r.State != "incomplete" || r.Asset.Published {
		t.Fatal(r)
	}
	go func() { results <- refresh("declined", true) }()
	asset = readQuery("declined", "asset")
	reply(asset, "declined-a", "failed", "error_result", `{"code":"QUERY_FAILED"}`)
	ack(asset)
	if r := <-results; r.State != "failed" || !r.Asset.Published || r.Positions != nil {
		t.Fatal("declined asset did not stop paired query", r)
	}
	if client.XLen(ctx, s.CmdQuery).Val() != 9 || client.XLen(ctx, s.CmdTrade).Val() != 1 {
		t.Fatal("paired refresh resent a command")
	}
	pulse(time.Now())
	if r := portal("GET"); r.State != "ready" || client.XLen(ctx, s.CmdQuery).Val() != 9 {
		t.Fatal("inspection dispatched", r)
	}
	finished := make(chan terminalquery.Result, 1)
	go func() { finished <- portal("POST") }()
	asset = readQuery(terminalBatch, "asset")
	waitProfile(t, "portal asset archived", func() bool {
		return refresh(terminalBatch, false).State == "pending"
	})
	reply(asset, "web-a", "completed", "asset_page", funds)
	ack(asset)
	pos = readQuery(terminalBatch, "positions")
	waitProfile(t, "portal positions archived", func() bool {
		return refresh(terminalBatch, false).State == "pending"
	})
	reply(pos, "web-p1", "partial", "position_page", `{"items":[{"account_id":"demo","symbol":"600003","exchange":"SH","quantity":45,"sellable_qty":40}]}`)
	reply(pos, "web-p2", "completed", "position_page", `{"items":[]}`)
	ack(pos)
	for i, r := range []terminalquery.Result{<-finished, portal("GET"), portal("POST")} {
		if r.State != "completed" || r.Asset.Published != (i == 0) || r.Positions == nil || r.Positions.Published != (i == 0) ||
			r.Positions.Rows == nil || *r.Positions.Rows != 1 || r.Batch != terminalBatch || r.Account != "demo" {
			t.Fatal("portal pair", i, r)
		}
	}
	get("positions?enrich=false", `"symbol":"600003"`)
	if client.XLen(ctx, s.CmdQuery).Val() != 11 || client.XLen(ctx, s.CmdTrade).Val() != 1 {
		t.Fatal("unexpected portal publication")
	}
	activity := func(batch string, execute bool) redisstream.TestActivityReport {
		return redisstream.QueryTestActivity(ctx, cfg, "demo", batch, execute, verify)
	}
	pulse(time.Now())
	if r := activity("book", false); r.State != "ready" || r.Orders.Action != redisstream.ActionOrderList ||
		r.Orders.Published || r.Fills != nil || client.XLen(ctx, s.CmdQuery).Val() != 11 {
		t.Fatal("activity preview", r)
	}
	book := make(chan redisstream.TestActivityReport, 1)
	go func() { book <- activity("book", true) }()
	orders := readQuery("book", "orders")
	reply(orders, "book-o1", "partial", "order_page", `{"items":[{"gateway_order_id":"fixture-working","symbol":"600001","exchange":"SH","trade_side":"B","business_type":"S","limit_price":9.54,"order_qty":200,"leaves_qty":200,"gateway_status":"working"}]}`)
	if r := activity("book", false); r.State != "pending" || r.Orders.Rows != nil || r.Fills != nil {
		t.Fatal("partial orders released fills", r)
	}
	reply(orders, "book-o2", "partial", "order_page", `{"items":[{"gateway_order_id":"fixture-filled","symbol":"600002","exchange":"SH","trade_side":"B","business_type":"S","limit_price":9.54,"order_qty":100,"cum_filled_qty":100,"gateway_status":"filled","trade_date":"20260916","created_at":"2026-09-16T10:00:00+08:00"}]}`)
	reply(orders, "book-o3", "completed", "order_page", `{"items":[]}`)
	ack(orders)
	fills := readQuery("book", "fills")
	reply(fills, "book-f1", "completed", "fill_page", `{"items":[{"fill_id":"fixture-match","gateway_order_id":"fixture-filled","symbol":"600002","exchange":"SH","trade_side":"B","price":9.54,"qty":100,"matched_at":"2026-09-16T10:00:02+08:00"}]}`)
	ack(fills)
	for i, report := range []redisstream.TestActivityReport{<-book, activity("book", false), activity("book", true)} {
		o, f := report.Orders, report.Fills
		if report.State != "completed" || o.Pages != 3 || o.Rows == nil || *o.Rows != 2 || o.Nonterminal == nil || *o.Nonterminal != 1 ||
			f == nil || f.Rows == nil || *f.Rows != 1 || f.Transfers == nil || *f.Transfers != 0 ||
			o.CommandID != orders.CommandID || f.CommandID != fills.CommandID || o.Published != (i == 0) || f.Published != (i == 0) {
			t.Fatal("activity pair", i, report, f)
		}
	}
	var projected bool
	if err := db.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM orders WHERE account_id='demo' AND gateway_order_id='fixture-working' AND NOT is_terminal)
		AND EXISTS(SELECT 1 FROM fills WHERE account_id='demo' AND fill_id='fixture-match')
		AND NOT EXISTS(SELECT 1 FROM fills WHERE account_id='demo' AND gateway_order_id='fixture-filled' AND fill_id LIKE 'relay-summary:%')
		AND EXISTS(SELECT 1 FROM orders WHERE account_id='demo' AND gateway_order_id='open' AND NOT is_terminal)`).Scan(&projected); err != nil || !projected {
		t.Fatal("activity projection or prior evidence missing", err)
	}
	checkPreview()
	plan := redisstream.TestOrderPlan{RefreshBatch: terminalBatch, ActivityBatch: "book", SecurityID: "600003.SH", Side: "S", Price: "7.01", Qty: 41}
	ledgerBefore, err := redisstream.ReviewTestObligations(ctx, cfg, "demo")
	if err != nil {
		t.Fatal(err)
	}
	report, preview, err := redisstream.PreviewTestOrder(ctx, cfg, "demo", plan)
	if err != nil || preview.SellableQty == nil || *preview.SellableQty != 40 || preview.Comparison != "qty_exceeds_sellable" ||
		preview.Gross != "287.41" || preview.CashAvailable != "701" || len(preview.Sources) != 4 ||
		preview.Sources[2].Nonterminal == nil || *preview.Sources[2].Nonterminal != 1 || preview.Sources[3].Rows != 1 ||
		preview.PriorOpenOrders == 0 || preview.DayOpenOrders+preview.PriorOpenOrders != report.NonterminalOrders ||
		report.NonterminalOrders != ledgerBefore.NonterminalOrders || report.ReplyCursor != ledgerBefore.ReplyCursor {
		t.Fatalf("isolated archive preview: %+v err=%v, account enabled=%v trading=%v", preview, err, ledgerBefore.LedgerEnabled, ledgerBefore.LedgerTradingEnabled)
	}
	plan.Side, plan.Qty = "B", 100
	_, preview, err = redisstream.PreviewTestOrder(ctx, cfg, "demo", plan)
	if err != nil || preview.Gross != "701.00" || preview.Comparison != "gross_within_cash" {
		t.Fatal("cash comparison at exact limit", preview, err)
	}
	plan.Side, plan.RefreshBatch = "S", "round2"
	_, preview, err = redisstream.PreviewTestOrder(ctx, cfg, "demo", plan)
	if err != nil || preview.SellableQty != nil || preview.Comparison != "position_not_observed" {
		t.Fatal("empty page fell back to a different batch", preview, err)
	}
	plan.RefreshBatch = "concurrent"
	if _, p, err := redisstream.PreviewTestOrder(ctx, cfg, "demo", plan); err == nil || len(p.Sources) != 0 {
		t.Fatal("accepted failed asset query or returned partial evidence")
	}
	if client.XLen(ctx, s.CmdQuery).Val() != 13 || client.XLen(ctx, s.CmdTrade).Val() != 1 {
		t.Fatal("preview issued commands")
	}
	go func() { book <- activity("other-session", true) }()
	orders = readQuery("other-session", "orders")
	previousHB := client.XRevRangeN(ctx, s.HB, "+", "-", 1).Val()[0].ID
	ocSession = "new-book-session"
	pulse(time.Now())
	reply(orders, "other-o1", "completed", "order_page", `{"items":[]}`)
	ack(orders)
	if r := <-book; r.State != "blocked" || r.Fills == nil || r.Fills.Problem != "batch_gateway_session_changed" {
		t.Fatal("session mismatch", r, r.Fills)
	}
	if r := activity("other-session", true); r.State != "incomplete" || r.Fills == nil || r.Fills.Published {
		t.Fatal("resumed an interrupted activity pair", r)
	}
	plan.RefreshBatch, plan.ActivityBatch = terminalBatch, "other-session"
	if _, p, err := redisstream.PreviewTestOrder(ctx, cfg, "demo", plan); err == nil || p.CashAvailable != "" {
		t.Fatal("missing fills produced a preview")
	}
	resume := func(batch, hb string, send bool) redisstream.TestActivityReport {
		return redisstream.ContinueTestActivity(ctx, cfg, "demo", batch, hb, send, verify)
	}
	if r := resume("other-session", previousHB, true); r.State != "blocked" || r.Fills == nil || r.Fills.Problem != "batch_orders_heartbeat_unverified" {
		t.Fatal("accepted a changed session", r)
	}
	if r := resume("missing-orders", previousHB, true); r.State != "blocked" || r.Orders.Published || r.Fills != nil {
		t.Fatal("continuation issued orders", r)
	}
	go func() { book <- activity("bad-book", true) }()
	orders = readQuery("bad-book", "orders")
	reply(orders, "bad-o1", "failed", "error_result", `{"code":"QUERY_FAILED"}`)
	ack(orders)
	if r := <-book; r.State != "failed" || r.Orders.Rows != nil || r.Fills != nil ||
		client.XLen(ctx, s.CmdQuery).Val() != 15 || client.XLen(ctx, s.CmdTrade).Val() != 1 {
		t.Fatal("unexpected publication after failed orders", r)
	}
	if r := resume("bad-book", previousHB, true); r.State != "failed" || r.Fills != nil {
		t.Fatal("continued after failed orders", r)
	}
	pulse(time.Now())
	originalHB := client.XRevRangeN(ctx, s.HB, "+", "-", 1).Val()[0].ID
	interrupted, interrupt := context.WithCancel(ctx)
	defer interrupt()
	go func() { book <- redisstream.QueryTestActivity(interrupted, cfg, "demo", "paused", true, verify) }()
	orders = readQuery("paused", "orders")
	waitProfile(t, "paused query committed", func() bool {
		return activity("paused", false).State == "pending"
	})
	interrupt()
	if r := <-book; !r.Orders.Published || r.Fills != nil || r.Orders.HeartbeatID != originalHB {
		t.Fatal("interrupted batch", r)
	}
	reply(orders, "paused-o", "completed", "order_page", `{"items":[]}`)
	ack(orders)
	pulse(time.Now())
	for _, bad := range []string{"", "bogus", previousHB, orders.CommandID, client.XRevRangeN(ctx, s.HB, "+", "-", 1).Val()[0].ID} {
		if r := resume("paused", bad, true); r.State != "blocked" || r.Orders.Published || (r.Fills != nil && r.Fills.Published) {
			t.Fatal("unverified continuation", bad, r)
		}
	}
	if r := resume("paused", originalHB, false); r.State != "ready" || r.Fills == nil || r.Fills.Published {
		t.Fatal("fills preview", r, r.Fills)
	}
	// Each probe verifies the receiver twice. Advance the heartbeat after
	// WATCH on the dispatch check, not during the initial read-only preview.
	withPulse := func(repeated bool) (redisstream.TestActivityReport, int) {
		checks := 0
		check := func(ctx context.Context, proof string) error {
			checks++
			if checks == 4 || (repeated && checks == 6) {
				body := heartbeatBody(time.Now())
				if err := client.XAdd(ctx, &redis.XAddArgs{Stream: s.HB, Values: map[string]any{"body": body}}).Err(); err != nil {
					return err
				}
			}
			return verify(ctx, proof)
		}
		r := redisstream.ContinueTestActivity(ctx, cfg, "demo", "paused", originalHB, true, check)
		return r, checks
	}
	if r, calls := withPulse(true); r.State != "blocked" || calls != 6 || r.Fills == nil || r.Fills.Problem != "hb_not_caught_up" ||
		r.Fills.Published || client.XLen(ctx, s.CmdQuery).Val() != 16 {
		t.Fatal("repeated heartbeat drift must stop before publication", calls, r, r.Fills)
	}
	pulse(time.Now())
	verifications := make(chan int, 1)
	go func() {
		r, checks := withPulse(false)
		book <- r
		verifications <- checks
	}()
	fills = readQuery("paused", "fills")
	reply(fills, "paused-f", "completed", "fill_page", `{"items":[]}`)
	ack(fills)
	for i, r := range []redisstream.TestActivityReport{<-book, resume("paused", originalHB, true), activity("paused", false)} {
		if r.State != "completed" || r.Orders.Published || r.Fills == nil || r.Fills.Published != (i == 0) ||
			r.Fills.Rows == nil || *r.Fills.Rows != 0 || client.XLen(ctx, s.CmdQuery).Val() != 17 || client.XLen(ctx, s.CmdTrade).Val() != 1 {
			t.Fatal("unexpected continuation", i, r, r.Fills)
		}
	}
	if checks := <-verifications; checks != 6 {
		t.Fatal("did not revalidate the full boundary exactly once", checks)
	}
	// Exercise the real projection inside a disposable transaction. A fill
	// from another day cannot attach to this order just because its ID matches.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	wrongDay := `{"protocol":"relay.stream.v1","message_type":"reply","message_id":"wrong-day","origin_message_id":"old","request_id":"old","produced_at":"2026-09-17T10:00:02+08:00","action":"fill.list.query","result_type":"fill_page","status":"completed","chunk":{"is_last":true},` + routing +
		`,"payload":{"items":[{"fill_id":"wrong-day-fill","gateway_order_id":"fixture-filled","symbol":"600002","exchange":"SH","trade_side":"B","price":9.54,"qty":100,"matched_at":"2026-09-17T10:00:02+08:00"}]}}`
	result := redisstream.ProcessLedgerEntry(ctx, ledger.NewRepository(tx), s.Reply, "9-0", map[string]any{"body": wrongDay})
	if err := tx.Rollback(); err != nil || result.LedgerErrors != 1 || result.Fills != 0 || !strings.Contains(strings.Join(result.SkipReasons, " "), "fills_order_fk") {
		t.Fatal("wrong-day fill must fail projection", err, result)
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

func testQueryPortal(t *testing.T, cfg config.Config) (func(string, string, string) string, func(string, string), func(string) terminalquery.Result, func()) {
	t.Helper()
	live, _ := terminalConfigs()
	portal := &portalServer{cfg: live, logger: slog.Default()}
	path := filepath.Join(t.TempDir(), "reader.yaml")
	raw := fmt.Sprintf(`service: {environment: test, mode: docs}
database: {dsn: %q, expected_name: hx_intake_test}
redis: {env: test, url: %q}
accounts:
  - {account_id: demo, broker_id: huaxin, gateway_id: group, enabled: true, stream_prefix: "relay:test:v1:huaxin:group"}
`, cfg.Database.DSN, cfg.Redis.URL)
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	cleanup, err := portal.bindTerminalLedger(mux, path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	refresh, checkPreview := bindTestTerminalQuery(t, portal, mux, cfg)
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
	return accountSSE(t, server.URL+terminalLedgerPrefix, "demo", ""), read, refresh, checkPreview
}
