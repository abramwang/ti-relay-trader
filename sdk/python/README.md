# relay-sdk

Python SDK for the Relay Trader 9092 API.

## Install

Editable install from this repository:

```bash
python -m pip install -e sdk/python
```

Internal package install:

```bash
python -m pip install "http://relay-trader.quantstage.com/sdk/relay-sdk-0.1.53.tar.gz"
```

## Account-managed securities orders (since 0.1.52)

Require `orders.account_submit.v1`, `orders.intent_lookup.v1` and
`orders.cancel_intent_lookup.v1` at both portal and account. Currently enabled
only on the ordinary Huaxin simulation binding. Prepare one verified account
baseline using `refresh_account_baseline` or `get_current_account_baseline`.
Persist the scope, order and independent keys **before** each write.

```python
scope = dict(account_id=binding.account_id, expected_environment=binding.environment)
receipt = client.submit_order(**scope, **intent)  # no condition or basket required
original = client.get_order_intent(**scope, idempotency_key=intent["idempotency_key"])
# Only for a verified cancellable order:
cancel = client.cancel_order(intent["gateway_order_id"], **scope,
                             cancel_id=attempt_id, idempotency_key=cancel_key)
```

Use explicit `gateway_order_id`, `idempotency_key` and ISO `trade_date` in
`intent`. The environment assertion without `condition` opts into account
reservation. A successful receipt has `raw["account_managed"] is True`.
Do not echo its server-selected condition back on the next order. No
automatic retry or downgrade: on uncertainty resolve the original keys.

From 0.1.53, for independent orders already persisted by the caller:

```python
receipts = client.submit_orders(intents, **scope, on_receipt=save_child)
```

`save_child(index, receipt)` runs synchronously with a zero-based index before
the next POST. This path checks capabilities once and sends standard single
orders. It never uses a batch key or waits for fills. A callback error, replay,
unknown publication, rejection or HTTP error stops the sequence; an earlier
prefix may have been published. Never retry the sequence; inspect the original
child keys. A tuple of receipts is not a fill report. Without either scoped
argument the existing batch command and its return type are unchanged.
Starting another four-query group changes the evidence: reconcile as an
account, not per order. The service can refuse new risk after a session
change, stale bootstrap, unverified inputs or restart. Track existing
orders and their fills independently. A published cancel is not a fill
or release. This is not a batch or an atomic basket.

## Conditional securities orders

Bind both operations to the same **configured** account and environment:

```python
scope = dict(account_id=binding.account_id, expected_environment=binding.environment)
receipt = client.submit_order(**scope, **intent, condition=condition)
original = client.get_order_intent(**scope, idempotency_key=intent["idempotency_key"])
```

Here `intent` excludes the scope keys. Persist the scope with the original
intent before sending. Use that scope for recovery even after switching
accounts. Only `test` and `production` are valid. Omitting the environment
keeps the TEST-only behavior. It is an assertion, not an authorization or
route selector. Never infer the environment from a receipt.

With `orders.cancel_intent_lookup.v1` (SDK 0.1.50), recover a cancellation
of a conditional order after restart using its previously saved attempt:

```python
publication = client.get_cancel_intent(
    **scope, idempotency_key=attempt_key, cancel_id=attempt_id,
    gateway_order_id=intent["gateway_order_id"], trade_date=intent["trade_date"],
    submit_command_id=original.raw["command_id"],
)
```

This is a GET only. The nested order identifies the target, not its state.
The publication proves neither broker acceptance nor cancellation. On error
(including 404), reconcile without retrying the write. Read the reservation
and broker order/fills before continuing; never use the cancel command ID as
the predecessor for a later slice.

Use the existing `submit_order` only after verifying both the portal and account
capabilities `orders.conditional_submit.v1` and `orders.intent_lookup.v1`.
Persist the intent, including explicit `gateway_order_id`, `basket_id`,
`idempotency_key` and ISO `trade_date` before sending. The optional `condition`
mapping contains `baseline_id`, decimal string `ledger_revision`, integer
`policy_revision`, `fee_rule_id` and integer `fee_rule_version`. For the next
serial child, supply the prior receipt's `raw["command_id"]` as the string
`parent_command_id` and recheck positions, cash and revisions.

Read `get_order_intent(**scope, idempotency_key=key)` for the original command and
current hold. Neither acceptance nor publication proves execution. Stop on
an unknown result, a missing record, a changed session or a mismatched book.
Never retry as an ordinary order. This release enables serial use for the
ordinary Huaxin simulation account only, not atomic batches.

## Account-scoped reads (0.1.44)

Use the same client for all securities accounts. Do not change the base URL
or infer a route from the account name. The following methods require a
compatible portal and are not in the 0.1.43 download.

```python
from relay_sdk import RelayClient

def inspect_account(url, account_id, environment):
    client = RelayClient(url, account_id=account_id)
    status = client.get_account_status(
        expected_environment=environment,
        required_capabilities=["ledger.cursor_pagination.v1", "accounts.order_entry_readiness.v1"],
    )
    if status.status != "ok" or not status.account.enabled:
        raise RuntimeError("account service unavailable")
    return client.get_account_readiness(force=True, expected_account=status.account)
```

