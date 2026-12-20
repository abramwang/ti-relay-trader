package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/performance"
)

func TestCompareCurrentReadOnlyFlags(t *testing.T) {
	for _, args := range [][]string{
		{"-compare-current"}, {"-compare-current", "-persist"},
		{"-compare-current", "-preview-chain", "-persist"},
		{"-compare-current", "-preview-chain", "-accounts", "fixture,fixture"},
	} {
		err := runPerformanceRebuild(append(args, "-config", "/missing"))
		if err == nil || !(strings.Contains(err.Error(), "-preview-chain") || strings.Contains(err.Error(), "duplicate account")) {
			t.Fatalf("expected rejection before reading configuration: %v", err)
		}
	}
}

func TestCompareCurrentPerformance(t *testing.T) {
	const account, day = "fixture", "2026-10-09"
	row := ledger.PositionCostState{AccountID: account, TradeDate: day, CostBucket: "CORE", Symbol: "A", Exchange: "SH", ClosePrice: 9, BuyFee: 1}
	other := row
	other.Symbol = "B"
	nav := ledger.PerformanceNAV{
		AccountID: account, TradeDate: day, PerformanceNAVPK: 12, Version: 2, IsCurrent: true,
		Status: "provisional", Source: "stored", CloseEconomicNAV: 100, CumulativeNAV: 1.1,
		PnLComponents: map[string]any{"market_valuation": map[string]any{"price_source": "snapshot"}},
	}
	rec := ledger.NAVReconciliation{AccountID: account, TradeDate: day, PerformanceNAVPK: 12, ReconciliationID: "current", ObservedTradeDate: day, ProvisionalCloseNAV: 100}
	old := rec
	old.PerformanceNAVPK, old.ReconciliationID, old.ReviewedBy = 11, "old", "fixture"
	item := performanceRebuildItem{
		AccountID: account, TradeDate: day,
		Cost: performance.CostLedgerResult{AccountID: account, TradeDate: day, Status: "calculated", Positions: []ledger.PositionCostState{other, row}},
		NAV:  performance.EconomicNAVResult{AccountID: account, TradeDate: day, Status: "provisional", NAV: nav},
	}
	item.Cost.Positions[1].CalculatedAt = time.Now()
	item.NAV.NAV.Version, item.NAV.NAV.PerformanceNAVPK, item.NAV.NAV.Source = 3, 0, "preview"
	current := []ledger.PerformanceNAV{nav}
	rows := []ledger.PositionCostState{row, other}
	got, err := comparePerformanceDay(item, current, []ledger.NAVReconciliation{old, rec}, rows, true)
	if err != nil || len(got.CostChanges)+len(got.ChangedNAVFields)+len(got.Flags) != 0 || got.Reconciliation.ID != "current" || got.Reconciliation.Reviewed {
		t.Fatalf("metadata affected comparison: %+v %v", got, err)
	}

	item.NAV.NAV.CumulativeNAV = 1.100000000001
	item.NAV.NAV.PnLComponents = map[string]any{"market_valuation": map[string]any{"price_source": "daily", "external": nil}}
	got, err = comparePerformanceDay(item, current, []ledger.NAVReconciliation{old}, rows, true)
	want := []string{"cumulative_nav", "pnl_components.market_valuation.external", "pnl_components.market_valuation.price_source"}
	if err != nil || !slices.Equal(got.ChangedNAVFields, want) || len(got.CostChanges) != 0 ||
		got.Reconciliation != nil || !slices.Equal(got.Flags, []string{"missing_current_reconciliation", "later_days_require_nav_review"}) {
		t.Fatalf("incorrect NAV changes: %+v %v", got, err)
	}
	rec.ReviewedBy, rec.ObservedTradeDate = "fixture", "2026-10-12"
	item.Cost.Positions[0].Exchange = "SZ"
	item.Cost.Positions[1].BuyFee = 1.01
	got, err = comparePerformanceDay(item, current, []ledger.NAVReconciliation{rec}, rows, true)
	if err != nil || len(got.CostChanges) != 3 || !slices.Equal(got.CostChanges[0].Fields, []string{"buy_fee"}) ||
		got.CostChanges[1].Kind != "stored_only" || got.CostChanges[2].Kind != "preview_only" ||
		!slices.Equal(got.Flags, []string{"reviewed_reconciliation", "different_observation_day", "later_days_require_nav_review", "later_days_require_cost_review"}) {
		t.Fatalf("missing changes: %+v %v", got, err)
	}
	got, err = comparePerformanceDay(item, nil, nil, rows, false)
	if err != nil || got.Current != nil || got.ChangedNAVFields != nil || !slices.Contains(got.Flags, "ledger_rows_without_current_nav") {
		t.Fatalf("missing NAV treated as an empty match: %+v %v", got, err)
	}
	if _, err = comparePerformanceDay(item, current, []ledger.NAVReconciliation{rec, rec}, rows, false); err == nil {
		t.Fatal("duplicate reconciliation accepted")
	}
	for _, bad := range [][]ledger.PositionCostState{{row, row}, {{AccountID: "different", TradeDate: day, Symbol: "A", Exchange: "SH", CostBucket: "CORE"}}} {
		if _, err = comparePerformanceDay(item, current, nil, bad, false); err == nil {
			t.Fatal("invalid cost identity accepted")
		}
	}
}
