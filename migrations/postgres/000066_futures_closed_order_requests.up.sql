-- A request closed before command registration must never execute later.
CREATE TABLE futures_closed_order_requests (
    route_key text NOT NULL REFERENCES futures_command_routes(route_key),
    request_key text NOT NULL,
    scope_json jsonb NOT NULL,
    request_body bytea NOT NULL,
    request_sha256 text NOT NULL,
    closed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (route_key, request_key)
);
