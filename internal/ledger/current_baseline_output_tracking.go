package ledger

import "context"

// Optional while only partial candidates are supported. A partially disabled
// installation is an error, not permission to silently return to legacy reads.
func currentBaselineOutputTracking(ctx context.Context, q currentBaselineReader) (installed, available bool, err error) {
	var marker bool
	var present, valid int
	err = q.QueryRowContext(ctx, `SELECT to_regprocedure('account_baseline_output_accounts(text)') IS NOT NULL,
count(t.oid),count(t.oid) FILTER(WHERE t.tgtype=r.kind AND t.tgenabled IN ('O','A') AND p.proname=r.fn AND p.pronargs=0)
FROM (VALUES
('raw_stream_messages','account_baseline_physical_output_watch','observe_account_baseline_physical_output',29),
('ledger_stream_read_batches','account_baseline_output_receipt_watch','observe_account_baseline_output_receipt',5),
('ledger_stream_read_entries','account_baseline_output_receipt_watch','observe_account_baseline_output_receipt',5)
) AS r(tbl,trig,fn,kind)
LEFT JOIN pg_class c ON c.oid=to_regclass(r.tbl)
LEFT JOIN pg_trigger t ON t.tgrelid=c.oid AND t.tgname=r.trig
LEFT JOIN pg_proc p ON p.oid=t.tgfoid AND p.pronamespace=c.relnamespace`).Scan(&marker, &present, &valid)
	return marker || present > 0, marker && valid == 3, err
}
