package accountbaseline

import (
	"encoding/json"
	"regexp"
	"slices"
	"time"
)

// SimulationCarry pins one reviewed, fully sellable carry-in discrepancy.
// Only a private ordinary TEST reader can supply this; never an order request.
type SimulationCarry struct {
	AccountID  string `json:"account_id"`
	TradeDate  string `json:"trade_date"`
	OpeningID  string `json:"opening_baseline_id"`
	SecurityID string `json:"security_id"`
	From       int64  `json:"opening_qty"`
	To         int64  `json:"reviewed_qty"`
}

var carryOpeningID = regexp.MustCompile(`^pb-[0-9a-f]{64}$`)
var carrySecurityID = regexp.MustCompile(`^[0-9]{6}\.(SH|SZ)$`)

func (c SimulationCarry) ValidFor(account string) bool {
	_, err := time.Parse(time.DateOnly, c.TradeDate)
	return err == nil && account != "" && c.AccountID == account && carryOpeningID.MatchString(c.OpeningID) &&
		carrySecurityID.MatchString(c.SecurityID) && c.From > 0 && c.To > c.From
}

// Only the in-memory comparison changes. The fresh broker pages and the
// original open must remain independently readable, even after a later fill.
func (c SimulationCarry) comparison(open []json.RawMessage) ([]json.RawMessage, bool) {
	var out []json.RawMessage
	for i, raw := range open {
		var p struct {
			daySecurity
			Qty      int64 `json:"quantity"`
			Sellable int64 `json:"sellable_qty"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return nil, false
		}
		if p.Symbol+"."+p.Exchange != c.SecurityID {
			continue
		}
		if out != nil || p.Qty != c.From || p.Sellable != c.From {
			return nil, false
		}
		p.Qty, p.Sellable = c.To, c.To
		out = slices.Clone(open)
		out[i], _ = json.Marshal(p)
	}
	return out, out != nil
}
