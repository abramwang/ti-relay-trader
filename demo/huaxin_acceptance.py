#!/usr/bin/env python3
"""One bounded cash ETF order on Huaxin's ordinary simulation account only."""

import argparse
import json
import os
import re
import time
from datetime import datetime
from decimal import Decimal
from pathlib import Path
from urllib import request
from zoneinfo import ZoneInfo

from relay_sdk import RelayClient, RelayError


ACCOUNT = "00030484"
URL = "http://127.0.0.1:9092"
TZ = ZoneInfo("Asia/Shanghai")
QTY = 100
SECURITIES = {"cancel": "159623.SZ", "fill": "510150.SH"}
LOG_DIR = Path(__file__).resolve().parents[1] / ".runtime" / "huaxin-acceptance"


def require(ok, reason):
    if not ok:
        raise ValueError(reason)


def quote_price(row, scenario, now):
    stamp = datetime.fromisoformat(row["timestamp"])
    require(row["security_id"] == SECURITIES[scenario] and row["instrument_type"] == "etf"
            and row["market_level"] == "level1" and row["trading_phase_code"] == "T"
            and str(row["trade_date"]) == now.strftime("%Y%m%d")
            and 0 <= (now - stamp).total_seconds() <= 6, "wrong or stale Level 1 quote")
    bid, ask = row["bids"][0], row["asks"][0]
    require(bid["level"] == ask["level"] == 1 and min(bid["volume"], ask["volume"]) >= QTY
            and 0 < bid["price"] <= ask["price"], "invalid top of book")
    # Seek a resting order below the bid or cross only to the displayed ask.
    price = bid["price"] - Decimal("0.012") if scenario == "cancel" else ask["price"]
    require(0 < price <= 2 and row["limit_down"] < price < row["limit_up"]
            and price % Decimal("0.001") == 0, "price outside demo bounds")
    return price


def quote(scenario, day):
    security = SECURITIES[scenario]
    path = f"/v1/meridian/market/snapshots?security_ids={security}&market_level=level1&trade_date={day.replace('-', '')}&limit=1"
    opener = request.build_opener(request.ProxyHandler({}))
    deadline = time.monotonic() + 10
    while True:
        with opener.open(URL + path, timeout=4) as reply:
            row, = json.load(reply, parse_float=Decimal)["data"]["data"]
        age = (datetime.now(TZ) - datetime.fromisoformat(row["timestamp"])).total_seconds()
        # Leave two seconds for the last account/session check.
        if age <= 4 or time.monotonic() >= deadline:
            break
        time.sleep(1)
    return quote_price(row, scenario, datetime.now(TZ)), row["timestamp"]


def preflight(client, day, baseline=None):
    s = client.get_account_status(expected_environment="test")
    a = s.account
    require(s.status == "ok" and a.enabled and a.trading_enabled and a.environment == "test"
            and a.account_id == a.gateway_id == ACCOUNT and a.broker_id == "huaxin"
            and a.asset_class == "securities", "not the enabled TEST route")
    h = client.get_account_readiness(expected_account=a)
    require(h.trade_date == day and h.broker_ready and h.order_entry_ready
            and h.accepting_trade_commands and h.accepting_cancel_commands, "gateway not ready")
    v = client.get_order_traffic(expected_account=a, trade_date=day, expected_baseline=baseline)
    require(v["counter_session_id"] == h.counter_session_id and not v["paused"]
            and not v["publication_unknown"] and v["active_orders"] == 0
            and v["remaining"]["daily"] >= 2 and v["remaining"]["second"] >= 2
            and (v["counts"]["orders"] + 1) * v["limits"]["cancel_bp"]
            >= (v["counts"]["cancels"] + 1) * 10000, "unresolved activity or insufficient budget")
    return (h.counter_session_id, v["connection_generation"], v["policy_revision"],
            v["counts"]["orders"], v["counts"]["cancels"])


def collect(client, day, prefix, emit):
    ids = {}

    def save(resource, receipt):
        emit("query", group=prefix, resource=resource, message=receipt.message_id)
        ids[resource] = receipt.message_id

    emit("collect", group=prefix)
    sample = client.refresh_account_baseline(trade_date=day, expected_environment="test",
                                             request_prefix=prefix, on_receipt=save)
    fixed = client.get_account_baseline(baseline_id=sample.baseline_id, trade_date=day,
                                        expected_environment="test", expected_query_ids=ids)
    require(sample.resources == fixed.resources and sample.manifest == fixed.manifest,
            "fixed baseline changed")
    emit("baseline", baseline=fixed.baseline_id,
         rows={k: len(rows) for k, rows in fixed.resources.items()})
    return fixed


