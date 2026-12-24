"""Account-managed orders and explicit serial conditions, not execution evidence."""

from __future__ import annotations

import math
import re
from decimal import Decimal, InvalidOperation
from typing import Any, Iterable, Mapping

from .errors import RelayCommandOutcomeUnknownError
from .models import CommandReceipt
from .position_baseline import canonical_date

CAPABILITIES = ("orders.conditional_submit.v1", "orders.intent_lookup.v1")
ACCOUNT_CAPABILITIES = ("orders.account_submit.v1", "orders.intent_lookup.v1", "orders.cancel_intent_lookup.v1")
ENVIRONMENT_HEADER = "X-Relay-Expected-Environment"
_STREAM_ENV = {"test": "test", "production": "prod"}


def conditional_environment(expected: str | None) -> str:
    # Calls written for the simulation-only SDK never opt into production.
    if expected is None:
        return "test"
    if not isinstance(expected, str) or expected not in _STREAM_ENV:
        raise ValueError("expected_environment must be test or production")
    return expected


def check_key(value: Any) -> None:
    if not isinstance(value, str) or not re.fullmatch(r"[A-Za-z0-9_-][A-Za-z0-9_.:-]{0,127}", value):
        raise ValueError("explicit, stable account, order, basket and idempotency identities required")


def _positive(value: Any) -> bool:
    return type(value) is int and value > 0


def _version(value: Any) -> bool:
    return isinstance(value, str) and bool(re.fullmatch(r"[1-9][0-9]{0,18}", value))


def check_submit_command_id(value: Any) -> None:
    if not _version(value):
        raise ValueError("original Relay submit command_id required")


def account_series(orders: Iterable[Mapping[str, Any]], account: str) -> list[dict[str, Any]]:
    """Freeze all child identities before the first network call. No aggregate command."""
    check_key(account)
    keys, gateways = set(), set()
    items: list[dict[str, Any]] = []
    optional = ("strategy_type", "strategy_id", "basket_id", "parent_order_id", "t0_order_group_id")
    allowed = {"account_id", "client_order_id", "gateway_order_id", "idempotency_key", "trade_date",
               "trade_side", "side", "business_type", "offset_type", "symbol", "exchange", "qty", "price", *optional}
    for child in orders:
        if not isinstance(child, Mapping) or set(child) - allowed:
            raise ValueError("expected only unconditioned single-order fields")
        item = dict(child)
        if item.setdefault("account_id", account) != account:
            raise ValueError("every child must belong to the selected account")
        gateway, key = item.get("gateway_order_id"), item.get("idempotency_key")
        check_key(gateway)
        check_key(key)
        if key in keys or gateway in gateways:
            raise ValueError("duplicate child identity")
        keys.add(key)
        gateways.add(gateway)
        check_key(item.setdefault("client_order_id", gateway))
        day = item.get("trade_date")
        if not day or canonical_date(day) != day or (items and items[0]["trade_date"] != day):
            raise ValueError("one explicit YYYY-MM-DD trade_date required")
        if "side" in item:
            if "trade_side" in item:
                raise ValueError("specify only one side")
            item["trade_side"] = item.pop("side")
        price = item.get("price")
        if (item.get("trade_side") not in ("B", "S") or not _positive(item.get("qty"))
                or type(price) not in (int, float) or not math.isfinite(price) or price <= 0
                or not isinstance(item.get("symbol"), str) or not re.fullmatch("[0-9]{6}", item["symbol"])
                or item.get("exchange") not in ("SH", "SZ") or item.setdefault("business_type", "S") != "S"
                or item.setdefault("offset_type", "C") not in ("O", "C")):
            raise ValueError("invalid securities order")
        for field in optional:
            if item.setdefault(field, None) is not None:
                check_key(item[field])
        items.append(item)
    if not items:
        raise ValueError("empty order sequence")
    return items


def cancel_publication(data: Mapping[str, Any], *, account: str, key: str, cancel_id: str,
                       gateway_order_id: str, trade_date: str, submit_command_id: str,
                       expected_environment: str) -> CommandReceipt:
    order = data.get("order")
    stream_id = data.get("stream_id")
    message = data.get("message_id")
    if not (data.get("action") == "order.cancel" and data.get("account_id") == account
            and data.get("cancel_id") == cancel_id and data.get("idempotency_key") == key
            and data.get("publication") == "published" and data.get("replayed") is True
            and data.get("submit_command_id") == submit_command_id and _version(submit_command_id)
            and _version(data.get("command_id")) and int(data["command_id"]) > int(submit_command_id)
            and isinstance(message, str) and message.strip() and message not in (cancel_id, submit_command_id)
            and isinstance(data.get("request_id"), str) and data["request_id"].strip()
            and data.get("stream_key") == f"relay:{_STREAM_ENV[expected_environment]}:v1:huaxin:{account}:cmd.trade"
            and isinstance(stream_id, str) and stream_id != "0-0"
            and re.fullmatch(r"(?:0|[1-9][0-9]{0,19})-(?:0|[1-9][0-9]{0,19})", stream_id)
            and all(int(part) < 2**64 for part in stream_id.split("-"))
            and isinstance(order, Mapping) and order.get("account_id") == account
            and order.get("gateway_order_id") == gateway_order_id and order.get("trade_date") == trade_date):
        raise RelayCommandOutcomeUnknownError(
            "unverified cancel publication; reconcile the original attempt without resending",
            code="CANCEL_PUBLICATION_INVALID", raw_response=data,
        )
    return CommandReceipt.from_dict(data)


