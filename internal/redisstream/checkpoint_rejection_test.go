package redisstream

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

const rejectedEvent = `{
  "protocol":"relay.stream.v1","message_type":"event","message_id":"sample",
  "event_name":"order.event","produced_at":"2026-12-15T09:30:00+08:00",
  "routing":{"env":"test","account_id":"demo","broker_id":"huaxin","gateway_id":"demo"},
  "gateway_order_id":"external-huaxin-fixture",
  "payload":{"trade_date":"20261215","account_id":"","gateway_order_id":"external-huaxin-fixture",
    "symbol":"600000","exchange":"SH","business_type":"S","trade_side":"B",
    "gateway_status":"rejected","is_terminal":true,"order_qty":200,"limit_price":0,
    "cum_filled_qty":0,"leaves_qty":0,"invalid_qty":200}
}`

func rejectionStream() StreamRuntimeStatus {
	const msg = "11-0: order not found: demo/2026-12-15/external-huaxin-fixture"
	return StreamRuntimeStatus{
		AccountID: "demo", BrokerID: "huaxin", GatewayID: "demo", Role: SuffixEvent,
		StreamKey: "relay:test:v1:huaxin:demo:event", Status: "error", LastError: msg,
		CheckpointErrorState: "historical_pending",
		CheckpointMeta:       map[string]any{"last_error_stream_id": "11-0"},
		ActiveError: map[string]any{"stream_id": "11-0", "code": "CHECKPOINT_ERROR", "message": msg,
			"observed_at": "2026-12-15T09:31:00+08:00"},
	}
}

func TestCheckpointReviewRequiresUnambiguousExternalRejection(t *testing.T) {
	s := rejectionStream()
	s.StreamKey = "relay:prod:v1:huaxin:demo:event"
	now := time.Date(2026, 12, 16, 4, 0, 0, 0, time.UTC)
	body := strings.NewReplacer(
		`"env":"test"`, `"env":"prod"`,
		`"event_name"`, `"correlation_id":"external-huaxin-fixture",
		"adapter_context":{"nFee":0,"nDealtVol":0,"nTotalWithDrawnVol":0,"order_status_name":"fail","order_status_code":-10},
		"event_type"`,
		`"order_qty":200`, `"order_qty":0,"fee":0,"adapter_status_code":-10,"reject_code":"BROKER_REJECTED"`,
		`"invalid_qty":200`, `"invalid_qty":0`,
	).Replace(rejectedEvent)
	if gap, id := s.zeroVolumeRejection("11-0", body, now); gap == nil || id != "external-huaxin-fixture" {
		t.Fatal("terminal zero-volume rejection not recognized")
	}
	for _, delta := range [][2]string{
		{`"fee":0,`, ""}, {`"order_qty":0`, `"order_qty":1`}, {`"leaves_qty":0`, `"leaves_qty":null`},
		{`"nDealtVol":0`, `"nDealtVol":1`}, {`"nFee":0`, `"nFee":1`},
		{`"order_status_code":-10`, `"order_status_code":0`},
		{`"event_type":`, `"origin_message_id":"local","event_type":`},
		{`"order_qty":0`, `"order_qty":0,"client_order_id":"local"`},
	} {
		bad := strings.Replace(body, delta[0], delta[1], 1)
		if gap, _ := s.zeroVolumeRejection("11-0", bad, now); bad == body || gap != nil {
			t.Errorf("unexpected evidence after replacing %q", delta[0])
		}
	}
	if gap, _ := s.zeroVolumeRejection("11-0", body, now.Add(-24*time.Hour)); gap != nil {
		t.Fatal("same-day event admitted")
	}
}

