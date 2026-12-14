package performance

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

func TestCalculateContributionsUsesPositionCashFlowIdentity(t *testing.T) {
	store := &fakePerformanceStore{
		fills: []trading.Fill{
			{
				FillID:         "stock-buy",
				AccountID:      "acct-1",
				GatewayOrderID: "buy-order",
				Symbol:         "600000",
				Exchange:       trading.ExchangeSH,
				TradeSide:      trading.TradeSideBuy,
				BusinessType:   trading.BusinessTypeStock,
				Price:          10,
				Qty:            100,
				Fee:            1,
			},
			{
				FillID:         "stock-sell",
				AccountID:      "acct-1",
				GatewayOrderID: "sell-order",
				Symbol:         "600000",
				Exchange:       trading.ExchangeSH,
				TradeSide:      trading.TradeSideSell,
				BusinessType:   trading.BusinessTypeStock,
				Price:          12,
				Qty:            150,
				Fee:            2,
			},
		},
		positions: map[string][]trading.Position{
			"open": {{
				AccountID: "acct-1",
				Symbol:    "600000",
				Exchange:  trading.ExchangeSH,
				Quantity:  100,
			}},
			"close": {{
				AccountID:   "acct-1",
				Symbol:      "600000",
				Exchange:    trading.ExchangeSH,
				Quantity:    50,
				MarketValue: 550,
			}},
		},
		daily: ledger.DailyPerformance{
			AccountID:    "acct-1",
			TradeDate:    "2026-07-24",
			OpenNetAsset: 100000,
			NetAsset:     100447,
		},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{
			StatusCode: 200,
			Payload: map[string]any{"data": []any{map[string]any{
				"security_id":     "600000.SH",
				"name":            "浦发银行",
				"instrument_type": "stock",
			}}},
		},
		bars: market.MeridianResponse{
			StatusCode: 200,
			Payload: map[string]any{"data": []any{map[string]any{
				"security_id": "600000.SH",
				"pre_close":   9.0,
				"close":       11.0,
			}}},
		},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateContributions(context.Background(), "acct-1", "20260724")
	if err != nil {
		t.Fatalf("CalculateContributions() error = %v", err)
	}
	if len(result.Contributions) != 1 {
		t.Fatalf("contributions = %#v", result.Contributions)
	}
	item := result.Contributions[0]
	if item.StrategyType != StrategyStockCrossSection || item.Name != "浦发银行" {
		t.Fatalf("identity = %#v", item)
	}
	if item.GrossContribution == nil || *item.GrossContribution != 450 {
		t.Fatalf("gross contribution = %#v, want 450", item.GrossContribution)
	}
	if item.NetContribution == nil || *item.NetContribution != 447 {
		t.Fatalf("net contribution = %#v, want 447", item.NetContribution)
	}
	if item.FeeSource != "actual" || result.Summary.NetContribution != 447 {
		t.Fatalf("fees/summary = %#v / %#v", item, result.Summary)
	}
	if !result.Summary.FeeCoverageComplete || result.Summary.FeeRequiredOrders != 2 || result.Summary.FeeCoveredOrders != 2 {
		t.Fatalf("fee coverage = %#v", result.Summary)
	}
	if len(marketClient.queries) < 2 {
		t.Fatalf("market queries = %#v", marketClient.queries)
	}
	barQuery := marketClient.queries[1]
	if barQuery.Get("start_date") != "20260724" || barQuery.Get("end_date") != "20260724" || barQuery.Get("trade_date") != "" {
		t.Fatalf("bar query = %s", barQuery.Encode())
	}
}

func TestCalculateContributionsCoalescesConcurrentRequests(t *testing.T) {
	store := &blockingPerformanceStore{
		fakePerformanceStore: &fakePerformanceStore{dailyErr: sql.ErrNoRows},
		started:              make(chan struct{}),
		release:              make(chan struct{}),
	}
	service, err := New(Options{Store: store})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	const workers = 8
	start := make(chan struct{})
	results := make(chan error, workers)
	for range workers {
		go func() {
			<-start
			_, callErr := service.CalculateContributions(context.Background(), "acct-1", "20260724")
			results <- callErr
		}()
	}
	close(start)
	select {
	case <-store.started:
	case <-time.After(time.Second):
		t.Fatal("contribution calculation did not reach the store")
	}
	time.Sleep(50 * time.Millisecond)
	close(store.release)
	for range workers {
		if callErr := <-results; callErr != nil {
			t.Fatalf("CalculateContributions() error = %v", callErr)
		}
	}
	if calls := store.calls.Load(); calls != 1 {
		t.Fatalf("ListOrders() calls = %d, want 1", calls)
	}
}

func TestContributionFeeForFillChargesAuthoritativeOrderFeeOnce(t *testing.T) {
	feeAsOf := time.Date(2026, 8, 1, 15, 1, 0, 0, timeutil.Location())
	authoritative := authoritativeOrderFees([]ledger.OrderFeeRecord{{
		GatewayOrderID:      "gw-fee-1",
		FeeRecordID:         "fee-1",
		TotalFee:            6.25,
		FeeComplete:         true,
		AssociationComplete: true,
		FeeSource:           "broker_order_fund_detail",
		FeeAsOf:             feeAsOf,
	}})
	consumed := make(map[string]contributionOrderFeeState)
	fill := trading.Fill{GatewayOrderID: "gw-fee-1", Price: 10, Qty: 100}

	first := contributionFeeForFill(fill, contributionInstrument{}, nil, authoritative, consumed)
	second := contributionFeeForFill(fill, contributionInstrument{}, nil, authoritative, consumed)

	if first.actual != 6.25 || first.effective != 6.25 || first.source != "actual_order_fee:broker_order_fund_detail" {
		t.Fatalf("first fee = %#v", first)
	}
	if second.actual != 0 || second.effective != 0 || second.source != "" {
		t.Fatalf("second fee duplicated = %#v", second)
	}
}

func TestLoadContributionInstrumentsFallsBackToCurrentLevel1Snapshot(t *testing.T) {
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "instrument_type": "stock",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{}}},
		snapshots: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "trade_date": 20260803, "pre_close": 9.54, "last": 9.67,
		}}}},
	}
	service, err := New(Options{
		Store:  &fakePerformanceStore{},
		Market: marketClient,
		Now: func() time.Time {
			return time.Date(2026, 8, 3, 17, 45, 0, 0, timeutil.Location())
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	instruments, flags := service.loadContributionInstruments(context.Background(), "2026-08-03", []string{"600000.SH"})
	instrument := instruments["600000.SH"]
	if !instrument.HasPreClose || !instrument.HasClose || instrument.PreClose != 9.54 || instrument.Close != 9.67 {
		t.Fatalf("instrument = %#v", instrument)
	}
	if instrument.PriceSource != "meridian_level1_snapshot" || !containsString(flags, "meridian_level1_close_fallback") {
		t.Fatalf("price source/flags = %q / %#v", instrument.PriceSource, flags)
	}
	if len(marketClient.queries) != 3 {
		t.Fatalf("market queries = %#v", marketClient.queries)
	}
	snapshotQuery := marketClient.queries[2]
	if snapshotQuery.Get("trade_date") != "20260803" || snapshotQuery.Get("data_scope") != "realtime" || snapshotQuery.Get("market_level") != "level1" {
		t.Fatalf("snapshot query = %s", snapshotQuery.Encode())
	}
}

func TestLoadContributionInstrumentsFallsBackToCurrentLevel1WhenDailyArchiveIsIncomplete(t *testing.T) {
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "instrument_type": "stock",
		}}}},
		bars: market.MeridianResponse{StatusCode: 503, Payload: map[string]any{"error": map[string]any{
			"code": "archive_incomplete", "message": "daily partition is not published",
		}}},
		snapshots: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "trade_date": 20260826, "pre_close": 9.54, "last": 9.67,
		}}}},
	}
	service, err := New(Options{
		Store:  &fakePerformanceStore{},
		Market: marketClient,
		Now: func() time.Time {
			return time.Date(2026, 8, 26, 15, 56, 0, 0, timeutil.Location())
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	instruments, flags := service.loadContributionInstruments(context.Background(), "2026-08-26", []string{"600000.SH"})
	instrument := instruments["600000.SH"]
	if !instrument.HasPreClose || !instrument.HasClose || instrument.PreClose != 9.54 || instrument.Close != 9.67 {
		t.Fatalf("instrument = %#v", instrument)
	}
	if instrument.PriceSource != "meridian_level1_snapshot" {
		t.Fatalf("price source = %q", instrument.PriceSource)
	}
	if !containsString(flags, "meridian_daily_bars_unavailable") || !containsString(flags, "meridian_level1_close_fallback") {
		t.Fatalf("flags = %#v", flags)
	}
	if len(marketClient.queries) != 3 {
		t.Fatalf("market queries = %#v", marketClient.queries)
	}
}

func TestLoadContributionInstrumentsDoesNotUseLevel1ForHistoricalDate(t *testing.T) {
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "instrument_type": "stock",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{}}},
		snapshots: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "trade_date": 20260801, "pre_close": 9.54, "last": 9.67,
		}}}},
	}
	service, err := New(Options{
		Store:  &fakePerformanceStore{},
		Market: marketClient,
		Now: func() time.Time {
			return time.Date(2026, 8, 3, 17, 45, 0, 0, timeutil.Location())
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	instruments, flags := service.loadContributionInstruments(context.Background(), "2026-08-01", []string{"600000.SH"})
	if instruments["600000.SH"].HasPreClose || instruments["600000.SH"].HasClose {
		t.Fatalf("historical instrument = %#v", instruments["600000.SH"])
	}
	if containsString(flags, "meridian_level1_close_fallback") || len(marketClient.queries) != 2 {
		t.Fatalf("historical flags/queries = %#v / %#v", flags, marketClient.queries)
	}
}

func TestCalculateOrderFeeDayCoverageRequiresEveryExecutedOrder(t *testing.T) {
	fills := []trading.Fill{
		{FillID: "fill-1", GatewayOrderID: "order-1", Price: 10, Qty: 100},
		{FillID: "fill-2", GatewayOrderID: "order-1", Price: 10.1, Qty: 100},
		{
			FillID:         "fill-3",
			GatewayOrderID: "order-2",
			Price:          12,
			Qty:            100,
			AdapterContext: map[string]any{
				"fee_complete": true,
				"fee_source":   "broker_trade_query",
			},
		},
	}
	authoritative := authoritativeOrderFees([]ledger.OrderFeeRecord{{
		GatewayOrderID:      "order-1",
		FeeRecordID:         "fee-1",
		TotalFee:            5,
		FeeComplete:         true,
		AssociationComplete: true,
		FeeSource:           "broker_order_fund_detail",
		FeeAsOf:             time.Now(),
	}})

	coverage := calculateOrderFeeDayCoverage(fills, authoritative)
	if !coverage.complete || coverage.requiredOrders != 2 || coverage.coveredOrders != 2 || coverage.source != "broker_order_or_fill" {
		t.Fatalf("complete coverage = %#v", coverage)
	}

	delete(authoritative, "order-1")
	coverage = calculateOrderFeeDayCoverage(fills, authoritative)
	if coverage.complete || coverage.requiredOrders != 2 || coverage.coveredOrders != 1 || coverage.source != "broker_statement_pending" {
		t.Fatalf("incomplete coverage = %#v", coverage)
	}
}

func TestCalculateOrderFeeDayCoverageAllowsNoTradeDay(t *testing.T) {
	coverage := calculateOrderFeeDayCoverage(nil, nil)
	if !coverage.complete || coverage.requiredOrders != 0 || coverage.coveredOrders != 0 || coverage.source != "not_applicable" {
		t.Fatalf("coverage = %#v", coverage)
	}
}

func TestCalculateContributionFillFeeDoesNotTrustUnavailableFee(t *testing.T) {
	fee := calculateContributionFillFee(trading.Fill{
		Fee: 3,
		AdapterContext: map[string]any{
			"fee_complete": false,
			"fee_source":   "unavailable",
		},
	}, contributionInstrument{}, nil)
	if fee.actual != 0 || fee.source != "missing" || !containsString(fee.flags, "missing_fee_rule") {
		t.Fatalf("fee = %#v", fee)
	}
}

func TestCalculateOrderFeeDayCoverageUsesOneRecordPerOrder(t *testing.T) {
	fees := authoritativeOrderFees([]ledger.OrderFeeRecord{{
		GatewayOrderID:      "gw-covered",
		FeeRecordID:         "fee-covered",
		TotalFee:            6.25,
		FeeComplete:         true,
		AssociationComplete: true,
		FeeSource:           "broker_order_fund_detail",
		FeeAsOf:             time.Date(2026, 8, 3, 15, 1, 0, 0, timeutil.Location()),
	}})
	coverage := calculateOrderFeeDayCoverage([]trading.Fill{
		{FillID: "fill-1", GatewayOrderID: "gw-covered"},
		{FillID: "fill-2", GatewayOrderID: "gw-covered"},
		{FillID: "fill-3", GatewayOrderID: "gw-missing"},
	}, fees)

	if coverage.requiredOrders != 2 || coverage.coveredOrders != 1 || coverage.complete {
		t.Fatalf("coverage = %#v", coverage)
	}
	if coverage.source != "broker_statement_pending" {
		t.Fatalf("coverage source = %q", coverage.source)
	}
}

func TestCalculateOrderFeeDayCoverageAcceptsCompleteFillFeeAndNoTradeDay(t *testing.T) {
	noTrades := calculateOrderFeeDayCoverage(nil, nil)
	if !noTrades.complete || noTrades.requiredOrders != 0 || noTrades.source != "not_applicable" {
		t.Fatalf("no-trade coverage = %#v", noTrades)
	}

	fillCoverage := calculateOrderFeeDayCoverage([]trading.Fill{{
		FillID:         "fill-zero-fee",
		GatewayOrderID: "gw-zero-fee",
		Fee:            0,
		AdapterContext: map[string]any{
			"fee_complete": true,
			"fee_source":   "broker_fill_detail",
		},
	}}, nil)
	if !fillCoverage.complete || fillCoverage.coveredOrders != 1 || fillCoverage.source != "broker_order_or_fill" {
		t.Fatalf("fill coverage = %#v", fillCoverage)
	}
}

func TestCalculateContributionsInfersETFT0GroupAndUsesHistoricalIOPV(t *testing.T) {
	location := timeutil.Location()
	buyTime := time.Date(2026, 7, 24, 10, 0, 0, 0, location)
	redeemTime := time.Date(2026, 7, 24, 10, 7, 35, 0, location)
	store := &fakePerformanceStore{
		orders: []trading.Order{
			{
				AccountID:      "acct-1",
				GatewayOrderID: "etf-buy",
				Symbol:         "159915",
				Exchange:       trading.ExchangeSZ,
				TradeSide:      trading.TradeSideBuy,
				BusinessType:   trading.BusinessTypeStock,
				OrderQty:       1_000_000,
				AcceptedAt:     buyTime,
			},
			{
				AccountID:      "acct-1",
				GatewayOrderID: "etf-redeem",
				Symbol:         "159915",
				Exchange:       trading.ExchangeSZ,
				TradeSide:      trading.TradeSideRedemption,
				BusinessType:   trading.BusinessTypeETF,
				OrderQty:       1_000_000,
				AcceptedAt:     redeemTime,
			},
		},
		fills: []trading.Fill{
			{
				FillID:         "etf-buy-fill",
				AccountID:      "acct-1",
				GatewayOrderID: "etf-buy",
				Symbol:         "159915",
				Exchange:       trading.ExchangeSZ,
				TradeSide:      trading.TradeSideBuy,
				BusinessType:   trading.BusinessTypeStock,
				Price:          4.8,
				Qty:            1_000_000,
				MatchedAt:      buyTime,
			},
			{
				FillID:         "redeem-a",
				AccountID:      "acct-1",
				GatewayOrderID: "etf-redeem",
				Symbol:         "159915",
				Exchange:       trading.ExchangeSZ,
				TradeSide:      trading.TradeSideRedemption,
				BusinessType:   trading.BusinessTypeETF,
				Qty:            400_000,
				MatchedAt:      redeemTime.Add(-time.Second),
			},
			{
				FillID:         "redeem-b",
				AccountID:      "acct-1",
				GatewayOrderID: "etf-redeem",
				Symbol:         "159915",
				Exchange:       trading.ExchangeSZ,
				TradeSide:      trading.TradeSideRedemption,
				BusinessType:   trading.BusinessTypeETF,
				Qty:            600_000,
				MatchedAt:      redeemTime,
			},
		},
		daily: ledger.DailyPerformance{OpenNetAsset: 10_000_000},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{
			StatusCode: 200,
			Payload: map[string]any{"data": []any{map[string]any{
				"security_id":     "159915.SZ",
				"name":            "创业板ETF",
				"instrument_type": "etf",
			}}},
		},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{}}},
		snapshots: market.MeridianResponse{
			StatusCode: 200,
			Payload: map[string]any{"data": []any{map[string]any{
				"security_id": "159915.SZ",
				"iopv":        4.82,
				"timestamp":   "2026-07-24T10:07:34+08:00",
			}}},
		},
		cashComponents: market.MeridianResponse{
			StatusCode: 200,
			Payload: map[string]any{"data": []any{map[string]any{
				"security_id":           "159915.SZ",
				"unit_subscribe_redeem": "1000000",
			}}},
		},
	}
	service, err := New(Options{
		Store:             store,
		Market:            marketClient,
		ETFT0FrictionRate: 0.0015,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateContributions(context.Background(), "acct-1", "2026-07-24")
	if err != nil {
		t.Fatalf("CalculateContributions() error = %v", err)
	}
	if len(result.Contributions) != 1 {
		t.Fatalf("contributions = %#v", result.Contributions)
	}
	item := result.Contributions[0]
	if item.StrategyType != StrategyETFRedemptionT0 || item.PnLStatus != "estimated" {
		t.Fatalf("t0 identity = %#v", item)
	}
	if item.BuyQuantity != 1_000_000 || item.RedemptionQuantity != 1_000_000 || item.RedemptionUnit != 1_000_000 || item.ReferenceIOPV == nil || *item.ReferenceIOPV != 4.82 {
		t.Fatalf("t0 quantities/iopv = %#v", item)
	}
	if item.Orders != 2 || item.Fills != 3 {
		t.Fatalf("t0 orders/fills = %d/%d, want 2/3", item.Orders, item.Fills)
	}
	if item.NetContribution == nil || *item.NetContribution != 12_770 {
		t.Fatalf("net contribution = %#v, want 12770", item.NetContribution)
	}
	if !containsString(item.QualityFlags, "historical_t0_order_group_inferred") {
		t.Fatalf("quality flags = %#v", item.QualityFlags)
	}
}

func TestCalculateT0ContributionFallsBackToLastCompleteMinuteIOPV(t *testing.T) {
	location := timeutil.Location()
	redeemTime := time.Date(2026, 8, 6, 9, 38, 11, 0, location)
	group := t0RedemptionGroup{
		securityID:     "159381.SZ",
		groupID:        "redeem-order",
		redemptionUnit: 2_000_000,
		buyFills: []trading.Fill{{
			FillID: "buy-fill", GatewayOrderID: "buy-order", Symbol: "159381", Exchange: trading.ExchangeSZ,
			TradeSide: trading.TradeSideBuy, Price: 1.131, Qty: 2_000_000, MatchedAt: redeemTime.Add(-time.Minute),
		}},
		redemptions: []trading.Fill{{
			FillID: "redeem-fill", GatewayOrderID: "redeem-order", Symbol: "159381", Exchange: trading.ExchangeSZ,
			TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF, Qty: 2_000_000, MatchedAt: redeemTime,
		}},
	}
	marketClient := &fakeContributionMarket{
		snapshots: market.MeridianResponse{StatusCode: http.StatusOK, Payload: map[string]any{"data": []any{}}},
		bars: market.MeridianResponse{StatusCode: http.StatusOK, Payload: map[string]any{"data": []any{
			map[string]any{"security_id": "159381.SZ", "iopv": 1.1382, "datetime": "2026-08-06T09:37:00+08:00"},
			map[string]any{"security_id": "159381.SZ", "iopv": 1.1395, "datetime": "2026-08-06T09:38:00+08:00"},
		}}},
	}
	service := &Service{market: marketClient, etfT0FrictionRate: 0.0015}

	item := service.calculateT0Contribution(context.Background(), "2026-08-06", group, nil, true, map[string]ledger.OrderFeeRecord{
		"buy-order":    {GatewayOrderID: "buy-order", TotalFee: 0},
		"redeem-order": {GatewayOrderID: "redeem-order", TotalFee: 0},
	}, 50_000_000)

	if item.PnLStatus != "estimated" || item.ReferenceIOPV == nil || *item.ReferenceIOPV != 1.1382 {
		t.Fatalf("minute fallback contribution = %#v", item)
	}
	if item.PriceSource != "meridian_1m_iopv_fallback" || !containsString(item.QualityFlags, "minute_iopv_fallback") {
		t.Fatalf("minute fallback provenance = %#v", item)
	}
	if len(marketClient.queries) != 2 {
		t.Fatalf("market queries = %#v", marketClient.queries)
	}
	barQuery := marketClient.queries[1]
	if barQuery.Get("frequency") != "1m" || barQuery.Get("end_time") != "09:37:00" {
		t.Fatalf("minute fallback query = %s", barQuery.Encode())
	}
}

func TestCalculateT0ContributionKeepsSettlementEstimateWhenExecutionFeeIsPending(t *testing.T) {
	location := timeutil.Location()
	redeemTime := time.Date(2026, 8, 6, 9, 38, 11, 0, location)
	group := t0RedemptionGroup{
		securityID:     "159381.SZ",
		groupID:        "redeem-order",
		redemptionUnit: 1_000_000,
		buyFills: []trading.Fill{{
			FillID: "buy-fill", GatewayOrderID: "buy-order", Symbol: "159381", Exchange: trading.ExchangeSZ,
			TradeSide: trading.TradeSideBuy, Price: 1.13, Qty: 1_000_000, MatchedAt: redeemTime.Add(-time.Minute),
		}},
		redemptions: []trading.Fill{{
			FillID: "redeem-fill", GatewayOrderID: "redeem-order", Symbol: "159381", Exchange: trading.ExchangeSZ,
			TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF, Qty: 1_000_000, MatchedAt: redeemTime,
		}},
	}
	service := &Service{
		market: &fakeContributionMarket{snapshots: market.MeridianResponse{StatusCode: http.StatusOK, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "159381.SZ", "iopv": 1.14, "timestamp": "2026-08-06T09:38:10+08:00",
		}}}}},
		etfT0FrictionRate: 0.0015,
	}

	item := service.calculateT0Contribution(context.Background(), "2026-08-06", group, nil, true, nil, 50_000_000)

	if item.ETFSettlementEstimate == nil {
		t.Fatalf("settlement estimate missing while fee is pending: %#v", item)
	}
	assertClose(t, *item.ETFSettlementEstimate, 1_138_290)
	if !containsString(item.QualityFlags, "etf_t0_execution_fee_incomplete") || !containsString(item.QualityFlags, "etf_settlement_execution_fee_pending") {
		t.Fatalf("pending fee provenance = %#v", item.QualityFlags)
	}
}

