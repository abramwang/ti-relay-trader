DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM futures_closed_order_requests) THEN
        RAISE EXCEPTION 'cannot remove closed request protection with retained requests';
    END IF;
END $$;
DROP TABLE futures_closed_order_requests;
