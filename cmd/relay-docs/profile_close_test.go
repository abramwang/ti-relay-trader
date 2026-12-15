package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ti-relay-trader/internal/api"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

func snapshotProfileRequest(t *testing.T, cfg config.Config, live *sql.DB, upstream string) profileCall {
	t.Helper()
	return profileRequest(t, snapshotProfileHandler(t, cfg, live, upstream))
}

func snapshotProfileHandler(t *testing.T, cfg config.Config, live *sql.DB, upstream string) http.Handler {
	t.Helper()
	client, err := market.NewMeridianClient(config.MarketConfig{BaseURL: upstream, TimeoutSeconds: 2})
	if err != nil {
		t.Fatal(err)
	}
	repo := ledger.NewRepository(live)
	cfg.Service.Mode = config.ModeAPI
	h, err := api.NewSecuritiesHandler([]api.SecuritiesProfile{{Config: cfg, Dependencies: api.Dependencies{Market: client, Jobs: repo, Settlements: repo}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func verifyProfileClose(t *testing.T, cfg config.Config, live, paper *sql.DB) {
	t.Helper()
	const bar = `{"security_id":"000001.SZ","trade_date":"20261012","close":10}`
	var bars atomic.Value
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		q := r.URL.Query()
		if r.URL.Path != "/v1/market/bars" || q.Get("security_ids") != "000001.SZ" || q.Get("start_date") != "20261012" || q.Get("end_date") != "20261012" ||
			q.Get("frequency") != "1d" || q.Get("adjustment") != "none" || q.Get("data_scope") != "historical" {
			t.Errorf("unexpected valuation request %v", r.URL)
			w.WriteHeader(400)
			return
		}
		fmt.Fprintf(w, `{"data":[%s]}`, bars.Load())
	}))
	defer upstream.Close()
	repo := ledger.NewRepository(live)
	call := snapshotProfileRequest(t, cfg, live, upstream.URL)
	ctx := t.Context()
	const path = "/v1/jobs/post_close_settlement/snapshots?account_ids=900004,900001"
	const baseline = "/v1/accounts/900001/positions/baseline?account_ids=900001,900004&trade_date="
	const body = `{"trade_date":"20261012","run_id":"close-2","capture_run_id":"capture-2"}`
	check := func(response string, want ...string) {
		t.Helper()
		for _, field := range want {
			if !strings.Contains(response, field) {
				t.Fatal("missing", field, response)
			}
		}
	}
	call("POST", path, body[:len(body)-1]+`,"price":10}`, "", 400)
	call("POST", path, strings.Replace(body, "capture-2", "capture-1", 1), "", 409)
	call("POST", strings.Replace(path, "900004,", "", 1), body, "", 409)
	call("POST", path, `{"trade_date":"20261013","run_id":"close-3","capture_run_id":"capture-3"}`, "", 409)
	first := call("POST", path, `{"trade_date":"20261009","run_id":"close-1","capture_run_id":"capture-1"}`, "", 202)
	check(first, `"status":"failed"`, `"snapshot_account_ids":["900001"]`, `"account_error_count":1`)
	if requests.Load() != 0 {
		t.Fatal("unexpected pricing for empty or invalid capture")
	}
	check(call("GET", baseline+"20261009", "", "", 200), `"completeness":"complete"`, `"missing_security_means_zero":true`, `"total_rows":0`)
	check(call("GET", strings.Replace(baseline, "/900001/", "/900004/", 1)+"20261009", "", "", 200), `"completeness":"unavailable"`, `"missing_security_means_zero":false`)
	check(call("GET", baseline+"20261012", "", "", 200), `"missing_security_means_zero":false`)
	for _, bad := range []string{"", bar + "," + bar, strings.Replace(bar, "20261012", "20261009", 1), strings.Replace(bar, "000001", "000002", 1), strings.Replace(bar, ":10}", ":0}", 1)} {
		bars.Store(bad)
		check(call("POST", path, body, "", 503), "verified historical closing prices unavailable")
	}
	bars.Store(bar)
	// The first account's cash was sampled at 15:01:05.000000789.
	// Include the earlier principal, not the later one, in this valuation.
	for i, second := range []int{4, 6} {
		id := fmt.Sprintf("repo-%d", i)
		order := trading.Order{AccountID: "900001", ClientOrderID: id, GatewayOrderID: id, OrderStreamID: id,
			TradeDate: "2026-10-12", Symbol: "204001", Exchange: "SH", TradeSide: trading.TradeSideSell,
			BusinessType: trading.BusinessTypeStock, LimitPrice: 1.5, OrderQty: 10, RequestID: id, IdempotencyKey: id,
			Status: trading.OrderStatusAccepted, GatewayStatus: trading.GatewayStatusAccepted}
		if err := repo.CreateOrder(ctx, order); err != nil {
			t.Fatal(err)
		}
		fill := trading.Fill{AccountID: "900001", FillID: id, GatewayOrderID: id, Symbol: "204001", Exchange: "SH",
			Price: 1.5, Qty: 10, TradeSide: trading.TradeSideSell, MatchedAt: time.Date(2026, 10, 12, 15, 1, second, 0, timeutil.Location())}
		if err := repo.InsertFill(ctx, fill, ledger.StreamRef{Key: "fixture", ID: fmt.Sprintf("300-%d", i)}, ledger.SourceRef{}); err != nil {
			t.Fatal(err)
		}
	}
	update := func(kind string, quantity int) {
		t.Helper()
		result, err := live.ExecContext(ctx, `UPDATE position_snapshots SET quantity=$1 WHERE trade_date='20261012' AND account_id='900004' AND snapshot_type=$2`, quantity, kind)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := result.RowsAffected(); n != 1 {
			t.Fatal("fixture row missing")
		}
	}
	update("broker_close", 34)
	call("POST", path, body, "", 409)
	update("broker_close", 33)
	check(call("POST", path, body, "", 202), `"snapshot_type":"close"`, `"status":"succeeded"`, `"position_snapshots":2`)
	call("POST", path, body, "", 409)
	call("POST", path, strings.Replace(body, "close-2", "replacement", 1), "", 409)
	check(call("GET", strings.Replace(path, "/snapshots", "/runs", 1)+"&trade_date=20261012", "", "", 200), `"capture_run_id":"capture-2"`)
	call("GET", "/v1/accounts/900001/positions/baseline?trade_date=20261012", "", "", 400)
	call("GET", strings.Replace(baseline, ",900004", "", 1)+"20261012", "", "", 409)
	call("GET", strings.Replace(baseline, "900001,", "", 1)+"20261012", "", "", 400)
	check(call("GET", baseline+"20261012", "", "", 200), `"completeness":"complete"`, `"capture_run_id":"capture-2"`, `"quantity":33`, `"execution_ready":false`, `"account_ids":["900001","900004"]`)
	for db, want := range map[*sql.DB]int{live: 2, paper: 0} {
		var assets, positions int
		err := db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM asset_snapshots WHERE snapshot_type='close' AND trade_date='20261012'
				AND ((account_id='900001' AND net_asset=1430 AND reverse_repo_receivable=1000) OR
					(account_id='900004' AND net_asset=430 AND reverse_repo_receivable=0))),
			(SELECT count(*) FROM position_snapshots WHERE snapshot_type='close' AND trade_date='20261012' AND market_value=330)`).Scan(&assets, &positions)
		if err != nil || assets != want || positions != want {
			t.Fatal("closing valuation", assets, positions, err)
		}
	}
	update("close", 34)
	check(call("GET", strings.Replace(baseline, "/900001/", "/900004/", 1)+"20261012", "", "", 200), `"missing_security_means_zero":false`, "snapshot_rows_differ_from_full_query")
	update("close", 33)
}
