package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/events"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/terminalquery"
	"ti-relay-trader/internal/timeutil"
)

func TestSecuritiesRefreshOrigin(t *testing.T) {
	const host = "http://localhost:9092"
	c := accountControls{grant: controlGrant{Origins: []string{host}}}
	r := httptest.NewRequest(http.MethodPost, host+"/", nil)
	r.RemoteAddr = "127.0.0.1:8111"
	if !c.allowsRefresh(r) {
		t.Fatal("server client denied")
	}
	r.Header.Set("Origin", host)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if !c.allowsRefresh(r) {
		t.Fatal("same-origin client denied")
	}
	for _, test := range [][2]string{{"Origin", "null"}, {"Sec-Fetch-Site", "cross-site"}, {"X-Forwarded-For", "8.8.8.8"}} {
		bad := r.Clone(t.Context())
		bad.Header.Set(test[0], test[1])
		if c.allowsRefresh(bad) {
			t.Fatal("accepted", test)
		}
	}
}

// Exercise the portal against the actual isolated receiver, not a fake
// publisher. The two accounts share a database but never a stream.
func checkSecuritiesRefresh(t *testing.T, h, other *hxTerminal) {
	ctx, db, cache, id := t.Context(), h.db, h.cache, h.account
	streams := redisstream.NewStreams(h.receiver.Accounts[0].StreamPrefix)
	live := config.Default()
	live.Service.Environment, live.Service.Mode, live.Database.ExpectedName = config.EnvironmentProduction, config.ModeDocs, "live"
	cfg, err := terminalLedgerConfig(live, h.receiver)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Accounts = append(cfg.Accounts, other.receiver.Accounts[0])
	repo := ledger.NewRepository(db)
	orders, err := orderflow.New(orderflow.Options{Config: cfg, Ledger: repo})
	if err != nil {
		t.Fatal(err)
	}
	const origin = "http://127.0.0.1:9092"
	s := portalServer{cfg: live, controls: map[string]*accountControls{}, testQueryScopes: map[string]string{},
		readLedger: &api.SecuritiesProfile{Config: cfg, Dependencies: api.Dependencies{Orders: orders, Settlements: repo,
			DatabasePing: db.PingContext, AccountEvents: func(string) *events.Hub { return nil }, EventBridgePing: db.PingContext}}}
	for _, a := range []*hxTerminal{h, other} {
		s.controls["test/"+a.account] = &accountControls{paper: a, grant: controlGrant{
			Scope: "test", Account: a.account, Profile: a.receiver.AccountProfile(), Origins: []string{origin},
		}}
		s.testQueryScopes[a.account] = terminalquery.Scope(a.receiver, a.account)
	}
	readers := id + "," + other.account
	for _, bad := range []string{id + ",", id + "," + id, " " + id, "unknown", other.account, readers} {
		if _, e := s.securitiesAPI(api.Dependencies{}, readers, bad); e == nil {
			t.Fatal("enabled invalid selection", bad)
		}
	}
	handler, err := s.securitiesAPI(api.Dependencies{}, readers, id)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, key, body string, code int) string {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:7070"
		if key != "" {
			r.Header.Set("X-Request-ID", key)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %s: %d want %d %s", method, path, w.Code, code, w.Body.String())
		}
		return w.Body.String()
	}
	base := "/v1/accounts/" + id + "/"
	otherBase := "/v1/accounts/" + other.account + "/"
	bodies := map[string]json.RawMessage{
		base + "status": json.RawMessage(call("GET", base+"status", "", "", 200)),
	}
	if !strings.Contains(string(bodies[base+"status"]), "accounts.query_refresh.v1") ||
		strings.Contains(call("GET", otherBase+"status", "", "", 200), "accounts.query_refresh.v1") {
		t.Fatal("capability leaked or missing")
	}
	call("POST", otherBase+"asset/refresh", "", "", 404)
	call("POST", "/v1/orders", "", fmt.Sprintf(`{"account_id":%q}`, id), 403)
	for _, v := range []string{"?env=production", "?account_id=" + id, "?unexpected=1", "?trade_date=20260101&trade_date=20260101"} {
		call("POST", base+"asset/refresh"+v, "", "", 400)
	}
	call("POST", base+"asset/refresh", "hx-other-asset", "", 400)
	call("POST", base+"asset/refresh", "", `{"account_id":"foreign"}`, 400)
	h.queries.Lock()
	busy := call("POST", base+"asset/refresh", "busy", "", 503)
	h.queries.Unlock()
	if !strings.Contains(busy, "account_busy") {
		t.Fatal(busy)
	}
	today := timeutil.Now().Format("20060102")
	generation := 4
	pulseSession := func(day, session string) string {
		m := cache.XRevRangeN(ctx, streams.HB, "+", "-", 1).Val()[0]
		var wire map[string]any
		if err := json.Unmarshal([]byte(m.Values["body"].(string)), &wire); err != nil {
			t.Fatal(err)
		}
		wire["produced_at"], wire["trade_date"], wire["message_id"] = time.Now().Format(time.RFC3339Nano), day, "pulse-"+day
		wire["payload"].(map[string]any)["trade_date"] = day
		wire["payload"].(map[string]any)["counter_session_id"] = session
		wire["counter_session_id"], wire["connection_generation"] = session, generation
		wire["payload"].(map[string]any)["connection_generation"] = generation
		body, _ := json.Marshal(wire)
		entry, e := cache.XAdd(ctx, &redis.XAddArgs{Stream: streams.HB, Values: map[string]any{"body": string(body)}}).Result()
		if e != nil {
			t.Fatal(e)
		}
		waitProfile(t, "verified day", func() bool {
			cp, e := repo.GetStreamCheckpoint(ctx, streams.HB)
			return e == nil && cp.LastStreamID == entry
		})
		return entry
	}
	pulse := func(day string) { pulseSession(day, "s"+id) }
	yesterday := timeutil.Now().AddDate(0, 0, -1).Format("20060102")
	pulse(yesterday)
	if body := call("POST", base+"asset/refresh", "hold", "", 503); !strings.Contains(body, "snapshot_day_or_account_unverified") {
		t.Fatal(body)
	}
	pulse(today)
	call("POST", base+"asset/refresh?trade_date="+yesterday, "old", "", 400)
	results := []struct{ kind, action, page, payload string }{
		{"asset", "account.asset.query", "asset_page", fmt.Sprintf(`{"account":{"account_id":%q,"cash_total":800,"cash_available":701,"net_asset":889}}`, id)},
		{"fills", "fill.list.query", "fill_page", `{"items":[]}`},
		{"orders", "order.list.query", "order_page", `{"items":[]}`},
		{"positions", "account.positions.query", "position_page", `{"items":[]}`},
		{"fees", "fee.list.query", "fee_page", `{"items":[]}`},
	}
	queries := map[string]string{}
	for i, item := range results {
		path, key := base+item.kind+"/refresh", "sdk-"+item.kind
		if i == 0 {
			key = "" // ordinary SDK client, no header
		}
		var out struct{ Data orderflow.RefreshQueryResult }
		raw := call("POST", path, key, "", 202)
		bodies[path] = json.RawMessage(raw)
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		p := out.Data
		queries[item.kind] = p.MessageID
		if p.RequestID == "" || key != "" && p.RequestID != key || p.AccountID != id || p.Action != item.action ||
			p.Replayed || p.MessageID == "" || p.StreamKey != streams.CmdQuery || p.StreamID == "" {
			t.Fatal(raw)
		}
		reads, e := cache.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "oc", Consumer: "owner", Streams: []string{streams.CmdQuery, ">"}, Count: 1, Block: -1}).Result()
		if e != nil || len(reads) != 1 || len(reads[0].Messages) != 1 {
			t.Fatal("query missing", e)
		}
		msg := reads[0].Messages[0]
		body := msg.Values["body"].(string)
		var cmd redisstream.CommandEnvelope
		if json.Unmarshal([]byte(body), &cmd) != nil || cmd.MessageID != p.MessageID || cmd.Action != p.Action || msg.ID != p.StreamID ||
			cmd.RequestID != p.RequestID || cmd.IdempotencyKey != p.IdempotencyKey || p.Published.BodyBytes != len(body) ||
			cmd.Payload.(map[string]any)["account_id"] != id || len(cmd.Payload.(map[string]any)) != 1 {
			t.Fatal("command differs from receipt", body, p)
		}
		status := "/v1/command-status/" + p.MessageID + "?account_id=" + id
		if !strings.Contains(call("GET", status, "", "", 200), `"terminal":false`) {
			t.Fatal("missing pending status")
		}
		if i == 1 {
			call("POST", base+"orders/refresh", key, "", 409)
			call("POST", base+"fills/refresh?trade_date="+today, key, "", 409)
			call("POST", base+"orders/refresh", "next", "", 503)
		}
		replay := call("POST", path, p.RequestID, "{}", 202)
		if !strings.Contains(replay, `"replayed":true`) || !strings.Contains(replay, p.MessageID) {
			t.Fatal("unverified replay", replay)
		}
		reply := fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"reply","message_id":%q,
			"origin_message_id":%q,"request_id":%q,"action":%q,"result_type":%q,"produced_at":%q,
			"routing":{"env":"test","broker_id":"huaxin","gateway_id":%q,"account_id":%q},
			"status":"completed","chunk":{"is_last":true},"payload":%s}`, "r-"+p.MessageID, p.MessageID, p.RequestID, p.Action, item.page, time.Now().Format(time.RFC3339Nano), id, id, item.payload)
		if item.kind != "fills" {
			// Relay correlates by request ID. Huaxin's indexed replies can
			// instead correlate by the originating command's message ID.
			correlation := cmd.MessageID
			if item.kind == "positions" {
				correlation = cmd.CorrelationID
			}
			if cmd.CorrelationID != cmd.RequestID || cmd.CorrelationID == cmd.MessageID {
				t.Fatal("fixture must distinguish request from command")
			}
			reply = strings.Replace(reply, `"origin_message_id":`, fmt.Sprintf(`"correlation_id":%q,"idempotency_key":%q,"origin_message_id":`, correlation, cmd.IdempotencyKey), 1)
			reply = strings.Replace(reply, `"protocol":`, fmt.Sprintf(`"counter_session_id":%q,"connection_generation":4,"trade_date":%q,"protocol":`, "s"+id, today), 1)
			reply = strings.Replace(reply, `"chunk":{`, `"chunk":{"index":0,`, 1)
		}
		entry, e := cache.XAdd(ctx, &redis.XAddArgs{Stream: streams.Reply, Values: map[string]any{"body": reply}}).Result()
		if e != nil || cache.XAck(ctx, streams.CmdQuery, "oc", msg.ID).Val() != 1 {
			t.Fatal("reply/ACK", e)
		}
		waitProfile(t, "archived "+item.kind, func() bool {
			cp, e := repo.GetStreamCheckpoint(ctx, streams.Reply)
			return e == nil && cp.LastStreamID == entry
		})
		result := call("GET", status, "", "", 200)
		bodies[status] = json.RawMessage(result)
		if !strings.Contains(result, `"success":true`) || !strings.Contains(result, `"terminal":true`) {
			t.Fatal("completed reply missing", result)
		}
		if item.kind == "asset" {
			asset, err := repo.GetLatestAsset(ctx, id)
			if err != nil || asset.AccountID != id || asset.CashAvailable != 701 {
				t.Fatal("numbered asset reply not projected", err)
			}
		}
		call("GET", "/v1/command-status/"+p.MessageID+"?account_id="+other.account, "", "", 404)
	}
	if cache.XLen(ctx, streams.CmdQuery).Val() != int64(len(results)) || cache.XLen(ctx, streams.CmdTrade).Val() != 0 {
		t.Fatal("unexpected command publication")
	}
	wire, err := json.Marshal(bodies)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "python3", "-I", "-B", "-S", "../../tests/integration/sdk_account_discovery.py", "0.1.44", "refresh")
	cmd.Stdin = strings.NewReader(string(wire))
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("published SDK: %v: %s", e, out)
	}

	review := func() redisstream.TestBaselineSources {
		t.Helper()
		r, err := redisstream.ReviewTestBaselineSources(ctx, h.receiver, id, h.verify)
		if err != nil || r.Commands == nil || r.Commands.QueryRows != len(results) || r.Commands.TradeRows != 0 ||
			len(r.History) != 5 || r.AllWritersVerified || r.ContinuityVerified {
			t.Fatal("baseline review", r, err)
		}
		return r
	}
	pulse(today)
	current := review()
	if len(current.Problems) != 0 || current.HeartbeatID == "" || len(current.Unobserved) != 2 {
		t.Fatal("unexpected evidence", current, current.Commands)
	}
	pair := redisstream.TestBaselineSampleIDs{Asset: queries["asset"], Positions: queries["positions"]}
	inspect := func(ids redisstream.TestBaselineSampleIDs) redisstream.TestBaselineSources {
		t.Helper()
		r, err := redisstream.ReviewTestBaselineSample(ctx, h.receiver, id, ids, h.verify)
		if err != nil || r.Sample == nil || r.Sample.EconomicInclusionVerified || r.Sample.PageCoverageVerified ||
			r.TradeArchiveDay.Date != timeutil.Now().Format(time.DateOnly) {
			t.Fatal("sample review", r, err)
		}
		return r
	}
	pinned := inspect(pair)
	if len(pinned.Problems) != 0 || pinned.Sample.Window == nil || len(pinned.Sample.Queries) != 2 {
		t.Fatal("pair", pinned.Problems, pinned.Sample)
	}
	for n, page := range pinned.Sample.Queries {
		if !page.DayMatch || !page.SessionMatch || !page.GenerationMatch || !page.Retained || page.PageIndices != "contiguous" || page.Pages != 1 || len(page.PagesSHA256) != 64 ||
			page.Rows == nil || *page.Rows != 1-n {
			t.Fatal("original or complete empty page missing", page)
		}
	}
	four := pair
	four.Orders, four.Fills = queries["orders"], queries["fills"]
	expanded := inspect(four)
	if expanded.Sample.Window == nil || len(expanded.Sample.Queries) != 4 ||
		strings.Join(expanded.Problems, ",") != "fills:sample_reply_context_unverified" {
		t.Fatal("heartbeat supplied missing page identity", expanded.Problems, expanded.Sample)
	}
	for _, badID := range []string{"unknown", queries["fees"]} {
		bad := pair
		bad.Asset = badID
		if mismatched := inspect(bad); mismatched.Sample.Window != nil || mismatched.Sample.Queries[0].Rows != nil ||
			!strings.Contains(strings.Join(mismatched.Problems, ","), "asset:sample_command_unverified") {
			t.Fatal("missing/wrong query used fallback", mismatched.Sample)
		}
	}
	pulseSession(today, "different")
	if replaced := inspect(pair); len(replaced.Problems) != 2 || replaced.Sample.Queries[0].SessionMatch {
		t.Fatal("new session certified old reply", replaced.Sample)
	}
	pulse(today)
	// The first worker proof runs after opening the repeatable-read snapshot.
	// Commit a new heartbeat while that view is pinned, without a timer race.
	for _, session := range []string{"s" + id, "replacement"} {
		var advanced string
		r, err := redisstream.ReviewTestBaselineSources(ctx, h.receiver, id, func(ctx context.Context, proof string) error {
			if advanced == "" {
				advanced = pulseSession(today, session)
			}
			return h.verify(ctx, proof)
		})
		if err != nil || advanced == "" || !r.HeartbeatRechecked || *r.Commands != *current.Commands || r.Obligations.ReplyCursor != current.Obligations.ReplyCursor {
			t.Fatal("changed command snapshot during heartbeat check", err)
		}
		if session == "replacement" {
			if r.HeartbeatID != "" || !strings.Contains(strings.Join(r.Problems, ","), "session_changed") {
				t.Fatal("different session accepted", r)
			}
		} else if r.HeartbeatID != advanced || len(r.Problems) != 0 || r.TradeDate != current.TradeDate {
			t.Fatal("fully received heartbeat reported as lagging", r.Problems, r.HeartbeatID, advanced)
		}
	}
	pulse(today)
	// Same OC process and trading day; a new login may skip failed generations.
	advanced := false
	switched, err := redisstream.ReviewTestBaselineSources(ctx, h.receiver, id, func(ctx context.Context, proof string) error {
		if !advanced {
			advanced = true
			generation = 7
			pulse(today)
		}
		return h.verify(ctx, proof)
	})
	if err != nil || !switched.HeartbeatRechecked || switched.HeartbeatID != "" || !strings.Contains(strings.Join(switched.Problems, ","), "heartbeat_generation_changed") {
		t.Fatal("recheck borrowed a different login", err, switched.Problems)
	}
	if changed := inspect(pair); len(changed.Problems) != 2 || changed.Sample.Queries[0].GenerationMatch {
		t.Fatal("new generation certified old replies", changed)
	}
	generation = 4
	pulse(today)
	if _, err := redisstream.ReviewTestBaselineSources(ctx, other.receiver, other.account, other.verify); err == nil {
		t.Fatal("7x24 admitted to daily baseline")
	}
	if !cache.Expire(ctx, streams.CmdTrade, time.Hour).Val() {
		t.Fatal("unable to set fixture expiry")
	}
	if r := review(); !strings.Contains(strings.Join(r.Problems, ","), streams.CmdTrade+":stream_ttl_unverified") {
		t.Fatal("temporary command stream accepted", r)
	}
	if !cache.Persist(ctx, streams.CmdTrade).Val() {
		t.Fatal("unable to remove fixture expiry")
	}
	checks := 0
	if _, err := redisstream.ReviewTestBaselineSources(ctx, h.receiver, id, func(ctx context.Context, proof string) error {
		checks++
		if checks == 2 {
			return ledger.ErrLedgerCaptureBinding
		}
		return h.verify(ctx, proof)
	}); err == nil || checks != 2 {
		t.Fatal("changed source not rejected", checks, err)
	}
	pulse(yesterday)
	if r := review(); !strings.Contains(strings.Join(r.Problems, ","), "snapshot_day_or_account_unverified") || r.HeartbeatID != "" {
		t.Fatal("stale trading day", r)
	}
	pulse(today)

	// Simulate the gap after EXEC and before archive commit. Even an OC
	// acknowledgment cannot turn that gap into permission to issue a query.
	if _, err := db.ExecContext(ctx, `ALTER TABLE raw_stream_messages ADD CONSTRAINT reject_refresh
		CHECK (request_id IS DISTINCT FROM 'lost-receipt')`); err != nil {
		t.Fatal(err)
	}
	path := base + "asset/refresh?trade_date=" + today
	unknown := call("POST", path, "lost-receipt", "", 503)
	reads, err := cache.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "oc", Consumer: "owner", Streams: []string{streams.CmdQuery, ">"}, Count: 1, Block: -1}).Result()
	if err != nil || len(reads) != 1 || len(reads[0].Messages) != 1 {
		t.Fatal("missing unarchived command", err, unknown)
	}
	lost := reads[0].Messages[0]
	var original redisstream.CommandEnvelope
	if json.Unmarshal([]byte(lost.Values["body"].(string)), &original) != nil || original.RequestID != "lost-receipt" ||
		original.Payload.(map[string]any)["trade_date"] != today || !strings.Contains(unknown, `"state":"unknown"`) ||
		!strings.Contains(unknown, original.MessageID) || !strings.Contains(unknown, lost.ID) ||
		cache.XAck(ctx, streams.CmdQuery, "oc", lost.ID).Val() != 1 {
		t.Fatal("lost publication ambiguity", unknown)
	}
	if r := review(); !strings.Contains(strings.Join(r.Problems, ","), streams.CmdQuery+":history_archive_mismatch") {
		t.Fatal("missing command hidden by OC ACK", r)
	}
	for _, key := range []string{"lost-receipt", "different"} {
		if b := call("POST", path, key, "", 503); !strings.Contains(b, "history_archive_mismatch") {
			t.Fatal(b)
		}
	}
	if cache.XLen(ctx, streams.CmdQuery).Val() != int64(len(results)+1) || cache.XLen(ctx, streams.CmdTrade).Val() != 0 {
		t.Fatal("published again after archive failure")
	}

	// These final ledger-only fixtures deliberately disagree with Redis.
	// Their timestamps test the inclusive capture boundary and late activity.
	pulse(today)
	w := pinned.Sample.Window
	for n, item := range []struct {
		owner, role string
		at          time.Time
	}{
		{id, "event", w.FirstSentAt.Add(-time.Second)},
		{id, "event", w.LastReceivedAt},
		{id, "dlq", w.LastReceivedAt.Add(time.Microsecond)},
		{other.account, "event", w.LastReceivedAt},
	} {
		if _, err := db.ExecContext(ctx, `INSERT INTO raw_stream_messages(stream_key,stream_id,direction,stream_role,account_id,body,body_text,received_at)
			VALUES('relay:test:v1:huaxin:previous:'||$1,$2,'out',$1,$3,'{}','{}',$4)`,
			item.role, fmt.Sprintf("33-%d", n), item.owner, item.at); err != nil {
			t.Fatal(err)
		}
	}
	journal, err := ledger.NewRepository(db).SecuritiesCommandStore(h.receiver.Database.ExpectedName)
	if err != nil {
		t.Fatal(err)
	}
	for i, action := range []string{"order.submit", "order.cancel", "order.batch.submit"} {
		key := fmt.Sprintf("sample-%d", i)
		cmd := redisstream.NewCommandEnvelope(action, key, key, key, key, map[string]string{"account_id": id}, time.Now())
		raw, err := json.Marshal(cmd)
		if err != nil {
			t.Fatal(err)
		}
		intent := ledger.SecuritiesCommandIntent{
			Environment: "test", AccountID: id, StreamKey: streams.CmdTrade, Action: action, MessageID: key, IdempotencyKey: key, Body: string(raw),
		}
		if i == 2 {
			// No new Redis entry. The original snapshot must still report the
			// first two registrations while detecting the third at recheck.
			written := false
			r, err := redisstream.ReviewTestBaselineSources(ctx, h.receiver, id, func(ctx context.Context, proof string) error {
				if !written {
					if _, created, err := journal.Register(ctx, intent); err != nil || !created {
						t.Fatal("concurrent registration", err)
					}
					written = true
				}
				return h.verify(ctx, proof)
			})
			if err != nil || !written || r.Commands.Registered != 2 || r.RevisionBefore == r.RevisionAfter ||
				!strings.Contains(strings.Join(r.Problems, ","), "ledger_revision_changed_during_review") {
				t.Fatal("registration during review", err, r.Problems)
			}
			continue
		}
		reg, created, err := journal.Register(ctx, intent)
		if err != nil || !created {
			t.Fatal("registration", err)
		}
		if err := journal.Claim(ctx, reg); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := journal.Complete(ctx, reg, "1000-1"); err != nil {
				t.Fatal(err)
			}
		}
	}
	changed := inspect(pair)
	if got := changed.Sample.Window; got == nil || got.During != (ledger.TestSampleActivity{Events: 1}) ||
		got.After != (ledger.TestSampleActivity{DeadLetters: 1, Registrations: 3, Dispatches: 2, Publications: 1, TradeArchives: 1}) ||
		changed.TradeArchiveDay.Submit != (ledger.TestTradeArchiveCounts{Rows: 1, Matched: 1}) ||
		changed.Commands.Undispatched != 1 || changed.Commands.DispatchUnknown != 1 ||
		!strings.Contains(strings.Join(changed.Problems, ","), "activity_during_sample,activity_after_sample") {
		t.Fatal("activity attribution", got, changed.Problems, changed.TradeArchiveDay)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO raw_stream_messages(stream_key,stream_id,direction,stream_role,
		account_id,origin_message_id,body,body_text) VALUES($1,'77-0','out','reply',$2,'bad-index',
		jsonb_build_object('origin_message_id',$3::text),'{}')`, streams.Reply, id, pair.Asset); err != nil {
		t.Fatal(err)
	}
	if orphan := inspect(pair); orphan.Sample.Window != nil || orphan.Sample.Queries[0].Problem != "sample_reply_index_mismatch" {
		t.Fatal("physical page omitted by index", orphan.Sample)
	}
}
