package api

import (
	"context"
	"fmt"

	"ti-relay-trader/internal/config"
	"ti-relay-trader/internal/ledger"
)

type closeCoverageReader interface {
	ReviewCloseCoverage(context.Context, ledger.BrokerCloseRoute, string) (*ledger.CloseCoverage, error)
}

// This is a read-time check of the broker capture, not a change to the
// settlement run, the job's outcome, or the current account baseline.
func (s *Server) reviewCloseCoverage(ctx context.Context, day string, capture *ledger.JobRun, account *DailyReviewAccount) {
	if s.cfg.Service.Environment != config.EnvironmentProduction {
		return
	}
	a, ok := s.cfg.AccountRoute(account.AccountID)
	if !ok || a.Simulated || a.BrokerID != "huaxin" {
		return
	}
	if capture != nil && capture.ScopeDigest != "" {
		return
	}
	if account.Close == nil && (capture == nil || capture.Skipped || reviewAccountMap(capture.Report["accounts"], account.AccountID) == nil) {
		return
	}

	warn := func(code, message string) {
		account.Issues = append(account.Issues, DailyReviewIssue{Source: "close_coverage", Code: code, Severity: "warning", Message: message})
	}
	store, ok := s.settles.(closeCoverageReader)
	if !ok || a.StreamPrefix != "relay:prod:v1:huaxin:"+a.GatewayID {
		warn("capture_unverified", "无法核验盘后采集来源")
		return
	}
	route := ledger.BrokerCloseRoute{AccountID: a.AccountID, NativeAccountID: a.NativeAccountID, BrokerID: a.BrokerID, GatewayID: a.GatewayID, ReplyStream: a.StreamPrefix + ":reply"}
	c, err := store.ReviewCloseCoverage(ctx, route, day)
	if err != nil {
		s.logger.Warn("close_coverage_read_failed", "account_id", a.AccountID, "trade_date", day, "error", err)
		warn("coverage_read_failed", "盘后覆盖核对读取失败")
		return
	}
	if c == nil {
		warn("capture_unverified", "无法核验盘后采集批次或资金观测时间")
		return
	}
	if capture != nil {
		result := reviewMap(reviewMap(capture.Report["broker_close_snapshot"])["result"])
		if runID := stringFromMap(result, "run_id"); runID != "" && c.CaptureRunID != runID {
			warn("capture_run_mismatch", "任务报告与券商收盘快照的批次不一致")
			return
		}
	}
	account.CloseCoverage = c
	if c.Cash.LaterFills > 0 {
		warn("fills_after_cash", fmt.Sprintf("资金观测后新增 %d 笔成交，涉及 %d 笔委托", c.Cash.LaterFills, c.Cash.LaterOrders))
	}
	if c.FillReply == nil {
		warn("fill_reply_unverified", "无法核验本批成交查询")
	} else {
		if c.FillReply.LaterFills > 0 {
			warn("fills_after_fill_reply", fmt.Sprintf("成交查询末页后新增 %d 笔成交", c.FillReply.LaterFills))
		}
		if c.FillReply.LedgerOnly > 0 || c.FillReply.ReplyOnly > 0 {
			warn("fill_identity_gap", fmt.Sprintf("按成交与委托编号核对：仅账本 %d 笔，仅查询 %d 笔", c.FillReply.LedgerOnly, c.FillReply.ReplyOnly))
		}
	}
	if c.Fees == nil {
		warn("fee_observation_unverified", "无法核验本批费用观测时间")
	} else {
		if c.Fees.LaterFills > 0 {
			warn("fills_after_fees", fmt.Sprintf("费用观测后新增 %d 笔成交", c.Fees.LaterFills))
		}
		if c.Fees.OrdersWithoutCompleteFee > 0 {
			warn("order_fee_gap", fmt.Sprintf("本批 %d 笔已成交委托缺少完整费用", c.Fees.OrdersWithoutCompleteFee))
		}
	}
	if c.UnverifiedRows > 0 {
		warn("fill_time_unverified", fmt.Sprintf("%d 条汇总或身份、成交时点无法核验的记录未计入时点统计", c.UnverifiedRows))
	}
}
