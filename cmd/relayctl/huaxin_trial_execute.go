package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
)

var errTrialSender = errors.New("a separate private trading-enabled single-account TEST sender matching the receiver is required")

func trialSender(path string, receiver config.Config) (config.Config, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return config.Config{}, errTrialSender
	}
	f, err := os.Open(path)
	if err != nil {
		return config.Config{}, errTrialSender
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
		return config.Config{}, errTrialSender
	}
	catalog, err := config.DecodeAccountRoutes(f)
	if err != nil || len(catalog.AccountIDs()) != 1 {
		return config.Config{}, errTrialSender
	}
	senders, err := catalog.SecuritiesAPIConfigs()
	if err != nil || len(senders) != 1 {
		return config.Config{}, errTrialSender
	}
	cfg := senders[0]
	if !receiver.TestReceiveOnly() || receiver.Service.Environment != config.EnvironmentTest || len(receiver.Accounts) != 1 ||
		cfg.Service.Environment != config.EnvironmentTest || cfg.Redis.Env != "test" || !cfg.ValidSecuritiesRegistrationScope() ||
		!cfg.Service.SecuritiesCommandRegistration || cfg.Operations.CredentialAdminEnabled || cfg.AutoRefreshEnabled() ||
		cfg.AccountProfile() != receiver.AccountProfile() || cfg.Worker.HealthURL != receiver.Worker.HealthURL ||
		cfg.Redis.ProfileSourceID != receiver.Redis.ProfileSourceID || cfg.Redis.URL != receiver.Redis.URL ||
		cfg.Database.ExpectedName != receiver.Database.ExpectedName || cfg.Database.DSN != receiver.Database.DSN || len(cfg.Accounts) != 1 {
		return config.Config{}, errTrialSender
	}
	a := cfg.Accounts[0]
	if !a.Enabled || !a.TradingEnabled || a.BrokerID != "huaxin" || a.GatewayID != a.AccountID || a.AccountID == "" || a.StreamPrefix != "relay:test:v1:huaxin:"+a.AccountID {
		return config.Config{}, errTrialSender
	}
	a.TradingEnabled = false
	if !reflect.DeepEqual(a, receiver.Accounts[0]) {
		return config.Config{}, errTrialSender
	}
	return cfg, nil
}

// Permission belongs to the independent manual sender only. Do not upsert
// its temporary settings into the worker's account or erase existing tags.
type trialLedger struct{ *ledger.Repository }

func (r trialLedger) UpsertAccount(ctx context.Context, a trading.Account) error {
	return r.RequireReceiptAccount(ctx, a.AccountID, a.BrokerID)
}

