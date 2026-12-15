package api

import (
	"context"
	"errors"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
)

var (
	errNotTradingDay      = errors.New("opening date is not a trading day")
	errUnverifiedCalendar = errors.New("opening valuation calendar unavailable")
)

func (s *Server) openingValuation(ctx context.Context, day string, ids []string) (ledger.OpeningValuation, error) {
	ctx, cancel := context.WithTimeout(ctx, settlementValuationTimeout)
	defer cancel()
	target, err := time.ParseInLocation("2006-01-02", day, timeutil.Location())
	if err != nil {
		return ledger.OpeningValuation{}, ledger.ErrInvalidLedgerInput
	}
	status, err := s.market.VerifiedTradingDayStatus(ctx, day)
	if err != nil {
		return ledger.OpeningValuation{}, errUnverifiedCalendar
	}
	if !status.IsTradingDay {
		return ledger.OpeningValuation{}, errNotTradingDay
	}

	// previous_or_current on the target day itself would give today's close.
	prior, err := s.market.VerifiedTradingDayStatus(ctx, target.AddDate(0, 0, -1).Format("20060102"))
	if err != nil {
		return ledger.OpeningValuation{}, errUnverifiedCalendar
	}
	previous, err := normalizeAPIDate(prior.PreviousOrCurrentTradingDate)
	if err != nil || previous >= day {
		return ledger.OpeningValuation{}, errUnverifiedCalendar
	}
	quotes, err := s.verifiedClosingQuotes(ctx, ids, previous)
	if err != nil {
		return ledger.OpeningValuation{}, err
	}
	return ledger.OpeningValuation{TradeDate: previous, Value: func(asset trading.Asset, positions []trading.Position) (trading.Asset, error) {
		clearPositionValuations(positions)
		applyPositionCloseValuations(positions, quotes)
		if len(missingPositionValuations(positions)) != 0 {
			return trading.Asset{}, ledger.ErrClosePriceUnavailable
		}
		asset = applyPositionTotalsToAsset(asset, summarizePositionAssetTotals(positions))
		// A zero cash_total is still an explicit broker observation. Opening
		// cash already reflects overnight settlement, not yesterday's repo.
		asset.NetAsset = asset.CashTotal + asset.MarketValue
		return asset, nil
	}}, nil
}
