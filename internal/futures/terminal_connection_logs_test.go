package futures

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func connectionLogFixture(t *testing.T) (*TerminalReader, context.Context, func([]byte)) {
	t.Helper()
	db, _, ctx := queryTestDB(t)
	local := newLocalStorageRedis(t)
	scope := CommandScope{Route: responsibilityRoute(), NativeBrokerID: "4900", UserID: "300052141", InvestorID: "300052141"}
	source, err := NewTestStreamSource(TestSourceConfig{Scope: scope, DeploymentID: "connection-logs-test", RedisURL: "unix://" + local.socket})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { source.Close() })
	info, err := local.client.Info(ctx, "server").Result()
	if err != nil {
		t.Fatal(err)
	}
	a := TerminalAccountConfig{Scope: scope, SourceID: source.String(), Epoch: "connection-logs-test", ServerRunID: redisStorageField(info, "run_id")}
	prefix := strings.TrimSuffix(queryReplyStream(scope.Route), "reply")
	if err = local.client.Set(ctx, prefix+"cmd.trade:transport-epoch", a.Epoch, 0).Err(); err != nil {
		t.Fatal(err)
	}
	r := &TerminalReader{db: db, manifest: TerminalManifest{Accounts: []TerminalAccountConfig{a}}, sources: []*TestStreamSource{source}}
	return r, ctx, func(raw []byte) {
		t.Helper()
		if err := local.client.XAdd(ctx, &redis.XAddArgs{Stream: prefix + "hb", Values: map[string]any{"body": string(raw)}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
}

func reconnectLogHeartbeat(t *testing.T) []byte {
	return editBody(t, observabilityHeartbeat(t, false), func(m map[string]any) {
		l := m["adapter_context"].(map[string]any)["connection_observation"].(map[string]any)["last_login_success"].(map[string]any)
		l["observed_at"], l["connection_generation"], l["sdk_request_id"] = "2026-11-18T10:00:01.123456+08:00", 2, 4
	})
}

func TestConnectionLogsDurableDedupPaginationAndOfflineRead(t *testing.T) {
	r, ctx, appendHB := connectionLogFixture(t)
	account := r.manifest.Accounts[0].Scope.Route.AccountID
	first := observabilityHeartbeat(t, false)
	appendHB(first)
	if err := r.collectConnectionLogs(ctx, 0); err != nil {
		t.Fatal(err)
	}
	next := reconnectLogHeartbeat(t)
	appendHB(next)
	appendHB(next)
	for i := 0; i < 2; i++ {
		if err := r.collectConnectionLogs(ctx, 0); err != nil {
			t.Fatal(err)
		}
	}
	if n := storedCount(t, r.db, "futures_connection_logs"); n != 3 {
		t.Fatal(n)
	}
	// No sources: historical evidence does not depend on live Redis or a browser.
	reader := &TerminalReader{db: r.db, manifest: r.manifest}
	o := TerminalLogOptions{Kind: "connection", Limit: 1}
	var actions []string
	for {
		p, err := reader.Logs(ctx, account, o)
		if err != nil || len(p.Items) != 1 {
			t.Fatal(p, err)
		}
		row := p.Items[0]
		actions = append(actions, row.Action)
		if row.SHA256 != commandDigest([]byte(row.Body)) || row.Bytes != len([]byte(row.Body)) {
			t.Fatal("body changed")
		}
		if row.Action == "reconnect_success" && row.Body != string(next) {
			t.Fatal("reconnect original changed")
		}
		if row.Action != "reconnect_success" && row.Body != string(first) {
			t.Fatal("old original overwritten")
		}
		if p.NextCursor == "" {
			break
		}
		o.Cursor = p.NextCursor
	}
	if strings.Join(actions, ",") != "reconnect_success,front_disconnected,login_success" {
		t.Fatal(actions)
	}
	o.Search = "different-filter"
	if _, err := reader.Logs(ctx, account, o); !errors.Is(err, ErrTerminalLogRequest) {
		t.Fatal(err)
	}
	for _, search := range []string{"重连成功", "断开连接", "连接成功"} {
		p, err := reader.Logs(ctx, account, TerminalLogOptions{Kind: "connection", Limit: 50, Search: search, Date: "2026-11-18"})
		if err != nil || len(p.Items) != 1 {
			t.Fatal(search, p, err)
		}
	}
	p, err := reader.Logs(ctx, account, TerminalLogOptions{Kind: "connection", Limit: 50, Date: "2026-11-19"})
	if err != nil || len(p.Items) != 0 {
		t.Fatal(p, err)
	}
	reader.manifest.Accounts = append([]TerminalAccountConfig(nil), r.manifest.Accounts...)
	reader.manifest.Accounts[0].SourceID = "another-source"
	p, err = reader.Logs(ctx, account, TerminalLogOptions{Kind: "connection", Limit: 50})
	if err != nil || len(p.Items) != 0 {
		t.Fatal("cross source", p, err)
	}
	if _, err = r.db.ExecContext(ctx, `UPDATE futures_connection_logs SET generation=999 WHERE action='login_success'`); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Logs(ctx, account, TerminalLogOptions{Kind: "connection", Limit: 50}); !errors.Is(err, ErrStreamIdentity) {
		t.Fatal("tampered fact", err)
	}
}

func TestConnectionLogsConflictsRollbackAndSourceFence(t *testing.T) {
	r, ctx, appendHB := connectionLogFixture(t)
	appendHB(observabilityHeartbeat(t, false))
	if err := r.collectConnectionLogs(ctx, 0); err != nil {
		t.Fatal(err)
	}
	appendHB(editBody(t, observabilityHeartbeat(t, false), func(m map[string]any) {
		m["adapter_context"].(map[string]any)["connection_observation"].(map[string]any)["last_front_disconnected"].(map[string]any)["reason_code"] = 4098
	}))
	if err := r.collectConnectionLogs(ctx, 0); !errors.Is(err, ErrStreamIdentity) {
		t.Fatal("conflicting reason accepted", err)
	}
	if storedCount(t, r.db, "futures_connection_logs") != 2 {
		t.Fatal("conflict changed evidence")
	}
	r.manifest.Accounts[0].ServerRunID = "wrong"
	if err := r.collectConnectionLogs(ctx, 0); !errors.Is(err, ErrStreamIdentity) {
		t.Fatal("source accepted", err)
	}
}

func TestConnectionLogCaptureWithoutBrowserAndUnknownNotReconnect(t *testing.T) {
	r, ctx, appendHB := connectionLogFixture(t)
	raw := editBody(t, reconnectLogHeartbeat(t), func(m map[string]any) {
		m["adapter_context"].(map[string]any)["connection_observation"].(map[string]any)["last_front_disconnected"].(map[string]any)["connection_generation"] = nil
	})
	appendHB(raw)
	stop := r.StartConnectionLogCapture()
	defer stop()
	deadline := time.Now().Add(3 * time.Second)
	for storedCount(t, r.db, "futures_connection_logs") != 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	p, err := r.Logs(ctx, r.manifest.Accounts[0].Scope.Route.AccountID, TerminalLogOptions{Kind: "connection", Limit: 50})
	if err != nil || len(p.Items) != 2 {
		t.Fatal(p, err)
	}
	for _, row := range p.Items {
		if row.Action == "reconnect_success" {
			t.Fatal("unknown generation classified as reconnect")
		}
	}
	if p.ConnectionCapture.State != "sampled" || p.ConnectionCapture.LastSampleAt == nil {
		t.Fatal(p.ConnectionCapture)
	}
	// The append-only evidence prevents a destructive schema rollback.
	down, err := os.ReadFile("../../migrations/postgres/000067_futures_connection_logs.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.db.ExecContext(ctx, string(down)); err == nil {
		t.Fatal("rollback guard")
	}
}

func TestConnectionLogsSurviveRetainedWindowAndNewProcess(t *testing.T) {
	r, ctx, appendHB := connectionLogFixture(t)
	first := observabilityHeartbeat(t, false)
	appendHB(first)
	if err := r.collectConnectionLogs(ctx, 0); err != nil {
		t.Fatal(err)
	}
	h, err := DecodeHeartbeat(first, responsibilityRoute())
	if err != nil {
		t.Fatal(err)
	}
	newSession := "ctpproc-log-new-session"
	next := []byte(strings.ReplaceAll(string(editBody(t, reconnectLogHeartbeat(t), func(m map[string]any) {
		m["adapter_context"].(map[string]any)["connection_observation"].(map[string]any)["last_front_disconnected"] = nil
	})), h.CounterSessionID, newSession))
	for i := 0; i < 260; i++ {
		appendHB(next)
	}
	if err = r.collectConnectionLogs(ctx, 0); err != nil {
		t.Fatal(err)
	}
	r.manifest.Accounts[0].ServerRunID = "offline-for-read-test"
	if err = r.collectConnectionLogs(ctx, 0); err == nil {
		t.Fatal("invalid live source accepted")
	}
	p, err := r.Logs(ctx, r.manifest.Accounts[0].Scope.Route.AccountID, TerminalLogOptions{Kind: "connection", Limit: 50})
	if err != nil || len(p.Items) != 3 {
		t.Fatal(p, err)
	}
	if p.Items[0].Session != newSession || p.Items[0].Action != "login_success" {
		t.Fatal("process restart or generation alone called reconnect", p.Items[0])
	}
	if p.Items[1].Body != string(first) {
		t.Fatal("old evidence not retained")
	}
}

func TestConnectionLogsTransactionFailureDoesNotKeepHalfBatch(t *testing.T) {
	r, ctx, appendHB := connectionLogFixture(t)
	appendHB(observabilityHeartbeat(t, false))
	_, err := r.db.ExecContext(ctx, `CREATE FUNCTION fail_connection_log() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action='login_success' THEN RAISE EXCEPTION 'synthetic log failure'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER fail_connection_log BEFORE INSERT ON futures_connection_logs FOR EACH ROW EXECUTE FUNCTION fail_connection_log()`)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.collectConnectionLogs(ctx, 0); err == nil {
		t.Fatal("storage failure hidden")
	}
	if storedCount(t, r.db, "futures_connection_logs") != 0 {
		t.Fatal("partial batch committed")
	}
	if _, err = r.db.ExecContext(ctx, `DROP TRIGGER fail_connection_log ON futures_connection_logs`); err != nil {
		t.Fatal(err)
	}
	if err = r.collectConnectionLogs(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if storedCount(t, r.db, "futures_connection_logs") != 2 {
		t.Fatal("retry lost evidence")
	}
}
