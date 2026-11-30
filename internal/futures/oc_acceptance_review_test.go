package futures

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Private acceptance packets are opt-in evidence, never committed fixtures or
// live publication authority. This test has no Redis or broker connection.
func TestOCPrivateAcceptancePacket(t *testing.T) {
	dir := os.Getenv("RELAY_OC_ACCEPTANCE_DIRECTORY")
	if dir == "" {
		t.Skip("set RELAY_OC_ACCEPTANCE_DIRECTORY to the private r26 packet")
	}
	read := func(name string) []byte {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var summary struct {
		Route      QueryRoute `json:"route"`
		Session    string     `json:"session"`
		Day        string     `json:"trading_day"`
		Generation int64      `json:"connection_generation"`
		Commands   []struct {
			MessageID string `json:"message_id"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(read("summary.json"), &summary); err != nil {
		t.Fatal(err)
	}
	scope := CommandScope{Route: summary.Route, NativeBrokerID: os.Getenv("RELAY_OC_REVIEW_NATIVE_BROKER"), UserID: os.Getenv("RELAY_OC_REVIEW_NATIVE_USER"), InvestorID: os.Getenv("RELAY_OC_REVIEW_NATIVE_INVESTOR")}
	if scope.validate() != nil || scope.Route.Env != "test" || len(summary.Commands) != 18 {
		t.Fatal("explicit TEST scope and r26 inventory required")
	}
	target := publicationTarget()
	target.CounterSessionID, target.TradeDate, target.ConnectionGeneration = summary.Session, summary.Day, summary.Generation
	var hb struct{ Body, SHA256 string }
	if err := json.Unmarshal(read("heartbeat.json"), &hb); err != nil {
		t.Fatal(err)
	}
	if commandDigest([]byte(hb.Body)) != hb.SHA256 {
		t.Fatal("heartbeat digest")
	}
	t.Run("heartbeat", func(t *testing.T) {
		h, err := DecodeHeartbeat([]byte(hb.Body), scope.Route)
		if err != nil {
			t.Fatal(err)
		}
		if h.CounterSessionID != summary.Session || h.TradeDate != summary.Day {
			t.Fatal("heartbeat identity")
		}
		_, ready := h.queryCollection()
		t.Logf("historical heartbeat parsed; query=%v, native=%v, projection=%v", ready, h.Assessment.NativeOrderSnapshotReady, h.Assessment.OrderProjectionReady)
	})
	commands := map[string]CommandRegistration{}
	for i, item := range summary.Commands {
		if !validID(item.MessageID) || filepath.Base(item.MessageID) != item.MessageID {
			t.Fatal("unsafe command name")
		}
		raw := read(filepath.Join("commands", item.MessageID+".json"))
		var envelope struct{ Action string }
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		stream := "cmd.trade"
		if strings.HasSuffix(envelope.Action, ".query") {
			stream = "cmd.query"
		}
		command, err := DecodeCommand(raw, scope, stream)
		if err != nil || command.MessageID != item.MessageID {
			t.Fatal("command", item.MessageID, err)
		}
		commands[item.MessageID] = CommandRegistration{CommandID: int64(i + 1), Scope: scope, Original: command}
	}
	files, err := filepath.Glob(filepath.Join(dir, "outputs", "*.json"))
	if err != nil || len(files) != 31 {
		t.Fatal("output inventory", err)
	}
	tradeScope := TradeScope{Route: scope.Route, NativeBrokerID: scope.NativeBrokerID, InvestorID: scope.InvestorID, TradeDate: summary.Day}
	var events []TradeEvent
	replies := map[string][][]byte{}
	for _, name := range files {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		var envelope struct {
			MessageID string `json:"message_id"`
			Origin    string `json:"origin_message_id"`
			Type      string `json:"message_type"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		c, ok := commands[envelope.Origin]
		if !ok {
			t.Fatal("unselected parent", name)
		}
		if envelope.Type == "reply" {
			replies[envelope.Origin] = append(replies[envelope.Origin], raw)
			continue
		}
		t.Run(filepath.Base(name), func(t *testing.T) {
			e, err := DecodeTradeEvent(raw, EventContext{Scope: tradeScope, ExpectedOrigin: &c.Original.MessageID})
			if err != nil {
				t.Fatal(err)
			}
			if e.RequestID != c.Original.RequestID || e.CorrelationID != c.Original.CorrelationID || e.IdempotencyKey != c.Original.IdempotencyKey {
				t.Fatal("command correlation")
			}
			if !bytes.Equal(e.Raw, raw) {
				t.Fatal("original changed")
			}
			events = append(events, e)
		})
	}
	if len(replies) != 18 {
		t.Fatal("missing command reply")
	}
	for id, pages := range replies {
		t.Run(id, func(t *testing.T) {
			result := assembleReplyResult(commands[id], target, pages)
			if result.State == "invalid" || !result.ResponseValidated {
				t.Fatalf("%s: %s", result.State, result.Message)
			}
			if result.OrderStateChanged || result.RetrySafe || result.NativeAuditVerified {
				t.Fatal("reply promoted to independent execution proof")
			}
			replayed := assembleReplyResult(commands[id], target, append(append([][]byte{}, pages...), pages...))
			if replayed.State != result.State || !replayed.ResponseValidated {
				t.Fatal("duplicate changed result")
			}
			t.Logf("action=%s state=%s message=%s snapshot=%v", result.Action, result.State, result.Message, result.Snapshot != nil)
		})
	}
	if len(events) != 13 {
		t.Fatal("not all events decoded")
	}
	// Use actual publication order, not the filename order of hashed message IDs.
	audit, err := gzip.NewReader(bytes.NewReader(read("selected-native-audit.jsonl.gz")))
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Close()
	decoder := json.NewDecoder(audit)
	var ordered []TradeEvent
	seen := map[string]bool{}
	for {
		var row struct {
			Record struct {
				Entry struct{ Kind, Body string }
			}
		}
		err := decoder.Decode(&row)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if row.Record.Entry.Kind != "event_output_published" {
			continue
		}
		var published struct {
			Origin string `json:"origin_message_id"`
		}
		if err := json.Unmarshal([]byte(row.Record.Entry.Body), &published); err != nil {
			t.Fatal(err)
		}
		if _, selected := commands[published.Origin]; !selected {
			continue
		}
		matched := false
		for _, e := range events {
			if bytes.Equal(e.Raw, []byte(row.Record.Entry.Body)) && !seen[e.MessageID] {
				ordered = append(ordered, e)
				seen[e.MessageID], matched = true, true
				break
			}
		}
		if !matched {
			t.Fatal("unknown or duplicate publication")
		}
	}
	if len(ordered) != len(events) {
		t.Fatal("incomplete publication order")
	}
	events = ordered
	for _, mode := range []string{"original", "reverse", "duplicates"} {
		t.Run(mode, func(t *testing.T) {
			p := newTradeProjection(tradeScope)
			for i := range events {
				j := i
				if mode == "reverse" {
					j = len(events) - 1 - i
				}
				e := events[j]
				kind := "order"
				if e.Fill != nil {
					kind = "fill"
				}
				p.observe(e.MessageID, kind, e.RawPayload)
				if mode == "duplicates" {
					p.observe(e.MessageID, kind, e.RawPayload)
				}
			}
			qty := int64(0)
			statuses := map[string]int{}
			for _, e := range p.report.Executions {
				qty += int64(e.Fill.Qty)
			}
			for _, o := range p.report.Orders {
				statuses[o.Order.GatewayStatus]++
			}
			if p.report.Blocked || p.report.PendingCount != 0 || len(p.report.Orders) != 6 || len(p.report.Executions) != 2 || qty != 3 || statuses["cancelled"] != 3 || statuses["rejected"] != 2 || statuses["filled"] != 1 {
				t.Fatalf("projection blocked=%v pending=%d orders=%d fills=%d qty=%d statuses=%v conflicts=%v", p.report.Blocked, p.report.PendingCount, len(p.report.Orders), len(p.report.Executions), qty, statuses, p.report.Conflicts)
			}
		})
	}
	// This disposable-schema replay validates storage, not historical authority
	// to publish the OC self-test commands into an active Relay account.
	t.Run("postgres_checkpoint", func(t *testing.T) {
		db, store, ctx := tradeTestDB(t)
		for pass := 0; pass < 2; pass++ {
			for i := len(events) - 1; i >= 0; i-- {
				e := events[i]
				kind := "order"
				if e.Fill != nil {
					kind = "fill"
				}
				out, err := store.Observe(ctx, tradeScope, e.MessageID, kind, e.RawPayload)
				if err != nil || out.Replayed != (pass == 1) {
					t.Fatal("durable replay", err)
				}
			}
			var err error
			store, err = NewTradeStore(db)
			if err != nil {
				t.Fatal(err)
			}
			report, err := store.Read(ctx, tradeScope)
			if err != nil || report.Blocked || report.PendingCount != 0 || len(report.Orders) != 6 || len(report.Executions) != 2 {
				t.Fatal("durable projection", report, err)
			}
			if storedCount(t, db, "futures_trade_observations") != 13 {
				t.Fatal("duplicate observations")
			}
		}
		for _, e := range events {
			var raw []byte
			if err := db.QueryRowContext(ctx, "SELECT body FROM futures_trade_observations WHERE source_id=$1", e.MessageID).Scan(&raw); err != nil || !bytes.Equal(raw, e.RawPayload) {
				t.Fatal("durable original changed", err)
			}
		}
	})
}
