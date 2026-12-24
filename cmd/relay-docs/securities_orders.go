package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"ti-relay-trader/internal/huaxin"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/traffic"
)

// Keep the caller's order and idempotency identifiers intact. The account
// sender, not the browser, owns the session used to guard publication.
type hxCommand struct {
	request, session string
	generation       int64
	target           hxTarget
	order            trading.SubmitOrderRequest
	cancel           trading.CancelOrderRequest
	submitted        orderflow.SubmitOrderResult
	cancelled        orderflow.CancelOrderResult
	reservation      *ledger.ConditionalRegistration
	monitoring       []hxRecord
}

var hxCommandID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}$`)

func (c *hxCommand) action() string {
	if c.cancel.AccountID != "" {
		return "cancel"
	}
	return "submit"
}

func (c *hxCommand) receipt() (message, entry, warning string) {
	if c.cancel.AccountID != "" {
		return c.cancelled.MessageID, c.cancelled.StreamID, c.cancelled.TrafficWarning
	}
	return c.submitted.MessageID, c.submitted.StreamID, c.submitted.TrafficWarning
}

func (c *hxCommand) summary() string {
	message, entry, warning := c.receipt()
	status := "已发，待柜台回报"
	if c.submitted.Replayed || c.cancelled.Replayed {
		status = "原指令，未重复发送"
	}
	return strings.TrimSpace(warning + " " + status + " · " + message + " · " + entry)
}

func (t *hxTerminal) orderReadiness(ctx context.Context, account string) (redisstream.GatewayRuntimeStatus, error) {
	if !t.unifiedOrders || account != t.account {
		return redisstream.GatewayRuntimeStatus{}, orderflow.ErrTradingDisabled
	}
	conn := t.cache.Conn()
	defer conn.Close()
	h, g, err := redisstream.InspectHuaxinOrderGateway(ctx, conn, t.receiver, account, t.verify)
	if err != nil || !g.OrderEntryReady {
		return g, err
	}
	scope := traffic.Scope{Environment: "test", Account: account, CounterTradeDate: true, Day: h.TradeDate}
	v, err := scope.Snapshot(ctx, t.db)
	switch {
	case err != nil || v.Revision == 0 || v.Counts == nil || v.Problem != "":
		g.OrderEntryBlockReason = "TRAFFIC_POLICY_UNAVAILABLE"
	case v.Paused:
		g.OrderEntryBlockReason = "ORDER_ENTRY_PAUSED"
	default:
		if _, err := huaxin.Sender(t.senderFile, t.receiver); err != nil {
			g.OrderEntryBlockReason = "ACCOUNT_SENDER_UNAVAILABLE"
		} else if redisstream.CheckHuaxinTerminalIntake(ctx, t.db, conn, t.receiver, account) != nil {
			g.OrderEntryBlockReason = "RECEIPT_INTAKE_UNVERIFIED"
		}
	}
	if g.OrderEntryBlockReason != "" {
		g.OrderEntryReady, g.BrokerSessionState = false, "blocked"
	}
	return g, nil
}

func (t *hxTerminal) SubmitOrder(ctx context.Context, req trading.SubmitOrderRequest, opts orderflow.SubmitOptions) (orderflow.SubmitOrderResult, error) {
	cmd := hxCommand{request: opts.RequestID, order: req, target: hxTarget{ID: req.GatewayOrderID}, reservation: opts.Reservation}
	err := t.executeSingle(ctx, &cmd, req.AccountID, req.GatewayOrderID, req.IdempotencyKey)
	return cmd.submitted, err
}

func (t *hxTerminal) CancelOrder(ctx context.Context, req trading.CancelOrderRequest, opts orderflow.CancelOptions) (orderflow.CancelOrderResult, error) {
	cmd := hxCommand{request: opts.RequestID, cancel: req, target: hxTarget{ID: req.GatewayOrderID}}
	err := t.executeSingle(ctx, &cmd, req.AccountID, req.CancelID, req.IdempotencyKey)
	return cmd.cancelled, err
}

func (t *hxTerminal) executeSingle(ctx context.Context, cmd *hxCommand, account, id, key string) (err error) {
	if !t.unifiedOrders || account != t.account || account == "" {
		return orderflow.ErrTradingDisabled
	}
	if !hxCommandID.MatchString(id) || !hxCommandID.MatchString(cmd.target.ID) ||
		key == "" || key != strings.TrimSpace(key) || strings.ContainsAny(key, "\r\n\x00") {
		return fmt.Errorf("%w: explicit order/cancel ID and idempotency_key required", trading.ErrInvalidSchema)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	label := cmd.request + " · " + cmd.action() + " · " + cmd.target.ID
	defer func() {
		if err != nil {
			t.note("错误", label+" · "+err.Error())
		}
	}()
	sender, err := huaxin.Sender(t.senderFile, t.receiver)
	if err != nil {
		return orderflow.ErrTradingDisabled
	}
	conn := t.cache.Conn()
	defer conn.Close()
	cancel := cmd.cancel.AccountID != ""
	managed := !cancel && cmd.reservation != nil && cmd.reservation.AccountBasis != nil
	day := ""
	if managed {
		// Expectations only. reserveSubmission checks the live login under the
		// publisher lock before changing t.day or granting a registration.
		p := cmd.reservation
		day, cmd.session, cmd.generation = p.Day, p.Session, p.Generation
	} else {
		h, err := t.gateway(ctx, conn)
		if err != nil || h.Session == "" || h.TradeDate == "" || cancel && !h.Cancel || !cancel && !h.Submit {
			return fmt.Errorf("%w: 柜台会话、交易日或可执行状态未核实", traffic.ErrBlocked)
		}
		day, cmd.session, cmd.generation = h.TradeDate, h.Session, h.Generation
		t.day = day
		v, err := t.scope().Snapshot(ctx, t.db)
		if err != nil || v.Revision == 0 || v.Problem != "" || v.Counts == nil {
			return traffic.ErrUnavailable
		}
		if !cancel && v.Paused {
			return fmt.Errorf("%w: 新报单已暂停", traffic.ErrBlocked)
		}
	}
	if !cancel {
		if cmd.reservation != nil && (!t.conditional || cmd.reservation.Session != cmd.session ||
			cmd.reservation.Generation != cmd.generation || cmd.reservation.Day != day) {
			return ledger.ErrOrderCondition
		}
		if err := t.validateSingle(ctx, &cmd.order, cmd.reservation, day); err != nil {
			return err
		}
	} else {
		if err := cmd.cancel.Validate(); err != nil {
			return err
		}
		rows, err := t.targets(ctx, cmd.session, cmd.target.ID, key)
		if err != nil || len(rows) != 1 {
			return fmt.Errorf("%w: %v", traffic.ErrBlocked, errHxChangedTarget)
		}
		cmd.target = rows[0]
	}
	if !managed && redisstream.CheckHuaxinTerminalIntake(ctx, t.db, conn, t.receiver, account) != nil {
		return fmt.Errorf("%w: 仿真收件位点未核实", traffic.ErrBlocked)
	}
	if err := t.sendOrder(ctx, sender, cmd); err != nil {
		if errors.Is(err, errHxChangedTarget) {
			return fmt.Errorf("%w: %v", traffic.ErrBlocked, err)
		}
		return err
	}
	// Publication is already confirmed. An audit failure blocks the next
	// send but must not turn this receipt into an invitation to retry.
	t.record(append(cmd.monitoring, hxRecord{Category: "交易", Message: label + " · " + cmd.summary()})...)
	return nil
}

func (t *hxTerminal) validateSingle(ctx context.Context, req *trading.SubmitOrderRequest, reservation *ledger.ConditionalRegistration, day string) error {
	if err := req.Validate(); err != nil {
		return err
	}
	if req.BusinessType != trading.BusinessTypeStock {
		return orderflow.ErrUnsupportedBusinessType
	}
	if req.TradeDate == "" {
		req.TradeDate = day
	} else if req.TradeDate != day && req.TradeDate != strings.ReplaceAll(day, "-", "") {
		return fmt.Errorf("%w: 委托交易日与柜台不一致", traffic.ErrBlocked)
	}
	ticket := hxTicket{Security: req.Symbol + "." + string(req.Exchange), Side: string(req.TradeSide), Method: "limit",
		Price: strconv.FormatFloat(req.Price, 'f', -1, 64), Qty: strconv.FormatInt(req.Qty, 10)}
	if _, _, err := ticket.validate(func(security string) (hxOrderRules, error) {
		rules, err := t.orderRules(ctx, security)
		if reservation != nil {
			reservation.InstrumentType = rules.kind
		}
		return rules, err
	}); err != nil {
		return fmt.Errorf("%w: %v", trading.ErrInvalidSchema, err)
	}
	return nil
}
