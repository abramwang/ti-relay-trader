CREATE TABLE futures_connection_logs (
    log_id BIGSERIAL PRIMARY KEY,
    route_key TEXT NOT NULL,
    scope_json JSONB NOT NULL,
    source_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    event_id TEXT NOT NULL CHECK (length(event_id)=64),
    event_sha256 TEXT NOT NULL CHECK (length(event_sha256)=64),
    session_id TEXT NOT NULL,
    generation BIGINT CHECK (generation>0),
    action TEXT NOT NULL CHECK (action IN ('login_success','front_disconnected')),
    observed_at TIMESTAMPTZ NOT NULL,
    reason TEXT NOT NULL,
    stream_key TEXT NOT NULL,
    entry_id TEXT NOT NULL,
    body BYTEA NOT NULL,
    body_sha256 TEXT NOT NULL CHECK (length(body_sha256)=64),
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    UNIQUE(route_key,source_id,epoch,event_id)
);
CREATE INDEX futures_connection_logs_page ON futures_connection_logs(route_key,source_id,epoch,observed_at DESC,log_id DESC);
CREATE INDEX futures_connection_logs_session ON futures_connection_logs(route_key,source_id,epoch,session_id,action,observed_at);