Use `list_accounts(environment="test", asset_class="securities", require_profiled=True)`
to require a verified simulation directory. An OC connection is not an order
authorization. Missing dates and unobserved orders are not trading evidence.

## Current holdings (0.1.46)

`client.get_positions_raw()` reads all pages of the persisted account ledger.
No broker connection, age check, joint test window or four-query baseline is
required. For older clients use `list(client.iter_positions(enrich=False))`.
Use `client.get_positions_raw(refresh=True)` only when a new broker observation is
needed. It sends **one** positions refresh, polls its scoped command status for
up to 60 seconds (plus in-flight HTTP time), then reads the ledger. Unverified
completion raises instead of silently reading old rows. Never auto-resubmit.
Both forms work with the same account IDs and paths for live and simulation.
Date filters select historical snapshots and cannot be combined with refresh.
Ledger pagination is not a frozen snapshot or a trading permission.

## Explicit broker refresh (0.1.47)

Use `refresh_positions(request_id=key, trade_date=day)` for a single receipt.
Save the receipt, then call `client.wait_for_refresh(receipt)` before reading
the ledger. The same options apply to asset, orders, fills and fees. Use
unique request IDs (1..128 ASCII characters, no reserved `hx-` prefix).

For a new execution review, persist a fresh run key and serialize operations
per account. Only call the following on a verified, refresh-enabled account:

```python
def collect(client, day, environment, run_key, save_receipt):
    return client.refresh_account_baseline(
        expected_environment=environment, trade_date=day,
        request_prefix=run_key, on_receipt=save_receipt,
    )
```

This explicitly requests orders, fills, asset and positions, in sequence.
The prefix is 1..118 characters, starts with an ASCII alphanumeric, allows
`_.:-` thereafter, and must not be `hx` or start with `hx-`. The callback
`save_receipt(resource, receipt)` must persist the command or raise. Only
status reads repeat. On failure reconcile the original keys; do not retry
the group. A verified snapshot is not trading permission. To reread it,
pass `baseline_id=snapshot.baseline_id`, `expected_environment` and
`expected_query_ids={resource: receipt.message_id, ...}` (all four) to
`client.get_account_baseline`. No new refresh occurs.

## Fee Rules

```python
from relay_sdk import RelayClient

client = RelayClient(account_id="example-account")
page = client.get_fee_rules(effective_on="2026-10-12")
print(page.count, page.is_complete, page.request_id, page.time)
for rule in page.rules:
    print(rule.rule_id, rule.version, rule.raw_payload)
```

This method is GET-only. Missing parameters remain `None`; an empty complete
list means no published rule, not zero fees. Truncated or completeness-unknown
responses raise `RelayPaginationError` by default. `page.raw` preserves the full
HTTP envelope. Rates are not inferred, selected, or calculated by the SDK.

## Complete Opening or Closing Position Baseline

For a same-day plan, verify the account capability and explicitly request the
target trading day's opening holdings. No previous close holdings are required.

```python
client.get_account_status(expected_environment="test",
                          required_capabilities=["positions.open_baseline.v1"])
opening = client.get_position_baseline(trade_date="2026-12-22", snapshot_type="open",
                                       expected_environment="test")
```

Omit `snapshot_type` for the existing close contract:

```python
snapshot = client.get_position_baseline(
    trade_date="20261009", expected_environment="production", page_size=500,
)
print(snapshot.baseline.baseline_id, snapshot.baseline.total_rows)
for row in snapshot.positions:
    print(row.security_id, row.quantity, row.sellable_qty)
for page in snapshot.pages:
    print(page.request_id, page.time, page.offset, page.raw)
```

Both calls are GET-only, without OC refresh or fallback to another day,
snapshot type or current positions. Complete full-account proof is
required, including empty accounts; missing history is not an empty account.
The SDK verifies generation, scope, continuous offsets, unique sorted rows,
total count and the full SHA256 digest. Partial/unknown or rebuilt baselines
raise `RelayPaginationError` instead of returning a partial portfolio.

`get_position_baseline_page(..., require_complete=False)` is for quality
inspection only. A complete historical baseline is not trading authorization;
historical `sellable_qty` is not a next-day availability promise. Provenance is
retained in `baseline.raw`. Limits are 500 rows/page and 100000 rows/baseline,
with explicit failure rather than truncation.

## Quick Start