def holding(sample, security):
    row, = [r for r in sample.resources["positions"] if r["security_id"] == security]
    return row["quantity"], row["sellable_qty"]


def await_order(client, day, key, scenario, price, emit):
    start = time.monotonic()
    cancel = None
    last = None
    while time.monotonic() - start < 20:
        rows = client.list_orders(gateway_order_id=key, trade_date=day)
        if rows:
            order, = rows
            require(order.account_id == ACCOUNT and order.gateway_order_id == key
                    and order.symbol + "." + order.exchange == SECURITIES[scenario]
                    and order.trade_side == "B" and order.order_qty == QTY
                    and Decimal(str(order.limit_price)) == price, "unexpected order identity")
            if order.status != last:
                emit("order", status=order.status, filled=order.cum_filled_qty,
                     broker_ref=order.order_stream_id, rejection=order.reject_code)
                last = order.status
            if order.is_terminal:
                return order, cancel
            if (cancel is None and order.status in ("working", "partially_filled")
                    and order.leaves_qty > 0 and (scenario == "cancel" or time.monotonic() - start >= 5)):
                emit("cancel_intent", target=key, cancel_id=key+"-c", idempotency_key=key+"-cx")
                cancel = client.cancel_order(key, cancel_id=key+"-c", idempotency_key=key+"-cx",
                                             expected_environment="test")
                emit("cancel_published", message=cancel.message_id, entry=cancel.stream_id)
        time.sleep(0.2)
    raise TimeoutError("terminal state unknown; inspect original order immediately")


def run(client, scenario, key, emit, baseline_id=None):
    day = datetime.now(TZ).date().isoformat()
    security = SECURITIES[scenario]
    initial = preflight(client, day)
    emit("preflight", account=ACCOUNT, day=day, security=security, state=initial)
    if not key:
        price, at = quote(scenario, day)
        emit("read_only", limit=str(price), quote_at=at, qty=QTY)
        return
    if baseline_id:
        before = client.get_account_baseline(baseline_id=baseline_id, trade_date=day,
                                             expected_environment="test")
        emit("fixed_preflight", baseline=before.baseline_id)
    else:
        before = collect(client, day, key+"-before", emit)
    qty, sellable = holding(before, security)
    require(qty > 0 and Decimal(before.manifest["cash"]["cash_available"]) >= 210,
            "existing position and sufficient cash required")
    price, at = quote(scenario, day)
    require(preflight(client, day, before) == initial, "account changed during preflight")
    require((datetime.now(TZ) - datetime.fromisoformat(at)).total_seconds() <= 6, "quote expired")
    emit("submit_intent", order=key, idempotency_key=key+"-buy", qty=QTY,
         limit=str(price), quote_at=at, holding=qty, sellable=sellable)
    receipt = client.submit_order(symbol=security[:6], exchange=security[-2:], trade_side="B",
                                  offset_type="O", qty=QTY, price=float(price), trade_date=day,
                                  gateway_order_id=key, client_order_id=key, idempotency_key=key+"-buy",
                                  expected_environment="test")
    emit("submit_result", message=receipt.message_id, entry=receipt.stream_id,
         publication=receipt.raw["publication"], command=receipt.raw["command_id"])
    require(not receipt.replayed and receipt.raw["publication"] == "published", "not a new publication")
    order, cancel = await_order(client, day, key, scenario, price, emit)
    original = client.get_order_intent(idempotency_key=key+"-buy", expected_environment="test")
    require(original.message_id == receipt.message_id and original.stream_id == receipt.stream_id
            and original.gateway_order_id == key, "submit receipt mismatch")
    if cancel:
        recovered = client.get_cancel_intent(idempotency_key=key+"-cx", cancel_id=key+"-c",
            gateway_order_id=key, trade_date=day, submit_command_id=receipt.raw["command_id"],
            expected_environment="test")
        require(recovered.message_id == cancel.message_id and recovered.stream_id == cancel.stream_id,
                "cancel receipt mismatch")
    emit("receipts_verified", cancel_requested=cancel is not None)
    verify_outcome(client, day, key, scenario, price, initial, qty, sellable, order,
                   cancel is not None, key+"-after", emit)