func TestBuildT0GroupsFlagsPCFRedemptionUnitMismatch(t *testing.T) {
	location := timeutil.Location()
	buyTime := time.Date(2026, 7, 24, 10, 0, 0, 0, location)
	redeemTime := buyTime.Add(10 * time.Minute)
	orders := []trading.Order{
		{
			GatewayOrderID: "etf-buy",
			Symbol:         "159915",
			Exchange:       trading.ExchangeSZ,
			TradeSide:      trading.TradeSideBuy,
			BusinessType:   trading.BusinessTypeStock,
			OrderQty:       1_000_000,
			AcceptedAt:     buyTime,
		},
		{
			GatewayOrderID: "etf-redeem",
			Symbol:         "159915",
			Exchange:       trading.ExchangeSZ,
			TradeSide:      trading.TradeSideRedemption,
			BusinessType:   trading.BusinessTypeETF,
			OrderQty:       1_000_000,
			AcceptedAt:     redeemTime,
		},
	}
	fills := []trading.Fill{
		{
			FillID:         "etf-buy-fill",
			GatewayOrderID: "etf-buy",
			Symbol:         "159915",
			Exchange:       trading.ExchangeSZ,
			TradeSide:      trading.TradeSideBuy,
			BusinessType:   trading.BusinessTypeStock,
			Price:          4.8,
			Qty:            1_000_000,
			MatchedAt:      buyTime,
		},
		{
			FillID:         "etf-redeem-fill",
			GatewayOrderID: "etf-redeem",
			Symbol:         "159915",
			Exchange:       trading.ExchangeSZ,
			TradeSide:      trading.TradeSideRedemption,
			BusinessType:   trading.BusinessTypeETF,
			Qty:            1_000_000,
			MatchedAt:      redeemTime,
		},
	}

	service := &Service{
		market: &fakeContributionMarket{
			snapshots: market.MeridianResponse{
				StatusCode: http.StatusOK,
				Payload: map[string]any{"data": []any{map[string]any{
					"security_id": "159915.SZ",
					"iopv":        4.82,
					"timestamp":   "2026-07-24T10:09:59+08:00",
				}}},
			},
		},
		etfT0FrictionRate: 0.0015,
	}
	groups, _, _ := service.buildT0Groups(
		orders,
		fills,
		map[string]contributionInstrument{
			"159915.SZ": {SecurityID: "159915.SZ", InstrumentType: "etf"},
		},
		map[string]int64{"159915.SZ": 900_000},
	)
	if len(groups) != 1 {
		t.Fatalf("groups = %#v", groups)
	}
	if !containsString(groups[0].flags, "redemption_quantity_not_pcf_unit_multiple") {
		t.Fatalf("quality flags = %#v", groups[0].flags)
	}
	item := service.calculateT0Contribution(context.Background(), "2026-07-24", groups[0], nil, false, nil, 10_000_000)
	if item.PnLStatus != "missing" || item.NetContribution != nil {
		t.Fatalf("mismatched PCF unit contribution = %#v", item)
	}
}

func TestCalculateT0ContributionEstimatesOutstandingSettlementFromLinkedSales(t *testing.T) {
	location := timeutil.Location()
	buyTime := time.Date(2026, 8, 5, 9, 40, 0, 0, location)
	redeemTime := buyTime.Add(5 * time.Minute)
	group := t0RedemptionGroup{
		securityID:     "159381.SZ",
		groupID:        "redeem-order",
		redemptionUnit: 1_000_000,
		buyFills: []trading.Fill{{
			FillID: "buy-fill", GatewayOrderID: "buy-order", Symbol: "159381", Exchange: trading.ExchangeSZ,
			TradeSide: trading.TradeSideBuy, Price: 4.8, Qty: 1_000_000, MatchedAt: buyTime,
		}},
		redemptions: []trading.Fill{{
			FillID: "redeem-fill", GatewayOrderID: "redeem-order", Symbol: "159381", Exchange: trading.ExchangeSZ,
			TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF, Qty: 1_000_000, MatchedAt: redeemTime,
		}},
	}
	componentFills := []trading.Fill{{
		FillID: "component-fill", GatewayOrderID: "component-order", Symbol: "301536", Exchange: trading.ExchangeSZ,
		TradeSide: trading.TradeSideSell, Price: 400, Qty: 100, MatchedAt: redeemTime.Add(time.Second),
	}}
	service := &Service{
		market: &fakeContributionMarket{snapshots: market.MeridianResponse{StatusCode: http.StatusOK, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "159381.SZ", "iopv": 4.82, "timestamp": "2026-08-05T09:45:00+08:00",
		}}}}},
		etfT0FrictionRate: 0.0015,
	}
	item := service.calculateT0Contribution(context.Background(), "2026-08-05", group, componentFills, true, map[string]ledger.OrderFeeRecord{
		"buy-order":       {GatewayOrderID: "buy-order", TotalFee: 100},
		"redeem-order":    {GatewayOrderID: "redeem-order", TotalFee: 50},
		"component-order": {GatewayOrderID: "component-order", TotalFee: 200},
	}, 10_000_000)

	if item.ETFSettlementEstimate == nil {
		t.Fatalf("settlement estimate missing: %#v", item)
	}
	assertClose(t, item.LinkedComponentSales, 40_000)
	assertClose(t, item.ActualFee, 350)
	assertClose(t, item.EstimatedFee, 7_230)
	assertClose(t, *item.ETFSettlementEstimate, 4_773_120)
}

func TestRedemptionFillsFromComponentTransfersUsesOnlyParentETFRecord(t *testing.T) {
	matchedAt := time.Date(2026, 7, 29, 13, 4, 31, 0, timeutil.Location())
	orders := []trading.Order{{
		AccountID:      "acct-1",
		GatewayOrderID: "external-huaxin-acct-1-stream-1",
		Symbol:         "588200",
		Exchange:       trading.ExchangeSH,
		TradeSide:      trading.TradeSideRedemption,
		BusinessType:   trading.BusinessTypeETF,
		OrderQty:       4_500_000,
	}}
	transfers := []trading.ComponentTransfer{
		{
			FillID:         "parent-transfer",
			AccountID:      "acct-1",
			GatewayOrderID: "external-huaxin-acct-1-stream-1",
			Symbol:         "588200",
			Exchange:       trading.ExchangeSH,
			TradeSide:      trading.TradeSideRedemption,
			BusinessType:   trading.BusinessTypeETF,
			Qty:            4_500_000,
			MatchedAt:      matchedAt,
		},
		{
			FillID:         "component-transfer",
			AccountID:      "acct-1",
			GatewayOrderID: "external-huaxin-acct-1-stream-1",
			Symbol:         "688361",
			Exchange:       trading.ExchangeSH,
			TradeSide:      trading.TradeSideRedemption,
			BusinessType:   trading.BusinessTypeETF,
			Qty:            425,
			MatchedAt:      matchedAt,
		},
	}

	fills := redemptionFillsFromComponentTransfers(orders, nil, transfers)
	if len(fills) != 1 {
		t.Fatalf("fills = %#v", fills)
	}
	if fills[0].Symbol != "588200" || fills[0].Qty != 4_500_000 ||
		fills[0].AdapterContext["relay_component_transfer_source"] != true {
		t.Fatalf("fill = %#v", fills[0])
	}
}

func TestBuildComponentSaleLinksUsesActualTransferQuantitiesOnly(t *testing.T) {
	matchedAt := time.Date(2026, 8, 5, 9, 45, 24, 0, timeutil.Location())
	orders := []trading.Order{{
		AccountID: "acct-1", GatewayOrderID: "redeem-order", Symbol: "159381", Exchange: trading.ExchangeSZ,
		TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF, OrderQty: 2_000_000,
		BasketID: "etfarb#159381", AcceptedAt: matchedAt,
	}}
	transfers := []trading.ComponentTransfer{
		{
			FillID: "parent", AccountID: "acct-1", GatewayOrderID: "redeem-order",
			Symbol: "159381", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideRedemption,
			BusinessType: trading.BusinessTypeETF, ComponentSymbol: "159381", ComponentExchange: trading.ExchangeSZ,
			ComponentQty: 2_000_000, BasketID: "etfarb#159381", MatchedAt: matchedAt,
		},
		{
			FillID: "component", AccountID: "acct-1", GatewayOrderID: "redeem-order",
			Symbol: "301536", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideRedemption,
			BusinessType: trading.BusinessTypeETF, ComponentSymbol: "301536", ComponentExchange: trading.ExchangeSZ,
			ComponentQty: 300, BasketID: "etfarb#159381", MatchedAt: matchedAt,
		},
	}
	fills := []trading.Fill{
		{FillID: "sz-1", AccountID: "acct-1", GatewayOrderID: "sell-sz", Symbol: "301536", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideSell, Qty: 100, BasketID: "etfarb#159381.SZSE#094525#s", MatchedAt: matchedAt.Add(5 * time.Second)},
		{FillID: "sz-2", AccountID: "acct-1", GatewayOrderID: "sell-sz", Symbol: "301536", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideSell, Qty: 100, BasketID: "etfarb#159381.SZSE#094525#s", MatchedAt: matchedAt.Add(5 * time.Second)},
		{FillID: "sz-3", AccountID: "acct-1", GatewayOrderID: "sell-sz", Symbol: "301536", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideSell, Qty: 100, BasketID: "etfarb#159381.SZSE#094525#s", MatchedAt: matchedAt.Add(5 * time.Second)},
		{FillID: "sh-unlinked", AccountID: "acct-1", GatewayOrderID: "sell-sh", Symbol: "600000", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideSell, Qty: 100, BasketID: "etfarb#159381.SZSE#094525#s", MatchedAt: matchedAt.Add(5 * time.Second)},
	}

	links := buildComponentSaleLinks(orders, fills, transfers)
	if len(links.byFill) != 3 || !componentTransferGroupComplete(links.groups["redeem-order"]) {
		t.Fatalf("links = %#v", links)
	}
	if links.excludes(fills[3]) {
		t.Fatalf("untransferred cross-market security was linked: %#v", fills[3])
	}
}

func TestBuildComponentSaleLinksInfersHistoricalBlankBasketByTimeAndQuantity(t *testing.T) {
	first := time.Date(2026, 7, 22, 9, 32, 14, 0, timeutil.Location())
	second := time.Date(2026, 7, 22, 14, 47, 10, 0, timeutil.Location())
	orders := []trading.Order{
		{AccountID: "acct-1", GatewayOrderID: "redeem-1", Symbol: "159915", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF},
		{AccountID: "acct-1", GatewayOrderID: "redeem-2", Symbol: "159915", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF},
	}
	transfers := []trading.ComponentTransfer{
		{FillID: "transfer-1", AccountID: "acct-1", GatewayOrderID: "redeem-1", Symbol: "300001", Exchange: trading.ExchangeSZ, ComponentSymbol: "300001", ComponentExchange: trading.ExchangeSZ, ComponentQty: 400, MatchedAt: first},
		{FillID: "transfer-2", AccountID: "acct-1", GatewayOrderID: "redeem-2", Symbol: "300001", Exchange: trading.ExchangeSZ, ComponentSymbol: "300001", ComponentExchange: trading.ExchangeSZ, ComponentQty: 500, MatchedAt: second},
	}
	fills := []trading.Fill{
		{FillID: "sale-1", AccountID: "acct-1", GatewayOrderID: "sell-1", Symbol: "300001", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideSell, Qty: 400, MatchedAt: first.Add(time.Second)},
		{FillID: "sale-2", AccountID: "acct-1", GatewayOrderID: "sell-2", Symbol: "300001", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideSell, Qty: 500, MatchedAt: second.Add(time.Second)},
	}

	links := buildComponentSaleLinks(orders, fills, transfers)
	if len(links.byFill) != 2 || !componentTransferGroupComplete(links.groups["redeem-1"]) || !componentTransferGroupComplete(links.groups["redeem-2"]) {
		t.Fatalf("links = %#v", links)
	}
	if links.byFill[contributionFillKey(fills[0])][0].redemptionGatewayOrderID != "redeem-1" ||
		links.byFill[contributionFillKey(fills[1])][0].redemptionGatewayOrderID != "redeem-2" {
		t.Fatalf("historical links = %#v", links.byFill)
	}
	if !containsString(links.flags, "historical_component_sale_link_inferred") {
		t.Fatalf("quality flags = %#v", links.flags)
	}
	bucket := links.bucketLink(fills)
	if !bucket.allFillsLinked || !bucket.groupComplete || bucket.linkedQuantity != 900 {
		t.Fatalf("bucket link = %#v", bucket)
	}
}

func TestBuildComponentSaleLinksSplitsAggregatedHistoricalFillAcrossBaskets(t *testing.T) {
	first := time.Date(2026, 7, 31, 9, 40, 8, 0, timeutil.Location())
	second := time.Date(2026, 7, 31, 11, 17, 25, 0, timeutil.Location())
	orders := []trading.Order{
		{GatewayOrderID: "redeem-1", Symbol: "159915", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF},
		{GatewayOrderID: "redeem-2", Symbol: "159915", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF},
	}
	transfers := []trading.ComponentTransfer{
		{FillID: "transfer-1", GatewayOrderID: "redeem-1", Symbol: "300001", Exchange: trading.ExchangeSZ, ComponentSymbol: "300001", ComponentExchange: trading.ExchangeSZ, ComponentQty: 400, MatchedAt: first},
		{FillID: "transfer-2", GatewayOrderID: "redeem-2", Symbol: "300001", Exchange: trading.ExchangeSZ, ComponentSymbol: "300001", ComponentExchange: trading.ExchangeSZ, ComponentQty: 400, MatchedAt: second},
	}
	fills := []trading.Fill{{
		FillID: "aggregated-sale", GatewayOrderID: "sell", Symbol: "300001", Exchange: trading.ExchangeSZ,
		TradeSide: trading.TradeSideSell, Price: 35, Qty: 800, MatchedAt: second.Add(time.Second),
	}}

	links := buildComponentSaleLinks(orders, fills, transfers)
	if !componentTransferGroupComplete(links.groups["redeem-1"]) || !componentTransferGroupComplete(links.groups["redeem-2"]) {
		t.Fatalf("groups = %#v", links.groups)
	}
	if len(links.byFill[contributionFillKey(fills[0])]) != 2 {
		t.Fatalf("fill links = %#v", links.byFill)
	}
	for _, groupID := range []string{"redeem-1", "redeem-2"} {
		linked, complete := links.linkedFills(groupID)
		if !complete || len(linked) != 1 || linked[0].Qty != 400 || linked[0].Price != 35 {
			t.Fatalf("linked %s = %#v / %v", groupID, linked, complete)
		}
	}
}

func TestBuildT0GroupsIgnoresZeroFillBuyCandidates(t *testing.T) {
	location := timeutil.Location()
	filledAt := time.Date(2026, 7, 22, 13, 12, 36, 0, location)
	redeemedAt := time.Date(2026, 7, 22, 14, 47, 10, 0, location)
	orders := []trading.Order{
		{GatewayOrderID: "cancelled-buy", Symbol: "159915", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideBuy, BusinessType: trading.BusinessTypeStock, OrderQty: 1_000_000, AcceptedAt: filledAt.Add(-time.Minute)},
		{GatewayOrderID: "filled-buy", Symbol: "159915", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideBuy, BusinessType: trading.BusinessTypeStock, OrderQty: 1_000_000, AcceptedAt: filledAt},
		{GatewayOrderID: "redeem", Symbol: "159915", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF, OrderQty: 1_000_000, AcceptedAt: redeemedAt},
	}
	fills := []trading.Fill{
		{FillID: "buy-fill", GatewayOrderID: "filled-buy", Symbol: "159915", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideBuy, Price: 3.65, Qty: 1_000_000, MatchedAt: filledAt},
		{FillID: "redeem-fill", GatewayOrderID: "redeem", Symbol: "159915", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF, Qty: 1_000_000, MatchedAt: redeemedAt},
	}

	service := &Service{}
	groups, _, _ := service.buildT0Groups(orders, fills, map[string]contributionInstrument{
		"159915.SZ": {SecurityID: "159915.SZ", InstrumentType: "etf"},
	}, map[string]int64{"159915.SZ": 1_000_000})
	if len(groups) != 1 || len(groups[0].orders) != 1 || groups[0].orders[0].GatewayOrderID != "filled-buy" {
		t.Fatalf("groups = %#v", groups)
	}
	if containsString(groups[0].flags, "ambiguous_t0_order_group") {
		t.Fatalf("quality flags = %#v", groups[0].flags)
	}
}

func TestApplyETFSettlementFinalizationReplacesEstimateAndCoversBasketOrders(t *testing.T) {
	estimated := 1_138_290.0
	gross := 22_500.0
	net := 17_100.0
	items := []SecurityContribution{{
		SecurityID:            "159915.SZ",
		Symbol:                "159915",
		Exchange:              "SZ",
		StrategyType:          StrategyETFRedemptionT0,
		StrategyID:            "redeem-order",
		BuyQuantity:           1_000_000,
		RedemptionQuantity:    1_000_000,
		RedemptionUnit:        1_000_000,
		BuyAmount:             3_531_000,
		LinkedComponentSales:  3_526_353,
		ETFSettlementEstimate: &estimated,
		GrossContribution:     &gross,
		NetContribution:       &net,
		PnLStatus:             "estimated",
		Orders:                2,
		Fills:                 3,
	}}
	groups := []t0RedemptionGroup{{
		securityID: "159915.SZ",
		orders: []trading.Order{{
			GatewayOrderID: "buy-order",
		}},
		redemptions: []trading.Fill{{
			GatewayOrderID: "redeem-order",
		}},
	}}
	links := componentSaleLinks{groups: map[string]*componentTransferGroup{
		"redeem-order": {
			redemptionGatewayOrderID: "redeem-order",
			linkedFills:              []trading.Fill{{GatewayOrderID: "component-order"}},
		},
	}}
	finalizations := []ledger.ETFSettlementFinalization{{
		AccountID:                  "acct-1",
		SourceTradeDate:            "2026-07-27",
		SecurityID:                 "159915.SZ",
		Status:                     "confirmed",
		SettlementComplete:         true,
		RedemptionQuantity:         1_000_000,
		RedemptionUnit:             1_000_000,
		BuyGrossAmount:             3_531_000,
		ComponentSaleGrossAmount:   3_526_353,
		ActualCashComponent:        578.25,
		ActualTotalFee:             2_605.52,
		SourceCloseSettlementCarry: 565.19,
		GrossContribution:          -4_068.75,
		NetContribution:            -6_674.27,
		PCFTradeDate:               "2026-07-28",
		PCFSchemaVersion:           "etf_cash_component.v1",
		Source:                     "broker_statement_and_meridian_pcf",
	}}

	got, covered, flags := applyETFSettlementFinalizations(items, groups, links, finalizations, 4_000_000)
	if len(got) != 1 {
		t.Fatalf("finalized items = %#v", got)
	}
	item := got[0]
	if item.ETFSettlementStatus != "confirmed" || item.PnLStatus != "calculated" || item.EstimatedFee != 0 {
		t.Fatalf("finalized item = %#v", item)
	}
	assertClose(t, *item.GrossContribution, -4_068.75)
	assertClose(t, *item.NetContribution, -6_674.27)
	assertClose(t, *item.ETFSettlementEstimate, 565.19)
	for _, orderID := range []string{"buy-order", "redeem-order", "component-order"} {
		if !covered[orderID] {
			t.Fatalf("order %s not covered: %#v", orderID, covered)
		}
	}
	if !containsString(flags, "etf_t0_final_settlement_confirmed") {
		t.Fatalf("flags = %#v", flags)
	}
}

func TestClassifyETFFinalSettlementReleasesSignedLiability(t *testing.T) {
	items := []ledger.CashLedgerEntry{{
		EntryID:    "settlement-release",
		TradeDate:  "2026-07-23",
		LedgerType: "settlement",
		FlowClass:  "settlement_adjustment",
		Amount:     -1_419.22,
		Status:     "confirmed",
		RawPayload: map[string]any{
			"settlement_kind":       "etf_redemption_final_settlement",
			"source_trade_date":     "2026-07-22",
			"source_accrual_amount": -1_445.34,
			"released_estimate":     -1_419.22,
			"confirmation_source":   "broker_cash_flow_and_meridian_pcf",
		},
	}}

	generic, summary, flags := classifyETFSettlementReceipts(items, "2026-07-23", time.Time{})
	assertClose(t, generic, 0)
	assertClose(t, summary.ReceiptAmount, -1_419.22)
	assertClose(t, summary.ReleasedEstimate, -1_419.22)
	assertClose(t, summary.SettlementVariance, 0)
	if !containsString(flags, "etf_final_settlement_cash_released") {
		t.Fatalf("flags = %#v", flags)
	}
}