func TestCheckpointRejectionRequiresExplicitMatchingEvidence(t *testing.T) {
	s := rejectionStream()
	gap := s.archivedRejection("test", "11-0", rejectedEvent)
	if gap == nil || !gap.NoPositiveLimitPrice || gap.NoPositiveOrderQty ||
		gap.CheckCode != ledger.OrderCheckCode("external-huaxin-fixture") || gap.TradeDate != "2026-12-15" {
		t.Fatalf("unexpected evidence: %+v", gap)
	}
	raw, err := json.Marshal(gap)
	if err != nil || strings.Contains(string(raw), "external-huaxin") {
		t.Fatalf("evidence exposed original order: %s (%v)", raw, err)
	}
	for _, pair := range [][2]string{
		{`"env":"test"`, `"env":"prod"`},
		{`"account_id":"demo"`, `"account_id":"other"`},
		{`"account_id":""`, `"account_id":"other"`},
		{`"gateway_id":"demo"`, `"gateway_id":"other"`},
		{`"external-huaxin-fixture"`, `"external-huaxin-other"`},
		{`"20261215"`, `"20261214"`},
		{`"rejected"`, `"working"`},
		{`"message_id":"sample"`, `"message_id":"sample","status":"filled"`},
		{`"is_terminal":true`, `"is_terminal":false`},
		{`"cum_filled_qty":0,`, ""},
		{`"cum_filled_qty":0`, `"cum_filled_qty":null`},
		{`"cum_filled_qty":0`, `"cum_filled_qty":1`},
		{`"cum_filled_qty":0`, `"cum_filled_qty":1,"cum_filled_qty":0`},
		{`"limit_price":0`, `"limit_price":0,"price":2`},
	} {
		body := strings.Replace(rejectedEvent, pair[0], pair[1], 1)
		if body == rejectedEvent || s.archivedRejection("test", "11-0", body) != nil {
			t.Errorf("unverified evidence for %q -> %q", pair[0], pair[1])
		}
	}
	if s.archivedRejection("test", "12-0", rejectedEvent) != nil {
		t.Fatal("matched another entry")
	}
}

type rejectionReader struct {
	ObservabilityStore
	err  error
	refs []ledger.StreamRef
}

func (r *rejectionReader) ReadCheckpointOrderEvents(_ context.Context, refs []ledger.StreamRef) (map[ledger.StreamRef]string, error) {
	r.refs = refs
	return map[ledger.StreamRef]string{{Key: rejectionStream().StreamKey, ID: "11-0"}: rejectedEvent}, r.err
}

func TestCheckpointRejectionIsolatedFromHealth(t *testing.T) {
	store := &rejectionReader{}
	service := &RuntimeObservability{store: store}
	service.cfg.Service.Environment = config.EnvironmentTest
	stream := rejectionStream()
	other := stream
	other.StreamKey = "relay:test:v1:huaxin:other:event"
	other.AccountID, other.GatewayID = "other", "other"
	other.CheckpointErrorState = "unverified"
	cached := RuntimeSnapshot{Environment: "test", GeneratedAt: time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC),
		Streams: []StreamRuntimeStatus{stream, other}}
	wrongEnv := cached
	wrongEnv.Environment = "production"
	service.WithArchivedRejections(context.Background(), wrongEnv)
	if store.refs != nil {
		t.Fatal("read archive for another environment")
	}
	for _, err := range []error{nil, errors.New("read failure")} {
		store.err = err
		got := service.WithArchivedRejections(context.Background(), cached)
		if len(store.refs) != 1 || store.refs[0].Key != stream.StreamKey || store.refs[0].ID != "11-0" ||
			(got.Streams[0].ArchivedRejection != nil) != (err == nil) || got.Streams[1].ArchivedRejection != nil ||
			cached.Streams[0].ArchivedRejection != nil || got.Streams[0].Status != "error" ||
			got.Streams[0].LastError != stream.LastError || got.Streams[0].CheckpointErrorState != "historical_pending" {
			t.Fatalf("unexpected snapshot: %+v, refs: %+v", got, store.refs)
		}
	}
}

