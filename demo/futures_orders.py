#!/usr/bin/env python3
"""Feitai TEST examples using relay-sdk; no broker/Redis access or write retry."""

from __future__ import annotations

import argparse
import json
import os
import re
import sys
import time
from typing import Any

from relay_sdk import RelayClient, RelayError


ACCOUNT = "600102001"
ROUTE = {"env": "test", "broker_id": "ctp_1022", "gateway_id": ACCOUNT, "account_id": ACCOUNT}
TERMINAL = {"filled", "cancelled", "rejected"}
FAILED = {"failed", "unknown", "rejected", "invalid", "conflict"}


def emit(event: str, **data: Any) -> None:
    print(json.dumps({"event": event, **data}, ensure_ascii=False), flush=True)


def account_view(client: RelayClient) -> dict:
    account = dict(client.get_futures_account(ACCOUNT))
    if account.get("route") != ROUTE:
        raise ValueError("demo requires the isolated Feitai TEST route; no production fallback")
    return account


def order_view(account: dict, gateway_order_id: str) -> dict:
    if account.get("local_order_error") or account.get("ledger_error"):
        raise ValueError("terminal ledger unavailable; missing rows are not empty orders")
    rows = account.get("local_orders")
    if not isinstance(rows, list):
        raise ValueError("terminal order projection unavailable")
    matches = [o for o in rows if o.get("gateway_order_id") == gateway_order_id]
    if len(matches) > 1 or any(o.get("account_id") != ACCOUNT for o in matches):
        raise ValueError("ambiguous order identity")
    return {
        "order": matches[0] if matches else None,
        "fills": [f for f in (account.get("local_fills") or []) if f.get("gateway_order_id") == gateway_order_id],
        "diagnostics": [d for d in (account.get("local_order_diagnostics") or []) if d.get("gateway_order_id") == gateway_order_id],
    }


def command_response(client: RelayClient, command_id: int) -> dict | None:
    # Bounded history lookup; absence is unknown, never a successful receipt.
    before = None
    for _ in range(10):
        page = client.list_futures_commands(account_id=ACCOUNT, limit=100, before_id=before)
        if page.get("route") != ROUTE:
            raise ValueError("command history route mismatch")
        for item in page.get("items", []):
            if item.get("command_id") == command_id:
                return item.get("response")
        next_id = page.get("next_before_id")
        if not next_id or next_id <= command_id:
            return None
        if before is not None and next_id >= before:
            raise ValueError("command history cursor did not advance")
        before = next_id
    return None


def wait_order(client: RelayClient, gateway_order_id: str, command_id: int,
               *, timeout: float, interval: float, cancel: bool = False) -> dict:
    deadline = time.monotonic() + timeout
    previous = None
    while True:
        view = order_view(account_view(client), gateway_order_id)
        view["response"] = command_response(client, command_id)
        encoded = json.dumps(view, sort_keys=True)
        if encoded != previous:
            emit("observation", **view)
            previous = encoded
        order = view["order"] or {}
        status = order.get("gateway_status")
        failed = (view["response"] or {}).get("state") in FAILED
        working = (status in {"accepted", "working"}
                   and (order.get("leaves_qty") or 0) > 0
                   and bool((order.get("native_ids") or {}).get("order_sys_id")))
        if status in TERMINAL or failed or (working and not cancel):
            return view
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            emit("observation_timeout", gateway_order_id=gateway_order_id,
                 note="No resend, cancellation, closure or failure is inferred from timeout.")
            return view
        time.sleep(min(interval, remaining))


def require_permission(account: dict, exchange: str, operation: str) -> None:
    execution = account.get("execution") or {}
    markets = [m for m in (execution.get("markets") or []) if m.get("exchange") == exchange]
    if len(markets) != 1 or markets[0].get(operation + "_enabled") is not True:
        raise ValueError(f"Relay {exchange} {operation} unavailable: {execution.get('reason', 'unknown')}")


def published(result: dict) -> int:
    publication = result.get("publication") or {}
    emit("publication", result=result, note="Publication is not broker acceptance or cancellation.")
    command_id = publication.get("command_id")
    if (publication.get("state") != "published" or publication.get("command_published") is not True
            or type(command_id) is not int or command_id <= 0):
        raise ValueError("publication not proven; inspect the original request key, do not resubmit")
    return command_id