func TestClassifyETFFinalSettlementSeparatesGrossReceivableAndPayable(t *testing.T) {
	for _, test := range []struct {
		date                          string
		amount, openCarry, closeCarry float64
	}{
		{"2026-10-12", 174799.92, 172982.71, -1817.21},
		{"2026-10-13", -1817.21, -1817.21, 0},
	} {
		t.Run(test.date, func(t *testing.T) {
			at, _ := time.Parse(time.RFC3339, test.date+"T19:05:02+08:00")
			items := []ledger.CashLedgerEntry{{
				EntryID: "actual-leg", Amount: test.amount, EffectiveAt: at,
				RawPayload: map[string]any{
					"settlement_kind":   "etf_redemption_final_settlement",
					"source_trade_date": "2026-10-09", "source_accrual_amount": test.amount,
					"released_estimate": test.amount,
				},
			}}
			closeAt, _ := time.Parse(time.RFC3339, test.date+"T15:01:00+08:00")
			generic, summary, flags := classifyETFSettlementReceipts(items, test.date, closeAt)
			assertClose(t, generic, 0)
			assertClose(t, summary.ReleasedEstimate, test.openCarry-test.closeCarry)
			assertClose(t, summary.PostCloseReceiptAmount, test.amount)
			assertClose(t, summary.SettlementVariance, 0)
			if containsString(flags, "etf_settlement_receipt_invalid") {
				t.Fatalf("valid separate settlement leg rejected: %v", flags)
			}
		})
	}
}

func TestCalculateContributionsExcludesETFComponentSaleFees(t *testing.T) {
	matchedAt := time.Date(2026, 7, 24, 10, 8, 0, 0, timeutil.Location())
	store := &fakePerformanceStore{
		orders: []trading.Order{{
			AccountID: "acct-1", GatewayOrderID: "redeem-order", Symbol: "159915", Exchange: trading.ExchangeSZ,
			TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF, OrderQty: 1_000_000,
			BasketID: "etfarb#159915", AcceptedAt: matchedAt,
		}},
		fills: []trading.Fill{
			{
				FillID:         "redeem",
				AccountID:      "acct-1",
				GatewayOrderID: "redeem-order",
				Symbol:         "159915",
				Exchange:       trading.ExchangeSZ,
				TradeSide:      trading.TradeSideRedemption,
				BusinessType:   trading.BusinessTypeETF,
				Qty:            1_000_000,
				MatchedAt:      matchedAt,
			},
			{
				FillID:         "component-sale",
				AccountID:      "acct-1",
				GatewayOrderID: "component-order",
				Symbol:         "300750",
				Exchange:       trading.ExchangeSZ,
				TradeSide:      trading.TradeSideSell,
				BusinessType:   trading.BusinessTypeStock,
				Price:          400,
				Qty:            100,
				BasketID:       "etfarb#159915.SZSE#100800#s",
				MatchedAt:      matchedAt.Add(time.Minute),
			},
		},
		transfers: []trading.ComponentTransfer{
			{
				FillID: "parent-transfer", AccountID: "acct-1", GatewayOrderID: "redeem-order",
				Symbol: "159915", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideRedemption,
				BusinessType: trading.BusinessTypeETF, Qty: 1_000_000, ComponentSymbol: "159915",
				ComponentExchange: trading.ExchangeSZ, ComponentQty: 1_000_000, BasketID: "etfarb#159915", MatchedAt: matchedAt,
			},
			{
				FillID: "component-transfer", AccountID: "acct-1", GatewayOrderID: "redeem-order",
				Symbol: "300750", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideRedemption,
				BusinessType: trading.BusinessTypeETF, Qty: 100, ComponentSymbol: "300750",
				ComponentExchange: trading.ExchangeSZ, ComponentQty: 100, BasketID: "etfarb#159915", MatchedAt: matchedAt,
			},
		},
		daily: ledger.DailyPerformance{OpenNetAsset: 10_000_000},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{
			StatusCode: 200,
			Payload: map[string]any{"data": []any{
				map[string]any{"security_id": "159915.SZ", "instrument_type": "etf"},
				map[string]any{"security_id": "300750.SZ", "instrument_type": "stock"},
			}},
		},
		bars:      market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{}}},
		snapshots: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{}}},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateContributions(context.Background(), "acct-1", "20260724")
	if err != nil {
		t.Fatalf("CalculateContributions() error = %v", err)
	}
	var component SecurityContribution
	for _, item := range result.Contributions {
		if item.SecurityID == "300750.SZ" {
			component = item
			break
		}
	}
	if component.StrategyType != StrategyETFComponentTransfer || component.PnLStatus != "excluded" {
		t.Fatalf("component contribution = %#v", component)
	}
	if component.EffectiveFee != 0 || component.FeeSource != "included_in_etf_t0_friction" {
		t.Fatalf("component fee = %#v", component)
	}
	if containsString(component.QualityFlags, "missing_fee_rule") {
		t.Fatalf("component flags = %#v", component.QualityFlags)
	}
	if containsString(component.QualityFlags, "missing_transfer_link") || !containsString(component.QualityFlags, "component_transfer_quantity_reconciled") {
		t.Fatalf("component transfer flags = %#v", component.QualityFlags)
	}
}

