package main

import (
	"context"
	"errors"
	"fmt"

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

func (t *hxTerminal) snapshot(ctx context.Context) hxView {
	t.mu.Lock()
	defer t.mu.Unlock()
	conn := t.cache.Conn()
	defer conn.Close()
	h, gatewayErr := t.gateway(ctx, conn)
	t.day = h.TradeDate
	state, err := t.scope().Snapshot(ctx, t.db)
	v := hxView{Account: t.account, State: state, Gateway: h, DayClosed: t.dayClosed(), UnifiedOrders: t.unifiedOrders}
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
	} else if t.day == "" {
		v.Problem = "华鑫交易柜台已连接，登录交易日未核实，报撤暂不可用"
	} else if v.Problem == "" && t.receiver.AllowFirstAssetQuery() {
		// New accounts can have a live gateway but no reply checkpoint.
		// This is only a UI hint. Publishing still checks the full intake.
		streams := redisstream.NewStreams(t.receiver.Accounts[0].StreamPrefix)
		if _, err := repo.GetStreamCheckpoint(ctx, streams.Reply); errors.Is(err, ledger.ErrStreamCheckpointNotFound) {
			v.Problem = "等待首笔资券回执，暂不可报撤"
			if n, err := conn.XLen(ctx, streams.CmdQuery).Result(); err == nil && n == 0 {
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
	t.change("connection", "系统", fmt.Sprintf("%s · 会话 %s · 报单 %t · 撤单 %t · %s", connection, h.Session, h.Submit, h.Cancel, v.Problem))
	if t.day == "" {
		v.Logs = append([]hxRecord(nil), t.records...)
		return v
	}
	orders, e1 := repo.ListOrders(ctx, trading.OrderQuery{AccountID: t.account, TradeDate: t.day, Limit: 500})
	cancels, e2 := repo.ListOrderCancelAttempts(ctx, ledger.OrderCancelAttemptQuery{AccountID: t.account, TradeDate: t.day, Limit: 500})
	targets, excluded, e3 := t.cancelScope(ctx, h.Session, "", "")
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
		v.Targets, v.Key, v.Excluded = targets, hxTargetKey(targets), excluded
	}
	if t.logErr != nil {
		v.Problem = t.logErr.Error()
	}
	v.Logs = append([]hxRecord(nil), t.records...)
	return v
}
