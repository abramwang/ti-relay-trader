-- Read-only diagnostic, not baseline certification or an order input.
-- Bind $1 TEST account, $2 earlier and $3 later position command message IDs.
-- No result means insufficient evidence, never "equal" or "empty account".
WITH pages AS (
    SELECT DISTINCT origin_message_id AS src, body, body_text,
           parse_error IS NULL AND account_id = $1::text AND body_text IS NOT NULL AS intact,
           body->>'trade_date' AS day, body#>'{payload,items}' AS items
    FROM raw_stream_messages
    WHERE current_setting('transaction_read_only') = 'on'
      AND stream_key = 'relay:test:v1:huaxin:' || $1::text || ':reply'
      AND origin_message_id IN ($2::text, $3::text)
), numbered AS (
    SELECT *, row_number() OVER (PARTITION BY src ORDER BY body#>'{chunk,index}') - 1 AS idx,
           count(*) OVER (PARTITION BY src) AS page_count
    FROM pages
), closed AS (
    SELECT src, min(day) AS day, count(*) AS page_count
    FROM numbered
    GROUP BY src
    HAVING count(DISTINCT (day, body->>'counter_session_id', body->'connection_generation')) = 1
       AND bool_and((
           intact AND body_text::jsonb = body
           AND body @> jsonb_build_object('protocol','relay.stream.v1','message_type','reply',
               'action','account.positions.query','origin_message_id',src,
               'routing',jsonb_build_object('env','test','broker_id','huaxin',
                                            'account_id',$1::text,'gateway_id',$1::text))
           AND day ~ '^[0-9]{8}$' AND body->>'counter_session_id' <> ''
           AND body->>'message_id' <> ''
           AND jsonb_typeof(body->'connection_generation') = 'number'
           AND body->>'connection_generation' ~ '^[1-9][0-9]*$'
           AND jsonb_typeof(items) = 'array'
           AND body#>'{chunk,index}' = to_jsonb(idx)
           AND body#>'{chunk,is_last}' = to_jsonb(idx = page_count-1)
           AND body->>'status' = CASE WHEN idx = page_count-1 THEN 'completed' ELSE 'partial' END
       ) IS TRUE)
), holdings AS (
    SELECT src, item->>'exchange' AS market, item->>'symbol' AS symbol,
           item->>'shareholder_id' AS holder, item
    FROM pages JOIN closed USING (src)
    CROSS JOIN LATERAL jsonb_array_elements(items) AS item
), valid AS (
    SELECT c.*, count(h.item) AS row_count
    FROM closed c LEFT JOIN holdings h USING (src)
    GROUP BY c.src, c.day, c.page_count
    HAVING count(h.item) = count(DISTINCT (market, symbol, holder)) FILTER (WHERE h.src IS NOT NULL)
       AND bool_and(h.src IS NULL OR (item->>'account_id' = $1::text AND market <> ''
           AND symbol <> '' AND holder <> '' AND item->>'quantity' ~ '^[0-9]+$') IS TRUE)
), changes AS (
    SELECT market, symbol, a.item->'quantity' AS earlier_qty, b.item->'quantity' AS later_qty,
           ARRAY(SELECT k FROM jsonb_object_keys(coalesce(a.item,'{}') || coalesce(b.item,'{}')) k
                 WHERE a.item->k IS DISTINCT FROM b.item->k ORDER BY k) AS changed_fields
    FROM (SELECT * FROM holdings WHERE src = $2) a
    FULL JOIN (SELECT * FROM holdings WHERE src = $3) b USING (market, symbol, holder)
    WHERE a.item IS DISTINCT FROM b.item
)
SELECT a.day AS earlier_day, b.day AS later_day, a.page_count AS earlier_pages, b.page_count AS later_pages,
       a.row_count AS earlier_rows, b.row_count AS later_rows,
       (SELECT count(*) FROM changes) AS changed_rows,
       (SELECT count(*) FROM changes WHERE earlier_qty IS DISTINCT FROM later_qty) AS quantity_changes,
       coalesce((SELECT jsonb_agg(to_jsonb(d) ORDER BY market, symbol) FROM changes d), '[]') AS differences
FROM valid a, valid b
WHERE a.src = $2 AND b.src = $3 AND a.src <> b.src;