func TestCalculateContributionsDoesNotAssumeMissingOpenPositionIsZero(t *testing.T) {
	store := &fakePerformanceStore{
		positions: map[string][]trading.Position{
			"close": {{
				AccountID: "acct-1",
				Symbol:    "510300",
				Exchange:  trading.ExchangeSH,
				Quantity:  100_000,
			}},
		},
		daily: ledger.DailyPerformance{OpenNetAsset: 1_000_000},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{
			StatusCode: 200,
			Payload: map[string]any{"data": []any{
				map[string]any{"security_id": "510300.SH", "instrument_type": "etf"},
			}},
		},
		bars: market.MeridianResponse{
			StatusCode: 200,
			Payload: map[string]any{"data": []any{
				map[string]any{"security_id": "510300.SH", "pre_close": 4.8, "close": 4.9},
			}},
		},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateContributions(context.Background(), "acct-1", "20260724")
	if err != nil {
		t.Fatalf("CalculateContributions() error = %v", err)
	}
	item := result.Contributions[0]
	if item.PnLStatus != "missing" || item.NetContribution != nil {
		t.Fatalf("contribution = %#v", item)
	}
	if !containsString(item.QualityFlags, "missing_open_position_snapshot") {
		t.Fatalf("quality flags = %#v", item.QualityFlags)
	}
}

func TestCalculateContributionsBlocksReconciledSnapshotsWithQuantityMismatch(t *testing.T) {
	store := &fakePerformanceStore{
		positions: map[string][]trading.Position{
			"open": {{
				AccountID: "acct-1",
				Symbol:    "600000",
				Exchange:  trading.ExchangeSH,
				Quantity:  100,
			}},
			"close": {{
				AccountID: "acct-1",
				Symbol:    "600000",
				Exchange:  trading.ExchangeSH,
				Quantity:  90,
			}},
		},
		daily: ledger.DailyPerformance{OpenNetAsset: 100_000},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{
			StatusCode: 200,
			Payload: map[string]any{"data": []any{
				map[string]any{"security_id": "600000.SH", "instrument_type": "stock"},
			}},
		},
		bars: market.MeridianResponse{
			StatusCode: 200,
			Payload: map[string]any{"data": []any{
				map[string]any{"security_id": "600000.SH", "pre_close": 10.0, "close": 10.5},
			}},
		},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateContributions(context.Background(), "acct-1", "20260724")
	if err != nil {
		t.Fatalf("CalculateContributions() error = %v", err)
	}
	item := result.Contributions[0]
	if item.PnLStatus != "missing" || item.NetContribution != nil || result.Summary.MissingItems != 1 {
		t.Fatalf("contribution = %#v summary=%#v", item, result.Summary)
	}
	if !containsString(item.QualityFlags, "position_quantity_not_reconciled") || !containsString(item.QualityFlags, "position_quantity_bridge_incomplete") {
		t.Fatalf("quality flags = %#v", item.QualityFlags)
	}
}

func TestCalculateContributionsFallsBackToPreviousCloseWithQuantityBridge(t *testing.T) {
	store := &fakePerformanceStore{
		fills: []trading.Fill{{
			FillID:         "sell",
			AccountID:      "acct-1",
			GatewayOrderID: "sell-order",
			Symbol:         "600000",
			Exchange:       trading.ExchangeSH,
			TradeSide:      trading.TradeSideSell,
			BusinessType:   trading.BusinessTypeStock,
			Price:          11,
			Qty:            100,
		}},
		positionsByDate: map[string][]trading.Position{
			"2026-07-22|close": {{
				AccountID: "acct-1",
				Symbol:    "600000",
				Exchange:  trading.ExchangeSH,
				Quantity:  100,
			}},
		},
		daily: ledger.DailyPerformance{OpenNetAsset: 100_000},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{
			StatusCode: 200,
			Payload: map[string]any{"data": []any{
				map[string]any{"security_id": "600000.SH", "instrument_type": "stock"},
			}},
		},
		bars: market.MeridianResponse{
			StatusCode: 200,
			Payload: map[string]any{"data": []any{
				map[string]any{"security_id": "600000.SH", "pre_close": 10.0, "close": 10.5},
			}},
		},
	}
	service, err := New(Options{Store: store, Market: marketClient, Calendar: weekdayCalendar{}})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateContributions(context.Background(), "acct-1", "20260723")
	if err != nil {
		t.Fatalf("CalculateContributions() error = %v", err)
	}
	item := result.Contributions[0]
	if item.PnLStatus != "estimated" || item.NetContribution == nil || *item.NetContribution != 100 {
		t.Fatalf("contribution = %#v", item)
	}
	if !containsString(item.QualityFlags, "open_position_from_previous_close") {
		t.Fatalf("quality flags = %#v", item.QualityFlags)
	}
}

func TestCalculateReverseRepoAggregatesFillsAndPersists(t *testing.T) {
	store := &fakePerformanceStore{
		fills: []trading.Fill{
			{
				FillID:         "f-actual-a",
				AccountID:      "acct-1",
				GatewayOrderID: "repo-a",
				Symbol:         "204001",
				Exchange:       trading.ExchangeSH,
				TradeSide:      trading.TradeSideSell,
				Price:          1.4,
				Qty:            1000,
				Fee:            1.2,
			},
			{
				FillID:         "relay-summary:repo-a",
				AccountID:      "acct-1",
				GatewayOrderID: "repo-a",
				Symbol:         "204001",
				Exchange:       trading.ExchangeSH,
				TradeSide:      trading.TradeSideSell,
				Price:          1.4,
				Qty:            1000,
			},
			{
				FillID:         "f-actual-b",
				AccountID:      "acct-1",
				GatewayOrderID: "repo-b",
				Symbol:         "204001",
				Exchange:       trading.ExchangeSH,
				TradeSide:      trading.TradeSideSell,
				Price:          1.5,
				Qty:            500,
			},
			{
				FillID:         "stock-sell",
				AccountID:      "acct-1",
				GatewayOrderID: "stock-order",
				Symbol:         "600000",
				Exchange:       trading.ExchangeSH,
				TradeSide:      trading.TradeSideSell,
				Price:          9.2,
				Qty:            100,
			},
		},
		repoRule: ledger.FeeRule{RuleID: "repo-fee", RepoFeeRate: 0.00005},
		now:      time.Date(2026, 7, 23, 16, 0, 0, 0, time.UTC),
	}
	service, err := New(Options{
		Store:    store,
		Calendar: weekdayCalendar{},
		Now: func() time.Time {
			return store.now
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateReverseRepo(context.Background(), "acct-1", "20260723", true)
	if err != nil {
		t.Fatalf("CalculateReverseRepo() error = %v", err)
	}

	if result.Orders != 2 || result.Fills != 2 {
		t.Fatalf("counts orders=%d fills=%d, want 2/2", result.Orders, result.Fills)
	}
	if result.FirstSettlement != "2026-07-24" || result.MaturitySettlement != "2026-07-27" || result.OccupationDays != 3 {
		t.Fatalf("settlement = %s/%s days=%d", result.FirstSettlement, result.MaturitySettlement, result.OccupationDays)
	}
	if len(result.Accruals) != 2 || result.Accruals[0].GatewayOrderID != "repo-a" || result.Accruals[1].GatewayOrderID != "repo-b" {
		t.Fatalf("accrual order = %#v", result.Accruals)
	}
	assertClose(t, result.Accruals[0].Principal, 100000)
	assertClose(t, result.Accruals[0].GrossInterest, 11.506849)
	assertClose(t, result.Accruals[0].EffectiveFee, 1.2)
	if result.Accruals[0].FeeSource != "actual_fill" {
		t.Fatalf("repo-a fee_source = %q", result.Accruals[0].FeeSource)
	}
	assertClose(t, result.Accruals[1].Principal, 50000)
	assertClose(t, result.Accruals[1].GrossInterest, 6.164384)
	assertClose(t, result.Accruals[1].EffectiveFee, 2.5)
	if result.Accruals[1].FeeSource != "fee_rule:repo-fee" {
		t.Fatalf("repo-b fee_source = %q", result.Accruals[1].FeeSource)
	}
	if len(store.upserts) != 2 {
		t.Fatalf("persisted accruals = %d, want 2", len(store.upserts))
	}
	if len(store.fillQueries) != 1 || store.fillQueries[0].TradeDate != "2026-07-23" || !store.fillQueries[0].History {
		t.Fatalf("fill query = %#v", store.fillQueries)
	}
}

func TestShenzhenOvernightRepoUsesActualFillsAndOrderFee(t *testing.T) {
	fill := trading.Fill{
		AccountID: "acct-1", GatewayOrderID: "sz-repo", Symbol: "131810", Exchange: trading.ExchangeSZ,
		TradeSide: trading.TradeSideSell, Price: 1.085, Qty: 60, FillID: "a",
		MatchedAt: time.Date(2026, 12, 4, 6, 44, 0, 0, time.UTC),
	}
	second, summary := fill, fill
	second.FillID, second.Qty, second.MatchedAt = "b", 40, fill.MatchedAt.Add(time.Minute)
	summary.FillID, summary.Qty, summary.MatchedAt = "relay-summary:sz-repo", 100, second.MatchedAt
	wrongExchange, longerTerm, buy := fill, fill, fill
	wrongExchange.Exchange = trading.ExchangeSH
	longerTerm.Symbol = "131811"
	buy.TradeSide = trading.TradeSideBuy
	fills := []trading.Fill{summary, fill, second, wrongExchange, longerTerm, buy}
	assertClose(t, ReverseRepoPrincipalFromFillsAsOf(fills, fill.MatchedAt), 6000)
	assertClose(t, ReverseRepoPrincipalFromFills(fills), 10000)
	store := &fakePerformanceStore{
		fills: fills,
		orderFees: []ledger.OrderFeeRecord{{
			GatewayOrderID: "sz-repo", FeeComplete: true, AssociationComplete: true,
			FeeSource: "broker_order_fund_detail", TotalFee: 0.1,
		}},
	}
	service, err := New(Options{Store: store, Calendar: weekdayCalendar{}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.CalculateReverseRepo(context.Background(), "acct-1", "20261204", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.SecurityID != "131810.SZ" || result.Fills != 2 || result.Orders != 1 || result.OccupationDays != 1 ||
		len(store.upserts) != 1 || store.upserts[0].SecurityID != "131810.SZ" {
		t.Fatalf("unexpected SZ accrual: %+v", result)
	}
	assertClose(t, result.Principal, 10000)
	assertClose(t, result.GrossInterest, 0.297260)
	assertClose(t, result.EffectiveFee, 0.1)
}

func TestMixedOvernightReposKeepProductIdentityAndSupplementStoredOrders(t *testing.T) {
	store := &fakePerformanceStore{
		fills: []trading.Fill{
			{FillID: "a", GatewayOrderID: "sh", Symbol: "204001", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideSell, Price: 1.2, Qty: 20},
			{FillID: "b", GatewayOrderID: "sz", Symbol: "131810", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideSell, Price: 1.5, Qty: 50},
		},
		repoRule:     ledger.FeeRule{RuleID: "sh-only", Market: "SH", RepoFeeRate: 0.00005},
		repoAccruals: []ledger.ReverseRepoAccrual{{GatewayOrderID: "sh", SecurityID: "204001.SH", Principal: 2000, EffectiveFee: 0.08}},
	}
	service, err := New(Options{Store: store, Calendar: weekdayCalendar{}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	result, err := service.CalculateContributions(ctx, "acct-1", "20261204")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Contributions) != 2 || len(result.Strategies) != 1 || result.Strategies[0].StrategyType != StrategyCashManagement {
		t.Fatalf("mixed contribution: %+v", result)
	}
	for _, item := range result.Contributions {
		if item.Fills != 1 || item.Orders != 1 || item.InstrumentType != "reverse_repo" {
			t.Fatalf("unexpected repo counts: %+v", item)
		}
		switch item.SecurityID {
		case "204001.SH":
			assertClose(t, item.SellAmount, 2000)
			assertClose(t, item.EstimatedFee, 0.1)
		case "131810.SZ":
			assertClose(t, item.SellAmount, 5000)
			if item.FeeSource != "missing" || !containsString(item.QualityFlags, "missing_repo_fee") {
				t.Fatalf("unexpected SZ fee: %+v", item)
			}
		default:
			t.Fatalf("unknown product: %+v", item)
		}
	}
	nav, _ := service.reverseRepoForEconomicNAV(ctx, "acct-1", "2026-12-04", result.repoPreview)
	if nav.Source != "ledger_and_preview" || nav.Orders != 2 || nav.Principal != 7000 || nav.Fee != 0.08 {
		t.Fatalf("stored principal must not be duplicated: %+v", nav)
	}
	store.repoAccruals[0].Principal++
	if nav, _ := service.reverseRepoForEconomicNAV(ctx, "acct-1", "2026-12-04", result.repoPreview); nav.Source != "unavailable" {
		t.Fatalf("accepted conflicting stored principal: %+v", nav)
	}
	store.fills[1].GatewayOrderID = "sh"
	if _, err := service.CalculateReverseRepo(ctx, "acct-1", "20261204", true); err == nil || len(store.upserts) > 0 {
		t.Fatal("cross-product order ID collision must fail before persistence")
	}
}

func TestCalculateReverseRepoMarksMissingFeeRule(t *testing.T) {
	store := &fakePerformanceStore{
		fills: []trading.Fill{{
			FillID:         "f-1",
			AccountID:      "acct-1",
			GatewayOrderID: "repo-a",
			Symbol:         "204001",
			Exchange:       trading.ExchangeSH,
			TradeSide:      trading.TradeSideSell,
			Price:          1.35,
			Qty:            10,
		}},
		repoRuleErr: sql.ErrNoRows,
	}
	service, err := New(Options{Store: store, Calendar: weekdayCalendar{}})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateReverseRepo(context.Background(), "acct-1", "2026-07-23", false)
	if err != nil {
		t.Fatalf("CalculateReverseRepo() error = %v", err)
	}

	if result.Persisted {
		t.Fatal("Persisted = true, want false")
	}
	if len(result.Accruals) != 1 {
		t.Fatalf("accruals = %d, want 1", len(result.Accruals))
	}
	if result.Accruals[0].FeeSource != "missing" {
		t.Fatalf("fee_source = %q, want missing", result.Accruals[0].FeeSource)
	}
	if len(result.Accruals[0].QualityFlags) != 1 || result.Accruals[0].QualityFlags[0] != "missing_repo_fee" {
		t.Fatalf("quality flags = %#v", result.Accruals[0].QualityFlags)
	}
	if len(store.upserts) != 0 {
		t.Fatalf("upserts = %d, want 0", len(store.upserts))
	}
}

func TestCalculateEconomicNAVUsesCashFlowsReverseRepoAndPersists(t *testing.T) {
	now := time.Date(2026, 7, 24, 16, 0, 0, 0, time.UTC)
	store := &fakePerformanceStore{
		daily: ledger.DailyPerformance{
			AccountID:             "acct-1",
			TradeDate:             "2026-07-24",
			CashTotal:             900000,
			NetAsset:              1000000,
			ReverseRepoReceivable: 100000,
			OpenNetAsset:          980000,
			OpenSnapshotSource:    "open",
			PositionMarketValue:   100000,
			FillsCount:            2,
			BuyAmount:             30000,
			SellAmount:            35000,
			Turnover:              65000,
			FeeTotal:              12.3,
		},
		baselines: []ledger.NavBaseline{{
			AccountID:          "acct-1",
			EffectiveDate:      "2026-07-01",
			Status:             "confirmed",
			InitialEconomicNAV: 950000,
		}},
		cashByClass: map[string][]ledger.CashLedgerEntry{
			"external_flow": {{
				EntryID:     "flow-1",
				AccountID:   "acct-1",
				TradeDate:   "2026-07-24",
				Amount:      10000,
				EffectiveAt: time.Date(2026, 7, 24, 10, 0, 0, 0, time.FixedZone("CST", 8*3600)),
				Status:      "confirmed",
			}},
			"income_expense": {{
				EntryID:   "income-1",
				AccountID: "acct-1",
				TradeDate: "2026-07-24",
				Amount:    5,
				Status:    "confirmed",
			}},
		},
		repoAccruals: []ledger.ReverseRepoAccrual{{
			AccountID:      "acct-1",
			TradeDate:      "2026-07-24",
			GatewayOrderID: "repo-1",
			Principal:      100000,
			NetInterest:    10,
			Receivable:     100010,
			EffectiveFee:   1,
			Status:         "estimated",
		}},
		navs: []ledger.PerformanceNAV{{
			AccountID:        "acct-1",
			TradeDate:        "2026-07-23",
			CumulativeNAV:    1.02,
			CloseEconomicNAV: 980000,
		}},
		now: now,
	}
	service, err := New(Options{
		Store:          store,
		FormulaVersion: "performance_economic_nav.unit",
		Now: func() time.Time {
			return now
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateEconomicNAV(context.Background(), "acct-1", "20260724", EconomicNAVOptions{Persist: true})
	if err != nil {
		t.Fatalf("CalculateEconomicNAV() error = %v", err)
	}

	if !result.Persisted {
		t.Fatal("Persisted = false, want true")
	}
	assertClose(t, result.NAV.OpenEconomicNAV, 980000)
	assertClose(t, result.NAV.CloseEconomicNAV, 1000000)
	assertClose(t, result.NAV.ExternalNetFlow, 10000)
	assertClose(t, result.NAV.AccountDayPnL, 10000)
	if result.NAV.FormulaVersion != "performance_economic_nav.unit" {
		t.Fatalf("formula = %q", result.NAV.FormulaVersion)
	}
	if len(store.navUpserts) != 1 || len(store.reconciliationUpserts) != 1 {
		t.Fatalf("upserts nav=%d reconciliation=%d", len(store.navUpserts), len(store.reconciliationUpserts))
	}
	if result.ReverseRepo.Orders != 1 || result.ReverseRepo.Source != "ledger" {
		t.Fatalf("reverse repo summary = %#v", result.ReverseRepo)
	}
	if result.ReverseRepo.PrincipalTreatment != "separate" || result.ReverseRepo.PrincipalReceivable != 100000 || result.ReverseRepo.PrincipalCashOverlap != 0 {
		t.Fatalf("reverse repo principal resolution = %#v", result.ReverseRepo)
	}
	assertClose(t, result.ReverseRepo.EstimatedNetInterest, 10)
	assertClose(t, result.ReverseRepo.RecognizedNetInterest, 0)
	assertClose(t, result.ReverseRepo.EstimatedReceivable, 100010)
	assertClose(t, result.ReverseRepo.Receivable, 100000)
	if !containsString(result.QualityFlags, "reverse_repo_estimated_interest_excluded") {
		t.Fatalf("quality flags = %#v", result.QualityFlags)
	}
	if result.NAV.PnLComponents["cash_management"] == nil {
		t.Fatalf("missing cash management component: %#v", result.NAV.PnLComponents)
	}
}

func TestCalculateEconomicNAVReleasesConfirmedETFSettlementEstimate(t *testing.T) {
	store := &fakePerformanceStore{
		daily: ledger.DailyPerformance{
			AccountID:          "acct-1",
			TradeDate:          "2026-08-07",
			CashTotal:          1_000_100,
			NetAsset:           1_000_100,
			OpenNetAsset:       1_000_000,
			OpenSnapshotSource: "open",
			CapturedAt:         time.Date(2026, 8, 7, 15, 1, 0, 0, timeutil.Location()),
		},
		baselines: []ledger.NavBaseline{{
			AccountID:          "acct-1",
			EffectiveDate:      "2026-08-01",
			Status:             "confirmed",
			InitialEconomicNAV: 1_000_000,
		}},
		cashByClass: map[string][]ledger.CashLedgerEntry{
			"settlement_adjustment": {{
				EntryID:     "etf-refund-20260807",
				AccountID:   "acct-1",
				TradeDate:   "2026-08-07",
				LedgerType:  "settlement",
				FlowClass:   "settlement_adjustment",
				Amount:      100,
				Status:      "confirmed",
				EffectiveAt: time.Date(2026, 8, 7, 12, 0, 0, 0, timeutil.Location()),
				RawPayload: map[string]any{
					"settlement_kind":          "etf_redemption_fund_refund",
					"source_trade_date":        "2026-08-05",
					"estimated_receivable":     60.0,
					"confirmation_source":      "broker_cash_bridge",
					"effective_time_precision": "date",
				},
			}},
		},
	}
	service, err := New(Options{Store: store, FormulaVersion: "performance_economic_nav.unit"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateEconomicNAV(context.Background(), "acct-1", "20260807", EconomicNAVOptions{})
	if err != nil {
		t.Fatalf("CalculateEconomicNAV() error = %v", err)
	}

	assertClose(t, result.NAV.OpenEconomicNAV, 1_000_060)
	assertClose(t, result.NAV.CloseEconomicNAV, 1_000_100)
	assertClose(t, result.NAV.AccountDayPnL, 40)
	assertClose(t, result.NAV.ReturnDenominator, 1_000_060)
	assertClose(t, result.NAV.SettlementAdjustment, 0)
	assertClose(t, result.Valuation.OpenETFSettlementAsset, 60)
	assertClose(t, result.ETFSettlement.ReceiptAmount, 100)
	assertClose(t, result.ETFSettlement.PostCloseReceiptAmount, 0)
	assertClose(t, result.ETFSettlement.ReleasedEstimate, 60)
	assertClose(t, result.ETFSettlement.SettlementVariance, 40)
	if result.ETFSettlement.ReceiptCount != 1 {
		t.Fatalf("receipt count = %d, want 1", result.ETFSettlement.ReceiptCount)
	}
	if containsString(result.QualityFlags, "nav_contribution_residual_exceeds_warning") {
		t.Fatalf("quality flags = %#v", result.QualityFlags)
	}
	for _, flag := range []string{"etf_settlement_receipt_confirmed", "etf_settlement_estimate_released", "etf_settlement_variance_recognized"} {
		if !containsString(result.QualityFlags, flag) {
			t.Fatalf("missing %s in %#v", flag, result.QualityFlags)
		}
	}
	component, ok := result.NAV.PnLComponents["etf_settlement"].(map[string]any)
	if !ok {
		t.Fatalf("ETF settlement component = %#v", result.NAV.PnLComponents["etf_settlement"])
	}
	assertClose(t, component["pnl"].(float64), 40)
}

func TestEconomicNAVExternalWithdrawalAfterSnapshot(t *testing.T) {
	at := time.Date(2026, 11, 23, 15, 14, 36, 0, timeutil.Location())
	capture := at.Add(-13 * time.Minute)
	store := &fakePerformanceStore{
		daily: ledger.DailyPerformance{AccountID: "acct-1", TradeDate: "2026-11-23", OpenNetAsset: 100000, CashTotal: 100000, NetAsset: 100000, CapturedAt: capture, OpenSnapshotSource: "open"},
		observations: map[string]ledger.AssetPositionObservation{
			"open":  {CashTotal: 100000, NetAsset: 100000},
			"close": {CashTotal: 100000, NetAsset: 100000, CapturedAt: capture},
		},
		baselines: []ledger.NavBaseline{{AccountID: "acct-1", EffectiveDate: "2026-11-01", Status: "confirmed", InitialEconomicNAV: 100000}},
		cashByClass: map[string][]ledger.CashLedgerEntry{"external_flow": {{
			EntryID: "withdraw-1", AccountID: "acct-1", TradeDate: "2026-11-23", Status: "confirmed",
			LedgerType: "withdraw", FlowClass: "external_flow", Amount: -20000, EffectiveAt: at.UTC(),
			RawPayload: map[string]any{"broker_time_provided": true, "purpose": "performance_fee_withdrawal"},
		}}},
		repoAccruals: []ledger.ReverseRepoAccrual{{AccountID: "acct-1", TradeDate: "2026-11-23", GatewayOrderID: "repo-1", Principal: 30000, Status: "estimated"}},
	}
	service, err := New(Options{Store: store})
	if err != nil {
		t.Fatal(err)
	}
	run := func() EconomicNAVResult {
		t.Helper()
		result, err := service.CalculateEconomicNAV(context.Background(), "acct-1", "20261123", EconomicNAVOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if result.Status == "blocked" || result.ReverseRepo.PrincipalTreatment != "embedded" {
			t.Fatalf("result = %+v", result)
		}
		assertClose(t, result.NAV.ExternalNetFlow, -20000)
		assertClose(t, result.NAV.CloseEconomicNAV, 80000)
		assertClose(t, result.NAV.ReturnDenominator, 100000)
		assertClose(t, result.NAV.AccountDayPnL, 0)
		assertClose(t, result.NAV.DailyReturn, 0)
		assertClose(t, result.NAV.CumulativeNAV, 1)
		assertClose(t, result.Reconciliation.Residual, 0)
		assertClose(t, result.Reconciliation.OutstandingSettlementAssets, 0)
		return result
	}
	result := run()
	if containsString(result.QualityFlags, "meridian_contribution_market_unavailable") {
		t.Fatal("a repo-only day does not require securities prices")
	}
	assertClose(t, result.Valuation.CloseVisibleCash, 100000)
	assertClose(t, result.Valuation.PostCloseExternalNetFlow, -20000)
	bridge := result.NAV.PnLComponents["cash_bridge"].(map[string]any)
	rows := bridge["weighted_external_flow_details"].([]map[string]any)
	if len(rows) != 1 || rows[0]["weight"] != 0.0 || rows[0]["purpose"] != "performance_fee_withdrawal" || bridge["post_close_external_net_flow"] != -20000.0 {
		t.Fatalf("bridge = %+v", bridge)
	}
	// A later close already includes the withdrawal. Do not deduct it again.
	store.observations["close"] = ledger.AssetPositionObservation{CashTotal: 80000, NetAsset: 80000, CapturedAt: at.Add(time.Minute)}
	store.daily.CashTotal, store.daily.NetAsset = 80000, 80000
	assertClose(t, run().Valuation.PostCloseExternalNetFlow, 0)
	// An authoritative broker basis already reflects the bank withdrawal.
	store.observations["close"] = ledger.AssetPositionObservation{CashTotal: 100000, NetAsset: 100000, CapturedAt: capture}
	store.daily.CashTotal, store.daily.NetAsset = 100000, 100000
	store.observations["reconcile"] = ledger.AssetPositionObservation{
		NetAsset: 80000, Source: "broker_historical_funds_statement_one_time_audit",
		RawPayload: map[string]any{
			"economic_nav_base_confirmed": true, "recurring_import": false,
			"asset_scope":      "broker_reported_total_asset_excluding_fund_occupancy",
			"statement_sha256": "test-sha256", "reported_open_total_asset": 100000.0,
			"reported_close_total_asset": 80000.0, "reported_daily_pnl": 0.0,
			"reported_deposit": 0.0, "reported_withdrawal": 20000.0,
			"open_outstanding_etf_settlement_asset": 0.0, "close_outstanding_etf_settlement_asset": 0.0,
		},
	}
	broker := run()
	if !broker.AssetBasis.Applied || broker.Valuation.PostCloseExternalNetFlow != 0 {
		t.Fatalf("broker cash counted twice: %+v", broker.Valuation)
	}
}

func TestNAVRequiresSecuritiesPrices(t *testing.T) {
	result := ContributionResult{Contributions: []SecurityContribution{{StrategyType: StrategyCashManagement}}}
	if navRequiresSecuritiesPrices(result) {
		t.Fatal("repo-only valuation should not require securities prices")
	}
	result.Contributions = append(result.Contributions, SecurityContribution{SecurityID: "600000.SH"})
	if !navRequiresSecuritiesPrices(result) {
		t.Fatal("mixed portfolios still require securities prices")
	}
}

func TestExternalFlowAfterSnapshotRequiresPreciseSameDayEvidence(t *testing.T) {
	at := time.Date(2026, 11, 23, 15, 1, 0, 0, timeutil.Location())
	precise := map[string]any{"effective_time_precision": "second"}
	flows := []ledger.CashLedgerEntry{
		{EffectiveAt: at, Amount: -100, RawPayload: precise},
		{EffectiveAt: at.Add(-time.Second), Amount: -200, RawPayload: precise},
		{EffectiveAt: at.Add(time.Hour), Amount: -300, RawPayload: map[string]any{"effective_time_precision": "date", "broker_time_provided": true}},
		{EffectiveAt: at.Add(24 * time.Hour), Amount: -400, RawPayload: precise},
		{EffectiveAt: at.Add(time.Hour), Amount: -500},
		{EffectiveAt: at.Add(time.Minute), Amount: 350, RawPayload: precise},
		{EffectiveAt: at.Add(time.Hour), Amount: -50, RawPayload: precise},
	}
	assertClose(t, externalFlowAfterSnapshot(flows, "2026-11-23", at.UTC()), 300)
	assertClose(t, externalFlowAfterSnapshot(flows, "2026-11-23", time.Time{}), 0)
}

func TestCalculateEconomicNAVAddsETFReceiptPostedAfterCloseSnapshot(t *testing.T) {
	store := &fakePerformanceStore{
		daily: ledger.DailyPerformance{
			AccountID:          "acct-1",
			TradeDate:          "2026-08-07",
			CashTotal:          1_000_000,
			NetAsset:           1_000_000,
			OpenNetAsset:       1_000_000,
			OpenSnapshotSource: "open",
			CapturedAt:         time.Date(2026, 8, 7, 15, 1, 0, 0, timeutil.Location()),
		},
		baselines: []ledger.NavBaseline{{
			AccountID:          "acct-1",
			EffectiveDate:      "2026-08-01",
			Status:             "confirmed",
			InitialEconomicNAV: 1_000_000,
		}},
		cashByClass: map[string][]ledger.CashLedgerEntry{
			"settlement_adjustment": {{
				EntryID:     "etf-refund-after-close-20260807",
				AccountID:   "acct-1",
				TradeDate:   "2026-08-07",
				LedgerType:  "settlement",
				FlowClass:   "settlement_adjustment",
				Amount:      100,
				Status:      "confirmed",
				EffectiveAt: time.Date(2026, 8, 7, 18, 53, 57, 0, timeutil.Location()),
				RawPayload: map[string]any{
					"settlement_kind":      "etf_redemption_fund_refund",
					"source_trade_date":    "2026-08-05",
					"estimated_receivable": 60.0,
					"confirmation_source":  "broker_cash_flow_statement",
				},
			}},
		},
	}
	service, err := New(Options{Store: store, FormulaVersion: "performance_economic_nav.unit"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateEconomicNAV(context.Background(), "acct-1", "20260807", EconomicNAVOptions{})
	if err != nil {
		t.Fatalf("CalculateEconomicNAV() error = %v", err)
	}

	assertClose(t, result.NAV.OpenEconomicNAV, 1_000_060)
	assertClose(t, result.NAV.CloseEconomicNAV, 1_000_100)
	assertClose(t, result.NAV.AccountDayPnL, 40)
	assertClose(t, result.Valuation.CloseVisibleCash, 1_000_000)
	assertClose(t, result.Valuation.PostCloseSettlementCash, 100)
	assertClose(t, result.ETFSettlement.PostCloseReceiptAmount, 100)
	for _, flag := range []string{"etf_settlement_receipt_after_close_snapshot", "post_close_cash_added_to_economic_nav"} {
		if !containsString(result.QualityFlags, flag) {
			t.Fatalf("missing %s in %#v", flag, result.QualityFlags)
		}
	}
}

func TestCalculateEconomicNAVDoesNotDoubleCountPostCloseETFReceiptInConfirmedBrokerBasis(t *testing.T) {
	store := &fakePerformanceStore{
		daily: ledger.DailyPerformance{
			AccountID:          "acct-1",
			TradeDate:          "2026-08-07",
			CashTotal:          1_000,
			NetAsset:           1_000,
			OpenNetAsset:       1_000,
			OpenSnapshotSource: "open",
			CapturedAt:         time.Date(2026, 8, 7, 15, 1, 0, 0, timeutil.Location()),
		},
		observations: map[string]ledger.AssetPositionObservation{
			"close": {CashTotal: 1_000, NetAsset: 1_000},
			"reconcile": {
				NetAsset: 1_100,
				Source:   "broker_historical_funds_statement_one_time_audit",
				RawPayload: map[string]any{
					"economic_nav_base_confirmed":            true,
					"recurring_import":                       false,
					"asset_scope":                            "broker_reported_total_asset_excluding_fund_occupancy",
					"statement_sha256":                       "test-sha256",
					"reported_open_total_asset":              1_000.0,
					"reported_close_total_asset":             1_100.0,
					"reported_daily_pnl":                     100.0,
					"reported_deposit":                       0.0,
					"reported_withdrawal":                    0.0,
					"open_outstanding_etf_settlement_asset":  60.0,
					"close_outstanding_etf_settlement_asset": 0.0,
				},
			},
		},
		cashByClass: map[string][]ledger.CashLedgerEntry{
			"settlement_adjustment": {{
				EntryID:     "etf-refund-after-close-in-broker-basis",
				AccountID:   "acct-1",
				TradeDate:   "2026-08-07",
				LedgerType:  "settlement",
				FlowClass:   "settlement_adjustment",
				Amount:      100,
				Status:      "confirmed",
				EffectiveAt: time.Date(2026, 8, 7, 18, 53, 57, 0, timeutil.Location()),
				RawPayload: map[string]any{
					"settlement_kind":      "etf_redemption_fund_refund",
					"source_trade_date":    "2026-08-05",
					"estimated_receivable": 60.0,
					"confirmation_source":  "broker_cash_flow_statement",
				},
			}},
		},
	}
	service, err := New(Options{Store: store, FormulaVersion: "performance_economic_nav.unit"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateEconomicNAV(context.Background(), "acct-1", "20260807", EconomicNAVOptions{})
	if err != nil {
		t.Fatalf("CalculateEconomicNAV() error = %v", err)
	}

	assertClose(t, result.NAV.OpenEconomicNAV, 1_060)
	assertClose(t, result.NAV.CloseEconomicNAV, 1_100)
	assertClose(t, result.NAV.AccountDayPnL, 40)
	assertClose(t, result.ETFSettlement.PostCloseReceiptAmount, 0)
	assertClose(t, result.Valuation.PostCloseSettlementCash, 0)
	if !containsString(result.QualityFlags, "post_close_settlement_included_in_broker_asset_basis") {
		t.Fatalf("missing broker-basis receipt flag in %#v", result.QualityFlags)
	}
	if containsString(result.QualityFlags, "post_close_cash_added_to_economic_nav") {
		t.Fatalf("post-close receipt was added twice: %#v", result.QualityFlags)
	}
}

func TestCalculateEconomicNAVUsesConfirmedBrokerAssetBasis(t *testing.T) {
	store := &fakePerformanceStore{
		daily: ledger.DailyPerformance{
			AccountID:          "acct-1",
			TradeDate:          "2026-08-06",
			CashTotal:          900,
			NetAsset:           900,
			OpenNetAsset:       900,
			OpenSnapshotSource: "open",
		},
		observations: map[string]ledger.AssetPositionObservation{
			"open":  {CashTotal: 900, NetAsset: 900},
			"close": {CashTotal: 900, NetAsset: 900},
			"reconcile": {
				NetAsset: 1_010,
				Source:   "broker_historical_funds_statement_one_time_audit",
				RawPayload: map[string]any{
					"economic_nav_base_confirmed":            true,
					"recurring_import":                       false,
					"asset_scope":                            "broker_reported_total_asset_excluding_fund_occupancy",
					"statement_sha256":                       "test-sha256",
					"reported_open_total_asset":              1_000.0,
					"reported_close_total_asset":             1_010.0,
					"reported_daily_pnl":                     10.0,
					"reported_deposit":                       0.0,
					"reported_withdrawal":                    0.0,
					"open_outstanding_etf_settlement_asset":  20.0,
					"close_outstanding_etf_settlement_asset": 20.0,
				},
			},
		},
	}
	service, err := New(Options{Store: store, FormulaVersion: "performance_economic_nav.unit"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateEconomicNAV(context.Background(), "acct-1", "20260806", EconomicNAVOptions{})
	if err != nil {
		t.Fatalf("CalculateEconomicNAV() error = %v", err)
	}

	if !result.AssetBasis.Applied {
		t.Fatal("AssetBasis.Applied = false, want true")
	}
	assertClose(t, result.NAV.OpenEconomicNAV, 1_020)
	assertClose(t, result.NAV.CloseEconomicNAV, 1_030)
	assertClose(t, result.NAV.AccountDayPnL, 10)
	assertClose(t, result.Reconciliation.InvisibleCounterCash, 110)
	assertClose(t, result.Reconciliation.OutstandingSettlementAssets, 20)
	for _, flag := range []string{"broker_asset_basis_reconciled", "partial_counter_visibility_reconciled", "outstanding_etf_settlement_carried"} {
		if !containsString(result.QualityFlags, flag) {
			t.Fatalf("missing %s in %#v", flag, result.QualityFlags)
		}
	}
}

func TestCalculateEconomicNAVKeepsConfirmedBrokerNAVWhenStrategyAttributionIsPending(t *testing.T) {
	store := &fakePerformanceStore{
		daily: ledger.DailyPerformance{
			AccountID:          "acct-1",
			TradeDate:          "2026-09-21",
			CashTotal:          900,
			NetAsset:           900,
			OpenNetAsset:       1_000,
			OpenSnapshotSource: "open",
		},
		observations: map[string]ledger.AssetPositionObservation{
			"open":  {CashTotal: 1_000, NetAsset: 1_000},
			"close": {CashTotal: 900, NetAsset: 900},
			"reconcile": {
				NetAsset: 1_100,
				Source:   "broker_historical_funds_statement_one_time_audit",
				RawPayload: map[string]any{
					"economic_nav_base_confirmed":            true,
					"recurring_import":                       false,
					"asset_scope":                            "broker_reported_total_asset_excluding_fund_occupancy",
					"statement_sha256":                       "test-sha256",
					"reported_open_total_asset":              1_000.0,
					"reported_close_total_asset":             1_100.0,
					"reported_daily_pnl":                     100.0,
					"reported_deposit":                       0.0,
					"reported_withdrawal":                    0.0,
					"open_outstanding_etf_settlement_asset":  0.0,
					"close_outstanding_etf_settlement_asset": 0.0,
				},
			},
		},
	}
	service, err := New(Options{
		Store:               store,
		FormulaVersion:      "performance_economic_nav.unit",
		WarningToleranceCNY: 1,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateEconomicNAV(context.Background(), "acct-1", "20260921", EconomicNAVOptions{})
	if err != nil {
		t.Fatalf("CalculateEconomicNAV() error = %v", err)
	}

	if result.Status != "provisional" {
		t.Fatalf("Status = %q, want provisional", result.Status)
	}
	assertClose(t, result.NAV.AccountDayPnL, 100)
	for _, flag := range []string{"nav_contribution_residual_exceeds_warning", "strategy_attribution_pending", "broker_asset_basis_account_nav_authoritative"} {
		if !containsString(result.QualityFlags, flag) {
			t.Fatalf("missing %s in %#v", flag, result.QualityFlags)
		}
	}
}

func TestCalculateEconomicNAVDoesNotRequirePreviousNAVAtConfirmedInception(t *testing.T) {
	store := &fakePerformanceStore{
		daily: ledger.DailyPerformance{AccountID: "acct-1", TradeDate: "2026-07-27", CashTotal: 900, NetAsset: 900},
		inception: ledger.PerformanceInception{
			AccountID: "acct-1", InceptionDate: "2026-07-27", Status: "confirmed", CleanStart: true,
		},
		observations: map[string]ledger.AssetPositionObservation{
			"close": {CashTotal: 900, NetAsset: 900},
			"reconcile": {
				NetAsset: 1_010,
				Source:   "broker_historical_funds_statement_one_time_audit",
				RawPayload: map[string]any{
					"economic_nav_base_confirmed":            true,
					"recurring_import":                       false,
					"asset_scope":                            "broker_reported_total_asset_excluding_fund_occupancy",
					"statement_sha256":                       "test-sha256",
					"reported_open_total_asset":              0.0,
					"reported_close_total_asset":             1_010.0,
					"reported_daily_pnl":                     10.0,
					"reported_deposit":                       1_000.0,
					"reported_withdrawal":                    0.0,
					"open_outstanding_etf_settlement_asset":  0.0,
					"close_outstanding_etf_settlement_asset": 0.0,
					"inception_funding_as_open_capital":      true,
				},
			},
		},
	}
	service, err := New(Options{Store: store, FormulaVersion: "performance_economic_nav.unit"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateEconomicNAV(context.Background(), "acct-1", "20260727", EconomicNAVOptions{})
	if err != nil {
		t.Fatalf("CalculateEconomicNAV() error = %v", err)
	}
	if containsString(result.QualityFlags, "missing_previous_economic_nav") {
		t.Fatalf("unexpected missing_previous_economic_nav in %#v", result.QualityFlags)
	}
	assertClose(t, result.NAV.OpenEconomicNAV, 1_000)
	assertClose(t, result.NAV.AccountDayPnL, 10)
}

func TestCalculateEconomicNAVDoesNotRequirePreviousNAVAtCleanInceptionWithoutFundingMarker(t *testing.T) {
	store := &fakePerformanceStore{
		daily: ledger.DailyPerformance{
			AccountID:          "acct-1",
			TradeDate:          "2026-07-27",
			CashTotal:          1_010,
			NetAsset:           1_010,
			OpenNetAsset:       1_000,
			OpenSnapshotSource: "open",
		},
		inception: ledger.PerformanceInception{
			AccountID: "acct-1", InceptionDate: "2026-07-27", Status: "confirmed", CleanStart: true,
		},
		observations: map[string]ledger.AssetPositionObservation{
			"open":  {CashTotal: 1_000, NetAsset: 1_000},
			"close": {CashTotal: 1_010, NetAsset: 1_010},
		},
	}
	service, err := New(Options{Store: store, FormulaVersion: "performance_economic_nav.unit"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateEconomicNAV(context.Background(), "acct-1", "20260727", EconomicNAVOptions{})
	if err != nil {
		t.Fatalf("CalculateEconomicNAV() error = %v", err)
	}

	assertClose(t, result.NAV.OpenEconomicNAV, 1_000)
	assertClose(t, result.NAV.CloseEconomicNAV, 1_010)
	assertClose(t, result.NAV.AccountDayPnL, 10)
	if containsString(result.QualityFlags, "missing_previous_economic_nav") {
		t.Fatalf("unexpected missing_previous_economic_nav in %#v", result.QualityFlags)
	}
}

func TestConfirmedBrokerAssetBasisRejectsSettlementCarryMismatch(t *testing.T) {
	observation := ledger.AssetPositionObservation{
		NetAsset: 1_010,
		Source:   "broker_historical_funds_statement_one_time_audit",
		RawPayload: map[string]any{
			"economic_nav_base_confirmed":            true,
			"recurring_import":                       false,
			"asset_scope":                            "broker_reported_total_asset_excluding_fund_occupancy",
			"statement_sha256":                       "test-sha256",
			"reported_open_total_asset":              1_000.0,
			"reported_close_total_asset":             1_010.0,
			"reported_daily_pnl":                     10.0,
			"reported_deposit":                       0.0,
			"reported_withdrawal":                    0.0,
			"open_outstanding_etf_settlement_asset":  20.0,
			"close_outstanding_etf_settlement_asset": 25.0,
		},
	}

	_, _, err := confirmedBrokerAssetBasis(observation, 3, 0, false)
	if err == nil || !strings.Contains(err.Error(), "does not match current carry") {
		t.Fatalf("confirmedBrokerAssetBasis() error = %v", err)
	}
}

func TestPerformanceNAVSupportsContinuityFromBrokerStatement(t *testing.T) {
	if !performanceNAVSupportsContinuity("broker_reconstructed_economic_nav.v1", "performance_economic_nav.v2.7") {
		t.Fatal("verified reconstructed account NAV must carry into subsequent daily NAV")
	}
	if !performanceNAVSupportsContinuity("broker_statement_nav.v1", "performance_economic_nav.v2.7") {
		t.Fatal("broker statement NAV must be eligible as the previous confirmed account NAV")
	}
	if performanceNAVSupportsContinuity("legacy_cash_snapshot_diagnostic", "performance_economic_nav.v2.7") {
		t.Fatal("legacy cash diagnostics must not enter NAV continuity")
	}
}

func TestConfirmedBrokerAssetBasisAcceptsSignedSettlementLiabilityRelease(t *testing.T) {
	observation := ledger.AssetPositionObservation{
		NetAsset: 4_318_640.10,
		Source:   "broker_historical_funds_statement_one_time_audit",
		RawPayload: map[string]any{
			"economic_nav_base_confirmed":            true,
			"recurring_import":                       false,
			"asset_scope":                            "broker_reported_total_asset_excluding_fund_occupancy",
			"statement_sha256":                       "test-sha256",
			"reported_open_total_asset":              4_316_154.10,
			"reported_close_total_asset":             4_318_640.10,
			"reported_daily_pnl":                     2_486.00,
			"reported_deposit":                       0.0,
			"reported_withdrawal":                    0.0,
			"open_outstanding_etf_settlement_asset":  949.73,
			"close_outstanding_etf_settlement_asset": -1_419.22,
		},
	}

	basis, flags, err := confirmedBrokerAssetBasis(observation, 0, 2_368.95, false)
	if err != nil {
		t.Fatalf("confirmedBrokerAssetBasis() error = %v", err)
	}
	assertClose(t, basis.OpenEconomicNAV, 4_317_103.83)
	assertClose(t, basis.CloseEconomicNAV, 4_317_220.88)
	if !containsString(flags, "outstanding_etf_settlement_carried") {
		t.Fatalf("flags = %#v", flags)
	}
}

func TestConfirmedBrokerAssetBasisUsesCleanInceptionFundingAsOpenCapital(t *testing.T) {
	observation := ledger.AssetPositionObservation{
		NetAsset: 1_010,
		Source:   "broker_historical_funds_statement_one_time_audit",
		RawPayload: map[string]any{
			"economic_nav_base_confirmed":            true,
			"recurring_import":                       false,
			"asset_scope":                            "broker_reported_total_asset_excluding_fund_occupancy",
			"statement_sha256":                       "test-sha256",
			"reported_open_total_asset":              0.0,
			"reported_close_total_asset":             1_010.0,
			"reported_daily_pnl":                     10.0,
			"reported_deposit":                       1_000.0,
			"reported_withdrawal":                    0.0,
			"open_outstanding_etf_settlement_asset":  0.0,
			"close_outstanding_etf_settlement_asset": 0.0,
			"inception_funding_as_open_capital":      true,
		},
	}

	basis, flags, err := confirmedBrokerAssetBasis(observation, 0, 0, true)
	if err != nil {
		t.Fatalf("confirmedBrokerAssetBasis() error = %v", err)
	}
	assertClose(t, basis.OpenEconomicNAV, 1_000)
	assertClose(t, basis.CloseEconomicNAV, 1_010)
	if !basis.InceptionFundingAsOpenCapital || !containsString(flags, "broker_inception_funding_as_open_capital") {
		t.Fatalf("basis/flags = %#v / %#v", basis, flags)
	}

	if _, _, err := confirmedBrokerAssetBasis(observation, 0, 0, false); err == nil {
		t.Fatal("confirmedBrokerAssetBasis() accepted unconfirmed inception funding")
	}
}

func TestCalculateEconomicNAVAttributesSupplementalETFSettlementWithoutReleasingEstimateAgain(t *testing.T) {
	store := &fakePerformanceStore{
		daily: ledger.DailyPerformance{
			AccountID:          "acct-1",
			TradeDate:          "2026-08-10",
			CashTotal:          1_000_100,
			NetAsset:           1_000_100,
			OpenNetAsset:       1_000_000,
			OpenSnapshotSource: "open",
		},
		baselines: []ledger.NavBaseline{{
			AccountID:          "acct-1",
			EffectiveDate:      "2026-08-01",
			Status:             "confirmed",
			InitialEconomicNAV: 1_000_000,
		}},
		cashByClass: map[string][]ledger.CashLedgerEntry{
			"settlement_adjustment": {{
				EntryID:     "etf-refund-supplemental-20260810",
				AccountID:   "acct-1",
				TradeDate:   "2026-08-10",
				LedgerType:  "settlement",
				FlowClass:   "settlement_adjustment",
				Amount:      100,
				Status:      "confirmed",
				EffectiveAt: time.Date(2026, 8, 10, 12, 0, 0, 0, timeutil.Location()),
				RawPayload: map[string]any{
					"settlement_kind":        "etf_redemption_fund_refund",
					"source_trade_date":      "2026-08-05",
					"estimated_receivable":   60.0,
					"released_estimate":      0.0,
					"receipt_stage":          "supplemental",
					"settlement_group_id":    "etf-redemption-acct-1-20260805",
					"prior_receipt_entry_id": "etf-refund-20260807",
					"confirmation_source":    "broker_cash_bridge",
				},
			}},
		},
	}
	service, err := New(Options{Store: store, FormulaVersion: "performance_economic_nav.unit"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateEconomicNAV(context.Background(), "acct-1", "20260810", EconomicNAVOptions{})
	if err != nil {
		t.Fatalf("CalculateEconomicNAV() error = %v", err)
	}

	assertClose(t, result.NAV.OpenEconomicNAV, 1_000_000)
	assertClose(t, result.NAV.CloseEconomicNAV, 1_000_100)
	assertClose(t, result.NAV.AccountDayPnL, 100)
	assertClose(t, result.Valuation.OpenETFSettlementAsset, 0)
	assertClose(t, result.ETFSettlement.ReceiptAmount, 100)
	assertClose(t, result.ETFSettlement.ReleasedEstimate, 0)
	assertClose(t, result.ETFSettlement.SettlementVariance, 100)
	if result.ETFSettlement.ReceiptCount != 1 {
		t.Fatalf("receipt count = %d, want 1", result.ETFSettlement.ReceiptCount)
	}
	for _, flag := range []string{"etf_settlement_receipt_confirmed", "etf_settlement_supplemental_receipt", "etf_settlement_variance_recognized"} {
		if !containsString(result.QualityFlags, flag) {
			t.Fatalf("missing %s in %#v", flag, result.QualityFlags)
		}
	}
	if containsString(result.QualityFlags, "etf_settlement_estimate_released") {
		t.Fatalf("supplemental receipt released estimate again: %#v", result.QualityFlags)
	}
	if len(result.ETFSettlement.Details) != 1 || result.ETFSettlement.Details[0]["receipt_stage"] != "supplemental" {
		t.Fatalf("settlement details = %#v", result.ETFSettlement.Details)
	}
}

func TestResolveReverseRepoPrincipalUsesAccountingIdentity(t *testing.T) {
	tests := []struct {
		name                    string
		baseCloseNAV            float64
		openEconomicNAV         float64
		formalAttributedPnL     float64
		wantTreatment           string
		wantCashOverlap         float64
		wantPrincipalReceivable float64
		wantAmbiguous           bool
	}{
		{
			name:                    "principal separate from visible cash",
			baseCloseNAV:            900,
			openEconomicNAV:         1000,
			formalAttributedPnL:     0,
			wantTreatment:           "separate",
			wantPrincipalReceivable: 100,
		},
		{
			name:                "principal embedded in visible cash",
			baseCloseNAV:        1000,
			openEconomicNAV:     1000,
			formalAttributedPnL: 0,
			wantTreatment:       "embedded",
			wantCashOverlap:     100,
		},
		{
			name:                    "ambiguous bridge is blocked",
			baseCloseNAV:            950,
			openEconomicNAV:         1000,
			formalAttributedPnL:     0,
			wantTreatment:           "ambiguous",
			wantPrincipalReceivable: 0,
			wantCashOverlap:         100,
			wantAmbiguous:           true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			summary := EconomicNAVReverseRepoSummary{
				Orders:               1,
				Principal:            100,
				NetInterest:          2,
				EstimatedNetInterest: 2,
			}
			flags := resolveReverseRepoPrincipal(&summary, tt.baseCloseNAV, tt.openEconomicNAV, 0, 0, tt.formalAttributedPnL, 10)

			if summary.PrincipalTreatment != tt.wantTreatment {
				t.Fatalf("treatment = %q, want %q", summary.PrincipalTreatment, tt.wantTreatment)
			}
			assertClose(t, summary.PrincipalCashOverlap, tt.wantCashOverlap)
			assertClose(t, summary.PrincipalReceivable, tt.wantPrincipalReceivable)
			assertClose(t, summary.Receivable, tt.wantPrincipalReceivable)
			assertClose(t, summary.RecognizedNetInterest, 0)
			if containsString(flags, "reverse_repo_principal_treatment_ambiguous") != tt.wantAmbiguous {
				t.Fatalf("flags = %#v", flags)
			}
		})
	}
}

func TestCalculateReturnDenominatorUsesMidSessionWeightForDateOnlyCashFlow(t *testing.T) {
	tradeDate := time.Date(2026, 7, 29, 0, 0, 0, 0, timeutil.Location())
	flows := []ledger.CashLedgerEntry{{
		EntryID:     "withdraw-date-only",
		Amount:      -200,
		EffectiveAt: time.Date(2026, 7, 29, 15, 0, 0, 0, timeutil.Location()),
		RawPayload: map[string]any{
			"effective_time_precision": "date",
		},
	}}

	denominator, details, flags := calculateReturnDenominator(1000, flows, tradeDate)

	assertClose(t, denominator, 900)
	if len(details) != 1 || details[0]["weight"] != 0.5 || details[0]["weighted"] != -100.0 || details[0]["effective_time_precision"] != "date" {
		t.Fatalf("weight details = %#v", details)
	}
	if !containsString(flags, "external_flow_time_estimated_mid_session") {
		t.Fatalf("flags = %#v", flags)
	}
}

func TestCalculateEconomicNAVUsesMeridianPositionValuationInsteadOfBrokerCost(t *testing.T) {
	store := &fakePerformanceStore{
		daily: ledger.DailyPerformance{
			AccountID:          "acct-1",
			TradeDate:          "2026-07-24",
			CashTotal:          899500,
			NetAsset:           899500,
			OpenNetAsset:       900000,
			OpenSnapshotSource: "open",
		},
		positions: map[string][]trading.Position{
			"open": {{
				AccountID:   "acct-1",
				Symbol:      "600000",
				Exchange:    trading.ExchangeSH,
				Quantity:    100,
				AvgCost:     9999,
				MarketValue: 999900,
			}},
			"close": {{
				AccountID:   "acct-1",
				Symbol:      "600000",
				Exchange:    trading.ExchangeSH,
				Quantity:    150,
				AvgCost:     8888,
				MarketValue: 1333200,
			}},
		},
		observations: map[string]ledger.AssetPositionObservation{
			"open": {
				CashTotal:           900000,
				NetAsset:            1899900,
				PositionMarketValue: 999900,
			},
			"close": {
				CashTotal:           899500,
				NetAsset:            2232700,
				PositionMarketValue: 1333200,
			},
		},
		fills: []trading.Fill{{
			FillID:         "buy-1",
			AccountID:      "acct-1",
			GatewayOrderID: "order-1",
			Symbol:         "600000",
			Exchange:       trading.ExchangeSH,
			TradeSide:      trading.TradeSideBuy,
			BusinessType:   trading.BusinessTypeStock,
			Price:          10,
			Qty:            50,
		}},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "instrument_type": "stock",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "pre_close": 9.0, "close": 11.0,
		}}}},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateEconomicNAV(context.Background(), "acct-1", "20260724", EconomicNAVOptions{})
	if err != nil {
		t.Fatalf("CalculateEconomicNAV() error = %v", err)
	}
	assertClose(t, result.Valuation.OpenPositionValue, 900)
	assertClose(t, result.Valuation.ClosePositionValue, 1650)
	assertClose(t, result.NAV.OpenEconomicNAV, 900900)
	assertClose(t, result.NAV.CloseEconomicNAV, 901150)
	assertClose(t, result.NAV.AccountDayPnL, 250)
	if result.Valuation.BrokerOpenPositionValue == result.Valuation.OpenPositionValue || result.Valuation.BrokerClosePositionValue == result.Valuation.ClosePositionValue {
		t.Fatalf("broker values unexpectedly used: %#v", result.Valuation)
	}
	if !containsString(result.QualityFlags, "broker_position_cost_excluded") {
		t.Fatalf("quality flags = %#v", result.QualityFlags)
	}
}

func TestCalculateEconomicNAVDoesNotDoubleCountPositionsWhenOpenAssetFallsBackToPreviousClose(t *testing.T) {
	store := &fakePerformanceStore{
		daily: ledger.DailyPerformance{
			AccountID:          "acct-1",
			TradeDate:          "2026-09-21",
			CashTotal:          850,
			NetAsset:           1050,
			PreviousNetAsset:   1000,
			OpenNetAsset:       1000,
			OpenSnapshotSource: "previous_close_fallback",
			QualityFlags:       []string{"missing_open_asset", "open_asset_fallback"},
		},
		positions: map[string][]trading.Position{
			"open": {{
				AccountID: "acct-1",
				Symbol:    "600000",
				Exchange:  trading.ExchangeSH,
				Quantity:  20,
			}},
			"close": {{
				AccountID: "acct-1",
				Symbol:    "600000",
				Exchange:  trading.ExchangeSH,
				Quantity:  20,
			}},
		},
		observationErr: ledger.ErrAssetNotFound,
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "instrument_type": "stock",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "pre_close": 10.0, "close": 10.0,
		}}}},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateEconomicNAV(context.Background(), "acct-1", "20260921", EconomicNAVOptions{})
	if err != nil {
		t.Fatalf("CalculateEconomicNAV() error = %v", err)
	}

	assertClose(t, result.Valuation.OpenPositionValue, 200)
	assertClose(t, result.Valuation.OpenVisibleCash, 800)
	assertClose(t, result.NAV.OpenEconomicNAV, 1000)
	if !containsString(result.QualityFlags, "open_asset_fallback") ||
		!containsString(result.QualityFlags, "open_asset_observation_unavailable") ||
		!containsString(result.QualityFlags, "open_cash_derived_from_economic_nav") {
		t.Fatalf("quality flags = %#v", result.QualityFlags)
	}
}

func TestCalculateEconomicNAVBlocksWhenPreviousTradingDayNAVIsMissing(t *testing.T) {
	store := &fakePerformanceStore{
		daily: ledger.DailyPerformance{
			AccountID:          "acct-1",
			TradeDate:          "2026-09-22",
			CashTotal:          1010,
			NetAsset:           1010,
			PreviousNetAsset:   1000,
			OpenNetAsset:       1000,
			OpenSnapshotSource: "open",
		},
		observations: map[string]ledger.AssetPositionObservation{
			"open":  {CashTotal: 1000, NetAsset: 1000},
			"close": {CashTotal: 1010, NetAsset: 1010},
		},
		inception: ledger.PerformanceInception{
			AccountID: "acct-1", InceptionDate: "2026-09-18", Status: "confirmed", CleanStart: true,
		},
		navs: []ledger.PerformanceNAV{{
			AccountID:      "acct-1",
			TradeDate:      "2026-09-18",
			Status:         "provisional",
			FormulaVersion: "performance_economic_nav.unit",
			CumulativeNAV:  1,
		}},
	}
	service, err := New(Options{
		Store:          store,
		Calendar:       weekdayCalendar{},
		FormulaVersion: "performance_economic_nav.unit",
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateEconomicNAV(context.Background(), "acct-1", "20260922", EconomicNAVOptions{})
	if err != nil {
		t.Fatalf("CalculateEconomicNAV() error = %v", err)
	}
	if result.Status != "blocked" || result.NAV.Status != "blocked" {
		t.Fatalf("status = %q nav status = %q, want blocked", result.Status, result.NAV.Status)
	}
	if !containsString(result.QualityFlags, "previous_economic_nav_gap") {
		t.Fatalf("quality flags = %#v", result.QualityFlags)
	}
}

func TestCalculateCostLedgerRollsTrustedOpeningCostWithMovingAverage(t *testing.T) {
	store := &fakePerformanceStore{
		inception: ledger.PerformanceInception{
			AccountID:             "acct-1",
			InceptionDate:         "2026-07-24",
			Status:                "confirmed",
			CleanStart:            true,
			OpeningPositionSource: "broker_open_snapshot",
		},
		positions: map[string][]trading.Position{
			"open": {{
				AccountID: "acct-1",
				Symbol:    "600000",
				Exchange:  trading.ExchangeSH,
				Quantity:  100,
				AvgCost:   10,
			}},
			"close": {{
				AccountID: "acct-1",
				Symbol:    "600000",
				Exchange:  trading.ExchangeSH,
				Quantity:  150,
			}},
		},
		fills: []trading.Fill{
			{FillID: "buy", AccountID: "acct-1", GatewayOrderID: "buy-order", Symbol: "600000", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideBuy, BusinessType: trading.BusinessTypeStock, Price: 12, Qty: 100, Fee: 2},
			{FillID: "sell", AccountID: "acct-1", GatewayOrderID: "sell-order", Symbol: "600000", Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideSell, BusinessType: trading.BusinessTypeStock, Price: 14, Qty: 50, Fee: 1},
			{FillID: "repo", AccountID: "acct-1", GatewayOrderID: "repo-order", Symbol: "131810", Exchange: trading.ExchangeSZ, TradeSide: trading.TradeSideSell, BusinessType: trading.BusinessTypeStock, Price: 1.085, Qty: 100},
		},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "instrument_type": "stock",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "pre_close": 11.0, "close": 13.0,
		}}}},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateCostLedger(context.Background(), "acct-1", "20260724", CostLedgerOptions{Persist: true})
	if err != nil {
		t.Fatalf("CalculateCostLedger() error = %v", err)
	}
	if result.Status != "calculated" || !result.Persisted || len(result.Positions) != 1 {
		t.Fatalf("result = %#v", result)
	}
	if !containsString(result.QualityFlags, "reverse_repo_excluded_from_position_cost") {
		t.Fatalf("missing repo exclusion: %v", result.QualityFlags)
	}
	item := result.Positions[0]
	if item.CloseQuantity != 150 || item.QuantityResidual != 0 {
		t.Fatalf("quantity state = %#v", item)
	}
	assertClose(t, item.CloseTotalCost, 1651.5)
	assertClose(t, item.AverageCost, 11.01)
	assertClose(t, item.RealizedPnL, 148.5)
	assertClose(t, item.CloseMarketValue, 1950)
	assertClose(t, item.UnrealizedPnL, 298.5)
	if len(store.costUpserts) != 1 {
		t.Fatalf("cost upserts = %#v", store.costUpserts)
	}
}

func TestCalculateCostLedgerMarksInceptionCostAtMeridianPreClose(t *testing.T) {
	store := &fakePerformanceStore{
		inception: ledger.PerformanceInception{
			AccountID:             "acct-1",
			InceptionDate:         "2026-07-24",
			Status:                "confirmed",
			OpeningPositionSource: "broker_open_snapshot",
			CostSource:            "meridian_pre_close_mark_to_market",
		},
		positions: map[string][]trading.Position{
			"open": {{
				AccountID:     "acct-1",
				Symbol:        "510300",
				Exchange:      trading.ExchangeSH,
				Quantity:      1000,
				AvgCost:       0.25,
				TotalCost:     250,
				CostComplete:  true,
				AvgCostSource: "broker_total_position_cost",
			}},
			"close": {{
				AccountID: "acct-1",
				Symbol:    "510300",
				Exchange:  trading.ExchangeSH,
				Quantity:  1000,
			}},
		},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "510300.SH", "instrument_type": "etf",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "510300.SH", "pre_close": 4.0, "close": 4.1,
		}}}},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateCostLedger(context.Background(), "acct-1", "20260724", CostLedgerOptions{})
	if err != nil {
		t.Fatalf("CalculateCostLedger() error = %v", err)
	}
	if result.Status != "calculated" || result.FormulaVersion != "performance_position_cost.v3.3" || len(result.Positions) != 1 {
		t.Fatalf("result = %#v", result)
	}
	if result.OpeningSource != "meridian_pre_close_mark_to_market" ||
		!containsString(result.QualityFlags, "inception_cost_marked_to_meridian_pre_close") {
		t.Fatalf("opening source/flags = %q / %#v", result.OpeningSource, result.QualityFlags)
	}
	item := result.Positions[0]
	assertClose(t, item.OpenTotalCost, 4000)
	assertClose(t, item.CloseTotalCost, 4000)
	assertClose(t, item.AverageCost, 4)
	assertClose(t, item.CloseMarketValue, 4100)
	assertClose(t, item.UnrealizedPnL, 100)
	if item.OpeningSource != "meridian_pre_close_mark_to_market" ||
		!containsString(item.QualityFlags, "meridian_pre_close_inception_cost") {
		t.Fatalf("position source/flags = %q / %#v", item.OpeningSource, item.QualityFlags)
	}
}

func TestCalculateCostLedgerBlocksMarkedInceptionWithoutMeridianPreClose(t *testing.T) {
	store := &fakePerformanceStore{
		inception: ledger.PerformanceInception{
			AccountID:             "acct-1",
			InceptionDate:         "2026-07-24",
			Status:                "confirmed",
			OpeningPositionSource: "broker_open_snapshot",
			CostSource:            "meridian_pre_close_mark_to_market",
		},
		positions: map[string][]trading.Position{
			"open":  {{AccountID: "acct-1", Symbol: "510300", Exchange: trading.ExchangeSH, Quantity: 1000, TotalCost: 250, CostComplete: true}},
			"close": {{AccountID: "acct-1", Symbol: "510300", Exchange: trading.ExchangeSH, Quantity: 1000}},
		},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "510300.SH", "instrument_type": "etf",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "510300.SH", "close": 4.1,
		}}}},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateCostLedger(context.Background(), "acct-1", "20260724", CostLedgerOptions{})
	if err != nil {
		t.Fatalf("CalculateCostLedger() error = %v", err)
	}
	if result.Status != "blocked" || len(result.Positions) != 1 ||
		!containsString(result.Positions[0].QualityFlags, "missing_meridian_pre_close_inception_cost") {
		t.Fatalf("result = %#v", result)
	}
	if result.Positions[0].OpenTotalCost != 0 {
		t.Fatalf("broker cost must not be used as fallback: %#v", result.Positions[0])
	}
}

func TestCalculateCostLedgerUsesPreviousCloseWhenOpenSnapshotIsMissing(t *testing.T) {
	store := &fakePerformanceStore{
		inception: ledger.PerformanceInception{
			AccountID:             "acct-1",
			InceptionDate:         "2026-07-22",
			Status:                "confirmed",
			CleanStart:            true,
			OpeningPositionSource: "confirmed_empty_security_position",
		},
		costStates: []ledger.PositionCostState{{
			AccountID:      "acct-1",
			TradeDate:      "2026-07-22",
			Symbol:         "600000",
			Exchange:       "SH",
			CostBucket:     "CORE",
			Status:         "calculated",
			CloseQuantity:  100,
			CloseTotalCost: 1000,
		}},
		positionsByDate: map[string][]trading.Position{
			"2026-07-22|close": {{
				AccountID: "acct-1",
				TradeDate: "2026-07-22",
				Symbol:    "600000",
				Exchange:  trading.ExchangeSH,
				Quantity:  100,
			}},
		},
		fills: []trading.Fill{{
			FillID:         "sell",
			AccountID:      "acct-1",
			GatewayOrderID: "sell-order",
			Symbol:         "600000",
			Exchange:       trading.ExchangeSH,
			TradeSide:      trading.TradeSideSell,
			BusinessType:   trading.BusinessTypeStock,
			Price:          11,
			Qty:            100,
			Fee:            1,
		}},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "instrument_type": "stock",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "pre_close": 10.0, "close": 11.0,
		}}}},
	}
	service, err := New(Options{Store: store, Calendar: weekdayCalendar{}, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateCostLedger(context.Background(), "acct-1", "20260723", CostLedgerOptions{})
	if err != nil {
		t.Fatalf("CalculateCostLedger() error = %v", err)
	}
	if result.Status != "calculated" || len(result.Positions) != 1 {
		t.Fatalf("result = %#v", result)
	}
	if !containsString(result.QualityFlags, "open_positions_from_previous_close") {
		t.Fatalf("quality flags = %#v", result.QualityFlags)
	}
	item := result.Positions[0]
	if item.OpenQuantity != 100 || item.SellQuantity != 100 || item.CloseQuantity != 0 || item.QuantityResidual != 0 {
		t.Fatalf("quantity state = %#v", item)
	}
	assertClose(t, item.OpenTotalCost, 1000)
	assertClose(t, item.RealizedPnL, 99)
	if containsString(item.QualityFlags, "unexplained_open_quantity_change") {
		t.Fatalf("unexpected corporate action mismatch: %#v", item.QualityFlags)
	}
}

func TestCalculateCostLedgerBlocksQuantityMismatch(t *testing.T) {
	store := &fakePerformanceStore{
		inception: ledger.PerformanceInception{
			AccountID:             "acct-1",
			InceptionDate:         "2026-07-24",
			Status:                "confirmed",
			OpeningPositionSource: "broker_open_snapshot",
		},
		positions: map[string][]trading.Position{
			"open":  {{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100, AvgCost: 10}},
			"close": {{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 80}},
		},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "instrument_type": "stock",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "pre_close": 10.0, "close": 11.0,
		}}}},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	result, err := service.CalculateCostLedger(context.Background(), "acct-1", "20260724", CostLedgerOptions{})
	if err != nil {
		t.Fatalf("CalculateCostLedger() error = %v", err)
	}
	if result.Status != "blocked" || result.Summary.QuantityBreaks != 1 {
		t.Fatalf("result = %#v", result)
	}
	if !containsString(result.Positions[0].QualityFlags, "position_quantity_not_reconciled") {
		t.Fatalf("quality flags = %#v", result.Positions[0].QualityFlags)
	}
}

func TestCalculateCostLedgerReanchorsTrustedBrokerCostAcrossTradingDayGap(t *testing.T) {
	store := &fakePerformanceStore{
		inception: ledger.PerformanceInception{
			AccountID:             "acct-1",
			InceptionDate:         "2026-07-28",
			Status:                "confirmed",
			OpeningPositionSource: "broker_open_snapshot",
			CostSource:            "broker_open_snapshot",
		},
		costStates: []ledger.PositionCostState{{
			AccountID:      "acct-1",
			TradeDate:      "2026-07-30",
			Symbol:         "600000",
			Exchange:       "SH",
			CostBucket:     "CORE",
			Status:         "calculated",
			CloseQuantity:  300,
			CloseTotalCost: 3000,
		}},
		positions: map[string][]trading.Position{
			"open":  {{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100, AvgCost: 10}},
			"close": {{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100}},
		},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "instrument_type": "stock",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "pre_close": 10.0, "close": 11.0,
		}}}},
	}
	service, err := New(Options{Store: store, Calendar: weekdayCalendar{}, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateCostLedger(context.Background(), "acct-1", "20260803", CostLedgerOptions{})
	if err != nil {
		t.Fatalf("CalculateCostLedger() error = %v", err)
	}
	if result.Status != "calculated" || result.OpeningSource != "broker_open_snapshot_cost_reanchor" {
		t.Fatalf("result = %#v", result)
	}
	if !containsString(result.QualityFlags, "previous_cost_state_gap_reanchored") || len(result.Positions) != 1 {
		t.Fatalf("quality/positions = %#v / %#v", result.QualityFlags, result.Positions)
	}
	item := result.Positions[0]
	if item.OpenQuantity != 100 || item.CloseQuantity != 100 || item.QuantityResidual != 0 {
		t.Fatalf("quantity state = %#v", item)
	}
	assertClose(t, item.OpenTotalCost, 1000)
	assertClose(t, item.CloseTotalCost, 1000)
}

func TestCalculateCostLedgerContinuesCleanStartAcrossFlatStateGap(t *testing.T) {
	store := &fakePerformanceStore{
		inception: ledger.PerformanceInception{
			AccountID:             "acct-1",
			InceptionDate:         "2026-07-22",
			Status:                "confirmed",
			CleanStart:            true,
			OpeningPositionSource: "confirmed_empty_security_position",
			CostSource:            "broker_open_snapshot",
		},
		costStates: []ledger.PositionCostState{{
			AccountID:      "acct-1",
			TradeDate:      "2026-07-23",
			Symbol:         "600000",
			Exchange:       "SH",
			CostBucket:     "CORE",
			Status:         "calculated",
			CloseQuantity:  0,
			CloseTotalCost: 0,
		}},
		positionsByDate: map[string][]trading.Position{
			"2026-07-27|close": {{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100}},
		},
		fills: []trading.Fill{{
			FillID:         "buy",
			AccountID:      "acct-1",
			GatewayOrderID: "buy-order",
			Symbol:         "600000",
			Exchange:       trading.ExchangeSH,
			TradeSide:      trading.TradeSideBuy,
			BusinessType:   trading.BusinessTypeStock,
			Price:          10,
			Qty:            100,
			Fee:            1,
		}},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "instrument_type": "stock",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "pre_close": 10.0, "close": 10.0,
		}}}},
		adjustFactors: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "ex_date": 20260727, "ex_factor": 0.95, "source": "mysql_ti_db",
		}}}},
	}
	service, err := New(Options{Store: store, Calendar: weekdayCalendar{}, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateCostLedger(context.Background(), "acct-1", "20260727", CostLedgerOptions{})
	if err != nil {
		t.Fatalf("CalculateCostLedger() error = %v", err)
	}
	if result.Status != "calculated" || result.OpeningSource != "relay_previous_close_cost" {
		t.Fatalf("result = %#v", result)
	}
	if !containsString(result.QualityFlags, "empty_clean_start_continuation") || containsString(result.QualityFlags, "previous_cost_state_gap_reanchored") {
		t.Fatalf("quality flags = %#v", result.QualityFlags)
	}
	if len(result.Positions) != 1 || result.Positions[0].CloseQuantity != 100 || result.Positions[0].QuantityResidual != 0 {
		t.Fatalf("positions = %#v", result.Positions)
	}
	if result.Summary.CorporateActions != 0 || result.Positions[0].CorporateActionType != "none" || containsString(result.QualityFlags, "corporate_action_price_adjustment") {
		t.Fatalf("zero opening position must not receive corporate action: %#v", result)
	}
}

func TestCalculateCostLedgerBlocksTradingDayGapWithoutTrustedBrokerCost(t *testing.T) {
	store := &fakePerformanceStore{
		inception: ledger.PerformanceInception{
			AccountID:             "acct-1",
			InceptionDate:         "2026-07-28",
			Status:                "confirmed",
			OpeningPositionSource: "relay_previous_close",
			CostSource:            "relay_moving_average",
		},
		costStates: []ledger.PositionCostState{{
			AccountID:      "acct-1",
			TradeDate:      "2026-07-30",
			Symbol:         "600000",
			Exchange:       "SH",
			CostBucket:     "CORE",
			Status:         "calculated",
			CloseQuantity:  300,
			CloseTotalCost: 3000,
		}},
		positions: map[string][]trading.Position{
			"open":  {{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100, AvgCost: 10}},
			"close": {{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100}},
		},
	}
	service, err := New(Options{Store: store, Calendar: weekdayCalendar{}, Market: &fakeContributionMarket{}})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateCostLedger(context.Background(), "acct-1", "20260803", CostLedgerOptions{})
	if err != nil {
		t.Fatalf("CalculateCostLedger() error = %v", err)
	}
	if result.Status != "blocked" || !containsString(result.QualityFlags, "previous_cost_state_gap") {
		t.Fatalf("result = %#v", result)
	}
}

func TestCalculateCostLedgerAdjustsQuantityForMeridianCorporateAction(t *testing.T) {
	store := &fakePerformanceStore{
		inception: ledger.PerformanceInception{
			AccountID:     "acct-1",
			InceptionDate: "2026-07-20",
			Status:        "confirmed",
		},
		costStates: []ledger.PositionCostState{{
			AccountID:      "acct-1",
			TradeDate:      "2026-07-20",
			Symbol:         "588200",
			Exchange:       "SH",
			CostBucket:     "CORE",
			Status:         "calculated",
			CloseQuantity:  100,
			CloseTotalCost: 1000,
		}},
		positions: map[string][]trading.Position{
			"open":  {{AccountID: "acct-1", Symbol: "588200", Exchange: trading.ExchangeSH, Quantity: 300}},
			"close": {{AccountID: "acct-1", Symbol: "588200", Exchange: trading.ExchangeSH, Quantity: 300}},
		},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "588200.SH", "instrument_type": "etf",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "588200.SH", "pre_close": 0.4, "close": 0.41,
		}}}},
		adjustFactors: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id":   "588200.SH",
			"ex_date":       20260721,
			"ex_factor":     3.0,
			"ex_cum_factor": 3.0,
			"source":        "mysql_ti_db",
		}}}},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateCostLedger(context.Background(), "acct-1", "20260721", CostLedgerOptions{})
	if err != nil {
		t.Fatalf("CalculateCostLedger() error = %v", err)
	}
	if result.Status != "calculated" || result.Summary.CorporateActions != 1 || result.Summary.QuantityAdjustments != 1 {
		t.Fatalf("result = %#v", result)
	}
	item := result.Positions[0]
	if item.PreviousCloseQuantity != 100 || item.BrokerOpenQuantity != 300 || item.OpenQuantity != 300 || item.CloseQuantity != 300 {
		t.Fatalf("quantities = %#v", item)
	}
	if item.CorporateActionType != "quantity_adjustment" || item.CorporateActionFactor != 3 || item.CorporateActionQuantityDelta != 200 {
		t.Fatalf("corporate action = %#v", item)
	}
	assertClose(t, item.OpenTotalCost, 1000)
	assertClose(t, item.CloseTotalCost, 1000)
	assertClose(t, item.AverageCost, 3.333333)
	if !containsString(item.QualityFlags, "corporate_action_quantity_adjusted") {
		t.Fatalf("quality flags = %#v", item.QualityFlags)
	}
	if len(marketClient.queries) < 3 || marketClient.queries[2].Get("start_date") != "20260721" {
		t.Fatalf("Meridian queries = %#v", marketClient.queries)
	}
}

