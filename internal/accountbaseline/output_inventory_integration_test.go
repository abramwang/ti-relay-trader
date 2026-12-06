package accountbaseline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"ti-relay-trader/internal/ledger"
)

func TestCurrentAccountBaselinePhysicalOutputInventory(t *testing.T) {
	f := newReceiptSourceFixture(t, "success")
	stream := strings.TrimSuffix(f.handle.Stream(), ":reply") + ":event"
	for i, fault := range []string{"orphan", "missing_origin", "wrong_origin", "wrong_account", "wrong_role", "malformed", "other_route"} {
		o := commandOutput(t, fmt.Sprint(i), "external-parent", "order.event", "working", "external-order")
		account, origin, role, key, body := f.scope.AccountID, "external-parent", "event", stream, o.Archive.Body
		switch fault {
		case "missing_origin":
			origin = ""
		case "wrong_origin":
			origin = "incorrect-index"
		case "wrong_account":
			account = "other-account"
		case "wrong_role":
			role = "hb"
		case "malformed":
			body = "{"
		case "other_route":
			key = "relay:test:v1:huaxin:other:event"
		}
		_, err := f.db.ExecContext(f.ctx, `INSERT INTO raw_stream_messages(stream_key,stream_id,direction,stream_role,account_id,origin_message_id,body,body_text,received_at)
VALUES($1,$2,'out',$3,$4,$5,'{}',$6,now())`, key, fmt.Sprintf("%d-0", 100+i), role, account, origin, body)
		if err != nil {
			t.Fatal(err)
		}
	}
	c, src := f.assemble(t, "physical-inventory")
	if len(src.TradeCommands.Outputs) != 6 || len(src.TradeCommands.Archives) != 0 {
		t.Fatal("physical inventory depended on command/account index", len(src.TradeCommands.Outputs))
	}
	if len(c.SourceHealth.OutputInventory) != 3 {
		t.Fatal(c.SourceHealth.OutputInventory)
	}
	if !strings.Contains(strings.Join(c.SourceHealth.Reasons, ","), "physical_output_archive_scope_mismatch") {
		t.Fatal("physical mismatch hidden from source health")
	}
	for _, inv := range c.SourceHealth.OutputInventory {
		if inv.Role == "event" && inv.ArchiveRows != 6 {
			t.Fatal(inv)
		}
		if inv.Role == "reply" && (inv.ArchiveRows != len(f.inputs) || inv.ReceiptObservations == nil || *inv.ReceiptObservations != len(f.inputs) || inv.ReceiptStatus != "retained_enumerated") {
			t.Fatal(inv)
		}
	}
	for _, o := range outputObservations(t, c) {
		if o.Association != "unverified" || len(o.Flags) == 0 {
			t.Fatal("unrelated output became a business fact", o)
		}
	}
	if len(c.Resources["fills"]) != 0 || len(c.Resources["positions"]) != 501 {
		t.Fatal("inventory changed economic query rows")
	}
	m, err := f.store.PublishCandidate(f.ctx, c)
	if err != nil || m.Completeness != "partial" || m.ValidUntil != nil {
		t.Fatal(m, err)
	}
	page, err := f.store.Page(f.ctx, f.scope, m.BaselineID, "commands", "", 500)
	if err != nil || page.Count != 6 {
		t.Fatal(page, err)
	}
}

