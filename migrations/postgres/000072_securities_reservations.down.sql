DO $$ BEGIN
    LOCK TABLE securities_reservations IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT FROM securities_reservations) THEN
        RAISE EXCEPTION 'Cannot discard accepted securities reservations';
    END IF;
END $$;
DROP TABLE securities_reservations;
