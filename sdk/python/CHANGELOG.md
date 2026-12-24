# Changelog

## 0.1.53

- Add scoped sequences to `submit_orders` via ordinary account-managed orders,
  validating identities before sending and delivering each receipt before
  continuing. No aggregate command, automatic retry or new server endpoint.

## 0.1.52

- Support account-managed single orders and scoped cancellation on the existing
  methods. Require explicit identities and per-account capabilities, validate
  the original stream and receipt, and retain serial conditional semantics.

## 0.1.51

- Support single-account simulation capture and valuation history in `list_job_runs`
  with `expected_environment="test"`. Scoped reads still default to production.
  No change to job writes, order entry, or account baseline requirements.

## 0.1.50

- Add read-only `get_cancel_intent` for a conditional child's original
  cancellation publication. Checks scope, day, submission and attempt.

## 0.1.49

- Bind conditional submission and original-key lookup to the caller's
  `expected_environment` and Huaxin account route. Omission stays TEST-only.
  No change to ordinary orders or server account permissions.

## 0.1.48

- Optional `submit_order(condition=...)` for serial, single-account Huaxin
  simulation orders. Verify both advertised capabilities before submitting.
  An explicit basket, gateway order ID, date and idempotency key are required.
- `get_order_intent(idempotency_key=...)` retrieves the accepted command and
  reservation by original key. Check receipt.raw for publication and resource
  state. Never switch to an unconditional submission after an error.

## 0.1.47

- Add optional keyword-only `request_id` and `trade_date` to the five
  securities refresh methods. Verify explicit request IDs against receipts.
- Add `wait_for_refresh` and explicit `refresh_account_baseline`. Save each
  receipt before polling; never retry a write or continue after ambiguity.
  Both baseline readers support `expected_query_ids` to reject other groups.
  Ordinary positions reads and GET-only baseline reads do not start a group.

## 0.1.46

- Read all pages in `get_positions` and `get_positions_raw`, with no age limit.
  Optional `refresh=True` for current positions issues a single refresh and
  waits for its account-scoped completion before reading. No implicit retry.
- Verify fee rule scope, filters and effective dates with the optional
  `expected_account` argument. An empty complete page is not a zero rate.
- Add GET-only `get_order_traffic` for verified securities accounts.
  Check freshness, traffic counters, current cancellation headroom and
  optionally the pinned baseline's session and ledger revision. No reservation,
  implicit refresh, trading or fallback to another account.

## 0.1.45

- Add explicit `snapshot_type="open"` to both position baseline readers for
  same-day planning. Verify opening publication, archive, cash, session (TEST),
  generation, pagination and digest. Default remains `close`. No refresh,
  automatic fallback, execution permission or order entry is implied.

## 0.1.44

- Add account-scoped service status and capability checks, optional profiled
  discovery, and readiness verification against the account's environment,
  broker and gateway. Expose the observed trading day and cancel acceptance.

- Allow order and fill list/page iterators to pass `enrich=False` on every
  page to skip optional instrument name lookups on supporting servers.

- Pass an explicit or client-default account to `get_command_status` and
  batch reconciliation. Reject mismatched commands, replies and cancellation
  attempts without falling back to an unscoped lookup. An empty ledger pending
  result remains pending, not proof of execution or account ownership.

- Add `plan_securities_performance` to verify a grouped securities day's snapshot
  cohort, performance subset, ledger fingerprints and existing versions without publishing.

- Reject missing or malformed economic NAV and job history lists and inconsistent counts.
  A failed ledger read must not be interpreted as an empty account history.

- Add `publish_securities_performance` for an explicitly enabled first publication
  pinned to the grouped preview digest. Verify the returned version, cost status
  and reconciliation identity without falling back to legacy rebuilds.

- Add `preview_securities_performance` for a grouped, read-only cost and NAV preview
  pinned to one production account, ledger fingerprint, snapshot group and close baseline.

- Add grouped securities `get_performance_scope` and optional `expected_scope_sha256`
  on daily, series, NAV and reconciliation reads. Unpinned legacy reads remain supported.

