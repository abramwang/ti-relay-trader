package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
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

var hxMainBoard = regexp.MustCompile(`^(60[0135][0-9]{3}\.SH|00[0-3][0-9]{3}\.SZ)$`)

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
			Lot      int64       `json:"round_lot"`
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
	if row.Exchange != "" && row.Exchange != exchange {
		return hxOrderRules{}, errors.New("Meridian 证券市场与代码后缀不一致")
	}
	switch {
	case row.Type == "stock" && hxMainBoard.MatchString(security):
		return hxOrderRules{tick: row.Tick.String(), lot: 100}, nil
	case row.Type == "etf":
		return hxOrderRules{tick: row.Tick.String(), lot: row.Lot}, nil
	default:
		return hxOrderRules{}, fmt.Errorf("不支持的证券品种 %s：华鑫仿真仅支持沪深主板股票和场内 ETF 二级市场买卖", security)
	}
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
		if err := t.note(category, fmt.Sprintf("%s %s %s · %s", a.ID, a.Action, target.ID, result.Message)); err != nil {
			return hxResponse{}, err
		}
		response.Results = append(response.Results, result)
	}
	name := map[string]string{"submit": "报单", "cancel": "撤单", "cancel-all": "一键撤单"}[a.Action]
	response.Message = fmt.Sprintf("%s：目标 %d 笔，已发 %d，未发 %d，待核对 %d", name, len(list), sent, len(list)-sent-unknown, unknown)
	return response, t.note("交易", response.Message)
}

func (t *hxTerminal) dispatch(ctx context.Context, sender config.Config, a hxAction, order trading.SubmitOrderRequest, idx int, target hxTarget) hxResult {
	fail := func(msg string) hxResult { return hxResult{Target: target.ID, Status: "blocked", Message: msg} }
	cancel := a.Action != "submit"
	lock, err := t.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fail("无法核对当日账本")
	}
	defer lock.Rollback()
	var held bool
	err = lock.QueryRowContext(ctx, `SELECT current_database()=$1 AND
		EXISTS(SELECT 1 FROM accounts WHERE account_id=$2 AND broker_id='huaxin' AND enabled AND NOT trading_enabled)
		AND pg_try_advisory_xact_lock(hashtextextended('relay.securities-publisher:'||$2,0))`,
		t.receiver.Database.ExpectedName, t.account).Scan(&held)
	if err != nil || !held {
		return fail("仿真发送通道占用或账本不匹配")
	}
	req := fmt.Sprintf("hx-%s-%d", a.ID, idx)
	cancelKey := "cancel:" + t.account + ":" + req
	current := func() bool {
		if !cancel {
			return true
		}
		// Inside WATCH this same cancel is already in the write-ahead journal.
		rows, err := t.targets(ctx, a.Session, target.ID, cancelKey)
		return err == nil && len(rows) == 1 && rows[0] == target
	}
	if !current() {
		return hxResult{Target: target.ID, Status: "skipped", Message: "委托状态变化或已有撤单，未发"}
	}
	guard := func(ctx context.Context, c *redis.Conn) error {
		h, err := t.gateway(ctx, c)
		if err != nil || h.Session != a.Session || (cancel && !h.Cancel) || (!cancel && !h.Submit) || t.day == "" || t.day != h.TradeDate ||
			!current() || lock.QueryRowContext(ctx, "SELECT true").Scan(&held) != nil || !held {
			return ledger.ErrLedgerCaptureBinding
		}
		return redisstream.CheckHuaxinTerminalStream(ctx, c, t.receiver, t.account)
	}
	pub, err := redisstream.OpenTestTrialPublisher(sender, guard)
	if err != nil {
		return fail("华鑫仿真发送通道未配置")
	}
	defer pub.Close()
	s, err := orderflow.New(orderflow.Options{Config: sender, Ledger: huaxin.Ledger{Repository: ledger.NewRepository(t.db)}, Publisher: pub, VerifiedCounterDay: t.day})
	if err != nil || pub.Ready(ctx) != nil {
		return fail("会话、命令流或撤单目标已变化，未发")
	}
	var warning string
	if t.note("交易", req+" · "+a.Action+" · "+target.ID+" · 准备发送") != nil {
		return fail(errHxAudit.Error())
	}
	var message, entry string
	if !cancel {
		r, e := s.SubmitOrder(ctx, order, orderflow.SubmitOptions{RequestID: req})
		err, message, entry, warning = e, r.MessageID, r.StreamID, r.TrafficWarning
	} else {
		r, e := s.CancelOrder(ctx, trading.CancelOrderRequest{AccountID: t.account, GatewayOrderID: target.ID, CancelID: req, IdempotencyKey: cancelKey}, orderflow.CancelOptions{RequestID: req})
		err, message, entry, warning = e, r.MessageID, r.StreamID, r.TrafficWarning
	}
	if errors.Is(err, traffic.ErrBlocked) || errors.Is(err, traffic.ErrUnavailable) {
		t.note("监测", a.ID+" · "+err.Error())
		return fail(err.Error())
	}
	if err != nil || entry == "" {
		return hxResult{Target: target.ID, Status: "unknown", Message: req + " · 发布未证实，请查原指令，禁止重复发送"}
	}
	if v, err := t.scope().Snapshot(ctx, t.db); err == nil && v.Counts != nil {
		c := v.Counts
		t.note("监测", fmt.Sprintf("%s · 报单 %d，撤单 %d，单日申报 %d/%d，滚动 1 秒 %d/%d · %s", req, c.Orders, c.Cancels, c.Orders+c.Cancels, v.Limits.Daily, c.Second, v.Limits.Second, warning))
	}
	return hxResult{Target: target.ID, Status: "sent", Message: strings.TrimSpace(warning + " 已发，待柜台回报 · " + message + " · " + entry)}
}
