# Relay SDK Demos

## Huaxin cash ETF acceptance

Run [huaxin_acceptance.py](huaxin_acceptance.py) on the Relay host with
the repository SDK. It targets only Huaxin ordinary simulation `00030484`
through the normal API on localhost:9092. No account or endpoint override.
Preview reads readiness, traffic and a Meridian Level 1 quote, without
refreshing the counter or sending any orders:

```bash
PYTHONPATH=sdk/python python3 demo/huaxin_acceptance.py cancel
PYTHONPATH=sdk/python python3 demo/huaxin_acceptance.py fill
```

Only with trading authorization and exclusive use of this simulation account,
append `--execute --run-id <unique-id>` to **one** command. Use 8–28 lowercase
letters, digits or hyphens. Each run can buy 100 units at up to CNY 2 per
unit plus fees. Both scenarios can fill; there is no automatic sale.

- `cancel`: bid below the best bid for 159623.SZ, then request one cancellation
  after observing a working order.
- `fill`: bid at the displayed best ask for 510150.SH. Request cancellation
  of any working remainder after five seconds. A cancelled order does not pass
  the full-fill case.

The program collects a new four-query baseline before submission unless
`--baseline-id` names a still-valid fixed baseline. After closure it collects
again, checks the fixed-ID reread, publication receipts, traffic, orders,
fills and position changes. This invalidates older observations; coordinate
with other users of the account. Private evidence is saved exclusively under
`.runtime/huaxin-acceptance/`. On any failure inspect the original keys,
including outstanding orders, before further action. Never rerun an unknown
submission or cancellation with a different ID.

If the original log already includes `receipts_verified` but the post-trade
baseline check stopped, use the same scenario with
`--verify-run <original-id> --run-id <new-evidence-id>` instead of `--execute`.
This checks the original terminal order and publishes only four fresh queries.
It requires the same trading day, login, policy and expected traffic totals.

## Feitai futures

These examples use the Relay Python SDK, not a CTP SDK or Redis client.
They target only Feitai TEST `ctp_1022 / 600102001` through the temporary
`/futures-test` API. Production services, settlement and account permissions
are not changed. There is no bulk cancellation or automatic closing of fills.

## Setup

Run from the repository root with Python 3.9+ in a virtual environment:

```bash
python3 -m venv .runtime/sdk-demo-venv
. .runtime/sdk-demo-venv/bin/activate
python3 -m pip install ./sdk/python
python3 demo/futures_orders.py --help
```

Alternatively, without installing:

```bash
PYTHONPATH=sdk/python python3 demo/futures_orders.py --help
```

This iteration updates local SDK source to **0.1.44**. It does not publish a
package or update the production download link (still 0.1.43).
Set `RELAY_FUTURES_TEST_URL` or pass `--base-url` after the case name to use
another isolated TEST endpoint. `RELAY_API_KEY` is supported by the SDK; never
put credentials in these files. A returned route other than the exact Feitai
TEST account is rejected, even when an incorrect URL was supplied.

## Read and Preview

```bash
python3 demo/futures_orders.py inspect
python3 demo/futures_orders.py submit --security-id A2701.DCE --price 5199 --qty 1 --execute
python3 demo/futures_orders.py submit-cancel --security-id A2701.DCE --price 5199 --qty 2
```

Without `--execute`, submit cases only read the terminal and call the
non-publishing order preview. Cancel only reads its target. They never send a
broker query, order, cancellation or settlement confirmation. A blocked preview
is printed and exits with code 2, rather than looking successful.

The price above is an **example**, not a live price recommendation. Prices
remain exact decimal strings. TradingDay comes from the OC heartbeat, not the
computer's calendar date. Relay validates current permission, receipt capture,
contract/tick and price policy again at publication. Feitai manual TEST prices
do not require a Meridian live quote; this does not change production pricing.

## Case 1: Submit One Order

The commands in this section and the next two sections **send real commands to
the TEST counter**. Run only the intended case, after inspecting the account.

```bash
python3 demo/futures_orders.py submit \
  --security-id A2701.DCE --price 5199 --qty 1 --side B --offset O \
  --request-id sdk-open-001 --execute
```

This publishes one buy-open order and observes real local order/fill events.
`--qty 2`, `--qty 3` and `--qty 4` can be tested in **separate explicit runs**,
with a different request key for each new intention. No quantity matrix is sent
automatically. Sell/open/close selections use `--side B|S` and
`--offset O|C|CT|CY`; closing remains subject to Relay's actual position checks.

## Case 2: Submit, Then Cancel the Remainder

```bash
python3 demo/futures_orders.py submit-cancel \
  --security-id A2701.DCE --price 5199 --qty 2 \
  --request-id sdk-open-002 --cancel-request-id sdk-cancel-002 --execute
```

Waits for a real `accepted`/`working` order with a SysID and positive remainder,
then refreshes the target and sends **at most one cancel**. A partial fill is
retained; only the remainder is cancelled. Success requires a real `cancelled`
order observation, not HTTP 202, XADD, an accepted command receipt or a timeout.
If filled/rejected before cancellation, no replacement order or close is sent.
A fill racing the cancel remains a fill and the cancel case exits nonzero.
A failed cancel receipt is not reported as success even if another actor has
meanwhile cancelled the order.

## Case 3: Cancel a Known Local Order

Use the actual `gateway_order_id` printed by a submission or shown by `inspect`:

```bash
python3 demo/futures_orders.py cancel --gateway-order-id ACTUAL_GATEWAY_ORDER_ID
python3 demo/futures_orders.py cancel --gateway-order-id ACTUAL_GATEWAY_ORDER_ID \
  --request-id sdk-cancel-003 --execute
```

The first command is read-only. The second attempts one cancellation. It cannot
cancel a missing, already filled or rejected order; it does not synthesize
native identity. Server-side freshness/session/target checks remain in effect.

## Inspect Uncertain Results

```bash
python3 demo/futures_orders.py inspect --request-id sdk-open-002
python3 demo/futures_orders.py inspect --kind cancel --request-id sdk-cancel-002
python3 demo/futures_orders.py inspect --gateway-order-id ACTUAL_GATEWAY_ORDER_ID
```

- Preserve the original request key after timeout, disconnect or uncertain
  publication. These demos never retry a POST or invent a replacement key.
  A 404 or missing terminal row alone does not prove non-execution. Do not run
  a new order to "retry" an unresolved one.
- Each new intention needs an explicit key; order and cancel keys must differ.
  Reusing a key is not a way to create a second order or change its parameters.
- Default polling is every 2 seconds, maximum observation time 30 seconds per
  phase. Use `--poll-seconds` and `--wait-seconds` to adjust. HTTP request time
  may extend that observation time. Only changed observations are printed.
- JSON lines include publication, gateway status, quantities, currently visible
  fills and original rejection diagnostics. A working order is **not** a full
  fill. Terminal projections are not an exhaustive broker snapshot; fill events
  can arrive after an order event. Inspect again to collect later arrivals.
- Exit 0 means preview passed / order state observed / cancellation observed,
  depending on the selected case. Exit 2 means blocked, rejected, incomplete or
  not cancelled; it is not itself a broker terminal state.

## Offline Regression

```bash
PYTHONPATH=sdk/python:. python3 -m unittest discover -s demo/tests -v
PYTHONPATH=sdk/python python3 -m unittest discover -s sdk/python/tests -v
```

Tests use synthetic responses only. They cover default preview, TEST isolation,
exact price and broker day, partial-fill cancellation, fill/cancel races,
rejections, lost responses, unknown publication and GET-only inspection.
Passing these tests does not claim an online broker order/cancel acceptance.
