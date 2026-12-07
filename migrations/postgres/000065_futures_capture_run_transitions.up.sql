CREATE TABLE futures_capture_run_transitions (
    route_key TEXT NOT NULL,
    source_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    command_group TEXT NOT NULL,
    old_run_id TEXT NOT NULL CHECK (old_run_id ~ '^[0-9a-f]{40}$'),
    new_run_id TEXT NOT NULL CHECK (new_run_id ~ '^[0-9a-f]{40}$'),
    evidence JSONB NOT NULL,
    checked_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (route_key, source_id, epoch, command_group, old_run_id),
    CHECK (old_run_id <> new_run_id)
);
