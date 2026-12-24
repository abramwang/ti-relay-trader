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
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"ti-relay-trader/internal/accountbaseline"
	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/huaxin"
	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/market"
	"ti-relay-trader/internal/orderflow"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/timeutil"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/traffic"
)

type hxAction struct {
	generation int64    // Bound by the server, never supplied by a browser.
	ID         string   `json:"id"`
	Day        string   `json:"day"`
	Action     string   `json:"action"`
	Session    string   `json:"session"`
	Target     string   `json:"target"`
	Order      hxTicket `json:"order"`
	Revision   int64    `json:"revision"`
	Limits     hxLimits `json:"limits"`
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
	viewMu                   sync.Mutex // coalesce readers independently of the account publisher
	view                     hxBookView
	queries                  sync.Mutex // serialize query pairs without blocking the pause button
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
	unifiedOrders            bool
	conditional              bool
	window                   atomic.Pointer[accountbaseline.DayWindow]
	usage                    *ledger.ReservationIndex // guarded by mu
	buffer                   ledger.CashBuffer
}

var hxID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var errHxAudit = errors.New("本机日志不可写或历史记录异常，停止发送")

func (t *hxTerminal) scope() traffic.Scope {
	return traffic.Scope{Environment: "test", Account: t.account, CounterTradeDate: true, Day: t.day}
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

// Only records at the same durability boundary share a sync. In particular,
// the pre-dispatch record must be durable before publishing a command.
func (t *hxTerminal) record(entries ...hxRecord) error {
	if t.logErr != nil {
		return t.logErr
	}
	encoder := json.NewEncoder(t.log)
	for i := range entries {
		entries[i].At = timeutil.InBusinessLocation(time.Now())
		entries[i].Account = t.account
		if encoder.Encode(entries[i]) != nil {
			t.logErr = errHxAudit
			return errHxAudit
		}
	}
	if t.log.Sync() != nil {
		t.logErr = errHxAudit
		return errHxAudit
	}
	for _, e := range entries {
		t.apply(e)
	}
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

func (t *hxTerminal) dayClosed() bool {
	a, ok := t.receiver.AccountRoute(t.account)
	closeAt := timeutil.AShareTradingDayClose(t.day)
	return ok && !a.CounterTradeDate && !closeAt.IsZero() && !time.Now().Before(closeAt)
}

// Classify the whole working set in one read, not just the displayed page.
// Exclusions are diagnostic only and never enter the confirmed cancel set.
// A query page can carry the reader's session rather than the order's.
// Corroborate query projections against the original order events.
func (t *hxTerminal) cancelScope(ctx context.Context, session, only, ownCancelKey string) ([]hxTarget, map[string]string, error) {
	if session == "" {
		return nil, nil, nil
	}
	rows, err := t.db.QueryContext(ctx, `WITH pending AS MATERIALIZED (
		SELECT DISTINCT i.body_text::jsonb#>>'{payload,gateway_order_id}' AS gateway_order_id
		FROM securities_command_intents i WHERE i.account_id=$1 AND i.action='order.cancel'
		AND i.idempotency_key<>$5 AND NOT EXISTS(SELECT FROM order_cancel_attempts a WHERE a.account_id=i.account_id
			AND a.trade_date=$2::date AND a.gateway_order_id=i.body_text::jsonb#>>'{payload,gateway_order_id}'
			AND a.origin_message_id=i.message_id AND a.status='rejected' AND NOT a.reconciliation_required))
	SELECT o.gateway_order_id,o.symbol||'.'||o.exchange,o.leaves_qty,
	CASE
	WHEN COALESCE(o.adapter_context->>'counter_session_id','')='' THEN 'missing_session'
	WHEN o.adapter_context->>'counter_session_id'<>$3
	OR EXISTS (SELECT 1 FROM order_events e WHERE
		e.account_id=o.account_id AND e.trade_date=o.trade_date AND e.gateway_order_id=o.gateway_order_id
		AND NULLIF(e.adapter_context->>'counter_session_id','')<>$3)
	THEN 'other_session'
	WHEN o.adapter_context ? 'relay_reply_status'
	AND NOT EXISTS (SELECT 1 FROM order_events e WHERE
		e.account_id=o.account_id AND e.trade_date=o.trade_date AND e.gateway_order_id=o.gateway_order_id
		AND e.event_type='order.event' AND e.gateway_status='working' AND NOT e.is_terminal
		AND e.adapter_context->>'counter_session_id'=$3)
	THEN 'missing_session'
	WHEN EXISTS (SELECT 1 FROM order_cancel_attempts a WHERE
		a.account_id=o.account_id AND a.trade_date=o.trade_date AND a.gateway_order_id=o.gateway_order_id
		AND (a.status<>'rejected' OR a.reconciliation_required))
	OR o.gateway_order_id IN (SELECT gateway_order_id FROM pending)
	THEN 'cancel_pending' ELSE '' END
	FROM orders o WHERE o.account_id=$1 AND o.trade_date=$2::date AND NOT o.is_terminal
	AND o.status IN ('working','partially_filled') AND o.gateway_status='working'
	AND o.leaves_qty>0 AND o.order_qty>o.cum_filled_qty AND o.gateway_order_id<>''
	AND ($4='' OR o.gateway_order_id=$4)
	ORDER BY o.gateway_order_id`, t.account, t.day, session, only, ownCancelKey)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var list []hxTarget
	excluded := make(map[string]string)
	for rows.Next() {
		var target hxTarget
		var reason string
		if err := rows.Scan(&target.ID, &target.Security, &target.Qty, &reason); err != nil {
			return nil, nil, err
		}
		if reason != "" {
			excluded[target.ID] = reason
			continue
		}
		list = append(list, target)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if !t.dayClosed() || len(list)+len(excluded) == 0 {
		return list, excluded, nil
	}
	// The SQL above sees raw broker state. Use the same effective-order
	// projection as the terminal, including orders outside the visible page.
	service, err := orderflow.New(orderflow.Options{Config: t.receiver, Ledger: ledger.NewRepository(t.db)})
	if err != nil {
		return nil, nil, err
	}
	q := trading.OrderQuery{AccountID: t.account, TradeDate: t.day, GatewayOrderID: only, ApplyDayEnd: true, Limit: 500}
	closed := make(map[string]bool)
	for {
		page, err := service.ListOrders(ctx, q)
		if err != nil {
			return nil, nil, err
		}
		for _, o := range page.Orders {
			if o.IsTerminal {
				closed[o.GatewayOrderID] = true
				delete(excluded, o.GatewayOrderID)
			} else if o.DayEnd != nil && o.DayEnd.Reason == "pending_review" {
				closed[o.GatewayOrderID] = true
				if excluded[o.GatewayOrderID] == "" {
					excluded[o.GatewayOrderID] = "day_end_pending"
				}
			}
		}
		q.Cursor = page.NextCursor
		if q.Cursor == "" {
			break
		}
	}
	return slices.DeleteFunc(list, func(v hxTarget) bool { return closed[v.ID] }), excluded, nil
}

func (t *hxTerminal) targets(ctx context.Context, session, only, ownCancelKey string) ([]hxTarget, error) {
	targets, _, err := t.cancelScope(ctx, session, only, ownCancelKey)
	return targets, err
}

// Capture the book before the receipt worker starts applying query pages.
// Orders excluded from cancellation are still part of the comparison.
func (t *hxTerminal) workingIDs(ctx context.Context, a hxAction) map[string]bool {
	if a.Day == "" || a.Day != t.day || a.Session == "" {
		return nil
	}
	targets, excluded, err := t.cancelScope(ctx, a.Session, "", "")
	if err != nil {
		return nil
	}
	ids := make(map[string]bool, len(targets)+len(excluded))
	for _, target := range targets {
		ids[target.ID] = true
	}
	for id := range excluded {
		ids[id] = true
	}
	return ids
}

func hxTargetKey(list []hxTarget) string {
	if len(list) == 0 {
		return ""
	}
	b, _ := json.Marshal(list)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

type hxResult struct {
	monitoring []hxRecord
	Target     string `json:"target"`
	Status     string `json:"status"`
	Message    string `json:"message"`
}

type hxResponse struct {
	Message string     `json:"message"`
	Results []hxResult `json:"results,omitempty"`
}

func (t *hxTerminal) act(ctx context.Context, a hxAction) (hxResponse, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !hxID.MatchString(a.ID) {
		return hxResponse{}, errors.New("操作身份不匹配，请重新核对")
	}
	if a.Action == "submit" || a.Action == "cancel" || a.Action == "cancel-all" {
		if t.day == "" || a.Day != t.day {
			return hxResponse{}, errors.New("柜台交易日未核实或已变化，未发送")
		}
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
		if !t.queries.TryLock() {
			return hxResponse{}, errors.New("本账户正在查询，未发送新指令")
		}
		defer t.queries.Unlock()
		var before map[string]bool
		if a.Action == "activity" {
			before = t.workingIDs(ctx, a)
		}
		// A slow query must not hold up the pause button.
		t.mu.Unlock()
		func() {
			defer t.mu.Lock()
			if a.Action == "balances" {
				r := redisstream.RefreshTestReceipts(ctx, t.receiver, t.account, a.ID, true, t.verify)
				msg = hxQuerySummary("资金、持仓", r.State, r.Asset, r.Positions)
			} else {
				r := redisstream.QueryTestActivity(ctx, t.receiver, t.account, a.ID, true, t.verify)
				msg = hxActivitySummary(t.account, a, before, r)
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

func hxActivitySummary(account string, a hxAction, before map[string]bool, r redisstream.TestActivityReport) string {
	msg := hxQuerySummary("委托、成交", r.State, r.Orders, r.Fills)
	match, ok := r.Orders.CompareWorkingOrders(account, a.Session, a.Day, before)
	if !ok {
		return msg + " · 挂单编号未核对"
	}
	msg += fmt.Sprintf(" · 柜台日 %s 查询前挂单 %d 笔，回包未完结 %d 笔 · 同日同号 %d，仅账本 %d，仅回包 %d，日期未匹配 %d",
		a.Day, len(before), *r.Orders.Nonterminal, match.Matched, match.LedgerOnly, match.ReplyOnly, match.UnmatchedDay)
	if match.LedgerOnly+match.ReplyOnly+match.UnmatchedDay > 0 {
		msg += " · 差异待核对，不据此判定撤成或成交"
	}
	return msg
}

func hxQuerySummary(name, state string, first redisstream.TestQueryReport, next *redisstream.TestQueryReport) string {
	msg := name + "查询：" + state
	for _, r := range []*redisstream.TestQueryReport{&first, next} {
		if r == nil {
			continue
		}
		msg += " · " + r.Action
		if r.MessageID != "" {
			msg += " " + r.MessageID
		}
		switch r.Problem {
		case "command_result_unresolved":
			msg += "：前序指令结果待核对，本项查询未发送（command_result_unresolved）"
		case "command_history_unverified":
			msg += "：无法核实历史指令，本项查询未发送（command_history_unverified）"
		default:
			if r.Problem != "" {
				msg += " " + r.Problem
			}
		}
		if r.Rows != nil {
			msg += fmt.Sprintf(" %d 行", *r.Rows)
		}
	}
	return msg
}

func hxOrderSummary(o trading.Order) string {
	return fmt.Sprintf("%s %s.%s %s %g × %d · %s 成交 %d 剩余 %d · %s %s", o.GatewayOrderID, o.Symbol, o.Exchange, o.TradeSide, o.LimitPrice, o.OrderQty, o.Status, o.CumFilledQty, o.LeavesQty, o.RejectCode, o.RejectMessage)
}
