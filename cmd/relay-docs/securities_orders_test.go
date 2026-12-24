package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/traffic"
)

func orderTestHeartbeat(t *testing.T, h *hxTerminal, streams redisstream.Streams) string {
	ctx, id := t.Context(), h.account
	pulse := h.cache.XRevRangeN(ctx, streams.HB, "+", "-", 1).Val()[0]
	ready := strings.NewReplacer("20261218", timeutil.Now().Format("20060102"), "hb-"+id, "ready-"+id,
		`"protocol":`, `"counter_session_id":"s`+id+`","protocol":`).Replace(pulse.Values["body"].(string))
	ready = strings.ReplaceAll(ready, `"trade_date":`, `"connection_generation":1,"trade_date":`)
	return ready
}

func orderTestPublisher(t *testing.T, h *hxTerminal) func(string, string) {
	ctx := t.Context()
	repo := ledger.NewRepository(h.db)
	put := func(key, body string) {
		entry, err := h.cache.XAdd(ctx, &redis.XAddArgs{Stream: key, Values: map[string]any{"body": body}}).Result()
		if err != nil {
			t.Fatal(err)
		}
		waitProfile(t, key, func() bool {
			cp, err := repo.GetStreamCheckpoint(ctx, key)
			return err == nil && cp.LastStreamID == entry
		})
	}
	return put
}

