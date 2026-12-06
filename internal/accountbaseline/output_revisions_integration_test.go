package accountbaseline

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
)

func outputRevisionMigration(t *testing.T, f receiptSourceFixture, direction string) {
	t.Helper()
	raw, err := os.ReadFile("../../migrations/postgres/000064_account_baseline_output_revisions." + direction + ".sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(f.ctx, string(raw)); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestCurrentAccountBaselinePhysicalOutputInvalidation(t *testing.T) {
	for _, kind := range []string{"wrong_account", "missing_account", "wrong_role", "delete", "rewrite", "unknown_route", "route_table", "receipt_mapping", "move_route", "truncate"} {
		t.Run(kind, func(t *testing.T) {
			f := newReceiptSourceFixture(t, "success")
			outputRevisionMigration(t, f, "up")
			key := f.handle.Stream()
			if kind == "route_table" {
				key = "relay:test:v1:huaxin:registered:event"
				_, err := f.db.ExecContext(f.ctx, `INSERT INTO gateways(env,broker_id,gateway_id,stream_prefix) VALUES('test','huaxin','registered','relay:test:v1:huaxin:registered');
INSERT INTO account_gateway_routes(account_id,env,broker_id,gateway_id,stream_prefix) VALUES('00030484','test','huaxin','registered','relay:test:v1:huaxin:registered')`)
				if err != nil {
					t.Fatal(err)
				}
			}
			if kind == "receipt_mapping" {
				key = openInventoryStream(t, f, "event").Stream()
			}
			if kind == "unknown_route" {
				key = "relay:test:v1:huaxin:unregistered:event"
			}
			if kind == "delete" || kind == "rewrite" || kind == "move_route" {
				_, err := f.db.ExecContext(f.ctx, `INSERT INTO raw_stream_messages(stream_key,stream_id,direction,stream_role,account_id,body,body_text) VALUES($1,'100-0','out','hb','wrong','{}','{}')`, key)
				if err != nil {
					t.Fatal(err)
				}
			}
			c, _ := f.assemble(t, "before-output-change")
			if !c.SourceHealth.PhysicalOutputTrackingAvailable {
				t.Fatal("installed watcher not observed")
			}
			m, err := f.store.PublishCandidate(f.ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			page, err := f.store.Page(f.ctx, f.scope, m.BaselineID, "positions", "", 500)
			if err != nil {
				t.Fatal(err)
			}
			query := `INSERT INTO raw_stream_messages(stream_key,stream_id,direction,stream_role,account_id,body,body_text) VALUES($1,'101-0','out','event','wrong','{}','{}')`
			switch kind {
			case "missing_account":
				query = `INSERT INTO raw_stream_messages(stream_key,stream_id,direction,stream_role,body,body_text) VALUES($1,'101-0','out','event','{}','{}')`
			case "wrong_role":
				query = `INSERT INTO raw_stream_messages(stream_key,stream_id,direction,stream_role,account_id,body,body_text) VALUES($1,'101-0','out','hb','wrong','{}','{}')`
			case "delete":
				query = `DELETE FROM raw_stream_messages WHERE stream_key=$1 AND stream_id='100-0'`
			case "rewrite":
				query = `UPDATE raw_stream_messages SET body_text='changed' WHERE stream_key=$1 AND stream_id='100-0'`
			case "move_route":
				query = `UPDATE raw_stream_messages SET stream_key='relay:test:v1:huaxin:other:event' WHERE stream_key=$1 AND stream_id='100-0'`
			case "truncate":
				query = `TRUNCATE raw_stream_messages, stream_dlq_reviews`
			}
			if kind == "truncate" {
				_, err = f.db.ExecContext(f.ctx, query)
			} else {
				_, err = f.db.ExecContext(f.ctx, query, key)
			}
			if err != nil {
				t.Fatal(err)
			}
			v, err := f.store.CheckValidity(f.ctx, "test", f.scope, m.BaselineID)
			if err != nil || v.Status != "invalidated" {
				t.Fatal("physical change missed", v, err)
			}
			if kind == "unknown_route" && v.RevisionEvidence.UnscopedRevision == c.RevisionEvidence.UnscopedRevision {
				t.Fatal("unknown owner guessed")
			}
			c.CollectionID = "must-recollect"
			if _, err = f.store.PublishCandidate(f.ctx, c); !errors.Is(err, ledger.ErrCurrentBaselineStale) {
				t.Fatal("stale candidate published", err)
			}
			after, err := f.store.Page(f.ctx, f.scope, m.BaselineID, "positions", "", 500)
			if err != nil || after.PageSHA256 != page.PageSHA256 {
				t.Fatal("fixed page changed", err)
			}
		})
	}
}

func TestCurrentAccountBaselineReceiptOnlyInvalidation(t *testing.T) {
	for _, kind := range []string{"applied_without_archive", "read_failed", "application_failed", "empty_read_failed", "empty_success", "heartbeat"} {
		t.Run(kind, func(t *testing.T) {
			f := newReceiptSourceFixture(t, "success")
			outputRevisionMigration(t, f, "up")
			role := "event"
			if kind == "heartbeat" {
				role = "hb"
			}
			h := openInventoryStream(t, f, role)
			c, _ := f.assemble(t, "before-receipt")
			m, err := f.store.PublishCandidate(f.ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			inputs := []ledger.LedgerStreamInput{{EntryID: "101-0", Body: []byte(`{"synthetic_only":true}`)}}
			if strings.HasPrefix(kind, "empty_") {
				inputs = nil
			}
			readError := ""
			if kind == "read_failed" || kind == "empty_read_failed" {
				readError = "synthetic_failure"
			}
			apply := func(context.Context, *ledger.Repository, []ledger.LedgerStreamInput) (json.RawMessage, error) {
				if kind == "application_failed" {
					return json.RawMessage(`{}`), errors.New("synthetic failure")
				}
				return json.RawMessage(`{}`), nil
			}
			if _, err = f.capture.Record(f.ctx, h, "receipt-only", "0-0", json.RawMessage(`{}`), inputs, readError, apply); err != nil {
				t.Fatal(err)
			}
			v, err := f.store.CheckValidity(f.ctx, "test", f.scope, m.BaselineID)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "empty_success" || kind == "heartbeat" {
				if v.Status == "invalidated" || *v.RevisionEvidence != *c.RevisionEvidence {
					t.Fatal("empty/HB capture caused business revision", v)
				}
			} else if v.Status != "invalidated" {
				t.Fatal("unarchived receipt did not invalidate", v)
			}
		})
	}
}

func TestCurrentAccountBaselineOutputRevisionIsolation(t *testing.T) {
	f := newReceiptSourceFixture(t, "success")
	outputRevisionMigration(t, f, "up")
	_, err := f.db.ExecContext(f.ctx, `INSERT INTO accounts(account_id,broker_id) VALUES('other-account','huaxin');
INSERT INTO gateways(env,broker_id,gateway_id,stream_prefix) VALUES('test','huaxin','other','relay:test:v1:huaxin:other');
INSERT INTO account_gateway_routes(account_id,env,broker_id,gateway_id,stream_prefix) VALUES('other-account','test','huaxin','other','relay:test:v1:huaxin:other')`)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := f.assemble(t, "isolation")
	m, err := f.store.PublishCandidate(f.ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`INSERT INTO raw_stream_messages(stream_key,stream_id,direction,stream_role,account_id,body,body_text) VALUES('relay:test:v1:huaxin:other:event','101-0','out','event','other-account','{}','{}')`,
		`UPDATE raw_stream_messages SET body_text=body_text`,
	} {
		if _, err = f.db.ExecContext(f.ctx, query); err != nil {
			t.Fatal(err)
		}
		v, err := f.store.CheckValidity(f.ctx, "test", f.scope, m.BaselineID)
		if err != nil || v.RevisionEvidence == nil || *v.RevisionEvidence != *c.RevisionEvidence {
			t.Fatal("unrelated/no-op write changed revision", v, err)
		}
	}
}

func TestCurrentAccountBaselineOutputRevisionEntryOnly(t *testing.T) {
	f := newReceiptSourceFixture(t, "success")
	outputRevisionMigration(t, f, "up")
	c, _ := f.assemble(t, "before-entry")
	m, err := f.store.PublishCandidate(f.ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	// An unexpected writer adds a retained entry without updating its batch.
	// Do not repair the corrupt inventory, but do invalidate the old observation.
	_, err = f.db.ExecContext(f.ctx, `INSERT INTO ledger_stream_read_entries(stream_key,attempt_id,ordinal,entry_id,body,body_sha256)
SELECT stream_key,attempt_id,100000,'999-0',body,body_sha256 FROM ledger_stream_read_entries WHERE stream_key=$1 LIMIT 1`, f.handle.Stream())
	if err != nil {
		t.Fatal(err)
	}
	v, err := f.store.CheckValidity(f.ctx, "test", f.scope, m.BaselineID)
	if err != nil || v.Status != "invalidated" {
		t.Fatal("entry-only write missed", v, err)
	}
	if _, err = f.store.ReadSources(f.ctx, "test", f.scope, f.ids); !errors.Is(err, ledger.ErrCurrentBaselineCorrupt) {
		t.Fatal("inconsistent retained entry accepted", err)
	}
}

func TestCurrentAccountBaselineOutputRevisionGuardAndDowngrade(t *testing.T) {
	f := newReceiptSourceFixture(t, "success")
	old, _ := f.assemble(t, "legacy-read")
	if old.SourceHealth.PhysicalOutputTrackingAvailable {
		t.Fatal("missing migration trusted")
	}
	outputRevisionMigration(t, f, "up")
	if _, err := f.store.PublishCandidate(f.ctx, old); !errors.Is(err, ledger.ErrCurrentBaselineStale) {
		t.Fatal("install did not retire old observations", err)
	}
	c, _ := f.assemble(t, "tracked")
	m, err := f.store.PublishCandidate(f.ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"raw_stream_messages", "ledger_stream_read_entries", "ledger_stream_read_batches"} {
		trigger := "account_baseline_output_receipt_watch"
		if table == "raw_stream_messages" {
			trigger = "account_baseline_physical_output_watch"
		}
		if _, err = f.db.ExecContext(f.ctx, "ALTER TABLE "+table+" DISABLE TRIGGER "+trigger); err != nil {
			t.Fatal(err)
		}
		if _, err = f.store.ReadSources(f.ctx, "test", f.scope, f.ids); !errors.Is(err, ledger.ErrCurrentBaselineTracking) {
			t.Fatal("disabled tracker accepted", err)
		}
		c.CollectionID = "disabled-" + table
		if _, err = f.store.PublishCandidate(f.ctx, c); !errors.Is(err, ledger.ErrCurrentBaselineTracking) {
			t.Fatal(err)
		}
		v, err := f.store.CheckValidity(f.ctx, "test", f.scope, m.BaselineID)
		if err != nil || !strings.Contains(strings.Join(v.Reasons, ","), "revision_tracking_unavailable") {
			t.Fatal(v, err)
		}
		if _, err = f.db.ExecContext(f.ctx, "ALTER TABLE "+table+" ENABLE TRIGGER "+trigger); err != nil {
			t.Fatal(err)
		}
	}
	outputRevisionMigration(t, f, "down")
	v, err := f.store.CheckValidity(f.ctx, "test", f.scope, m.BaselineID)
	if err != nil || v.Status != "invalidated" || v.SourceHealth.PhysicalOutputTrackingAvailable {
		t.Fatal("downgrade revived baseline", v, err)
	}
	outputRevisionMigration(t, f, "up")
	v, err = f.store.CheckValidity(f.ctx, "test", f.scope, m.BaselineID)
	if err != nil || v.Status != "invalidated" {
		t.Fatal("reinstall revived baseline", v, err)
	}
}

func TestCurrentAccountBaselineOutputRevisionTransaction(t *testing.T) {
	f := newReceiptSourceFixture(t, "success")
	outputRevisionMigration(t, f, "up")
	c, _ := f.assemble(t, "original")
	m, err := f.store.PublishCandidate(f.ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	for _, commit := range []bool{false, true} {
		tx, err := f.db.BeginTx(f.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(f.ctx, `INSERT INTO raw_stream_messages(stream_key,stream_id,direction,stream_role,account_id,body,body_text) VALUES($1,'900-0','out','event','wrong','{}','{}')`, f.handle.Stream()); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		candidate := c
		candidate.CollectionID = "racing-rollback"
		if commit {
			candidate.CollectionID = "racing-commit"
		}
		done := make(chan error, 1)
		go func() { _, e := f.store.PublishCandidate(f.ctx, candidate); done <- e }()
		select {
		case e := <-done:
			tx.Rollback()
			t.Fatal("publication passed uncommitted output", e)
		case <-time.After(75 * time.Millisecond):
		}
		if commit {
			err = tx.Commit()
		} else {
			err = tx.Rollback()
		}
		if err != nil {
			t.Fatal(err)
		}
		err = <-done
		if commit && !errors.Is(err, ledger.ErrCurrentBaselineStale) || !commit && err != nil {
			t.Fatal("wrong publication outcome", err)
		}
	}
	// The original publication remains retrievable even after its revision changed.
	again, err := f.store.PublishCandidate(f.ctx, c)
	if err != nil || again.BaselineID != m.BaselineID {
		t.Fatal(again, err)
	}
}
