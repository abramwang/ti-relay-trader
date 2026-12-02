package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

type settlementPagedFills struct {
	*fakeOrderSubmitter
	calls int
	t     *testing.T
}

func (s *settlementPagedFills) ListFills(_ context.Context, q trading.FillQuery) (orderflow.ListFillsResult, error) {
	s.calls++
	if q.Symbol != "" || !q.History || q.AccountID != "a" {
		s.t.Errorf("settlement must reuse the full fill query: %+v", q)
		return orderflow.ListFillsResult{}, fmt.Errorf("unexpected per-security query")
	}
	offset, _ := strconv.Atoi(q.Cursor)
	result := orderflow.ListFillsResult{Fills: []trading.Fill{}}
	for i := offset; i < 1244 && len(result.Fills) < q.Limit; i++ {
		side := trading.TradeSideBuy
		if i%2 == 1 {
			side = trading.TradeSidePurchase
		}
		result.Fills = append(result.Fills, trading.Fill{FillID: fmt.Sprint(i), AccountID: "a", Symbol: fmt.Sprintf("%06d", i/2), Exchange: "SH", TradeSide: side, Qty: 50, Price: 10})
	}
	result.Count = len(result.Fills)
	if offset+result.Count < 1244 {
		result.NextCursor = strconv.Itoa(offset + result.Count)
	}
	return result, nil
}

func TestSettlementValuationUsesFullFillsAndIndependentMarketBudget(t *testing.T) {
	calls := 0
	market := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/market/snapshots" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		calls++
		if calls == 1 {
			// Valid settlement data can take longer than the UI's 3s budget.
			select {
			case <-time.After(3100 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		rows := []map[string]any{}
		for _, id := range strings.Split(r.URL.Query().Get("security_ids"), ",") {
			rows = append(rows, map[string]any{"security_id": id, "open": 11, "last": 12})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": rows})
	}))
	defer market.Close()
	now := timeutil.Now()
	store := &pagedBaselinePositions{count: 622, fakeSettlementStore: &fakeSettlementStore{
		assetSnapshotResult: trading.Asset{AccountID: "a", CashTotal: 1000, UpdatedAt: now},
	}}
	orders := &settlementPagedFills{fakeOrderSubmitter: &fakeOrderSubmitter{}, t: t}
	cfg := config.Default()
	cfg.Market.BaseURL = market.URL
	handler := NewWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Orders: orders, Settlements: store})
	req := httptest.NewRequest(http.MethodPost, "/v1/settlements/snapshots", strings.NewReader(fmt.Sprintf(`{"account_ids":["a"],"trade_date":%q,"snapshot_type":"close","input_snapshot_type":"broker_close"}`, now.Format("2006-01-02"))))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted || len(store.positionSnapshots) != 622 || len(store.assetSnapshots) != 1 {
		t.Fatalf("close publication failed: %d %s", rec.Code, rec.Body.String())
	}
	if orders.calls != 3 || calls != 4 || store.calls != 2 {
		t.Fatalf("queries: fills=%d market=%d positions=%d", orders.calls, calls, store.calls)
	}
	for _, row := range store.positionSnapshots {
		if row.position.MarketValue != 1200 || row.position.AvgCost != 10 || row.position.DayUnrealizedPnL != 200 {
			t.Fatalf("valuation/cost: %+v", row.position)
		}
	}
}

func TestSettlementBuyCostsOnlyIncludesPositiveBuyFacts(t *testing.T) {
	fills := []trading.Fill{
		{Symbol: "a", Exchange: "SH", TradeSide: trading.TradeSideBuy, Qty: 2, Price: 10},
		{Symbol: "a", Exchange: "SH", TradeSide: trading.TradeSidePurchase, Qty: 3, Price: 20},
		{Symbol: "a", Exchange: "SH", TradeSide: trading.TradeSideSell, Qty: 10, Price: 30},
		{Symbol: "a", Exchange: "SH", TradeSide: trading.TradeSideBuy, Qty: -1, Price: 10},
		{Symbol: "a", Exchange: "SH", TradeSide: trading.TradeSideBuy, Qty: 1, Price: 0},
	}
	cost := settlementBuyCosts(fills)[securityID("a", "SH")]
	if cost.qty != 5 || cost.amount != 80 {
		t.Fatalf("cost = %+v", cost)
	}
}

func TestSettlementJobAccountFailureIsNotBatchSuccess(t *testing.T) {
	for _, tc := range []struct {
		name, status, want string
		dry                bool
		account            map[string]any
	}{
		{"error", "", "failed", false, map[string]any{"account_id": "a", "errors": []string{"close market valuation missing"}}},
		{"explicit success", "succeeded", "failed", false, map[string]any{"account_id": "a", "asset_snapshot_written": false}},
		{"short publication", "", "failed", false, map[string]any{"account_id": "a", "asset_snapshot_written": true, "positions_count": 622, "position_snapshots_written": 500}},
		{"complete empty", "", "succeeded", false, map[string]any{"account_id": "a", "asset_snapshot_written": true, "positions_count": 0, "position_snapshots_written": 0}},
		{"dry run", "", "succeeded", true, map[string]any{"account_id": "a", "asset_snapshot_written": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := map[string]any{"ok": true, "dry_run": tc.dry, "settlement_snapshot": map[string]any{"result": map[string]any{"status": "completed", "accounts": []any{tc.account}}}}
			run, err := jobRunFromRequest(JobRunRequest{JobName: "post_close_settlement", Status: tc.status, Report: report})
			if err != nil || run.Status != tc.want || (tc.want == "failed" && run.ErrorSummary == "") {
				t.Fatalf("run = %+v, err = %v", run, err)
			}
		})
	}
}
