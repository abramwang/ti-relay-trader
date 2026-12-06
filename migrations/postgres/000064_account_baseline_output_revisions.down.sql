-- Removal loses coverage, never restores an old baseline's validity.
SELECT advance_account_baseline_revision('','baseline_output_revisions','REMOVE');
DROP TRIGGER account_baseline_output_receipt_watch ON ledger_stream_read_entries;
DROP TRIGGER account_baseline_output_receipt_watch ON ledger_stream_read_batches;
DROP TRIGGER account_baseline_physical_output_watch ON raw_stream_messages;
DROP FUNCTION observe_account_baseline_output_receipt();
DROP FUNCTION observe_account_baseline_physical_output();
DROP FUNCTION account_baseline_output_accounts(TEXT);
