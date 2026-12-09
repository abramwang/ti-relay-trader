DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM futures_trading_control_events) THEN
    RAISE EXCEPTION 'trading control evidence must not be discarded';
  END IF;
END $$;
DROP TABLE futures_trading_control_events;