func TestCalculateCostLedgerTreatsUnchangedQuantityFactorAsPriceAdjustment(t *testing.T) {
	store := &fakePerformanceStore{
		inception: ledger.PerformanceInception{AccountID: "acct-1", InceptionDate: "2026-07-15", Status: "confirmed"},
		costStates: []ledger.PositionCostState{{
			AccountID: "acct-1", TradeDate: "2026-07-15", Symbol: "600000", Exchange: "SH",
			CostBucket: "CORE", Status: "calculated", CloseQuantity: 100, CloseTotalCost: 1000,
		}},
		positions: map[string][]trading.Position{
			"open":  {{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100}},
			"close": {{AccountID: "acct-1", Symbol: "600000", Exchange: trading.ExchangeSH, Quantity: 100}},
		},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "instrument_type": "stock",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "pre_close": 8.89, "close": 8.95,
		}}}},
		adjustFactors: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "600000.SH", "ex_date": "20260716", "ex_factor": 1.0472451375925815,
		}}}},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateCostLedger(context.Background(), "acct-1", "20260716", CostLedgerOptions{})
	if err != nil {
		t.Fatalf("CalculateCostLedger() error = %v", err)
	}
	item := result.Positions[0]
	if result.Status != "calculated" || item.CorporateActionType != "price_adjustment" || item.OpenQuantity != 100 {
		t.Fatalf("result/item = %#v / %#v", result, item)
	}
	assertClose(t, item.CloseTotalCost, 1000)
	if !containsString(item.QualityFlags, "corporate_action_price_adjustment") {
		t.Fatalf("quality flags = %#v", item.QualityFlags)
	}
}