func orderTestAsset(id string) string {
	return fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"reply","message_id":"asset-%s","origin_message_id":"asset-query-serial-%s","request_id":"asset","produced_at":%q,"action":"account.asset.query","result_type":"asset_page","status":"completed","chunk":{"is_last":true},"routing":{"env":"test","broker_id":"huaxin","gateway_id":%q,"account_id":%q},"payload":{"account":{"account_id":%q,"cash_total":800,"cash_available":800,"net_asset":800}}}`, id, id, time.Now().Format(time.RFC3339Nano), id, id, id)
}

func checkDualSDKSeries(t *testing.T, a, b *hxTerminal) {
	portal := testSecuritiesPortal(t, a, b)
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		security := r.URL.Query().Get("security_ids")
		fmt.Fprint(w, strings.ReplaceAll(hxETFMeta, "515300.SH", security))
	}))
	defer meta.Close()
	for _, h := range []*hxTerminal{a, b} {
		portal.controls["test/"+h.account].grant.UnifiedOrders = true
		var err error
		h.market, err = market.NewMeridianClient(config.MarketConfig{BaseURL: meta.URL, TimeoutSeconds: 1})
		if err != nil {
			t.Fatal(err)
		}
		streams := redisstream.NewStreams(h.receiver.Accounts[0].StreamPrefix)
		put := orderTestPublisher(t, h)
		put(streams.HB, orderTestHeartbeat(t, h, streams))
		put(streams.Reply, orderTestAsset(h.account))
		h.day = timeutil.Now().Format(time.DateOnly)
	}
	pair := a.account + "," + b.account
	handler, err := portal.securitiesAPI(api.Dependencies{}, pair, pair)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []*hxTerminal{a, b} {
		setupAccountBook(t, h, true, true)
	}
	checkSDKThroughput(t, a, handler, a.day, b)
}

func checkSecuritiesOrders(t *testing.T, h, other *hxTerminal, protected func(*testing.T, *hxTerminal, http.Handler)) {
	ctx, id := t.Context(), h.account
	s := testSecuritiesPortal(t, h, other)
	c := s.controls["test/"+id]
	c.grant.UnifiedOrders = true
	readers := id + "," + other.account
	if _, err := s.securitiesAPI(api.Dependencies{}, readers, ""); err == nil {
		t.Fatal("trading without verified account")
	}
	streams := redisstream.NewStreams(h.receiver.Accounts[0].StreamPrefix)
	ready := orderTestHeartbeat(t, h, streams)
	var reconnect atomic.Bool
	loadSymbols := regexp.MustCompile(`^51[05][0-9]{3}\.SH$`)
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		security := r.URL.Query().Get("security_ids")
		if security != "515300.SH" && security != "510300.SH" && !(os.Getenv("RELAY_TEST_ORDER_SERIES") == "1" && loadSymbols.MatchString(security)) {
			http.NotFound(w, r)
			return
		}
		if reconnect.Swap(false) {
			next := strings.NewReplacer(`"connection_generation":1`, `"connection_generation":2`, "ready-"+id, "new-"+id).Replace(ready)
			if err := h.cache.XAdd(ctx, &redis.XAddArgs{Stream: streams.HB, Values: map[string]any{"body": next}}).Err(); err != nil {
				t.Error(err)
			}
		}
		fmt.Fprint(w, strings.ReplaceAll(hxETFMeta, "515300.SH", security))
	}))
	defer meta.Close()
	var err error
	h.market, err = market.NewMeridianClient(config.MarketConfig{BaseURL: meta.URL, TimeoutSeconds: 1})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := s.securitiesAPI(api.Dependencies{}, readers, id)
	if err != nil || !h.unifiedOrders || other.unifiedOrders || h.receiver.Accounts[0].TradingEnabled {
		t.Fatal("sender not isolated", err)
	}
	repo := ledger.NewRepository(h.db)
	put := orderTestPublisher(t, h)
	put(streams.HB, ready)
	h.day = timeutil.Now().Format(time.DateOnly)
	policy := func(paused bool) {
		v, err := h.scope().Snapshot(ctx, h.db)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.scope().Save(ctx, h.db, traffic.Policy{Revision: v.Revision, Paused: paused, Limits: hxLimits{Daily: 2, Second: 20, CancelBP: 10000}}); err != nil {
			t.Fatal(err)
		}
	}
	policy(false)
	call := func(path, body, origin string, want int) string {
		t.Helper()
		method := "POST"
		if body == "" {
			method = "GET"
		}
		r := httptest.NewRequest(method, testSecuritiesOrigin+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:9091"
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d want %d %s", path, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	const path = "/v1/orders"
	account := "/v1/accounts/" + id
	budget := account + "/order-traffic"
	for _, p := range []string{"/v1/schema", account + "/status"} {
		body := call(p, "", "", 200)
		if !strings.Contains(body, "accounts.order_traffic.v1") || !strings.Contains(body, "accounts.fee_rules.v1") {
			t.Fatal("missing capabilities", body)
		}
	}
	call(budget, "", "", 503) // no anchored reply yet
	call(budget+"?day=20261222", "", "", 400)
	call("/v1/accounts/"+other.account+"/order-traffic", "", "", 404)
	if protected != nil {
		put(streams.Reply, orderTestAsset(id))
		protected(t, h, handler)
		return
	}
	fees := "/v1/performance/fee-rules?account_id="
	call(fees+id+"&account_id="+other.account, "", "", 400)
	call(fees+id+"&env=production", "", "", 400)
	if _, err := h.db.ExecContext(ctx, `INSERT INTO performance_fee_rules
		(rule_id,account_id,version,status,effective_from,minimum_commission)
		VALUES ('isolated',$1,1,'active','2026-10-10',5),('other',$2,1,'active','2026-10-10',7)`, id, other.account); err != nil {
		t.Fatal(err)
	}
	if b := call(fees+id+"&status=active&effective_on=20261010", "", "", 200); !strings.Contains(b, `"minimum_commission":5`) ||
		!strings.Contains(b, `"environment":"test"`) || strings.Contains(b, other.account) {
		t.Fatal(b)
	}
	if b := call(fees+id+"&effective_on=20261009", "", "", 200); !strings.Contains(b, `"rules":[]`) || !strings.Contains(b, `"is_complete":true`) {
		t.Fatal(b)
	}
	readTraffic := func() redisstream.HuaxinOrderTraffic {
		t.Helper()
		body := call(budget, "", "", 200)
		var reply struct {
			Data redisstream.HuaxinOrderTraffic
		}
		if err := json.Unmarshal([]byte(body), &reply); err != nil {
			t.Fatal(err)
		}
		v := reply.Data
		if v.AccountID != id || v.Session != "s"+id || v.TradeDate != h.day || v.Environment != "test" ||
			v.Revision.Epoch == "" || v.ValidUntil.Sub(v.SampledAt) != time.Second {
			t.Fatal(body)
		}
		return v
	}
	// The offline SDK transport consumes the portal's real response and
	// returns the exact request it encoded. Reuse that body against the same handler.
	sdk := func(action, response string) string {
		t.Helper()
		var previous string
		for _, version := range []string{"0.1.46", "0.1.47"} {
			cmd := exec.CommandContext(ctx, "python3", "-I", "-B", "-S", "../../tests/integration/sdk_account_discovery.py", version, action)
			cmd.Stdin = strings.NewReader(response)
			body, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("SDK %s %s: %v: %s", version, action, err, body)
			}
			if previous != "" && string(body) != previous {
				t.Fatalf("SDK %s changed %s encoding", version, action)
			}
			previous = string(body)
		}
		return previous
	}
	for _, action := range []string{"submit", "cancel"} {
		body := fmt.Sprintf(`{"action":%q,"id":"12345678123456781234567812345678"}`, action)
		r := httptest.NewRequest("POST", testSecuritiesOrigin+controlsPrefix+"test/"+id, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:9091"
		r.Header.Set(controlAccountHeader, id)
		r.Header.Set("Origin", testSecuritiesOrigin)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		c.serve(w, r)
		if w.Code != 403 || !strings.Contains(w.Body.String(), "统一交易接口") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	order := fmt.Sprintf(`{"account_id":%q,"gateway_order_id":"sample","client_order_id":"client","idempotency_key":"submit-key","strategy_id":"strategy","symbol":"515300","exchange":"SH","trade_side":"B","business_type":"S","offset_type":"O","price":1.243,"qty":100}`, id)
	call(path, order, "https://other.invalid", 403)
	call(path, strings.Replace(order, id, other.account, 1), "", 403)
	call(path+"?env=test", order, "", 400)
	call(path+"/batch", order, "", 404)
	call(path, strings.Replace(order, "1.243", "1.2431", 1), "", 400)
	call(path, strings.Replace(order, "1.243", "1.243000000000000001", 1), "", 400)
	call(path, strings.Replace(order, "submit-key", "", 1), "", 400)
	call(path, order, "", 409) // no reply checkpoint
	put(streams.Reply, fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"reply","message_id":"asset-%s","origin_message_id":"asset-query","request_id":"asset","produced_at":%q,"action":"account.asset.query","result_type":"asset_page","status":"completed","chunk":{"is_last":true},"routing":{"env":"test","broker_id":"huaxin","gateway_id":%q,"account_id":%q},"payload":{"account":{"account_id":%q,"cash_total":800,"cash_available":701,"net_asset":889}}}`, id, time.Now().Format(time.RFC3339Nano), id, id, id))
	if b := call("/v1/accounts/"+id+"/status", "", "", 200); !strings.Contains(b, "orders.explicit_command_ids.v1") || !strings.Contains(b, `"trading_enabled":true`) {
		t.Fatal(b)
	}
	status := "/v1/operations/status?account_id=" + id
	// This TEST ledger also holds older imports for the same account number.
	// They must neither consume today's capacity nor invalidate the SDK read.
	legacy := strings.Replace(streams.CmdTrade, ":test:", ":prod:", 1)
	yesterday := timeutil.Now().AddDate(0, 0, -1)
	prev := yesterday.Format(time.DateOnly)
	historical := fmt.Sprintf(`{"payload":{"orders":[{"trade_date":%q},{"trade_date":%q}]}}`, prev, prev)
	if err := repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{
		StreamRef: ledger.StreamRef{Key: legacy, ID: "1-0"}, ReceivedAt: yesterday,
		Direction: "in", Role: "cmd.trade", MessageType: "command", Action: "order.batch.submit",
		AccountID: id, BodyText: historical, Body: json.RawMessage(historical),
	}); err != nil {
		t.Fatal(err)
	}
	if v := readTraffic(); !v.Complete || v.Generation != 1 || v.Counts == nil || *v.Counts != (traffic.Counts{}) ||
		v.Remaining == nil || v.Remaining.CancelNow != 0 || v.Remaining.Daily != 2 {
		t.Fatal(v)
	}
	for _, tc := range []struct {
		name, stream, body string
		received           time.Time
	}{
		{"mixed_days", legacy, strings.Replace(historical, prev, h.day, 1), yesterday},
		{"unattributed_child", legacy, strings.Replace(historical, prev, "", 1), yesterday},
		{"recent_wrong_route", legacy, historical, timeutil.Now()},
		{"wrong_account_stream", legacy + "-other", historical, yesterday},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := h.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, `INSERT INTO raw_stream_messages
				(stream_key,stream_id,direction,stream_role,action,account_id,received_at,body,body_text)
				VALUES ($1,'2-0','in','cmd.trade','order.batch.submit',$2,$3,$4::text::jsonb,$4)`,
				tc.stream, id, tc.received, tc.body); err != nil {
				t.Fatal(err)
			}
			scope := h.scope()
			if _, counts, err := scope.Observe(ctx, tx); err != nil || counts != nil {
				t.Fatalf("ambiguous archive exposed capacity: %+v, %v", counts, err)
			}
			if _, err := scope.Check(ctx, tx, false, 1); err != traffic.ErrUnavailable {
				t.Fatalf("ambiguous archive admission: %v", err)
			}
		})
	}
	feePath := fees + id + "&effective_on=20261010&limit=500&status=active"
	bodies, err := json.Marshal(map[string]json.RawMessage{
		budget:              json.RawMessage(call(budget, "", "", 200)),
		feePath:             json.RawMessage(call(feePath, "", "", 200)),
		account + "/status": json.RawMessage(call(account+"/status", "", "", 200)),
	})
	if err != nil {
		t.Fatal(err)
	}
	sdk("budget", string(bodies))
	if b := call(status, "", "", 200); !strings.Contains(b, `"order_entry_ready":true`) {
		t.Fatal(b)
	}
	reconnect.Store(true)
	call(path, order, "", 409)
	if h.cache.XLen(ctx, streams.CmdTrade).Val() != 0 {
		t.Fatal("crossed connection generation")
	}
	submit := call(path, order, testSecuritiesOrigin, 202)
	again := call(path, sdk("submit", submit), "", 200)
	if !strings.Contains(again, `"replayed":true`) || !strings.Contains(submit, `"idempotency_key":"submit-key"`) {
		t.Fatal(submit, again)
	}
	call(path, strings.Replace(order, "1.243", "1.244", 1), "", 409)
	if _, err := h.db.ExecContext(ctx, `UPDATE orders SET status='working',gateway_status='working',leaves_qty=100,
		adapter_context=jsonb_build_object('counter_session_id',$2::text) WHERE account_id=$1 AND gateway_order_id='sample'`, id, "s"+id); err != nil {
		t.Fatal(err)
	}
	policy(true)
	if v := readTraffic(); !v.Complete || !v.Paused || v.Generation != 2 || v.PolicyRevision != 2 ||
		v.Counts.Orders != 1 || v.ActiveOrders != 1 || v.Remaining.CancelNow != 1 {
		t.Fatal(v)
	}
	if b := call(status, "", "", 200); !strings.Contains(b, "ORDER_ENTRY_PAUSED") {
		t.Fatal(b)
	}
	second := strings.NewReplacer("sample", "next", "submit-key", "next-key").Replace(order)
	if b := call(path, second, "", 409); !strings.Contains(b, "暂停") {
		t.Fatal(b)
	}
	cancel := fmt.Sprintf(`{"account_id":%q,"gateway_order_id":"sample","cancel_id":"cancel1","idempotency_key":"cancel-key"}`, id)
	call(path+"/foreign/cancel", cancel, "", 400)
	cancelled := call(path+"/sample/cancel", cancel, testSecuritiesOrigin, 202)
	call(path+"/sample/cancel", sdk("cancel", cancelled), "", 200)
	policy(false)
	if b := call(path, second, "", 409); !strings.Contains(b, "单日申报超限") {
		t.Fatal(b)
	}
	if v := readTraffic(); !v.Complete || v.Paused || v.Counts.Orders != 1 || v.Counts.Cancels != 1 ||
		v.Remaining.Daily != 0 || v.Remaining.CancelNow != 0 {
		t.Fatal(v)
	}
	rows, err := h.cache.XRange(ctx, streams.CmdTrade, "-", "+").Result()
	if err != nil || len(rows) != 2 {
		t.Fatal("unexpected publications", len(rows), err)
	}
	for i, action := range []string{"order.submit", "order.cancel"} {
		var wire redisstream.CommandEnvelope
		if json.Unmarshal([]byte(rows[i].Values["body"].(string)), &wire) != nil || wire.Action != action {
			t.Fatal(wire.Action)
		}
		p := wire.Payload.(map[string]any)
		if p["account_id"] != id || p["gateway_order_id"] != "sample" || i == 0 && (p["strategy_id"] != "strategy" || p["client_order_id"] != "client") ||
			i == 1 && p["cancel_id"] != "cancel1" {
			t.Fatal("caller identity changed", p)
		}
	}
	unknown := func() {
		t.Helper()
		if v := readTraffic(); v.Complete || !v.PublicationUnknown || v.Counts != nil || v.Remaining != nil ||
			len(v.Reasons) != 1 || v.Reasons[0] != "publication_unknown" {
			t.Fatal(v)
		}
	}
	// A legacy batch is visible on the stream before its archive. Once it
	// lands, count both current-day children but not a different day.
	raw := fmt.Sprintf(`{"action":"order.batch.submit","message_id":"other-channel","payload":{"account_id":%q,"orders":[{"trade_date":%q},{"trade_date":%q},{"trade_date":%q}]}}`, id, h.day, h.day, prev)
	entry, err := h.cache.XAdd(ctx, &redis.XAddArgs{Stream: streams.CmdTrade, Values: map[string]any{"body": raw}}).Result()
	if err != nil {
		t.Fatal(err)
	}
	unknown()
	if err := repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{
		StreamRef: ledger.StreamRef{Key: streams.CmdTrade, ID: entry},
		Direction: "in", Role: "cmd.trade", MessageType: "command", Action: "order.batch.submit",
		AccountID: id, BodyText: raw, Body: json.RawMessage(raw),
	}); err != nil {
		t.Fatal(err)
	}
	if v := readTraffic(); !v.Complete || v.Counts.Orders != 3 || v.Counts.Cancels != 1 || v.Remaining.Daily != 0 {
		t.Fatal(v)
	}
	if _, err := h.db.ExecContext(ctx, `INSERT INTO securities_command_intents
		(environment,account_id,stream_key,action,message_id,idempotency_key,body_text,body_sha256,intent_sha256)
		VALUES ('test',$1,$2,'order.submit','uncertain','uncertain','{}',repeat('0',64),repeat('0',64))`, id, streams.CmdTrade); err != nil {
		t.Fatal(err)
	}
	unknown()
}
