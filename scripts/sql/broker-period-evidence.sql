-- Execute in a read-only transaction. One statement gives a consistent snapshot.
-- Parameters: $1 account, $2 first date, $3 last date; never interpolate identities.
WITH scope AS (
    SELECT $1::text AS account_id, $2::date AS date_from, $3::date AS date_to
), nav AS (
    SELECT n.account_id, n.trade_date::text, n.version, n.status, n.formula_version,
           n.open_economic_nav::text, n.external_net_flow::text,
           n.account_day_pnl::text, n.close_economic_nav::text,
           n.cumulative_nav::text, n.quality_flags,
           n.pnl_components->'broker_statement' AS broker_statement
    FROM performance_nav_versions n, scope s
    WHERE n.account_id=s.account_id AND n.is_current
      AND n.trade_date BETWEEN s.date_from AND s.date_to
    ORDER BY n.trade_date
), cash AS (
    SELECT c.account_id, c.trade_date::text, c.entry_id, c.ledger_type,
           c.flow_class, c.amount::text, c.status, c.effective_at,
           c.source, c.raw_payload
    FROM cash_ledger c, scope s
    WHERE c.account_id=s.account_id AND c.flow_class='external_flow'
      AND c.trade_date BETWEEN s.date_from AND s.date_to
    ORDER BY c.trade_date, c.cash_ledger_pk
), assets AS (
    SELECT a.account_id, a.trade_date::text, a.snapshot_type, a.cash_total::text,
           a.market_value::text, a.net_asset::text, a.reverse_repo_receivable::text,
           a.source, a.captured_at
    FROM asset_snapshots a, scope s
    WHERE a.account_id=s.account_id AND a.trade_date BETWEEN s.date_from AND s.date_to
      AND a.snapshot_type IN ('open','broker_close','close')
    ORDER BY a.trade_date, a.snapshot_type
), positions AS (
    SELECT p.account_id, p.trade_date::text, p.snapshot_type, p.symbol, p.exchange,
           p.quantity, p.shareholder_id, p.source, p.captured_at
    FROM position_snapshots p, scope s
    WHERE p.account_id=s.account_id AND p.trade_date BETWEEN s.date_from AND s.date_to
      AND p.snapshot_type IN ('broker_close','close')
    ORDER BY p.trade_date, p.snapshot_type, p.exchange, p.symbol
), executions AS (
    SELECT f.account_id, f.trade_date::text, f.symbol, f.exchange, f.trade_side,
           f.business_type, count(*) AS rows, sum(f.qty) AS quantity,
           sum(f.price*f.qty)::text AS gross_amount,
           count(*) FILTER (WHERE f.fill_id LIKE 'relay-summary:%') AS summary_rows
    FROM fills f, scope s
    WHERE f.account_id=s.account_id AND f.trade_date BETWEEN s.date_from AND s.date_to
    GROUP BY f.account_id, f.trade_date, f.symbol, f.exchange, f.trade_side, f.business_type
    ORDER BY f.trade_date, f.exchange, f.symbol, f.trade_side, f.business_type
)
SELECT jsonb_build_object(
    'schema', 'relay.broker_period_evidence.v1',
    'database_name', current_database(),
    'transaction_read_only', current_setting('transaction_read_only'),
    'captured_at', statement_timestamp(),
    'account_id', s.account_id, 'date_from', s.date_from::text, 'date_to', s.date_to::text,
    'nav', COALESCE((SELECT jsonb_agg(to_jsonb(n)) FROM nav n), '[]'::jsonb),
    'cash', COALESCE((SELECT jsonb_agg(to_jsonb(c)) FROM cash c), '[]'::jsonb),
    'assets', COALESCE((SELECT jsonb_agg(to_jsonb(a)) FROM assets a), '[]'::jsonb),
    'positions', COALESCE((SELECT jsonb_agg(to_jsonb(p)) FROM positions p), '[]'::jsonb),
    'executions', COALESCE((SELECT jsonb_agg(to_jsonb(e)) FROM executions e), '[]'::jsonb)
) AS snapshot FROM scope s;
