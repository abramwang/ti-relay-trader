package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var ErrNAVConflict = errors.New("economic NAV or reconciliation changed")

type NAVPair struct {
	NAV            PerformanceNAV
	Reconciliation NAVReconciliation
	Reused         bool `json:"-"`
}

type NAVAction uint8

const (
	PublishNAV NAVAction = iota + 1
	ObserveNAV
	ReviewNAV
)

// CommitNAV is the only economic NAV write operation exposed to the calculation
// service. base is the current version seen before calculation (zero for a first
// publication). Do not hold a writer lock while waiting for market data.
func (repo *Repository) CommitNAV(ctx context.Context, action NAVAction, base, next NAVPair) (NAVPair, error) {
	if repo == nil {
		return NAVPair{}, ErrInvalidLedgerInput
	}
	switch db := repo.exec.(type) {
	case *sql.DB:
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			return NAVPair{}, err
		}
		defer tx.Rollback()
		pair, err := commitNAV(ctx, tx, action, base, next)
		if err != nil {
			return NAVPair{}, err
		}
		if err := tx.Commit(); err != nil {
			return NAVPair{}, err
		}
		return pair, nil
	case *sql.Tx:
		// Recovery tools own a larger transaction. A Go validation or encoding
		// error after the first SQL statement must also undo the first write.
		if _, err := db.ExecContext(ctx, "SAVEPOINT relay_nav_pair"); err != nil {
			return NAVPair{}, err
		}
		pair, err := commitNAV(ctx, db, action, base, next)
		if err != nil {
			if _, rollbackErr := db.ExecContext(ctx, "ROLLBACK TO SAVEPOINT relay_nav_pair"); rollbackErr != nil {
				_ = db.Rollback()
				return NAVPair{}, errors.Join(err, rollbackErr)
			}
		}
		if _, releaseErr := db.ExecContext(ctx, "RELEASE SAVEPOINT relay_nav_pair"); releaseErr != nil {
			_ = db.Rollback()
			return NAVPair{}, errors.Join(err, releaseErr)
		}
		return pair, err
	default:
		return NAVPair{}, fmt.Errorf("%w: NAV publication requires a database transaction", ErrInvalidLedgerInput)
	}
}

func commitNAV(ctx context.Context, tx *sql.Tx, action NAVAction, base, next NAVPair) (NAVPair, error) {
	n, r := next.NAV, next.Reconciliation
	day, err := normalizeTradeDate(n.TradeDate)
	if err != nil || day == "" || day != n.TradeDate || n.AccountID == "" || n.AccountID != r.AccountID || day != r.TradeDate ||
		n.AccountID != strings.TrimSpace(n.AccountID) || strings.TrimSpace(r.ReconciliationID) == "" ||
		(base.NAV.PerformanceNAVPK != 0 && (base.NAV.AccountID != n.AccountID || base.NAV.TradeDate != day)) {
		return NAVPair{}, ErrInvalidLedgerInput
	}
	// A new day has no row to lock. Serialize even the very first publication,
	// then read the actual current pair after acquiring the account/day lock.
	key := "relay.nav:" + n.AccountID + ":" + day
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, key); err != nil {
		return NAVPair{}, err
	}
	current, err := lockedNAV(ctx, tx, n.AccountID, day)
	if err != nil {
		return NAVPair{}, err
	}
	old, prior := current.NAV, current.Reconciliation
	writer := NewRepository(tx)
	if action == PublishNAV {
		if n.PerformanceNAVPK != 0 || r.PerformanceNAVPK != 0 || r.ObservedTradeDate != day || n.CloseEconomicNAV != r.ProvisionalCloseNAV {
			return NAVPair{}, ErrInvalidLedgerInput
		}
		if prior.PerformanceNAVPK != 0 && n.FormulaVersion == old.FormulaVersion && n.Status == old.Status {
			same, err := sameNAVPublication(ctx, tx, current, next)
			if err != nil {
				return NAVPair{}, err
			}
			if same {
				current.Reused = true
				return current, nil
			}
		}
	}
	// A T+1 observation can change the reconciliation without changing the NAV.
	if old.PerformanceNAVPK != base.NAV.PerformanceNAVPK || old.Version != base.NAV.Version || !old.UpdatedAt.Equal(base.NAV.UpdatedAt) ||
		prior.PerformanceNAVPK != base.Reconciliation.PerformanceNAVPK || prior.ReconciliationID != base.Reconciliation.ReconciliationID ||
		!prior.UpdatedAt.Equal(base.Reconciliation.UpdatedAt) {
		return NAVPair{}, ErrNAVConflict
	}
	switch action {
	case PublishNAV:
		if n.Version != old.Version+1 || old.Status == "finalized" || prior.ReviewedBy != "" || !prior.ReviewedAt.IsZero() {
			return NAVPair{}, ErrNAVConflict
		}
		n, err = writer.UpsertPerformanceNAV(ctx, n)
		if err != nil {
			return NAVPair{}, err
		}
		r.PerformanceNAVPK = n.PerformanceNAVPK
	case ReviewNAV, ObserveNAV:
		if old.PerformanceNAVPK == 0 || n.PerformanceNAVPK != old.PerformanceNAVPK || r.PerformanceNAVPK != old.PerformanceNAVPK ||
			(prior.PerformanceNAVPK != 0 && prior.ReconciliationID != r.ReconciliationID) {
			return NAVPair{}, ErrNAVConflict
		}
		if action == ReviewNAV {
			if prior.PerformanceNAVPK == 0 || r.ReviewedAt.IsZero() || r.ReviewedBy == "" || prior.ObservedTradeDate != r.ObservedTradeDate {
				return NAVPair{}, ErrNAVConflict
			}
			n, err = writer.UpdatePerformanceNAVStatus(ctx, n)
			if err != nil {
				return NAVPair{}, err
			}
		} else {
			if prior.ReviewedBy != "" || !prior.ReviewedAt.IsZero() || r.ObservedTradeDate <= day || prior.ObservedTradeDate > r.ObservedTradeDate {
				return NAVPair{}, ErrNAVConflict
			}
			n = old
		}
	default:
		return NAVPair{}, ErrInvalidLedgerInput
	}
	r, err = writer.UpsertNAVReconciliation(ctx, r)
	if err != nil {
		return NAVPair{}, err
	}
	return NAVPair{NAV: n, Reconciliation: r}, nil
}