func openInventoryStream(t *testing.T, f receiptSourceFixture, role string) ledger.LedgerStreamHandle {
	t.Helper()
	h, err := f.capture.Open(f.ctx, ledger.LedgerStreamBinding{Environment: "test", AccountID: f.scope.AccountID, BrokerID: f.scope.BrokerID, GatewayID: f.scope.GatewayID, Role: role, SourceID: "synthetic-transport", ServerRunID: strings.Repeat("a", 40)}, "0-0")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func unarchivedObservations(t *testing.T, c ledger.CurrentBaselineCandidate) []UnarchivedOutputObservation {
	t.Helper()
	result := []UnarchivedOutputObservation{}
	for _, row := range c.Resources["commands"] {
		var o UnarchivedOutputObservation
		if err := json.Unmarshal(row.Document, &o); err != nil {
			t.Fatal(err)
		}
		if o.Source != "durable_output_without_archive" {
			continue
		}
		if !o.ObservationOnly || o.QuantityAdditive || o.ExecutionVerified || o.ClosesResponsibility {
			t.Fatal(o)
		}
		result = append(result, o)
	}
	return result
}

func TestCurrentAccountBaselineUnarchivedOutputInventory(t *testing.T) {
	for _, mode := range []string{"application_failed", "read_failed", "applied_without_archive", "conflicting_retry"} {
		t.Run(mode, func(t *testing.T) {
			f := newReceiptSourceFixture(t, "success")
			before, _ := f.assemble(t, "before-missing")
			m, err := f.store.PublishCandidate(f.ctx, before)
			if err != nil {
				t.Fatal(err)
			}
			h := openInventoryStream(t, f, "event")
			body := []byte{'{', 0xff, 0x00, '}'}
			inputs := []ledger.LedgerStreamInput{{EntryID: "100-0", Body: body}}
			apply := func(context.Context, *ledger.Repository, []ledger.LedgerStreamInput) (json.RawMessage, error) {
				if mode == "application_failed" {
					return json.RawMessage(`{}`), errors.New("synthetic write failure")
				}
				return json.RawMessage(`{}`), nil
			}
			readError := ""
			if mode == "read_failed" || mode == "conflicting_retry" {
				readError = "synthetic_source_failure"
			}
			r, err := f.capture.Record(f.ctx, h, "first", "0-0", json.RawMessage(`{}`), inputs, readError, apply)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "application_failed" && r.Outcome != "application_failed" {
				t.Fatal(r)
			}
			if mode == "conflicting_retry" {
				if _, err = f.capture.Record(f.ctx, h, "second", "0-0", json.RawMessage(`{}`), []ledger.LedgerStreamInput{{EntryID: "100-0", Body: []byte("different original")}}, "", apply); err != nil {
					t.Fatal(err)
				}
			}
			c, src := f.assemble(t, mode)
			want := 1
			if mode == "conflicting_retry" {
				want = 2
			}
			if len(src.TradeCommands.UnarchivedOutputs) != want || len(src.TradeCommands.Outputs) != 0 {
				t.Fatal("missing/created archives", src.TradeCommands)
			}
			obs := unarchivedObservations(t, c)
			if len(obs) != want {
				t.Fatal(obs)
			}
			matched := false
			for _, o := range obs {
				if bytes.Equal(o.Evidence.Body, body) {
					matched = true
				}
				if o.Evidence.Receipt.BodySHA256 != digest(o.Evidence.Body) {
					t.Fatal("raw bytes changed")
				}
			}
			if !matched {
				t.Fatal("non UTF8 original lost")
			}
			for _, inv := range c.SourceHealth.OutputInventory {
				if inv.Role == "event" && (inv.ReceiptStatus != "retained_enumerated" || inv.UnarchivedObservations == nil || *inv.UnarchivedObservations != want || inv.ArchiveRows != 0) {
					t.Fatal(inv)
				}
			}
			if _, err = f.store.PublishCandidate(f.ctx, c); err != nil {
				t.Fatal(err)
			}
			old, err := f.store.Page(f.ctx, f.scope, m.BaselineID, "commands", "", 500)
			if err != nil || old.Count != 0 {
				t.Fatal("old page mutated", old, err)
			}
		})
	}
}

func TestCurrentAccountBaselineOutputInventoryIntegrity(t *testing.T) {
	for _, fault := range []string{"batch_count", "entry_count", "cursor", "bad_initial", "batch_gap", "body_hash", "disabled", "binding", "budget_count"} {
		t.Run(fault, func(t *testing.T) {
			f := newReceiptSourceFixture(t, "success")
			h := openInventoryStream(t, f, "dlq")
			_, err := f.capture.Record(f.ctx, h, "raw", "0-0", json.RawMessage(`{}`), []ledger.LedgerStreamInput{{EntryID: "100-0", Body: []byte("raw")}}, "synthetic_error", nil)
			if err != nil {
				t.Fatal(err)
			}
			query := ""
			switch fault {
			case "batch_count":
				query = `UPDATE ledger_stream_receivers SET batch_count=batch_count+1 WHERE stream_key=$1`
			case "entry_count":
				query = `UPDATE ledger_stream_receivers SET entry_count=entry_count+1 WHERE stream_key=$1`
			case "budget_count":
				query = `UPDATE ledger_stream_receivers SET entry_count=100001 WHERE stream_key=$1`
			case "cursor":
				query = `UPDATE ledger_stream_receivers SET cursor_id='200-0' WHERE stream_key=$1`
			case "bad_initial":
				query = `UPDATE ledger_stream_receivers SET initial_cursor='bad' WHERE stream_key=$1`
			case "binding":
				query = `UPDATE ledger_stream_receivers SET binding=jsonb_set(binding,'{account_id}','"other"') WHERE stream_key=$1`
			}
			if query != "" {
				_, err = f.db.ExecContext(f.ctx, query, h.Stream())
			} else {
				switch fault {
				case "batch_gap":
					query = `ALTER TABLE ledger_stream_read_batches DISABLE TRIGGER ledger_read_batches_immutable;
UPDATE ledger_stream_read_batches SET batch_sequence=7 WHERE attempt_id='raw';
ALTER TABLE ledger_stream_read_batches ENABLE TRIGGER ledger_read_batches_immutable`
				case "body_hash":
					query = `ALTER TABLE ledger_stream_read_entries DISABLE TRIGGER ledger_read_entries_immutable;
UPDATE ledger_stream_read_entries SET body=convert_to('corrupt','UTF8') WHERE attempt_id='raw';
ALTER TABLE ledger_stream_read_entries ENABLE TRIGGER ledger_read_entries_immutable`
				case "disabled":
					query = `ALTER TABLE ledger_stream_read_entries DISABLE TRIGGER ledger_read_entries_immutable`
				}
				_, err = f.db.ExecContext(f.ctx, query)
			}
			if err != nil {
				t.Fatal(err)
			}
			src, err := f.store.ReadSources(f.ctx, "test", f.scope, f.ids)
			if fault == "disabled" || fault == "binding" {
				if err != nil {
					t.Fatal(err)
				}
				want := "protection_unavailable"
				if fault == "binding" {
					want = "binding_mismatch"
				}
				if src.SourceHealth.OutputInventory[2].ReceiptStatus != want || len(src.TradeCommands.UnarchivedOutputs) != 0 {
					t.Fatal(src.SourceHealth.OutputInventory)
				}
				if inv := src.SourceHealth.OutputInventory[2]; inv.ReceiptObservations != nil || inv.UnarchivedObservations != nil {
					t.Fatal("unavailable counts became zero", inv)
				}
			} else if fault == "budget_count" {
				if !errors.Is(err, ledger.ErrCurrentBaselineLimit) {
					t.Fatal("inventory budget ignored", err)
				}
			} else if !errors.Is(err, ledger.ErrCurrentBaselineCorrupt) {
				t.Fatal("corrupt inventory accepted", err)
			}
		})
	}
}
