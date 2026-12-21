package api

import (
	"encoding/json"
	"testing"

	"ti-relay-trader/internal/ledger"
)

func TestDailyReviewCountSources(t *testing.T) {
	flow := map[string]any{"account_id": "a", "snapshot": map[string]any{
		"positions_count": 601, "positions_scope": "ledger_pages_complete",
		"orders_count": 500, "orders_scope": "sample", "non_terminal_orders": 3,
		"fills_count": nil, "fills_scope": "unavailable",
	}}
	settled := map[string]any{
		"account_id": "a", "asset_snapshot_written": true,
		"positions_count": 0, "position_snapshots_written": 0,
		"orders_count": 951, "non_terminal_orders": 0, "fills_count": 0,
	}
	result := map[string]any{}
	run := &ledger.JobRun{Report: map[string]any{
		"accounts": []any{flow}, "settlement_snapshot": map[string]any{"result": result},
	}}
	check := func(positions, orders, fills, open string) {
		t.Helper()
		s := dailyReviewSnapshot(run, "settlement_snapshot", "a")
		src := s.CountSources
		if src["positions_count"] != positions || src["orders_count"] != orders ||
			src["fills_count"] != fills || src["non_terminal_orders"] != open {
			t.Fatalf("count sources: %v", src)
		}
	}
	check("ledger_pages_complete", "sample", "unavailable", "sample")
	observed := flow["snapshot"].(map[string]any)
	observed["orders_scope"], observed["fills_scope"] = "ledger_pages_complete", "ledger_pages_complete"
	observed["orders_count"], observed["fills_count"] = 590, 1001
	check("ledger_pages_complete", "ledger_pages_complete", "ledger_pages_complete", "ledger_pages_complete")
	observed["non_terminal_orders"] = 591
	observed["positions_scope"] = "sample"
	check("unavailable", "ledger_pages_complete", "ledger_pages_complete", "unavailable")
	result["accounts"] = []any{settled}
	check("snapshot", "snapshot", "snapshot", "snapshot")
	s := dailyReviewSnapshot(run, "settlement_snapshot", "a")
	if s.OrdersCount != 951 || s.PositionsCount != 0 {
		t.Fatalf("settlement counts replaced by sample: %+v", s)
	}
	result["snapshot_only"] = true
	check("snapshot", "unavailable", "unavailable", "unavailable")
	delete(result, "snapshot_only")
	result["snapshot_type"] = "broker_close"
	check("snapshot", "unavailable", "unavailable", "unavailable")
	result["snapshot_type"] = "close"
	settled["position_snapshots_written"] = 1
	settled["non_terminal_orders"] = 952
	check("unavailable", "snapshot", "snapshot", "unavailable")
	for _, invalid := range []any{nil, "0", false, -1, 1.5, json.Number("1e30")} {
		settled["orders_count"] = invalid
		check("unavailable", "unavailable", "snapshot", "unavailable")
	}
	settled["orders_count"] = float64(0)
	settled["errors"] = []any{"query failed"}
	check("unavailable", "unavailable", "unavailable", "unavailable")
	delete(settled, "errors")
	settled["asset_snapshot_written"] = false
	check("unavailable", "unavailable", "unavailable", "unavailable")
	delete(result, "accounts")
	flow["snapshot"] = map[string]any{"positions_count": 500, "orders_count": 0}
	check("unavailable", "unavailable", "unavailable", "unavailable")
}
