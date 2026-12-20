package main

import (
	"context"
	"fmt"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/redisstream"
	"ti-relay-trader/internal/trading"
	"ti-relay-trader/internal/traffic"
)

type hxView struct {
	Account string `json:"account"`
	traffic.State
	Gateway redisstream.HuaxinTerminalState `json:"gateway"`
	Targets []hxTarget                      `json:"targets"`
	Key     string                          `json:"key"`
	Logs    []hxRecord                      `json:"logs"`
}

func (t *hxTerminal) snapshot(ctx context.Context) hxView {
	t.mu.Lock()
	defer t.mu.Unlock()
	conn := t.cache.Conn()
	defer conn.Close()
	h, gatewayErr := t.gateway(ctx, conn)
	t.day = t.tradingDay(h)
	state, err := t.scope().Snapshot(ctx, t.db)
	v := hxView{Account: t.account, State: state}
	if err != nil {
		v.Problem = err.Error()
		return v
	}
	v.Gateway = h
	if gatewayErr != nil {
		v.Problem = gatewayErr.Error()
	} else if t.day == "" {
		v.Problem = "等待华鑫柜台登录交易日，报撤暂不可用"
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
	repo := ledger.NewRepository(t.db)
	orders, e1 := repo.ListOrders(ctx, trading.OrderQuery{AccountID: t.account, TradeDate: t.day, Limit: 500})
	cancels, e2 := repo.ListOrderCancelAttempts(ctx, ledger.OrderCancelAttemptQuery{AccountID: t.account, TradeDate: t.day, Limit: 500})
	targets, e3 := t.targets(ctx, h.Session, "", "")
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
		v.Targets, v.Key = targets, hxTargetKey(targets)
	}
	if t.logErr != nil {
		v.Problem = t.logErr.Error()
	}
	v.Logs = append([]hxRecord(nil), t.records...)
	return v
}