func TestCalculateCostLedgerBlocksCorporateActionQuantityMismatch(t *testing.T) {
	store := &fakePerformanceStore{
		inception: ledger.PerformanceInception{AccountID: "acct-1", InceptionDate: "2026-07-20", Status: "confirmed"},
		costStates: []ledger.PositionCostState{{
			AccountID: "acct-1", TradeDate: "2026-07-20", Symbol: "588200", Exchange: "SH",
			CostBucket: "CORE", Status: "calculated", CloseQuantity: 100, CloseTotalCost: 1000,
		}},
		positions: map[string][]trading.Position{
			"open":  {{AccountID: "acct-1", Symbol: "588200", Exchange: trading.ExchangeSH, Quantity: 250}},
			"close": {{AccountID: "acct-1", Symbol: "588200", Exchange: trading.ExchangeSH, Quantity: 250}},
		},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "588200.SH", "instrument_type": "etf",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "588200.SH", "pre_close": 0.4, "close": 0.41,
		}}}},
		adjustFactors: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "588200.SH", "ex_date": 20260721, "ex_factor": 3.0,
		}}}},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateCostLedger(context.Background(), "acct-1", "20260721", CostLedgerOptions{})
	if err != nil {
		t.Fatalf("CalculateCostLedger() error = %v", err)
	}
	item := result.Positions[0]
	if result.Status != "blocked" || result.Summary.CorporateActionBreaks != 1 || item.CorporateActionType != "mismatch" {
		t.Fatalf("result/item = %#v / %#v", result, item)
	}
	if !containsString(item.QualityFlags, "corporate_action_mismatch") {
		t.Fatalf("quality flags = %#v", item.QualityFlags)
	}
}

