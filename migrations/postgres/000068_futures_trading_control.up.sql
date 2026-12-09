CREATE TABLE futures_trading_control_events (
    log_id BIGSERIAL PRIMARY KEY,
    route_key TEXT NOT NULL,
    scope_json JSONB NOT NULL,
    request_key TEXT NOT NULL,
    request_sha256 TEXT NOT NULL,
    revision BIGINT NOT NULL CHECK (revision > 0),
    previous_paused BOOLEAN NOT NULL,
    paused BOOLEAN NOT NULL,
    body BYTEA NOT NULL,
    body_sha256 TEXT NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL,
    CHECK (previous_paused <> paused),
    UNIQUE (route_key, request_key),
    UNIQUE (route_key, revision)
);
CREATE INDEX futures_trading_control_logs ON futures_trading_control_events(route_key, recorded_at DESC, log_id DESC);