```python
from relay_sdk import RelayClient

client = RelayClient(
    base_url="http://relay-trader.quantstage.com",
    account_id="example-account",
)

client.require_capabilities(
    "ledger.cursor_pagination.v1",
    "events.cursor_resume.v1",
    "orders.batch_child_outcomes.v1",
    "orders.explicit_command_ids.v1",
    "accounts.order_entry_readiness.v1",
    "cancel_attempts.cursor_pagination.v1",
)

readiness = client.verify_ready()

asset = client.get_asset()
status = client.status()
orders = client.list_orders(limit=20)
bars = client.get_meridian_bars(
    security_id="600000.SH",
    trade_date="20260612",
    frequency="1m",
    start_time="09:30:00",
    end_time="15:00:00",
)
futures = client.get_meridian_futures_snapshots(product_ids=["IF", "IH", "IC", "IM"])
futures_bars = client.get_meridian_futures_bars(
    security_id="IF2610.CFFEX",
    trade_date="20260930",
    data_scope="realtime",
)
contributions = client.get_performance_contributions(trade_date="20260724")
quality = client.get_trade_quality(date_from="20260722", date_to="20260724")
review = client.get_daily_review_report(trade_date="20260731")

receipt = client.submit_order(
    symbol="600000",
    exchange="SH",
    side="B",
    price=9.67,
    qty=100,
    client_order_id="strategy-a-0001",
    strategy_type="stock_cross_section",
    strategy_id="alpha-basket-v1",
    basket_id="basket-20260724-001",
)

print(receipt.gateway_order_id, receipt.status)
```

## Complete Ledger Pagination

The legacy `list_orders()`, `list_fills()`, and `get_positions()` methods keep
their single-page list behavior. Use the typed page methods when cursor and
request audit data are needed:

```python
page = client.list_orders_page(trade_date="20260902", limit=500)
print(page.count, page.next_cursor, page.request_id, page.time)

for page in client.iter_order_pages(
    history=True,
    date_from="20260801",
    date_to="20260902",
    page_size=500,
):
    archive_page_audit(page.request_id, page.time, page.query, page.count, page.next_cursor)
    for order in page.items:
        process(order)

for order in client.iter_orders(
    history=True,
    date_from="20260801",
    date_to="20260902",
    page_size=500,
    max_pages=1000,
):
    process(order)
```

`iter_orders()`, `iter_fills()`, and `iter_positions()` stop only when Relay
returns an empty `next_cursor`. They raise `RelayPaginationError` on repeated
cursors, count mismatches, normalized-query drift, or page-limit exhaustion.
Set `max_items` only when intentionally requesting a bounded sample.

Use `iter_order_pages()`, `iter_fill_pages()`, and `iter_position_pages()` when
the consumer must retain every page's audit envelope. Both iterator families
share the same validation and empty-cursor completion rules.

The development SDK adds audited fee pages. `list_order_fees()` still reads
only the first page, even when the requested limit exceeds the server cap.
Use `list_order_fees_page(cursor=...)` to resume or collect all pages:

```python
pages = list(client.iter_order_fee_pages(trade_date="2026-12-16", page_size=500))
audit = [(p.request_id, p.count, p.next_cursor) for p in pages]
fees = [fee for p in pages for fee in p.fees]
```

An exact multiple of 500 can include a final empty page. Check account and
date on every page and row; a mismatch raises `RelayPaginationError`. Discard
incomplete traversals. Paging reads the ledger, not a frozen snapshot, and
does not trigger a broker refresh. A missing or incomplete order fee does
not establish a zero fee on any fill.

Persisted cancel outcomes use the same audited pagination contract:

```python
for attempt in client.iter_cancel_attempts(
    trade_date="20260916",
    status="rejected",
    page_size=500,
):
    print(attempt.gateway_order_id, attempt.code, attempt.occurred_at)
```

An `ORDER_NOT_FOUND` attempt never means the original order was cancelled.

## Grouped Job Reports

For a single enabled simulation account, read `pre_open_init`, `post_close_capture` or
`post_close_settlement` through the same client. The expected environment is a
response check, not a routing override. An empty history does not prove zero holdings.

```python
runs = client.list_job_runs(job_names=["post_close_settlement"], account_ids=[account_id],
                            trade_date=trade_date, expected_environment="test", limit=1)
```