func TestCalculateCostLedgerSeparatesExplicitETFT0CostFromCorePosition(t *testing.T) {
	location := timeutil.Location()
	buyTime := time.Date(2026, 8, 3, 10, 0, 0, 0, location)
	redeemTime := buyTime.Add(10 * time.Minute)
	store := &fakePerformanceStore{
		inception: ledger.PerformanceInception{
			AccountID:             "acct-1",
			InceptionDate:         "2026-08-03",
			Status:                "confirmed",
			OpeningPositionSource: "broker_open_snapshot",
		},
		positions: map[string][]trading.Position{
			"open":  {{AccountID: "acct-1", Symbol: "159915", Exchange: trading.ExchangeSZ, Quantity: 100, AvgCost: 4}},
			"close": {{AccountID: "acct-1", Symbol: "159915", Exchange: trading.ExchangeSZ, Quantity: 200}},
		},
		orders: []trading.Order{
			{
				AccountID: "acct-1", GatewayOrderID: "t0-buy", Symbol: "159915", Exchange: trading.ExchangeSZ,
				TradeSide: trading.TradeSideBuy, BusinessType: trading.BusinessTypeStock, OrderQty: 1000,
				T0OrderGroupID: "basket-1", AcceptedAt: buyTime,
			},
			{
				AccountID: "acct-1", GatewayOrderID: "core-buy", Symbol: "159915", Exchange: trading.ExchangeSZ,
				TradeSide: trading.TradeSideBuy, BusinessType: trading.BusinessTypeStock, OrderQty: 100,
				AcceptedAt: buyTime.Add(time.Minute),
			},
			{
				AccountID: "acct-1", GatewayOrderID: "t0-redeem", Symbol: "159915", Exchange: trading.ExchangeSZ,
				TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF, OrderQty: 1000,
				T0OrderGroupID: "basket-1", BasketID: "etfarb#159915", AcceptedAt: redeemTime,
			},
			{
				AccountID: "acct-1", GatewayOrderID: "component-sell", Symbol: "300750", Exchange: trading.ExchangeSZ,
				TradeSide: trading.TradeSideSell, BusinessType: trading.BusinessTypeStock, OrderQty: 100,
				BasketID: "etfarb#159915.SZSE#101001#s", AcceptedAt: redeemTime.Add(time.Second),
			},
		},
		fills: []trading.Fill{
			{
				FillID: "t0-buy-fill", AccountID: "acct-1", GatewayOrderID: "t0-buy", Symbol: "159915", Exchange: trading.ExchangeSZ,
				TradeSide: trading.TradeSideBuy, BusinessType: trading.BusinessTypeStock, Price: 4.8, Qty: 1000,
				T0OrderGroupID: "basket-1", MatchedAt: buyTime,
			},
			{
				FillID: "core-buy-fill", AccountID: "acct-1", GatewayOrderID: "core-buy", Symbol: "159915", Exchange: trading.ExchangeSZ,
				TradeSide: trading.TradeSideBuy, BusinessType: trading.BusinessTypeStock, Price: 4.7, Qty: 100, Fee: 1,
				MatchedAt: buyTime.Add(time.Minute),
			},
			{
				FillID: "t0-redeem-fill", AccountID: "acct-1", GatewayOrderID: "t0-redeem", Symbol: "159915", Exchange: trading.ExchangeSZ,
				TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF, Qty: 1000,
				T0OrderGroupID: "basket-1", MatchedAt: redeemTime,
			},
			{
				FillID: "component-sell-fill", AccountID: "acct-1", GatewayOrderID: "component-sell", Symbol: "300750", Exchange: trading.ExchangeSZ,
				TradeSide: trading.TradeSideSell, BusinessType: trading.BusinessTypeStock, Price: 400, Qty: 100,
				BasketID: "etfarb#159915.SZSE#101001#s", MatchedAt: redeemTime.Add(time.Second),
			},
		},
		transfers: []trading.ComponentTransfer{
			{
				FillID: "parent-transfer", AccountID: "acct-1", GatewayOrderID: "t0-redeem", Symbol: "159915", Exchange: trading.ExchangeSZ,
				TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF, ComponentSymbol: "159915",
				ComponentExchange: trading.ExchangeSZ, ComponentQty: 1000, BasketID: "etfarb#159915", MatchedAt: redeemTime,
			},
			{
				FillID: "component-transfer", AccountID: "acct-1", GatewayOrderID: "t0-redeem", Symbol: "300750", Exchange: trading.ExchangeSZ,
				TradeSide: trading.TradeSideRedemption, BusinessType: trading.BusinessTypeETF, ComponentSymbol: "300750",
				ComponentExchange: trading.ExchangeSZ, ComponentQty: 100, BasketID: "etfarb#159915", MatchedAt: redeemTime,
			},
		},
	}
	marketClient := &fakeContributionMarket{
		metadata: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "159915.SZ", "instrument_type": "etf",
		}}}},
		bars: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "159915.SZ", "pre_close": 4.6, "close": 4.9,
		}}}},
		cashComponents: market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": []any{map[string]any{
			"security_id": "159915.SZ", "unit_subscribe_redeem": 1000,
		}}}},
	}
	service, err := New(Options{Store: store, Market: marketClient})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateCostLedger(context.Background(), "acct-1", "20260803", CostLedgerOptions{})
	if err != nil {
		t.Fatalf("CalculateCostLedger() error = %v", err)
	}
	if result.Status != "calculated" || result.FormulaVersion != "performance_position_cost.v3.3" {
		t.Fatalf("result = %#v", result)
	}
	if len(result.Positions) != 2 || result.Summary.T0CostBuckets != 1 || result.Summary.T0BlockedBuckets != 0 {
		t.Fatalf("positions/summary = %#v / %#v", result.Positions, result.Summary)
	}
	var core, t0 ledger.PositionCostState
	for _, item := range result.Positions {
		if item.CostBucket == "CORE" {
			core = item
		} else if item.CostBucket == "ETF_T0:basket-1" {
			t0 = item
		}
	}
	if core.CloseQuantity != 200 || core.BuyQuantity != 100 || core.BrokerCloseQuantity != 200 || core.QuantityResidual != 0 {
		t.Fatalf("core = %#v", core)
	}
	assertClose(t, core.CloseTotalCost, 871)
	if t0.BuyQuantity != 1000 || t0.SellQuantity != 1000 || t0.CloseQuantity != 0 || t0.CloseTotalCost != 0 {
		t.Fatalf("t0 = %#v", t0)
	}
	assertClose(t, t0.BuyAmount, 4800)
	if t0.FeeSource != "included_in_etf_t0_friction" || !containsString(t0.QualityFlags, "etf_t0_cost_separated") {
		t.Fatalf("t0 quality = %#v", t0)
	}
	if result.Summary.T0BuyQuantity != 1000 || result.Summary.T0RedemptionQuantity != 1000 || result.Summary.T0BuyAmount != 4800 {
		t.Fatalf("t0 summary = %#v", result.Summary)
	}
	if !containsString(result.QualityFlags, "component_sales_excluded_from_position_cost") || containsString(result.QualityFlags, "sell_quantity_exceeds_cost_position") {
		t.Fatalf("component cost flags = %#v", result.QualityFlags)
	}
}

func TestBuildT0CostBucketsBlocksAmbiguousHistoricalGroup(t *testing.T) {
	group := t0RedemptionGroup{
		securityID:     "588200.SH",
		groupID:        "redeem-1",
		redemptionUnit: 1000,
		flags:          []string{"historical_t0_order_group_inferred", "ambiguous_t0_order_group"},
		buyFills: []trading.Fill{{
			FillID: "buy", AccountID: "acct-1", GatewayOrderID: "buy-1", Symbol: "588200", Exchange: trading.ExchangeSH,
			TradeSide: trading.TradeSideBuy, Price: 1.2, Qty: 1000,
		}},
		redemptions: []trading.Fill{{
			FillID: "redeem", AccountID: "acct-1", GatewayOrderID: "redeem-1", Symbol: "588200", Exchange: trading.ExchangeSH,
			TradeSide: trading.TradeSideRedemption, Qty: 1000,
		}},
	}
	result := buildT0CostBuckets("acct-1", "2026-08-03", []t0RedemptionGroup{group})
	if len(result.states) != 1 || result.states[0].item.Status != "blocked" {
		t.Fatalf("result = %#v", result)
	}
	if result.states[0].item.CostBucket != "ETF_T0:redeem-1" || !containsString(result.states[0].flags, "ambiguous_t0_order_group") {
		t.Fatalf("state = %#v", result.states[0])
	}
}

func TestReconcileEconomicNAVUsesNextOpenObservation(t *testing.T) {
	store := &fakePerformanceStore{
		navs: []ledger.PerformanceNAV{{
			PerformanceNAVPK: 42,
			AccountID:        "acct-1",
			TradeDate:        "2026-07-24",
			Version:          2,
			Status:           "provisional",
			FormulaVersion:   "performance_economic_nav.unit",
			CloseEconomicNAV: 1000000,
			QualityFlags:     []string{"strategy_attribution_pending"},
		}},
		observation: ledger.AssetPositionObservation{
			AccountID:           "acct-1",
			TradeDate:           "2026-07-27",
			SnapshotType:        "open",
			CashTotal:           880000,
			PositionMarketValue: 120020,
			PositionsCount:      3,
		},
		cashByClass: map[string][]ledger.CashLedgerEntry{
			"external_flow": {{
				EntryID:     "deposit-1",
				AccountID:   "acct-1",
				TradeDate:   "2026-07-27",
				Amount:      100,
				EffectiveAt: time.Date(2026, 7, 27, 9, 1, 0, 0, time.FixedZone("CST", 8*3600)),
				Status:      "confirmed",
			}},
			"income_expense": {{
				EntryID:     "interest-1",
				AccountID:   "acct-1",
				TradeDate:   "2026-07-27",
				Amount:      -80,
				EffectiveAt: time.Date(2026, 7, 27, 9, 1, 0, 0, time.FixedZone("CST", 8*3600)),
				Status:      "confirmed",
			}},
		},
	}
	service, err := New(Options{Store: store, Calendar: weekdayCalendar{}})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.ReconcileEconomicNAV(context.Background(), "acct-1", "20260724", EconomicNAVReconcileOptions{Persist: true})
	if err != nil {
		t.Fatalf("ReconcileEconomicNAV() error = %v", err)
	}

	if !result.Persisted {
		t.Fatal("Persisted = false, want true")
	}
	if result.ObservedTradeDate != "2026-07-27" {
		t.Fatalf("observed date = %q", result.ObservedTradeDate)
	}
	assertClose(t, result.Reconciliation.ObservedOpenAssets, 1000020)
	assertClose(t, result.Reconciliation.OvernightExternalNetFlow, 100)
	assertClose(t, result.Reconciliation.KnownOvernightIncomeExpense, -80)
	assertClose(t, result.Reconciliation.Residual, 0)
	if result.Status != "auto_completed" {
		t.Fatalf("status = %q", result.Status)
	}
	if len(store.reconciliationUpserts) != 1 || store.reconciliationUpserts[0].PerformanceNAVPK != 42 {
		t.Fatalf("reconciliation upserts = %#v", store.reconciliationUpserts)
	}
}

