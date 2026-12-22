package ledger

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestCurrentAccountBaselineHuaxinArchiveReview(t *testing.T) {
	db, ctx := baselineRevisionDatabase(t)
	var name string
	if err := db.QueryRowContext(ctx, "SELECT current_database()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	const account = "00012345"
	const date = "2026-12-22"
	const stream = "relay:test:v1:huaxin:shared"
	if _, err := ReviewHuaxinQueries(ctx, db, "wrong", account, stream, date); !errors.Is(err, ErrLedgerCaptureBinding) {
		t.Fatal(err)
	}
	empty, err := ReviewHuaxinQueries(ctx, db, name, account, stream, date)
	if err != nil || empty.IndexedSameLogin || !empty.RevisionEpochPresent || empty.CommandTrackingInstalled || empty.ReservationsPresent ||
		empty.CursorProblem != "checkpoint_missing" || empty.Queries[0].Problem != "command_missing" {
		t.Fatal(empty, err)
	}
	for _, migration := range []string{"000058_securities_command_registration", "000072_securities_reservations"} {
		raw, err := os.ReadFile("../../migrations/postgres/" + migration + ".up.sql")
		if err != nil {
			t.Fatal(err)
		}
		execRevision(t, ctx, db, string(raw))
	}
	for _, env := range []string{"test", "prod"} {
		t.Run(env, func(t *testing.T) {
			prefix := "relay:" + env + ":v1:huaxin:shared"
			reply := prefix + ":reply"
			read := func() HuaxinArchiveReview {
				t.Helper()
				report, err := ReviewHuaxinQueries(ctx, db, name, account, prefix, date)
				if err != nil {
					t.Fatal(err)
				}
				return report
			}
			put := func(role, id, origin, raw string) {
				t.Helper()
				execRevision(t, ctx, db, `INSERT INTO raw_stream_messages
    (stream_key,stream_id,direction,stream_role,message_type,action,status,account_id,origin_message_id,request_id,body,body_text,received_at)
    SELECT $1,$2,CASE WHEN $3='reply' THEN 'out' ELSE 'in' END,$3,b->>'message_type',b->>'action',b->>'status',$4,$5,
    b->>'request_id',b,$6,'2026-12-22T09:30:04+08:00' FROM (SELECT $6::text::jsonb b) p`, prefix+":"+role, id, role, account, origin, raw)
			}
			var last, cmd string
			for i, action := range []string{"account.asset.query", "account.positions.query", "order.list.query", "fill.list.query"} {
				origin := fmt.Sprintf("%s-%d", env, i)
				entry := fmt.Sprintf("%d-0", i+6)
				cmd = fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"command","action":%q,"message_id":%q,"request_id":"req","payload":{"account_id":"00012345"},"sent_at":"2026-12-22T09:30:00+08:00"}`, action, origin)
				put("cmd.query", entry, origin, cmd)
				payload := `{"items":[]}`
				if i == 0 {
					payload = `{"account":{}}`
				}
				last = fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"reply","action":%q,"message_id":"page","origin_message_id":%q,"request_id":"req","result_type":%q,
    "routing":{"account_id":"00012345","broker_id":"huaxin","gateway_id":"shared","env":%q},"trade_date":"20261222","counter_session_id":"s","connection_generation":1,
    "chunk":{"is_last":true,"index":0},"status":"completed","produced_at":"2026-12-22T09:30:01+08:00","payload":%s}`, action, origin, expectedCommandResultType(action), env, payload)
				put("reply", entry, origin, last)
			}
			execRevision(t, ctx, db, "INSERT INTO stream_checkpoints(stream_key,stream_role,last_stream_id) VALUES ($1,'reply','9-0')", reply)
			if r := read(); !r.IndexedSameLogin || r.CursorProblem != "" || !r.CommandTrackingInstalled || !r.ReservationsPresent {
				t.Fatal(r)
			}
			origin := env + "-3"
			put("reply", "10-0", origin, last)
			if r := read(); !r.IndexedSameLogin || r.Queries[3].Replays != 1 || r.Queries[3].Pages != 1 || r.CursorProblem != "checkpoint_behind_or_invalid" {
				t.Fatal(r)
			}
			execRevision(t, ctx, db, `UPDATE stream_checkpoints SET last_stream_id='10-0',last_error='not for output',error_count=1,
   metadata='{"last_error_stream_id":"6-0"}' WHERE stream_key=$1`, reply)
			if r := read(); !r.IndexedSameLogin || r.CursorProblem != "checkpoint_error_marker" || r.CheckpointErrorEntry != "6-0" {
				t.Fatal(r)
			}
			put("reply", "11-0", origin, last+" ")
			if r := read(); r.IndexedSameLogin || r.Queries[3].Problem != "page_index_conflict" {
				t.Fatal(r)
			}
			for i, tc := range []struct{ old, replacement, problem string }{
				{"", "", "reply_missing"},
				{`,"index":0`, "", "legacy_pages_unverified"},
				{"20261222", "20261221", "query_day_mismatch"},
				{`"connection_generation":1`, `"connection_generation":2`, ""},
				{`"completed"`, `"failed"`, "query_not_completed"},
			} {
				next := fmt.Sprintf("new-%s-%d", env, i)
				entry := fmt.Sprintf("%d-0", 12+i)
				put("cmd.query", entry, next, strings.Replace(cmd, origin, next, 1))
				if tc.old != "" {
					put("reply", entry, next, strings.Replace(strings.Replace(last, origin, next, 1), tc.old, tc.replacement, 1))
				}
				r := read()
				if r.IndexedSameLogin || r.Queries[3].Origin != next || r.Queries[3].Problem != tc.problem {
					t.Fatal(i, r)
				}
			}
		})
	}
}
