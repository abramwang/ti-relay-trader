package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/events"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
)

func TestPortalSecuritiesAccountRouting(t *testing.T) {
	live := config.Config{Service: config.ServiceConfig{Environment: config.EnvironmentProduction, Mode: config.ModeDocs},
		Accounts: []config.AccountRouteConfig{
			{AccountID: "live", BrokerID: "huaxin", GatewayID: "gw", Enabled: true, TradingEnabled: true},
			{AccountID: "another", BrokerID: "huaxin", GatewayID: "gw", Enabled: true},
		}}
	const id = "00000001"
	orders, paperOrders := &fakeOrderSubmitter{}, &fakeOrderSubmitter{}
	orders.result.MessageID, orders.batchResult.MessageID, orders.cancelResult.MessageID = "new", "batch", "cancel"
	prod := Dependencies{Orders: orders, Settlements: &fakeSettlementStore{commandStatus: ledger.CommandStatus{AccountID: "live"}}}
	ops := &fakeOperationsService{snapshot: redisstream.RuntimeSnapshot{Gateways: []redisstream.GatewayRuntimeStatus{
		{AccountID: "another", BrokerID: "huaxin", GatewayID: "gw"},
		{AccountID: "live", BrokerID: "huaxin", GatewayID: "gw"},
	}}}
	prod.Operations = ops
	store := &fakeSettlementStore{commandStatus: ledger.CommandStatus{AccountID: id}}
	healthy := func(context.Context) error { return nil }
	paper := SecuritiesProfile{
		Config: config.Config{Service: config.ServiceConfig{Environment: config.EnvironmentTest, Mode: config.ModeAPI},
			Redis: config.RedisConfig{Env: "test"},
			Accounts: []config.AccountRouteConfig{{AccountID: id, GatewayID: id, BrokerID: "huaxin", Enabled: true,
				StreamPrefix: "relay:test:v1:huaxin:" + id}}},
		Dependencies: Dependencies{
			Orders: paperOrders, Settlements: store, DatabasePing: healthy, RedisPing: healthy, WorkerPing: healthy,
			EventBridgePing: func(context.Context) error { return errors.New("offline") },
			AccountEvents:   func(string) *events.Hub { t.Fatal("disconnected stream must not subscribe"); return nil },
			AccountGateway: func(context.Context, string) (redisstream.GatewayRuntimeStatus, error) {
				return redisstream.GatewayRuntimeStatus{AccountID: id, GatewayID: id, BrokerID: "huaxin", OrderEntryReady: true}, nil
			},
		},
	}
	log := slog.New(slog.DiscardHandler)
	for _, invalid := range []string{"duplicate", "overlap", "trading", "noBridge", "badPrefix"} {
		reader := paper
		a := reader.Config.Accounts[0]
		switch invalid {
		case "overlap":
			a.AccountID, a.GatewayID, a.StreamPrefix = "live", "live", "relay:test:v1:huaxin:live"
		case "trading":
			a.TradingEnabled = true
		case "noBridge":
			reader.Dependencies.AccountEvents = nil
		case "badPrefix":
			a.StreamPrefix = "relay:prod:v1:huaxin:" + id
		}
		reader.Config.Accounts = []config.AccountRouteConfig{a}
		readers := []SecuritiesProfile{reader}
		if invalid == "duplicate" {
			readers = append(readers, reader)
		}
		if _, err := NewWithSecuritiesReads(live, log, prod, readers); err == nil {
			t.Fatal("reader accepted:", invalid)
		}
	}
	handler, err := NewWithSecuritiesReads(live, log, prod, []SecuritiesProfile{paper})
	if err != nil {
		t.Fatal(err)
	}
	check := func(method, url, body string, want int) string {
		t.Helper()
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, httptest.NewRequest(method, url, strings.NewReader(body)))
		if out.Code != want {
			t.Fatalf("%s %s: got %d want %d: %.300s", method, url, out.Code, want, out.Body.String())
		}
		return out.Body.String()
	}
	get := func(path string) string { return check("GET", "/v1/"+path, "", 200) }
	if list := get("accounts"); strings.Contains(list, id) || !strings.Contains(list, `"profiled":false`) ||
		strings.Index(list, "live") > strings.Index(list, "another") {
		t.Fatal("changed legacy discovery", list)
	}
	if list := get("accounts?environment=test&asset_class=securities"); !strings.Contains(list, id) ||
		strings.Contains(list, "live") || !strings.Contains(list, `"profiled":true`) || !strings.Contains(list, `"performance_enabled":false`) {
		t.Fatal("wrong paper directory", list)
	}
	if status := get("accounts/" + id + "/status"); !strings.Contains(status, `"status":"degraded"`) ||
		!strings.Contains(status, trading.CapabilityAccountOrderReadiness) || strings.Contains(status, trading.CapabilityPositionCloseBaseline) {
		t.Fatal("wrong account contract", status)
	}
	if ready := get("accounts/" + id + "/readiness"); !strings.Contains(ready, `"order_entry_ready":false`) {
		t.Fatal("manual permission promoted to strategy", ready)
	}
	if status := get("operations/status?account_id=" + id); strings.Contains(status, "live") ||
		!strings.Contains(status, `"order_entry_ready":false`) || !strings.Contains(status, id) {
		t.Fatal("wrong paper operations", status)
	}
	if status := get("operations/status?account_id=live&force=true"); strings.Contains(status, "another") ||
		!strings.Contains(status, "live") || !ops.force {
		t.Fatal("wrong live operations", status)
	}
	if status := get("operations/status"); !strings.Contains(status, "another") || strings.Contains(status, id) {
		t.Fatal("changed production operations", status)
	}
	ops.snapshot.Gateways[1].ManagedAccountID = "another"
	check("GET", "/v1/operations/status?account_id=live", "", 503)
	get("accounts/live/asset?enrich=false")
	get("accounts/" + id + "/asset?enrich=false")
	get("orders?account_id=" + id + "&enrich=false")
	if orders.assetAccountID != "live" || paperOrders.assetAccountID != id || paperOrders.orderQuery.AccountID != id || orders.orderQuery.AccountID != "" {
		t.Fatal("incorrect ledger dispatch")
	}
	get("command-status/key")
	get("command-status/key?account_id=" + id)
	store.commandStatus.Replies = []ledger.CommandReplyStatus{{AccountID: "other"}}
	for _, tc := range []struct {
		url    string
		status int
	}{
		{"accounts/" + id + "/positions/baseline", 404},
		{"accounts/" + id + "/positions?account_id=live", 400},
		{"command-status/key?account_id=" + id, 404},
		{"command-status/key?account_id=another", 404},
		{"orders?account_id=" + id + "&account_id=live", 400},
		{"orders?account_id=" + id + "&env=production", 400},
		{"orders?ACCOUNT_ID=" + id, 400},
		{"orders?account_id=other", 404},
		{"events/stream?account_id=" + id, 503},
	} {
		check("GET", "/v1/"+tc.url, "", tc.status)
	}
	for _, path := range []string{"/v1/orders", "/v1/orders/batch", "/v1/orders/target/cancel"} {
		check("POST", path, `{"account_id":"00000001"}`, 403)
		check("POST", path+"?account_id="+id, `{"account_id":"live"}`, 400)
		check("POST", path, `{"account_id":"00000001","account_id":"live"}`, 400)
	}
	check("POST", "/v1/accounts/"+id+"/asset/refresh", "", 404)
	check("POST", "/v1/accounts/live/asset/refresh", `{"account_id":"00000001"}`, 400)
	for _, s := range []*fakeOrderSubmitter{orders, paperOrders} {
		if s.req.AccountID != "" || s.batchReq.AccountID != "" || s.cancelReq.AccountID != "" || s.refreshAssetAccountID != "" {
			t.Fatal("read-only account reached a sender")
		}
	}
	check("POST", "/v1/orders", `{"account_id":"live","price":12.34}`, 202)
	check("POST", "/v1/orders/batch", `{"account_id":"live"}`, 202)
	check("POST", "/v1/orders/target/cancel", `{"account_id":"live"}`, 202)
	if orders.req.Price != 12.34 || orders.batchReq.AccountID != "live" || orders.cancelReq.GatewayOrderID != "target" {
		t.Fatal("production did not receive original requests")
	}
}
