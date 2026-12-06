-- Local output changes invalidate baselines by registered physical ownership.
-- This neither enables receipt workers nor proves remote stream continuity.
CREATE FUNCTION account_baseline_output_accounts(k TEXT) RETURNS SETOF TEXT
LANGUAGE sql STABLE AS $$
    WITH owners AS (
        SELECT account_id FROM ledger_stream_receivers WHERE stream_key=k
        UNION
        SELECT account_id FROM account_gateway_routes
        WHERE k IN (stream_prefix||':reply',stream_prefix||':event',stream_prefix||':dlq')
    )
    SELECT account_id FROM owners WHERE account_id<>''
    UNION ALL SELECT '' WHERE NOT EXISTS(SELECT 1 FROM owners WHERE account_id<>'');
$$;

CREATE FUNCTION observe_account_baseline_physical_output() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    streams TEXT[] := ARRAY[]::TEXT[];
    a TEXT;
BEGIN
    IF TG_OP='UPDATE' AND to_jsonb(OLD)=to_jsonb(NEW) THEN RETURN NULL; END IF;
    -- The physical suffix, not the mutable stream_role/account index.
    IF TG_OP<>'INSERT' AND OLD.stream_key ~ ':(reply|event|dlq)$' THEN
        streams := array_append(streams,OLD.stream_key);
    END IF;
    IF TG_OP<>'DELETE' AND NEW.stream_key ~ ':(reply|event|dlq)$' THEN
        streams := array_append(streams,NEW.stream_key);
    END IF;
    FOR a IN SELECT DISTINCT o.account_id FROM unnest(streams) AS s(k)
        CROSS JOIN LATERAL account_baseline_output_accounts(s.k) AS o(account_id)
        ORDER BY o.account_id LOOP
        PERFORM advance_account_baseline_revision(a,TG_TABLE_NAME,TG_OP);
    END LOOP;
    RETURN NULL;
END;
$$;
CREATE TRIGGER account_baseline_physical_output_watch AFTER INSERT OR UPDATE OR DELETE
ON raw_stream_messages FOR EACH ROW EXECUTE FUNCTION observe_account_baseline_physical_output();

CREATE FUNCTION observe_account_baseline_output_receipt() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE a TEXT;
BEGIN
    IF NEW.stream_key !~ ':(reply|event|dlq)$' THEN RETURN NULL; END IF;
    -- Successful empty reads/bootstrap contain no new output. Failed empty
    -- reads still invalidate: silence is not evidence of an empty account.
    IF TG_TABLE_NAME='ledger_stream_read_batches' THEN
        IF NEW.entry_count=0 AND NEW.outcome='applied' THEN RETURN NULL; END IF;
    END IF;
    FOR a IN SELECT account_id FROM account_baseline_output_accounts(NEW.stream_key) AS o(account_id)
        ORDER BY account_id LOOP
        PERFORM advance_account_baseline_revision(a,TG_TABLE_NAME,TG_OP);
    END LOOP;
    RETURN NULL;
END;
$$;
CREATE TRIGGER account_baseline_output_receipt_watch AFTER INSERT
ON ledger_stream_read_batches FOR EACH ROW EXECUTE FUNCTION observe_account_baseline_output_receipt();
CREATE TRIGGER account_baseline_output_receipt_watch AFTER INSERT
ON ledger_stream_read_entries FOR EACH ROW EXECUTE FUNCTION observe_account_baseline_output_receipt();

-- Old publications did not observe these sources. Keep their immutable pages.
SELECT advance_account_baseline_revision('','baseline_output_revisions','INSTALL');
