package futures

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"time"
)

const manualTestPriceSource = "manual_test_limit.v1"

// Explicit exception for this simulated counter, not a production price policy.
func manualTestRoute(r QueryRoute) bool {
	return r.Env == "test" && r.BrokerID == "ctp_1022" && r.AccountID == "600102001" && r.GatewayID == r.AccountID
}

func prepareManualTestPrice(raw []byte, security, day string, now time.Time) (MeridianPricePreparation, error) {
	b, tick, err := ResolveMeridianPriceCatalog(raw, security)
	if err != nil || !validDay(day) || len(raw) > MaxMeridianSnapshotBytes {
		return MeridianPricePreparation{}, ErrStreamIdentity
	}
	m := TestTradeMarket{PriceSource: manualTestPriceSource, ManualCatalog: bytes.Clone(raw),
		SecurityID: b.SecurityID, SourceInstrumentID: b.SourceInstrumentID, ExchangeID: b.ExchangeID,
		TradeDate: day, ObservedAt: now.Format(time.RFC3339Nano), PriceTick: tick,
		PublicationSnapshotID: b.PublicationSnapshotID, LogicalTableChecksum: b.LogicalTableChecksum}
	return MeridianPricePreparation{Market: m, ValidUntil: now.Add(5 * time.Second), BodySHA256: commandDigest(raw)}, nil
}

func verifyManualTestMarket(m TestTradeMarket) error {
	now, err := time.Parse(time.RFC3339Nano, m.ObservedAt)
	if err != nil {
		return ErrStreamIdentity
	}
	p, err := prepareManualTestPrice(m.ManualCatalog, m.SecurityID, m.TradeDate, now)
	if err != nil || !reflect.DeepEqual(p.Market, m) {
		return ErrStreamIdentity
	}
	return nil
}

// Preview only; the submitted order independently obtains and checks its facts.
func (s *TestOrderService) PrepareOrderPrice(ctx context.Context, o OrderPreviewRequest) (MeridianPricePreparation, error) {
	a, ok := s.accounts[o.AccountID]
	if !ok {
		return MeridianPricePreparation{}, ErrOrderExecutionOff
	}
	catalog, err := s.market.FuturesPriceCatalog(ctx, o.SecurityID)
	if err != nil {
		return MeridianPricePreparation{}, err
	}
	b, tick, err := ResolveMeridianPriceCatalog(catalog, o.SecurityID)
	if err != nil {
		return MeridianPricePreparation{}, err
	}
	if p := a.marketPolicy(b.ExchangeID); p != nil && p.ManualTest {
		if !manualTestRoute(a.Source.Scope.Route) {
			return MeridianPricePreparation{}, ErrOrderExecutionOff
		}
		return prepareManualTestPrice(catalog, o.SecurityID, o.TradeDate, time.Now())
	}
	raw, err := s.market.FuturesPriceSnapshot(ctx, o.SecurityID)
	if err != nil {
		return MeridianPricePreparation{}, err
	}
	return PrepareMeridianPrice(raw, b, tick, o.TradeDate, time.Now())
}

func (s *TestOrderService) ManualOrderPrice(account, security string) bool {
	a, ok := s.accounts[account]
	_, exchange, found := strings.Cut(security, ".")
	p := a.marketPolicy(exchange)
	return ok && found && manualTestRoute(a.Source.Scope.Route) && p != nil && p.ManualTest
}
