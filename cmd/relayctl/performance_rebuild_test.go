package main

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ti-relay-trader/internal/db/migrations"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/performance"
	"ti-relay-trader/internal/trading"
)

func rebuildTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("RELAY_POSITION_BASELINE_ISOLATED_DATABASE_URL")
	if dsn == "" {
		t.Skip("run via scripts/test-position-baseline-postgres.sh")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || !strings.HasPrefix(cfg.Host, "/tmp/relay-position-baseline-pg.") || cfg.User != "relay_baseline_test" || len(cfg.Fallbacks) != 0 {
		t.Fatal("refusing non-isolated test database")
	}
	admin := stdlib.OpenDB(*cfg)
	defer admin.Close()
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE cost_nav_test"); err != nil {
		t.Fatal(err)
	}
	cfg.Database = "cost_nav_test"
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { db.Close() })
	ms, err := migrations.LoadDir("../../migrations/postgres")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = migrations.NewRunner(db).Up(t.Context(), ms); err != nil {
		t.Fatal(err)
	}
	return db
}

type rebuildQuotes struct {
	performance.ContributionMarket
	close float64
}

func (m *rebuildQuotes) MarketBars(_ context.Context, q url.Values) (market.MeridianResponse, error) {
	rows := []any{}
	for _, id := range strings.Split(q.Get("security_ids"), ",") {
		rows = append(rows, map[string]any{"security_id": id, "instrument_type": "stock", "pre_close": 10, "close": m.close})
	}
	return market.MeridianResponse{StatusCode: 200, Payload: map[string]any{"data": rows}}, nil
}

func (m *rebuildQuotes) MetadataInstruments(ctx context.Context, q url.Values) (market.MeridianResponse, error) {
	return m.MarketBars(ctx, q)
}

func TestRebuildDayDuplicateAccount(t *testing.T) {
	err := runPerformanceRebuild([]string{"-persist", "-accounts", "fixture, fixture", "-config", "not-used"})
	if err == nil || !strings.Contains(err.Error(), "duplicate account") {
		t.Fatalf("expected rejection before config lookup, got %v", err)
	}
}

