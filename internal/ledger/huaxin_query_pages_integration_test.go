package ledger

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

func TestPositionBaselineHuaxinIndexedArchive(t *testing.T) {
	db, ctx := currentBaselineDatabase(t)
	schema, err := os.ReadFile("../../migrations/postgres/000001_init_ledger.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, string(schema)); err != nil {
		t.Fatal(err)
	}
	repo := NewRepository(db)
	serial := 0
	for _, env := range []string{"test", "prod"} {
		for _, fault := range []string{"exact", "changed", "wrong_stream", "missing", "generation", "mixed", "no_command", "error", "null_items"} {
			t.Run(env+"/"+fault, func(t *testing.T) {
				prefix := "relay:" + env + ":v1:huaxin:shared"
				origin := env + "-" + fault
				action := "account.positions.query"
				archive := func(stream, direction, role, body, parseError string) {
					t.Helper()
					serial++
					_, err := db.ExecContext(ctx, `INSERT INTO raw_stream_messages
						(stream_key,stream_id,direction,stream_role,message_type,action,status,account_id,origin_message_id,request_id,body,body_text,parse_error)
						VALUES ($1,$8,$2,$3,($4::text)::jsonb->>'message_type',
							$5,($4::text)::jsonb->>'status','00012345',$6,'req',($4::text)::jsonb,$4,NULLIF($7,''))`,
						stream, direction, role, body, action, origin, parseError, fmt.Sprintf("%d-0", serial))
					if err != nil {
						t.Fatal(err)
					}
				}
				if fault != "no_command" {
					cmd := fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"command","message_id":%q,"action":%q,"request_id":"req","sent_at":"2026-12-22T09:01:00+08:00","payload":{"account_id":"00012345"}}`, origin, action)
					archive(prefix+":cmd.query", "in", "cmd.query", cmd, "")
				}
				var first string
				for i := 0; i < 2; i++ {
					page := map[string]any{
						"protocol": "relay.stream.v1", "message_type": "reply", "message_id": fmt.Sprintf("%s-%d", origin, i),
						"origin_message_id": origin, "request_id": "req", "action": action, "result_type": "position_page",
						"counter_session_id": "session", "connection_generation": 1, "trade_date": "20261222",
						"routing":     map[string]any{"env": env, "broker_id": "huaxin", "gateway_id": "shared", "account_id": "00012345"},
						"produced_at": "2026-12-22T09:01:01+08:00", "chunk": map[string]any{"index": i, "is_last": i == 1},
						"status": "partial", "payload": map[string]any{"items": []any{map[string]any{"symbol": "600000", "exchange": "SH", "quantity": 100}}},
					}
					stream, parseError := prefix+":reply", ""
					if i == 1 {
						page["status"], page["payload"] = "completed", map[string]any{"items": []any{}}
						switch fault {
						case "wrong_stream":
							stream = "relay:" + env + ":v1:huaxin:other:reply"
						case "generation":
							page["connection_generation"] = 2
						case "mixed":
							delete(page["chunk"].(map[string]any), "index")
						case "error":
							parseError = "bad page"
						case "null_items":
							page["payload"] = map[string]any{"items": nil}
						}
					}
					raw, err := json.Marshal(page)
					if err != nil {
						t.Fatal(err)
					}
					if i == 0 {
						first = string(raw)
						if fault == "missing" {
							continue
						}
					}
					archive(stream, "out", "reply", string(raw), parseError)
				}
				if fault == "exact" || fault == "changed" {
					if fault == "changed" {
						first += " "
					}
					archive(prefix+":reply", "out", "reply", first, "")
				}
				status, err := repo.GetCommandStatus(ctx, origin)
				if err != nil {
					t.Fatal(err)
				}
				rows, err := loadRoutedBaselineReplies(ctx, db, "00012345", origin, prefix+":reply")
				if err != nil {
					t.Fatal(err)
				}
				if fault == "exact" {
					if !status.Success || status.ReplyCount != 2 || status.TerminalCount != 1 || status.ReplayedPages != 1 ||
						len(rows) != 2 || string(rows[0].Body) != first || rows[1].login == nil {
						t.Fatal("numbered page replay", status, len(rows))
					}
				} else if status.Success || status.QueryPageProblem == "" || len(rows) != 0 {
					t.Fatal("invalid query treated as complete", status, len(rows))
				}
			})
		}
	}
}
