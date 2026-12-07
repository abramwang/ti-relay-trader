package accountbaseline

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
)

func TestCurrentAccountBaselineQueryEventFixedEvidence(t *testing.T) {
	f := newReceiptSourceFixture(t, "success")
	outputRevisionMigration(t, f, "up")
	b := f.handle.Binding()
	b.Role = "event"
	h, err := f.capture.Open(f.ctx, b, "0-0")
	if err != nil {
		t.Fatal(err)
	}
	prototype := queryEventFixture(t, "fills")
	q := prototype.Queries["fills"]
	f.ids["fills"] = "new-query-fills"
	r := q.Commands[0]
	mutate(t, &r, func(w map[string]any) { w["message_id"], w["sent_at"] = f.ids["fills"], time.Now().UTC() })
	repo := ledger.NewRepository(f.db)
	if err = repo.ArchiveRawStreamMessage(f.ctx, ledger.RawStreamMessage{
		StreamRef: ledger.StreamRef{Key: r.Stream, ID: "100-0"}, SourceRef: ledger.SourceRef{OriginMessageID: f.ids["fills"]},
		Direction: "in", Role: "cmd.query", AccountID: f.scope.AccountID, Body: json.RawMessage(r.Body), BodyText: r.Body, ReceivedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	r = q.Replies[0]
	mutate(t, &r, func(w map[string]any) {
		w["message_id"], w["origin_message_id"], w["produced_at"] = "new-query-page", f.ids["fills"], time.Now().UTC()
	})
	queryBody := " \n" + r.Body + "\n"
	archiveRouteReceipt(t, f, f.handle, "100-0", f.ids["fills"], queryBody)
	e := prototype.TradeCommands.Outputs[0].Archive
	mutate(t, &e, func(w map[string]any) { w["produced_at"] = time.Now().UTC() })
	eventBody := " \n" + e.Body + "\n"
	archiveRouteReceipt(t, f, h, "100-0", "", eventBody)
	c, _ := f.assemble(t, "query-event-match")
	if len(c.Resources["fills"]) != 1 {
		t.Fatal("double counted query and event")
	}
	compared := 0
	for _, o := range outputObservations(t, c) {
		if o.Evidence.Stream != h.Stream() {
			if o.QueryComparison != nil {
				t.Fatal("old query treated as trade event", o)
			}
			continue
		}
		compared++
		if o.QueryComparison == nil || o.QueryComparison.Relation != "fields_match" || o.QueryComparison.QueryRow == nil ||
			o.QueryComparison.QueryRow.BodySHA256 != digest([]byte(queryBody)) || o.OriginalBody != eventBody {
			t.Fatal("real receipt path lost exact evidence", o)
		}
	}
	if compared != 1 {
		t.Fatal("event comparison missing")
	}
	m, err := f.store.PublishCandidate(f.ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if m.Completeness != "partial" || m.ValidUntil != nil || m.Consistency.CoverageVerified || m.Consistency.QueryEffectsReconciled {
		t.Fatal("field match promoted to complete baseline", m)
	}
	page, err := f.store.Page(f.ctx, f.scope, m.BaselineID, "commands", "", 500)
	if err != nil || page.Count != 2 || !strings.Contains(string(page.Items[1]), `"relation":"fields_match"`) {
		t.Fatal(page, err)
	}
	mutate(t, &e, func(w map[string]any) {
		w["message_id"], w["produced_at"] = "conflicting-fill", time.Now().UTC()
		w["payload"].(map[string]any)["qty"] = 101
	})
	archiveRouteReceipt(t, f, h, "101-0", "", " \n"+e.Body+"\n")
	updated, _ := f.assemble(t, "query-event-conflict")
	conflicts := 0
	for _, o := range outputObservations(t, updated) {
		if o.QueryComparison != nil && o.QueryComparison.Relation == "fields_conflict" {
			conflicts++
		}
	}
	if conflicts != 1 || len(updated.Resources["fills"]) != 1 {
		t.Fatal("conflict lost or quantities modified")
	}
	v, err := f.store.CheckValidity(f.ctx, "test", f.scope, m.BaselineID)
	if err != nil || v.Status != "invalidated" {
		t.Fatal(v, err)
	}
	fixed, err := f.store.Page(f.ctx, f.scope, m.BaselineID, "commands", "", 500)
	if err != nil || fixed.PageSHA256 != page.PageSHA256 {
		t.Fatal("old comparison mutated", err)
	}
}
