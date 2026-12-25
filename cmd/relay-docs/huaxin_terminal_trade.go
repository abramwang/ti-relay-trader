package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/huaxin"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/traffic"
)

func (t *hxTerminal) orderRules(ctx context.Context, security string) (hxOrderRules, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	data, err := t.market.MetadataInstruments(ctx, url.Values{"security_ids": {security}, "limit": {"100"}})
	if err != nil || data.StatusCode != 200 {
		return hxOrderRules{}, errors.New("未取得 Meridian 证券目录")
	}
	raw, err := json.Marshal(data.Payload)
	if err != nil {
		return hxOrderRules{}, errors.New("Meridian 证券目录无效")
	}
	return hxReadOrderRules(raw, security)
}

func hxReadOrderRules(raw []byte, security string) (hxOrderRules, error) {
	var result struct {
		Error any `json:"error"`
		Meta  struct {
			Schema string `json:"schema_version"`
		} `json:"meta"`
		Rows []struct {
			Security string      `json:"security_id"`
			Exchange string      `json:"exchange"`
			Type     string      `json:"instrument_type"`
			Tick     json.Number `json:"price_tick"`
			Lot      *int64      `json:"round_lot"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Error != nil || result.Meta.Schema != "metadata_instrument.v2" {
		return hxOrderRules{}, errors.New("Meridian 证券目录无效")
	}
	if len(result.Rows) != 1 || result.Rows[0].Security != security {
		return hxOrderRules{}, fmt.Errorf("Meridian 证券目录未唯一匹配 %s", security)
	}
	row := result.Rows[0]
	_, exchange, _ := strings.Cut(security, ".")
	if !hxSecurity.MatchString(security) || row.Exchange != "" && row.Exchange != exchange {
		return hxOrderRules{}, errors.New("Meridian 证券市场与代码后缀不一致")
	}
	if row.Type != "stock" && row.Type != "etf" {
		return hxOrderRules{}, fmt.Errorf("不支持的证券品种 %s：华鑫仿真仅支持沪深股票和场内 ETF 二级市场买卖", security)
	}
	rules := hxOrderRules{tick: row.Tick.String(), kind: row.Type}
	if row.Lot != nil {
		rules.lot = *row.Lot
	} else if row.Type == "stock" {
		// Older stock catalog responses omitted the lot size.
		rules.lot = 100
	}
	return rules, nil
}

func (t *hxTerminal) submitRequest(ctx context.Context, a hxAction) (trading.SubmitOrderRequest, error) {
	price, qty, err := a.Order.validate(func(security string) (hxOrderRules, error) { return t.orderRules(ctx, security) })
	if err != nil {
		return trading.SubmitOrderRequest{}, err
	}
	symbol, exchange, _ := strings.Cut(a.Order.Security, ".")
	id := "hx-" + a.ID
	// Secondary-market ETF trades use S, not ETF creation/redemption (E).
	return trading.SubmitOrderRequest{AccountID: t.account, TradeDate: t.day, Symbol: symbol, Exchange: trading.Exchange(exchange),
		Price: price, Qty: qty, TradeSide: trading.TradeSide(a.Order.Side), BusinessType: trading.BusinessTypeStock,
		GatewayOrderID: id, ClientOrderID: id, IdempotencyKey: "order:" + t.account + ":" + id}, nil
}

func (t *hxTerminal) gateway(ctx context.Context, conn *redis.Conn) (redisstream.HuaxinTerminalState, error) {
	if t.unifiedOrders {
		h, _, err := redisstream.InspectHuaxinOrderGateway(ctx, conn, t.receiver, t.account, t.verify)
		return h, err
	}
	return redisstream.InspectHuaxinTerminal(ctx, conn, t.receiver, t.account, t.verify)
}

func (t *hxTerminal) trade(ctx context.Context, a hxAction) (hxResponse, error) {
	sender, err := huaxin.Sender(t.senderFile, t.receiver)
	if err != nil {
		return hxResponse{}, errors.New("华鑫仿真发送权限未核实")
	}
	cancel := a.Action != "submit"
	if !cancel && t.paused {
		return hxResponse{}, errors.New("新报单已暂停，未发送")
	}
	var order trading.SubmitOrderRequest
	if !cancel {
		order, err = t.submitRequest(ctx, a)
		if err != nil {
			return hxResponse{}, err
		}
	}
	conn := t.cache.Conn()
	defer conn.Close()
	h, err := t.gateway(ctx, conn)
	if err != nil {
		return hxResponse{}, err
	}
	if h.Session != a.Session || a.Session == "" {
		return hxResponse{}, errors.New("柜台会话已变化，未发送，请重新核对")
	}
	if t.day == "" || t.day != h.TradeDate {
		return hxResponse{}, errors.New("柜台交易日未核实或已变化，未发送")
	}
	if cancel && !h.Cancel || !cancel && !h.Submit {
		return hxResponse{}, errors.New("柜台未开放本操作，未发送")
	}
	if redisstream.CheckHuaxinTerminalIntake(ctx, t.db, conn, t.receiver, t.account) != nil {
		return hxResponse{}, errors.New("仿真收件位点未核实，未发送")
	}
	list := []hxTarget{{ID: order.GatewayOrderID}}
	if cancel {
		only := ""
		if a.Action == "cancel" {
			only = a.Target
			if only == "" {
				return hxResponse{}, errors.New("未指定撤单目标")
			}
		}
		list, err = t.targets(ctx, a.Session, only, "")
		if err != nil || len(list) == 0 || (a.Action == "cancel-all" && hxTargetKey(list) != a.Target) {
			return hxResponse{}, errors.New("可撤委托已变化或没有可撤目标，未发送，请刷新后核对")
		}
	}
	a.generation = h.Generation
	return t.applyBatch(ctx, a, list, func(ctx context.Context, idx int, target hxTarget) hxResult {
		return t.dispatch(ctx, sender, a, order, idx, target)
	})
}

// Never widen a confirmed snapshot. Each child has an independent command,
// result and limit check. Unknown publication stops the remainder.
func (t *hxTerminal) applyBatch(ctx context.Context, a hxAction, list []hxTarget, send func(context.Context, int, hxTarget) hxResult) (hxResponse, error) {
	var response hxResponse
	sent, unknown := 0, 0
	stop := ""
	for i, target := range list {
		if ctx.Err() != nil {
			stop = "操作已中断"
		}
		result := hxResult{Target: target.ID, Status: "skipped", Message: stop}
		if stop == "" {
			result = send(ctx, i, target)
		}
		switch result.Status {
		case "sent":
			sent++
		case "unknown":
			unknown++
			stop = "前笔发布待核对，剩余未发"
		case "blocked":
			stop = "前笔被阻断，剩余未发"
		}
		category := "交易"
		if result.Status != "sent" {
			category = "错误"
		}
		entry := hxRecord{Category: category, Message: fmt.Sprintf("%s %s %s · %s", a.ID, a.Action, target.ID, result.Message)}
		if err := t.record(append(result.monitoring, entry)...); err != nil {
			return hxResponse{}, err
		}
		result.monitoring = nil
		response.Results = append(response.Results, result)
	}
	name := map[string]string{"submit": "报单", "cancel": "撤单", "cancel-all": "一键撤单"}[a.Action]
	response.Message = fmt.Sprintf("%s：目标 %d 笔，已发 %d，未发 %d，待核对 %d", name, len(list), sent, len(list)-sent-unknown, unknown)
	return response, t.note("交易", response.Message)
}

func (t *hxTerminal) dispatch(ctx context.Context, sender config.Config, a hxAction, order trading.SubmitOrderRequest, idx int, target hxTarget) hxResult {
	req := fmt.Sprintf("hx-%s-%d", a.ID, idx)
	cmd := hxCommand{session: a.Session, generation: a.generation, request: req, target: target, order: order}
	if a.Action != "submit" {
		cmd.cancel = trading.CancelOrderRequest{AccountID: t.account, GatewayOrderID: target.ID, CancelID: req, IdempotencyKey: "cancel:" + t.account + ":" + req}
	}
	err := t.sendOrder(ctx, sender, &cmd)
	result := hxResult{Target: target.ID, Status: "sent", Message: cmd.summary(), monitoring: cmd.monitoring}
	if err != nil {
		result.Status, result.Message = "blocked", err.Error()
		if errors.Is(err, errHxChangedTarget) {
			result.Status = "skipped"
		} else if errors.Is(err, ledger.ErrSecuritiesCommandUncertain) {
			result.Status, result.Message = "unknown", req+" · 发布未证实，请查原指令，禁止重复发送"
		}
	}
	return result
}

var errHxChangedTarget = errors.New("委托状态变化或已有撤单，未发")

// Called under the account publisher lock for both terminal and API orders.
// An unscoped order cannot bypass a protected order. It can join the same
// verified window, but never start a separate allocation against those funds.
func (t *hxTerminal) reserveSubmission(ctx context.Context, lock *sql.Tx, cmd *hxCommand) error {
	p := cmd.reservation
	if p == nil {
		err := ledger.CheckReservedOrder(ctx, lock, t.account)
		window := t.window.Load()
		if err != nil && !errors.Is(err, ledger.ErrOrderCondition) {
			return err
		}
		if err == nil && (window == nil || window.Manifest.ValidUntil == nil || !time.Now().Before(*window.Manifest.ValidUntil)) {
			return nil
		}
		p, err = window.AccountReservation(string(t.receiver.Service.Environment), cmd.order, time.Now())
		if err != nil {
			return err
		}
		if err = t.validateSingle(ctx, &cmd.order, p, t.day); err != nil {
			return err
		}
		cmd.reservation = p
	}
	if p.AccountBasis == nil {
		return ledger.CheckReservedOrder(ctx, lock, t.account)
	}
	conn := t.cache.Conn()
	defer conn.Close()
	p.Previous = t.usage
	p.Buffer = t.buffer
	v, err := redisstream.ReadHuaxinSubmissionTraffic(ctx, t.db, conn, t.receiver, t.account, t.verify, p)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %s", ledger.ErrOrderCondition, v.FailureStage)
	case v.PublicationUnknown:
		return fmt.Errorf("%w: publication_unknown", ledger.ErrOrderCondition)
	case !v.Complete:
		return fmt.Errorf("%w: traffic_incomplete", ledger.ErrOrderCondition)
	case v.Paused:
		return fmt.Errorf("%w: submissions_paused", ledger.ErrOrderCondition)
	case v.AccountID != t.account || v.Session != cmd.session || v.Generation != cmd.generation ||
		v.Session != p.Session || v.Generation != p.Generation || v.TradeDate != p.Day:
		return fmt.Errorf("%w: reservation_binding", ledger.ErrOrderCondition)
	}
	t.day = v.TradeDate
	p.Revision = v.Revision
	p.Condition.LedgerRevision = v.Revision.AccountRevision
	p.Condition.PolicyRevision = v.PolicyRevision
	p.ValidUntil = v.ValidUntil
	return nil
}

// All single orders and every child of an emergency cancellation share
// the same account lock, WATCH guard, registration, limits and receipts.
func (t *hxTerminal) sendOrder(ctx context.Context, sender config.Config, cmd *hxCommand) error {
	cancel := cmd.cancel.AccountID != ""
	target := cmd.target
	lock, err := t.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("%w: 无法核对当日账本", traffic.ErrUnavailable)
	}
	defer lock.Rollback()
	var held bool
	err = lock.QueryRowContext(ctx, `SELECT current_database()=$1 AND
		EXISTS(SELECT 1 FROM accounts WHERE account_id=$2 AND broker_id='huaxin' AND enabled AND NOT trading_enabled)
		AND pg_try_advisory_xact_lock(hashtextextended('relay.securities-publisher:'||$2,0))`,
		t.receiver.Database.ExpectedName, t.account).Scan(&held)
	if err != nil || !held {
		return fmt.Errorf("%w: 仿真发送通道占用或账本不匹配", traffic.ErrUnavailable)
	}
	if t.conditional && !cancel {
		if err := t.reserveSubmission(ctx, lock, cmd); err != nil {
			return err
		}
	}
	current := func() bool {
		if !cancel {
			return true
		}
		// Inside WATCH this same cancel is already in the write-ahead journal.
		rows, err := t.targets(ctx, cmd.session, target.ID, cmd.cancel.IdempotencyKey)
		return err == nil && len(rows) == 1 && rows[0] == target
	}
	if !current() {
		return errHxChangedTarget
	}
	guard := func(ctx context.Context, c *redis.Conn) error {
		h, err := redisstream.InspectHuaxinPublication(ctx, c, t.receiver, t.account, t.verify, t.unifiedOrders)
		if err != nil || h.Session != cmd.session || h.Generation != cmd.generation || (cancel && !h.Cancel) || (!cancel && !h.Submit) || t.day == "" || t.day != h.TradeDate ||
			!current() || lock.QueryRowContext(ctx, "SELECT true").Scan(&held) != nil || !held {
			return ledger.ErrLedgerCaptureBinding
		}
		return nil
	}
	pub, err := redisstream.BindHuaxinTestOrderPublisher(sender, t.cache, guard)
	if err != nil {
		return orderflow.ErrMissingPublisher
	}
	defer pub.Close()
	s, err := orderflow.New(orderflow.Options{Config: sender, Ledger: huaxin.Ledger{Repository: ledger.NewRepository(t.db)}, Publisher: pub, VerifiedCounterDay: t.day})
	if err != nil || pub.Ready(ctx) != nil {
		return fmt.Errorf("%w: 会话、命令流或撤单目标已变化，未发", traffic.ErrUnavailable)
	}
	if t.note("交易", cmd.request+" · "+cmd.action()+" · "+target.ID+" · 准备发送") != nil {
		return fmt.Errorf("%w: %v", traffic.ErrUnavailable, errHxAudit)
	}
	if !cancel {
		cmd.submitted, err = s.SubmitOrder(ctx, cmd.order, orderflow.SubmitOptions{RequestID: cmd.request, Reservation: cmd.reservation})
	} else {
		opts := orderflow.CancelOptions{RequestID: cmd.request}
		if t.conditional {
			opts.ReservationScope = &ledger.CurrentBaselineScope{
				Environment: string(sender.Service.Environment), AccountID: t.account, GatewayID: t.account, BrokerID: "huaxin",
				TradeDate: strings.ReplaceAll(t.day, "-", ""), CounterSessionID: cmd.session, ConnectionGeneration: &cmd.generation,
			}
		}
		cmd.cancelled, err = s.CancelOrder(ctx, cmd.cancel, opts)
	}
	if errors.Is(err, traffic.ErrBlocked) || errors.Is(err, traffic.ErrUnavailable) || errors.Is(err, ledger.ErrOrderCondition) || errors.Is(err, ledger.ErrCurrentBaselineStale) {
		t.note("监测", cmd.request+" · "+err.Error())
		return err
	}
	if errors.Is(err, ledger.ErrSecuritiesCommandUncertain) || errors.Is(err, orderflow.ErrIdempotencyConflict) || errors.Is(err, orderflow.ErrDuplicateGatewayOrder) ||
		errors.Is(err, trading.ErrInvalidSchema) || errors.Is(err, orderflow.ErrOrderTerminalNotCancelable) ||
		errors.Is(err, orderflow.ErrOrderWithoutLeavesNotCancelable) {
		return err
	}
	_, entry, warning := cmd.receipt()
	if err != nil || entry == "" {
		return ledger.ErrSecuritiesCommandUncertain
	}
	v, observed := cmd.reservation.PublishedTraffic(ctx, t.db, entry)
	t.usage = cmd.reservation.ConfirmedIndex()
	if cmd.reservation.BufferReached() {
		cmd.monitoring = append(cmd.monitoring, hxRecord{Category: "监测", Message: cmd.request + " · 触及资金缓冲（仅观测，未额外扣款）"})
	}
	if !observed {
		v, err = t.scope().Snapshot(ctx, t.db)
	}
	if err == nil && v.Counts != nil {
		c := v.Counts
		cmd.monitoring = append(cmd.monitoring, hxRecord{Category: "监测", Message: fmt.Sprintf("%s · 报单 %d，撤单 %d，单日申报 %d/%d，滚动 1 秒 %d/%d · %s", cmd.request, c.Orders, c.Cancels, c.Orders+c.Cancels, v.Limits.Daily, c.Second, v.Limits.Second, warning)})
	}
	return nil
}
