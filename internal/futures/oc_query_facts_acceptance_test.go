package futures

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// This opt-in packet replay never registers OC self-tests in the live Relay DB.
func TestOCPrivateQueryFactsAcceptance(t *testing.T) {
	dir := os.Getenv("RELAY_OC_QUERY_FACTS_ACCEPTANCE_DIRECTORY")
	if dir == "" {
		t.Skip("private query-facts acceptance packet not configured")
	}
	read := func(name string) []byte {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var binding struct {
		Scope struct {
			QueryRoute
			NativeBrokerID string `json:"native_broker_id"`
			UserID         string `json:"user_id"`
			InvestorID     string `json:"investor_id"`
		}
		Binding struct {
			Session    string
			Generation int64
			TradeDate  string `json:"trade_date"`
		}
	}
	if err := json.Unmarshal(read("binding.json"), &binding); err != nil {
		t.Fatal(err)
	}
	scope := CommandScope{Route: binding.Scope.QueryRoute, NativeBrokerID: binding.Scope.NativeBrokerID, UserID: binding.Scope.UserID, InvestorID: binding.Scope.InvestorID}
	if scope.validate() != nil || scope.Route.Env != "test" {
		t.Fatal("explicit TEST scope required")
	}
	target := publicationTarget()
	target.CounterSessionID = binding.Binding.Session
	target.ConnectionGeneration = binding.Binding.Generation
	target.TradeDate = binding.Binding.TradeDate
	var index []struct {
		Kind, File string
		SHA        string `json:"sha256"`
		Bytes      int    `json:"bytes"`
	}
	if err := json.Unmarshal(read("stream-index.json"), &index); err != nil {
		t.Fatal(err)
	}
	commands := map[string]CommandRegistration{}
	pages := map[string][][]byte{}
	for _, item := range index {
		if !filepath.IsLocal(item.File) {
			t.Fatal("unsafe packet path")
		}
		raw := read(item.File)
		if commandDigest(raw) != item.SHA || len(raw) != item.Bytes {
			t.Fatal("original digest", item.File)
		}
		if item.Kind == "command" {
			c, err := DecodeCommand(raw, scope, "cmd.query")
			if err != nil {
				t.Fatal(err)
			}
			commands[c.MessageID] = CommandRegistration{CommandID: int64(len(commands) + 1), Scope: scope, Original: c}
			continue
		}
		obj, err := parseReply(raw)
		if err != nil || textField(obj, "message_type") != "reply" {
			t.Fatal("unexpected output", err)
		}
		id := textField(obj, "origin_message_id")
		pages[id] = append(pages[id], raw)
	}
	if len(commands) != 3 || len(pages) != 3 {
		t.Fatal("three queries required")
	}
	for id, c := range commands {
		t.Run(c.Original.Action, func(t *testing.T) {
			original := pages[id]
			reversed := [][]byte{}
			for i := len(original) - 1; i >= 0; i-- {
				reversed = append(reversed, original[i])
			}
			reversed = append(reversed, original...)
			result := assembleReplyResult(c, target, reversed)
			if result.State != "facts_ready" || result.Facts == nil || result.Snapshot != nil {
				for _, body := range original {
					obj, _ := parseReply(body)
					q, _ := reportedQueryContext(c, target, body)
					payload, _ := parseReply(obj["payload"])
					var rows []json.RawMessage
					json.Unmarshal(payload["items"], &rows)
					for i, row := range rows {
						if _, err := decodeQueryFact(row, q); err != nil {
							t.Logf("row %d: %v", i, err)
						}
					}
				}
				t.Fatalf("%s: %s", result.State, result.Message)
			}
			want := map[string]int{"order.list.query": 85, "fill.list.query": 42, "account.asset.query": 1}[c.Original.Action]
			if len(result.Facts.Items) != want || result.NativeAuditVerified || result.OrderStateChanged || result.RetrySafe {
				t.Fatal(result)
			}
			t.Run("isolated_pg", func(t *testing.T) {
				db, _, ctx := queryTestDB(t)
				registry, _ := NewCommandStore(db)
				registered, err := registry.Register(ctx, scope, "cmd.query", c.Original.Raw, RegistrationEvidence{})
				if err != nil {
					t.Fatal(err)
				}
				seedPublishedReview(t, db, ctx, registered, target)
				store, _ := NewStreamStore(db)
				h, err := store.OpenReplyCapture(ctx, StreamConfig{Scope: scope, Role: "reply", SourceID: target.SourceID}, HeartbeatCheckpoint{Cursor: "0-0"}, target)
				if err != nil {
					t.Fatal(err)
				}
				projector, _ := NewReplyProjector(store, scope, target)
				f := replyFixture{ctx: ctx, db: db, store: store, h: h, p: projector, c: registered, target: target}
				for _, raw := range reversed {
					receipt := f.append(t, raw)
					if _, err := f.p.Step(ctx, f.h, 32); err != nil {
						t.Fatal(err)
					}
					got, err := store.Record(ctx, h, receipt)
					if err != nil || !bytes.Equal(got.Raw, raw) {
						t.Fatal("original changed", err)
					}
				}
				f.p, _ = NewReplyProjector(store, scope, target)
				if got := f.result(t); got.State != "facts_ready" || len(got.Facts.Items) != want || got.Snapshot != nil {
					t.Fatal(got)
				}
				assertCommandPending(t, db, registered.CommandID, false)
				if storedCount(t, db, "futures_query_snapshots") != 0 || storedCount(t, db, "futures_trade_observations") != 0 {
					t.Fatal("facts entered ledger")
				}
			})
		})
	}
	t.Run("heartbeat_window", func(t *testing.T) {
		reader, err := gzip.NewReader(bytes.NewReader(read("heartbeat-window.jsonl.gz")))
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		decoder := json.NewDecoder(reader)
		n := 0
		for {
			var row struct {
				Body  string
				SHA   string `json:"body_sha256"`
				Bytes int    `json:"body_bytes"`
			}
			err := decoder.Decode(&row)
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if row.SHA != commandDigest([]byte(row.Body)) || row.Bytes != len(row.Body) {
				t.Fatal("heartbeat digest")
			}
			h, err := DecodeHeartbeat([]byte(row.Body), scope.Route)
			if err != nil || h.CounterSessionID != target.CounterSessionID || h.TradeDate != target.TradeDate || h.Assessment == nil || h.Assessment.ConnectionGeneration == nil || *h.Assessment.ConnectionGeneration != target.ConnectionGeneration {
				t.Fatal("heartbeat", err)
			}
			n++
		}
		if n != 452 {
			t.Fatal("heartbeat count", n)
		}
	})
}
