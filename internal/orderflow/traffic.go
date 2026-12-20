package orderflow

import (
	"context"
	"database/sql"

	"ti-relay-trader/internal/traffic"
)

// Real securities publishers share the ledger's pool, including the CLI
// sender that wraps Repository. In-memory unit-test ledgers have no PG.
type trafficLedger interface{ TrafficDB() *sql.DB }

func (s *Service) Traffic(account string) (traffic.Scope, *sql.DB) {
	repo, ok := s.ledger.(trafficLedger)
	if _, found := s.cfg.AccountRoute(account); !found || !ok {
		return traffic.Scope{}, nil
	}
	return traffic.Scope{Environment: string(s.cfg.Service.Environment), Account: account}, repo.TrafficDB()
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
