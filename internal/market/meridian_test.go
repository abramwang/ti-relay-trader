package market

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"ti-relay-trader/internal/config"
)

func TestVerifiedTradingDayStatusRequiresDatedEvidence(t *testing.T) {
	const requested = "2026-10-12"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		valid  bool
	}{
		{"trade day", 200, `{"data":{"date":20261012,"is_trading_day":true,"previous_or_current_trading_date":"2026-10-12"}}`, true},
		{"holiday", 200, `{"data":{"date":"2026-10-12","is_trading_day":false,"previous_or_current_trading_date":20261009}}`, true},
		{"http failure", 503, `{"data":{"date":20261012,"is_trading_day":true,"previous_or_current_trading_date":20261012}}`, false},
		{"application failure", 200, `{"ok":false,"data":{"date":20261012,"is_trading_day":true,"previous_or_current_trading_date":20261012}}`, false},
		{"missing date", 200, `{"data":{"is_trading_day":true,"previous_or_current_trading_date":20261012}}`, false},
		{"wrong day", 200, `{"data":{"date":20261009,"is_trading_day":true,"previous_or_current_trading_date":20261009}}`, false},
		{"missing flag", 200, `{"data":{"date":20261012,"previous_or_current_trading_date":20261012}}`, false},
		{"invalid flag", 200, `{"data":{"date":20261012,"is_trading_day":2,"previous_or_current_trading_date":20261012}}`, false},
		{"invalid date", 200, `{"data":{"date":20261012.1,"is_trading_day":true,"previous_or_current_trading_date":20261012}}`, false},
		{"missing prior", 200, `{"data":{"date":20261012,"is_trading_day":false}}`, false},
		{"future", 200, `{"data":{"date":20261012,"is_trading_day":false,"previous_or_current_trading_date":20261013}}`, false},
		{"contradictory", 200, `{"data":{"date":20261012,"is_trading_day":true,"previous_or_current_trading_date":20261009}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tradingDayPath || r.URL.Query().Get("date") != "20261012" {
					t.Errorf("invalid request %v", r.URL)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			client, err := NewMeridianClient(config.MarketConfig{BaseURL: server.URL, TimeoutSeconds: 2})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = client.VerifiedTradingDayStatus(t.Context(), requested); (err == nil) != tc.valid {
				t.Fatal("calendar evidence", err)
			}
			if tc.name == "missing date" {
				legacy, err := client.TradingDayStatus(t.Context(), requested)
				if err != nil || legacy.Date != "20261012" {
					t.Fatal("legacy date fallback changed", legacy, err)
				}
			}
		})
	}
}

func TestMarketSnapshotsUsesPreviousTradingDayForNonTradingDay(t *testing.T) {
	var snapshotQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tradingDayPath:
			if r.URL.Query().Get("date") != "20260614" {
				t.Fatalf("trading-day date = %q", r.URL.Query().Get("date"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"date":                             20260614,
					"is_trading_day":                   false,
					"previous_or_current_trading_date": 20260612,
				},
				"meta": map[string]any{"schema_version": "metadata_trading_day_status.v1"},
			})
		case snapshotsPath:
			snapshotQuery = r.URL.Query()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"security_id":  "600000.SH",
					"trade_date":   20260612,
					"market_level": "level1",
					"last":         9.67,
				}},
				"meta": map[string]any{"schema_version": "market_snapshot.v1"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{
		BaseURL:             server.URL,
		TimeoutSeconds:      1,
		SnapshotMarketLevel: "level1",
		SnapshotDataScope:   "realtime",
	})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	client.now = func() time.Time {
		return time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	}

	response, err := client.MarketSnapshots(context.Background(), url.Values{
		"security_id": {"600000.SH"},
	})
	if err != nil {
		t.Fatalf("MarketSnapshots: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if snapshotQuery.Get("trade_date") != "20260612" || snapshotQuery.Get("data_scope") != "historical" {
		t.Fatalf("snapshot query = %s", snapshotQuery.Encode())
	}
}

func TestMetadataAdjustFactorsPassesThrough(t *testing.T) {
	var rawQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != adjustFactorsPath {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		rawQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{
				"security_id": "600000.SH",
				"trade_date":  20260612,
				"adj_factor":  1.2345,
			}},
			"meta": map[string]any{"schema_version": "metadata_adjust_factor.v1"},
		})
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{BaseURL: server.URL, TimeoutSeconds: 1})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}

	response, err := client.MetadataAdjustFactors(context.Background(), url.Values{
		"security_id": {"600000.SH"},
		"start_date":  {"20260601"},
		"end_date":    {"20260612"},
	})
	if err != nil {
		t.Fatalf("MetadataAdjustFactors: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if !strings.Contains(rawQuery, "security_id=600000.SH") || !strings.Contains(rawQuery, "start_date=20260601") || !strings.Contains(rawQuery, "end_date=20260612") {
		t.Fatalf("query not passed through: %s", rawQuery)
	}
}

func TestMetadataPriceTickContractPassesThrough(t *testing.T) {
	var instrumentsQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case instrumentsPath:
			instrumentsQuery = r.URL.Query()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"security_id": "600000.SH", "instrument_type": "stock", "price_tick": 0.01, "price_decimals": 2, "price_tick_source": "rqdatac.Instrument.tick_size", "price_tick_as_of_date": 20260902},
					{"security_id": "510300.SH", "instrument_type": "etf", "price_tick": 0.001, "price_decimals": 3, "price_tick_source": "rqdatac.Instrument.tick_size", "price_tick_as_of_date": 20260902},
					{"security_id": "110075.SH", "instrument_type": "convertible_bond", "price_tick": 0.001, "price_decimals": 3, "price_tick_source": "rqdatac.Instrument.tick_size", "price_tick_as_of_date": 20260902},
				},
				"meta": map[string]any{"schema_version": "metadata_instrument.v2"},
			})
		case metadataStatusPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"status": "ok",
					"price_tick_quality": map[string]any{
						"status":        "ready",
						"active_total":  7187,
						"covered_count": 7187,
						"missing_count": 0,
					},
				},
				"meta": map[string]any{"schema_version": "metadata_status.v2"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{BaseURL: server.URL, TimeoutSeconds: 1})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	instruments, err := client.MetadataInstruments(context.Background(), url.Values{
		"security_ids": {"600000.SH,510300.SH,110075.SH"},
	})
	if err != nil || instruments.StatusCode != http.StatusOK {
		t.Fatalf("MetadataInstruments: status=%d err=%v", instruments.StatusCode, err)
	}
	if instrumentsQuery.Get("security_ids") != "600000.SH,510300.SH,110075.SH" {
		t.Fatalf("instrument query = %s", instrumentsQuery.Encode())
	}
	if instruments.Payload["meta"].(map[string]any)["schema_version"] != "metadata_instrument.v2" {
		t.Fatalf("instrument metadata = %#v", instruments.Payload)
	}
	rows := instruments.Payload["data"].([]any)
	if len(rows) != 3 || rows[2].(map[string]any)["instrument_type"] != "convertible_bond" || rows[2].(map[string]any)["price_tick"] != 0.001 {
		t.Fatalf("instrument rows = %#v", rows)
	}

	status, err := client.MetadataStatus(context.Background())
	if err != nil || status.StatusCode != http.StatusOK {
		t.Fatalf("MetadataStatus: status=%d err=%v", status.StatusCode, err)
	}
	quality := status.Payload["data"].(map[string]any)["price_tick_quality"].(map[string]any)
	if quality["status"] != "ready" || quality["missing_count"] != float64(0) {
		t.Fatalf("price tick quality = %#v", quality)
	}
}

func TestMarketETFPCFPassesThrough(t *testing.T) {
	var componentsQuery url.Values
	var cashQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case etfComponentsPath:
			componentsQuery = r.URL.Query()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"security_id":           "588200.SH",
					"component_security_id": "688361.SH",
					"stock_amount":          "425",
				}},
				"meta": map[string]any{"schema_version": "etf_component.v1"},
			})
		case etfCashPath:
			cashQuery = r.URL.Query()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"security_id":           "588200.SH",
					"unit_subscribe_redeem": "4500000",
				}},
				"meta": map[string]any{"schema_version": "etf_cash_component.v1"},
			})
		case etfPCFStatusPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"schema_version": "etf_pcf_status.v1"},
				"meta": map[string]any{"schema_version": "etf_pcf_status.v1"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{BaseURL: server.URL, TimeoutSeconds: 1})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	values := url.Values{"security_id": {"588200.SH"}, "trade_date": {"20260729"}}
	components, err := client.MarketETFComponents(context.Background(), values)
	if err != nil || components.StatusCode != http.StatusOK {
		t.Fatalf("MarketETFComponents: status=%d err=%v", components.StatusCode, err)
	}
	cash, err := client.MarketETFCashComponents(context.Background(), values)
	if err != nil || cash.StatusCode != http.StatusOK {
		t.Fatalf("MarketETFCashComponents: status=%d err=%v", cash.StatusCode, err)
	}
	status, err := client.MarketETFPCFStatus(context.Background())
	if err != nil || status.StatusCode != http.StatusOK {
		t.Fatalf("MarketETFPCFStatus: status=%d err=%v", status.StatusCode, err)
	}
	if componentsQuery.Get("trade_date") != "20260729" || cashQuery.Get("security_id") != "588200.SH" {
		t.Fatalf("PCF queries = %s / %s", componentsQuery.Encode(), cashQuery.Encode())
	}
}

func TestMarketStreamsUseRealtimeDefaults(t *testing.T) {
	queries := make(map[string]url.Values)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries[r.URL.Path] = r.URL.Query()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: ready\n\n"))
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{BaseURL: server.URL, TimeoutSeconds: 1})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	snapshotResponse, err := client.MarketSnapshotStream(context.Background(), url.Values{"security_id": {"600000.SH"}})
	if err != nil {
		t.Fatalf("MarketSnapshotStream: %v", err)
	}
	snapshotResponse.Body.Close()
	barResponse, err := client.MarketBarStream(context.Background(), url.Values{"security_id": {"600000.SH"}})
	if err != nil {
		t.Fatalf("MarketBarStream: %v", err)
	}
	barResponse.Body.Close()

	if query := queries[snapshotStreamPath]; query.Get("data_scope") != "realtime" || query.Get("market_level") != "level1" {
		t.Fatalf("snapshot stream query = %s", query.Encode())
	}
	if query := queries[barStreamPath]; query.Get("data_scope") != "realtime" || query.Get("frequency") != "1m" {
		t.Fatalf("bar stream query = %s", query.Encode())
	}
}

func TestFuturesEndpointsPassThroughAuthoritativeContract(t *testing.T) {
	queries := make(map[string]url.Values)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries[r.URL.Path] = r.URL.Query()
		switch r.URL.Path {
		case futuresStatusPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "latest_snapshot_count": 16})
		case futuresInstrumentsPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "meta": map[string]any{"publication_snapshot_id": "fixture-publication"}})
		case futuresSnapshotsPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"security_id": "IF2610.CFFEX", "product_id": "IF", "last": 4620.2}},
				"meta": map[string]any{"schema_version": "futures_market_snapshot.v1"},
			})
		case futuresBarsPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"security_id": "IF2610.CFFEX", "close": 4620.2}},
				"meta": map[string]any{"schema_version": "futures_minute_bar.v1"},
			})
		case futuresSnapshotStreamPath, futuresBarStreamPath:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: ready\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{BaseURL: server.URL, TimeoutSeconds: 1})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	status, err := client.FuturesStatus(context.Background())
	if err != nil || status.StatusCode != http.StatusOK {
		t.Fatalf("FuturesStatus: status=%d err=%v", status.StatusCode, err)
	}
	values := url.Values{
		"security_id": {"IF2610.CFFEX"},
		"trade_date":  {"20260930"},
		"series_type": {"contract"},
	}
	catalogQuery := url.Values{"source_instrument_id": {"sc2610"}, "exchange_id": {"INE"}, "cursor": {"opaque+/="}, "limit": {"2"}}
	if response, callErr := client.FuturesInstruments(context.Background(), catalogQuery); callErr != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("FuturesInstruments: status=%d err=%v", response.StatusCode, callErr)
	}
	if queries[futuresInstrumentsPath].Encode() != catalogQuery.Encode() {
		t.Fatal("catalog selector or cursor changed")
	}
	if response, callErr := client.FuturesSnapshots(context.Background(), values); callErr != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("FuturesSnapshots: status=%d err=%v", response.StatusCode, callErr)
	}
	if response, callErr := client.FuturesBars(context.Background(), values); callErr != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("FuturesBars: status=%d err=%v", response.StatusCode, callErr)
	}
	snapshotStream, err := client.FuturesSnapshotStream(context.Background(), url.Values{"security_id": {"IF2610.CFFEX"}})
	if err != nil {
		t.Fatalf("FuturesSnapshotStream: %v", err)
	}
	snapshotStream.Body.Close()
	barStream, err := client.FuturesBarStream(context.Background(), url.Values{"security_id": {"IF2610.CFFEX"}})
	if err != nil {
		t.Fatalf("FuturesBarStream: %v", err)
	}
	barStream.Body.Close()

	if query := queries[futuresSnapshotsPath]; query.Get("security_id") != "IF2610.CFFEX" || query.Get("trade_date") != "20260930" {
		t.Fatalf("futures snapshots query = %s", query.Encode())
	}
	if query := queries[futuresBarsPath]; query.Get("series_type") != "contract" {
		t.Fatalf("futures bars query = %s", query.Encode())
	}
	if query := queries[futuresSnapshotStreamPath]; query.Get("include_existing") != "true" {
		t.Fatalf("futures snapshot stream query = %s", query.Encode())
	}
	if query := queries[futuresBarStreamPath]; query.Get("frequency") != "1m" || query.Get("include_existing") != "true" {
		t.Fatalf("futures bar stream query = %s", query.Encode())
	}
}

func TestMarketSnapshotsFallsBackWhenRealtimeUnavailable(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tradingDayPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"date":                             20260612,
					"is_trading_day":                   true,
					"previous_or_current_trading_date": 20260612,
				},
			})
		case snapshotsPath:
			requests++
			if requests == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{"code": "source_unavailable", "message": "cache unavailable"},
				})
				return
			}
			if r.URL.Query().Get("trade_date") != "20260612" || r.URL.Query().Get("data_scope") != "historical" {
				t.Fatalf("fallback query = %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"security_id": "600000.SH", "last": 9.67}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{
		BaseURL:             server.URL,
		TimeoutSeconds:      1,
		SnapshotMarketLevel: "level1",
		SnapshotDataScope:   "realtime",
	})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	client.now = func() time.Time {
		return time.Date(2026, 6, 12, 12, 0, 0, 0, time.UTC)
	}

	if _, err := client.MarketSnapshots(context.Background(), url.Values{"security_id": {"600000.SH"}}); err != nil {
		t.Fatalf("MarketSnapshots: %v", err)
	}
	if requests != 2 {
		t.Fatalf("snapshot requests = %d, want 2", requests)
	}
}

func TestMarketSnapshotsScopesRealtimeToCurrentTradingDay(t *testing.T) {
	var snapshotQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tradingDayPath:
			if r.URL.Query().Get("date") != "20260615" {
				t.Fatalf("trading-day date = %q", r.URL.Query().Get("date"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"date":                             20260615,
					"is_trading_day":                   true,
					"previous_or_current_trading_date": 20260615,
				},
			})
		case snapshotsPath:
			snapshotQuery = r.URL.Query()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"security_id": "600000.SH",
					"trade_date":  20260615,
					"last":        9.72,
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{
		BaseURL:             server.URL,
		TimeoutSeconds:      1,
		SnapshotMarketLevel: "level1",
		SnapshotDataScope:   "realtime",
	})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	client.now = func() time.Time {
		return time.Date(2026, 6, 15, 1, 0, 0, 0, time.UTC)
	}

	if _, err := client.MarketSnapshots(context.Background(), url.Values{"security_id": {"600000.SH"}}); err != nil {
		t.Fatalf("MarketSnapshots: %v", err)
	}
	if snapshotQuery.Get("trade_date") != "20260615" || snapshotQuery.Get("data_scope") != "realtime" {
		t.Fatalf("snapshot query = %s", snapshotQuery.Encode())
	}
}

func TestMarketBarsPassesThroughQuery(t *testing.T) {
	var barsQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != barsPath {
			http.NotFound(w, r)
			return
		}
		barsQuery = r.URL.Query()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{
				"security_id":     "600000.SH",
				"instrument_type": "stock",
				"trade_date":      20260612,
				"datetime":        "2026-06-12T15:00:00+08:00",
				"frequency":       "1m",
				"adjustment":      "none",
				"close":           9.67,
				"schema_version":  "market_bar.v1",
			}},
			"meta": map[string]any{"schema_version": "market_bar.v1"},
		})
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{
		BaseURL:        server.URL,
		TimeoutSeconds: 1,
	})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	response, err := client.MarketBars(context.Background(), url.Values{
		"security_id": {"600000.SH"},
		"trade_date":  {"20260612"},
		"frequency":   {"1m"},
		"adjustment":  {"none"},
		"limit":       {"5"},
	})
	if err != nil {
		t.Fatalf("MarketBars: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if barsQuery.Get("security_id") != "600000.SH" || barsQuery.Get("frequency") != "1m" || barsQuery.Get("adjustment") != "none" {
		t.Fatalf("bars query = %s", barsQuery.Encode())
	}
}

func TestMarketBarsPreservesDateRangeWithoutAddingTradeDate(t *testing.T) {
	var barsQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != barsPath {
			http.NotFound(w, r)
			return
		}
		barsQuery = r.URL.Query()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{
				"security_id": "600000.SH",
				"trade_date":  20260724,
				"frequency":   "1d",
				"close":       12.3,
			}},
		})
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{
		BaseURL:        server.URL,
		TimeoutSeconds: 1,
	})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	response, err := client.MarketBars(context.Background(), url.Values{
		"security_ids": {"600000.SH,000001.SZ"},
		"start_date":   {"20260724"},
		"end_date":     {"20260724"},
		"frequency":    {"1d"},
		"adjustment":   {"none"},
	})
	if err != nil {
		t.Fatalf("MarketBars: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if barsQuery.Get("start_date") != "20260724" || barsQuery.Get("end_date") != "20260724" || barsQuery.Get("trade_date") != "" {
		t.Fatalf("bars query = %s", barsQuery.Encode())
	}
}

func TestMarketBarsUsesPreviousTradingDayForToday(t *testing.T) {
	var barsQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tradingDayPath:
			if r.URL.Query().Get("date") != "20260614" {
				t.Fatalf("trading-day date = %q", r.URL.Query().Get("date"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"date":                             20260614,
					"is_trading_day":                   false,
					"previous_or_current_trading_date": 20260612,
				},
			})
		case barsPath:
			barsQuery = r.URL.Query()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"security_id": "600000.SH",
					"trade_date":  20260612,
					"datetime":    "2026-06-12T15:00:00+08:00",
					"frequency":   "1m",
					"close":       9.67,
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{
		BaseURL:        server.URL,
		TimeoutSeconds: 1,
	})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	client.now = func() time.Time {
		return time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	}
	response, err := client.MarketBars(context.Background(), url.Values{
		"security_id": {"600000.SH"},
		"trade_date":  {"20260614"},
		"frequency":   {"1m"},
		"limit":       {"300"},
	})
	if err != nil {
		t.Fatalf("MarketBars: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if barsQuery.Get("trade_date") != "20260612" || barsQuery.Get("data_scope") != "historical" || barsQuery.Get("limit") != "300" {
		t.Fatalf("bars query = %s", barsQuery.Encode())
	}
}

func TestMarketBarsUsesRealtimeForCurrentTradingDay(t *testing.T) {
	var barsQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tradingDayPath:
			if r.URL.Query().Get("date") != "20260615" {
				t.Fatalf("trading-day date = %q", r.URL.Query().Get("date"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"date":                             20260615,
					"is_trading_day":                   true,
					"previous_or_current_trading_date": 20260615,
				},
			})
		case barsPath:
			barsQuery = r.URL.Query()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"security_id": "600000.SH",
					"trade_date":  20260615,
					"datetime":    "2026-06-15T09:31:00+08:00",
					"frequency":   "1m",
					"close":       9.72,
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{
		BaseURL:        server.URL,
		TimeoutSeconds: 1,
	})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	client.now = func() time.Time {
		return time.Date(2026, 6, 15, 1, 0, 0, 0, time.UTC)
	}
	response, err := client.MarketBars(context.Background(), url.Values{
		"security_id": {"600000.SH"},
		"trade_date":  {"20260615"},
		"frequency":   {"1m"},
		"limit":       {"300"},
	})
	if err != nil {
		t.Fatalf("MarketBars: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if barsQuery.Get("trade_date") != "20260615" || barsQuery.Get("data_scope") != "realtime" || barsQuery.Get("limit") != "300" {
		t.Fatalf("bars query = %s", barsQuery.Encode())
	}
}

func TestMarketBarsUsesAutoForCurrentTradingDayAfterClose(t *testing.T) {
	var barsQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tradingDayPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"date":                             20260729,
					"is_trading_day":                   true,
					"previous_or_current_trading_date": 20260729,
				},
			})
		case barsPath:
			barsQuery = r.URL.Query()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"security_id": "588200.SH",
					"trade_date":  20260729,
					"datetime":    "2026-07-29T15:00:00+08:00",
					"frequency":   "1m",
					"close":       1.167,
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{BaseURL: server.URL, TimeoutSeconds: 1})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	client.now = func() time.Time {
		return time.Date(2026, 7, 29, 7, 10, 0, 0, time.UTC)
	}

	if _, err := client.MarketBars(context.Background(), url.Values{
		"security_id": {"588200.SH"},
		"trade_date":  {"20260729"},
		"frequency":   {"1m"},
	}); err != nil {
		t.Fatalf("MarketBars: %v", err)
	}
	if barsQuery.Get("trade_date") != "20260729" || barsQuery.Get("data_scope") != "auto" {
		t.Fatalf("bars query = %s", barsQuery.Encode())
	}
}

func TestMarketBarsFallsBackToRealtimeWhileCurrentDayArchiveIsEmpty(t *testing.T) {
	var barsScopes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tradingDayPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"date":                             20260803,
					"is_trading_day":                   true,
					"previous_or_current_trading_date": 20260803,
				},
			})
		case barsPath:
			scope := r.URL.Query().Get("data_scope")
			barsScopes = append(barsScopes, scope)
			if scope == "auto" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]any{},
					"meta": map[string]any{"data_scope": "historical"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"security_id": "159915.SZ",
					"trade_date":  20260803,
					"datetime":    "2026-08-03T15:00:00+08:00",
					"frequency":   "1m",
					"close":       3.327,
				}},
				"meta": map[string]any{"data_scope": "realtime"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{BaseURL: server.URL, TimeoutSeconds: 1})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	client.now = func() time.Time {
		return time.Date(2026, 8, 3, 7, 5, 0, 0, time.UTC)
	}

	response, err := client.MarketBars(context.Background(), url.Values{
		"security_id": {"159915.SZ"},
		"trade_date":  {"20260803"},
		"frequency":   {"1m"},
	})
	if err != nil {
		t.Fatalf("MarketBars: %v", err)
	}
	if got, want := strings.Join(barsScopes, ","), "auto,realtime"; got != want {
		t.Fatalf("bars scopes = %q, want %q", got, want)
	}
	if closePrice := firstBarsClose(t, response); closePrice != 3.327 {
		t.Fatalf("fallback close = %v, want 3.327", closePrice)
	}
}

func TestMarketBarsCoalescesConcurrentRequests(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != barsPath {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		requests++
		mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{
				"security_id": "600000.SH",
				"trade_date":  20260612,
				"datetime":    "2026-06-12T09:31:00+08:00",
				"frequency":   "1m",
				"close":       9.67,
			}},
			"meta": map[string]any{"schema_version": "market_bar.v1"},
		})
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{
		BaseURL:        server.URL,
		TimeoutSeconds: 1,
	})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	values := url.Values{
		"security_id": {"600000.SH"},
		"trade_date":  {"20260612"},
		"frequency":   {"1m"},
		"adjustment":  {"none"},
		"limit":       {"20"},
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			response, err := client.MarketBars(context.Background(), values)
			if err != nil {
				errCh <- err
				return
			}
			if response.StatusCode != http.StatusOK {
				errCh <- http.ErrAbortHandler
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("MarketBars concurrent call: %v", err)
		}
	}
	mu.Lock()
	got := requests
	mu.Unlock()
	if got != 1 {
		t.Fatalf("upstream bars requests = %d, want 1", got)
	}
}

func TestMarketBarsReturnsStaleCacheOnUpstreamFailure(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != barsPath {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		requests++
		current := requests
		mu.Unlock()
		if current > 1 {
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{"code": "upstream_reset", "message": "connection reset"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{
				"security_id": "600000.SH",
				"trade_date":  20260612,
				"datetime":    "2026-06-12T09:31:00+08:00",
				"frequency":   "1m",
				"close":       9.67,
			}},
			"meta": map[string]any{"schema_version": "market_bar.v1"},
		})
	}))
	defer server.Close()

	client, err := NewMeridianClient(config.MarketConfig{
		BaseURL:        server.URL,
		TimeoutSeconds: 1,
	})
	if err != nil {
		t.Fatalf("NewMeridianClient: %v", err)
	}
	client.barsCacheTTL = 10 * time.Millisecond
	client.barsStaleTTL = time.Minute
	values := url.Values{
		"security_id": {"600000.SH"},
		"trade_date":  {"20260612"},
		"frequency":   {"1m"},
		"adjustment":  {"none"},
		"limit":       {"20"},
	}
	if response, err := client.MarketBars(context.Background(), values); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("initial MarketBars status=%d err=%v", response.StatusCode, err)
	}
	time.Sleep(20 * time.Millisecond)
	response, err := client.MarketBars(context.Background(), values)
	if err != nil {
		t.Fatalf("stale MarketBars: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("stale status = %d, want %d", response.StatusCode, http.StatusOK)
	}
	if closePrice := firstBarsClose(t, response); closePrice != 9.67 {
		t.Fatalf("stale close = %v, want 9.67", closePrice)
	}
	mu.Lock()
	got := requests
	mu.Unlock()
	if got != 2 {
		t.Fatalf("upstream bars requests = %d, want 2", got)
	}
}

func firstBarsClose(t *testing.T, response MeridianResponse) float64 {
	t.Helper()
	rows, ok := response.Payload["data"].([]any)
	if !ok || len(rows) == 0 {
		t.Fatalf("missing bars data: %#v", response.Payload)
	}
	row, ok := rows[0].(map[string]any)
	if !ok {
		t.Fatalf("invalid bars row: %#v", rows[0])
	}
	closePrice, ok := row["close"].(float64)
	if !ok {
		t.Fatalf("invalid close: %#v", row["close"])
	}
	return closePrice
}
