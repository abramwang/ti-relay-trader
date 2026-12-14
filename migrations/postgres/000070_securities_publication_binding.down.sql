-- Serialize the emptiness check with both registrations and handoffs.
LOCK TABLE securities_command_intents, securities_production_publishers IN ACCESS EXCLUSIVE MODE;
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM securities_production_publishers)
        OR EXISTS (SELECT 1 FROM securities_command_intents WHERE environment <> 'test') THEN
        RAISE EXCEPTION 'production securities publisher or intent exists; downgrade refused';
    END IF;
END $$;
ALTER TABLE securities_command_intents
    DROP CONSTRAINT securities_command_publisher,
    DROP CONSTRAINT securities_command_environment,
    DROP COLUMN production_binding_sha256,
    ADD CONSTRAINT securities_command_intents_environment_check CHECK (environment = 'test');
DROP TABLE securities_production_publishers;
DROP FUNCTION fence_securities_publisher_change();
