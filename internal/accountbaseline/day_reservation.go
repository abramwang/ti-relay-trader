package accountbaseline

import (
	"encoding/json"
	"strings"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/trading"
)

// AccountReservation takes its starting resources from the server's fixed
// view. The publisher will attach a new revision and policy under its lock.
func (w *DayWindow) AccountReservation(env string, req trading.SubmitOrderRequest, now time.Time) (*ledger.ConditionalRegistration, error) {
	if w == nil || w.Manifest.RevisionEvidence == nil {
		return nil, ledger.ErrOrderCondition
	}
	b := *w.Manifest.RevisionEvidence
	c := ledger.OrderCondition{BaselineID: w.Manifest.BaselineID, LedgerRevision: b.AccountRevision}
	p, err := w.reservation(env, c, req, now, true)
	if err != nil {
		return nil, err
	}
	p.AccountBasis = &b
	p.StartingSellable = w.sellable
	p.BasisValidUntil = *w.Manifest.ValidUntil
	// This proof is unusable until the sender attaches a live traffic sample.
	p.ValidUntil = time.Time{}
	return p, nil
}

// ResumeReservations builds a private, expired starting point. Only managed
// orders with a matching existing registration may use it. It has no pages.
func ResumeReservations(a *ledger.ReservationStart) (*DayWindow, error) {
	cash, err := json.Marshal(map[string]json.Number{"cash_available": json.Number(a.Cash)})
	if err != nil || a.Cash == "" {
		return nil, ledger.ErrOrderCondition
	}
	w := &DayWindow{sellable: a.Sellable}
	m := &w.Manifest
	m.Scope = ledger.CurrentBaselineScope{Environment: a.Environment, BrokerID: "huaxin", GatewayID: a.Account,
		AccountID: a.Account, TradeDate: strings.ReplaceAll(a.Day, "-", ""), CounterSessionID: a.Session, ConnectionGeneration: &a.Generation}
	m.BaselineID, m.RevisionEvidence, m.Cash = a.Baseline, &a.Basis, cash
	m.ValidUntil, m.Completeness, m.MissingSecurityMeansZero = &time.Time{}, "complete", true
	m.Consistency.Coverage = map[string]any{"policy": dayPolicy}
	return w, nil
}

// Reservation supplies server-side resources only. Registration must still
// recheck the revision under lock; an immutable read by itself holds nothing.
func (w *DayWindow) Reservation(environment string, c ledger.OrderCondition, req trading.SubmitOrderRequest, now time.Time) (*ledger.ConditionalRegistration, error) {
	return w.reservation(environment, c, req, now, false)
}

func (w *DayWindow) reservation(environment string, c ledger.OrderCondition, req trading.SubmitOrderRequest, now time.Time, managed bool) (*ledger.ConditionalRegistration, error) {
	m := w.Manifest
	if m.Scope.AccountID != req.AccountID || m.Scope.Environment != environment || m.Scope.BrokerID != "huaxin" || m.Scope.GatewayID != req.AccountID ||
		m.Consistency.Coverage["policy"] != dayPolicy ||
		m.Scope.TradeDate != strings.ReplaceAll(req.TradeDate, "-", "") || m.Scope.ConnectionGeneration == nil ||
		m.ValidUntil == nil || !managed && !now.Before(*m.ValidUntil) || m.RevisionEvidence == nil || m.RevisionEvidence.AccountRevision != c.LedgerRevision ||
		m.Completeness != "complete" || !m.MissingSecurityMeansZero || c.BaselineID != m.BaselineID {
		return nil, ledger.ErrOrderCondition
	}
	var asset struct {
		Cash json.Number `json:"cash_available"`
	}
	if json.Unmarshal(m.Cash, &asset) != nil || asset.Cash == "" {
		return nil, ledger.ErrOrderCondition
	}
	p := &ledger.ConditionalRegistration{Environment: environment, GatewayID: m.Scope.GatewayID, Request: req, Condition: c, Revision: *m.RevisionEvidence, Account: req.AccountID, Day: req.TradeDate,
		ValidUntil: *m.ValidUntil, Session: m.Scope.CounterSessionID, Generation: *m.Scope.ConnectionGeneration, CashAvailable: asset.Cash.String()}
	if req.TradeSide == "S" {
		var ok bool
		p.Sellable, ok = w.sellable[req.Symbol+"."+string(req.Exchange)]
		if !ok {
			return nil, ledger.ErrOrderCondition
		}
	}
	return p, nil
}
