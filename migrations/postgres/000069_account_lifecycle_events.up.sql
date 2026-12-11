CREATE TABLE account_lifecycle_events (
    environment TEXT NOT NULL CHECK (environment IN ('production', 'test')),
    event_id TEXT NOT NULL,
    account_id TEXT NOT NULL REFERENCES accounts(account_id),
    effective_date DATE NOT NULL,
    effective_time TEXT,
    action TEXT NOT NULL CHECK (action IN ('account_disabled', 'account_enabled', 'trading_paused', 'trading_resumed')),
    reason TEXT NOT NULL,
    evidence_ref TEXT NOT NULL,
    recorded_by TEXT NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (environment, event_id),
    CHECK (effective_time IS NULL OR effective_time ~ '^([01][0-9]|2[0-3]):[0-5][0-9](:[0-5][0-9])?$')
);
CREATE INDEX account_lifecycle_events_account_date_idx
    ON account_lifecycle_events(environment, account_id, effective_date, event_id);
COMMENT ON TABLE account_lifecycle_events IS
    'Evidence-backed operating history only; never changes permissions, holdings or NAV. Time is Asia/Shanghai; NULL means date precision.';
