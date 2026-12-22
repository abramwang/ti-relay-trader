package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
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

func checkSecuritiesOrders(t *testing.T, h, other *hxTerminal) {
	ctx, id := t.Context(), h.account
	s := testSecuritiesPortal(t, h, other)
	c := s.controls["test/"+id]
	c.grant.UnifiedOrders = true
	readers := id + "," + other.account
	if _, err := s.securitiesAPI(api.Dependencies{}, readers, ""); err == nil {
		t.Fatal("trading without verified account")
	}
	streams := redisstream.NewStreams(h.receiver.Accounts[0].StreamPrefix)
	pulse := h.cache.XRevRangeN(ctx, streams.HB, "+", "-", 1).Val()[0]
	ready := strings.NewReplacer("20261218", timeutil.Now().Format("20060102"), "hb-"+id, "ready-"+id,
		`"protocol":`, `"counter_session_id":"s`+id+`","protocol":`).Replace(pulse.Values["body"].(string))
	ready = strings.ReplaceAll(ready, `"trade_date":`, `"connection_generation":1,"trade_date":`)
	var reconnect atomic.Bool
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("security_ids") != "515300.SH" {
			http.NotFound(w, r)
			return
		}
		if reconnect.Swap(false) {
			next := strings.NewReplacer(`"connection_generation":1`, `"connection_generation":2`, "ready-"+id, "new-"+id).Replace(ready)
			if err := h.cache.XAdd(ctx, &redis.XAddArgs{Stream: streams.HB, Values: map[string]any{"body": next}}).Err(); err != nil {
				t.Error(err)
			}
		}
		fmt.Fprint(w, hxETFMeta)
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
	// The offline SDK transport consumes the portal's real response and
	// returns the exact request it encoded. Reuse that body against the same handler.
	sdk := func(action, response string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "python3", "-I", "-B", "-S", "../../tests/integration/sdk_account_discovery.py", "0.1.45", action)
		cmd.Stdin = strings.NewReader(response)
		body, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", action, err, body)
		}
		return string(body)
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
}
