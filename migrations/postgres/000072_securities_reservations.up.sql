-- Append-only acceptance evidence. Publication and order outcomes remain in
-- the existing command journal and ledger; there is no new dispatch queue.
CREATE TABLE securities_reservations (
    command_id bigint PRIMARY KEY,
    account_id text NOT NULL,
    trade_date date NOT NULL,
    gateway_order_id text NOT NULL,
    condition jsonb NOT NULL,
    revision_after bigint NOT NULL,
    counter_session_id text NOT NULL,
    connection_generation bigint NOT NULL CHECK (connection_generation > 0),
    prior_book text NOT NULL,
    resource text NOT NULL CHECK (resource IN ('cash','sellable_qty')),
    amount numeric NOT NULL CHECK (amount > 0),
    estimated_fee numeric NOT NULL CHECK (estimated_fee >= 0),
    FOREIGN KEY(command_id,account_id) REFERENCES securities_command_intents(command_id,account_id),
    UNIQUE (account_id,trade_date,gateway_order_id)
);
CREATE UNIQUE INDEX securities_reservation_one_child ON securities_reservations(account_id,(condition->>'parent_command_id'))
    WHERE condition->>'parent_command_id' IS NOT NULL;
CREATE TRIGGER securities_reservation_immutable BEFORE UPDATE OR DELETE ON securities_reservations
    FOR EACH ROW EXECUTE FUNCTION reject_account_baseline_mutation();
CREATE TRIGGER securities_reservation_no_truncate BEFORE TRUNCATE ON securities_reservations
    FOR EACH STATEMENT EXECUTE FUNCTION reject_account_baseline_mutation();