def cancel_once(client: RelayClient, args: argparse.Namespace, gateway_order_id: str,
                request_id: str | None) -> int:
    account = account_view(client)
    view = order_view(account, gateway_order_id)
    emit("cancel_target", **view)
    order = view["order"]
    if order is None:
        raise ValueError("order not observed; no cancellation sent")
    if order.get("gateway_status") in TERMINAL:
        emit("already_terminal", gateway_status=order["gateway_status"], cancel_sent=False)
        return 0 if order["gateway_status"] == "cancelled" else 2
    if (order.get("gateway_status") not in {"accepted", "working"}
            or (order.get("leaves_qty") or 0) <= 0
            or not (order.get("native_ids") or {}).get("order_sys_id")):
        raise ValueError("no real cancellable remainder/identity; no cancellation sent")
    intention = {"account_id": ACCOUNT, "gateway_order_id": gateway_order_id,
                 "trade_date": order["trade_date"], "idempotency_key": request_id}
    emit("cancel_plan", execute=args.execute, **intention)
    if not args.execute:
        return 0
    require_permission(account, order["exchange"], "cancel")
    command_id = published(dict(client.cancel_futures_order(**intention)))
    view = wait_order(client, gateway_order_id, command_id, timeout=args.wait_seconds,
                      interval=args.poll_seconds, cancel=True)
    status = (view["order"] or {}).get("gateway_status")
    success = status == "cancelled" and (view["response"] or {}).get("state") not in FAILED
    emit("cancel_result", status=status, success=success, **view)
    return 0 if success else 2


def submit_once(client: RelayClient, args: argparse.Namespace) -> int:
    account = account_view(client)
    heartbeat = account.get("heartbeat") or {}
    day = heartbeat.get("trade_date")
    if not isinstance(day, str) or not re.fullmatch(r"[0-9]{8}", day):
        raise ValueError("no broker TradingDay; do not substitute the calendar date")
    intention = {"account_id": ACCOUNT, "security_id": args.security_id,
                 "trade_date": day, "trade_side": args.side, "offset_type": args.offset,
                 "hedge_type": "speculation", "qty": args.qty, "price": args.price}
    emit("order_plan", execute=args.execute, request_id=args.request_id,
         cancel_request_id=getattr(args, "cancel_request_id", None),
         session=heartbeat.get("counter_session_id"), intention=intention)
    preview = client.preview_futures_order(**intention)
    quote = preview.get("quote") or {}
    preparation = quote.get("preparation") or {}
    market = preparation.get("market") or {}
    emit("preview", result={k: preview.get(k) for k in (
        "intent", "price_valid", "blockers", "account_permission_enabled",
        "broker_accepting_submit", "can_submit", "command_published")},
        price_tick=market.get("price_tick"), price_source=market.get("price_source"),
        catalog_body_sha256=quote.get("catalog_body_sha256"), valid_until=preparation.get("valid_until"))
    if not args.execute:
        return 0 if preview.get("price_valid") is True and not preview.get("blockers") else 2
    # can_submit is intentionally false on a read-only preview, even when valid.
    if preview.get("price_valid") is not True or preview.get("blockers"):
        raise ValueError("preview blocked the intention; no order sent")
    require_permission(account, args.security_id.rsplit(".", 1)[-1], "submit")
    result = dict(client.submit_futures_order(idempotency_key=args.request_id, **intention))
    command_id = published(result)
    gateway_order_id = result.get("gateway_order_id")
    if not gateway_order_id:
        raise ValueError("published without order identity; inspect original request, do not resend")
    view = wait_order(client, gateway_order_id, command_id, timeout=args.wait_seconds, interval=args.poll_seconds)
    status = (view["order"] or {}).get("gateway_status")
    emit("order_result", status=status, **view)
    if args.case == "submit-cancel":
        if status not in {"accepted", "working"} or (view["response"] or {}).get("state") in FAILED:
            emit("cancel_not_sent", reason="No confirmed working remainder; no replacement order or close.")
            return 2
        return cancel_once(client, args, gateway_order_id, args.cancel_request_id)
    return 0 if status in {"accepted", "working", "filled", "cancelled"} and (view["response"] or {}).get("state") not in FAILED else 2


def parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description=__doc__)
    sub = p.add_subparsers(dest="case", required=True)
    for name in ("submit", "submit-cancel", "cancel", "inspect"):
        c = sub.add_parser(name)
        c.add_argument("--base-url", default=os.getenv("RELAY_FUTURES_TEST_URL", "http://relay-trader.quantstage.com/futures-test"))
        c.add_argument("--request-id", help=("Original request key to inspect; does not send a command"
                       if name == "inspect" else "Stable idempotency key; required with --execute, optional for preview"))
        c.add_argument("--gateway-order-id", required=name == "cancel")
        if name == "inspect":
            c.add_argument("--kind", choices=("order", "cancel"), default="order")
            continue
        c.add_argument("--execute", action="store_true", help="Publish the explicitly requested TEST command(s)")
        c.add_argument("--wait-seconds", type=float, default=30.0)
        c.add_argument("--poll-seconds", type=float, default=2.0)
        if name.startswith("submit"):
            c.add_argument("--security-id", default="A2701.DCE")
            c.add_argument("--price", required=True, help="Exact decimal text, not a float")
            c.add_argument("--qty", type=int, required=True)
            c.add_argument("--side", choices=("B", "S"), default="B")
            c.add_argument("--offset", choices=("O", "C", "CT", "CY"), default="O")
        if name == "submit-cancel":
            c.add_argument("--cancel-request-id", help="Separate cancel key; required with --execute and must differ from --request-id")
    return p


def main(argv: list[str] | None = None) -> int:
    p = parser()
    args = p.parse_args(argv)
    if args.case != "inspect":
        if not 0 < args.wait_seconds <= 300 or not 0.5 <= args.poll_seconds <= 30:
            p.error("wait-seconds must be in (0, 300], poll-seconds in [0.5, 30]")
        if args.execute:
            keys = [("--request-id", args.request_id)]
            if args.case == "submit-cancel":
                keys.append(("--cancel-request-id", args.cancel_request_id))
            for option, key in keys:
                if not key:
                    example = "sdk-cancel-001" if args.case == "cancel" or option == "--cancel-request-id" else "sdk-open-001"
                    p.error(f"{args.case} --execute requires {option} (e.g. {option} {example}); no request was sent")
                if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}", key):
                    p.error(f"{option} must be 1..128 ASCII characters, start with a letter or digit, "
                            "and contain only letters, digits, _, ., :, -; no request was sent")
            if len({key for _, key in keys}) != len(keys):
                p.error("submit-cancel requires different --request-id and --cancel-request-id values; no request was sent")
        if args.case.startswith("submit") and (not 1 <= args.qty <= 10 or not re.fullmatch(r"[0-9]+(?:\.[0-9]{1,9})?", args.price)):
            p.error("Feitai demo requires 1..10 lots and a decimal price string")
    client = RelayClient(base_url=args.base_url, account_id=ACCOUNT)
    try:
        if args.case == "inspect":
            account = account_view(client)
            emit("account", account={k: account.get(k) for k in (
                "account_id", "route", "heartbeat", "execution", "capture",
                "connection_state", "connection_error", "ledger_error", "local_order_error",
                "local_orders", "local_fills", "local_order_diagnostics")})
            if args.request_id:
                lookup = client.get_futures_cancel_command if args.kind == "cancel" else client.get_futures_order_command
                result = lookup(account_id=ACCOUNT, idempotency_key=args.request_id)
                emit("request", result=result)
                gateway = result.get("gateway_order_id")
                if gateway:
                    emit("order", **order_view(account, gateway))
            if args.gateway_order_id:
                emit("order", **order_view(account, args.gateway_order_id))
            return 0
        if args.case == "cancel":
            return cancel_once(client, args, args.gateway_order_id, args.request_id)
        return submit_once(client, args)
    except (RelayError, ValueError, OSError) as exc:
        emit("stopped", error=str(exc), code=getattr(exc, "code", None),
             response=getattr(exc, "raw_response", None), request_id=args.request_id,
             cancel_request_id=getattr(args, "cancel_request_id", None),
             note="No automatic retry. Inspect the original keys; a timeout/404 does not prove non-execution.")
        return 2


if __name__ == "__main__":
    sys.exit(main())
