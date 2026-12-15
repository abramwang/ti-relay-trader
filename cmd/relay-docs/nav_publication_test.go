package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/performance"
	"ti-relay-trader/internal/trading"
)

func TestNAVPublicationIsolated(t *testing.T) {
	_, db := profilePG(t, isolatedPGConfig(t), "nav_atomic")
	ctx := t.Context()
	repo := ledger.NewRepository(db)
	const id, day = "900001", "2026-10-09"
	if err := repo.UpsertAccount(ctx, trading.Account{AccountID: id, BrokerID: "huaxin"}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"open", "close"} {
		asset := trading.Asset{AccountID: id, NetAsset: 100, CashTotal: 100, CashAvailable: 100}
		if err := repo.UpsertAssetSnapshotForDate(ctx, asset, day, kind, "fixture", nil, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repo.UpsertPerformanceInception(ctx, ledger.PerformanceInception{AccountID: id, InceptionDate: day, OpeningCash: 100, Status: "confirmed", CleanStart: true}); err != nil {
		t.Fatal(err)
	}
	calculate := func(formula string) (performance.EconomicNAVResult, error) {
		s, err := performance.New(performance.Options{Store: repo, FormulaVersion: formula})
		if err != nil {
			return performance.EconomicNAVResult{}, err
		}
		return s.CalculateEconomicNAV(ctx, id, day, performance.EconomicNAVOptions{Persist: true, PublishableOnly: true})
	}
	check := func(version int, status string) {
		t.Helper()
		var total, active, linked int
		err := db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE n.is_current AND n.version=$1 AND n.status=$2),
			count(r.reconciliation_id) FROM performance_nav_versions n LEFT JOIN performance_nav_reconciliations r
			ON (n.performance_nav_pk,n.account_id,n.trade_date)=(r.performance_nav_pk,r.account_id,r.trade_date)`, version, status).Scan(&total, &active, &linked)
		if err != nil || total != version || active != 1 || linked != total {
			t.Fatalf("NAVs=%d active=%d pairs=%d err=%v", total, active, linked, err)
		}
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	type outcome struct {
		pair ledger.NAVPair
		err  error
	}
	s, err := performance.New(performance.Options{Store: repo})
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := s.CalculateEconomicNAV(ctx, id, day, performance.EconomicNAVOptions{Persist: true, PublishableOnly: true, Status: "blocked"})
	if err != nil || blocked.Persisted || blocked.Status != "blocked" || blocked.Publication != "" {
		t.Fatalf("blocked publication: %v %+v", err, blocked)
	}
	// There is no current version to SELECT FOR UPDATE on the first day.
	publications := make(chan outcome, 4)
	for range cap(publications) {
		go func() {
			res, err := calculate("fixture.v1")
			if err == nil && !res.Persisted {
				err = errors.New("not persisted")
			}
			publications <- outcome{ledger.NAVPair{NAV: res.NAV, Reconciliation: res.Reconciliation, Reused: res.Publication == "reused"}, err}
		}()
	}
	var first ledger.NAVPair
	var reused int
	for range cap(publications) {
		out := <-publications
		if out.pair.Reused {
			reused++
		}
		if out.err != nil || out.pair.NAV.Status != "provisional" || out.pair.NAV.PerformanceNAVPK != out.pair.Reconciliation.PerformanceNAVPK ||
			(first.NAV.Version != 0 && first.NAV.PerformanceNAVPK != out.pair.NAV.PerformanceNAVPK) {
			t.Errorf("first publication: %v %+v", out.err, out.pair)
		}
		first = out.pair
	}
	dup, err := calculate("fixture.v1")
	if err != nil || !dup.Persisted || dup.Publication != "reused" || reused != 3 || dup.NAV.PerformanceNAVPK != first.NAV.PerformanceNAVPK || dup.Reconciliation.ReconciliationID != first.Reconciliation.ReconciliationID {
		t.Fatalf("duplicate: %v %+v", err, dup)
	}
	check(1, "provisional")
	exec(`CREATE FUNCTION refuse_nav_reconciliation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'fixture second write failed'; END $$;
		CREATE TRIGGER reject_second BEFORE INSERT OR UPDATE ON performance_nav_reconciliations
		FOR EACH ROW EXECUTE FUNCTION refuse_nav_reconciliation()`)
	failed, err := calculate("fixture.v2")
	if err == nil || !strings.Contains(err.Error(), "fixture second write failed") || failed.Persisted {
		t.Fatalf("failed rebuild: %v", err)
	}
	check(1, "provisional")
	review := performance.NAVReconciliationReviewOptions{Action: "confirm", Operator: "fixture"}
	if result, err := s.ReviewNAVReconciliation(ctx, id, day, review); err == nil || !strings.Contains(err.Error(), "fixture second write failed") || result.Persisted {
		t.Fatalf("failed review: %v", err)
	}
	check(1, "provisional")
	exec("DROP TRIGGER reject_second ON performance_nav_reconciliations")
	proposal := func(version int, formula string) ledger.NAVPair {
		p := ledger.NAVPair{NAV: first.NAV, Reconciliation: first.Reconciliation}
		p.NAV.PerformanceNAVPK, p.Reconciliation.PerformanceNAVPK = 0, 0
		p.NAV.Version, p.NAV.FormulaVersion = version, formula
		p.Reconciliation.ReconciliationID = fmt.Sprintf("nav-recon-%s-20261009-v%d", id, version)
		return p
	}
	// A non-SQL failure does not automatically abort an outer transaction.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	unencodable := proposal(2, "fixture.v2")
	unencodable.Reconciliation.Details = map[string]any{"bad": make(chan int)}
	if _, err := ledger.NewRepository(tx).CommitNAV(ctx, ledger.PublishNAV, first, unencodable); err == nil {
		t.Fatal("unencodable details accepted")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	check(1, "provisional")
	// Concurrent callers calculated from the very same base. Equal requests
	// should converge, and a different result from that old base must fail.
	results := make(chan outcome, 8)
	start := make(chan struct{})
	for i := range cap(results) {
		go func() {
			<-start
			p, err := repo.CommitNAV(ctx, ledger.PublishNAV, first, proposal(2, fmt.Sprintf("fixture.v2.%d", i%2)))
			results <- outcome{p, err}
		}()
	}
	close(start)
	var winner ledger.NAVPair
	var conflicts int
	for range cap(results) {
		r := <-results
		if errors.Is(r.err, ledger.ErrNAVConflict) {
			conflicts++
			continue
		}
		if r.err != nil || (winner.NAV.Version != 0 && winner.NAV.PerformanceNAVPK != r.pair.NAV.PerformanceNAVPK) {
			t.Errorf("unexpected concurrent result: %v %+v", r.err, r.pair)
		}
		winner = r.pair
	}
	if conflicts != 4 || winner.NAV.Version != 2 {
		t.Fatalf("concurrent results: conflicts=%d winner=%+v", conflicts, winner)
	}
	check(2, "provisional")
	stale := ledger.NAVPair{NAV: first.NAV, Reconciliation: first.Reconciliation}
	stale.Reconciliation.ObservedTradeDate = "2026-10-12"
	if _, err := repo.CommitNAV(ctx, ledger.ObserveNAV, first, stale); !errors.Is(err, ledger.ErrNAVConflict) {
		t.Fatal("stale observation", err)
	}
	const observed = "2026-10-12"
	if err := repo.UpsertAssetSnapshotForDate(ctx, trading.Asset{AccountID: id, NetAsset: 100, CashTotal: 100, CashAvailable: 100}, observed, "open", "fixture", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	observe := performance.EconomicNAVReconcileOptions{Persist: true, ObservedTradeDate: observed}
	t1, err := s.ReconcileEconomicNAV(ctx, id, day, observe)
	if err != nil || !t1.Persisted || t1.Reconciliation.ObservedTradeDate != observed {
		t.Fatalf("T+1: %v %+v", err, t1)
	}
	if _, err := repo.CommitNAV(ctx, ledger.ReviewNAV, winner, winner); !errors.Is(err, ledger.ErrNAVConflict) {
		t.Fatal("stale review", err)
	}
	if _, err := repo.CommitNAV(ctx, ledger.PublishNAV, winner, proposal(3, "stale")); !errors.Is(err, ledger.ErrNAVConflict) {
		t.Fatal("T+1 observation lost", err)
	}
	updated, err := s.ReviewNAVReconciliation(ctx, id, day, review)
	if err != nil || !updated.Persisted || updated.Status != "confirmed" || updated.NAV.Status != "finalized" || updated.Reconciliation.ObservedTradeDate != observed {
		t.Fatalf("review: %v %+v", err, updated)
	}
	check(2, "finalized")
	if _, err := repo.CommitNAV(ctx, ledger.PublishNAV, ledger.NAVPair{NAV: t1.NAV, Reconciliation: t1.Reconciliation}, proposal(3, "stale")); !errors.Is(err, ledger.ErrNAVConflict) {
		t.Fatal("stale rebuild", err)
	}
	if _, err := s.ReconcileEconomicNAV(ctx, id, day, observe); !errors.Is(err, ledger.ErrNAVConflict) {
		t.Fatal("T+1 replaced review", err)
	}
	if _, err := calculate("fixture.v3"); !errors.Is(err, ledger.ErrNAVConflict) {
		t.Fatal("replaced confirmed version", err)
	}
	check(2, "finalized")
}
