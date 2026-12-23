package api

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"

	"ti-relay-trader/internal/httpx"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	relayperformance "ti-relay-trader/internal/performance"
	"ti-relay-trader/internal/trading"
)

type securitiesClosePublisher interface {
	CloseSymbols(context.Context, ledger.SecuritiesClose) ([]string, error)
	PublishSecuritiesClose(context.Context, ledger.SecuritiesClose, ledger.CloseValuer) (ledger.JobRun, error)
}

func (job securitiesJob) publishClose(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	var fields map[string]string
	if err != nil || ledger.ValidateCurrentBaselineSourceJSON(raw) != nil || json.Unmarshal(raw, &fields) != nil || len(fields) != 3 {
		writeJobLedgerError(w, r, ledger.ErrInvalidLedgerInput)
		return
	}
	day, err := normalizeAPIDate(fields["trade_date"])
	if err != nil || fields["run_id"] == "" || fields["capture_run_id"] == "" {
		writeJobLedgerError(w, r, ledger.ErrInvalidLedgerInput)
		return
	}
	store, ok := job.server.jobs.(securitiesClosePublisher)
	if !ok {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, httpx.CodeUnavailable, "closing snapshot publisher unavailable", nil)
		return
	}
	b := job.closeBatch(day, fields["run_id"], fields["capture_run_id"])
	saved, err := job.valueClose(r.Context(), store, b)
	if err != nil {
		writeJobLedgerError(w, r, err)
		return
	}
	httpx.WriteOK(w, r, http.StatusAccepted, map[string]any{"scope": job.scope(), "run": saved})
}

func (job securitiesJob) closeBatch(day, run, capture string) ledger.SecuritiesClose {
	return ledger.SecuritiesClose{RunID: run, CaptureRunID: capture, TradeDate: day,
		CloseScope: job.digest, CaptureScope: job.captureDigest, Routes: job.routes()}
}

func (job securitiesJob) closingQuotes(ctx context.Context, store securitiesClosePublisher, b ledger.SecuritiesClose) (map[string]positionMarketQuote, error) {
	ids, err := store.CloseSymbols(ctx, b)
	if err != nil {
		return nil, err
	}
	priceCtx, cancel := context.WithTimeout(ctx, settlementValuationTimeout)
	defer cancel()
	return job.server.verifiedClosingQuotes(priceCtx, ids, b.TradeDate)
}

func (job securitiesJob) valueClose(ctx context.Context, store securitiesClosePublisher, b ledger.SecuritiesClose) (ledger.JobRun, error) {
	quotes, err := job.closingQuotes(ctx, store, b)
	if err != nil {
		return ledger.JobRun{}, err
	}
	return store.PublishSecuritiesClose(ctx, b, func(asset trading.Asset, positions []trading.Position, fills []trading.Fill) (trading.Asset, error) {
		clearPositionValuations(positions)
		applySettlementPositionQuotes(positions, fills, quotes)
		if len(missingPositionValuations(positions)) > 0 {
			return trading.Asset{}, ledger.ErrClosePriceUnavailable
		}
		asset = applyPositionTotalsToAsset(asset, summarizePositionAssetTotals(positions))
		asset.ReverseRepoReceivable = relayperformance.ReverseRepoPrincipalFromFillsAsOf(fills, asset.UpdatedAt)
		// The archive provides cash_total explicitly, including a genuine zero.
		asset.NetAsset = asset.CashTotal + asset.MarketValue + asset.ReverseRepoReceivable
		return asset, nil
	})
}

func (s *Server) verifiedClosingQuotes(ctx context.Context, ids []string, day string) (map[string]positionMarketQuote, error) {
	bars, err := verifiedDailyBars(ctx, s.market, ids, day)
	if err != nil {
		return nil, err
	}
	quotes := make(map[string]positionMarketQuote, len(bars))
	for id, row := range bars {
		price, _ := floatFromAny(row["close"])
		quote := positionMarketQuote{last: price, hasLast: true}
		if open, ok := floatFromAny(row["open"]); ok && open > 0 && !math.IsInf(open, 0) {
			quote.open, quote.hasOpen = open, true
		}
		quotes[id] = quote
	}
	return quotes, nil
}

func verifiedDailyBars(ctx context.Context, client *market.MeridianClient, ids []string, day string) (map[string]map[string]any, error) {
	bars := make(map[string]map[string]any, len(ids))
	for chunk := range slices.Chunk(ids, 200) {
		res, err := client.HistoricalDailyBars(ctx, chunk, strings.ReplaceAll(day, "-", ""))
		if err != nil || res.StatusCode != http.StatusOK || res.Payload["error"] != nil || res.Payload["ok"] == false {
			return nil, ledger.ErrClosePriceUnavailable
		}
		rows, ok := res.Payload["data"].([]any)
		if !ok || len(rows) != len(chunk) {
			return nil, ledger.ErrClosePriceUnavailable
		}
		for _, item := range rows {
			row, _ := item.(map[string]any)
			id, _ := row["security_id"].(string)
			// stringFromAny formats numeric dates as integers. Never truncate
			// a malformed fractional value into a valid trading day.
			if n, ok := row["trade_date"].(float64); ok && math.Trunc(n) != n {
				return nil, ledger.ErrClosePriceUnavailable
			}
			date, err := normalizeAPIDate(stringFromAny(row["trade_date"]))
			_, seen := bars[id]
			price, valid := floatFromAny(row["close"])
			if err != nil || date != day || seen || !slices.Contains(chunk, id) || !valid || price <= 0 || math.IsNaN(price) || math.IsInf(price, 0) ||
				(row["frequency"] != nil && row["frequency"] != "1d") || (row["adjustment"] != nil && row["adjustment"] != "none") {
				return nil, ledger.ErrClosePriceUnavailable
			}
			bars[id] = row
		}
	}
	return bars, nil
}