On the opt-in grouped securities API, use `client.get_job_status("post_close_capture", account_ids=ids)`
and `client.list_job_runs(job_names=["post_close_capture"], account_ids=ids)`.
Pass the same explicit `account_ids` to `record_job_run(report, account_ids=ids)` to store a
[scoped report](../../docs/TRADING_API_SCHEMA.md#证券分组任务), not to run a job.
Omitting `account_ids` on existing list/write methods retains the legacy endpoint.
Never retry a failed scoped request without its selection.

Use `client.publish_securities_open(report, run_id=run_id, account_ids=ids)` to **write** opening
snapshots from an unpublished `pre_open_init` report. Use a new run ID and the original selection.
The server checks archived replies from before 09:15 Asia/Shanghai and values positive positions
using the previous trading day's unadjusted closes. It does not submit queries. Verify
`run["report"]["open_snapshot"]["result"]` for the valuation date and per-account outcomes.
A failed batch can include committed accounts. Reconcile uncertain writes by ID before proceeding.

`client.publish_broker_close(report, run_id=run_id, account_ids=ids)` is a separate **write** on
the grouped API. Supply a fresh run ID and the pre-publication capture report, including the
asset and position query terminals. It uses archived replies, not the latest account view.
Do not register this ID with `record_job_run` first. A failed run can include committed accounts:
inspect `run["report"]["snapshot_account_ids"]` and `broker_close_snapshot.result.accounts`.
This is not an official close valuation. After an ambiguous response, reconcile by ID and date.

For a separate grouped valuation write, use the exact capture selection and a new run ID:

```python
run = client.publish_securities_close(
    account_ids=ids, trade_date=day, run_id=close_id, capture_run_id=capture_id,
)
```

The server checks the archived capture and unadjusted daily closes. Inspect
`run["report"]["settlement_snapshot"]["result"]["accounts"]` for individual results.
Read a published account with `client.get_position_baseline(account_id, trade_date=day, account_ids=ids)`.
Every page must echo the original group. This is a historical baseline, not a trading permission
or performance publication. Omit the group only on the legacy single-environment API.

## Grouped Performance Reads

For an eligible production securities account, obtain the grouped API's ledger fingerprint and
[check it with relayctl](../../docs/TRADING_DAY_WORKFLOW.md#分组绩效读取) before comparing records:

```python
scope = client.get_performance_scope(account_id=account_id)
args = dict(account_id=account_id, expected_scope_sha256=scope["scope_sha256"])
navs = client.list_economic_nav(trade_date=day, **args)
series = client.get_performance_series(date_from=day, date_to=day, **args)
```

The same pin works with `get_performance_daily` and `list_nav_reconciliations`. Use an explicit day
or a complete date interval; no benchmark on grouped reads. A pinned request rejects legacy
responses, wrong accounts, dates or counts, and changed bindings, without retrying. The pin
does not prove data freshness, publication status or permission to rebuild.

### Grouped performance plan

Pin the **full** opening and closing snapshot group and pass independently verified
fingerprints for the performance subset. The mapping keys select the targets.

```python
result = client.plan_securities_performance(
    snapshot_account_ids=[account_id, capture_only_account_id],
    expected_scopes={account_id: scope["scope_sha256"]}, trade_date=day,
    open_run_id=open_id, capture_run_id=capture_id, close_run_id=close_id,
)
for row in result["plan"]["accounts"]:
    print(row["account_id"], row["status"], row.get("reason"))
```

This [read-only check](../../docs/TRADING_DAY_WORKFLOW.md#分组绩效核对) does not price
or calculate. Only `preview_candidate` identifies a first-publication candidate.
Do not republish `existing_grouped` or treat `review_required` as an empty account.

### Grouped performance preview

Use the verified `args` above. Include the original snapshot group, even accounts not
participating in performance. The target account must be eligible for performance.

```python
group = [account_id, capture_only_account_id]
snapshot = client.get_position_baseline(account_id, trade_date=day, account_ids=group)
preview = client.preview_securities_performance(
    **args, trade_date=day, account_ids=group, baseline_id=snapshot.baseline.baseline_id,
)
print(preview["status"], preview["cost_ledger"]["status"], preview["economic_nav"]["status"])
```

This grouped GET validates opening and closing publications and uses Meridian for pricing.
`blocked` returns diagnostic results, not a successful calculation. Neither status writes
costs, NAV or reconciliation records. There is no legacy or unpinned fallback.

### Grouped performance publication

Only for a separately authorized first publication on a production securities
profile with `performance_publish_enabled` (off by default). After reviewing the
preview, use the same inputs and its exact digest:

```python
if preview["status"] != "preview":
    raise ValueError("blocked preview")
receipt = client.publish_securities_performance(
    **args, trade_date=day, account_ids=group, baseline_id=snapshot.baseline.baseline_id,
    expected_preview_sha256=preview["preview_sha256"],
)
print(receipt["publication"], receipt["performance_nav_pk"], receipt["reconciliation_id"])
```

The server recalculates and compares the proposal. Costs, provisional NAV and
same-day reconciliation commit together for one account. An exact replay
returns `reused`; this endpoint does not revise prior publications. On conflict,
timeout or a mismatched receipt, read back the NAV and reconciliation before
deciding what to do. Do not retry automatically.

## Recoverable Event Stream

On the opt-in grouped securities API, specify one logical account per stream
and keep its cursor separate. Use `get_account_operations(account_id)` for
that gateway and its notification bridge; the SDK rejects legacy site-wide
snapshots. `get_account_lifecycle(account_id)` reads recorded decisions, including
disabled accounts. Neither a live stream nor an empty history grants permission.

`stream_events()` exposes each SSE `event_id` and supports a single resumed
connection through `last_event_id`. Long-running consumers should use
`stream_events_resilient()` and provide a reconciliation callback:

```python
def reconciled(snapshot):
    replace_orders(snapshot.orders)
    replace_fills(snapshot.fills)
    replace_asset(snapshot.asset)
    replace_positions(snapshot.positions)
    archive_page_audits(
        snapshot.order_pages,
        snapshot.fill_pages,
        snapshot.position_pages,
    )

for event in client.stream_events_resilient(
    on_reconcile_required=reconciled,
    max_reconnects=5,
    idle_timeout=30,
):
    handle(event)
```

Relay replays events only within the current API process and its bounded replay
window. Restarts, expired cursors, event-bridge reconnects, or subscriber
overflow produce an explicit `relay.gap`; the SDK will not continue past a gap
without completing `reconcile_current_state()` and invoking the callback.
`StreamReconciliation` includes the four independent ledger reads and all typed
position/order/fill pages used to build them, including every page's audit
envelope. Reading every page does **not** prove that the pages or resources share
a generation. Neither event ID is a durable account-ledger watermark; do not
apply the returned fills again to the returned positions.

The model reports `consistency_level="independent_reads"`,
`current_baseline_verified=False`, and `missing_security_means_zero=False`.
These are read-only properties, not caller-supplied proofs. This helper remains
GET-only: it neither refreshes OC nor authorizes a target freeze or new orders.
The planned current-account contract is documented in
[the Chronos response](../../docs/CHRONOS_CURRENT_ACCOUNT_BASELINE_RESPONSE_20261119.md);
it is not yet an advertised capability or a replacement for the accepted
historical close baseline.

### Futures TEST Demos (SDK 0.1.44)

本地安装源码：`python3 -m pip install ./sdk/python`。期货示例见 [demo 使用说明](../../demo/README.md)，
默认仅预检，显式 `--execute` 才发布 TEST 报撤。

```python
from relay_sdk import RelayClient

test = RelayClient("http://relay-trader.quantstage.com/futures-test")
account = test.get_futures_account("example-futures-account")
print(account["heartbeat"])
print(account["local_orders"], account["local_fills"])
```

`get_futures_terminal()` 返回现有终端全部账户观测；`get_futures_account()`严格选取唯一账户，
缺失/重复/路由身份不符抛错，不回退证券接口。保留原始诊断、null、查询/账本错误和市场级权限；
`local_orders/local_fills`是已收回报投影，不是全柜台完整查询。不要仅看顶层`submit_enabled`判断DCE，
应读取`execution.markets`。旧心跳和published回执均不是成交或撤成证明。

### Current Account Baseline Readers (server capability pending)

Version 0.1.44 includes two draft strict readers. **The server does not yet advertise
`accounts.current_baseline.v1`.** Missing capability stops at `GET /v1/schema`;
the SDK does not probe unpublished account paths or fall back to independent
reads. Do not use these source tests to enable freezing or trading in Chronos.

Once the service contract is released, the intended calls are:

```python
# Contract example, not an available production API today.
snapshot = client.get_current_account_baseline(
    trade_date="20261119", expected_environment="test",
)
original = client.get_account_baseline(
    baseline_id=snapshot.baseline_id, expected_environment="test",
    trade_date="20261119",  # optional on fixed-ID reads, checked when supplied
)
```

Both methods use one validator. The current selector is resolved once; fixed-ID
reads never resolve latest. Every declared resource (`positions/orders/fills`,
and `commands` when present) is read using that ID and its string versions, then
final server validity is checked. Unknown fields and null values are retained;
fills are not added to positions. A complete result is not an execution lock or
permission to trade. Source coverage still has to be established by Relay.

`AccountBaselineSnapshot` contains `manifest`, `resources`, `validity`, and
`responses`. Each response retains its path, query, original HTTP body bytes and
decoded envelope. `AccountBaselineReadError.responses` retains everything
received before failure, including the bad page/validity; its code, HTTP status,
request ID and raw error remain available. There is no retry, refresh, ID
substitution, or successful empty fallback. Even HTTP 503 retry guidance requires
an explicit same-ID decision, not automatically resolving a new latest version.

Defaults are 500 rows/page, at most 1000 pages and 100000 rows **per resource**,
and a cumulative 128 MiB HTTP-body budget for manifest/pages/validity. Limits can
be lowered, not silently exceeded; partial data never returns as success. An
oversized response retains only a bounded prefix with `body_complete=False`;
transport failures may have no body. This byte budget is not a process RAM
guarantee. Capability discovery uses the existing SDK transport separately.

The canonical digest follows the existing `relay.sorted_json.v1` Go vector,
including UTF-8, escaping, null and exact decimal strings. Resource rows require
stable, strictly increasing `record_id`; source query page indices are zero-based.
Standalone diagnostic page/validity methods and explicit asynchronous refresh
remain pending, as do the HTTP publisher, source-coverage proof and conditional
execution/reservation path. No new capability is enabled by installing source.

Refresh methods return a command receipt. Use its `message_id` to verify that
OC produced one completed final query reply:

```python
receipt = client.refresh_asset()
status = client.get_command_status(receipt.message_id)
print(status.state, status.success, status.expected_result_type)
```

`/v1/command-status/{message_id}` is the single status route for query and
trade commands. The older `/v1/query-status` name is not retained.

In the development SDK, use `client.get_command_status(message_id, account_id=account_id)`
for multi-account jobs. The client default is used when the keyword is omitted.
Profile servers require one account. A response for another command or account
raises `ACCOUNT_SCOPE_MISMATCH`; do not retry unscoped or resubmit. Before the
first reply, an empty pending result may have no owner. This does not establish
that a command was or was not executed. Version 0.1.43 lacks this keyword.

## Batch Child Outcomes

`submit_orders()` returns a `BatchCommandReceipt`. Every `children` item keeps
the caller's three IDs and reports Relay acceptance or idempotent replay. Use
the asynchronous resolver for broker-level child outcomes:

```python
receipt = client.submit_orders(
    [
        {
            "symbol": "600000",
            "exchange": "SH",
            "trade_side": "B",
            "business_type": "S",
            "price": 9.67,
            "qty": 100,
            "client_order_id": "chronos-client-1",
            "gateway_order_id": "chronos-gateway-1",
            "idempotency_key": "chronos-order-1",
        }
    ],
    idempotency_key="chronos-batch-1",
)
assert receipt.action == "order.batch.submit"
result = client.wait_batch_order_outcomes(receipt, timeout=30)
for child in result.children:
    print(child.gateway_order_id, child.acceptance, child.outcome, child.order_status)
```

`acceptance` is `accepted` or `replayed`. `outcome` is `pending`, `accepted`,
`rejected`, `broker_not_ready`, or `outcome_unknown`. A successful batch HTTP
response never fabricates broker acceptance for a child that is still only a
Relay `created` draft.

## Capabilities And Test Transport

`get_schema()` returns a typed `SchemaCatalog`; `require_capabilities()` fails
closed on a schema mismatch or missing capability. Deterministic tests may
inject any urllib-compatible public opener without overriding `_request`:

```python
client = RelayClient(base_url="http://relay.invalid", opener=my_test_opener)
```

`get_account_readiness()` returns the typed account-level heartbeat and order
entry state. `verify_ready()` forces a fresh observation and raises
`RelayBrokerNotReadyError` before any write when Relay permissions, OC
readiness, or a configured test-counter window is closed. The Huaxin 7x24
schedule is test-only; production continues to use normal A-share session
rules.

Counter order-entry availability comes from fresh OC heartbeat state.
`accepting_trade_commands=false` makes `verify_ready(force=True)` fail closed
with `order_entry_block_reason=OC_TRADE_COMMANDS_PAUSED`. Relay does not infer
counter recovery from elapsed time or rejected order history.

Use `retry_decision(error, operation=...)` with `read`, `query`, `write`,
`cancel`, or `stream`. Only reads, interrupted queries, and broker-not-ready
queries are automatically retryable. Write/cancel transport timeouts and
`COMMAND_OUTCOME_UNKNOWN` require ledger reconciliation first; idempotency,
business, and cancel rejections are never automatically retried.

`Position` exposes `total_cost`, `avg_cost_source`, and `cost_complete`. A false
`cost_complete` with an explicit source must not be treated as a trusted
performance cost.

`submit_order()` and `cancel_order()` return command receipts. A successful
receipt means relay accepted and published the command; the final exchange state
still comes from `list_orders()`, `wait_order_terminal()`, callbacks, or
`stream_events()`.

If a submit request replays the same `gateway_order_id`, `idempotency_key`, and
payload, relay returns the existing order with `receipt.replayed == True` and
does not publish another Redis command. Conflicting idempotency keys raise
`RelayIdempotencyError`.

`submit_order()` accepts optional `trade_date`, `strategy_type`, `strategy_id`,
`basket_id`, `parent_order_id`, and `t0_order_group_id` fields. Relay stores
them with the draft order and forwards them to OC as attribution metadata for
later performance analysis; they do not change broker trading semantics.

Use `business_type="S"` for secondary-market stock and ETF orders. ETF
creation/redemption is not implemented by `/v1/orders` yet; do not use
`business_type="E"` for ordinary ETF buy/sell orders.

`record_job_run()` supports `status="running"`, `"succeeded"`, `"skipped"`,
and `"failed"`. The SDK accepts `status="completed"` as an alias for
`"succeeded"` and exposes `target_trade_date`, `timezone`, and `duration_ms`
as explicit keyword arguments.

## Write Methods

Methods that publish commands or persist relay ledger records:

| Method | Target | Notes |
| --- | --- | --- |
| `submit_order(...)` | Redis `cmd.trade` + draft order ledger | Single order command. Success means relay accepted the command, not final broker/exchange status. |
| `submit_orders(...)` | Redis `cmd.trade` + draft order ledger | Returns `BatchCommandReceipt` with per-child Relay acceptance/replay and caller IDs. |
| `get_batch_order_outcomes(...)` | PostgreSQL order/raw reply ledger | Reads each child outcome by batch `message_id`; never sends a trading command. |
| `wait_batch_order_outcomes(...)` | PostgreSQL order/raw reply ledger | Polls until every child is accepted, rejected, broker-not-ready, or outcome-unknown. |
| `cancel_order(...)` | Redis `cmd.trade` | Cancel command. Final result still comes from order callbacks, `wait_order_terminal()`, or `list_orders()`. |
| `refresh_asset()` | Redis `cmd.query` | Ask OC to query broker asset. Ledger updates after OC reply is merged. |
| `refresh_positions()` | Redis `cmd.query` | Ask OC to query broker positions. A completed full page clears stale current positions not returned by the broker. |
| `refresh_orders()` | Redis `cmd.query` | Ask OC to query broker orders. Useful for external orders and final status reconciliation. |
| `refresh_fills()` | Redis `cmd.query` | Ask OC to query broker fills. Useful for end-of-day reconciliation. |
| `refresh_fees()` | Redis `cmd.query` | Ask OC for order-level actual fees for its current broker trading day. Historical dates are not supported by OC. |
| `record_job_run(report, ...)` | PostgreSQL `job_runs` | Persist daily job report JSON and summary status. |
| `record_settlement_snapshot(...)` | PostgreSQL settlement tables | Persist open/close asset and position snapshots, and reconciliation run inputs. |
| `rebuild_economic_nav(trade_date=..., status=...)` | PostgreSQL `performance_nav_versions` + `performance_nav_reconciliations` | Persist the current economic NAV version; server-side performance write permission must be enabled. |

Daily-job review reads are available through `list_job_runs()` and
`get_daily_review_report()`. The latter returns account-level open/close
snapshots, authoritative settlement order/fill counts, open reconciliation
breaks, and a `passed`/`attention`/`blocked` conclusion.

Successful write receipts carry a stable action identity:
`order.submit`, `order.batch.submit`, or `order.cancel`. New publication and
an identical idempotent replay return the same action and original command
metadata. If Relay omits or changes that action, the SDK raises
`RelayCommandOutcomeUnknownError` with `WRITE_RECEIPT_ACTION_MISMATCH`; first
reconcile orders and fills because the side effect may already have happened.

Example settlement write:

```python
client.refresh_asset()
client.refresh_positions()
client.refresh_orders()
client.refresh_fills()
client.refresh_fees()

fees = client.list_order_fees(trade_date="20260801", fee_complete=True)

client.record_job_run(
    {"run_id": "post_close_settlement-20260625", "ok": True},
    job_name="post_close_settlement",
    trigger="cron",
    status="succeeded",
    target_trade_date="20260625",
    timezone="Asia/Shanghai",
)

client.record_settlement_snapshot(
    trade_date="20260625",
    account_ids=["example-account"],
    run_id="post_close_settlement-20260625",
    snapshot_type="close",
    input_snapshot_type="broker_close",
    source="post_close_settlement",
    captured_at=None,
    snapshot_only=False,
    dry_run=False,
)
```

`get_trade_quality()` 返回服务端当前交易质量公式。`trade_quality.v3` 的 `summary` 分别提供 `rejected_orders`、`rejected_orders_with_reason` 和 `rejected_orders_missing_reason`；有完整柜台原因的业务拒单保留在拒单统计中，不进入 `anomalies`。

`record_settlement_snapshot()` does not query OC by itself. The production
post-close flow first refreshes OC and writes `snapshot_type="broker_close"`,
then promotes that immutable input with `input_snapshot_type="broker_close"`
to the official `close` snapshot after Meridian is available.
The optional `captured_at` is reserved for audited recovery and must be an
RFC3339 timestamp whose business date matches `trade_date`. Use
`snapshot_only=True` with it to persist source asset/positions without current
quote enrichment, order/fill reads, or reconciliation writes.

P8 helper methods are available for strategy and research tooling:

- `get_performance_daily(trade_date=...)`
- `get_performance_series(date_from=..., date_to=..., benchmark_security_id=...)`
- `get_performance_series_csv(date_from=..., date_to=..., benchmark_security_id=...)`
- `preview_cost_ledger(trade_date=...)`
- `rebuild_cost_ledger(trade_date=...)`
- `preview_economic_nav(trade_date=...)`
- `rebuild_economic_nav(trade_date=..., status="provisional")`
- `list_economic_nav(trade_date=...)`
- `list_nav_reconciliations(trade_date=...)`
- `confirm_nav_reconciliation(trade_date=..., operator=..., force=False)`
- `block_nav_reconciliation(trade_date=..., operator=...)`
- `list_reconciliation_breaks(...)`
- `get_meridian_bars(security_id=..., trade_date=...)`
- `get_meridian_futures_status()`
- `get_futures_price_preview(security_id="RB2701.SHFE", trade_date="20261119")`（源码新增，待API/wheel发布；能力`futures.price_preview.v1`）：由Relay从Meridian解析正式目录、tick和当前行情，返回短期报价证据；不允许传入来源/权限或旧快照覆盖，不轮询、不重试、不下单。返回`business_authorized/command_published/publication_supported`均为false，不能据此认定账户可交易。503异常的`raw_response["error"]["detail"]["stage"]`保留失败阶段。生产期货发送仍未开放。
- `preview_futures_order(account_id=..., security_id=..., trade_date=..., trade_side="B", offset_type="O", qty=1, price="5199")`：TEST只读预检，price为十进制字符串。返回权限、OC接单状态、价位和blockers；`can_submit/command_published`始终false，不登记订单或取得授权。飞泰独立TEST支持人工限价，不要求新鲜Meridian报价，仍检查真实合约/tick。
- `submit_futures_order(idempotency_key=..., account_id=..., security_id=..., trade_date=..., trade_side="B", offset_type="O", qty=1, price="5199")`：一次显式TEST发送意图，202仅表示登记。检查`publication.state/command_published`；registered/attempted保留未知，不续发、不重试、不改价、不生成替代key。来源/会话/权限由服务端核验，飞泰使用`/futures-test`前缀，生产期货交易不因此开放。
- `get_futures_order_command(account_id=..., idempotency_key=...)`：按原key只读登记和发布结果，不重新发送。真实委托状态、成交和拒单诊断使用`get_futures_account()`，不能用发布状态代替。
- `list_futures_commands(account_id="300052141", limit=50, before_id=None)`（TEST API/终端已部署，SDK wheel待发布；`futures.command_history.v1`）：读取已配置TEST当前路由的持久报撤意图，包含CLI/HTTP；不依赖执行权限或OC在线。响应含`route`，空页也保留；按`command_id`倒序，使用`next_before_id`翻页（每页1..100），不自动翻页/发查询。published不是柜台受理，registered/attempted保留未知，不授权重发；损坏或未配置不会伪装成无订单。终端“报撤命令”已接入，不替代真实委托/成交和独立拒撤结果。
- `cancel_futures_order(idempotency_key=..., account_id=..., gateway_order_id=..., trade_date=...)`：一次显式TEST撤单意图，key与报单不同。服务端选取原本地委托/真实可撤回报并重新核验身份、会话及接收状态，不接受客户端伪造receipt/session，不依赖行情。202/published不是撤成；不自动重试、不批量撤单、不补单或平仓。
- `get_futures_cancel_command(account_id=..., idempotency_key=...)`：按原撤单key只读发布状态，不续发。真实`cancelled`、成交抢先或拒撤仍看订单及命令回报，示例保留这些区别。
- `get_meridian_futures_instruments(security_id=... | source_instrument_id=..., exchange_id=..., limit=..., cursor=...)`（源码新增，待随下一版 wheel/API 部署发布）：返回 Meridian `futures_instrument.v1` 原始目录和 publication/coverage，不自行生成标准代码；409 游标失效及 503 未发布通过异常保留在 `raw_response["error"]["detail"]`，不自动重新分页。
- `get_meridian_futures_snapshots(security_id=... | product_ids=...)`
- `get_meridian_futures_bars(security_id=..., trade_date=...)`
- `stream_meridian_futures_snapshots(security_id=... | product_ids=...)`
- `stream_meridian_futures_bars(security_id=..., trade_date=...)`
- `get_meridian_instruments(security_ids=..., instrument_type=...)`
- `get_meridian_metadata_status()`
- `get_meridian_adjust_factors(security_id=..., start_date=..., end_date=...)`
- `get_meridian_etf_components(security_id=..., trade_date=...)`
- `get_meridian_etf_cash_components(security_id=..., trade_date=...)`
- `get_meridian_etf_pcf_status()`

Meridian bars parameters follow Meridian's API. The relay SDK exposes common
`trade_date` minute-bar arguments and forwards extra query parameters when
needed. Instruments and metadata status preserve Meridian
`metadata_instrument.v2` and `metadata_status.v2`, including authoritative
`price_tick`, `price_decimals`, source, and rule date. The current production
scope is SH/SZ; BJ is a future capability. ETF PCF methods preserve Meridian's `etf_component.v1`,
`etf_cash_component.v1`, and `etf_pcf_status.v1` payloads; in particular,
`unit_subscribe_redeem` remains the authoritative minimum creation/redemption
unit.

Prices remain JSON numbers with at most six decimal places. Consumers that
need deterministic risk or idempotency comparisons should convert incoming
values with `Decimal(str(value))`, round half-up to integer micro-units, and
validate divisibility by Meridian's authoritative `price_tick`. Convert back
to float only at the SDK boundary and verify the micro-unit round trip. The SDK
release tests cover stock, ETF, convertible-bond, and transport-noise prices.

## Callbacks

```python
def on_order(order, event):
    print(order.gateway_order_id, order.status, order.filled_qty)

def on_fill(fill, event):
    print(fill.gateway_order_id, fill.fill_id, fill.qty, fill.price)

order_sub = client.on_order_status(on_order, gateway_order_id=receipt.gateway_order_id)
fill_sub = client.on_fill(on_fill)
cancel_sub = client.on_cancel_rejected(
    lambda event: print(event.data["cancel_attempt"]),
    gateway_order_id=receipt.gateway_order_id,
)

# Later, before shutdown:
order_sub.stop()
fill_sub.stop()
cancel_sub.stop()
```

`on_order_status()`, `on_fill()`, and `on_cancel_rejected()` run in background
daemon threads. For scripts that prefer blocking control flow, use the matching
`watch_*` methods. A cancel rejection reports only the failed cancel action; it
does not change the original order to rejected.