- Add optional `environment` and `asset_class` filters to `list_accounts()`
  and expose `Account.performance_enabled`. Explicit filters require the
  server's scope echo. Never retry an unverified selection without filters.
  No-argument discovery retains legacy single-environment support.

The draft current-account readers below remain capability-gated and unavailable
on the server, including when installing the newer local SDK source.

- Add draft capability-gated current-account strict readers for latest-once and
  explicit fixed-ID reads. Preserve manifest, every response's original bytes,
  all declared resources and final validity; validate scope, string versions,
  query proof structure, continuous pages and canonical digests.
- Match securities fill-query proofs to the existing `fill.list.query` action,
  not the distinct futures `trade.list.query` action. Reject mismatched proofs;
  this correction does not publish a new SDK version or capability.
- Bound rows/pages and cumulative response bytes; partial, invalidated, expired,
  malformed and unavailable reads fail with retained evidence, never refresh,
  switch IDs or recommend automatic retries. This is source-only preparation:
  no wheel, HTTP capability, refresh or execution/reservation contract is live.
- Clarify that `reconcile_current_state()` performs independent GET reads, not
  a verified current-account snapshot. Its result exposes read-only
  `consistency_level`, `current_baseline_verified`, and
  `missing_security_means_zero` properties without changing request behavior.
- Current-account baseline publication is still planned, not an advertised
  capability. Historical close baselines and SDK 0.1.43 remain unchanged.

## 0.1.44 - 2026-12-09 (Local Source, Not Published)

- Add GET-only `get_futures_terminal()` and `get_futures_account()` for actual
  session/readiness, local order/fill projections and original diagnostics.
  Preserve nullable fields and errors; reject missing/ambiguous account identity.
- Complete the local TEST SDK usage path around existing preview, submit,
  cancel, original-key lookup and command-history methods. Keep exact decimal
  prices and the `/futures-test` URL prefix; never retry a write automatically.
- Add repository `demo/futures_orders.py` with default preview, explicit single
  submission, submit/cancel-remainder, known-order cancellation and read-only
  inspection. Broker cancellation is checked through actual order events.
- No public archive, server deployment, broker command or production permission
  change is included in this source update. Public download remains 0.1.43.

## 0.1.43 - 2026-10-13

- Add GET-only historical close `get_position_baseline_page()` and
  `get_position_baseline()` with typed baseline, row, page and snapshot models.
- Preserve generation identity, full-account proof, scope, source times and
  every HTTP audit page; require complete evidence before treating missing
  securities as zero, including verified empty accounts.
- Verify full count, digest, strict security ordering, continuous offsets and
  unchanged evidence across pages. Rebuilt generations fail explicitly.
- Never refresh the counter, fall back to current positions, or interpret a
  historical sellable quantity as current execution authorization.

## 0.1.42 - 2026-10-11

- Add public GET-only `get_fee_rules()` and `FeeRule`/`FeeRulePage` models.
- Preserve account/date filters, count, query, request ID, response time and raw
  verification evidence; missing numeric fields remain `None`, not zero.
- Reject truncated or legacy completeness-unknown lists by default and reject
  count mismatches. This release does not infer rates or activate fee rules.

## 0.1.41 - 2026-09-30

- Add Relay-proxied Meridian CTP index-futures status, snapshot, minute-bar,
  and snapshot SSE helpers.
- Preserve Meridian's `IF/IH/IC/IM.CFFEX` contracts and response schemas;
  this release adds market-data access only and does not enable futures orders.

## 0.1.40 - 2026-09-18

- Expose the OC managed-credential heartbeat fields on `AccountReadiness`:
  `credential_status`, `credential_version`, `credential_key_id`,
  `credential_source`, and `managed_account_id`.
- Relay fails closed with `OC_CREDENTIAL_NOT_READY` when OC reports a missing,
  invalid, or undecryptable credential, and with
  `OC_CREDENTIAL_IDENTITY_MISMATCH` when the managed account does not match.

### Compatibility

- Older OC heartbeats without managed-credential fields remain compatible
  during the coordinated rollout.

## 0.1.39 - 2026-09-17

