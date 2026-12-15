"""Separate the current ledger row from a calculation and a particular write."""

from __future__ import annotations

from typing import Any, Mapping


LEVEL1_FALLBACK_FLAG = "meridian_level1_close_fallback"
DAILY_UNAVAILABLE_FLAG = "meridian_daily_bars_unavailable"
CANONICAL_PRICE_SOURCE = "meridian_1d_pre_close_and_close"


def same_day(value: Any, day: str) -> bool:
    digits = day.replace("-", "")
    return len(digits) == 8 and value in (digits, f"{digits[:4]}-{digits[4:6]}-{digits[6:]}")


def positive_id(value: Any) -> bool:
    return type(value) is int and value > 0


def current_nav(values: Any, day: str, account_id: str) -> Mapping[str, Any]:
    """A verified empty list is absence. Ambiguous evidence is never absence."""
    if not isinstance(values, list) or len(values) > 1:
        raise ValueError("ambiguous current NAV result")
    if not values:
        return {}
    row = values[0]
    if (not isinstance(row, Mapping) or row.get("account_id") != account_id
            or not same_day(row.get("trade_date"), day) or row.get("is_current") is not True
            or row.get("status") not in ("provisional", "finalized", "blocked")
            or not isinstance(row.get("quality_flags", []), list)
            or not positive_id(row.get("performance_nav_pk")) or not positive_id(row.get("version"))
            or not isinstance(row.get("formula_version"), str) or not row["formula_version"].strip()):
        raise ValueError("unverified current NAV identity or status")
    return row


def nav_price_source(nav: Mapping[str, Any]) -> str:
    components = nav.get("pnl_components") if isinstance(nav.get("pnl_components"), Mapping) else {}
    valuation = components.get("market_valuation") if isinstance(components.get("market_valuation"), Mapping) else {}
    return str(valuation.get("price_source") or "")


def is_canonical_nav(nav: Mapping[str, Any]) -> bool:
    flags = nav.get("quality_flags") or []
    return (nav_price_source(nav) == CANONICAL_PRICE_SOURCE and isinstance(flags, list)
            and LEVEL1_FALLBACK_FLAG not in flags and DAILY_UNAVAILABLE_FLAG not in flags)


def rebuild_receipts(report: Any, day: str, accounts: list[str]) -> dict[str, dict[str, Any]]:
    """Reject a different batch, including duplicates, before attributing any writes."""
    if (not isinstance(report, Mapping) or report.get("persist") is not True
            or not same_day(report.get("date_from"), day) or not same_day(report.get("date_to"), day)
            or not isinstance(report.get("items"), list)):
        raise ValueError("invalid single-day publication report")
    receipts: dict[str, dict[str, Any]] = {}
    for item in report["items"]:
        if not isinstance(item, Mapping) or not same_day(item.get("trade_date"), day):
            raise ValueError("invalid publication date")
        account = item.get("account_id")
        if account not in accounts or account in receipts:
            raise ValueError("duplicate or unexpected publication account")
        cost, result = item.get("cost_ledger"), item.get("economic_nav")
        if not isinstance(cost, Mapping) or not isinstance(result, Mapping):
            raise ValueError("missing publication item")
        nav = result.get("nav") or {}
        if not isinstance(nav, Mapping):
            raise ValueError("invalid publication NAV")
        if result.get("persisted") is True:
            current_nav([nav], day, account)
            if result.get("status") != nav["status"] or nav["status"] == "blocked":
                raise ValueError("inconsistent publication status")
        for part in (cost, result, nav):
            if ((part.get("account_id") and part["account_id"] != account)
                    or (part.get("trade_date") and not same_day(part["trade_date"], day))):
                raise ValueError("publication identity mismatch")
        receipts[account] = {
            "account_id": account, "trade_date": day, "cost_status": cost.get("status"),
            "cost_persisted": cost.get("persisted"), "nav_status": result.get("status"),
            "persisted": result.get("persisted"), "publication": result.get("publication"),
            "nav_pk": nav.get("performance_nav_pk"), "nav_version": nav.get("version"),
            "formula_version": nav.get("formula_version"), "price_source": nav_price_source(nav),
            "error": str(item.get("error") or ""),
        }
    if set(receipts) != set(accounts):
        raise ValueError("publication report does not cover the selected accounts")
    return receipts


