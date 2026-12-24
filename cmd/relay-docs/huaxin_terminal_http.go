package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/traffic"
)

type hxView struct {
	UnifiedOrders bool   `json:"unified_orders,omitempty"`
	Account       string `json:"account"`
	traffic.State
	Gateway          redisstream.HuaxinTerminalState `json:"gateway"`
	HeartbeatMatched bool                            `json:"heartbeat_checkpoint_matched,omitempty"`
	DayClosed        bool                            `json:"day_closed,omitempty"`
	Targets          []hxTarget                      `json:"targets"`
	Excluded         map[string]string               `json:"cancel_exclusions,omitempty"`
	Key              string                          `json:"key"`
	Logs             []hxRecord                      `json:"logs"`
}

// Display only. Never use a cached target to authorize a cancellation.
type hxBookView struct {
	day, session, epoch string
	generation          int64
	revision, unscoped  int64
	at                  time.Time
	targets             []hxTarget
	excluded            map[string]string
}

func (t *hxTerminal) snapshot(ctx context.Context) hxView {
	t.viewMu.Lock()
	defer t.viewMu.Unlock()
	conn := t.cache.Conn()
	h, gatewayErr := t.gateway(ctx, conn)
	conn.Close()
	// Capture a private day for the SQL reads. Only the log and the action
	// day are shared with the publisher; never hold its lock during queries.
	reader := &hxTerminal{db: t.db, account: t.account, day: h.TradeDate, receiver: t.receiver}
	t.mu.Lock()
	t.day = h.TradeDate
	index := t.usage
	t.mu.Unlock()
	state, err := index.DisplayTraffic(ctx, t.db, reader.scope(), h.Session, h.Generation)
	v := hxView{Account: t.account, State: state, Gateway: h, DayClosed: reader.dayClosed(), UnifiedOrders: t.unifiedOrders}
	if err != nil {
		v.Problem = err.Error()
		return v
	}
	repo := ledger.NewRepository(t.db)
	if h.Heartbeat != "" && len(t.receiver.Accounts) == 1 {
		streams := redisstream.NewStreams(t.receiver.Accounts[0].StreamPrefix)
		cp, cpErr := repo.GetStreamCheckpoint(ctx, streams.HB)
		v.HeartbeatMatched = cpErr == nil && h.MatchesHeartbeatCheckpoint(cp)
	}
	if gatewayErr != nil {
		v.Problem = gatewayErr.Error()
	} else if !h.Broker {
		v.Problem = "华鑫 OC 心跳正常，交易柜台未就绪，报撤暂不可用"
	} else if h.TradeDate == "" {
		v.Problem = "华鑫交易柜台已连接，登录交易日未核实，报撤暂不可用"
	} else if v.Problem == "" && t.receiver.AllowFirstAssetQuery() {
		// New accounts can have a live gateway but no reply checkpoint.
		// This is only a UI hint. Publishing still checks the full intake.
		streams := redisstream.NewStreams(t.receiver.Accounts[0].StreamPrefix)
		if _, err := repo.GetStreamCheckpoint(ctx, streams.Reply); errors.Is(err, ledger.ErrStreamCheckpointNotFound) {
			v.Problem = "等待首笔资券回执，暂不可报撤"
			if n, err := t.cache.XLen(ctx, streams.CmdQuery).Result(); err == nil && n == 0 {
				v.Problem = "尚无柜台回执，请先在「资金持仓」点击「查询资券」"
			}
		} else if err != nil {
			v.Problem = "仿真收件位点未核实，暂不可报撤"
		}
	}
	connection := "柜台未就绪"
	if h.Broker {
		connection = "交易连接成功"
	}
	msg := fmt.Sprintf("%s · 会话 %s · 报单 %t · 撤单 %t · %s", connection, h.Session, h.Submit, h.Cancel, v.Problem)
	book := hxBookView{day: h.TradeDate, session: h.Session, generation: h.Generation, at: time.Now()}
	cacheable := t.unifiedOrders && !v.DayClosed && v.Problem == "" && book.day != "" && t.db.QueryRowContext(ctx,
		`SELECT epoch, (SELECT revision FROM account_baseline_revisions WHERE account_id=$1),
		COALESCE((SELECT revision FROM account_baseline_revisions WHERE account_id=''),0)
		FROM account_baseline_revision_epoch WHERE singleton`, t.account).Scan(&book.epoch, &book.revision, &book.unscoped) == nil
	old := t.view
	hit := cacheable && book.generation == old.generation && book.day == old.day && book.session == old.session && book.epoch == old.epoch &&
		book.revision == old.revision && book.unscoped == old.unscoped && book.at.Sub(old.at) < time.Second
	var orders []trading.Order
	var cancels []ledger.OrderCancelAttempt
	var e1, e2, e3 error
	if hit {
		book = old
	} else if book.day != "" {
		orders, e1 = repo.ListOrders(ctx, trading.OrderQuery{AccountID: t.account, TradeDate: book.day, Limit: 500})
		cancels, e2 = repo.ListOrderCancelAttempts(ctx, ledger.OrderCancelAttemptQuery{AccountID: t.account, TradeDate: book.day, Limit: 500})
		book.targets, book.excluded, e3 = reader.cancelScope(ctx, h.Session, "", "")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.change("connection", "系统", msg)
	if e1 != nil || e2 != nil || e3 != nil {
		v.Problem = "当日委托或撤单记录不可用"
	} else {
		for i := range orders {
			o := &orders[i]
			o.AdapterContext = nil
			category := "交易"
			if o.RejectCode != "" || o.RejectMessage != "" {
				category = "错误"
			}
			t.change("order:"+o.GatewayOrderID, category, hxOrderSummary(*o))
		}
		for i := range cancels {
			a := &cancels[i]
			a.RawPayload = nil
			a.AdapterContext = nil
			category := "交易"
			if a.Code != "" || a.Status == "rejected" {
				category = "错误"
			}
			t.change("cancel:"+a.AttemptID, category, fmt.Sprintf("撤单 %s · %s · %s %s %s", a.GatewayOrderID, a.AttemptID, a.Status, a.Code, a.Message))
		}
		v.Targets, v.Key, v.Excluded = book.targets, hxTargetKey(book.targets), book.excluded
		if cacheable {
			t.view = book
		}
	}
	if t.logErr != nil {
		v.Problem = t.logErr.Error()
	}
	v.Logs = append([]hxRecord(nil), t.records...)
	return v
}
