-- No sorting/parsing of the entire historical stream on every new order.
-- Invalid IDs sort first, so they cannot disappear behind a valid tail.
CREATE INDEX raw_securities_numeric_tail ON raw_stream_messages(stream_key,
    (CASE WHEN stream_id ~ '^[0-9]{1,20}-[0-9]{1,20}$'
     THEN string_to_array(stream_id,'-')::numeric[] END) DESC NULLS FIRST);
CREATE INDEX raw_securities_book_exceptions ON raw_stream_messages(account_id,received_at)
    WHERE parse_error IS NOT NULL OR stream_role IN ('dlq','cmd.query')
       OR (stream_role='reply' AND action LIKE '%.query');

-- Include dashboard/position snapshot writes in the same scoped monotonic
-- fence as positions. A different snapshot type may become an open row.
CREATE TRIGGER securities_snapshot_revision_watch AFTER INSERT OR UPDATE OR DELETE
ON position_snapshots FOR EACH ROW EXECUTE FUNCTION observe_account_baseline_revision();
CREATE TRIGGER securities_snapshot_revision_truncate AFTER TRUNCATE
ON position_snapshots FOR EACH STATEMENT EXECUTE FUNCTION observe_account_baseline_revision();

-- Preserve the full revision for every existing consumer. This extra counter
-- is only an index invalidation hint: the sender also compares order economics,
-- query/DLQ evidence and fees. New source kinds always invalidate.
ALTER TABLE account_baseline_revisions ADD COLUMN exposure_changes bigint NOT NULL DEFAULT 0;
CREATE FUNCTION count_securities_exposure_changes() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP='INSERT' THEN
        NEW.exposure_changes := 1;
    ELSIF NEW.source_table IN ('order_events','raw_stream_messages','ledger_stream_read_batches','ledger_stream_read_entries')
          OR (NEW.source_table='orders' AND NEW.source_operation='UPDATE') THEN
        NEW.exposure_changes := OLD.exposure_changes;
    ELSE
        NEW.exposure_changes := OLD.exposure_changes + 1;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER securities_exposure_changes BEFORE INSERT OR UPDATE ON account_baseline_revisions
FOR EACH ROW EXECUTE FUNCTION count_securities_exposure_changes();

-- The existing order observer always advances the full revision. Report
-- material updates separately so that only an acknowledgement of an already
-- reserved, still-open order can reuse the previous exposure.
CREATE FUNCTION observe_securities_order_exposure() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD IS NOT DISTINCT FROM NEW THEN RETURN NULL; END IF;
    IF NOT OLD.is_terminal AND NOT NEW.is_terminal
       AND NEW.status IN ('accepted','working') AND OLD.status IN ('created','accepted','working')
       AND ROW(OLD.account_id,OLD.trade_date,OLD.gateway_order_id,OLD.client_order_id,OLD.origin_message_id,
               OLD.idempotency_key,OLD.symbol,OLD.exchange,OLD.trade_side,OLD.business_type,OLD.offset_type,
               OLD.limit_price,OLD.order_qty,OLD.cum_filled_qty,OLD.leaves_qty,OLD.cancelled_qty,OLD.invalid_qty,OLD.fee)
           IS NOT DISTINCT FROM
           ROW(NEW.account_id,NEW.trade_date,NEW.gateway_order_id,NEW.client_order_id,NEW.origin_message_id,
               NEW.idempotency_key,NEW.symbol,NEW.exchange,NEW.trade_side,NEW.business_type,NEW.offset_type,
               NEW.limit_price,NEW.order_qty,NEW.cum_filled_qty,NEW.leaves_qty,NEW.cancelled_qty,NEW.invalid_qty,NEW.fee)
       AND EXISTS (SELECT FROM securities_reservations WHERE account_id=NEW.account_id AND trade_date=NEW.trade_date
                   AND gateway_order_id=NEW.gateway_order_id AND prior_book LIKE 'account.v1:%')
    THEN RETURN NULL; END IF;
    PERFORM advance_account_baseline_revision(OLD.account_id,'securities_order_exposure','UPDATE');
    IF OLD.account_id<>NEW.account_id THEN
        PERFORM advance_account_baseline_revision(NEW.account_id,'securities_order_exposure','UPDATE');
    END IF;
    RETURN NULL;
END;
$$;
CREATE TRIGGER securities_order_exposure AFTER UPDATE ON orders
FOR EACH ROW EXECUTE FUNCTION observe_securities_order_exposure();