- Make fresh OC heartbeat state the sole dynamic source of counter order-entry
  readiness. `accepting_trade_commands=false` fails closed through the existing
  `verify_ready(force=True)` API.
- Remove the TEST-only rejection-cooldown fields introduced in `0.1.38`; Relay
  no longer derives counter availability from rejected order history.

### Safety

- Recovery now requires authoritative OC heartbeat evidence. Relay does not
  use timers or probe orders to infer that a counter has recovered.

## 0.1.38 - 2026-09-17

- Expose TEST counter rejection-circuit evidence through typed readiness fields:
  `order_entry_cooldown`, `last_issue_code`, `last_issue_message`, and
  `last_issue_at`.
- `verify_ready(force=True)` now fails closed during Relay's five-minute
  `TEST_COUNTER_STATE_REJECTED_COOLDOWN` after the Huaxin 7x24 counter reports
  the global state rejection `BROKER_REJECTED / 当前状态禁止此项操作`.

### Safety

- The rejection circuit is limited to the configured TEST 7x24 counter and the
  exact global-state rejection. It does not alter production readiness or
  classify ordinary order-specific business rejections as account outages.

## 0.1.37 - 2026-09-16

- Add typed, cursor-paginated cancel-attempt ledger access through
  `list_cancel_attempts_page()`, `iter_cancel_attempt_pages()`, and
  `iter_cancel_attempts()`.
- Preserve rejection codes, retry guidance, reconciliation flags, command
  identities, and authoritative occurrence time for offline reconstruction.
- Relay now withholds a `filled` projection until its quantities are closed;
  consumers no longer observe `filled` with nonzero leaves or incomplete
  cumulative quantity.

### Safety

- `ORDER_NOT_FOUND` remains rejection evidence and does not change the order's
  state. Cross-day TEST resolution remains fail-closed until OC exposes a
  stable counter-session identity.

## 0.1.36 - 2026-09-15

- Add typed account order-entry readiness with `get_account_readiness()` and
  fail-closed `verify_ready()` helpers.
- Expose configured test-counter windows separately from OC heartbeat health;
  production trading-session behavior is unchanged.

## 0.1.35 - 2026-09-14

- Add `Asset.reverse_repo_receivable`; enriched current assets and standard close snapshots now include reverse-repo principal once in `net_asset`, bounded by the asset snapshot capture time.

## 0.1.34 - 2026-09-14

### Fixed

- `submit_order()`, `submit_orders()`, and `cancel_order()` now require the
  successful typed receipt action to be `order.submit`,
  `order.batch.submit`, and `order.cancel`, respectively.
- Missing or mismatched write receipt actions raise
  `RelayCommandOutcomeUnknownError` with
  `WRITE_RECEIPT_ACTION_MISMATCH`; callers must reconcile the ledger and must
  not automatically repeat the command.
- Idempotent write replays retain the original command message, stream,
  request, account, and caller order identities. Replayed cancels no longer
  publish a second Redis command, including after the order becomes terminal.

### Compatibility

- Request paths, request payloads, Redis Streams, OC wire schema, and order
  state transitions are unchanged.

## 0.1.33 - 2026-09-02

### Added

- Added public `iter_order_pages()`, `iter_fill_pages()`, and
  `iter_position_pages()` helpers so consumers can retain every page's
  `request_id`, `time`, normalized `query`, `count`, and `next_cursor` while
  reading a complete ledger.
- Added the typed page collections `order_pages`, `fill_pages`, and
  `position_pages` to `StreamReconciliation`, preserving the complete audit
  evidence used to rebuild current state after an SSE gap.

### Compatibility

- Existing `iter_orders()`, `iter_fills()`, and `iter_positions()` remain
  business-object iterators and retain their existing signatures.
- Page and item iterators share the same count, query-drift, repeated-cursor,
  empty-cursor, and page-limit validation path.
- No Relay HTTP API, Redis Stream, or OC wire schema changed in this release.

## 0.1.32 - 2026-09-02

### Added

- Added machine-readable `/v1/schema` capabilities and typed `SchemaCatalog`
  compatibility checks for `relay.trading.v1alpha1`.
