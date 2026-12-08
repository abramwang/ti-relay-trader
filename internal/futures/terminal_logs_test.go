package futures

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestTerminalLogsPaginationOriginalBytesAndNoSideEffects(t *testing.T) {
	f := newProjectionFixture(t)
	fill := localFillFixture(t, f)
	f.capture(t, "0-0", "1-0", f.raw)
	f.capture(t, "1-0", "2-0", fill)
	f.capture(t, "2-0", "3-0", fill) // Duplicate transport observations remain separate log rows, never extra fills.
	a := TerminalAccountConfig{Scope: f.command.Scope, SourceID: f.target.SourceID}
	r := &TerminalReader{db: f.db, manifest: TerminalManifest{Accounts: []TerminalAccountConfig{a}}}
	o := TerminalLogOptions{Kind: "trade", Limit: 2}
	p, err := r.Logs(f.ctx, a.Scope.Route.AccountID, o)
	if err != nil || len(p.Items) != 2 || p.NextCursor == "" {
		t.Fatal(p, err)
	}
	for _, row := range p.Items {
		if row.Category != "fill" || row.Body != string(fill) || row.SHA256 != commandDigest(fill) || row.Bytes != len(fill) {
			t.Fatal(row)
		}
	}
	o.Cursor = p.NextCursor
	second, err := r.Logs(f.ctx, a.Scope.Route.AccountID, o)
	if err != nil || len(second.Items) != 2 || second.NextCursor != "" || second.Items[0].Category != "order" || second.Items[1].Category != "command" || second.Items[1].State != "published" {
		t.Fatal(second, err)
	}
	if second.Items[1].Body != string(f.command.Original.Raw) {
		t.Fatal("rewritten command")
	}
	o.Search = "another"
	if _, err = r.Logs(f.ctx, a.Scope.Route.AccountID, o); !errors.Is(err, ErrTerminalLogRequest) {
		t.Fatal("cursor filter mismatch", err)
	}
	for _, kind := range []string{"command", "order", "fill"} {
		o = TerminalLogOptions{Kind: "trade", Limit: 50, Category: kind}
		p, err = r.Logs(f.ctx, a.Scope.Route.AccountID, o)
		if err != nil || len(p.Items) == 0 {
			t.Fatal(p, err)
		}
		for _, row := range p.Items {
			if row.Category != kind {
				t.Fatal(row)
			}
		}
	}
	o = TerminalLogOptions{Kind: "trade", Limit: 50, Search: f.command.Original.MessageID}
	p, err = r.Logs(f.ctx, a.Scope.Route.AccountID, o)
	if err != nil || len(p.Items) != 4 {
		t.Fatal(p, err)
	}
	o.Search = "%_'; DROP TABLE futures_commands; --"
	p, err = r.Logs(f.ctx, a.Scope.Route.AccountID, o)
	if err != nil || len(p.Items) != 0 {
		t.Fatal(p, err)
	}
	o.Search = ""
	o.Date = "2000-01-01"
	p, err = r.Logs(f.ctx, a.Scope.Route.AccountID, o)
	if err != nil || len(p.Items) != 0 {
		t.Fatal(p, err)
	}
	o.Date = time.Now().In(time.FixedZone("Asia/Shanghai", 8*3600)).Format("2006-01-02")
	p, err = r.Logs(f.ctx, a.Scope.Route.AccountID, o)
	if err != nil || len(p.Items) != 4 {
		t.Fatal(p, err)
	}
	if storedCount(t, f.db, "futures_order_states") != 0 || storedCount(t, f.db, "futures_execution_facts") != 0 || storedCount(t, f.db, "futures_commands") != 1 {
		t.Fatal("log read changed business state")
	}
	var pending int
	if err = f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM futures_stream_inbox WHERE state='pending'`).Scan(&pending); err != nil || pending != 3 {
		t.Fatal(pending, err)
	}
	if _, err = r.Logs(f.ctx, "999999999", o); !errors.Is(err, ErrOrderRequestMissing) {
		t.Fatal(err)
	}
	if _, err = f.db.ExecContext(f.ctx, `UPDATE futures_stream_inbox SET body_sha256=$1`, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Logs(f.ctx, a.Scope.Route.AccountID, o); err == nil {
		t.Fatal("tampered original accepted")
	}
}

func TestTerminalLogsDiagnosticAndSourceFence(t *testing.T) {
	f := newProjectionFixture(t)
	e := diagnosticEvent(t, "50077:已撤单报单被拒绝DCE:资金不够")
	var native map[string]json.RawMessage
	json.Unmarshal(e.Raw, &native)
	raw := editBody(t, f.raw, func(m map[string]any) {
		p := m["payload"].(map[string]any)
		p["gateway_status"], p["cum_filled_qty"], p["leaves_qty"] = "rejected", 0, 0
		p["reject_code"], p["reject_message"] = nil, nil
		m["adapter_context"] = native["adapter_context"]
	})
	f.capture(t, "0-0", "1-0", raw)
	r := &TerminalReader{db: f.db, manifest: TerminalManifest{Accounts: []TerminalAccountConfig{{Scope: f.command.Scope, SourceID: f.target.SourceID}}}}
	p, err := r.Logs(f.ctx, f.command.Scope.Route.AccountID, TerminalLogOptions{Kind: "trade", Limit: 50})
	if err != nil || len(p.Items) != 2 || p.Items[0].Diagnostic == nil || *p.Items[0].Diagnostic.Message != "50077:已撤单报单被拒绝DCE:资金不够" || p.Items[0].Body != string(raw) {
		t.Fatal(p, err)
	}
	r.manifest.Accounts[0].SourceID = "another-source"
	if _, err = r.Logs(f.ctx, f.command.Scope.Route.AccountID, TerminalLogOptions{Kind: "trade", Limit: 50}); err == nil {
		t.Fatal("source mismatch")
	}
}

func TestTerminalLogsConnectionRetainedWindowAndSource(t *testing.T) {
	local := newLocalStorageRedis(t)
	ctx := context.Background()
	scope := CommandScope{Route: responsibilityRoute(), NativeBrokerID: "4900", UserID: "300052141", InvestorID: "300052141"}
	source, err := NewTestStreamSource(TestSourceConfig{Scope: scope, DeploymentID: "log-test", RedisURL: "unix://" + local.socket})
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	info, err := local.client.Info(ctx, "server").Result()
	if err != nil {
		t.Fatal(err)
	}
	a := TerminalAccountConfig{Scope: scope, SourceID: source.String(), ServerRunID: redisStorageField(info, "run_id"), Epoch: "logs-epoch"}
	r := &TerminalReader{sources: []*TestStreamSource{source}, manifest: TerminalManifest{Accounts: []TerminalAccountConfig{a}}}
	prefix := strings.TrimSuffix(queryReplyStream(scope.Route), "reply")
	if err = local.client.Set(ctx, prefix+"cmd.trade:transport-epoch", a.Epoch, 0).Err(); err != nil {
		t.Fatal(err)
	}
	raw := observabilityHeartbeat(t, false)
	for i := 0; i < 260; i++ {
		if err = local.client.XAdd(ctx, &redis.XAddArgs{Stream: prefix + "hb", Values: map[string]any{"body": string(raw)}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	o := TerminalLogOptions{Kind: "connection", Limit: 50}
	p, err := r.Logs(ctx, scope.Route.AccountID, o)
	if err != nil || p.HeartbeatSamples != 256 || len(p.Items) != 2 || !strings.Contains(p.Coverage, "not_full") {
		t.Fatal(p, err)
	}
	for _, row := range p.Items {
		if row.Body != string(raw) || row.SHA256 != commandDigest(raw) || row.Bytes != len(raw) {
			t.Fatal("original changed")
		}
	}
	o.Date = "2000-01-01"
	p, err = r.Logs(ctx, scope.Route.AccountID, o)
	if err != nil || len(p.Items) != 0 || p.HeartbeatSamples != 256 {
		t.Fatal(p, err)
	}
	if n, err := local.client.XLen(ctx, prefix+"hb").Result(); err != nil || n != 260 {
		t.Fatal("reader wrote Redis", err)
	}
	r.manifest.Accounts[0].ServerRunID = "wrong"
	if _, err = r.Logs(ctx, scope.Route.AccountID, o); err == nil {
		t.Fatal("wrong run allowed")
	}
}
