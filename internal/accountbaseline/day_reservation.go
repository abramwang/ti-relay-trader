package accountbaseline

import (
	"encoding/json"
	"strings"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/trading"
)

// Reservation supplies server-side resources only. Registration must still
// recheck the revision under lock; an immutable read by itself holds nothing.
func (w *DayWindow) Reservation(environment string, c ledger.OrderCondition, req trading.SubmitOrderRequest, now time.Time) (*ledger.ConditionalRegistration, error) {
	m := w.Manifest
	if m.Scope.AccountID != req.AccountID || m.Scope.Environment != environment || m.Scope.BrokerID != "huaxin" || m.Scope.GatewayID != req.AccountID ||
		m.Consistency.Coverage["policy"] != dayPolicy ||
		m.Scope.TradeDate != strings.ReplaceAll(req.TradeDate, "-", "") || m.Scope.ConnectionGeneration == nil ||
		m.ValidUntil == nil || !now.Before(*m.ValidUntil) || m.RevisionEvidence == nil || m.RevisionEvidence.AccountRevision != c.LedgerRevision ||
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
		cursor := ""
		for {
			page, err := w.Page("positions", cursor, 500)
			if err != nil {
				return nil, ledger.ErrOrderCondition
			}
			for _, raw := range page.Items {
				var pos struct {
					ID  string `json:"security_id"`
					Qty *int64 `json:"sellable_qty"`
				}
				if json.Unmarshal(raw, &pos) != nil {
					return nil, ledger.ErrOrderCondition
				}
				if pos.ID == req.Symbol+"."+string(req.Exchange) && pos.Qty != nil {
					p.Sellable = *pos.Qty
					return p, nil
				}
			}
			if page.NextCursor == "" {
				return nil, ledger.ErrOrderCondition
			}
			cursor = page.NextCursor
		}
	}
	return p, nil
}