def validate_condition(value: Mapping[str, Any]) -> dict[str, Any]:
    fields = {"baseline_id", "ledger_revision", "policy_revision", "fee_rule_id", "fee_rule_version"}
    if not isinstance(value, Mapping) or set(value) - {"parent_command_id"} != fields:
        raise ValueError("invalid conditional fields")
    check_key(value["baseline_id"])
    if (not _version(value["ledger_revision"]) or not _positive(value["policy_revision"])
            or not _positive(value["fee_rule_version"]) or not isinstance(value["fee_rule_id"], str)
            or not value["fee_rule_id"].strip()
            or value.get("parent_command_id") is not None and not _version(value["parent_command_id"])):
        raise ValueError("invalid conditional revisions, fee or predecessor")
    return {k: v for k, v in value.items() if v is not None}


def conditional_receipt(data: Mapping[str, Any], account: str, key: str,
                        submitted: Mapping[str, Any] | None = None, *, expected_environment: str) -> CommandReceipt:
    def require(ok: Any) -> None:
        if not ok:
            raise RelayCommandOutcomeUnknownError(
                "unverified conditional receipt; reconcile the original key without resubmitting",
                code="CONDITIONAL_RECEIPT_INVALID", raw_response=data,
            )

    require(data.get("account_id") == account and data.get("idempotency_key") == key
            and data.get("action") == "order.submit" and data.get("acceptance") == "accepted"
            and data.get("stream_key") == f"relay:{_STREAM_ENV[expected_environment]}:v1:huaxin:{account}:cmd.trade"
            and _version(data.get("command_id")) and isinstance(data.get("message_id"), str)
            and data["message_id"] and isinstance(data.get("replayed"), bool)
            and _positive(data.get("connection_generation")) and data.get("counter_session_id"))
    order, reservation = data.get("order"), data.get("reservation")
    managed = data.get("account_managed", False)
    require(type(managed) is bool)
    require(isinstance(order, Mapping) and isinstance(reservation, Mapping)
            and order.get("account_id") == account and order.get("idempotency_key") == key
            and order.get("trade_side") in ("B", "S") and _positive(order.get("qty"))
            and order.get("gateway_order_id") and (managed or order.get("basket_id")))
    try:
        condition = validate_condition(data.get("condition"))
        amount = Decimal(reservation["amount"])
        fee = Decimal(reservation["estimated_fee"])
    except (KeyError, TypeError, ValueError, InvalidOperation):
        require(False)
    require(amount.is_finite() and amount > 0 and fee.is_finite() and fee >= 0
            and data.get("revision_before") == condition["ledger_revision"]
            and _version(data.get("revision_after"))
            and int(data["revision_after"]) > int(data["revision_before"]))
    if submitted is not None:
        require(managed == ("condition" not in submitted)
                and (managed or condition == submitted["condition"]) and
                all(order.get(k) == v for k, v in submitted.items() if k != "condition"))
    require(not managed or "parent_command_id" not in condition)
    filled, state = data.get("cum_filled_qty"), reservation.get("state")
    pub = data.get("publication")
    require(pub in ("published", "registered_not_dispatched", "dispatch_unknown")
            and state in ("held", "released", "unresolved") and (pub == "published" or state == "unresolved")
            and (bool(data.get("stream_id")) == (pub == "published"))
            and reservation.get("id") == "sr-" + data["command_id"]
            and reservation.get("resource") == ("cash" if order["trade_side"] == "B" else "sellable_qty")
            and (order["trade_side"] == "B" or amount == order["qty"])
            and type(filled) is int and 0 <= filled <= order["qty"]
            and reservation.get("remaining_qty") == (0 if state == "released" else order["qty"] - filled)
            and (state != "released" or data.get("order_status") in ("filled", "cancelled", "rejected")))
    observed = dict(order, order_qty=order["qty"], limit_price=order.get("price"),
                    status=data.get("order_status"), cum_filled_qty=filled,
                    is_terminal=state == "released", leaves_qty=reservation["remaining_qty"])
    return CommandReceipt.from_dict(dict(data, order=observed))
