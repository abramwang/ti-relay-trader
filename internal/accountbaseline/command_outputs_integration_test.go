package accountbaseline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
)

func TestCurrentAccountBaselineCommandOutputReceipts(t *testing.T) {
	f := newReceiptSourceFixture(t, "success")
	repo := ledger.NewRepository(f.db)
	journal, err := repo.SecuritiesCommandStore("postgres")
	if err != nil {
		t.Fatal(err)
	}
	in := registrationIntent(t, "linked-command")
	in.StreamKey = strings.TrimSuffix(f.handle.Stream(), ":reply") + ":cmd.trade"
	r, _, err := journal.Register(f.ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err = journal.Claim(f.ctx, r); err != nil {
		t.Fatal(err)
	}
	// No publication/archive yet: a real response can precede local XADD proof.
	before, err := f.store.ReadSources(f.ctx, "test", f.scope, f.ids)
	if err != nil || len(before.TradeCommands.Archives) != 0 {
		t.Fatal(err)
	}
	old, err := Assemble(before, "before-output", f.start)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := f.store.PublishCandidate(f.ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Resources["commands"].TotalRows != 1 {
		t.Fatal(manifest.Resources)
	}

	for _, role := range []string{"reply", "event", "dlq"} {
		b := ledger.LedgerStreamBinding{Environment: "test", AccountID: f.scope.AccountID, BrokerID: f.scope.BrokerID, GatewayID: f.scope.GatewayID, Role: role, SourceID: "synthetic-transport", ServerRunID: strings.Repeat("a", 40)}
		h := f.handle
		if role != "reply" {
			h, err = f.capture.Open(f.ctx, b, "0-0")
			if err != nil {
				t.Fatal(err)
			}
		}
		kinds := []string{"reply"}
		if role == "event" {
			kinds = []string{"order.event", "fill.event"}
		}
		if role == "dlq" {
			kinds = []string{"deadletter"}
		}
		inputs := []ledger.LedgerStreamInput{}
		for i, kind := range kinds {
			o := commandOutput(t, fmt.Sprintf("linked-%s-%d", role, i), in.MessageID, kind, "accepted", "registered-gw")
			mutate(t, &o.Archive, func(w map[string]any) {
				w["routing"].(map[string]any)["gateway_id"] = f.scope.GatewayID
				w["produced_at"] = time.Now().UTC()
				if kind == "order.event" {
					p := w["payload"].(map[string]any)
					p["status"], p["gateway_status"] = "working", "working"
				}
				if kind == "deadletter" {
					w["payload"].(map[string]any)["reason_code"] = "SYNTHETIC_UNRESOLVED"
				}
			})
			inputs = append(inputs, ledger.LedgerStreamInput{EntryID: fmt.Sprintf("%d-0", 1000+i), Body: []byte(" \n" + o.Archive.Body + "\n")})
		}
		state, err := f.capture.Status(f.ctx, h)
		if err != nil {
			t.Fatal(err)
		}
		var applyError error
		apply := func(ctx context.Context, writer *ledger.Repository, rows []ledger.LedgerStreamInput) (json.RawMessage, error) {
			for _, row := range rows {
				result := redisstream.ProcessLedgerEntry(ctx, writer, h.Stream(), row.EntryID, map[string]any{"body": string(row.Body)})
				if result.LedgerErrors > 0 || result.ParseErrors > 0 || result.Archived != 1 {
					applyError = fmt.Errorf("synthetic processing: %+v", result)
					return nil, applyError
				}
			}
			return json.RawMessage(`{"synthetic_only":true}`), nil
		}
		result, recordErr := f.capture.Record(f.ctx, h, "command-output-"+role, state.Cursor, json.RawMessage(`{"synthetic_only":true}`), inputs, "", apply)
		if recordErr != nil || result.Outcome != "applied" {
			t.Fatalf("%s: %v; outcome=%s apply=%v report=%s", role, recordErr, result.Outcome, applyError, result.ApplicationReport)
		}
	}
	c, src := f.assemble(t, "with-outputs")
	if len(src.TradeCommands.Outputs) != 4 || len(src.TradeCommands.Archives) != 0 {
		t.Fatal("lost registration-only outputs", len(src.TradeCommands.Outputs))
	}
	obs := outputObservations(t, c)
	for _, item := range src.TradeCommands.Outputs {
		o := obs["command-output:"+item.Archive.ArchiveID]
		if !o.ReceiptLinked || o.Evidence.BodySource != "durable_receipt" || o.Evidence.Receipt.ArchiveMatch != "exact" ||
			o.Evidence.BodySHA256 != o.Evidence.ArchiveBodySHA256 || o.Evidence.BodySHA256 != digest([]byte(item.Archive.Body)) {
			t.Fatal(o)
		}
		if len(o.CommandRecordIDs) != 1 || o.CommandRecordIDs[0] != "command-registration:"+r.ID {
			t.Fatal(o)
		}
		if item.Archive.Role != "dlq" && o.Association != "matched_target" {
			t.Fatal("expected proven retained link", o)
		}
		if item.Archive.Role == "dlq" && o.Association != "unverified" {
			t.Fatal("DLQ promoted to business fact", o)
		}
	}
	unchanged, err := journal.Get(f.ctx, r.AccountID, r.Action, r.IdempotencyKey)
	if err != nil || unchanged.State != "dispatch_unknown" {
		t.Fatal("output changed journal responsibility", unchanged, err)
	}
	if len(c.Resources["fills"]) != 0 {
		t.Fatal("event added to query fills")
	}
	old.CollectionID = "stale-after-output"
	if _, err = f.store.PublishCandidate(f.ctx, old); !errors.Is(err, ledger.ErrCurrentBaselineStale) {
		t.Fatal("output did not invalidate old revision", err)
	}
	if err = journal.Complete(f.ctx, r, "900-0"); err != nil {
		t.Fatal(err)
	}
	c, src = f.assemble(t, "publication-and-output")
	for _, o := range outputObservations(t, c) {
		if len(o.CommandRecordIDs) != 2 {
			t.Fatal("archive/registration not linked non-additively", o)
		}
	}
	m, err := f.store.PublishCandidate(f.ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if m.Completeness != "partial" || m.ValidUntil != nil || m.Consistency.CoverageVerified {
		t.Fatal("correlation overstated", m)
	}
	page, err := f.store.Page(f.ctx, f.scope, m.BaselineID, "commands", "", 500)
	if err != nil || page.Count != 6 {
		t.Fatal(page, err)
	}
	oldPage, err := f.store.Page(f.ctx, f.scope, manifest.BaselineID, "commands", "", 500)
	if err != nil || oldPage.Count != 1 || !strings.Contains(string(oldPage.Items[0]), "dispatch_unknown") {
		t.Fatal("old publication changed", oldPage, err)
	}
	// Corrupt only the mutable archive: no fallback can turn it into new truth.
	output := src.TradeCommands.Outputs[0].Archive
	if _, err = f.db.ExecContext(f.ctx, `UPDATE raw_stream_messages SET body_text=replace(body_text,'accepted','failed') WHERE raw_message_pk=$1`, output.ArchiveID); err != nil {
		t.Fatal(err)
	}
	changed, _ := f.assemble(t, "tampered-archive")
	o := outputObservations(t, changed)["command-output:"+output.ArchiveID]
	if o.Association != "unverified" || o.ReceiptLinked || !strings.Contains(strings.Join(o.Flags, ","), "output_receipt_archive_mismatch") {
		t.Fatal("bad archive trusted", o)
	}
	again, err := f.store.Page(f.ctx, f.scope, m.BaselineID, "commands", "", 500)
	if err != nil || again.PageSHA256 != page.PageSHA256 {
		t.Fatal("fixed evidence mutated", err)
	}
}
