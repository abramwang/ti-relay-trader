DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM futures_capture_run_transitions) THEN
        RAISE EXCEPTION 'Redis continuity evidence must not be discarded';
    END IF;
END $$;
DROP TABLE futures_capture_run_transitions;
