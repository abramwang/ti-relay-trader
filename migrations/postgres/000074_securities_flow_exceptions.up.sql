-- A corrupt command may be indexed to a different account and therefore
-- invisible to the owner's revision. Keep the exception probe independent
-- of the number of correctly attributed historical commands.
CREATE INDEX raw_test_trade_exceptions ON raw_stream_messages(stream_key)
WHERE stream_key LIKE 'relay:test:v1:huaxin:%:cmd.trade'
AND (stream_key IS DISTINCT FROM 'relay:test:v1:huaxin:'||account_id||':cmd.trade'
     OR parse_error IS NOT NULL OR direction IS DISTINCT FROM 'in'
     OR stream_role IS DISTINCT FROM 'cmd.trade' OR action IS NULL);

CREATE INDEX orders_gateway_days ON orders(account_id,gateway_order_id,trade_date);
CREATE INDEX securities_cancel_intents ON securities_command_intents(account_id,
    (body_text::jsonb#>>'{payload,gateway_order_id}')) WHERE action='order.cancel';
