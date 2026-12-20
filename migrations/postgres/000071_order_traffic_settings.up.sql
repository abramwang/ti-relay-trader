-- One account policy across all Relay entry points; no implicit live limits.
CREATE TABLE order_traffic_settings (
    scope text PRIMARY KEY CHECK (length(scope)>0),
    daily integer NOT NULL CHECK (daily BETWEEN 1 AND 1000000),
    per_second integer NOT NULL CHECK (per_second BETWEEN 1 AND 1000),
    cancel_bp integer NOT NULL CHECK (cancel_bp BETWEEN 1 AND 10000),
    paused boolean NOT NULL DEFAULT false,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision>0),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
-- A futures-only ledger has no securities archive.
DO $$
BEGIN
    IF to_regclass('raw_stream_messages') IS NOT NULL THEN
        CREATE INDEX raw_trade_flow_account_time ON raw_stream_messages(account_id,received_at)
            WHERE direction='in' AND stream_role='cmd.trade';
    END IF;
END $$;
