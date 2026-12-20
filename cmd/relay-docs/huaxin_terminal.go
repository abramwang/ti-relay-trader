package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sync"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/huaxin"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/traffic"
)

type hxAction struct {
	ID       string   `json:"id"`
	Day      string   `json:"day"`
	Action   string   `json:"action"`
	Session  string   `json:"session"`
	Target   string   `json:"target"`
	Order    hxTicket `json:"order"`
	Revision int64    `json:"revision"`
	Limits   hxLimits `json:"limits"`
}

type hxRecord struct {
	At       time.Time `json:"at"`
	Account  string    `json:"account"`
	Category string    `json:"category"`
	Message  string    `json:"message"`
	Request  *hxAction `json:"request,omitempty"`
	Settings *hxLimits `json:"limits,omitempty"`
	Paused   *bool     `json:"paused,omitempty"`
}

type hxTerminal struct {
	market                   *market.MeridianClient
	mu                       sync.Mutex
	account, day, senderFile string
	receiver                 config.Config
	db                       *sql.DB
	cache                    *redis.Client
	verify                   func(context.Context, string) error
	log                      *os.File
	logErr                   error
	records                  []hxRecord
	seen                     map[string]bool
	last                     map[string]string
	limits                   hxLimits
	paused                   bool
}

var hxID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var errHxAudit = errors.New("本机日志不可写或历史记录异常，停止发送")

func (t *hxTerminal) scope() traffic.Scope {
	return traffic.Scope{Environment: "test", Account: t.account, CounterTradeDate: t.counterDated(), Day: t.day}
}

func (t *hxTerminal) counterDated() bool {
	a, ok := t.receiver.AccountRoute(t.account)
	return ok && a.CounterTradeDate
}

func (t *hxTerminal) tradingDay(h redisstream.HuaxinTerminalState) string {
	if t.counterDated() {
		if !h.Broker || h.Session == "" {
			return ""
		}
		return h.TradeDate
	}
	return hxToday()
}

func hxToday() string { return timeutil.InBusinessLocation(time.Now()).Format(time.DateOnly) }

// Private, append-only operator log. It persists settings and consumed click
// identities, never substitutes for OC receipts or the PG command journal.
func (t *hxTerminal) openLog(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return errHxAudit
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
		}
	}()
	if !huaxin.PrivatePath(path, false) || syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errHxAudit
	}
	t.log = f
	t.limits = hxLimits{Daily: 1000, Second: 20, CancelBP: 10000}
	t.seen = map[string]bool{}
	t.last = map[string]string{}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF && len(line) == 0 {
			break
		}
		var e hxRecord
		if err != nil || json.Unmarshal(line, &e) != nil || e.Account != t.account || e.At.IsZero() ||
			(e.Settings != nil && !e.Settings.Valid()) || (e.Request != nil && !hxID.MatchString(e.Request.ID)) {
			return errHxAudit
		}
		t.apply(e)
	}
	ok = true
	return nil
}

func (t *hxTerminal) apply(e hxRecord) {
	if e.Settings != nil {
		t.limits = *e.Settings
	}
	if e.Paused != nil {
		t.paused = *e.Paused
	}
	if e.Request != nil {
		t.seen[e.Request.ID] = true
	}
	t.records = append(t.records, e)
	if len(t.records) > 500 {
		t.records = t.records[1:]
	}
}

func (t *hxTerminal) record(e hxRecord) error {
	if t.logErr != nil {
		return t.logErr
	}
	e.At = timeutil.InBusinessLocation(time.Now())
	e.Account = t.account
	if json.NewEncoder(t.log).Encode(e) != nil || t.log.Sync() != nil {
		t.logErr = errHxAudit
		return errHxAudit
	}
	t.apply(e)
	return nil
}

func (t *hxTerminal) note(category, msg string) error {
	return t.record(hxRecord{Category: category, Message: msg})
}

func (t *hxTerminal) change(key, category, msg string) {
	if t.last[key] != msg && t.note(category, msg) == nil {
		t.last[key] = msg
	}
}

type hxTarget struct {
	ID       string `json:"id"`
	Security string `json:"security"`
	Qty      int64  `json:"qty"`
}

// Snapshot the entire cancellable set, independent of displayed pagination.
// A previous cancel with unknown outcome is not an invitation to cancel again.
func (t *hxTerminal) targets(ctx context.Context, session, only, ownCancelKey string) ([]hxTarget, error) {
	if session == "" {
		return nil, nil
	}
	rows, err := t.db.QueryContext(ctx, `SELECT o.gateway_order_id,o.symbol||'.'||o.exchange,o.leaves_qty
	FROM orders o WHERE o.account_id=$1 AND o.trade_date=$2::date AND NOT o.is_terminal
	AND o.status IN ('working','partially_filled') AND o.gateway_status='working'
	AND o.leaves_qty>0 AND o.order_qty>o.cum_filled_qty AND o.gateway_order_id<>''
	AND o.adapter_context->>'counter_session_id'=$3
	AND ($4='' OR o.gateway_order_id=$4)
	AND NOT EXISTS (SELECT 1 FROM order_cancel_attempts a WHERE
		a.account_id=o.account_id AND a.trade_date=o.trade_date AND a.gateway_order_id=o.gateway_order_id
		AND (a.status<>'rejected' OR a.reconciliation_required))
	AND NOT EXISTS (SELECT 1 FROM securities_command_intents i WHERE i.account_id=o.account_id AND i.action='order.cancel'
		AND i.idempotency_key<>$5
		AND ($6 OR (i.registered_at AT TIME ZONE 'Asia/Shanghai')::date=o.trade_date)
		AND i.body_text::jsonb#>>'{payload,gateway_order_id}'=o.gateway_order_id
		AND NOT EXISTS(SELECT 1 FROM order_cancel_attempts a WHERE a.account_id=i.account_id
			AND a.trade_date=o.trade_date AND a.gateway_order_id=o.gateway_order_id
			AND a.origin_message_id=i.message_id AND a.status='rejected' AND NOT a.reconciliation_required))
	ORDER BY o.gateway_order_id`, t.account, t.day, session, only, ownCancelKey, t.counterDated())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []hxTarget
	for rows.Next() {
		var target hxTarget
		if err := rows.Scan(&target.ID, &target.Security, &target.Qty); err != nil {
			return nil, err
		}
		list = append(list, target)
	}
	return list, rows.Err()
}

