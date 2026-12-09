package futures

import (
	"context"
	"time"

	"ti-relay-trader/internal/timeutil"
)

// Display-only eligibility, never a reusable command permission. Publication
// still checks the current raw heartbeat, source binding and order evidence.
type TerminalExecutionView struct {
	TradingControl          *TradingControlState  `json:"trading_control,omitempty"`
	SubmitAuthorized        bool                  `json:"submit_authorized"`
	CancelAuthorized        bool                  `json:"cancel_authorized"`
	AuthorizationPersistent bool                  `json:"authorization_persistent,omitempty"`
	SubmitEnabled           bool                  `json:"submit_enabled"`
	CancelEnabled           bool                  `json:"cancel_enabled"`
	ValidUntil              time.Time             `json:"valid_until"`
	TradeDate               string                `json:"trade_date"`
	PriceSource             string                `json:"price_source"`
	Reason                  string                `json:"reason"`
	CFFEX                   *CFFEXExecutionView   `json:"cffex,omitempty"`
	Markets                 []MarketExecutionView `json:"markets,omitempty"`
}

type MarketExecutionView struct {
	MarketExecutionPolicy
	SubmitEnabled bool      `json:"submit_enabled"`
	CancelEnabled bool      `json:"cancel_enabled"`
	ValidUntil    time.Time `json:"valid_until"`
}

// Legacy top-level eligibility remains the SHFE assessment's day sessions.
// Clients must use this separate scope when rendering a CFFEX order control.
type CFFEXExecutionView struct {
	Products      []string  `json:"products"`
	MaxOrderQty   Count     `json:"max_order_qty"`
	SubmitEnabled bool      `json:"submit_enabled"`
	CancelEnabled bool      `json:"cancel_enabled"`
	ValidUntil    time.Time `json:"valid_until"`
}

func (s *TestOrderService) TerminalExecution(account TerminalAccount, now time.Time) (v TerminalExecutionView) {
	v = TerminalExecutionView{Reason: "relay_account_read_only", PriceSource: "meridian_futures_snapshot.v1"}
	defer func() {
		if !manualTestRoute(account.Route) || s.store == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		control, err := s.TradingControl(ctx, account.AccountID)
		if err == nil {
			v.TradingControl = &control
		}
		if err == nil && !control.Paused {
			return
		}
		v.SubmitAuthorized, v.SubmitEnabled = false, false
		for i := range v.Markets {
			v.Markets[i].SubmitEnabled = false
		}
		if v.CFFEX != nil {
			v.CFFEX.SubmitEnabled = false
		}
		v.Reason = "trading_paused"
		if err != nil {
			v.Reason = "trading_control_unavailable"
		}
	}()
	a, ok := s.accounts[account.AccountID]
	if !ok || a.Source.Scope.Route != account.Route || !a.authorizationActive(now) {
		return v
	}
	v.SubmitAuthorized, v.CancelAuthorized = a.SubmitEnabled, a.CancelEnabled
	v.AuthorizationPersistent = a.AuthorizationPersistent
	for _, p := range a.Markets {
		v.Markets = append(v.Markets, MarketExecutionView{MarketExecutionPolicy: *cloneMarketPolicy(&p)})
	}
	if a.CFFEX != nil && a.CFFEX.validate() == nil {
		v.CFFEX = &CFFEXExecutionView{Products: append([]string(nil), a.CFFEX.Products...), MaxOrderQty: a.CFFEX.MaxOrderQty}
	}
	if account.Capture == nil || !account.Capture.Ready || !account.Capture.ValidUntil.After(now) {
		v.Reason = "relay_capture_unavailable"
		return v
	}
	h := account.Heartbeat
	v.Reason = "broker_not_ready"
	if account.ConnectionError != "" || account.LedgerError != "" || account.LocalOrderError != "" || account.ConnectionState != "execution" || h == nil || h.AuthorizationOwner != "relay" || h.SessionID == "" || h.TradeDate == nil || h.ConnectionGeneration == nil || *h.ConnectionGeneration < 1 || h.ProducedAt.After(now) || !now.Before(h.ProducedAt.Add(5*time.Second)) || !h.RedisReady || !h.BrokerReady || !h.SettlementConfirmed || h.RecoveryClear == nil || !*h.RecoveryClear || h.RuntimeBlockedReason != "" || h.StateText == "stopping" || h.State == "STOPPED" {
		return v
	}
	v.TradeDate = *h.TradeDate
	v.Reason = "outside_test_session"
	local := now.In(timeutil.Location())
	if a.Markets != nil {
		for i := range v.Markets {
			m := &v.Markets[i]
			end, open := m.sessionEnd(local)
			if m.ManualTest {
				v.PriceSource = manualTestPriceSource
			}
			if !open || (!m.ManualTest && local.Format("20060102") != v.TradeDate) {
				continue
			}
			m.SubmitEnabled, m.CancelEnabled = a.SubmitEnabled && h.AcceptingTradeCommands, a.CancelEnabled && h.AcceptingCancelCommands
			m.ValidUntil = a.limitAuthorization(h.ProducedAt.Add(5 * time.Second))
			for _, limit := range []time.Time{end, account.Capture.ValidUntil} {
				if limit.Before(m.ValidUntil) {
					m.ValidUntil = limit
				}
			}
		}
		// No aggregate permission: clients must select the intended market.
		v.Reason = "market_policy_required"
		return v
	}
	if v.CFFEX != nil && local.Format("20060102") == v.TradeDate {
		if end, open := cffexIndexSessionEnd(local); open {
			v.CFFEX.SubmitEnabled = a.SubmitEnabled && h.AcceptingTradeCommands
			v.CFFEX.CancelEnabled = a.CancelEnabled && h.AcceptingCancelCommands
			v.CFFEX.ValidUntil = a.limitAuthorization(h.ProducedAt.Add(5 * time.Second))
			for _, limit := range []time.Time{end, account.Capture.ValidUntil} {
				if limit.Before(v.CFFEX.ValidUntil) {
					v.CFFEX.ValidUntil = limit
				}
			}
		}
	}
	segment := assessmentDaySegment(local)
	if segment == 0 || local.Format("20060102") != v.TradeDate {
		return v
	}
	endMinute := []int{615, 690, 900}[segment-1]
	end := time.Date(local.Year(), local.Month(), local.Day(), endMinute/60, endMinute%60, 0, 0, local.Location())
	v.ValidUntil = a.limitAuthorization(h.ProducedAt.Add(5 * time.Second))
	for _, limit := range []time.Time{end, account.Capture.ValidUntil} {
		if limit.Before(v.ValidUntil) {
			v.ValidUntil = limit
		}
	}
	v.SubmitEnabled = a.SubmitEnabled && h.AcceptingTradeCommands
	v.CancelEnabled = a.CancelEnabled && h.AcceptingCancelCommands
	v.Reason = ""
	if !v.SubmitEnabled && !v.CancelEnabled {
		v.Reason = "relay_or_counter_read_only"
	}
	return v
}
