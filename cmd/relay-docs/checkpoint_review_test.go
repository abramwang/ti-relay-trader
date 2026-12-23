package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/redisstream"
)

func TestCheckpointReviewIsolated(t *testing.T) {
	pg, binary := profileTestInputs(t)
	ctx := t.Context()
	url, cache, _, _ := profileRedis(t, binary)
	_, db := profilePG(t, pg, "checkpoint_review")
	const prefix = "relay:prod:v1:huaxin:demo"
	cfg := config.Default()
	cfg.Service.Environment = config.EnvironmentProduction
	cfg.Database.ExpectedName = "checkpoint_review"
	cfg.Redis.URL, cfg.Redis.Env = url, "prod"
	cfg.Accounts = []config.AccountRouteConfig{{BrokerID: "huaxin", AccountID: "demo", GatewayID: "demo", StreamPrefix: prefix, Enabled: true}}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO accounts(account_id,broker_id) VALUES ('demo','huaxin')")
	seed := func(role, message, body string) {
		t.Helper()
		key := prefix + ":" + role
		if err := cache.XAdd(ctx, &redis.XAddArgs{Stream: key, ID: "12-0", Values: map[string]any{"body": "tail"}}).Err(); err != nil {
			t.Fatal(err)
		}
		meta, err := json.Marshal(map[string]any{
			"last_batch_parse_errors": 0, "last_batch_ledger_errors": 0, "last_batch_data_quality": 0, "last_batch_dead_letters": 0,
			"last_error_stream_id": "11-0", "active_error": map[string]any{"stream_id": "11-0", "code": "CHECKPOINT_ERROR",
				"message": message, "observed_at": time.Now().Add(-48 * time.Hour)},
		})
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO stream_checkpoints(stream_key,stream_role,last_stream_id,last_processed_at,last_error,error_count,metadata)
			VALUES($1,$2,'12-0',now()-interval '1 hour',$3,1,$4)`, key, role, message, meta)
		exec(`INSERT INTO raw_stream_messages(stream_key,stream_role,stream_id,direction,account_id,
			message_type,event_type,action,gateway_order_id,origin_message_id,body,body_text)
			SELECT $1,$2,'11-0','out','demo',b->>'message_type',b->>'event_type',b->>'action',b->>'gateway_order_id',
			  b->>'origin_message_id',b,$3 FROM (SELECT $3::text::jsonb b) v`, key, role, body)
	}
	check := func(role, message, digest string) {
		t.Helper()
		var active bool
		var saved string
		err := db.QueryRowContext(ctx, `SELECT metadata->'active_error'<>'null'::jsonb,
			coalesce(metadata#>>'{last_recovered_error,review,review_sha256}','') FROM stream_checkpoints
			WHERE stream_key=$1 AND last_stream_id='12-0' AND last_error=$2 AND error_count=1`, prefix+":"+role, message).Scan(&active, &saved)
		if err != nil || active != (digest == "") || saved != digest {
			t.Fatalf("%s: active=%v review=%s err=%v", role, active, saved, err)
		}
	}
	review := func(reply, digest string, wantErr bool) map[string]any {
		t.Helper()
		out, err := redisstream.ReviewHistoricalCheckpoint(ctx, cfg, db, "demo", "11-0", reply, digest, nil)
		if (err != nil) != wantErr || (!wantErr && out["applied"] != (digest != "")) {
			t.Fatalf("report=%v err=%v", out, err)
		}
		return out
	}
	const envelope = `{"protocol":"relay.stream.v1","routing":{"env":"prod","account_id":"demo","broker_id":"huaxin","gateway_id":"demo"},`
	const rejection = "11-0: order not found: demo/2025-01-10/external-huaxin-fixture"
	seed("event", rejection, envelope+`"message_type":"event","message_id":"sample","event_type":"order.event",
	"gateway_order_id":"external-huaxin-fixture","correlation_id":"external-huaxin-fixture",
	"adapter_context":{"order_status_name":"fail","order_status_code":-10,"nDealtVol":0,"nFee":0,"nTotalWithDrawnVol":0},
	"payload":{"trade_date":"20250110","gateway_order_id":"external-huaxin-fixture","business_type":"S",
	"gateway_status":"rejected","is_terminal":true,"adapter_status_code":-10,"reject_code":"BROKER_REJECTED",
	"symbol":"600000","exchange":"SH","trade_side":"S","fee":0,"cum_filled_qty":0,"order_qty":0,"leaves_qty":0}}`)
	hash := review("", "", false)["review_sha256"].(string)
	review("", strings.Repeat("a", 64), true)
	exec(`INSERT INTO raw_stream_messages(stream_key,stream_role,stream_id,direction,account_id,gateway_order_id)
		VALUES($1,'event','10-0','out','demo','external-huaxin-fixture')`, prefix+":event")
	review("", hash, true)
	check("event", rejection, "")
	exec("DELETE FROM raw_stream_messages WHERE stream_id='10-0'")
	review("", hash, false)
	check("event", rejection, hash)
	review("", hash, true)

	// Replace the isolated fixture, not the worker's actual cursor or stream.
	exec("DELETE FROM stream_checkpoints WHERE stream_key=$1", prefix+":event")
	exec("DELETE FROM raw_stream_messages WHERE stream_key=$1", prefix+":event")
	if err := cache.Del(ctx, prefix+":event").Err(); err != nil {
		t.Fatal(err)
	}
	const missing = " payload incomplete for ledger write: missing symbol, ordinary trade_side"
	const eventErr, replyErr = "11-0: fill.event" + missing, "11-0: fill_page" + missing
	const item = `{"gateway_order_id":"external-huaxin-native-8","account_id":"native","order_stream_id":"8",
	"trade_date":"20250110","order_id":7,"fill_id":"candidate","match_timestamp":100,"exchange":"SH",
	"symbol":"","business_type":"E","trade_side":"P","price":23.15,"qty":1,"record_type":"trade_fill","is_transfer":false}`
	exec(`INSERT INTO raw_stream_messages(stream_key,stream_role,stream_id,direction,account_id,origin_message_id,body)
		VALUES($1,'cmd.query','1-0','in','demo','query',
		'{"protocol":"relay.stream.v1","message_type":"command","action":"fill.list.query","message_id":"query","payload":{"account_id":"demo"}}')`, prefix+":cmd.query")
	seed("event", eventErr, envelope+`"message_type":"event","event_type":"fill.event",
	"gateway_order_id":"external-huaxin-native-8","payload":`+item+"}")
	seed("reply", replyErr, envelope+`"message_type":"reply","status":"completed","chunk":{"is_last":true},
	"origin_message_id":"query","action":"fill.list.query","result_type":"fill_page","payload":{"item_count":2,"items":[`+item+`,
	{"trade_date":"20250110","gateway_order_id":"normal","fill_id":"ordinary","record_type":"trade_fill","is_transfer":false,
	"business_type":"S","trade_side":"B","symbol":"600000","exchange":"SH","qty":100,"price":10}],
	"component_transfer_count":1,"component_transfers":[{"record_type":"etf_component_transfer","is_transfer":true,
	"gateway_order_id":"external-huaxin-native-8","trade_date":"20250110","fill_id":"component","trade_side":"P","business_type":"E",
	"component_symbol":"588000","component_exchange":"SH","component_qty":10000,"qty":10000,"price":0}]}}`)
	exec(`INSERT INTO orders(account_id,trade_date,gateway_order_id,order_id,order_stream_id,symbol,exchange,
		trade_side,business_type,order_qty,cum_filled_qty,limit_price,status,is_terminal) VALUES
		('demo','2025-01-10','external-huaxin-native-8',7,'8','588000','SH','P','E',10000,10000,1,'filled',true),
		('demo','2025-01-10','normal',9,'10','600000','SH','B','S',100,100,10,'filled',true)`)
	exec(`INSERT INTO etf_component_transfers(account_id,trade_date,gateway_order_id,fill_id,symbol,exchange,trade_side,business_type,
		qty,component_symbol,component_exchange,component_qty)
		VALUES('demo','2025-01-10','external-huaxin-native-8','component','588000','SH','P','E',10000,'588000','SH',10000)`)
	review("11-0", "", true) // ordinary fill absent
	exec(`INSERT INTO fills(account_id,trade_date,gateway_order_id,fill_id,symbol,exchange,trade_side,business_type,qty,price)
		VALUES('demo','2025-01-10','normal','ordinary','600000','SH','B','S',100,10)`)
	out := review("11-0", "", false)
	if out["cash_settlement_verified"] != false {
		t.Fatal("unproven settlement")
	}
	hash = out["review_sha256"].(string)
	exec("UPDATE etf_component_transfers SET component_qty=9000")
	review("11-0", hash, true)
	exec("UPDATE etf_component_transfers SET component_qty=10000")
	exec(`CREATE FUNCTION skip_reply() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END; $$`)
	exec(`CREATE TRIGGER skip_reply BEFORE UPDATE ON stream_checkpoints FOR EACH ROW
		WHEN (old.stream_role='reply') EXECUTE FUNCTION skip_reply()`)
	review("11-0", hash, true)
	check("event", eventErr, "")
	check("reply", replyErr, "")
	exec("DROP TRIGGER skip_reply ON stream_checkpoints")
	review("11-0", hash, false)
	check("event", eventErr, hash)
	check("reply", replyErr, hash)
}
