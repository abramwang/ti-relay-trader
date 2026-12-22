"""Verify account-scoped diagnostics; never infer a trading grant from headroom."""

from __future__ import annotations

from datetime import datetime, timedelta, timezone
from typing import Any, Mapping
import re

from .account_baseline import AccountBaselineSnapshot, _instant, _integer, _text, _version
from .errors import RelayError
from .models import Account


def check_scope(row: Any, expected: Account) -> None:
    if (not isinstance(row, Mapping) or expected.environment not in ("production", "test")
            or expected.asset_class != "securities" or row.get("asset_class") != "securities"
            or any(not _text(getattr(expected, k)) or row.get(k) != getattr(expected, k)
                   for k in ("environment", "account_id", "broker_id", "gateway_id"))):
        raise RelayError("unverified securities account", code="ACCOUNT_SCOPE_MISMATCH")


def validate_traffic(envelope: Mapping[str, Any], expected: Account, day: str,
                     baseline: AccountBaselineSnapshot | None, require_complete: bool) -> Mapping[str, Any]:
    def check(ok, code="ORDER_TRAFFIC_INVALID"):
        if not ok:
            raise RelayError("unverified account order traffic", code=code,
                             request_id=envelope.get("request_id"), raw_response=envelope)

    check(envelope.get("ok") is True)
    v = envelope.get("data")
    check_scope(v, expected)
    check(v.get("trade_date") == day and _text(v.get("counter_session_id")), "ACCOUNT_SCOPE_MISMATCH")
    check(all(_integer(v.get(k)) and v[k] > 0 for k in ("connection_generation", "policy_revision")))
    check(_integer(v.get("active_orders")))
    check(all(type(v.get(k)) is bool for k in ("paused", "complete", "publication_unknown")))
    rev, limits = v.get("revision_evidence"), v.get("limits")
    check(isinstance(rev, Mapping) and _text(rev.get("epoch")) and re.fullmatch("[0-9a-f]{32}", rev["epoch"])
          and all(_version(rev.get(k)) for k in ("account_revision", "unscoped_revision")))
    check(isinstance(limits, Mapping) and all(_integer(limits.get(k)) and 0 < limits[k] <= maximum
          for k, maximum in (("daily", 1000000), ("second", 1000), ("cancel_bp", 10000))))
    start, until, observed = (_instant(v.get("sampled_at")), _instant(v.get("valid_until")),
                              _instant(envelope.get("time")))
    now = datetime.now(timezone.utc)
    check(start and until and observed and start <= observed < until and timedelta(0) < until - start <= timedelta(seconds=1)
          and start <= now < until, "ORDER_TRAFFIC_EXPIRED")
    reasons, counts, remaining = v.get("reasons"), v.get("counts"), v.get("remaining")
    check(isinstance(reasons, list) and all(_text(reason) for reason in reasons))
    check(v["publication_unknown"] == ("publication_unknown" in reasons))
    if not v["complete"]:
        check(reasons and "counts" in v and "remaining" in v and counts is None and remaining is None)
        check(not require_complete and baseline is None, "ORDER_TRAFFIC_INCOMPLETE")
        return v
    check(not reasons and isinstance(counts, Mapping) and isinstance(remaining, Mapping))
    check(all(_integer(counts.get(k)) for k in ("orders", "cancels", "second")))
    total = counts["orders"] + counts["cancels"]
    check(counts["second"] <= total)
    daily = max(0, limits["daily"] - total)
    second = max(0, limits["second"] - counts["second"])
    ratio = max(0, counts["orders"] * limits["cancel_bp"] // 10000 - counts["cancels"])
    for key, value in (("daily", daily), ("second", second), ("cancel_ratio", ratio),
                       ("cancel_now", min(daily, second, ratio))):
        check(_integer(remaining.get(key)) and remaining[key] == value)
    if baseline is not None:
        m = baseline.manifest
        scope = m.get("scope")
        expiry = _instant(m.get("valid_until"))
        check(isinstance(scope, Mapping) and scope.get("trade_date") == day.replace("-", "")
              and all(scope.get(k) == v[k] for k in ("environment", "account_id", "broker_id", "gateway_id",
                                                     "counter_session_id", "connection_generation"))
              and m.get("revision_evidence") == rev and m.get("ledger_revision") == rev["account_revision"]
              and baseline.validity.get("status") == "current" and expiry and now < expiry
              and v["active_orders"] == 0, "ORDER_TRAFFIC_BASELINE_MISMATCH")
    return v
