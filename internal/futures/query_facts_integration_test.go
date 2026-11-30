package futures

import (
	"bytes"
	"errors"
	"testing"
)

func TestQueryFactsProjectionIsolation(t *testing.T) {
	for _, kind := range []string{"order", "fill", "asset"} {
		t.Run(kind, func(t *testing.T) {
			f := projectionReplyFixture(t, kind)
			_, _, raw := factFixture(t, kind)
			raw = boundReply(t, raw, f.c)
			id := f.append(t, raw)
			reader := &TerminalReader{db: f.db, reviews: map[int64]QueryRequestReview{}}
			checkView := func(persisted bool) {
				t.Helper()
				views, err := reader.queries(f.ctx, TerminalAccountConfig{Scope: f.c.Scope})
				if err != nil {
					t.Fatal(err)
				}
				for _, v := range views {
					if v.Action != f.c.Original.Action {
						continue
					}
					if v.State != "facts_ready" || v.Facts == nil || len(v.Facts.Items) != 1 || v.RowCount == nil || *v.RowCount != 1 || !v.ResponseValidated || v.ResponsePersisted != persisted || v.Reviewed || v.BusinessPublished || v.Assets != nil || v.Orders != nil || v.Fills != nil || v.Positions != nil {
						t.Fatal(v)
					}
					return
				}
				t.Fatal("missing isolated query view")
			}
			checkView(false)
			if page, err := f.p.Step(f.ctx, f.h, 32); err != nil || page.Delivered != 1 || page.Invalid != 0 {
				t.Fatal(page, err)
			}
			got := f.result(t)
			if got == nil || got.State != "facts_ready" || got.Facts == nil || got.Snapshot != nil || got.NativeAuditVerified || got.OrderStateChanged {
				t.Fatal(got)
			}
			assertCommandPending(t, f.db, f.c.CommandID, false)
			row, err := f.store.Record(f.ctx, f.h, id)
			if err != nil || row.State != "delivered" || row.BatchID.Valid || row.EventID.Valid || !bytes.Equal(row.Raw, raw) {
				t.Fatal(row, err)
			}
			checkView(true)
			f.p, _ = NewReplyProjector(f.store, f.c.Scope, f.target)
			f.append(t, raw)
			if page, err := f.p.Step(f.ctx, f.h, 32); err != nil || page.Delivered != 1 {
				t.Fatal(page, err)
			}
			if got := f.result(t); got.Facts == nil || len(got.Facts.Items) != 1 {
				t.Fatal("duplicate observations after restart", got)
			}
			for _, table := range []string{"futures_query_snapshots", "futures_trade_observations", "futures_test_query_reviews"} {
				if storedCount(t, f.db, table) != 0 {
					t.Fatal("facts promoted to business or independent audit", table)
				}
			}
		})
	}
}

func TestQueryFactsProjectionPaginationRestart(t *testing.T) {
	f := projectionReplyFixture(t, "order")
	_, _, raw := factFixture(t, "order")
	first, last := factTwoPages(t, boundReply(t, raw, f.c))
	f.append(t, last)
	if _, err := f.p.Step(f.ctx, f.h, 32); err != nil {
		t.Fatal(err)
	}
	if got := f.result(t); got.State != "collecting" || got.Facts != nil || got.Snapshot != nil {
		t.Fatal(got)
	}
	assertCommandPending(t, f.db, f.c.CommandID, true)
	cp, err := f.store.ReplyCheckpoint(f.ctx, f.h.config)
	if err != nil {
		t.Fatal(err)
	}
	f.h, err = f.store.OpenReplyCapture(f.ctx, f.h.config, cp, f.target)
	if err != nil {
		t.Fatal(err)
	}
	f.p, _ = NewReplyProjector(f.store, f.c.Scope, f.target)
	f.append(t, first)
	f.append(t, last)
	if page, err := f.p.Step(f.ctx, f.h, 32); err != nil || page.Delivered != 2 {
		t.Fatal(page, err)
	}
	if got := f.result(t); got.State != "facts_ready" || len(got.Facts.Items) != 2 {
		t.Fatal(got)
	}
	assertCommandPending(t, f.db, f.c.CommandID, false)
	f.append(t, editBody(t, last, func(m map[string]any) { m["message"] = "conflicting original body" }))
	if page, err := f.p.Step(f.ctx, f.h, 32); err != nil || page.Invalid != 1 {
		t.Fatal(page, err)
	}
	if got := f.result(t); got.State != "invalid" || got.Facts != nil || got.Snapshot != nil {
		t.Fatal(got)
	}
	assertCommandPending(t, f.db, f.c.CommandID, true)
}

func TestQueryFactsCannotPublishSnapshotOrTrade(t *testing.T) {
	for _, kind := range []string{"asset", "order", "fill"} {
		t.Run(kind, func(t *testing.T) {
			db, store, ctx := queryTestDB(t)
			command, target, raw := factFixture(t, kind)
			q, err := reportedQueryContext(command, target, raw)
			if err != nil {
				t.Fatal(err)
			}
			q.Command = nil
			registerQuery(t, store, ctx, "facts", q)
			result, err := store.Ingest(ctx, "facts", source("1-0"), raw, 0)
			if err != nil || result.State != BatchReady || result.Published {
				t.Fatal(result, err)
			}
			if _, err := store.Snapshot(ctx, "facts"); !errors.Is(err, ErrNoSnapshot) {
				t.Fatal(err)
			}
			if _, err := store.Current(ctx, q); !errors.Is(err, ErrNoSnapshot) {
				t.Fatal(err)
			}
			if _, err := store.ApplyTradeQuery(ctx, "facts"); err == nil {
				t.Fatal("isolated facts entered trade ledger")
			}
			if storedCount(t, db, "futures_query_snapshots") != 0 || storedCount(t, db, "futures_trade_observations") != 0 {
				t.Fatal("facts published to business tables")
			}
		})
	}
}

func TestQueryFactsDoNotReturnPreviousStandardSnapshot(t *testing.T) {
	_, store, ctx := queryTestDB(t)
	command, target, standard := resultQueryFixture(t, "asset")
	q, err := reportedQueryContext(command, target, standard)
	if err != nil {
		t.Fatal(err)
	}
	q.Command = nil
	registerQuery(t, store, ctx, "standard", q)
	if result, err := store.Ingest(ctx, "standard", source("1-0"), standard, 0); err != nil || !result.Published {
		t.Fatal(result, err)
	}
	if _, err := store.Current(ctx, q); err != nil {
		t.Fatal(err)
	}
	_, _, facts := factFixture(t, "asset")
	q.OriginMessageID = "next-facts-query"
	facts = editBody(t, facts, func(m map[string]any) { m["origin_message_id"] = q.OriginMessageID })
	registerQuery(t, store, ctx, "facts", q)
	if result, err := store.Ingest(ctx, "facts", source("2-0"), facts, 0); err != nil || result.State != BatchReady || result.Published {
		t.Fatal(result, err)
	}
	if _, err := store.Current(ctx, q); !errors.Is(err, ErrNoSnapshot) {
		t.Fatal("old funds replaced current unknown scope", err)
	}
	if _, err := store.Snapshot(ctx, "standard"); err != nil {
		t.Fatal("historical standard evidence was lost", err)
	}
}
