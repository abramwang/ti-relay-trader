package accountbaseline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
)

func openOtherRoute(t *testing.T, f receiptSourceFixture, gateway, role string) ledger.LedgerStreamHandle {
	t.Helper()
	b := f.handle.Binding()
	b.GatewayID, b.Role, b.SourceID, b.ServerRunID = gateway, role, "other-synthetic-source", strings.Repeat("b", 40)
	h, err := f.capture.Open(f.ctx, b, "0-0")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func archiveRouteReceipt(t *testing.T, f receiptSourceFixture, h ledger.LedgerStreamHandle, id, origin, body string) {
	t.Helper()
	st, err := f.capture.Status(f.ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(ctx context.Context, repo *ledger.Repository, entries []ledger.LedgerStreamInput) (json.RawMessage, error) {
		for _, entry := range entries {
			err := repo.ArchiveRawStreamMessage(ctx, ledger.RawStreamMessage{StreamRef: ledger.StreamRef{Key: h.Stream(), ID: entry.EntryID},
				SourceRef: ledger.SourceRef{OriginMessageID: origin}, Direction: "out", Role: h.Binding().Role, AccountID: f.scope.AccountID,
				Body: json.RawMessage(entry.Body), BodyText: strings.TrimSpace(string(entry.Body)), ReceivedAt: time.Now().UTC()})
			if err != nil {
				return nil, err
			}
		}
		return json.RawMessage(`{"synthetic_only":true,"archive_only":true}`), nil
	}
	r, err := f.capture.Record(f.ctx, h, "archive-"+id, st.Cursor, json.RawMessage(`{"synthetic_only":true}`), []ledger.LedgerStreamInput{{EntryID: id, Body: []byte(body)}}, "", apply)
	if err != nil || r.Outcome != "applied" {
		t.Fatal(r, err)
	}
}

func TestCurrentAccountBaselineOtherRoutesInventory(t *testing.T) {
	f := newReceiptSourceFixture(t, "success")
	outputRevisionMigration(t, f, "up")
	var handles []ledger.LedgerStreamHandle
	for _, gateway := range []string{"old-a", "old-b"} {
		for _, role := range []string{"reply", "event", "dlq"} {
			handles = append(handles, openOtherRoute(t, f, gateway, role))
		}
	}
	before, _ := f.assemble(t, "before-old-output")
	m, err := f.store.PublishCandidate(f.ctx, before)
	if err != nil {
		t.Fatal(err)
	}
	page, err := f.store.Page(f.ctx, f.scope, m.BaselineID, "positions", "", 500)
	if err != nil {
		t.Fatal(err)
	}
	originals := map[string]string{}
	for i, h := range handles {
		kind := map[string]string{"reply": "reply", "event": "order.event", "dlq": "deadletter"}[h.Binding().Role]
		o := commandOutput(t, fmt.Sprint(i%3), "unknown-parent", kind, "accepted", "external-order")
		mutate(t, &o.Archive, func(w map[string]any) {
			w["routing"].(map[string]any)["gateway_id"] = h.Binding().GatewayID
			w["counter_session_id"] = "old-observation-session"
			w["produced_at"] = time.Now().UTC()
		})
		body := " \n" + o.Archive.Body + "\n"
		originals[h.Stream()] = body
		archiveRouteReceipt(t, f, h, "100-0", "", body)
	}
	c, src := f.assemble(t, "other-outputs")
	if len(c.SourceHealth.OutputInventory) != 9 || len(c.SourceHealth.Receipts) != 10 || len(src.TradeCommands.Outputs) != 6 {
		t.Fatal("missing registered routes", c.SourceHealth, len(src.TradeCommands.Outputs))
	}
	for _, p := range reports(t, c) {
		if !p.ProjectionValid || !p.RetainedPagesReceipted {
			t.Fatal("old route contaminated current query", p)
		}
	}
	for _, o := range outputObservations(t, c) {
		if o.OriginalBody != originals[o.Evidence.Stream] || !o.ReceiptLinked || o.Evidence.Receipt.ArchiveMatch != "legacy_trimmed" ||
			o.Association != "unverified" || strings.Contains(strings.Join(o.Flags, ","), "output_identity_conflict") ||
			!strings.Contains(strings.Join(o.Flags, ","), "output_other_registered_route") {
			t.Fatal("physical routes mixed or orphan promoted", o)
		}
	}
	if len(c.Resources["positions"]) != 501 || len(c.Resources["fills"]) != 0 || c.Scope != f.scope || c.SourceHealth.ContinuityVerified {
		t.Fatal("other route became current economic scope")
	}
	v, err := f.store.CheckValidity(f.ctx, "test", f.scope, m.BaselineID)
	if err != nil || v.Status != "invalidated" {
		t.Fatal("late old output did not invalidate", v, err)
	}
	fixed, err := f.store.Page(f.ctx, f.scope, m.BaselineID, "positions", "", 500)
	if err != nil || fixed.PageSHA256 != page.PageSHA256 {
		t.Fatal("fixed page changed", err)
	}
	// Reading again with the same observation timestamp is stable in row ordering.
	again, err := Assemble(src, "other-outputs", f.start)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(c.Resources["commands"])
	b, _ := json.Marshal(again.Resources["commands"])
	if !bytes.Equal(a, b) {
		t.Fatal("unstable output ordering")
	}
}

func TestCurrentAccountBaselineOtherRoutesUnarchived(t *testing.T) {
	for _, fault := range []string{"failed", "binding", "protection", "corrupt"} {
		t.Run(fault, func(t *testing.T) {
			f := newReceiptSourceFixture(t, "success")
			h := openOtherRoute(t, f, "old", "dlq")
			body := []byte{0xff, 0, 0xfe}
			if _, err := f.capture.Record(f.ctx, h, "missing", "0-0", json.RawMessage(`{}`), []ledger.LedgerStreamInput{{EntryID: "100-0", Body: body}}, "synthetic_failure", nil); err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "binding":
				_, err := f.db.ExecContext(f.ctx, `UPDATE ledger_stream_receivers SET binding=jsonb_set(binding,'{account_id}','"wrong"') WHERE stream_key=$1`, h.Stream())
				if err != nil {
					t.Fatal(err)
				}
			case "protection":
				if _, err := f.db.ExecContext(f.ctx, `ALTER TABLE ledger_stream_read_entries DISABLE TRIGGER ledger_read_entries_immutable`); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				if _, err := f.db.ExecContext(f.ctx, `UPDATE ledger_stream_receivers SET entry_count=entry_count+1 WHERE stream_key=$1`, h.Stream()); err != nil {
					t.Fatal(err)
				}
			}
			src, err := f.store.ReadSources(f.ctx, "test", f.scope, f.ids)
			if fault == "corrupt" {
				if !errors.Is(err, ledger.ErrCurrentBaselineCorrupt) {
					t.Fatal("inconsistent old receipt accepted", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			c, err := Assemble(src, "old-raw", f.start)
			if err != nil {
				t.Fatal(err)
			}
			obs := unarchivedObservations(t, c)
			if fault == "failed" {
				if len(obs) != 1 || !bytes.Equal(obs[0].Evidence.Body, body) || obs[0].Evidence.Stream != h.Stream() ||
					!strings.Contains(strings.Join(obs[0].Flags, ","), "output_other_registered_route") {
					t.Fatal("old raw bytes lost", obs)
				}
			} else if len(obs) != 0 {
				t.Fatal("untrusted receipt used", obs)
			}
			for _, inv := range c.SourceHealth.OutputInventory {
				if inv.Stream == h.Stream() && fault != "failed" && (inv.ReceiptObservations != nil || inv.ReceiptStatus == "retained_enumerated") {
					t.Fatal("missing proof reported as empty", inv)
				}
			}
		})
	}
}

func TestCurrentAccountBaselineOtherRoutesScope(t *testing.T) {
	f := newReceiptSourceFixture(t, "success")
	old := openOtherRoute(t, f, "old-hb-only", "hb")
	for _, b := range []ledger.LedgerStreamBinding{
		{Environment: "production", AccountID: f.scope.AccountID, BrokerID: "huaxin", GatewayID: "foreign-env", Role: "event", SourceID: "synthetic", ServerRunID: strings.Repeat("c", 40)},
		{Environment: "test", AccountID: "other-account", BrokerID: "huaxin", GatewayID: "foreign-account", Role: "event", SourceID: "synthetic", ServerRunID: strings.Repeat("c", 40)},
	} {
		if _, err := f.capture.Open(f.ctx, b, "0-0"); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{strings.TrimSuffix(old.Stream(), ":hb") + ":event", "relay:test:v1:huaxin:unregistered:event", "relay:prod:v1:huaxin:foreign-env:event", "relay:test:v1:huaxin:foreign-account:event"} {
		if _, err := f.db.ExecContext(f.ctx, `INSERT INTO raw_stream_messages(stream_key,stream_id,direction,stream_role,account_id,body,body_text) VALUES($1,'101-0','out','event','wrong-index','{}','{}')`, key); err != nil {
			t.Fatal(err)
		}
	}
	// An old ready heartbeat must never fill in the current missing heartbeat.
	archiveRouteReceipt(t, f, old, "100-0", "", `{"protocol":"relay.stream.v1","message_type":"heartbeat","broker_ready":true}`)
	c, src := f.assemble(t, "scope")
	if len(c.SourceHealth.OutputInventory) != 6 || len(src.TradeCommands.Outputs) != 1 || c.SourceHealth.Heartbeat != nil {
		t.Fatal("foreign/old readiness mixed into current scope", c.SourceHealth)
	}
	for _, inv := range c.SourceHealth.OutputInventory {
		if inv.OtherRoute && (inv.ReceiptStatus != "unavailable" || inv.ReceiptObservations != nil) {
			t.Fatal("unregistered role reported as empty", inv)
		}
	}
}

func TestCurrentAccountBaselineOtherRoutesLimit(t *testing.T) {
	f := newReceiptSourceFixture(t, "success")
	for i := 0; i < 32; i++ {
		openOtherRoute(t, f, fmt.Sprintf("old-%02d", i), "event")
	}
	if _, err := f.store.ReadSources(f.ctx, "test", f.scope, f.ids); !errors.Is(err, ledger.ErrCurrentBaselineLimit) {
		t.Fatal("route inventory silently truncated", err)
	}
}

func TestCurrentAccountBaselineOtherRoutesSharedBudget(t *testing.T) {
	f := newReceiptSourceFixture(t, "success")
	a := openOtherRoute(t, f, "old-a", "event")
	b := openOtherRoute(t, f, "old-b", "event")
	if _, err := f.db.ExecContext(f.ctx, `UPDATE ledger_stream_receivers SET entry_count=60000 WHERE stream_key IN ($1,$2)`, a.Stream(), b.Stream()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ReadSources(f.ctx, "test", f.scope, f.ids); !errors.Is(err, ledger.ErrCurrentBaselineLimit) {
		t.Fatal("per-route counts bypassed aggregate budget", err)
	}
}

func TestCurrentAccountBaselineOtherRoutesQueryIsolation(t *testing.T) {
	f := newReceiptSourceFixture(t, "success")
	h := openOtherRoute(t, f, "old", "reply")
	_, src := f.assemble(t, "before-wrong-query")
	r := src.Queries["positions"].Replies[0]
	r.Receipt = nil
	mutate(t, &r, func(w map[string]any) {
		w["routing"].(map[string]any)["gateway_id"] = "old"
		w["message_id"] = "old-query-reply"
	})
	archiveRouteReceipt(t, f, h, "100-0", f.ids["positions"], r.Body)
	c, src := f.assemble(t, "wrong-query-route")
	for _, p := range reports(t, c) {
		if p.Resource == "positions" && (p.ProjectionValid || p.RetainedPagesReceipted || p.TerminalSequenceValid) {
			t.Fatal("old query completed new route", p)
		}
		if p.Resource == "asset" && !p.ProjectionValid {
			t.Fatal("unrelated query damaged", p)
		}
	}
	found := false
	for _, reply := range src.Queries["positions"].Replies {
		if reply.Stream == h.Stream() {
			found = true
			if reply.Body != strings.TrimSpace(r.Body) || reply.Receipt == nil || reply.Receipt.Status != "scope_mismatch" {
				t.Fatal("wrong-route evidence lost or trusted", reply)
			}
		}
	}
	if !found {
		t.Fatal("wrong-route query evidence dropped")
	}
}

func TestCurrentAccountBaselineOtherRoutesCommandAssociation(t *testing.T) {
	f := newReceiptSourceFixture(t, "success")
	h := openOtherRoute(t, f, "old-gateway", "reply")
	journal, err := ledger.NewRepository(f.db).SecuritiesCommandStore("postgres")
	if err != nil {
		t.Fatal(err)
	}
	in := registrationIntent(t, "old-command")
	in.StreamKey = strings.TrimSuffix(h.Stream(), ":reply") + ":cmd.trade"
	r, _, err := journal.Register(f.ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err = journal.Claim(f.ctx, r); err != nil {
		t.Fatal(err)
	}
	o := commandOutput(t, "old-reply", in.MessageID, "reply", "accepted", "registered-gw")
	mutate(t, &o.Archive, func(w map[string]any) { w["produced_at"] = time.Now().UTC() })
	body := " \n" + o.Archive.Body + "\n"
	archiveRouteReceipt(t, f, h, "100-0", in.MessageID, body)
	c, src := f.assemble(t, "old-command-output")
	if len(src.TradeCommands.Outputs) != 1 {
		t.Fatal("lost or duplicated old registered output", src.TradeCommands.Outputs)
	}
	for _, observed := range outputObservations(t, c) {
		if !observed.ReceiptLinked || observed.Association != "matched_target" || observed.OriginalBody != body ||
			len(observed.CommandRecordIDs) != 1 || observed.CommandRecordIDs[0] != "command-registration:"+r.ID ||
			!strings.Contains(strings.Join(observed.Flags, ","), "output_other_registered_route") {
			t.Fatal("old command association lost", observed)
		}
	}
	unchanged, err := journal.Get(f.ctx, r.AccountID, r.Action, r.IdempotencyKey)
	if err != nil || unchanged.State != "dispatch_unknown" {
		t.Fatal("old receipt cleared unknown execution", unchanged, err)
	}
}
