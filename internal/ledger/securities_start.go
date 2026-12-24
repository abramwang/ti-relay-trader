package ledger

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
)

// ReservationStart is internal to the immutable first registration. It is
// neither a page of client data nor a new execution certificate.
type ReservationStart struct {
	Environment string                          `json:"environment"`
	Account     string                          `json:"account"`
	Day         string                          `json:"day"`
	Session     string                          `json:"session"`
	Generation  int64                           `json:"generation"`
	Baseline    string                          `json:"baseline"`
	Basis       CurrentBaselineRevisionEvidence `json:"basis"`
	Cash        string                          `json:"cash"`
	Sellable    map[string]int64                `json:"sellable"`
}

type storedOrderCondition struct {
	OrderCondition
	Start *ReservationStart `json:"account_start,omitempty"`
	SHA   string            `json:"account_start_sha256,omitempty"`
}

func (a *ReservationStart) checksum() string {
	// Only fixed fields, string keys and integers; independent of jsonb key order.
	b, _ := json.Marshal(a)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (r *ConditionalRegistration) storedCondition(id string) ([]byte, error) {
	c := storedOrderCondition{OrderCondition: r.Condition}
	if r.AccountBasis != nil && id == r.first {
		c.Start = &ReservationStart{Environment: r.Environment, Account: r.Account, Day: r.Day,
			Session: r.Session, Generation: r.Generation, Baseline: r.Condition.BaselineID,
			Basis: *r.AccountBasis, Cash: r.CashAvailable, Sellable: r.StartingSellable}
		c.SHA = c.Start.checksum()
	}
	return json.Marshal(c)
}

// LoadReservationStart returns only the first registration of the most recent
// window for the current ordinary day. Never fall back to an older window.
// All live source, publication and exposure checks still run on submission.
func (s *SecuritiesCommandStore) LoadReservationStart(ctx context.Context, account string) (*ReservationStart, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = s.check(ctx, tx); err != nil {
		return nil, err
	}
	var body []byte
	var session, day string
	var generation int64
	err = tx.QueryRowContext(ctx, `WITH latest AS (
 SELECT * FROM securities_reservations WHERE account_id=$1
 AND trade_date=(clock_timestamp() AT TIME ZONE 'Asia/Shanghai')::date
 ORDER BY command_id DESC LIMIT 1
), initial AS (
 SELECT r.* FROM securities_reservations r JOIN latest l USING(account_id, trade_date)
 WHERE l.prior_book LIKE 'account.v1:%' AND r.prior_book=l.prior_book
 AND r.condition->>'baseline_id'=l.condition->>'baseline_id'
 ORDER BY r.command_id LIMIT 1
)
SELECT r.condition,to_char(r.trade_date,'YYYY-MM-DD'),r.counter_session_id,r.connection_generation
FROM initial r JOIN securities_command_intents i USING(command_id,account_id)
JOIN securities_command_publications p USING(command_id,account_id)
WHERE i.environment=$2 AND i.stream_key=$3 AND i.action='order.submit'`,
		account, s.environment, s.conditionalStream(account)).Scan(&body, &day, &session, &generation)
	if err != nil {
		return nil, err
	}
	var c storedOrderCondition
	if json.Unmarshal(body, &c) != nil || c.Start == nil {
		return nil, ErrOrderCondition
	}
	a := c.Start
	if a.checksum() != c.SHA || a.Environment != s.environment || a.Account != account || a.Day != day ||
		a.Session != session || a.Generation != generation || a.Generation <= 0 || a.Session == "" ||
		a.Baseline == "" || a.Baseline != c.BaselineID || !a.Basis.valid() || a.Basis.AccountRevision != c.LedgerRevision {
		return nil, ErrOrderCondition
	}
	return a, tx.Commit()
}