func executeHuaxinTrial(ctx context.Context, db *sql.DB, receiver config.Config, boundary *redisstream.TestTrialBoundary, account, path string, p redisstream.TestOrderPreview, snap trialSnapshot, out *json.Encoder) error {
	cfg, err := trialSender(path, receiver)
	if err != nil {
		return err
	}
	day := p.ObservationDay
	// One deterministic pair per account and day, irrespective of user input,
	// requested security, OC restarts or the number of local invocations.
	id := fmt.Sprintf("hxtrial-%s-%x", strings.ReplaceAll(day, "-", ""), sha256.Sum256([]byte(account)))[:28]
	lock, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return errors.New("TEST publisher unavailable")
	}
	defer lock.Rollback()
	var acquired bool
	if err = lock.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('relay.securities-publisher:'||$1,0))`, account).Scan(&acquired); err != nil || !acquired {
		return errors.New("TEST publisher busy")
	}
	if err := checkTrialLedger(ctx, lock, account, day, p, boundary); err != nil {
		return err
	}
	repo := ledger.NewRepository(db)
	if _, err := repo.GetOrder(ctx, account, id); !errors.Is(err, ledger.ErrOrderNotFound) {
		return errors.New("trial identity not unused; inspect original order")
	}
	price, err := strconv.ParseFloat(p.Plan.Price, 64)
	if err != nil {
		return errTrialSender
	}
	amount := trading.SubmitOrderRequest{AccountID: account, GatewayOrderID: id, ClientOrderID: id, IdempotencyKey: "order:" + account + ":" + id,
		TradeDate: day, Symbol: strings.TrimSuffix(p.Plan.SecurityID, ".SH"), Exchange: trading.ExchangeSH, TradeSide: trading.TradeSideBuy,
		BusinessType: trading.BusinessTypeStock, Qty: 100, Price: price}
	var submittedID, submitMessage string
	guard := func(ctx context.Context, conn *redis.Conn) error {
		if err := boundary.Check(ctx, conn, submittedID); err != nil {
			return err
		}
		var held bool
		if err := lock.QueryRowContext(ctx, "SELECT current_database()=$1", cfg.Database.ExpectedName).Scan(&held); err != nil || !held {
			return errTrialSender
		}
		if submittedID == "" {
			return checkTrialPrice(snap, p, time.Now(), cfg.Accounts[0])
		}
		return verifyWorkingEvent(ctx, lock, amount, submitMessage, boundary.Session)
	}
	publisher, err := redisstream.OpenTestTrialPublisher(cfg, guard)
	if err != nil {
		return errTrialSender
	}
	defer publisher.Close()
	service, err := orderflow.New(orderflow.Options{Config: cfg, Ledger: trialLedger{repo}, Publisher: publisher})
	if err != nil {
		return errTrialSender
	}
	// Check before creating the local draft as well as inside WATCH.
	if err := publisher.Ready(ctx); err != nil {
		return err
	}
	if err := out.Encode(map[string]any{"event": "trial_identity", "gateway_order_id": id, "account_id": account}); err != nil {
		return err
	}
	submit, err := service.SubmitOrder(ctx, amount, orderflow.SubmitOptions{RequestID: id + "-buy"})
	if err != nil || submit.Replayed || submit.StreamID == "" {
		return errors.New("trial submit not proven; inspect original identity, do not retry")
	}
	submittedID, submitMessage = submit.StreamID, submit.MessageID
	// If stdout fails after submission, still try to protect the working
	// order. Never publish a cancellation just because a receipt arrived.
	emitErr := out.Encode(map[string]any{"event": "submit_published", "message_id": submit.MessageID, "entry_id": submit.StreamID})
	err = followTrial(ctx, service, repo, amount, submit.MessageID, boundary.Session, publisher.Ready, out)
	return errors.Join(emitErr, err)
}

func checkTrialPrice(s trialSnapshot, p redisstream.TestOrderPreview, now time.Time, a config.AccountRouteConfig) error {
	price, err := s.price(p.Plan.SecurityID, p.ObservationDay, now)
	if err != nil {
		return err
	}
	if price != p.Plan.Price || p.Plan.Qty != 100 || p.Plan.Side != "B" {
		return errors.New("trial quote or intent changed")
	}
	if a.OrderEntrySchedule != nil {
		active, _, err := a.OrderEntrySchedule.ActiveAt(now)
		if err != nil || !active {
			return errors.New("outside configured TEST schedule")
		}
	}
	return nil
}

type trialLedgerReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func checkTrialLedger(ctx context.Context, tx trialLedgerReader, account, day string, p redisstream.TestOrderPreview, b *redisstream.TestTrialBoundary) error {
	var clean bool
	err := tx.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM accounts WHERE account_id=$1 AND broker_id='huaxin' AND enabled AND NOT trading_enabled)
		AND NOT EXISTS(SELECT 1 FROM orders WHERE account_id=$1 AND trade_date>=$2::date)
		AND NOT EXISTS(SELECT 1 FROM fills WHERE account_id=$1 AND trade_date>=$2::date)
		AND NOT EXISTS(SELECT 1 FROM order_cancel_attempts WHERE account_id=$1 AND trade_date>=$2::date)
		AND NOT EXISTS(SELECT 1 FROM securities_command_intents WHERE account_id=$1 AND (registered_at AT TIME ZONE 'Asia/Shanghai')::date>=$2::date)
		AND NOT EXISTS(SELECT 1 FROM raw_stream_messages WHERE account_id=$1 AND stream_role IN ('event','cmd.trade')
			AND (received_at AT TIME ZONE 'Asia/Shanghai')::date>=$2::date)
		AND NOT EXISTS(SELECT 1 FROM raw_stream_messages WHERE account_id=$1 AND stream_role='hb'
			AND received_at >= $3 AND (body#>>'{payload,counter_session_id}' IS DISTINCT FROM $4 OR parse_error IS NOT NULL))
		AND EXISTS(SELECT 1 FROM raw_stream_messages WHERE account_id=$1 AND stream_role='hb'
			AND received_at BETWEEN $3::timestamptz-interval '30 seconds' AND $3 AND body#>>'{payload,counter_session_id}'=$4)`,
		account, day, p.Sources[0].LastProduced, b.Session).Scan(&clean)
	if err != nil {
		return errors.New("trial ledger read failed")
	}
	if !clean {
		return errors.New("today's trial ledger has activity or session continuity is unproven")
	}
	return nil
}

