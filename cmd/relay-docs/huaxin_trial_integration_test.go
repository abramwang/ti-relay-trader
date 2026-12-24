package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/db/migrations"
	"ti-relay-trader/internal/huaxin"
	"ti-relay-trader/internal/huaxin/testfixture"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
)

// Only the scratch Postgres harness and a private socket. No endpoints,
// accounts, prices or grants are read from an installed service.
func TestHuaxinTrialIsolated(t *testing.T) {
	dsn, bin := os.Getenv("RELAY_POSITION_BASELINE_ISOLATED_DATABASE_URL"), os.Getenv("RELAY_BASELINE_LOCAL_REDIS_SERVER")
	if dsn == "" || bin == "" {
		t.Skip("requires isolated PostgreSQL and Redis")
	}
	ctx := t.Context()
	pg, err := pgx.ParseConfig(dsn)
	if err != nil || !strings.HasPrefix(pg.Host, "/tmp/relay-position-baseline-pg.") || pg.User != "relay_baseline_test" || len(pg.Fallbacks) != 0 || !filepath.IsAbs(bin) {
		t.Fatal("non-isolated test inputs")
	}
	admin := stdlib.OpenDB(*pg)
	defer admin.Close()
	if _, err = admin.ExecContext(ctx, "CREATE DATABASE hx_trial_test"); err != nil {
		t.Fatal(err)
	}
	local := fmt.Sprintf("postgres://relay_baseline_test@localhost:%d/hx_trial_test?host=%s&sslmode=disable", pg.Port, url.QueryEscape(pg.Host))
	db, err := sql.Open("pgx", local)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ms, err := migrations.LoadDir("../../migrations/postgres")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = migrations.NewRunner(db).Up(ctx, ms); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "trial.sock")
	proc := exec.Command(bin, "--port", "0", "--unixsocket", sock, "--dir", dir, "--save", "", "--appendonly", "no", "--daemonize", "no")
	if err = proc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { proc.Process.Kill(); proc.Wait() }()
	c := redis.NewClient(&redis.Options{Network: "unix", Addr: sock, MaxRetries: -1})
	defer c.Close()
	for deadline := time.Now().Add(5 * time.Second); ; {
		info, err := c.Info(ctx, "server").Result()
		if err == nil && strings.Contains(info, fmt.Sprintf("process_id:%d\r\n", proc.Process.Pid)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("private Redis unavailable", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	receiver, raw := testfixture.Profile(t, local)
	sender, err := huaxin.Sender(testfixture.PrivateFile(t, raw), receiver)
	if err != nil {
		t.Fatal(err)
	}
	sender.Redis.URL = "unix://" + sock
	route := sender.Accounts[0]
	streams := redisstream.NewStreams(route.StreamPrefix)
	repo := ledger.NewRepository(db)
	if _, err = db.ExecContext(ctx, `INSERT INTO accounts(account_id,broker_id,status,enabled,trading_enabled,tags)
		VALUES('demo','huaxin','enabled',true,false,'{"marker":"original"}')`); err != nil {
		t.Fatal(err)
	}
	change := false
	guard := func(context.Context, *redis.Conn) error { return nil }
	for _, options := range []*redis.Options{
		{Network: "unix", Addr: sock}, // implicit retries
		{Network: "unix", Addr: sock, MaxRetries: -1, DB: 1},
		{Network: "unix", Addr: sock + ".other", MaxRetries: -1},
	} {
		wrong := redis.NewClient(options)
		_, err := redisstream.BindHuaxinTestOrderPublisher(sender, wrong, guard)
		wrong.Close()
		if err == nil {
			t.Fatal("unsafe or mismatched Redis pool accepted")
		}
	}
	borrowed, err := redisstream.BindHuaxinTestOrderPublisher(sender, c, guard)
	if err != nil || borrowed.Close() != nil || c.Ping(ctx).Err() != nil {
		t.Fatal("publisher must not close account pool", err)
	}
	pub, err := redisstream.OpenHuaxinTestOrderPublisher(sender, func(ctx context.Context, _ *redis.Conn) error {
		if change {
			return c.Set(ctx, redisstream.ProfileSourceKey, "changed", 0).Err()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	if _, err := pub.PublishCommandBodyOnce(ctx, streams.CmdTrade, []byte("{}")); err == nil || c.Exists(ctx, streams.CmdTrade).Val() != 0 {
		t.Fatal("recreated missing command stream")
	}
	if err := c.XGroupCreateMkStream(ctx, streams.CmdTrade, "demo", "0").Err(); err != nil {
		t.Fatal(err)
	}
	change = true
	if _, err := pub.PublishCommandBodyOnce(ctx, streams.CmdTrade, []byte("{}")); err == nil || c.XLen(ctx, streams.CmdTrade).Val() != 0 {
		t.Fatal("WATCH conflict did not block publication")
	}
	change = false
	writer := huaxin.Ledger{Repository: repo}
	service, err := orderflow.New(orderflow.Options{Config: sender, Ledger: writer, Publisher: pub})
	if err != nil {
		t.Fatal(err)
	}
	req := trading.SubmitOrderRequest{AccountID: "demo", GatewayOrderID: "trial", ClientOrderID: "trial", IdempotencyKey: "order:demo:trial",
		TradeDate: "2026-12-16", Symbol: "600000", Exchange: "SH", TradeSide: "B", BusinessType: "S", Qty: 100, Price: 10.01}
	submit, err := service.SubmitOrder(ctx, req, orderflow.SubmitOptions{RequestID: "trial-buy"})
	if err != nil || submit.Replayed || submit.StreamID == "" {
		t.Fatal("submit", err)
	}
	if err = verifyWorkingEvent(ctx, db, req, submit.MessageID, "current"); err == nil {
		t.Fatal("draft qualified for cancellation")
	}
	body := fmt.Sprintf(`{"protocol":"relay.stream.v1","message_type":"event","message_id":"event-1","event_type":"order.event",
		"origin_message_id":%q,"request_id":"trial-buy","idempotency_key":"order:demo:trial","gateway_order_id":"trial",
		"produced_at":"2026-12-16T10:00:00+08:00","routing":{"env":"test","broker_id":"huaxin","gateway_id":"demo","account_id":"demo"},
		"payload":{"gateway_order_id":"trial","order_id":42,"order_stream_id":"exchange","counter_session_id":"current",
		"account_id":"demo","symbol":"600000","exchange":"SH","trade_side":"B","business_type":"S","order_qty":100,
		"cum_filled_qty":0,"leaves_qty":100,"limit_price":10.01,"gateway_status":"working","is_terminal":false,"trade_date":"2026-12-16"}}`, submit.MessageID)
	res := redisstream.ProcessLedgerEntry(ctx, writer, streams.Event, "123-0", map[string]any{"body": body})
	if res.OrderEvents != 1 || res.LedgerErrors != 0 || res.Archived != 1 {
		t.Fatal(res)
	}
	if err = verifyWorkingEvent(ctx, db, req, submit.MessageID, "current"); err != nil {
		t.Fatal("real projection", err)
	}
	if err = verifyWorkingEvent(ctx, db, req, submit.MessageID, "other"); err == nil {
		t.Fatal("prior session qualified")
	}
	o, err := repo.GetOrder(ctx, "demo", "trial")
	if err != nil || o.OriginMessageID != submit.MessageID || o.CounterSessionID != "current" || o.TradeDate != req.TradeDate || o.OrderID != 42 || o.OrderStreamID != "exchange" || o.Status != "working" {
		t.Fatal(o, err)
	}
	cancel := trading.CancelOrderRequest{AccountID: "demo", GatewayOrderID: "trial", CancelID: "trial-cancel", IdempotencyKey: "cancel:demo:trial-cancel"}
	cr, err := service.CancelOrder(ctx, cancel, orderflow.CancelOptions{RequestID: "trial-cancel"})
	if err != nil || cr.StreamID == "" || cr.Replayed {
		t.Fatal("cancel", err)
	}
	if again, err := service.CancelOrder(ctx, cancel, orderflow.CancelOptions{RequestID: "trial-cancel"}); err != nil || !again.Replayed {
		t.Fatal("replay", err)
	}
	rows, err := c.XRange(ctx, streams.CmdTrade, "-", "+").Result()
	if err != nil || len(rows) != 2 {
		t.Fatal("unexpected publications", len(rows), err)
	}
	store, err := repo.SecuritiesCommandStore("hx_trial_test")
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{submit.MessageID, cr.MessageID} {
		r, err := store.GetByMessage(ctx, "demo", id)
		if err != nil || r.State != "published" || r.StreamID == nil || *r.StreamID != rows[i].ID || rows[i].Values["body"] != r.Body {
			t.Fatal("journal mismatch", i, err)
		}
	}
	var preserved bool
	t.Run("manual_terminal", func(t *testing.T) {
		receiver.Redis.URL = sender.Redis.URL
		hxIntegration(t, db, c, receiver, sender)
	})
	if err = db.QueryRowContext(ctx, `SELECT NOT trading_enabled AND tags->>'marker'='original' FROM accounts WHERE account_id='demo'`).Scan(&preserved); err != nil || !preserved {
		t.Fatal("account mutated", err)
	}
	t.Run("simulation_fill_day", func(t *testing.T) {
		for i, first := range []bool{true, false} {
			key := fmt.Sprintf("sim-fill-%d", i)
			order := o
			order.GatewayOrderID, order.ClientOrderID, order.TradeDate = key, key, "2046-09-01"
			order.OrderStreamID, order.IdempotencyKey, order.OriginMessageID = key, key, key
			order.AdapterContext = map[string]any{"broker_trade_date": "20460901", "relay_trade_date_source": "broker_trade_date", "relay_reported_trade_date": "20261224"}
			if err := repo.UpsertOrder(ctx, order); err != nil {
				t.Fatal(err)
			}
			header := `{"protocol":"relay.stream.v1","produced_at":"2026-12-24T15:48:00+08:00",
				"routing":{"env":"test","broker_id":"huaxin","gateway_id":"demo","account_id":"demo"},`
			item := fmt.Sprintf(`"gateway_order_id":%q,"order_stream_id":%q,"order_id":42,
				"symbol":"600000","exchange":"SH","trade_side":"B","business_type":"S","price":4.99,"qty":100,
				"trade_date":"20261224","matched_at":"2026-12-24T15:47:48+08:00"`, key, key)
			event := header + fmt.Sprintf(`"message_type":"event","event_type":"fill.event","message_id":"evt-%d",
				"payload":{%s,"fill_id":"361","adapter_context":{"broker_trade_date":"20460901"}}}`, i, item)
			page := header + fmt.Sprintf(`"message_type":"reply","action":"fill.list.query","message_id":"page-%d",
				"result_type":"fill_page","status":"completed","chunk":{"is_last":true},"payload":{"items":[{%s,"fill_id":"    361"}]}}`, i, item)
			for _, isEvent := range []bool{first, !first} {
				stream, raw := streams.Reply, page
				if isEvent {
					stream, raw = streams.Event, event
				}
				got := redisstream.ProcessLedgerEntry(ctx, writer, stream, fmt.Sprintf("1798098498918-%d", i), map[string]any{"body": raw})
				if got.LedgerErrors != 0 || got.Fills != 1 || got.Archived != 1 {
					t.Fatal(got)
				}
			}
			var ok bool
			if err := db.QueryRowContext(ctx, `SELECT count(*)=1 AND bool_and(trade_date='2046-09-01' AND fill_id='361'
				AND matched_at='2026-12-24T15:47:48+08:00' AND adapter_context->>'relay_reported_trade_date'='20261224')
				FROM fills WHERE account_id='demo' AND gateway_order_id=$1`, key).Scan(&ok); err != nil || !ok {
				t.Fatal("event/query duplicate or lost original calendar date", err)
			}
		}
	})
}

func verifyWorkingEvent(ctx context.Context, tx *sql.DB, req trading.SubmitOrderRequest, message, session string) error {
	var working bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM order_events e
		JOIN orders o USING(account_id,trade_date,gateway_order_id)
		JOIN raw_stream_messages r ON r.stream_key=e.stream_key AND r.stream_id=e.stream_id
		WHERE e.account_id=$1 AND e.trade_date=$2::date AND e.gateway_order_id=$3
		  AND e.status='working' AND e.origin_message_id=$4
		  AND r.account_id=e.account_id AND r.stream_role='event' AND r.event_type='order.event'
		  AND r.gateway_order_id=e.gateway_order_id
		  AND r.parse_error IS NULL AND r.origin_message_id=$4
		  AND o.status='working' AND NOT o.is_terminal AND o.cum_filled_qty=0
		  AND o.leaves_qty=$5 AND o.adapter_context->>'counter_session_id'=$6
	) AND NOT EXISTS (
		SELECT 1 FROM fills WHERE account_id=$1 AND trade_date=$2::date AND gateway_order_id=$3
	)`, req.AccountID, req.TradeDate, req.GatewayOrderID, message, req.Qty, session).Scan(&working)
	if err != nil || !working {
		return errors.New("no verified working event or fill already observed; no cancel issued")
	}
	return nil
}
