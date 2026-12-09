DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM futures_connection_logs) THEN
        RAISE EXCEPTION 'connection log evidence must not be discarded by rollback';
    END IF;
END $$;
DROP TABLE futures_connection_logs;