func TestCheckpointRejectionMultipleOnlyAttestsFirst(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	consumed := now.Add(-time.Hour)
	for name, change := range map[string]func(*StreamRuntimeStatus){
		"valid":               func(*StreamRuntimeStatus) {},
		"wrong error":         func(s *StreamRuntimeStatus) { s.ActiveError["message"] = "different" },
		"wrong id":            func(s *StreamRuntimeStatus) { s.CheckpointMeta["last_error_stream_id"] = "9-0" },
		"no time":             func(s *StreamRuntimeStatus) { delete(s.ActiveError, "observed_at") },
		"future":              func(s *StreamRuntimeStatus) { s.ActiveError["observed_at"] = now.Add(time.Hour) },
		"no progress":         func(s *StreamRuntimeStatus) { s.CheckpointID = "11-0" },
		"malformed":           func(s *StreamRuntimeStatus) { s.CheckpointID = "012-0" },
		"stale cursor":        func(s *StreamRuntimeStatus) { s.ActiveError["observed_at"] = now },
		"missing cursor time": func(s *StreamRuntimeStatus) { s.LastConsumedAt = nil },
	} {
		t.Run(name, func(t *testing.T) {
			s := rejectionStream()
			s.ActiveError["code"] = "MULTIPLE_CHECKPOINT_ERRORS"
			s.LastConsumedAt, s.CheckpointID = &consumed, "12-0"
			change(&s)
			store := &rejectionReader{}
			service := &RuntimeObservability{store: store}
			service.cfg.Service.Environment = config.EnvironmentTest
			snapshot := RuntimeSnapshot{GeneratedAt: now, Environment: "test", Streams: []StreamRuntimeStatus{s}}
			snapshot.describeCheckpointErrors()
			got := service.WithArchivedRejections(context.Background(), snapshot)
			stream := got.Streams[0]
			gap := stream.ArchivedRejection
			if name == "valid" {
				if gap == nil || !gap.BatchFirstOnly || !gap.NoPositiveLimitPrice || len(store.refs) != 1 {
					t.Fatal("first rejection not identified")
				}
			} else if gap != nil || len(store.refs) != 0 {
				t.Fatal("looked up a conflicting entry")
			}
			if stream.CheckpointErrorState != "unverified" || stream.Status != "error" ||
				got.Summary.CheckpointErrors.Unverified != 1 || snapshot.Streams[0].ArchivedRejection != nil {
				t.Fatal("single-entry evidence changed batch status or cached snapshot")
			}
		})
	}
}

