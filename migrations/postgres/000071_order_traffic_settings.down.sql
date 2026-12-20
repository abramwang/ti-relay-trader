DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM order_traffic_settings) THEN
        RAISE EXCEPTION 'cannot discard configured order traffic controls';
    END IF;
END $$;
DROP INDEX IF EXISTS raw_trade_flow_account_time;
DROP TABLE order_traffic_settings;
