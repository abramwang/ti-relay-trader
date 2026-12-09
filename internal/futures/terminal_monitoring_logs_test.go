package futures

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestMonitoringLogsDailyCountsPaginationSearchAndRestart(t *testing.T) {
	db, store, ctx := assessmentDB(t)
	v, _, target, _ := assessmentFixture(t)
	a := TerminalAccountConfig{Scope: v.scope(), SourceID: target.SourceID}
	reader := &TerminalReader{db: db, manifest: TerminalManifest{Accounts: []TerminalAccountConfig{a}}}
	for i := 0; i < 107; i++ {
		row := v
		name := fmt.Sprintf("monitor-count-%03d", i)
		row.Raw = string(editBody(t, []byte(v.Raw), func(m map[string]any) {
			m["message_id"], m["idempotency_key"] = name, name
			p := m["payload"].(map[string]any)
			p["gateway_order_id"], p["client_order_id"] = name+"-order", name+"-client"
		}))
		reg := registerVector(t, store, ctx, row, registrationEvidence(t, row), "registered")
		registerVector(t, store, ctx, row, RegistrationEvidence{}, "replayed")
		binding := target
		binding.CounterSessionID = fmt.Sprintf("session-%d", i%2)
		state := "published"
		var entry any = "1-0"
		switch i {
		case 104:
			state, entry = "attempted", nil
		case 105:
			state, entry = "not_published", nil
		case 106:
			binding.SourceID = "another-source"
		}
		if i == 103 {
			binding.TradeDate = "20260101"
		}
		raw, _ := json.Marshal(map[string]any{"target": binding})
		_, err := db.ExecContext(ctx, `INSERT INTO futures_test_trade_publications(command_id,assessment_key,action,target_json,proof_json,state,entry_id,finished_at) VALUES($1,$2,'order.submit',$3,'{}',$4,$5,CASE WHEN $4='attempted' THEN NULL ELSE clock_timestamp() END)`, reg.CommandID, name, raw, state, entry)
		if err != nil {
			t.Fatal(err)
		}
	}
	opts := TerminalLogOptions{Kind: "monitor", Limit: 2}
	p, err := reader.Logs(ctx, a.Scope.Route.AccountID, opts)
	if err != nil || len(p.Items) != 2 || p.NextCursor == "" {
		t.Fatal(p, err)
	}
	if p.Items[0].Monitoring.TradeDate != "20260101" || p.Items[0].Monitoring.SubmitCount != 1 || p.Items[1].Monitoring.SubmitCount != 103 {
		t.Fatal(p.Items)
	}
	opts.Cursor = p.NextCursor
	p2, err := reader.Logs(ctx, a.Scope.Route.AccountID, opts)
	if err != nil || len(p2.Items) != 2 || p2.Items[0].Monitoring.SubmitCount != 102 || p2.Items[1].Monitoring.SubmitCount != 101 {
		t.Fatal(p2, err)
	}
	for _, r := range p2.Items {
		if r.Bytes != len(r.Body) || commandDigest([]byte(r.Body)) != r.SHA256 || r.Monitoring.CancelCount != 0 {
			t.Fatal(r)
		}
	}
	opts.Search = "monitor-count-000"
	if _, err = reader.Logs(ctx, a.Scope.Route.AccountID, opts); !errors.Is(err, ErrTerminalLogRequest) {
		t.Fatal(err)
	}
	opts.Cursor = ""
	p, err = reader.Logs(ctx, a.Scope.Route.AccountID, opts)
	if err != nil || len(p.Items) != 1 || p.Items[0].Monitoring.SubmitCount != 1 {
		t.Fatal(p, err)
	}
	opts.Search = "monitor-count-100"
	p, err = reader.Logs(ctx, a.Scope.Route.AccountID, opts)
	if err != nil || len(p.Items) != 1 || p.Items[0].Monitoring.SubmitCount != 101 {
		t.Fatal(p, err)
	}
	opts.Date = "2000-01-01"
	p, err = reader.Logs(ctx, a.Scope.Route.AccountID, opts)
	if err != nil || len(p.Items) != 0 {
		t.Fatal(p, err)
	}
	opts.Date = time.Now().In(time.FixedZone("Asia/Shanghai", 8*3600)).Format("2006-01-02")
	reader = &TerminalReader{db: db, manifest: TerminalManifest{Accounts: []TerminalAccountConfig{a}}}
	p, err = reader.Logs(ctx, a.Scope.Route.AccountID, opts)
	if err != nil || len(p.Items) != 1 || p.Items[0].Monitoring.SubmitCount != 101 {
		t.Fatal(p, err)
	}
	if storedCount(t, db, "futures_commands") != 107 || storedCount(t, db, "futures_test_trade_publications") != 107 {
		t.Fatal("monitoring wrote business data")
	}
	if _, err = db.ExecContext(ctx, `UPDATE futures_commands SET body_sha256='bad' WHERE convert_from(body,'UTF8')::jsonb->>'message_id'='monitor-count-100'`); err != nil {
		t.Fatal(err)
	}
	if _, err = reader.Logs(ctx, a.Scope.Route.AccountID, opts); err == nil {
		t.Fatal("damaged source accepted")
	}
}

func TestMonitoringLogsCancelCountsPublicationNotOutcome(t *testing.T) {
	f := cancelRejectionDB(t)
	reg := f.register(t)
	f.publishFixture(t, reg.CommandID, "published")
	r := &TerminalReader{db: f.db, manifest: TerminalManifest{Accounts: []TerminalAccountConfig{{Scope: reg.Scope, SourceID: f.target.SourceID}}}}
	page, err := r.Logs(f.ctx, reg.Scope.Route.AccountID, TerminalLogOptions{Kind: "monitor", Limit: 50})
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	row := page.Items[0]
	if row.Monitoring.SubmitCount != 0 || row.Monitoring.CancelCount != 1 || row.Action != "order.cancel" {
		t.Fatal(row)
	}
	r.manifest.Accounts[0].Scope.Route.AccountID = "990000000002"
	other, err := r.Logs(f.ctx, "990000000002", TerminalLogOptions{Kind: "monitor", Limit: 50})
	if err != nil || len(other.Items) != 0 {
		t.Fatal(other, err)
	}
}