func TestCurrentAccountBaselineUnmatchedExternalRejection(t *testing.T) {
	db, ctx := receiptTestDB(t)
	repo := ledger.NewRepository(db)
	service := &RuntimeObservability{store: repo}
	service.cfg.Service.Environment = config.EnvironmentTest
	s := rejectionStream()
	qty := strings.NewReplacer("demo", "other", `"order_qty":200`, `"order_qty":0`,
		`"invalid_qty":200`, `"invalid_qty":0`, `"limit_price":0`, `"limit_price":2.4`).Replace(rejectedEvent)
	for i, body := range []string{rejectedEvent, qty} {
		key := s.StreamKey
		if i == 1 {
			key = strings.Replace(key, "demo", "other", 1)
		}
		for _, id := range []string{"10-0", "10-0", "11-0"} {
			report := processLedgerStreamMessages(ctx, repo, key, SuffixEvent, "0", []redis.XMessage{
				{ID: id, Values: map[string]any{"body": body}},
			})
			if report.Totals.Archived != 1 || report.Totals.Skipped != 1 || len(report.Errors) != 1 ||
				report.Totals.LedgerErrors != 0 || report.Totals.Orders != 0 || report.Totals.OrderEvents != 0 {
				t.Fatalf("unexpected projection: %+v", report)
			}
			if err := saveLedgerCheckpoint(ctx, repo, ledgerStreamCursor{name: key, role: SuffixEvent, lastID: id}, report, slog.Default()); err != nil {
				t.Fatal(err)
			}
		}
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM raw_stream_messages WHERE stream_key=$1 AND body_text=$2`, key, body).Scan(&n); err != nil || n != 2 {
			t.Fatalf("archived %d raw events: %v", n, err)
		}
	}
	snapshot := RuntimeSnapshot{Environment: "test", GeneratedAt: time.Now()}
	for _, account := range []string{"demo", "other"} {
		stream := s
		stream.StreamKey = strings.Replace(stream.StreamKey, "demo", account, 1)
		stream.AccountID, stream.GatewayID = account, account
		cp, err := repo.GetStreamCheckpoint(ctx, stream.StreamKey)
		if err != nil {
			t.Fatal(err)
		}
		stream.LastError, stream.CheckpointMeta = cp.LastError, cp.Metadata
		stream.ActiveError, _ = cp.Metadata["active_error"].(map[string]any)
		if stream.ActiveError == nil || cp.LastStreamID != "11-0" {
			t.Fatalf("missing original error or cursor: %+v", cp)
		}
		stream.LatestStreamID, stream.CheckpointID = cp.LastStreamID, cp.LastStreamID
		stream.Exists, stream.Length = true, 2
		stream.LastConsumedAt = &cp.LastProcessedAt
		stream.CheckpointErrorState = stream.checkpointErrorState(snapshot.GeneratedAt)
		snapshot.Streams = append(snapshot.Streams, stream)
	}
	got := service.WithArchivedRejections(ctx, snapshot)
	a, b := got.Streams[0].ArchivedRejection, got.Streams[1].ArchivedRejection
	if a == nil || b == nil || !a.NoPositiveLimitPrice || a.NoPositiveOrderQty || b.NoPositiveLimitPrice || !b.NoPositiveOrderQty {
		t.Fatalf("archive crossed streams or lost evidence: %+v / %+v, streams: %+v", a, b, got.Streams)
	}
	// A later batch on the same stream has two different failures. Only its first
	// entry is named in the persisted error, even when the cursor reaches the second.
	noQty := strings.NewReplacer("other", "demo", "fixture", "second", "sample", "another").Replace(qty)
	report := processLedgerStreamMessages(ctx, repo, s.StreamKey, SuffixEvent, "11-0", []redis.XMessage{
		{ID: "12-0", Values: map[string]any{"body": noQty}},
		{ID: "13-0", Values: map[string]any{"body": rejectedEvent}},
	})
	if len(report.Errors) != 2 || report.Totals.Archived != 2 {
		t.Fatalf("unexpected rejection batch: %+v", report)
	}
	cursor := ledgerStreamCursor{name: s.StreamKey, role: SuffixEvent, lastID: "13-0"}
	if err := saveLedgerCheckpoint(ctx, repo, cursor, report, slog.Default()); err != nil {
		t.Fatal(err)
	}
	cp, err := repo.GetStreamCheckpoint(ctx, s.StreamKey)
	if err != nil {
		t.Fatal(err)
	}
	s.LastError, s.CheckpointMeta, s.CheckpointID = cp.LastError, cp.Metadata, cp.LastStreamID
	s.LastConsumedAt = &cp.LastProcessedAt
	s.ActiveError, _ = cp.Metadata["active_error"].(map[string]any)
	batch := RuntimeSnapshot{Environment: "test", GeneratedAt: time.Now(), Streams: []StreamRuntimeStatus{s}}
	batch.describeCheckpointErrors()
	first := service.WithArchivedRejections(ctx, batch).Streams[0].ArchivedRejection
	if batch.Summary.CheckpointErrors.Unverified != 1 || first == nil || !first.BatchFirstOnly ||
		!first.NoPositiveOrderQty || first.NoPositiveLimitPrice || first.CheckCode != ledger.OrderCheckCode("external-huaxin-second") {
		t.Fatalf("did not isolate the first rejection: %+v", first)
	}
	for _, table := range []string{"orders", "order_events", "fills"} {
		var n int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s rows %d: %v", table, n, err)
		}
	}
}
