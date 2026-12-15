package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// ProfilePublication owns a single account's calculation and write snapshot.
// It is separate from the read-only review and cannot commit a stream handoff.
type ProfilePublication struct {
	view           *ProfileReview
	account, reply string
}

func (repo *Repository) BeginProfilePublication(ctx context.Context, expected, reply, binding, account string) (*ProfilePublication, error) {
	db, ok := repo.exec.(*sql.DB)
	if !ok || !validHandoffToken(binding) || account == "" {
		return nil, ErrLedgerCaptureBinding
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	// Writable transaction, but no stream is authorized for binding changes.
	view, err := openProfileReview(ctx, tx, expected, map[string]bool{})
	if err != nil {
		return nil, err
	}
	if err := view.verifyProfileReply(ctx, reply, binding); err != nil {
		view.Close()
		return nil, err
	}
	return &ProfilePublication{view: view, account: account, reply: reply}, nil
}

func (p *ProfilePublication) Store() *Repository     { return NewRepository(p.view.tx) }
func (p *ProfilePublication) IdentityDigest() string { return p.view.IdentityDigest() }
func (p *ProfilePublication) Close()                 { p.view.Close() }

// Take locks only after market requests finish. In REPEATABLE READ a concurrent
// change to any selected row now fails the transaction instead of silently
// publishing against a superseded snapshot or a different receiver.
func (p *ProfilePublication) lockInputs(ctx context.Context, day string, inputs PerformanceInputs) error {
	tx := p.view.tx
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM account_baseline_revision_epoch WHERE singleton FOR SHARE`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM performance_account_inceptions WHERE account_id=$1 FOR SHARE`, p.account); err != nil {
		return err
	}
	for _, stmt := range []string{
		`SELECT 1 FROM asset_snapshots WHERE account_id=$1 AND trade_date=$2::date AND snapshot_type IN ('open','broker_close','close') FOR SHARE`,
		`SELECT 1 FROM position_snapshots WHERE account_id=$1 AND trade_date=$2::date AND snapshot_type IN ('open','broker_close','close') FOR SHARE`,
		`SELECT 1 FROM performance_position_cost_states WHERE account_id=$1 AND trade_date=$2::date FOR SHARE`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, p.account, day); err != nil {
			return err
		}
	}
	var reports int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
		SELECT 1 FROM job_runs WHERE trade_date=$1::date AND (job_name,run_id) IN
		(('pre_open_init',$2),('post_close_capture',$3),('post_close_settlement',$4)) FOR SHARE
	) AS selected`, day, inputs.OpenRunID, inputs.CaptureRunID, inputs.CloseRunID).Scan(&reports); err != nil {
		return err
	}
	if reports != 3 {
		return ErrPerformanceInputs
	}
	return nil
}

// Publish permits an initial publication or an exact replay only. In particular
// a legacy cost-only day is not evidence that this preview has been published.
func (p *ProfilePublication) Publish(ctx context.Context, inputs PerformanceInputs, digest string, costs []PositionCostState, next NAVPair) (pair NAVPair, err error) {
	defer p.Close()
	defer func() {
		var dbErr interface{ SQLState() string }
		if errors.As(err, &dbErr) && (dbErr.SQLState() == "40001" || dbErr.SQLState() == "40P01" || isUniqueViolation(err)) {
			err = ErrNAVConflict
		}
	}()
	n := next.NAV
	if n.AccountID != p.account || n.Status != "provisional" || next.Reconciliation.Details == nil || !validHandoffToken(digest) {
		return NAVPair{}, ErrInvalidLedgerInput
	}
	if err := p.lockInputs(ctx, n.TradeDate, inputs); err != nil {
		return NAVPair{}, err
	}
	store := p.Store()
	q := PositionCostStateQuery{AccountID: p.account, TradeDate: n.TradeDate}
	rows, err := store.ListPositionCostStates(ctx, q)
	if err != nil {
		return NAVPair{}, err
	}
	if n.Version == 1 {
		if len(rows) != 0 {
			return NAVPair{}, ErrNAVConflict
		}
		for _, c := range costs {
			if c.AccountID != p.account || c.TradeDate != n.TradeDate || (c.Status != "estimated" && c.Status != "calculated") {
				return NAVPair{}, ErrPerformanceInputs
			}
			if _, err := store.UpsertPositionCostState(ctx, c); err != nil {
				return NAVPair{}, err
			}
		}
		rows, err = store.ListPositionCostStates(ctx, q)
		if err != nil {
			return NAVPair{}, err
		}
	}
	if len(rows) != len(costs) {
		return NAVPair{}, ErrNAVConflict
	}
	// Bind the actual stored rows (including database precision and defaults).
	// On replay even one edited or missing cost bucket prevents reuse.
	raw, err := json.Marshal(rows)
	if err != nil {
		return NAVPair{}, err
	}
	next.Reconciliation.Details["grouped_preview_sha256"] = digest
	next.Reconciliation.Details["grouped_inputs"] = inputs
	next.Reconciliation.Details["grouped_cost_sha256"] = baselineHash(raw)
	next.NAV.Source = "relay.economic_nav.grouped"
	tx := p.view.tx
	pair, err = commitNAV(ctx, tx, PublishNAV, NAVPair{}, next)
	if err != nil {
		return NAVPair{}, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM stream_checkpoints WHERE stream_key=$1 FOR SHARE`, p.reply); err != nil {
		return NAVPair{}, err
	}
	if err := tx.Commit(); err != nil {
		return NAVPair{}, err
	}
	return pair, nil
}