func lockedNAV(ctx context.Context, tx *sql.Tx, account, day string) (NAVPair, error) {
	n, err := scanPerformanceNAV(tx.QueryRowContext(ctx, `SELECT `+performanceNAVColumns+`
		FROM performance_nav_versions WHERE account_id=$1 AND trade_date=$2::date AND is_current FOR UPDATE`, account, day))
	if errors.Is(err, sql.ErrNoRows) {
		return NAVPair{}, nil
	}
	if err != nil {
		return NAVPair{}, err
	}
	r, err := scanNAVReconciliation(tx.QueryRowContext(ctx, `SELECT `+navReconciliationColumns+`
		FROM performance_nav_reconciliations WHERE performance_nav_pk=$1 FOR UPDATE`, n.PerformanceNAVPK))
	if errors.Is(err, sql.ErrNoRows) {
		return NAVPair{NAV: n}, nil
	}
	if err != nil {
		return NAVPair{}, err
	}
	if r.AccountID != account || r.TradeDate != day {
		return NAVPair{}, ErrNAVConflict
	}
	return NAVPair{NAV: n, Reconciliation: r}, nil
}

// Ignore generated version identities and write times only. Compare the
// actual JSON fields (including nested attribution, flags and provenance).
func sameNAVPublication(ctx context.Context, tx *sql.Tx, current, next NAVPair) (bool, error) {
	n, r := &next.NAV, &next.Reconciliation
	n.PerformanceNAVPK, n.Version, n.IsCurrent = current.NAV.PerformanceNAVPK, current.NAV.Version, current.NAV.IsCurrent
	n.CreatedAt, n.UpdatedAt, n.FinalizedAt = current.NAV.CreatedAt, current.NAV.UpdatedAt, current.NAV.FinalizedAt
	r.PerformanceNAVPK, r.ReconciliationID = current.Reconciliation.PerformanceNAVPK, current.Reconciliation.ReconciliationID
	r.CreatedAt, r.UpdatedAt = current.Reconciliation.CreatedAt, current.Reconciliation.UpdatedAt
	a, err := json.Marshal(current)
	if err != nil {
		return false, err
	}
	b, err := json.Marshal(next)
	if err != nil {
		return false, err
	}
	var same bool
	err = tx.QueryRowContext(ctx, `SELECT $1::jsonb=$2::jsonb`, a, b).Scan(&same)
	return same, err
}
