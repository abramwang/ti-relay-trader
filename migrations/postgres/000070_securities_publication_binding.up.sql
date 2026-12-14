-- No account is activated by this migration. A production sender must match
-- an explicitly handed-off ledger account, physical stream and profile proof.
CREATE TABLE securities_production_publishers (
    account_id TEXT PRIMARY KEY CHECK (account_id <> ''),
    stream_key TEXT NOT NULL CHECK (stream_key ~ '^relay:prod:v1:huaxin:[^:]+:cmd[.]trade$'),
    binding_sha256 TEXT NOT NULL CHECK (binding_sha256 ~ '^[0-9a-f]{64}$'),
    UNIQUE (account_id, stream_key, binding_sha256)
);

-- Existing senders in this release hold the shared side through XADD and
-- archival. Never wait for a sender and then silently switch on stale evidence.
CREATE FUNCTION fence_securities_publisher_change() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE account TEXT;
BEGIN
    IF TG_OP = 'DELETE' THEN
        account := OLD.account_id;
    ELSE
        account := NEW.account_id;
    END IF;
    IF NOT pg_try_advisory_xact_lock(hashtextextended('relay.securities-publisher:' || account, 0)) THEN
        RAISE EXCEPTION 'securities publisher busy';
    END IF;
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER securities_publisher_change BEFORE INSERT OR DELETE ON securities_production_publishers
    FOR EACH ROW EXECUTE FUNCTION fence_securities_publisher_change();
CREATE TRIGGER securities_publisher_no_update BEFORE UPDATE ON securities_production_publishers
    FOR EACH ROW EXECUTE FUNCTION reject_account_baseline_mutation();
CREATE TRIGGER securities_publisher_no_truncate BEFORE TRUNCATE ON securities_production_publishers
    FOR EACH STATEMENT EXECUTE FUNCTION reject_account_baseline_mutation();

ALTER TABLE securities_command_intents
    DROP CONSTRAINT securities_command_intents_environment_check,
    ADD COLUMN production_binding_sha256 TEXT,
    ADD CONSTRAINT securities_command_environment CHECK (
        (environment = 'test' AND production_binding_sha256 IS NULL) OR
        (environment = 'production' AND production_binding_sha256 IS NOT NULL)
    ),
    ADD CONSTRAINT securities_command_publisher FOREIGN KEY (account_id, stream_key, production_binding_sha256)
        REFERENCES securities_production_publishers(account_id, stream_key, binding_sha256) ON DELETE RESTRICT;