func TestReviewNAVReconciliationConfirmsAndFinalizesNAV(t *testing.T) {
	now := time.Date(2026, 7, 27, 9, 8, 0, 0, time.UTC)
	store := &fakePerformanceStore{
		navs: []ledger.PerformanceNAV{{
			PerformanceNAVPK:  42,
			AccountID:         "acct-1",
			TradeDate:         "2026-07-24",
			Version:           1,
			IsCurrent:         true,
			Status:            "provisional",
			FormulaVersion:    "performance_economic_nav.unit",
			OpenEconomicNAV:   1000000,
			CloseEconomicNAV:  1000100,
			ReturnDenominator: 1000000,
			CumulativeNAV:     1.0001,
			QualityFlags:      []string{"strategy_attribution_pending"},
			Source:            "unit",
		}},
		reconciliations: []ledger.NAVReconciliation{{
			ReconciliationID:    "nav-recon-acct-1-20260724-v1",
			PerformanceNAVPK:    42,
			AccountID:           "acct-1",
			TradeDate:           "2026-07-24",
			ObservedTradeDate:   "2026-07-27",
			Status:              "auto_completed",
			ObservedOpenAssets:  1000108,
			ProvisionalCloseNAV: 1000100,
			Residual:            8,
			AutoThreshold:       50,
			WarningThreshold:    500,
			Details:             map[string]any{"source": "unit"},
		}},
		now: now,
	}
	service, err := New(Options{Store: store, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.ReviewNAVReconciliation(context.Background(), "acct-1", "20260724", NAVReconciliationReviewOptions{
		Action:   "confirm",
		Operator: "tester",
		Note:     "residual ok",
	})
	if err != nil {
		t.Fatalf("ReviewNAVReconciliation() error = %v", err)
	}

	if !result.Persisted || result.Status != "confirmed" {
		t.Fatalf("result persisted/status = %v/%q", result.Persisted, result.Status)
	}
	if len(store.reconciliationUpserts) != 1 || store.reconciliationUpserts[0].ReviewedBy != "tester" || store.reconciliationUpserts[0].Status != "confirmed" {
		t.Fatalf("reconciliation upserts = %#v", store.reconciliationUpserts)
	}
	if len(store.navStatusUpdates) != 1 || store.navStatusUpdates[0].Status != "finalized" {
		t.Fatalf("nav updates = %#v", store.navStatusUpdates)
	}
	if store.navStatusUpdates[0].FinalizedAt.IsZero() {
		t.Fatalf("finalized_at not set: %#v", store.navStatusUpdates[0])
	}
	if !containsString(store.navStatusUpdates[0].QualityFlags, "nav_reconciliation_confirmed") {
		t.Fatalf("quality flags = %#v", store.navStatusUpdates[0].QualityFlags)
	}
}

func TestReviewNAVReconciliationBlocksNAV(t *testing.T) {
	now := time.Date(2026, 7, 27, 9, 8, 0, 0, time.UTC)
	store := &fakePerformanceStore{
		navs: []ledger.PerformanceNAV{{
			PerformanceNAVPK:  42,
			AccountID:         "acct-1",
			TradeDate:         "2026-07-24",
			Version:           1,
			IsCurrent:         true,
			Status:            "provisional",
			FormulaVersion:    "performance_economic_nav.unit",
			OpenEconomicNAV:   1000000,
			CloseEconomicNAV:  1000100,
			ReturnDenominator: 1000000,
			CumulativeNAV:     1.0001,
			Source:            "unit",
		}},
		reconciliations: []ledger.NAVReconciliation{{
			ReconciliationID:    "nav-recon-acct-1-20260724-v1",
			PerformanceNAVPK:    42,
			AccountID:           "acct-1",
			TradeDate:           "2026-07-24",
			ObservedTradeDate:   "2026-07-27",
			Status:              "review_required",
			ProvisionalCloseNAV: 1000100,
			Residual:            800,
			WarningThreshold:    500,
		}},
		now: now,
	}
	service, err := New(Options{Store: store, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.ReviewNAVReconciliation(context.Background(), "acct-1", "20260724", NAVReconciliationReviewOptions{
		Action:   "block",
		Operator: "risk",
		Note:     "large residual",
	})
	if err != nil {
		t.Fatalf("ReviewNAVReconciliation() error = %v", err)
	}

	if result.Status != "blocked" {
		t.Fatalf("status = %q, want blocked", result.Status)
	}
	if len(store.navStatusUpdates) != 1 || store.navStatusUpdates[0].Status != "blocked" {
		t.Fatalf("nav updates = %#v", store.navStatusUpdates)
	}
	if !containsString(store.navStatusUpdates[0].QualityFlags, "nav_finalization_blocked") {
		t.Fatalf("quality flags = %#v", store.navStatusUpdates[0].QualityFlags)
	}
}

func TestCalculateTradeQualitySummarizesExecutionAndAnomalies(t *testing.T) {
	location := timeutil.Location()
	updatedAt := time.Date(2026, 7, 24, 14, 30, 0, 0, location)
	store := &fakePerformanceStore{
		orders: []trading.Order{
			{
				AccountID:      "acct-1",
				GatewayOrderID: "filled-ok",
				TradeDate:      "2026-07-24",
				Symbol:         "600000",
				Exchange:       trading.ExchangeSH,
				OrderQty:       100,
				CumFilledQty:   100,
				Status:         trading.OrderStatusFilled,
				GatewayStatus:  trading.GatewayStatusFilled,
				IsTerminal:     true,
				CreatedAt:      updatedAt.Add(-time.Minute),
				TerminalAt:     updatedAt,
				LastUpdatedAt:  updatedAt,
			},
			{
				AccountID:      "acct-1",
				GatewayOrderID: "partial-cancel",
				TradeDate:      "2026-07-24",
				Symbol:         "000001",
				Exchange:       trading.ExchangeSZ,
				OrderQty:       100,
				CumFilledQty:   40,
				Status:         trading.OrderStatusCancelled,
				GatewayStatus:  trading.GatewayStatusCancelled,
				IsTerminal:     true,
				CreatedAt:      updatedAt.Add(-time.Minute),
				TerminalAt:     updatedAt.Add(time.Minute),
				LastUpdatedAt:  updatedAt.Add(time.Minute),
			},
			{
				AccountID:      "acct-1",
				GatewayOrderID: "rejected",
				TradeDate:      "2026-07-24",
				Symbol:         "300750",
				Exchange:       trading.ExchangeSZ,
				OrderQty:       100,
				Status:         trading.OrderStatusRejected,
				GatewayStatus:  trading.GatewayStatusRejected,
				IsTerminal:     true,
				RejectMessage:  "price outside limit",
				CreatedAt:      updatedAt.Add(-time.Minute),
				TerminalAt:     updatedAt.Add(2 * time.Minute),
				LastUpdatedAt:  updatedAt.Add(2 * time.Minute),
			},
			{
				AccountID:      "acct-1",
				GatewayOrderID: "working",
				TradeDate:      "2026-07-24",
				Symbol:         "510300",
				Exchange:       trading.ExchangeSH,
				OrderQty:       100,
				Status:         trading.OrderStatusWorking,
				GatewayStatus:  trading.GatewayStatusWorking,
				LastUpdatedAt:  updatedAt.Add(3 * time.Minute),
			},
			{
				AccountID:         "acct-1",
				GatewayOrderID:    "fill-mismatch",
				TradeDate:         "2026-07-24",
				Symbol:            "159915",
				Exchange:          trading.ExchangeSZ,
				OrderQty:          100,
				CumFilledQty:      100,
				Status:            trading.OrderStatusFilled,
				GatewayStatus:     trading.GatewayStatusFilled,
				IsTerminal:        true,
				AdapterStatusCode: -8,
				AdapterStatusName: "dealt",
				CreatedAt:         updatedAt.Add(-time.Minute),
				TerminalAt:        updatedAt.Add(4 * time.Minute),
				LastUpdatedAt:     updatedAt.Add(4 * time.Minute),
			},
		},
		fills: []trading.Fill{
			{FillID: "filled-ok-1", AccountID: "acct-1", GatewayOrderID: "filled-ok", TradeDate: "2026-07-24", Symbol: "600000", Exchange: trading.ExchangeSH, Price: 10, Qty: 100, Fee: 1},
			{FillID: "relay-summary:filled-ok", AccountID: "acct-1", GatewayOrderID: "filled-ok", TradeDate: "2026-07-24", Symbol: "600000", Exchange: trading.ExchangeSH, Price: 10, Qty: 100},
			{FillID: "partial-cancel-1", AccountID: "acct-1", GatewayOrderID: "partial-cancel", TradeDate: "2026-07-24", Symbol: "000001", Exchange: trading.ExchangeSZ, Price: 12, Qty: 40, Fee: 0.5},
			{FillID: "fill-mismatch-1", AccountID: "acct-1", GatewayOrderID: "fill-mismatch", TradeDate: "2026-07-24", Symbol: "159900", Exchange: trading.ExchangeSZ, Price: 4.8, Qty: 80, Fee: 0.8},
			{FillID: "orphan-1", AccountID: "acct-1", GatewayOrderID: "missing-order", TradeDate: "2026-07-24", Symbol: "601318", Exchange: trading.ExchangeSH, Price: 60, Qty: 30, Fee: 0.6},
		},
		orderFees: []ledger.OrderFeeRecord{
			{
				AccountID:           "acct-1",
				FeeRecordID:         "fee-filled-ok",
				TradeDate:           "2026-07-24",
				GatewayOrderID:      "filled-ok",
				TotalFee:            6.25,
				FeeComplete:         true,
				AssociationComplete: true,
				FeeSource:           "broker_order_fund_detail",
				FeeAsOf:             updatedAt,
			},
		},
	}
	service, err := New(Options{Store: store, Now: func() time.Time { return updatedAt }})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateTradeQuality(context.Background(), "acct-1", "20260724", "2026-07-24")
	if err != nil {
		t.Fatalf("CalculateTradeQuality() error = %v", err)
	}
	if result.DateFrom != "2026-07-24" || result.DateTo != "2026-07-24" {
		t.Fatalf("range = %s..%s", result.DateFrom, result.DateTo)
	}
	summary := result.Summary
	if summary.Orders != 5 || summary.OrdersWithFills != 3 || summary.FullyFilledOrders != 2 || summary.PartiallyFilledOrders != 1 {
		t.Fatalf("execution summary = %#v", summary)
	}
	if summary.CancelledOrders != 1 || summary.RejectedOrders != 1 || summary.NonTerminalOrders != 1 {
		t.Fatalf("status summary = %#v", summary)
	}
	if summary.RejectedOrdersWithReason != 1 || summary.RejectedOrdersMissingReason != 0 {
		t.Fatalf("rejection evidence summary = %#v", summary)
	}
	if summary.AbnormalOrders != 2 || summary.OrphanFillGroups != 1 || summary.AnomalyItems != 3 {
		t.Fatalf("anomaly summary = %#v, anomalies=%#v", summary, result.Anomalies)
	}
	if summary.Fills != 4 || summary.FillQuantity != 250 {
		t.Fatalf("fill summary = %#v", summary)
	}
	if summary.ExecutedOrderRate != 0.6 || summary.FullFillRate != 0.4 || summary.QuantityFillRate != 0.44 {
		t.Fatalf("rates = %#v", summary)
	}
	if summary.Turnover != 3664 || summary.Fee != 8.15 {
		t.Fatalf("turnover/fee = %#v", summary)
	}
	if len(store.orderQueries) != 1 || store.orderQueries[0].DateFrom != "2026-07-24" || store.orderQueries[0].DateTo != "2026-07-24" {
		t.Fatalf("order queries = %#v", store.orderQueries)
	}
	if !tradeQualityHasAnomalyFlag(result.Anomalies, "fill-mismatch", "order_fill_quantity_mismatch") {
		t.Fatalf("missing fill mismatch anomaly: %#v", result.Anomalies)
	}
	if !tradeQualityHasAnomalyFlag(result.Anomalies, "fill-mismatch", "fill_order_security_mismatch") {
		t.Fatalf("missing fill security mismatch anomaly: %#v", result.Anomalies)
	}
	if !tradeQualityHasAnomalyFlag(result.Anomalies, "missing-order", "orphan_fill") {
		t.Fatalf("missing orphan fill anomaly: %#v", result.Anomalies)
	}
	if tradeQualityHasAnomalyFlag(result.Anomalies, "partial-cancel", "broker_error_message") {
		t.Fatalf("normal broker cancelled status treated as error: %#v", result.Anomalies)
	}
	if tradeQualityHasAnomalyFlag(result.Anomalies, "rejected", "rejected_order_missing_reason") {
		t.Fatalf("evidenced broker rejection treated as data anomaly: %#v", result.Anomalies)
	}
}

func TestTradeQualityRejectedOrderRequiresReasonEvidence(t *testing.T) {
	terminalAt := time.Date(2026, 7, 24, 10, 0, 0, 0, timeutil.Location())
	order := trading.Order{
		GatewayOrderID: "rejected-without-reason",
		TradeDate:      "2026-07-24",
		Symbol:         "600000",
		Exchange:       trading.ExchangeSH,
		OrderQty:       100,
		Status:         trading.OrderStatusRejected,
		GatewayStatus:  trading.GatewayStatusRejected,
		IsTerminal:     true,
		CreatedAt:      terminalAt,
		TerminalAt:     terminalAt,
	}

	order.AdapterStatusCode = -10
	order.AdapterStatusName = "fail"
	order.AdapterContext = map[string]any{
		"relay_idempotency_cleanup": map[string]any{
			"reason": "query_key_is_not_order_idempotency",
		},
	}
	anomaly := tradeQualityOrderAnomaly(order, order.TradeDate, qualityFillGroup{}, false)
	if !containsString(anomaly.Flags, "rejected_order_missing_reason") {
		t.Fatalf("Relay audit reason treated as broker evidence: %#v", anomaly.Flags)
	}

	order.AdapterContext = map[string]any{
		"broker": map[string]any{"error_text": "VIP:找不到持仓"},
	}
	anomaly = tradeQualityOrderAnomaly(order, order.TradeDate, qualityFillGroup{}, false)
	if len(anomaly.Flags) != 0 || anomaly.BrokerMessage != "VIP:找不到持仓" {
		t.Fatalf("nested broker reason not recognized: %#v", anomaly)
	}

	order.RejectCode = trading.ErrorCode("BROKER_REJECTED")
	order.RejectMessage = "VIP:找不到持仓"
	order.InvalidQty = order.OrderQty
	order.AdapterContext = nil
	anomaly = tradeQualityOrderAnomaly(order, order.TradeDate, qualityFillGroup{}, false)
	if len(anomaly.Flags) != 0 {
		t.Fatalf("evidenced rejection treated as data anomaly: %#v", anomaly.Flags)
	}
}

func TestCalculateTradeQualityTreatsQueuedDayOrderAsExpiredAfterClose(t *testing.T) {
	location := timeutil.Location()
	store := &fakePerformanceStore{orders: []trading.Order{{
		AccountID:         "acct-1",
		GatewayOrderID:    "queued-expiry",
		TradeDate:         "2026-08-07",
		Symbol:            "159915",
		Exchange:          trading.ExchangeSZ,
		TradeSide:         trading.TradeSideBuy,
		BusinessType:      trading.BusinessTypeStock,
		OrderQty:          1000000,
		LeavesQty:         1000000,
		Status:            trading.OrderStatusWorking,
		GatewayStatus:     trading.GatewayStatusWorking,
		AdapterStatusName: "queued",
	}}}
	service, err := New(Options{Store: store, Now: func() time.Time {
		return time.Date(2026, 8, 7, 15, 5, 0, 0, location)
	}})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateTradeQuality(context.Background(), "acct-1", "20260807", "20260807")
	if err != nil {
		t.Fatalf("CalculateTradeQuality() error = %v", err)
	}
	if result.Summary.DayEndExpiredOrders != 1 || result.Summary.CancelledOrders != 1 || result.Summary.NonTerminalOrders != 0 {
		t.Fatalf("status summary = %#v", result.Summary)
	}
	if result.Summary.AbnormalOrders != 0 || len(result.Anomalies) != 0 {
		t.Fatalf("queued day-end expiry treated as anomaly: %#v", result.Anomalies)
	}
}

func TestCalculateTradeQualityUsesOrderExecutionForETFTransfer(t *testing.T) {
	terminalAt := time.Date(2026, 8, 4, 10, 19, 50, 0, timeutil.Location())
	store := &fakePerformanceStore{
		orders: []trading.Order{{
			AccountID:      "acct-1",
			GatewayOrderID: "etf-redemption",
			TradeDate:      "2026-08-04",
			Symbol:         "588200",
			Exchange:       trading.ExchangeSH,
			TradeSide:      trading.TradeSideRedemption,
			BusinessType:   trading.BusinessTypeETF,
			OrderQty:       4_500_000,
			CumFilledQty:   4_500_000,
			Status:         trading.OrderStatusFilled,
			GatewayStatus:  trading.GatewayStatusFilled,
			IsTerminal:     true,
			CreatedAt:      terminalAt,
			TerminalAt:     terminalAt,
			LastUpdatedAt:  terminalAt,
		}},
		fills: []trading.Fill{
			{
				FillID:         "legacy-redemption-cash-difference",
				AccountID:      "acct-1",
				GatewayOrderID: "etf-redemption",
				TradeDate:      "2026-08-04",
				Symbol:         "159900",
				Exchange:       trading.ExchangeSZ,
				TradeSide:      trading.TradeSideRedemption,
				BusinessType:   trading.BusinessTypeETF,
				Price:          350_114.10,
				Qty:            1,
			},
			{
				FillID:         "relay-summary:etf-redemption",
				AccountID:      "acct-1",
				GatewayOrderID: "etf-redemption",
				TradeDate:      "2026-08-04",
				Symbol:         "588200",
				Exchange:       trading.ExchangeSH,
				TradeSide:      trading.TradeSideRedemption,
				BusinessType:   trading.BusinessTypeStock,
				Price:          1,
				Qty:            4_500_000,
			},
		},
	}
	service, err := New(Options{Store: store, Now: func() time.Time { return terminalAt }})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	result, err := service.CalculateTradeQuality(context.Background(), "acct-1", "20260804", "20260804")
	if err != nil {
		t.Fatalf("CalculateTradeQuality() error = %v", err)
	}
	if result.Summary.OrdersWithFills != 1 || result.Summary.FullyFilledOrders != 1 ||
		result.Summary.ExecutedQuantity != 4_500_000 || result.Summary.QuantityFillRate != 1 {
		t.Fatalf("ETF transfer execution summary = %#v", result.Summary)
	}
	if result.Summary.Fills != 0 || result.Summary.AnomalyItems != 0 || len(result.Anomalies) != 0 {
		t.Fatalf("ETF transfer order treated as ordinary fill anomaly: %#v", result)
	}
}

func TestCalculateTradeQualityRejectsReversedRange(t *testing.T) {
	service, err := New(Options{Store: &fakePerformanceStore{}})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	_, err = service.CalculateTradeQuality(context.Background(), "acct-1", "20260725", "20260724")
	if err == nil || !errors.Is(err, ledger.ErrInvalidLedgerInput) {
		t.Fatalf("CalculateTradeQuality() error = %v, want invalid ledger input", err)
	}
}

func TestTradeQualityDoesNotMatchReusedOrderIDAcrossDates(t *testing.T) {
	oldKey := tradeQualityKey("2026-07-23", "reused-order")
	groups := map[string]qualityFillGroup{
		oldKey: {quantity: 500},
	}
	keysByOrder := map[string][]string{
		"reused-order": {oldKey},
	}

	group, matchedKey := matchTradeQualityFillGroup(
		groups,
		keysByOrder,
		tradeQualityKey("2026-07-24", "reused-order"),
		"reused-order",
	)
	if matchedKey != "" || group.quantity != 0 {
		t.Fatalf("cross-date fill matched key=%q group=%#v", matchedKey, group)
	}
}

func TestTradeQualityOrderFeeDoesNotMatchReusedOrderIDAcrossDates(t *testing.T) {
	fees, keysByOrder := buildTradeQualityOrderFees([]ledger.OrderFeeRecord{
		{
			GatewayOrderID:      "reused-order",
			TradeDate:           "2026-07-23",
			TotalFee:            1.25,
			FeeComplete:         true,
			AssociationComplete: true,
			FeeSource:           "broker_order_fund_detail",
			FeeAsOf:             time.Date(2026, 7, 23, 15, 0, 0, 0, timeutil.Location()),
		},
		{
			GatewayOrderID:      "reused-order",
			TradeDate:           "2026-07-24",
			TotalFee:            2.5,
			FeeComplete:         true,
			AssociationComplete: true,
			FeeSource:           "broker_order_fund_detail",
			FeeAsOf:             time.Date(2026, 7, 24, 15, 0, 0, 0, timeutil.Location()),
		},
	})

	fee, ok := matchTradeQualityOrderFee(fees, keysByOrder, tradeQualityKey("2026-07-24", "reused-order"))
	if !ok || fee.TotalFee != 2.5 {
		t.Fatalf("exact fee = %#v/%t, want 2026-07-24 fee", fee, ok)
	}
	if _, ok := matchTradeQualityOrderFee(fees, keysByOrder, tradeQualityKey("", "reused-order")); ok {
		t.Fatal("undated fill group matched an ambiguous cross-date order fee")
	}
}

func TestTradeQualityTerminalTimeAllowsSmallClockSkew(t *testing.T) {
	createdAt := time.Date(2026, 7, 24, 10, 0, 0, 0, timeutil.Location())
	order := trading.Order{
		GatewayOrderID: "clock-skew",
		TradeDate:      "2026-07-24",
		OrderQty:       100,
		Status:         trading.OrderStatusCancelled,
		GatewayStatus:  trading.GatewayStatusCancelled,
		IsTerminal:     true,
		CreatedAt:      createdAt,
		TerminalAt:     createdAt.Add(-3 * time.Second),
	}
	anomaly := tradeQualityOrderAnomaly(order, order.TradeDate, qualityFillGroup{}, false)
	if containsString(anomaly.Flags, "terminal_before_created") {
		t.Fatalf("small clock skew flagged: %#v", anomaly.Flags)
	}

	order.TerminalAt = createdAt.Add(-6 * time.Second)
	anomaly = tradeQualityOrderAnomaly(order, order.TradeDate, qualityFillGroup{}, false)
	if !containsString(anomaly.Flags, "terminal_before_created") {
		t.Fatalf("large clock skew not flagged: %#v", anomaly.Flags)
	}
}

func tradeQualityHasAnomalyFlag(items []TradeQualityAnomaly, gatewayOrderID, flag string) bool {
	for _, item := range items {
		if item.GatewayOrderID == gatewayOrderID && containsString(item.Flags, flag) {
			return true
		}
	}
	return false
}

type fakePerformanceStore struct {
	orders                []trading.Order
	orderQueries          []trading.OrderQuery
	fills                 []trading.Fill
	transfers             []trading.ComponentTransfer
	positions             map[string][]trading.Position
	positionsByDate       map[string][]trading.Position
	feeRules              []ledger.FeeRule
	orderFees             []ledger.OrderFeeRecord
	etfSettlements        []ledger.ETFSettlementFinalization
	fillQueries           []trading.FillQuery
	daily                 ledger.DailyPerformance
	dailyErr              error
	observation           ledger.AssetPositionObservation
	observations          map[string]ledger.AssetPositionObservation
	observationErr        error
	repoRule              ledger.FeeRule
	repoRuleErr           error
	cashByClass           map[string][]ledger.CashLedgerEntry
	cashQueries           []ledger.CashLedgerQuery
	baselines             []ledger.NavBaseline
	repoAccruals          []ledger.ReverseRepoAccrual
	navs                  []ledger.PerformanceNAV
	reconciliations       []ledger.NAVReconciliation
	upserts               []ledger.ReverseRepoAccrual
	navUpserts            []ledger.PerformanceNAV
	navStatusUpdates      []ledger.PerformanceNAV
	reconciliationUpserts []ledger.NAVReconciliation
	inception             ledger.PerformanceInception
	inceptionErr          error
	costStates            []ledger.PositionCostState
	costUpserts           []ledger.PositionCostState
	now                   time.Time
}

type blockingPerformanceStore struct {
	*fakePerformanceStore
	started chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (store *blockingPerformanceStore) ListOrders(ctx context.Context, query trading.OrderQuery) ([]trading.Order, error) {
	if store.calls.Add(1) == 1 {
		close(store.started)
		select {
		case <-store.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return store.fakePerformanceStore.ListOrders(ctx, query)
}

type fakeContributionMarket struct {
	metadata       market.MeridianResponse
	adjustFactors  market.MeridianResponse
	bars           market.MeridianResponse
	snapshots      market.MeridianResponse
	cashComponents market.MeridianResponse
	queries        []url.Values
}

func (client *fakeContributionMarket) MetadataAdjustFactors(_ context.Context, values url.Values) (market.MeridianResponse, error) {
	client.queries = append(client.queries, values)
	return client.adjustFactors, nil
}

func (client *fakeContributionMarket) MetadataInstruments(_ context.Context, values url.Values) (market.MeridianResponse, error) {
	client.queries = append(client.queries, values)
	return client.metadata, nil
}

func (client *fakeContributionMarket) MarketBars(_ context.Context, values url.Values) (market.MeridianResponse, error) {
	client.queries = append(client.queries, values)
	return client.bars, nil
}

func (client *fakeContributionMarket) MarketSnapshots(_ context.Context, values url.Values) (market.MeridianResponse, error) {
	client.queries = append(client.queries, values)
	return client.snapshots, nil
}

func (client *fakeContributionMarket) MarketETFCashComponents(_ context.Context, values url.Values) (market.MeridianResponse, error) {
	client.queries = append(client.queries, values)
	return client.cashComponents, nil
}

func (store *fakePerformanceStore) ListOrders(_ context.Context, query trading.OrderQuery) ([]trading.Order, error) {
	store.orderQueries = append(store.orderQueries, query)
	return store.orders, nil
}

func (store *fakePerformanceStore) ListFills(_ context.Context, query trading.FillQuery) ([]trading.Fill, error) {
	store.fillQueries = append(store.fillQueries, query)
	return store.fills, nil
}

func (store *fakePerformanceStore) ListComponentTransfers(_ context.Context, _ trading.ComponentTransferQuery) ([]trading.ComponentTransfer, error) {
	return store.transfers, nil
}

func (store *fakePerformanceStore) ListOrderFeeRecords(_ context.Context, _ ledger.OrderFeeRecordQuery) ([]ledger.OrderFeeRecord, error) {
	return store.orderFees, nil
}

func (store *fakePerformanceStore) ListETFSettlementFinalizations(_ context.Context, _, _ string) ([]ledger.ETFSettlementFinalization, error) {
	return store.etfSettlements, nil
}

func (store *fakePerformanceStore) ListPositionSnapshots(_ context.Context, query trading.PositionQuery) ([]trading.Position, error) {
	if store.positionsByDate != nil {
		return store.positionsByDate[query.TradeDate+"|"+query.SnapshotType], nil
	}
	if store.positions == nil {
		return nil, nil
	}
	return store.positions[query.SnapshotType], nil
}

func (store *fakePerformanceStore) GetDailyPerformance(_ context.Context, _, _ string) (ledger.DailyPerformance, error) {
	if store.dailyErr != nil {
		return ledger.DailyPerformance{}, store.dailyErr
	}
	return store.daily, nil
}

func (store *fakePerformanceStore) GetAssetPositionObservation(_ context.Context, _, _, snapshotType string) (ledger.AssetPositionObservation, error) {
	if store.observationErr != nil {
		return ledger.AssetPositionObservation{}, store.observationErr
	}
	if store.observations != nil {
		observation, ok := store.observations[snapshotType]
		if !ok {
			return ledger.AssetPositionObservation{}, ledger.ErrAssetNotFound
		}
		return observation, nil
	}
	return store.observation, nil
}

func (store *fakePerformanceStore) CreateFeeRule(_ context.Context, rule ledger.FeeRule) (ledger.FeeRule, error) {
	return rule, nil
}

func (store *fakePerformanceStore) ListFeeRules(_ context.Context, _ ledger.FeeRuleQuery) ([]ledger.FeeRule, error) {
	return store.feeRules, nil
}

func (store *fakePerformanceStore) EffectiveRepoFeeRule(_ context.Context, _, _ string) (ledger.FeeRule, error) {
	if store.repoRuleErr != nil {
		return ledger.FeeRule{}, store.repoRuleErr
	}
	return store.repoRule, nil
}

func (store *fakePerformanceStore) CreateCashLedgerEntry(_ context.Context, entry ledger.CashLedgerEntry) (ledger.CashLedgerEntry, error) {
	return entry, nil
}

func (store *fakePerformanceStore) ListCashLedgerEntries(_ context.Context, query ledger.CashLedgerQuery) ([]ledger.CashLedgerEntry, error) {
	store.cashQueries = append(store.cashQueries, query)
	if store.cashByClass == nil {
		return nil, nil
	}
	return store.cashByClass[query.FlowClass], nil
}

func (store *fakePerformanceStore) ConfirmCashLedgerEntry(_ context.Context, _, _, _ string, _ time.Time) (ledger.CashLedgerEntry, error) {
	return ledger.CashLedgerEntry{}, nil
}

func (store *fakePerformanceStore) VoidCashLedgerEntry(_ context.Context, _, _, _ string, _ time.Time) (ledger.CashLedgerEntry, error) {
	return ledger.CashLedgerEntry{}, nil
}

func (store *fakePerformanceStore) CreateNavBaseline(_ context.Context, baseline ledger.NavBaseline) (ledger.NavBaseline, error) {
	return baseline, nil
}

func (store *fakePerformanceStore) ListNavBaselines(_ context.Context, _ string) ([]ledger.NavBaseline, error) {
	return store.baselines, nil
}

func (store *fakePerformanceStore) UpsertReverseRepoAccrual(_ context.Context, accrual ledger.ReverseRepoAccrual) error {
	store.upserts = append(store.upserts, accrual)
	return nil
}

func (store *fakePerformanceStore) ListReverseRepoAccruals(_ context.Context, _, _ string) ([]ledger.ReverseRepoAccrual, error) {
	return store.repoAccruals, nil
}

func (store *fakePerformanceStore) ListPerformanceNAVs(_ context.Context, _, _, _ string) ([]ledger.PerformanceNAV, error) {
	return store.navs, nil
}

func (store *fakePerformanceStore) ListNAVReconciliations(_ context.Context, _, _, _ string) ([]ledger.NAVReconciliation, error) {
	return store.reconciliations, nil
}

func (store *fakePerformanceStore) UpsertPerformanceNAV(_ context.Context, nav ledger.PerformanceNAV) (ledger.PerformanceNAV, error) {
	if nav.PerformanceNAVPK == 0 {
		nav.PerformanceNAVPK = int64(len(store.navUpserts) + 1)
	}
	if nav.Version == 0 {
		nav.Version = len(store.navUpserts) + 1
	}
	store.navUpserts = append(store.navUpserts, nav)
	return nav, nil
}

func (store *fakePerformanceStore) UpdatePerformanceNAVStatus(_ context.Context, nav ledger.PerformanceNAV) (ledger.PerformanceNAV, error) {
	store.navStatusUpdates = append(store.navStatusUpdates, nav)
	return nav, nil
}

func (store *fakePerformanceStore) UpsertNAVReconciliation(_ context.Context, item ledger.NAVReconciliation) (ledger.NAVReconciliation, error) {
	store.reconciliationUpserts = append(store.reconciliationUpserts, item)
	return item, nil
}

func (store *fakePerformanceStore) GetPerformanceInception(_ context.Context, _ string) (ledger.PerformanceInception, error) {
	if store.inceptionErr != nil {
		return ledger.PerformanceInception{}, store.inceptionErr
	}
	if store.inception.AccountID == "" {
		return ledger.PerformanceInception{}, sql.ErrNoRows
	}
	return store.inception, nil
}

func (store *fakePerformanceStore) UpsertPerformanceInception(_ context.Context, item ledger.PerformanceInception) (ledger.PerformanceInception, error) {
	store.inception = item
	return item, nil
}

func (store *fakePerformanceStore) ListPositionCostStates(_ context.Context, _ ledger.PositionCostStateQuery) ([]ledger.PositionCostState, error) {
	return store.costStates, nil
}

func (store *fakePerformanceStore) UpsertPositionCostState(_ context.Context, item ledger.PositionCostState) (ledger.PositionCostState, error) {
	store.costUpserts = append(store.costUpserts, item)
	return item, nil
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func TestTrustedBrokerPositionCostPrefersCompleteTotalCost(t *testing.T) {
	position := trading.Position{
		Quantity:     100,
		AvgCost:      9.54,
		TotalCost:    960,
		CostComplete: true,
	}
	assertClose(t, trustedBrokerPositionCost(position), 960)

	position.CostComplete = false
	assertClose(t, trustedBrokerPositionCost(position), 954)

	position.AvgCostSource = "unavailable"
	assertClose(t, trustedBrokerPositionCost(position), 0)
}

type weekdayCalendar struct{}

func (weekdayCalendar) TradingDayStatus(_ context.Context, date string) (market.TradingDayStatus, error) {
	parsed, err := time.Parse("20060102", date)
	if err != nil {
		return market.TradingDayStatus{}, err
	}
	weekday := parsed.Weekday()
	isTrading := weekday != time.Saturday && weekday != time.Sunday
	previousOrCurrent := parsed
	for previousOrCurrent.Weekday() == time.Saturday || previousOrCurrent.Weekday() == time.Sunday {
		previousOrCurrent = previousOrCurrent.AddDate(0, 0, -1)
	}
	return market.TradingDayStatus{
		Date:                         parsed.Format("20060102"),
		IsTradingDay:                 isTrading,
		IsTradingDayKnown:            true,
		PreviousOrCurrentTradingDate: previousOrCurrent.Format("20060102"),
	}, nil
}

func assertClose(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.000001 {
		t.Fatalf("got %.6f, want %.6f", got, want)
	}
}