def verify_outcome(client, day, key, scenario, price, initial, qty, sellable, order,
                   cancelled, prefix, emit):
    security = SECURITIES[scenario]
    after = collect(client, day, prefix, emit)
    state = preflight(client, day, after)
    require(state == (*initial[:3], initial[3]+1, initial[4]+int(cancelled)),
            "session, policy or traffic mismatch")
    observed, = [o for o in after.resources["orders"] if o["gateway_order_id"] == key]
    fills = [f for f in after.resources["fills"] if f["gateway_order_id"] == key]
    filled = sum(f["qty"] for f in fills)
    position = holding(after, security)
    emit("outcome", order=key, status=observed["status"], fills=[
        (f["fill_id"].strip(), f["qty"], f["price"]) for f in fills], holding=position, state=state)
    require(observed["status"] == order.status and observed["is_terminal"]
            and observed["cum_filled_qty"] == order.cum_filled_qty == filled
            and all(f["security_id"] == security and f["trade_side"] == "B"
                    and 0 < Decimal(f["price"]) <= price for f in fills)
            and position == (qty + filled, sellable), "order/fill/position mismatch")
    expected = ("cancelled", 0, True) if scenario == "cancel" else ("filled", QTY, False)
    require((order.status, filled, cancelled) == expected, "requested scenario not observed")
    emit("passed", scenario=scenario)


def verify_run(client, scenario, key, prefix, emit):
    """Resume only the post-trade queries of a terminal, receipted order."""
    with (LOG_DIR / (key + ".jsonl")).open(encoding="utf-8") as log:
        events = [json.loads(line) for line in log]
    start, = [e for e in events if e["event"] == "preflight"]
    buy, = [e for e in events if e["event"] == "submit_intent"]
    published, = [e for e in events if e["event"] == "submit_result"]
    verified, = [e for e in events if e["event"] == "receipts_verified"]
    day = datetime.now(TZ).date().isoformat()
    require(start["day"] == day and start["account"] == ACCOUNT and buy["order"] == key
            and start["security"] == SECURITIES[scenario] and buy["qty"] == QTY,
            "run identity mismatch")
    state = preflight(client, day)
    initial = start["state"]
    cancelled = verified["cancel_requested"]
    require(state == (*initial[:3], initial[3]+1, initial[4]+int(cancelled)),
            "session, policy or traffic changed since run")
    receipt = client.get_order_intent(idempotency_key=key+"-buy", expected_environment="test")
    require(receipt.gateway_order_id == key and receipt.message_id == published["message"]
            and receipt.stream_id == published["entry"], "original publication mismatch")
    order, = client.list_orders(gateway_order_id=key, trade_date=day)
    price = Decimal(buy["limit"])
    require(order.is_terminal and order.account_id == ACCOUNT and order.gateway_order_id == key
            and order.symbol + "." + order.exchange == SECURITIES[scenario] and order.trade_side == "B"
            and order.order_qty == QTY and Decimal(str(order.limit_price)) == price, "wrong or open order")
    emit("verify_only", order=key, broker_ref=order.order_stream_id)
    verify_outcome(client, day, key, scenario, price, initial, buy["holding"], buy["sellable"],
                   order, cancelled, prefix, emit)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("scenario", choices=SECURITIES)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--execute", action="store_true")
    mode.add_argument("--verify-run", help="original run ID; only refresh and verify a receipted terminal order")
    parser.add_argument("--run-id")
    parser.add_argument("--baseline-id", help="reuse a verified, still-current pre-trade baseline")
    args = parser.parse_args()
    active = args.execute or args.verify_run is not None
    if active != (args.run_id is not None) or active and not re.fullmatch(r"[a-z0-9-]{8,28}", args.run_id):
        parser.error("--execute or --verify-run requires a unique --run-id (8..28 lower-case letters, digits or hyphens)")
    if args.verify_run is not None and (args.baseline_id or not re.fullmatch(r"[a-z0-9-]{8,28}", args.verify_run)):
        parser.error("verification requires the original run ID without --baseline-id")
    log = None
    key = None
    if active:
        key = "hxcheck-" + args.run_id
        LOG_DIR.mkdir(parents=True, exist_ok=True, mode=0o700)
        log = (LOG_DIR / (key + ".jsonl")).open("x", encoding="utf-8")

    def emit(event, **data):
        line = json.dumps(dict(time=datetime.now(TZ).isoformat(), event=event, **data))
        if log:
            log.write(line + "\n")
            log.flush()
            os.fsync(log.fileno())
        print(line, flush=True)

    try:
        client = RelayClient(URL, account_id=ACCOUNT, timeout=20)
        if args.verify_run:
            verify_run(client, args.scenario, "hxcheck-"+args.verify_run, key, emit)
        else:
            run(client, args.scenario, key, emit, args.baseline_id)
    except Exception as exc:
        error = exc.raw_response.get("error") if isinstance(exc, RelayError) else None
        details = error.get("detail") if isinstance(error, dict) else None
        emit("stopped", order=key, error=type(exc).__name__, detail=str(exc)[:250],
             reason=details.get("reason") if isinstance(details, dict) else None,
             request_id=exc.request_id if isinstance(exc, RelayError) else None)
        return 1
    finally:
        if log:
            log.close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