func verifyWorkingEvent(ctx context.Context, tx trialLedgerReader, req trading.SubmitOrderRequest, message, session string) error {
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

type trialOrders interface {
	GetOrder(context.Context, string, string) (trading.Order, error)
}

type trialCanceller interface {
	CancelOrder(context.Context, trading.CancelOrderRequest, orderflow.CancelOptions) (orderflow.CancelOrderResult, error)
}

func followTrial(ctx context.Context, service trialCanceller, repo trialOrders, req trading.SubmitOrderRequest, message, session string, ready func(context.Context) error, out *json.Encoder) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	cancelSent := false
	for {
		select {
		case <-ctx.Done():
			return errors.New("trial outcome unresolved; inspect original order and cancellation")
		case <-ticker.C:
		}
		o, err := repo.GetOrder(ctx, req.AccountID, req.GatewayOrderID)
		if err != nil || o.AccountID != req.AccountID || o.GatewayOrderID != req.GatewayOrderID || o.TradeDate != req.TradeDate ||
			o.Symbol != req.Symbol || o.Exchange != req.Exchange || o.TradeSide != req.TradeSide || o.OrderQty != req.Qty || o.LimitPrice != req.Price {
			return errors.New("trial order projection unverified; inspect original identity")
		}
		if o.IsTerminal || o.Status.Terminal() || o.CumFilledQty > 0 {
			result := map[string]any{
				"event": "order_observed", "gateway_order_id": o.GatewayOrderID,
				"status": o.Status, "terminal": o.IsTerminal, "filled_qty": o.CumFilledQty,
				"leaves_qty": o.LeavesQty, "cancel_published": cancelSent, "code": o.RejectCode, "message": o.RejectMessage,
			}
			if o.AdapterStatusCode != 0 {
				result["adapter_status_code"] = o.AdapterStatusCode
			}
			if o.AdapterStatusName != "" {
				result["adapter_status_name"] = o.AdapterStatusName
			}
			return out.Encode(result)
		}
		if cancelSent || o.Status != trading.OrderStatusWorking || o.OrderID <= 0 || o.OrderStreamID == "" {
			continue
		}
		if message == "" || session == "" || o.OriginMessageID != message || o.CounterSessionID != session || o.LeavesQty != req.Qty {
			return errors.New("working order association not verified; no cancellation sent")
		}
		// An event can arrive before OC acknowledges the submit. Only
		// repeat the read-only check, never the cancellation itself.
		if err := ready(ctx); errors.Is(err, redisstream.ErrTrialAwaitingAck) {
			continue
		} else if err != nil {
			return err
		}
		id := req.GatewayOrderID + "-cancel"
		result, err := service.CancelOrder(ctx, trading.CancelOrderRequest{AccountID: req.AccountID, GatewayOrderID: req.GatewayOrderID, CancelID: id, IdempotencyKey: "cancel:" + req.AccountID + ":" + id}, orderflow.CancelOptions{RequestID: id})
		if err != nil || result.Replayed || result.StreamID == "" {
			return errors.New("trial cancellation not proven; inspect original identity, do not retry")
		}
		cancelSent = true
		if err := out.Encode(map[string]any{"event": "cancel_published", "message_id": result.MessageID, "entry_id": result.StreamID}); err != nil {
			return err
		}
	}
}
