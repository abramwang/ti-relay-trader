package orderflow

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/traffic"
)

// Real securities publishers share the ledger's pool, including the CLI
// sender that wraps Repository. In-memory unit-test ledgers have no PG.
type trafficLedger interface{ TrafficDB() *sql.DB }

// The 7x24 profile requires verification even without a day. The regular
// simulator's R3 terminal also supplies a verified day, independently of
// its wall-clock schedule. Never change the day basis for production.
func (s *Service) usesCounterDay(a config.AccountRouteConfig) bool {
	return a.CounterTradeDate || (s.verifiedCounterDay != "" &&
		s.cfg.Service.Environment == config.EnvironmentTest && a.BrokerID == "huaxin")
}

func (s *Service) checkCounterDay(a config.AccountRouteConfig, day string) error {
	if !s.usesCounterDay(a) {
		return nil
	}
	d, err := time.Parse(time.DateOnly, s.verifiedCounterDay)
	if err != nil || d.Year() == 0 || submitTradeDate(day, time.Time{}) != s.verifiedCounterDay {
		return fmt.Errorf("%w：柜台交易日未核实或与委托不一致", traffic.ErrBlocked)
	}
	return nil
}

func (s *Service) Traffic(account string) (traffic.Scope, *sql.DB) {
	repo, ok := s.ledger.(trafficLedger)
	a, found := s.cfg.AccountRoute(account)
	if !found || !ok {
		return traffic.Scope{}, nil
	}
	return traffic.Scope{Environment: string(s.cfg.Service.Environment), Account: account, CounterTradeDate: s.usesCounterDay(a), Day: s.verifiedCounterDay}, repo.TrafficDB()
}

func (s *Service) admit(ctx context.Context, account string, cancel bool, n int64) (func(), string, error) {
	scope, db := s.Traffic(account)
	if db == nil {
		if _, ok := s.ledger.(trafficLedger); ok {
			return nil, "", traffic.ErrUnavailable
		}
		return func() {}, "", nil
	}
	return scope.Acquire(ctx, db, cancel, n)
}