func TestRebuildDayIsolated(t *testing.T) {
	db := rebuildTestDB(t)
	ctx := t.Context()
	const day = "2026-10-09"
	repo := ledger.NewRepository(db)
	m := &rebuildQuotes{close: 10}
	options := performance.Options{Market: m}
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	prepare := func(id string, closingCash float64) {
		t.Helper()
		if err := repo.UpsertAccount(ctx, trading.Account{AccountID: id, BrokerID: "huaxin"}); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.UpsertPerformanceInception(ctx, ledger.PerformanceInception{AccountID: id, InceptionDate: day, OpeningCash: 1000, OpeningPositionSource: "broker_open_snapshot", Status: "confirmed", CleanStart: true}); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"open", "close"} {
			cash := 1000.0
			if kind == "close" {
				cash = closingCash
			}
			asset := trading.Asset{AccountID: id, NetAsset: cash + 2000, MarketValue: 2000, CashTotal: cash, CashAvailable: cash}
			if err := repo.UpsertAssetSnapshotForDate(ctx, asset, day, kind, "fixture", nil, time.Now()); err != nil {
				t.Fatal(err)
			}
			for _, symbol := range []string{"600001", "600002"} {
				pos := trading.Position{AccountID: id, TradeDate: day, Symbol: symbol, Exchange: "SH", Quantity: 100, AvgCost: 10, TotalCost: 1000, CostComplete: true, MarketValue: 1000}
				if err := repo.UpsertPositionSnapshotWithType(ctx, pos, kind, "fixture", nil, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	run := func(id string) (performanceRebuildItem, error) {
		t.Helper()
		item := performanceRebuildItem{AccountID: id, TradeDate: day}
		err := publishPerformanceDay(ctx, db, options, &item)
		if err != nil && (item.Cost.Persisted || item.NAV.Persisted || item.NAV.Publication != "" || item.NAV.NAV.PerformanceNAVPK != 0) {
			t.Fatalf("failed transaction exposed a successful receipt: %v", err)
		}
		return item, err
	}
	check := func(id string, costs, versions int) {
		t.Helper()
		var n, v, pairs, current int
		if err := db.QueryRowContext(ctx, `SELECT
            (SELECT count(*) FROM performance_position_cost_states WHERE account_id=$1),
            (SELECT count(*) FROM performance_nav_versions WHERE account_id=$1),
            (SELECT count(*) FROM performance_nav_reconciliations WHERE account_id=$1),
            (SELECT count(*) FROM performance_nav_versions WHERE account_id=$1 AND is_current AND version=$2)`, id, versions).Scan(&n, &v, &pairs, &current); err != nil {
			t.Fatal(err)
		}
		if n != costs || v != versions || pairs != versions || current != min(1, versions) {
			t.Fatalf("costs=%d versions=%d pairs=%d current=%d", n, v, pairs, current)
		}
	}
	prepare("900001", 1000)
	prepare("900002", 100000)
	blocked, err := run("900002")
	if err != nil || !performanceCostPublishable(blocked.Cost.Status) || blocked.NAV.Status != "blocked" || blocked.NAV.Persisted || blocked.Cost.Persisted {
		t.Fatalf("blocked: %v cost=%s nav=%s flags=%v", err, blocked.Cost.Status, blocked.NAV.Status, blocked.NAV.QualityFlags)
	}
	check("900002", 0, 0)
	exec(`CREATE FUNCTION reject_later_cost() RETURNS trigger LANGUAGE plpgsql AS $$
        BEGIN RAISE EXCEPTION 'fixture second cost'; END $$;
        CREATE TRIGGER reject_later BEFORE INSERT ON performance_position_cost_states
        FOR EACH ROW WHEN (NEW.symbol='600002') EXECUTE FUNCTION reject_later_cost()`)
	if _, err := run("900001"); err == nil || !strings.Contains(err.Error(), "fixture second cost") {
		t.Fatalf("second row error: %v", err)
	}
	check("900001", 0, 0)
	exec("DROP TRIGGER reject_later ON performance_position_cost_states")
	first, err := run("900001")
	if err != nil || first.NAV.Publication != "created" || !first.NAV.Persisted || !first.Cost.Persisted || len(first.Cost.Positions) != 2 {
		t.Fatalf("initial publication: %v, %v %v", err, first.Cost.QualityFlags, first.NAV.QualityFlags)
	}
	check("900001", 2, 1)
	again, err := run("900001")
	if err != nil || again.NAV.Publication != "reused" || !again.Cost.Persisted || !first.Cost.Positions[0].UpdatedAt.Equal(again.Cost.Positions[0].UpdatedAt) {
		t.Fatalf("replay: %v %s", err, again.NAV.Publication)
	}
	check("900001", 2, 1)
	m.close = 11
	// Both NAV and cost rows were staged successfully. Fail the outer commit,
	// not an individual statement, and require the previous version to survive.
	exec(`CREATE CONSTRAINT TRIGGER reject_commit AFTER UPDATE ON performance_position_cost_states
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_later_cost()`)
	if _, err := run("900001"); err == nil || !strings.Contains(err.Error(), "commit performance day") {
		t.Fatalf("commit error: %v", err)
	}
	check("900001", 2, 1)
	stored, err := repo.ListPositionCostStates(ctx, ledger.PositionCostStateQuery{AccountID: "900001", TradeDate: day})
	if err != nil || len(stored) != 2 || stored[0].ClosePrice != 10 || stored[1].ClosePrice != 10 {
		t.Fatalf("previous costs changed on failure: %v", err)
	}
	exec("DROP TRIGGER reject_commit ON performance_position_cost_states")
	revised, err := run("900001")
	if err != nil || revised.NAV.Publication != "created" || revised.Cost.Positions[0].ClosePrice != 11 {
		t.Fatalf("revision: %v %s %v", err, revised.NAV.Publication, revised.NAV.QualityFlags)
	}
	check("900001", 2, 2)
	compare := func(id string) *performanceComparison {
		t.Helper()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		opts := options
		opts.Store = ledger.NewRepository(tx)
		service, err := performance.New(opts)
		if err != nil {
			t.Fatal(err)
		}
		item := performanceRebuildItem{AccountID: id, TradeDate: day}
		if err := calculatePerformanceDay(ctx, service, &item, false); err != nil {
			t.Fatal(err)
		}
		result, err := compareStoredPerformance(ctx, tx, item)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	same := compare("900001")
	if same.Current.Version != 2 || same.Reconciliation.ID != revised.NAV.Reconciliation.ReconciliationID ||
		len(same.CostChanges)+len(same.ChangedNAVFields)+len(same.Flags) != 0 {
		t.Fatalf("replayed preview not matched to second version: %+v", same)
	}
	exec("UPDATE performance_position_cost_states SET close_total_cost=123 WHERE account_id='900001' AND symbol='600001'")
	if _, err := run("900001"); !errors.Is(err, ledger.ErrNAVConflict) {
		t.Fatalf("replay cost mismatch: %v", err)
	}
	check("900001", 2, 2)
	prepare("900003", 1000)
	orphan := first.Cost.Positions[0]
	orphan.AccountID = "900003"
	if _, err := repo.UpsertPositionCostState(ctx, orphan); err != nil {
		t.Fatal(err)
	}
	if _, err := run("900003"); !errors.Is(err, ledger.ErrNAVConflict) {
		t.Fatalf("legacy orphan: %v", err)
	}
	check("900003", 1, 0)
	prepare("900004", 1000)
	if _, err := run("900004"); err != nil {
		t.Fatal(err)
	}
	later := first.Cost.Positions[0]
	later.AccountID, later.TradeDate = "900004", "2026-10-12"
	if _, err := repo.UpsertPositionCostState(ctx, later); err != nil {
		t.Fatal(err)
	}
	m.close = 12
	changed := compare("900004")
	if len(changed.CostChanges) != 2 || !changed.LaterDays || !slices.Contains(changed.Flags, "later_days_require_cost_review") {
		t.Fatalf("missed later row conflict: %+v", changed)
	}
	if _, err := run("900004"); !errors.Is(err, ledger.ErrNAVConflict) {
		t.Fatalf("changed historical cost under a later day: %v", err)
	}
	check("900004", 3, 1)
	check("900001", 2, 2)

	// A cash correction can alter the NAV chain without touching a single
	// position cost. The later day below deliberately has no costs.
	prepare("900005", 1000)
	base, err := run("900005")
	if err != nil || !base.NAV.Persisted {
		t.Fatalf("seed cash case: %v", err)
	}
	next := base.NAV.NAV
	next.TradeDate = "2026-10-12"
	next.PerformanceNAVPK = 0
	if _, err := repo.UpsertPerformanceNAV(ctx, next); err != nil {
		t.Fatal(err)
	}
	replay, err := run("900005")
	if err != nil || replay.NAV.Publication != "reused" {
		t.Fatalf("historical idempotent replay: %v", err)
	}
	prepare("900005", 1001)
	cash := compare("900005")
	if len(cash.CostChanges) != 0 || !cash.LaterDays || !slices.Contains(cash.ChangedNAVFields, "cumulative_nav") ||
		!slices.Contains(cash.Flags, "later_days_require_nav_review") {
		t.Fatalf("expected a NAV-only difference: %+v", cash)
	}
	if result, err := run("900005"); !errors.Is(err, ledger.ErrNAVConflict) {
		t.Fatalf("changed historical NAV under a later day: %v publication=%q cumulative=%v -> %v",
			err, result.NAV.Publication, base.NAV.NAV.CumulativeNAV, result.NAV.NAV.CumulativeNAV)
	}
	unchanged := compare("900005")
	if unchanged.Current.PerformanceNAVPK != base.NAV.NAV.PerformanceNAVPK || unchanged.Reconciliation.ID != base.NAV.Reconciliation.ReconciliationID {
		t.Fatal("rejected historical change replaced NAV or reconciliation")
	}
	// A metadata-only revision must still go through the original cost guard.
	prepare("900005", 1000)
	exec("UPDATE performance_nav_versions SET source='fixture.old' WHERE account_id='900005' AND trade_date='2026-10-09'")
	exec("UPDATE performance_position_cost_states SET buy_fee=1 WHERE account_id='900005' AND symbol='600001'")
	if _, err := run("900005"); !errors.Is(err, ledger.ErrNAVConflict) || !strings.Contains(err.Error(), "cost review") {
		t.Fatalf("unchanged NAV bypassed historical cost check: %v", err)
	}
	exec("UPDATE performance_position_cost_states SET buy_fee=0 WHERE account_id='900005' AND symbol='600001'")
	metadata, err := run("900005")
	if err != nil || metadata.NAV.Publication != "created" || metadata.NAV.NAV.CumulativeNAV != base.NAV.NAV.CumulativeNAV {
		t.Fatalf("metadata-only revision: %v publication=%q", err, metadata.NAV.Publication)
	}

	// No stored cost positions, including a new empty account day, must not
	// disable the guard when a later NAV has already been published.
	prepare("900006", 1000)
	exec("DELETE FROM position_snapshots WHERE account_id='900006'")
	next.AccountID = "900006"
	if _, err := repo.UpsertPerformanceNAV(ctx, next); err != nil {
		t.Fatal(err)
	}
	if _, err := run("900006"); !errors.Is(err, ledger.ErrNAVConflict) || !strings.Contains(err.Error(), "NAV review") {
		t.Fatalf("new historical day with no cost rows: %v", err)
	}
	if got := compare("900006"); got.Current != nil || got.StoredRows != 0 || got.PreviewRows != 0 {
		t.Fatalf("new historical day unexpectedly present: %+v", got)
	}
}