- Added the public `opener=` injection point for deterministic HTTP fault
  testing without private SDK method overrides.
- Added `BatchCommandReceipt`, per-child Relay acceptance/replay identities,
  and asynchronous `get_batch_order_outcomes()` / `wait_batch_order_outcomes()`
  resolution from command replies and the complete order ledger.
- Added `RetryDecision` and `retry_decision()` with operation-specific,
  fail-closed guidance for reads, queries, writes, cancels, and streams.
- Added `origin_message_id` order filtering so all children of one batch can be
  recovered without guessing from timestamps or symbols.

### Changed

- Replaced the query-only `/v1/query-status/{message_id}` name and
  `get_query_status()` helper with the generic
  `/v1/command-status/{message_id}` and `get_command_status()` contract. The
  old route is intentionally removed because it had no external consumers.
- `Order` now exposes command IDs, rejection code, and adapter context needed
  for batch result auditing while still retaining the complete raw payload.
- Relay now preserves the first submit command identity on every order and
  backfills historical identities from the raw command archive, so batch
  children remain queryable after later order queries and events.
- Documented and tested the JSON-number price round trip used by Chronos:
  `Decimal(str(value))`, half-up integer micro-units, and Meridian's
  authoritative minimum price tick.

### Retry Safety

- Read and query transport failures may use bounded retry.
- Write or cancel transport failures, cancel rejection/timeouts, and
  `COMMAND_OUTCOME_UNKNOWN` require reconciliation and are not automatically
  retried.
- Idempotency conflicts and business rejections are never automatically
  retried.

## 0.1.31 - 2026-09-02

### Added

- Added process-scoped monotonic SSE cursors, a 2,048-event replay window, and
  `Last-Event-ID` resume support.
- Added explicit `relay.gap` events for API restarts, expired or invalid
  cursors, slow consumers, and PostgreSQL event-bridge reconnections.
- Added `RelayEvent.event_id`, `stream`, and `last_stream_id` fields.
- Added `stream_events_resilient()` with bounded exponential reconnects,
  configurable idle timeout, duplicate suppression, out-of-order detection,
  and mandatory full current-ledger reconciliation.
- Added `reconcile_current_state()` and typed `StreamReconciliation` snapshots
  covering asset, positions, orders, and fills.

### Changed

- Built-in order and fill callbacks now query every cursor page instead of a
  single 100-row page.
- A reconnect never silently resumes callbacks: callers must provide a
  reconciliation callback, while built-in watchers perform the reconciliation
  internally.

### Compatibility

- `stream_events()` remains a single-connection iterator and now accepts
  optional `last_event_id` and `idle_timeout` arguments.
- No Redis Stream or OC wire schema changed. Replay is intentionally scoped to
  one API process; a process restart produces an explicit gap instead of a
  false replay guarantee.

## 0.1.30 - 2026-09-02

### Added

- Added typed `OrderPage`, `FillPage`, and `PositionPage` responses that retain
  server `count`, `next_cursor`, normalized `query`, envelope `request_id`, and
  Asia/Shanghai response `time`.
- Added `list_orders_page()`, `list_fills_page()`, `get_positions_page()`, and
  bounded `iter_orders()`, `iter_fills()`, and `iter_positions()` helpers.
- Added explicit pagination failures for repeated cursors, server count
  mismatches, normalized-query drift, and `max_pages` exhaustion.
- Added boundary tests for 0, 1, 500, 501, and more than 1,000 records plus a
  production read-only multi-page smoke test.

### Compatibility

- Existing `list_orders()`, `list_fills()`, and `get_positions()` keep their
  single-page list return type and existing default page sizes.
- No HTTP API or Redis Stream wire schema changed in this release.
- The SSE reconnect and gap-recovery contract remains pending; consumers must
  still treat the current event stream as a wake-up signal rather than a
  replayable ledger.

### Upgrade

No code change is required for existing callers. Callers that need proven full
ledger coverage should migrate from a legacy list method to its `iter_*()`
counterpart and leave `max_items=None`.