func hxTargetKey(list []hxTarget) string {
	if len(list) == 0 {
		return ""
	}
	b, _ := json.Marshal(list)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

type hxResult struct {
	Target  string `json:"target"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

type hxResponse struct {
	Message string     `json:"message"`
	Results []hxResult `json:"results,omitempty"`
}

func (t *hxTerminal) act(ctx context.Context, a hxAction) (hxResponse, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !hxID.MatchString(a.ID) || (!t.counterDated() && a.Day != hxToday()) {
		return hxResponse{}, errors.New("操作身份或测评日期不匹配，请重新核对")
	}
	if t.counterDated() {
		if a.Action == "submit" || a.Action == "cancel" || a.Action == "cancel-all" {
			if t.day == "" || a.Day != t.day {
				return hxResponse{}, errors.New("柜台交易日未核实或已变化，未发送")
			}
		}
	} else {
		t.day = a.Day
	}
	if t.seen[a.ID] {
		return hxResponse{}, errors.New("重复操作已阻断，请查原记录，不重复发送")
	}
	if err := t.record(hxRecord{Category: "操作", Message: a.Action, Request: &a}); err != nil {
		return hxResponse{}, err
	}
	var msg string
	scope := t.scope()
	view, err := scope.Snapshot(ctx, t.db)
	if err != nil {
		return hxResponse{}, err
	}
	t.limits, t.paused = view.Limits, view.Paused
	if a.Action == "limits" || a.Action == "pause" || a.Action == "resume" {
		if a.Revision != view.Revision {
			return hxResponse{}, traffic.ErrChanged
		}
		if a.Action == "limits" {
			view.Limits = a.Limits
		} else {
			if view.Revision == 0 {
				return hxResponse{}, errors.New("请先保存申报阈值")
			}
			view.Paused = a.Action == "pause"
		}
		if err := scope.Save(ctx, t.db, view.Policy); err != nil {
			return hxResponse{}, err
		}
	}
	switch a.Action {
	case "limits":
		msg = fmt.Sprintf("阈值已设置：单日 %d 笔，滚动 1 秒 %d 笔，全日撤单比例 %.2f%%", a.Limits.Daily, a.Limits.Second, float64(a.Limits.CancelBP)/100)
		return hxResponse{Message: msg}, t.record(hxRecord{Category: "监测", Message: msg, Settings: &a.Limits})
	case "pause", "resume":
		pause := a.Action == "pause"
		msg = "已恢复新报单，仍以柜台状态为准"
		if pause {
			msg = "已暂停新报单，撤单和查询保留"
		}
		return hxResponse{Message: msg}, t.record(hxRecord{Category: "系统", Message: msg, Paused: &pause})
	case "rate-check":
		// Isolated boundary check: no command, ledger mutation or real count.
		l := t.limits
		l.Daily = 1000000
		var c hxCounts
		for i := int64(0); i <= l.Second; i++ {
			if _, err := l.Check(c, false, false, 1); err != nil {
				msg = "本机速率自检（未发柜台，不计实测）：" + err.Error()
				return hxResponse{Message: msg}, t.note("自检", msg)
			}
			c.Orders++
			c.Second++
		}
		return hxResponse{}, errors.New("速率自检未触发阻断")
	case "balances", "activity":
		// A slow query must not hold up the pause button.
		t.mu.Unlock()
		func() {
			defer t.mu.Lock()
			if a.Action == "balances" {
				r := redisstream.RefreshTestReceipts(ctx, t.receiver, t.account, a.ID, true, t.verify)
				msg = hxQuerySummary("资金、持仓", r.State, r.Asset, r.Positions)
			} else {
				r := redisstream.QueryTestActivity(ctx, t.receiver, t.account, a.ID, true, t.verify)
				msg = hxQuerySummary("委托、成交", r.State, r.Orders, r.Fills)
			}
		}()
		return hxResponse{Message: msg}, t.note("查询", msg)
	case "submit", "cancel", "cancel-all":
		if view.Revision == 0 {
			return hxResponse{}, errors.New("请先保存账户申报阈值")
		}
		return t.trade(ctx, a)
	default:
		return hxResponse{}, errors.New("不支持的操作")
	}
}

func hxQuerySummary(name, state string, first redisstream.TestQueryReport, next *redisstream.TestQueryReport) string {
	msg := name + "查询：" + state
	for _, r := range []*redisstream.TestQueryReport{&first, next} {
		if r == nil {
			continue
		}
		msg += fmt.Sprintf(" · %s %s %s", r.Action, r.MessageID, r.Problem)
		if r.Rows != nil {
			msg += fmt.Sprintf(" %d 行", *r.Rows)
		}
	}
	return msg
}

func hxOrderSummary(o trading.Order) string {
	return fmt.Sprintf("%s %s.%s %s %g × %d · %s 成交 %d 剩余 %d · %s %s", o.GatewayOrderID, o.Symbol, o.Exchange, o.TradeSide, o.LimitPrice, o.OrderQty, o.Status, o.CumFilledQty, o.LeavesQty, o.RejectCode, o.RejectMessage)
}
