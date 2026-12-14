package ledger

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
)

// A production binding is scoped to an individual logical account, even when
// several accounts share one physical gateway.
type SecuritiesProductionRoute struct {
	StreamKey     string
	BindingSHA256 string
}

func (repo *Repository) ProductionSecuritiesCommandStore(expected string, routes map[string]SecuritiesProductionRoute) (*SecuritiesCommandStore, error) {
	if len(routes) == 0 || strings.HasSuffix(strings.ToLower(expected), "_test") {
		return nil, ErrInvalidLedgerInput
	}
	store, err := repo.SecuritiesCommandStore(expected)
	if err != nil {
		return nil, err
	}
	store.environment = "production"
	store.routes = make(map[string]SecuritiesProductionRoute, len(routes))
	for account, route := range routes {
		digest, err := hex.DecodeString(route.BindingSHA256)
		if !validBaselineText(account) || !validSecuritiesStream(store.environment, route.StreamKey) || err != nil || len(digest) != 32 {
			return nil, ErrInvalidLedgerInput
		}
		store.routes[account] = route
	}
	return store, nil
}

func validSecuritiesStream(environment, key string) bool {
	env := "test"
	if environment == "production" {
		env = "prod"
	} else if environment != "test" {
		return false
	}
	p := strings.Split(key, ":")
	return len(p) == 6 && p[0] == "relay" && p[1] == env && p[2] == "v1" && p[3] == "huaxin" && validBaselineText(p[4]) && p[5] == "cmd.trade"
}

// Check before creating a local order. The FK on the immutable intent is the
// final fence if the operator withdraws an unused binding after this read.
func (s *SecuritiesCommandStore) CheckProductionRoute(ctx context.Context, account, stream string) error {
	if err := s.check(ctx, s.db); err != nil {
		return err
	}
	return s.matchProductionRoute(ctx, s.db, account, stream)
}

func (s *SecuritiesCommandStore) matchProductionRoute(ctx context.Context, q currentBaselineReader, account, stream string) error {
	route, ok := s.routes[account]
	if !ok || route.StreamKey != stream {
		return ErrLedgerCaptureBinding
	}
	var matched bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM securities_production_publishers
		WHERE account_id=$1 AND stream_key=$2 AND binding_sha256=$3)`, account, stream, route.BindingSHA256).Scan(&matched)
	if err != nil || !matched {
		return ErrLedgerCaptureBinding
	}
	return nil
}

func productionPublisherInstalled(ctx context.Context, q currentBaselineReader) (bool, error) {
	var installed, column bool
	err := q.QueryRowContext(ctx, `SELECT to_regclass('securities_production_publishers') IS NOT NULL,
		EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid=to_regclass('securities_command_intents')
			AND attname='production_binding_sha256' AND NOT attisdropped)`).Scan(&installed, &column)
	if err != nil || installed != column {
		return false, ErrCurrentBaselineTracking
	}
	return installed, nil
}

func checkLegacyPublication(ctx context.Context, q currentBaselineReader, account string) error {
	installed, err := securitiesCommandTracking(ctx, q)
	if err != nil {
		return err
	}
	bindings, err := productionPublisherInstalled(ctx, q)
	if err != nil {
		return err
	}
	if !installed {
		if bindings {
			return ErrCurrentBaselineTracking
		}
		return nil
	}
	query := `SELECT EXISTS(SELECT 1 FROM securities_command_intents WHERE account_id=$1)`
	if bindings {
		query += ` OR EXISTS(SELECT 1 FROM securities_production_publishers WHERE account_id=$1)`
	}
	var found bool
	if err := q.QueryRowContext(ctx, query, account).Scan(&found); err != nil {
		return err
	}
	if found {
		return fmt.Errorf("%w: account requires registered publication", ErrSecuritiesCommandUncertain)
	}
	return nil
}

func (repo *Repository) CheckLegacyGateway(ctx context.Context, prefix string) error {
	q, ok := repo.exec.(currentBaselineReader)
	if !ok || !validBaselineText(prefix) {
		return ErrInvalidLedgerInput
	}
	return checkUnboundPrefixes(ctx, q, []string{prefix})
}

func lockLegacyGateway(ctx context.Context, tx *sql.Tx, account, stream string) error {
	prefix, ok := strings.CutSuffix(stream, ":cmd.trade")
	if !ok {
		prefix, ok = strings.CutSuffix(stream, ":cmd.query")
	}
	if !ok || !validBaselineText(prefix) {
		return ErrInvalidLedgerInput
	}
	var held bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock_shared(hashtextextended('relay.securities-publisher:' || $1,0))`, account).Scan(&held); err != nil {
		return err
	}
	if !held {
		return ErrSecuritiesCommandUncertain
	}
	return checkUnboundPrefixes(ctx, tx, []string{prefix})
}

// A read before sending alone races the first binding. Hold the shared lock
// until the legacy publish attempt and archive are over, on a single DB slot.
// A cancelled HTTP request may not release the lock while XADD is in flight.
func (repo *Repository) WithLegacySecuritiesPublication(ctx context.Context, account, stream string, send func(*Repository) error) error {
	db, ok := repo.exec.(*sql.DB)
	if !ok || send == nil || !validBaselineText(account) {
		return ErrInvalidLedgerInput
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(context.WithoutCancel(ctx), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockLegacyGateway(ctx, tx, account, stream); err != nil {
		return err
	}
	if strings.HasSuffix(stream, ":cmd.trade") {
		if err := checkLegacyPublication(ctx, tx, account); err != nil {
			return err
		}
	}
	if err := send(NewRepository(tx)); err != nil {
		return err
	}
	return tx.Commit()
}
