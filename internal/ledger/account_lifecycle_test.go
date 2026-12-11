package ledger

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func lifecycleFixture() AccountLifecycleEvent {
	return AccountLifecycleEvent{Environment: "test", EventID: "pause-1", AccountID: "a", EffectiveDate: "2026-12-08", Action: "trading_paused", Reason: "operator decision", EvidenceRef: "private decision archive", RecordedBy: "operator"}
}

func TestLifecycleDatePrecisionAndValidation(t *testing.T) {
	base := lifecycleFixture()
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"15:11", "15:11:32"} {
		e := base
		e.EffectiveTime = &v
		if err := e.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, change := range []func(*AccountLifecycleEvent){
		func(e *AccountLifecycleEvent) { e.Environment = "prod" },
		func(e *AccountLifecycleEvent) { e.Action = "clear_positions" },
		func(e *AccountLifecycleEvent) { e.EvidenceRef = "" },
		func(e *AccountLifecycleEvent) { e.EffectiveDate = "2026-02-30" },
		func(e *AccountLifecycleEvent) { v := "24:00"; e.EffectiveTime = &v },
		func(e *AccountLifecycleEvent) { v := ""; e.EffectiveTime = &v },
	} {
		e := base
		change(&e)
		if e.Validate() == nil {
			t.Fatalf("accepted %+v", e)
		}
	}
}

func TestLifecycleWriteCannotChangeAccountOrFinancialTables(t *testing.T) {
	x := &recordingExecutor{result: rowsAffectedResult(1)}
	r := NewRepository(x)
	if err := r.RecordAccountLifecycleEvent(context.Background(), lifecycleFixture()); err != nil {
		t.Fatal(err)
	}
	if len(x.queries) != 1 || strings.Contains(x.query, "UPDATE accounts") || strings.Contains(x.query, "performance_nav") {
		t.Fatal(x.queries)
	}
	if p, ok := x.args[4].(*string); !ok || p != nil {
		t.Fatalf("invented time %v", x.args[4])
	}
	x.result = rowsAffectedResult(0)
	if err := r.RecordAccountLifecycleEvent(context.Background(), lifecycleFixture()); !errors.Is(err, ErrLifecycleConflict) {
		t.Fatal(err)
	}
}

func TestLifecycleIsolatedSQL(t *testing.T) {
	dsn := os.Getenv("RELAY_LIFECYCLE_ISOLATED_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated PostgreSQL only")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// All tables are connection-local; even a supplied DB retains no fixture data.
	if _, err := tx.ExecContext(ctx, "CREATE TEMP TABLE accounts(account_id text primary key);INSERT INTO accounts VALUES ('a');SET LOCAL search_path=pg_temp"); err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile(filepath.Join("..", "..", "migrations", "postgres", "000069_account_lifecycle_events.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, strings.Replace(string(ddl), "CREATE TABLE account_lifecycle_events", "CREATE TEMP TABLE account_lifecycle_events", 1)); err != nil {
		t.Fatal(err)
	}
	r := NewRepository(tx)
	first := time.Date(2026, 12, 11, 7, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return first }
	e := lifecycleFixture()
	if err := r.RecordAccountLifecycleEvent(ctx, e); err != nil {
		t.Fatal(err)
	}
	r.now = func() time.Time { return first.Add(time.Hour) }
	if err := r.RecordAccountLifecycleEvent(ctx, e); err != nil {
		t.Fatal(err)
	}
	e.Reason = "different"
	if err := r.RecordAccountLifecycleEvent(ctx, e); !errors.Is(err, ErrLifecycleConflict) {
		t.Fatal(err)
	}
	rows, err := r.ListAccountLifecycleEvents(ctx, "test", "a")
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	if rows[0].Reason != "operator decision" || !rows[0].RecordedAt.Equal(first) || rows[0].EffectiveTime != nil {
		t.Fatal(rows)
	}
	rows, err = r.ListAccountLifecycleEvents(ctx, "production", "a")
	if err != nil || len(rows) != 0 {
		t.Fatalf("environment leak: %+v %v", rows, err)
	}
	e = lifecycleFixture()
	e.EventID = "resume-2"
	e.Action = "trading_resumed"
	v := "15:11"
	e.EffectiveTime = &v
	if err := r.RecordAccountLifecycleEvent(ctx, e); err != nil {
		t.Fatal(err)
	}
	rows, err = r.ListAccountLifecycleEvents(ctx, "test", "a")
	if err != nil || len(rows) != 2 || *rows[1].EffectiveTime != "15:11" {
		t.Fatalf("%+v %v", rows, err)
	}
}