def write_outcome(nav: Mapping[str, Any], receipt: Mapping[str, Any] | None) -> str:
    if receipt is None:
        return "existing" if nav else "not_requested"
    if receipt.get("error"):
        return "unknown"
    if receipt.get("persisted") is False and not receipt.get("publication"):
        return "not_written"
    if (receipt.get("persisted") is not True or receipt.get("cost_persisted") is not True
            or receipt.get("cost_status") not in ("calculated", "estimated")
            or receipt.get("publication") not in ("created", "reused")
            or not positive_id(receipt.get("nav_pk")) or not positive_id(receipt.get("nav_version"))
            or receipt["nav_pk"] != nav.get("performance_nav_pk") or receipt["nav_version"] != nav.get("version")
            or receipt.get("nav_status") != nav.get("status") or receipt.get("formula_version") != nav.get("formula_version")
            or receipt.get("price_source") != nav_price_source(nav)):
        return "unverified"
    return receipt["publication"]


def record_publications(report: dict[str, Any], accounts: list[str], current: Mapping[str, Mapping[str, Any]],
                        read_errors: Mapping[str, str], receipts: Mapping[str, Mapping[str, Any]]) -> None:
    """Account-level readback is independent of preview availability and CLI success."""
    rows = []
    details = {a["account_id"]: a["performance"] for a in report.get("accounts", []) if "performance" in a}
    for account in accounts:
        nav, receipt = current.get(account, {}), receipts.get(account)
        review = details.get(account, {})
        error = read_errors.get(account, "") if account in current else "NAV readback unavailable"
        if error:
            state = "unknown"
        elif not nav:
            state = "missing"
        else:
            state = "blocked" if nav["status"] == "blocked" else "published"
        outcome = "unknown" if error and receipt is not None else write_outcome(nav, receipt)
        if report.get("publisher_not_started"):
            outcome = "not_started"
        formula = review.get("preview_formula_version")
        mismatch = bool(nav and formula and formula != nav["formula_version"])
        row = {
            "account_id": account, "publication_status": state, "publication_error": error,
            "write_status": outcome, "write_error": receipt.get("error", "") if receipt else "",
            "cost_persisted": receipt.get("cost_persisted") if receipt else None,
            "version": nav.get("version"), "performance_nav_pk": nav.get("performance_nav_pk"),
            "nav_status": nav.get("status"), "formula_version": nav.get("formula_version"),
            "formula_mismatch": mismatch, "price_source": nav_price_source(nav),
            "canonical_price": is_canonical_nav(nav) if nav else None,
        }
        rows.append(row)
        review.update(publication_status=state, publication_error=error, write_status=outcome, official_nav=nav)
    published = [r["account_id"] for r in rows if r["publication_status"] == "published"]
    ready = set(report["performance_ready_accounts"] + report["performance_attention_accounts"])
    preview_only = [r["account_id"] for r in rows if r["publication_status"] == "missing" and r["account_id"] in ready]
    issues = [r["account_id"] for r in rows if r["publication_status"] in ("unknown", "blocked")
              or r["write_status"] in ("unknown", "unverified", "not_started") or r["formula_mismatch"]
              or (r["write_status"] == "not_written" and r["account_id"] in ready)
              or r["account_id"] in preview_only]
    report["performance_publications"] = rows
    report["performance_published_accounts"] = published
    report["performance_preview_only_accounts"] = preview_only
    report["performance_publication_issue_accounts"] = issues
    report["performance_summary"].update(published=len(published), preview_only=len(preview_only))
    review_errors = set(report.get("performance_review_error_accounts", []))
    report["publication_summary"] = {
        **{key: sum(r["publication_status"] == key for r in rows) for key in ("published", "missing", "unknown", "blocked")},
        **{key: sum(r["write_status"] == key for r in rows)
           for key in ("created", "reused", "existing", "unverified", "not_started")},
        "write_unknown": sum(r["write_status"] == "unknown" for r in rows),
        "review_errors": len(review_errors),
        "business_blocked": len(set(report["performance_blocked_accounts"]) - review_errors),
        "canonical_price": sum(r["canonical_price"] is True and r["publication_status"] == "published" for r in rows),
    }
