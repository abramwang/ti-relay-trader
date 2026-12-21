"""Shared implementation for relay trading-day jobs."""

from __future__ import annotations

import argparse
import json
import math
import os
import re
import sys
import time
from copy import copy
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any, Callable, Iterable, Mapping
from urllib import parse, request

try:
    from zoneinfo import ZoneInfo
except ImportError:  # pragma: no cover - Python 3.8 fallback.
    ZoneInfo = None  # type: ignore[assignment]

try:
    from relay_sdk import RelayClient
except ModuleNotFoundError:  # pragma: no cover - convenience for repo-local cron.
    REPO_ROOT = Path(__file__).resolve().parents[3]
    sys.path.insert(0, str(REPO_ROOT / "sdk" / "python"))
    from relay_sdk import RelayClient

from .alerts import dispatch_daily_job_alert
from .performance_evidence import current_nav, rebuild_receipts, record_publications, same_day


TIMEZONE_NAME = "Asia/Shanghai"
DEFAULT_BASE_URL = "http://relay-trader.quantstage.com"
DEFAULT_MERIDIAN_BASE_URL = "http://meridian-data.quantstage.com"
MAX_ACTIVITY_PAGE_SIZE = 500
DEFAULT_QUERY_LIMIT = MAX_ACTIVITY_PAGE_SIZE
DEFAULT_REFRESH_TIMEOUT_SECONDS = 60.0
DEFAULT_REFRESH_POLL_SECONDS = 1.0
DEFAULT_TRANSIENT_QUERY_RETRY_SECONDS = 5.0
DEFAULT_SETTLEMENT_TIMEOUT_SECONDS = 60.0
DEFAULT_DEPENDENCY_READY_TIMEOUT_SECONDS = 60.0
DEFAULT_DEPENDENCY_RETRY_SECONDS = 3.0
FRESHNESS_CHECK_STEPS = {"asset", "positions"}
REQUIRED_JOB_DEPENDENCIES = ("database", "redis", "order_service", "market", "event_stream")
BROKER_CAPTURE_DEPENDENCIES = ("database", "redis", "order_service", "event_stream")


def business_timezone() -> timezone:
    if ZoneInfo is not None:
        return ZoneInfo(TIMEZONE_NAME)  # type: ignore[return-value]
    return timezone(timedelta(hours=8), TIMEZONE_NAME)


BUSINESS_TZ = business_timezone()


@dataclass(frozen=True)
class TradingDayInfo:
    requested_date: str
    target_trade_date: str
    is_trading_day: bool
    source: str
    raw: Mapping[str, Any]

    def to_dict(self) -> dict[str, Any]:
        return {
            "requested_date": self.requested_date,
            "target_trade_date": self.target_trade_date,
            "is_trading_day": self.is_trading_day,
            "source": self.source,
            "raw": dict(self.raw),
        }


@dataclass(frozen=True)
class JobOptions:
    job_name: str
    base_url: str = DEFAULT_BASE_URL
    meridian_base_url: str = DEFAULT_MERIDIAN_BASE_URL
    account_ids: tuple[str, ...] = ()
    target_date: str = ""
    timeout: float = 10.0
    dependency_ready_timeout_seconds: float = 0.0
    dependency_retry_seconds: float = DEFAULT_DEPENDENCY_RETRY_SECONDS
    settlement_timeout_seconds: float = DEFAULT_SETTLEMENT_TIMEOUT_SECONDS
    snapshot_captured_at: str = ""
    snapshot_only: bool = False
    refresh_wait_seconds: float = 1.0
    refresh_timeout_seconds: float = DEFAULT_REFRESH_TIMEOUT_SECONDS
    refresh_poll_seconds: float = DEFAULT_REFRESH_POLL_SECONDS
    transient_query_retry_seconds: float = DEFAULT_TRANSIENT_QUERY_RETRY_SECONDS
    query_limit: int = DEFAULT_QUERY_LIMIT
    dry_run: bool = False
    skip_refresh: bool = False
    persist: bool = False
    trigger: str = "manual"
    watermark_retry_until: str = "19:10"
    allow_non_trading_day: bool = False
    skip_trading_day_check: bool = False
    output: str = ""
    indent: int = 2
    check_job_scope: bool = False
    publication_report: str = ""
    publication_failed: bool = False
    publication_blocked: bool = False
    publisher_sha256: str = ""
    post_close_report: str = ""
    preview_timeout_seconds: float | None = None


def parse_args(job_name: str, description: str) -> JobOptions:
    parser = argparse.ArgumentParser(description=description)
    parser.add_argument("--base-url", default=os.getenv("RELAY_BASE_URL", DEFAULT_BASE_URL), help="relay 9092 base URL")
    parser.add_argument(
        "--meridian-base-url",
        default=os.getenv("MERIDIAN_BASE_URL", DEFAULT_MERIDIAN_BASE_URL),
        help="Meridian data service base URL",
    )
    parser.add_argument("--account-id", action="append", default=[], help="account id to process; can be repeated")
    parser.add_argument("--target-date", default="", help="business date in YYYYMMDD or YYYY-MM-DD; defaults to today in Asia/Shanghai")
    parser.add_argument("--timeout", type=float, default=10.0, help="HTTP timeout in seconds")
    if job_name in ("performance_daily", "performance_canonical"):
        parser.add_argument("--preview-timeout-seconds", type=float,
                            help="HTTP timeout only for cost/NAV previews (default: --timeout)")
    parser.add_argument(
        "--dependency-ready-timeout-seconds",
        type=float,
        default=float(
            os.getenv(
                "RELAY_JOB_DEPENDENCY_READY_TIMEOUT_SECONDS",
                str(DEFAULT_DEPENDENCY_READY_TIMEOUT_SECONDS),
            )
        ),
        help="maximum seconds to wait for required relay dependencies to become healthy",
    )
    parser.add_argument(
        "--dependency-retry-seconds",
        type=float,
        default=float(os.getenv("RELAY_JOB_DEPENDENCY_RETRY_SECONDS", str(DEFAULT_DEPENDENCY_RETRY_SECONDS))),
        help="seconds between required dependency health checks",
    )
    parser.add_argument(
        "--settlement-timeout-seconds",
        type=float,
        default=float(os.getenv("RELAY_SETTLEMENT_HTTP_TIMEOUT_SECONDS", str(DEFAULT_SETTLEMENT_TIMEOUT_SECONDS))),
        help="HTTP timeout for the multi-account settlement snapshot request",
    )
    parser.add_argument(
        "--snapshot-captured-at",
        default="",
        help="optional RFC3339 business timestamp used when recovering a previously captured snapshot",
    )
    parser.add_argument(
        "--snapshot-only",
        action="store_true",
        help="recovery mode: persist source asset/positions only; requires --snapshot-captured-at",
    )
    parser.add_argument("--refresh-wait-seconds", type=float, default=1.0, help="seconds to wait after publishing refresh commands")
    parser.add_argument(
        "--refresh-timeout-seconds",
        type=float,
        default=float(os.getenv("RELAY_REFRESH_TIMEOUT_SECONDS", str(DEFAULT_REFRESH_TIMEOUT_SECONDS))),
        help="maximum seconds to wait for successful query terminals and refreshed asset/positions",
    )
    parser.add_argument(
        "--refresh-poll-seconds",
        type=float,
        default=DEFAULT_REFRESH_POLL_SECONDS,
        help="local ledger polling interval while waiting for refreshed asset/positions",
    )
    parser.add_argument(
        "--transient-query-retry-seconds",
        type=float,
        default=float(
            os.getenv(
                "RELAY_TRANSIENT_QUERY_RETRY_SECONDS",
                str(DEFAULT_TRANSIENT_QUERY_RETRY_SECONDS),
            )
        ),
        help="seconds between retries after an explicitly retryable OC query failure",
    )
    parser.add_argument("--query-limit", type=int, default=DEFAULT_QUERY_LIMIT, help="orders/fills page size (maximum 500)")
    parser.add_argument("--dry-run", action="store_true", help="do not publish refresh commands")
    parser.add_argument("--skip-refresh", action="store_true", help="skip refresh commands and only query local ledger")
    parser.add_argument("--persist", action="store_true", help="persist the final report through relay POST /v1/jobs/runs")
    parser.add_argument("--check-job-scope", action="store_true",
                        help="only verify grouped securities selection and dependencies; never execute the job")
    if job_name == "performance_daily":
        publication = parser.add_mutually_exclusive_group()
        publication.add_argument("--publication-report", default="", help="single-day relayctl receipt for ledger comparison")
        publication.add_argument("--publication-failed", action="store_true", help="review ledger after publisher failure")
        publication.add_argument("--publication-blocked", action="store_true", help="publisher release check failed before launch")
        parser.add_argument("--publisher-sha256", default="", help="verified relayctl digest for this publication")
    if job_name == "performance_canonical":
        parser.add_argument("--post-close-report", default="", help="same-day performance_daily evidence for scheduled polls")
    parser.add_argument("--trigger", default="manual", help="job trigger label persisted with --persist, for example cron or manual")
    parser.add_argument(
        "--watermark-retry-until",
        default=os.getenv("RELAY_CANONICAL_WATERMARK_RETRY_UNTIL", "19:10"),
        help="Asia/Shanghai HH:MM deadline for canonical Meridian watermark polling",
    )
    parser.add_argument("--allow-non-trading-day", action="store_true", help="run account flow even when target date is not a trading day")
    parser.add_argument("--skip-trading-day-check", action="store_true", help="do not call Meridian trading-day endpoint")
    parser.add_argument("--output", default="", help="optional JSON report path")
    parser.add_argument("--indent", type=int, default=2, help="JSON indentation; use 0 for compact output")
    args = parser.parse_args()
    if not math.isfinite(args.timeout) or args.timeout <= 0:
        parser.error("--timeout must be finite and positive")
    preview_timeout = getattr(args, "preview_timeout_seconds", None)
    if preview_timeout is not None and (not math.isfinite(preview_timeout) or preview_timeout <= 0):
        parser.error("--preview-timeout-seconds must be finite and positive")
    if getattr(args, "post_close_report", "") and args.trigger != "meridian_watermark_poll":
        parser.error("--post-close-report is only for scheduled watermark polls")
    if (job_name == "performance_canonical" and args.trigger == "meridian_watermark_poll"
            and not args.check_job_scope and not args.post_close_report):
        parser.error("scheduled watermark polls require --post-close-report")
    account_ids = tuple(_split_account_ids(args.account_id or os.getenv("RELAY_ACCOUNT_ID", "")))
    if args.check_job_scope and (args.persist or args.snapshot_only or len(set(account_ids)) != len(account_ids)):
        parser.error("--check-job-scope requires distinct accounts and cannot persist or capture snapshots")
    return JobOptions(
        job_name=job_name,
        base_url=args.base_url,
        meridian_base_url=args.meridian_base_url,
        account_ids=account_ids,
        target_date=normalize_trade_date(args.target_date),
        timeout=args.timeout,
        preview_timeout_seconds=preview_timeout,
        dependency_ready_timeout_seconds=max(args.dependency_ready_timeout_seconds, 0.0),
        dependency_retry_seconds=max(args.dependency_retry_seconds, 0.1),
        settlement_timeout_seconds=max(args.settlement_timeout_seconds, args.timeout, 0.1),
        snapshot_captured_at=args.snapshot_captured_at.strip(),
        snapshot_only=args.snapshot_only,
        refresh_wait_seconds=max(args.refresh_wait_seconds, 0.0),
        refresh_timeout_seconds=max(args.refresh_timeout_seconds, 0.0),
        refresh_poll_seconds=max(args.refresh_poll_seconds, 0.05),
        transient_query_retry_seconds=max(args.transient_query_retry_seconds, 0.1),
        query_limit=max(args.query_limit, 1),
        dry_run=args.dry_run,
        skip_refresh=args.skip_refresh,
        persist=args.persist,
        trigger=args.trigger,
        watermark_retry_until=args.watermark_retry_until.strip(),
        allow_non_trading_day=args.allow_non_trading_day,
        skip_trading_day_check=args.skip_trading_day_check,
        output=args.output,
        indent=max(args.indent, 0),
        check_job_scope=args.check_job_scope,
        publication_report=getattr(args, "publication_report", ""),
        publication_failed=getattr(args, "publication_failed", False),
        publication_blocked=getattr(args, "publication_blocked", False),
        publisher_sha256=getattr(args, "publisher_sha256", ""),
        post_close_report=getattr(args, "post_close_report", ""),
    )


def run_pre_open_init(options: JobOptions, *, client: Any | None = None, trading_day: TradingDayInfo | None = None) -> dict[str, Any]:
    return run_daily_job(
        options,
        client=client,
        trading_day=trading_day,
        phase="pre_open_init",
        refresh_steps=("orders", "fills", "asset", "positions"),
        check_non_terminal_orders=True,
        settle_snapshots=True,
        snapshot_type="open",
        snapshot_report_key="open_snapshot",
    )


def run_post_close_settlement(options: JobOptions, *, client: Any | None = None, trading_day: TradingDayInfo | None = None) -> dict[str, Any]:
    return run_daily_job(
        options,
        client=client,
        trading_day=trading_day,
        phase="post_close_settlement",
        refresh_steps=(),
        check_non_terminal_orders=True,
        settle_snapshots=True,
        snapshot_type="close",
        input_snapshot_type="broker_close",
        snapshot_report_key="settlement_snapshot",
    )


def run_post_close_capture(options: JobOptions, *, client: Any | None = None, trading_day: TradingDayInfo | None = None) -> dict[str, Any]:
    requested_date = options.target_date or today_trade_date()
    capture_day = trading_day or TradingDayInfo(
        requested_date=requested_date,
        target_trade_date=requested_date,
        is_trading_day=True,
        source="broker_capture_date",
        raw={},
    )
    return run_daily_job(
        options,
        client=client,
        trading_day=capture_day,
        phase="post_close_capture",
        refresh_steps=("asset", "positions", "orders", "fills", "fees"),
        check_non_terminal_orders=True,
        settle_snapshots=True,
        snapshot_type="broker_close",
        snapshot_report_key="broker_close_snapshot",
        required_dependencies=BROKER_CAPTURE_DEPENDENCIES,
        use_status_trading_day_hint=True,
        raw_ledger_reads=True,
    )


def read_performance_nav(client: Any, account_id: str, day: str, **scope: Any) -> tuple[Mapping[str, Any], str]:
    def read() -> Mapping[str, Any]:
        return current_nav(client.list_economic_nav(account_id=account_id, trade_date=day, **scope), day, account_id)

    row, result = capture_call("list_economic_nav", read, include_result=False)
    return row or {}, str(result.get("error") or "")


def run_daily_performance(options: JobOptions, *, client: Any | None = None, trading_day: TradingDayInfo | None = None) -> dict[str, Any]:
    relay_client = client or RelayClient(options.base_url, timeout=options.timeout, trust_env=False)
    report = run_daily_job(
        options,
        client=relay_client,
        trading_day=trading_day,
        phase="performance_daily",
        refresh_steps=(),
        check_non_terminal_orders=True,
    )
    if report.get("skipped") or not report.get("accounts"):
        return report

    ready_accounts: list[str] = []
    attention_accounts: list[str] = []
    blocked_accounts: list[str] = []
    not_applicable_accounts: list[str] = []
    current: dict[str, Mapping[str, Any]] = {}
    read_errors: dict[str, str] = {}
    target_trade_date = report["trading_day"]["target_trade_date"]
    selected = report["selected_account_ids"]
    receipts = {}
    if options.publication_blocked:
        report["publisher_not_started"] = True
        report["ok"] = False
        report["errors"].append("performance publisher not started; check approved relayctl release")
    elif options.publication_failed:
        receipts = {account: {"error": "publisher failed"} for account in selected}
        report["ok"] = False
        report["errors"].append("publication failed; write outcome unknown")
    elif options.publication_report:
        try:
            payload = json.loads(Path(options.publication_report).read_text(encoding="utf-8"))
            receipts = rebuild_receipts(payload, target_trade_date, selected)
            if options.publisher_sha256:
                if not re.fullmatch("[0-9a-f]{64}", options.publisher_sha256):
                    raise ValueError("invalid publisher digest")
                report["relayctl_sha256"] = options.publisher_sha256
        except (OSError, ValueError):
            receipts = {account: {"error": "invalid receipt"} for account in selected}
            report["ok"] = False
            report["errors"].append("publication receipt unavailable or wrong batch")
    # Keep the same opener and credentials without changing other requests on this client.
    preview_client = relay_client
    if options.preview_timeout_seconds is not None and isinstance(relay_client, RelayClient):
        preview_client = copy(relay_client)
        preview_client.timeout = options.preview_timeout_seconds
    for account_report in report["accounts"]:
        account_id = str(account_report["account_id"])
        started = time.monotonic_ns()
        cost_value, cost_report = capture_call(
            "preview_cost_ledger",
            preview_client.preview_cost_ledger,
            account_id=account_id,
            trade_date=target_trade_date,
            include_result=False,
        )
        cost_finished = time.monotonic_ns()
        nav_value, nav_report = capture_call(
            "preview_economic_nav",
            preview_client.preview_economic_nav,
            account_id=account_id,
            trade_date=target_trade_date,
            include_result=False,
        )
        nav_finished = time.monotonic_ns()
        cost = result_to_jsonable(cost_value) if cost_value is not None else {}
        nav = result_to_jsonable(nav_value) if nav_value is not None else {}
        cost_status = str(cost.get("status") or "error" if isinstance(cost, Mapping) else "error")
        nav_status = str(nav.get("status") or "error" if isinstance(nav, Mapping) else "error")
        flags = sorted(
            {
                str(flag)
                for value in (cost, nav)
                if isinstance(value, Mapping)
                for flag in value.get("quality_flags") or []
            }
        )
        errors = [
            item["error"]
            for item in (cost_report, nav_report)
            if item.get("error")
        ]
        fee_incomplete = any(
            flag in {
                "net_performance_fee_incomplete",
                "net_performance_fee_estimated",
                "order_fee_day_incomplete",
                "missing_fee_rule",
                "missing_repo_fee",
            }
            for flag in flags
        )
        for name, item, value, allowed in (
            ("cost", cost, cost_status, ("calculated", "estimated", "blocked")),
            ("NAV", nav, nav_status, ("provisional", "finalized", "blocked")),
        ):
            if (not isinstance(item, Mapping) or item.get("account_id") != account_id
                    or not same_day(item.get("trade_date"), target_trade_date) or value not in allowed):
                errors.append(f"{name} preview unavailable or mismatched")
        empty_candidate = (
            not errors and cost_status != "blocked" and nav_status == "blocked"
            and "empty_clean_start_continuation" in flags and "missing_positive_economic_nav" in flags
        )
        reason = ""
        if empty_candidate and not fee_incomplete and empty_account_proven(account_report, cost, nav, target_trade_date):
            status = "not_applicable"
            reason = "empty_account_without_performance_baseline"
            not_applicable_accounts.append(account_id)
        elif errors or cost_status == "blocked" or nav_status == "blocked":
            status = "blocked"
            if empty_candidate:
                reason = "empty_account_unproven"
            blocked_accounts.append(account_id)
        elif fee_incomplete:
            status = "attention"
            attention_accounts.append(account_id)
        else:
            status = "ready"
            ready_accounts.append(account_id)

        current[account_id], read_errors[account_id] = read_performance_nav(relay_client, account_id, target_trade_date)
        formula_version = ""
        if isinstance(nav, Mapping):
            nested_nav = nav.get("nav") if isinstance(nav.get("nav"), Mapping) else {}
            formula_version = str(nav.get("formula_version") or nested_nav.get("formula_version") or "")
        account_report["performance"] = {
            "status": status,
            "cost_ledger_status": cost_status,
            "economic_nav_status": nav_status,
            "preview_timing": {
                "http_timeout_seconds": getattr(preview_client, "timeout", None),
                "cost_ledger_ms": (cost_finished - started) // 1_000_000,
                "economic_nav_ms": (nav_finished - cost_finished) // 1_000_000,
            },
            "fee_complete": not fee_incomplete if not errors else None,
            "quality_flags": flags,
            "errors": errors,
            "reason": reason,
            "preview_formula_version": formula_version,
            "cost_ledger": performance_calculation_summary(cost, include_positions=True),
            "economic_nav": performance_calculation_summary(nav),
        }

    report["performance_summary"] = {
        "accounts": len(report["accounts"]),
        "ready": len(ready_accounts),
        "attention": len(attention_accounts),
        "blocked": len(blocked_accounts),
        "not_applicable": len(not_applicable_accounts),
    }
    report["performance_ready_accounts"] = ready_accounts
    report["performance_attention_accounts"] = attention_accounts
    report["performance_blocked_accounts"] = blocked_accounts
    report["performance_review_error_accounts"] = [
        account["account_id"] for account in report["accounts"] if account["performance"]["errors"]
    ]
    report["performance_not_applicable_accounts"] = not_applicable_accounts
    record_publications(report, selected, current, read_errors, receipts)
    if attention_accounts or blocked_accounts:
        report.setdefault("warnings", []).append(
            "daily performance has account-level attention or blocked results"
        )
    if report["performance_preview_only_accounts"]:
        report.setdefault("warnings", []).append(
            "daily performance has publishable previews without an official NAV row"
        )
    return finish_report(report)


def empty_account_proven(
    account_report: Mapping[str, Any],
    cost: Mapping[str, Any],
    nav: Mapping[str, Any],
    trade_date: str,
) -> bool:
    """A missing NAV is exempt only with positive evidence of zero activity."""
    snapshot = account_report["snapshot"]
    if account_report.get("errors") or any(
        snapshot.get(key) != "ledger_pages_complete" for key in ("positions_scope", "orders_scope", "fills_scope")
    ):
        return False
    account = account_report["account_id"]
    amounts = nav.get("nav")
    if (snapshot["asset"].get("account_id") != account or not isinstance(amounts, Mapping)
            or amounts.get("account_id") != account or not same_day(amounts.get("trade_date"), trade_date)):
        return False
    groups = (
        (snapshot, ("positions_count", "orders_count", "fills_count")),
        (snapshot["asset"], ("net_asset", "cash_available", "cash_total", "market_value", "reverse_repo_receivable")),
        (cost.get("summary"), ("open_quantity", "buy_quantity", "sell_quantity", "close_quantity",
                               "t0_buy_quantity", "t0_redemption_quantity")),
        (amounts, ("open_economic_nav", "close_economic_nav")),
        (nav.get("cash_flows"), ("external_flow_count", "settlement_count", "income_expense_count",
                                 "internal_flow_count", "external_net_flow", "settlement_adjustment",
                                 "income_expense", "internal_transfer")),
        (nav.get("reverse_repo"), ("orders", "receivable")),
        (nav.get("etf_settlement"), ("receipt_count",)),
    )
    for group, keys in groups:
        if not isinstance(group, Mapping):
            return False
        if any(type(group.get(key)) not in (int, float) or group[key] != 0 for key in keys):
            return False
    return True


def performance_calculation_summary(value: Any, *, include_positions: bool = False) -> dict[str, Any]:
    if not isinstance(value, Mapping):
        return {}
    fields = (
        "account_id",
        "trade_date",
        "status",
        "formula_version",
        "persisted",
        "opening_source",
        "summary",
        "nav",
        "reconciliation",
        "daily_performance",
        "cash_flows",
        "etf_settlement",
        "reverse_repo",
        "valuation",
        "quality_flags",
        "calculated_at",
    )
    result = {field: result_to_jsonable(value[field]) for field in fields if field in value}
    if include_positions:
        positions = value.get("positions")
        result["positions_count"] = len(positions) if isinstance(positions, list) else 0
    return result


def run_daily_job(
    options: JobOptions,
    *,
    client: Any | None,
    trading_day: TradingDayInfo | None,
    phase: str,
    refresh_steps: tuple[str, ...],
    check_non_terminal_orders: bool,
    settle_snapshots: bool = False,
    snapshot_type: str = "close",
    input_snapshot_type: str = "",
    snapshot_report_key: str = "settlement_snapshot",
    required_dependencies: tuple[str, ...] = REQUIRED_JOB_DEPENDENCIES,
    use_status_trading_day_hint: bool = False,
    raw_ledger_reads: bool = False,
) -> dict[str, Any]:
    started_at = now_iso()
    relay_client = client or RelayClient(options.base_url, timeout=options.timeout, trust_env=False)
    requested_date = options.target_date or today_trade_date()
    report: dict[str, Any] = {
        "ok": True,
        "job": phase,
        "timezone": TIMEZONE_NAME,
        "base_url": options.base_url,
        "started_at": started_at,
        "finished_at": "",
        "dry_run": options.dry_run,
        "skip_refresh": options.skip_refresh,
        "skipped": False,
        "errors": [],
    }

    if trading_day is None:
        trading_day_value, trading_day_report = capture_call(
            "resolve_trading_day",
            resolve_trading_day,
            options,
            requested_date,
        )
        report["trading_day_query"] = trading_day_report
        if trading_day_report.get("error") or not isinstance(trading_day_value, TradingDayInfo):
            report["trading_day"] = {
                "requested_date": requested_date,
                "target_trade_date": requested_date,
                "is_trading_day": None,
                "source": "unavailable",
                "raw": {},
            }
            report["ok"] = False
            report["errors"].append(
                trading_day_report.get("error", "resolve_trading_day: invalid trading-day result")
            )
            return finish_report(report)
        trading_day = trading_day_value
    report["trading_day"] = trading_day.to_dict()
    if not trading_day.is_trading_day and not options.allow_non_trading_day:
        report["skipped"] = True
        report["skip_reason"] = "target date is not an A-share trading day"
        return finish_report(report)

    status_value, status_report, dependency_wait = wait_for_daily_job_dependencies(
        relay_client,
        options,
        required_dependencies=required_dependencies,
    )
    report["status"] = status_report
    report["dependency_wait"] = dependency_wait
    if status_report.get("error"):
        report["ok"] = False
        report["errors"].append(status_report["error"])
        return finish_report(report)
    status_error = daily_job_status_error(status_value, required_dependencies=required_dependencies)
    if status_error:
        report["ok"] = False
        report["errors"].append(status_error)
        return finish_report(report)
    if isinstance(status_value, Mapping) and status_value.get("status") == "degraded":
        report.setdefault("warnings", []).append(
            "relay status is degraded, but all daily-job dependencies are healthy"
        )
    if dependency_wait["attempts"] > 1:
        report.setdefault("warnings", []).append(
            f"relay required dependencies recovered after {dependency_wait['attempts']} checks"
        )

    if use_status_trading_day_hint and not options.allow_non_trading_day and isinstance(status_value, Mapping):
        status_trading_day = status_value.get("trading_day")
        if isinstance(status_trading_day, Mapping) and status_trading_day.get("is_trading_day") is False:
            report["trading_day"] = {
                **report["trading_day"],
                "is_trading_day": False,
                "source": "relay_status_meridian_hint",
                "raw": result_to_jsonable(status_trading_day),
            }
            report["skipped"] = True
            report["skip_reason"] = "relay status identifies target date as a non-trading day"
            return finish_report(report)

    accounts = list_job_accounts(
        relay_client, options, report, performance=phase == "performance_daily", status=status_value,
    )
    if not accounts:
        return finish_report(report)
    account_reports = [
        start_account_flow(
            relay_client,
            account_id,
            options=options,
            refresh_steps=refresh_steps,
        )
        for account_id in accounts
    ]
    wait_for_refreshed_ledgers(
        relay_client,
        account_reports,
        steps=refresh_steps,
        options=options,
        raw_ledger_reads=raw_ledger_reads,
    )
    for account_report in account_reports:
        complete_account_flow(
            relay_client,
            account_report,
            trade_date=trading_day.target_trade_date,
            query_limit=options.query_limit,
            check_non_terminal_orders=check_non_terminal_orders,
            include_fees="fees" in refresh_steps,
            raw_ledger_reads=raw_ledger_reads,
        )

    report["accounts"] = account_reports
    account_errors: list[dict[str, Any]] = []
    snapshot_blocked_accounts: list[str] = []
    for account_report in account_reports:
        account_id = str(account_report["account_id"])
        if account_report.get("errors"):
            account_errors.append({"account_id": account_id, "errors": list(account_report["errors"])})
        if account_report.get("snapshot_blocked"):
            snapshot_blocked_accounts.append(account_id)
    if account_errors:
        report["account_error_count"] = len(account_errors)
        report["account_errors"] = account_errors
    if snapshot_blocked_accounts:
        report["snapshot_blocked_accounts"] = snapshot_blocked_accounts

    if settle_snapshots and accounts:
        settlement_run_id = f"{phase}-{trading_day.target_trade_date}"
        run_id_key = "settlement_run_id" if snapshot_type == "close" else f"{snapshot_type}_snapshot_run_id"
        report[run_id_key] = settlement_run_id
        snapshot_accounts = [account_id for account_id in accounts if account_id not in set(snapshot_blocked_accounts)]
        report["snapshot_account_ids"] = snapshot_accounts
        if not snapshot_accounts:
            error = f"{snapshot_type} snapshot skipped: no account has confirmed refreshed asset/positions"
            report[snapshot_report_key] = {"ok": False, "error": error}
            report["ok"] = False
            report["errors"].append(error)
            return finish_report(report)
        snapshot_client = settlement_snapshot_client(relay_client, options)
        settlement_value, settlement_report = capture_call(
            "record_settlement_snapshot",
            snapshot_client.record_settlement_snapshot,
            trade_date=trading_day.target_trade_date,
            account_ids=snapshot_accounts,
            run_id=settlement_run_id,
            snapshot_type=snapshot_type,
            input_snapshot_type=input_snapshot_type or None,
            source=phase,
            captured_at=options.snapshot_captured_at or None,
            snapshot_only=options.snapshot_only,
            dry_run=options.dry_run,
        )
        report[snapshot_report_key] = settlement_report
        if settlement_report.get("error"):
            report["ok"] = False
            report["errors"].append(settlement_report["error"])
        elif isinstance(settlement_value, Mapping) and settlement_value.get("status") == "failed":
            report["ok"] = False
            errors = settlement_value.get("errors")
            if errors:
                report["errors"].append(f"{snapshot_type} snapshot failed: {errors}")

    return finish_report(report)


def settlement_snapshot_client(client: Any, options: JobOptions) -> Any:
    if not isinstance(client, RelayClient) or client.timeout >= options.settlement_timeout_seconds:
        return client
    return RelayClient(
        client.base_url,
        account_id=client.account_id,
        timeout=options.settlement_timeout_seconds,
        api_key=client.api_key,
        trust_env=False,
    )


def start_account_flow(
    client: Any,
    account_id: str,
    *,
    options: JobOptions,
    refresh_steps: tuple[str, ...],
) -> dict[str, Any]:
    account_report: dict[str, Any] = {
        "account_id": account_id,
        "refresh": [],
        "snapshot": {},
        "errors": [],
    }
    if not options.dry_run and not options.skip_refresh:
        refresh_started_at = datetime.now(BUSINESS_TZ)
        account_report["refresh_started_at"] = refresh_started_at.isoformat()
        freshness_refresh_errors: list[str] = []
        for step in refresh_steps:
            _value, result = capture_call(f"refresh_{step}", getattr(client, f"refresh_{step}"), account_id)
            account_report["refresh"].append({"step": step, **result})
            if result.get("error"):
                account_report["errors"].append(result["error"])
                if step in FRESHNESS_CHECK_STEPS:
                    freshness_refresh_errors.append(result["error"])
        if freshness_refresh_errors:
            account_report["snapshot_blocked"] = True
            account_report["refresh_freshness"] = {
                "ok": False,
                "error": "asset/positions refresh command failed; snapshot blocked to avoid stale settlement data",
                "refresh_errors": freshness_refresh_errors,
            }
    return account_report


@dataclass(frozen=True)
class PositionRead:
    count: int
    latest: datetime | None
    pages: list[dict[str, Any]]


def read_current_positions(client: Any, account_id: str) -> PositionRead:
    """Read the local ledger only. A completed traversal is not a frozen baseline."""
    seen: set[tuple[str, str]] = set()
    latest = None
    pages = []
    limit = 500
    for page in client.iter_position_pages(account_id, page_size=limit, enrich=False):
        # PositionPage tolerates absent fields for legacy callers. A job needs
        # explicit evidence of an empty list and the exact current-account scope.
        data = page.raw["data"]
        query = {"account_id": account_id, "limit": limit}
        if seen:
            query["cursor"] = str(len(seen))
        if page.query != query or not page.request_id.strip():
            raise ValueError("unexpected current position page scope or missing request id")
        rows = data.get("positions")
        if (not isinstance(rows, list) or type(data.get("count")) is not int
                or data["count"] != len(rows) or len(rows) != len(page.items) or len(rows) > limit):
            raise ValueError("invalid position page or row count")
        for row in rows:
            key = (row.get("symbol"), row.get("exchange"))
            if (row.get("account_id") != account_id
                    or any(not isinstance(s, str) or not s or s != s.strip() for s in key)
                    or key in seen):
                raise ValueError("invalid or repeated position identity")
            seen.add(key)
        stamp = latest_model_datetime(page.items, fields=("updated_at", "captured_at"))
        if stamp is not None and (latest is None or stamp > latest):
            latest = stamp
        pages.append({"request_id": page.request_id, "count": page.count})
        if data.get("next_cursor", "") == "":
            return PositionRead(len(seen), latest, pages)
        if page.count != limit or data["next_cursor"] != str(len(seen)):
            raise ValueError("unexpected next position offset")
    raise ValueError("position pagination ended without a final page")


def read_fee_totals(client: Any, account_id: str, trade_date: str) -> dict[str, Any]:
    """Count ledger rows once across pages; don't retain the raw fee payloads."""
    seen: set[str] = set()
    complete = 0
    pages = []
    for page in client.iter_order_fee_pages(account_id, trade_date=trade_date, page_size=500):
        pages.append({"request_id": page.request_id, "count": page.count})
        for fee in page.items:
            identity = fee.raw.get("fee_record_id")
            if not isinstance(identity, str) or not identity.strip() or identity != identity.strip() or identity in seen:
                raise ValueError("invalid or repeated fee_record_id")
            seen.add(identity)
            if not all(type(fee.raw.get(key)) is bool for key in ("fee_complete", "association_complete")):
                raise ValueError("unverified fee completion flags")
            if fee.fee_complete and fee.association_complete:
                complete += 1
        if page.is_complete:
            return {"fees_count": len(seen), "complete_fees_count": complete, "pages": pages}
    raise ValueError("fee pagination ended without a final page")


def activity_id(value: Any) -> str:
    if not isinstance(value, str) or not value or value != value.strip():
        raise ValueError("missing or invalid activity identity")
    return value


def fill_identity(row: Mapping[str, Any], order_id: str) -> tuple[Any, ...]:
    # Match the two per-account, per-day unique indexes in migration 000012.
    if row.get("fill_id") != "":
        return order_id, activity_id(row.get("fill_id"))
    stamp, qty, price = row.get("match_timestamp"), row.get("qty"), row.get("price")
    if (type(stamp) is not int or stamp <= 0 or type(qty) is not int or qty <= 0
            or type(price) not in (int, float) or not math.isfinite(price) or price <= 0):
        raise ValueError("unverified fill fallback identity")
    return activity_id(row.get("order_stream_id")), stamp, qty, price


def order_activity_state(row: Mapping[str, Any]) -> str:
    # Only the server can corroborate a day-end cancellation against the capture.
    terminal = row.get("is_terminal")
    if type(terminal) is not bool:
        raise ValueError("unverified order terminal flag")
    decision = row.get("day_end")
    if decision is None:
        return "terminal" if terminal else "working"
    if isinstance(decision, Mapping):
        if decision.get("reason") == "pending_review" and not terminal:
            return "working"
        if decision.get("reason") == "day_end_expired" and terminal and row.get("status") == "cancelled":
            for key in ("capture_run_id", "order_query_message_id", "fill_query_message_id"):
                activity_id(decision.get(key))
            return "expired"
    raise ValueError("unverified order day-end decision")


def read_activity_totals(
    client: Any, kind: str, account_id: str, day: str, limit: int, pages: list[dict[str, Any]],
    *, check_non_terminal_orders: bool,
) -> dict[str, Any]:
    """Keep only identities and bounded examples. Never publish a partial page sum."""
    orders = kind == "orders"
    read = client.iter_order_pages if orders else client.iter_fill_pages
    seen: set[tuple[Any, ...]] = set()
    working = expired = 0
    open_ids: list[str] = []
    expired_ids: list[str] = []
    for page in read(account_id=account_id, trade_date=day, history=True, enrich=False, page_size=limit):
        data, query = page.raw["data"], page.query
        rows = data.get(kind)
        cursor = str(len(seen)) if seen else ""
        if (not page.request_id.strip() or query.get("account_id") != account_id
                or not same_day(query.get("trade_date"), day) or query.get("history") is not True
                or type(query.get("limit")) is not int or query["limit"] != limit
                or query.get("cursor", "") != cursor
                or set(query) - {"account_id", "trade_date", "history", "limit", "cursor"}):
            raise ValueError(f"unexpected {kind} page scope or missing request id")
        if (not isinstance(rows, list) or type(data.get("count")) is not int
                or len(rows) != data["count"] or len(rows) != len(page.items) or len(rows) > limit):
            raise ValueError(f"invalid {kind} page or row count")
        for row in rows:
            if row.get("account_id") != account_id or not same_day(row.get("trade_date"), day):
                raise ValueError(f"unexpected {kind} row scope")
            order_id = activity_id(row.get("gateway_order_id"))
            identity = (order_id,) if orders else fill_identity(row, order_id)
            if identity in seen:
                raise ValueError(f"repeated {kind} identity")
            seen.add(identity)
            if orders:
                state = order_activity_state(row)
                if state == "working":
                    working += 1
                    if check_non_terminal_orders and len(open_ids) < 20:
                        open_ids.append(order_id)
                elif state == "expired":
                    expired += 1
                    if len(expired_ids) < 20:
                        expired_ids.append(order_id)
        next_cursor = data.get("next_cursor", "")
        # At the API cap the store cannot peek ahead, even on an exact multiple.
        if len(rows) == MAX_ACTIVITY_PAGE_SIZE and next_cursor == "":
            raise ValueError(f"missing {kind} continuation at page limit")
        if next_cursor != "" and (len(rows) != limit or next_cursor != str(len(seen))):
            raise ValueError(f"unexpected next {kind} offset")
        pages.append({"request_id": page.request_id, "count": len(rows)})
        if next_cursor == "":
            break
    else:
        raise ValueError(f"{kind} pagination ended without a final page")

    result: dict[str, Any] = {f"{kind}_count": len(seen)}
    if orders:
        result.update(non_terminal_orders=working, day_end_expired_orders=expired)
        if open_ids:
            result["non_terminal_order_ids"] = open_ids
        if expired_ids:
            result["day_end_expired_order_ids"] = expired_ids
    return result


def complete_account_flow(
    client: Any,
    account_report: dict[str, Any],
    *,
    trade_date: str,
    query_limit: int,
    check_non_terminal_orders: bool,
    include_fees: bool = False,
    raw_ledger_reads: bool = False,
) -> None:
    account_id = str(account_report["account_id"])
    asset_reader = raw_ledger_reader(client, "asset") if raw_ledger_reads else client.get_asset
    asset_value, asset_report = capture_call("get_asset", asset_reader, account_id, include_result=False)
    positions, positions_report = capture_call(
        "iter_position_pages", read_current_positions, client, account_id, include_result=False,
    )
    if positions is not None:
        positions_report["pages"] = positions.pages
    snapshot_reports = {"asset": asset_report, "positions": positions_report}
    summary = summarize_asset(asset_value)
    page_size = min(query_limit, MAX_ACTIVITY_PAGE_SIZE)
    summary.update(
        positions_scope="ledger_pages_complete" if positions else "unavailable",
        positions_count=positions.count if positions else None,
        positions_latest_updated_at=format_optional_datetime(positions.latest if positions else None),
        orders_count=None, fills_count=None, non_terminal_orders=None, day_end_expired_orders=None,
        activity_page_size=page_size,
        fees_scope="not_requested", fees_count=None, complete_fees_count=None,
    )
    for kind in ("orders", "fills"):
        pages: list[dict[str, Any]] = []
        totals, result = capture_call(
            f"list_{kind}", read_activity_totals, client, kind, account_id, trade_date, page_size, pages,
            check_non_terminal_orders=check_non_terminal_orders, include_result=False,
        )
        snapshot_reports[kind] = dict(result, pages=pages)
        summary[f"{kind}_scope"] = "ledger_pages_complete" if totals else "unavailable"
        if totals:
            summary.update(totals)
    if include_fees:
        totals, fees_report = capture_call(
            "iter_order_fee_pages", read_fee_totals, client, account_id, trade_date, include_result=False,
        )
        snapshot_reports["fees"] = fees_report
        summary["fees_scope"] = "ledger_pages_complete" if totals else "unavailable"
        if totals:
            fees_report["pages"] = totals["pages"]
            summary["fees_count"] = totals["fees_count"]
            summary["complete_fees_count"] = totals["complete_fees_count"]
    account_report["queries"] = snapshot_reports
    account_report["snapshot"] = summary
    for result in snapshot_reports.values():
        if result.get("error"):
            account_report["errors"].append(result["error"])


def summarize_asset(asset: Any) -> dict[str, Any]:
    # SDK models default absent amounts to zero. Preserve the distinction for the
    # clean-start exemption without storing the complete broker response.
    asset_summary = model_summary(asset, fields=("account_id", "net_asset", "cash_available",
                                                "cash_total", "market_value", "reverse_repo_receivable"))
    raw_asset = getattr(asset, "raw", None)
    if isinstance(raw_asset, Mapping):
        for key in asset_summary:
            if key != "account_id" and type(raw_asset.get(key)) not in (int, float):
                asset_summary[key] = None
    summary = {"asset": asset_summary}
    asset_updated_at = model_datetime(asset, fields=("updated_at", "captured_at"))
    if asset_updated_at is not None:
        summary["asset_updated_at"] = format_optional_datetime(asset_updated_at)
    return summary


def wait_for_refreshed_ledgers(
    client: Any,
    account_reports: list[dict[str, Any]],
    *,
    steps: tuple[str, ...],
    options: JobOptions,
    raw_ledger_reads: bool = False,
) -> None:
    if options.dry_run or options.skip_refresh or not account_reports:
        return
    required = tuple(step for step in steps if step in FRESHNESS_CHECK_STEPS)
    if not required:
        for account_report in account_reports:
            account_report["refresh_freshness"] = {
                "ok": True,
                "skipped": True,
                "reason": "no asset/positions refresh steps",
            }
        return
    if options.refresh_timeout_seconds <= 0:
        for account_report in account_reports:
            if not account_report.get("snapshot_blocked"):
                account_report["refresh_freshness"] = {
                    "ok": True,
                    "skipped": True,
                    "reason": "refresh freshness wait disabled",
                }
        return

    pending = {
        str(account_report["account_id"]): account_report
        for account_report in account_reports
        if not account_report.get("snapshot_blocked")
    }
    if not pending:
        return
    if options.refresh_wait_seconds > 0:
        time.sleep(options.refresh_wait_seconds)

    started_waiting_at = time.monotonic()
    deadline = time.monotonic() + options.refresh_timeout_seconds
    attempts = {account_id: 0 for account_id in pending}
    query_retry_attempts = {account_id: 0 for account_id in pending}
    next_query_retry_at = {account_id: started_waiting_at for account_id in pending}
    last_reports: dict[str, dict[str, Any]] = {}
    while pending:
        for account_id, account_report in list(pending.items()):
            attempts[account_id] += 1
            refresh_started_at = datetime.fromisoformat(str(account_report["refresh_started_at"]))
            freshness = refreshed_ledger_status(
                client,
                account_id,
                required,
                refresh_started_at,
                raw_ledger_reads=raw_ledger_reads,
            )
            terminal_status = refreshed_query_terminal_status(client, account_report)
            freshness["query_terminals"] = terminal_status["commands"]
            freshness["query_terminals_ok"] = terminal_status["ok"]
            freshness["query_terminal_failure"] = terminal_status["terminal_failure"]
            freshness["ok"] = bool(freshness.get("ok")) and bool(terminal_status["ok"])
            freshness["attempts"] = attempts[account_id]
            freshness["query_retry_attempts"] = query_retry_attempts[account_id]
            last_reports[account_id] = freshness
            if freshness.get("ok"):
                freshness["fresh_after_seconds"] = round(time.monotonic() - started_waiting_at, 3)
                account_report["refresh_freshness"] = freshness
                del pending[account_id]
            elif terminal_status["terminal_failure"]:
                retry_steps = retryable_query_failure_steps(terminal_status)
                now = time.monotonic()
                if retry_steps and now < deadline:
                    freshness["retryable_query_failure"] = True
                    freshness["retryable_query_steps"] = retry_steps
                    if now >= next_query_retry_at[account_id]:
                        retry_errors: list[str] = []
                        for step in retry_steps:
                            _value, result = capture_call(
                                f"retry_refresh_{step}",
                                getattr(client, f"refresh_{step}"),
                                account_id,
                            )
                            account_report["refresh"].append({"step": step, "retry": True, **result})
                            if result.get("error"):
                                retry_errors.append(str(result["error"]))
                        query_retry_attempts[account_id] += 1
                        freshness["query_retry_attempts"] = query_retry_attempts[account_id]
                        freshness["last_query_retry_at"] = now_iso()
                        if retry_errors:
                            freshness["query_retry_errors"] = retry_errors
                        next_query_retry_at[account_id] = now + options.transient_query_retry_seconds
                    account_report["refresh_freshness"] = freshness
                    continue
                freshness["error"] = query_terminal_error(terminal_status)
                account_report["refresh_freshness"] = freshness
                account_report["snapshot_blocked"] = True
                account_report["errors"].append(str(freshness["error"]))
                del pending[account_id]

        remaining = deadline - time.monotonic()
        if remaining <= 0:
            for account_id, account_report in pending.items():
                freshness = last_reports.get(account_id, {
                    "ok": False,
                    "account_id": account_id,
                    "required": list(required),
                })
                freshness["error"] = refresh_timeout_error(freshness, options.refresh_timeout_seconds)
                freshness["timed_out"] = True
                account_report["refresh_freshness"] = freshness
                account_report["snapshot_blocked"] = True
                account_report["errors"].append(str(freshness["error"]))
            return
        if not pending:
            return
        time.sleep(min(options.refresh_poll_seconds, remaining))


def refresh_timeout_error(report: Mapping[str, Any], timeout_seconds: float) -> str:
    commands = report.get("query_terminals")
    command_states = "-"
    if isinstance(commands, Mapping):
        command_states = ",".join(
            f"{step}:{str(value.get('state') or 'unknown')}"
            for step, value in commands.items()
            if isinstance(value, Mapping)
        ) or "-"
    return (
        f"refresh queries and asset/positions did not reach a confirmed ledger state after "
        f"{timeout_seconds:.1f}s; "
        f"asset_updated_at={report.get('asset_updated_at') or '-'}, "
        f"positions_latest_updated_at={report.get('positions_latest_updated_at') or '-'}, "
        f"positions_count={report.get('positions_count', 0)}, "
        f"query_terminals={command_states}"
    )


def refreshed_query_terminal_status(client: Any, account_report: Mapping[str, Any]) -> dict[str, Any]:
    commands: dict[str, dict[str, Any]] = {}
    account_id = account_report.get("account_id")
    refreshes = account_report.get("refresh")
    if not isinstance(refreshes, list) or not refreshes:
        return {"ok": False, "terminal_failure": True, "commands": commands}

    for refresh in refreshes:
        if not isinstance(refresh, Mapping):
            continue
        step = str(refresh.get("step") or "").strip()
        if refresh.get("error"):
            commands[step or "unknown"] = {
                "state": "invalid",
                "error": str(refresh.get("error")),
            }
            continue
        result = refresh.get("result")
        if not isinstance(result, Mapping):
            commands[step or "unknown"] = {
                "state": "invalid",
                "error": "refresh receipt missing result",
            }
            continue
        message_id = str(result.get("message_id") or "").strip()
        expected_action = str(result.get("action") or "").strip()
        if (not isinstance(account_id, str) or not account_id or account_id.strip() != account_id
                or result.get("account_id", account_id) != account_id):
            commands[step or "unknown"] = {"state": "invalid", "error": "refresh receipt account mismatch"}
            continue
        if not message_id:
            commands[step or "unknown"] = {
                "state": "invalid",
                "action": expected_action,
                "error": "refresh receipt missing message_id",
            }
            continue
        try:
            value = client.get_command_status(message_id, account_id=account_id)
            status = result_to_jsonable(value)
            if not isinstance(status, Mapping):
                raise RuntimeError("query status response is invalid")
            command = compact_query_status_for_report(status)
        except Exception as exc:  # noqa: BLE001 - only transient failures should keep polling.
            commands[step] = {
                "origin_message_id": message_id,
                "action": expected_action,
                "state": "invalid" if getattr(exc, "code", None) == "ACCOUNT_SCOPE_MISMATCH" else "pending",
                "error": str(exc),
            }
            continue

        action = str(command.get("action") or "").strip()
        state = str(command.get("state") or "pending").strip()
        success = bool(command.get("success")) and state == "completed"
        if expected_action and action and action != expected_action:
            state = "invalid"
            success = False
            command["state"] = state
            command["success"] = False
            command["error"] = f"query action mismatch: expected {expected_action}, got {action or '-'}"
        commands[step] = command
        if state not in {"failed", "invalid"} and not success:
            continue

    terminal_failure = any(
        isinstance(command, Mapping) and command.get("state") in {"failed", "invalid"}
        for command in commands.values()
    )
    return {
        "ok": bool(commands) and all(
            isinstance(command, Mapping)
            and command.get("state") == "completed"
            and bool(command.get("success"))
            for command in commands.values()
        ),
        "terminal_failure": terminal_failure,
        "commands": commands,
    }


def retryable_query_failure_steps(report: Mapping[str, Any]) -> list[str]:
    """Return failed refresh steps only when every terminal failure is explicitly retryable."""
    commands = report.get("commands")
    if not isinstance(commands, Mapping):
        return []
    failed_steps: list[str] = []
    for step, value in commands.items():
        if not isinstance(value, Mapping) or value.get("state") not in {"failed", "invalid"}:
            continue
        if value.get("state") == "invalid":
            return []
        replies = value.get("replies")
        terminal_reply = replies[-1] if isinstance(replies, list) and replies else {}
        if not isinstance(terminal_reply, Mapping):
            return []
        code = str(terminal_reply.get("code") or "").strip().upper()
        if code != "BROKER_NOT_READY":
            return []
        failed_steps.append(str(step))
    return failed_steps


def compact_query_status_for_report(status: Mapping[str, Any]) -> dict[str, Any]:
    command = dict(status)
    replies = command.get("replies")
    if not isinstance(replies, list) or len(replies) <= 4:
        return command

    evidence_indexes = {0, len(replies) - 1}
    for index, reply in enumerate(replies):
        if not isinstance(reply, Mapping):
            continue
        if (
            bool(reply.get("is_last"))
            or str(reply.get("status") or "").lower() in {"failed", "rejected"}
            or str(reply.get("result_type") or "").lower() == "error_result"
        ):
            evidence_indexes.add(index)
    selected_indexes = sorted(evidence_indexes)
    if len(selected_indexes) > 6:
        selected_indexes = selected_indexes[:1] + selected_indexes[-5:]
    command["replies"] = [replies[index] for index in selected_indexes]
    command["replies_truncated"] = True
    command["replies_in_report"] = len(selected_indexes)
    return command


def query_terminal_error(report: Mapping[str, Any]) -> str:
    failures: list[str] = []
    commands = report.get("commands")
    if isinstance(commands, Mapping):
        for step, value in commands.items():
            if not isinstance(value, Mapping) or value.get("state") not in {"failed", "invalid"}:
                continue
            replies = value.get("replies")
            code = ""
            if isinstance(replies, list) and replies and isinstance(replies[-1], Mapping):
                code = str(replies[-1].get("code") or "")
            failures.append(
                f"{step}:{value.get('state')}:{code or value.get('error') or '-'}"
            )
    return "query terminal validation failed; " + (", ".join(failures) or "unknown command outcome")


def refreshed_ledger_status(
    client: Any,
    account_id: str,
    required: tuple[str, ...],
    refresh_started_at: datetime,
    *,
    raw_ledger_reads: bool = False,
) -> dict[str, Any]:
    cutoff = refresh_started_at - timedelta(seconds=2)
    report: dict[str, Any] = {
        "ok": False,
        "account_id": account_id,
        "refresh_started_at": refresh_started_at.isoformat(),
        "required": list(required),
    }

    asset = None
    asset_error = ""
    if "asset" in required:
        try:
            asset_reader = raw_ledger_reader(client, "asset") if raw_ledger_reads else client.get_asset
            asset = asset_reader(account_id)
        except Exception as exc:  # noqa: BLE001 - report and keep polling.
            asset_error = str(exc)
    asset_updated_at = model_datetime(asset, fields=("updated_at", "captured_at"))
    asset_fresh = "asset" not in required or (asset_updated_at is not None and asset_updated_at >= cutoff)
    if asset_error:
        report["asset_error"] = asset_error
    report["asset_fresh"] = asset_fresh
    report["asset_updated_at"] = format_optional_datetime(asset_updated_at)

    positions: PositionRead | None = None
    positions_error = ""
    if "positions" in required:
        try:
            positions = read_current_positions(client, account_id)
        except Exception as exc:  # noqa: BLE001 - report and keep polling.
            positions_error = str(exc) or type(exc).__name__
    positions_latest_updated_at = positions.latest if positions else None
    positions_count = positions.count if positions else None
    if "positions" in required:
        if positions_count == 0 and asset_fresh:
            positions_fresh = True
        else:
            positions_fresh = positions_latest_updated_at is not None and positions_latest_updated_at >= cutoff
    else:
        positions_fresh = True
    if positions_error:
        report["positions_error"] = positions_error
    if positions is not None:
        report["positions_pages"] = positions.pages
    report["positions_fresh"] = positions_fresh
    report["positions_count"] = positions_count
    report["positions_latest_updated_at"] = format_optional_datetime(positions_latest_updated_at)
    report["ok"] = asset_fresh and positions_fresh and not asset_error and not positions_error
    return report


def raw_ledger_reader(client: Any, ledger_name: str) -> Any:
    raw_reader = getattr(client, f"get_{ledger_name}_raw", None)
    if callable(raw_reader):
        return raw_reader
    return getattr(client, f"get_{ledger_name}")


def resolve_trading_day(options: JobOptions, requested_date: str) -> TradingDayInfo:
    if options.skip_trading_day_check:
        return TradingDayInfo(
            requested_date=requested_date,
            target_trade_date=requested_date,
            is_trading_day=True,
            source="skip_trading_day_check",
            raw={},
        )
    query = parse.urlencode({"date": requested_date})
    url = f"{options.meridian_base_url.rstrip('/')}/v1/metadata/trading-day?{query}"
    opener = request.build_opener(request.ProxyHandler({}))
    with opener.open(url, timeout=options.timeout) as response:
        payload = json.loads(response.read().decode("utf-8"))
    data = payload.get("data") if isinstance(payload, Mapping) else None
    if not isinstance(data, Mapping):
        raise RuntimeError("Meridian trading-day response missing data")
    target = normalize_trade_date(str(data.get("previous_or_current_trading_date", "")))
    if not target:
        raise RuntimeError("Meridian trading-day response missing previous_or_current_trading_date")
    explicit_is_trading_day = data.get("is_trading_day")
    is_trading_day = explicit_is_trading_day if isinstance(explicit_is_trading_day, bool) else target == requested_date
    return TradingDayInfo(
        requested_date=requested_date,
        target_trade_date=target,
        is_trading_day=is_trading_day,
        source=url,
        raw=payload,
    )


def _account_field(account: Any, name: str, default: Any = None) -> Any:
    # Older installed SDKs preserve new response fields only in raw.
    raw = getattr(account, "raw", None)
    if isinstance(raw, Mapping) and name in raw:
        return raw[name]
    return getattr(account, name, default)


def _has_account_field(account: Any, name: str) -> bool:
    raw = getattr(account, "raw", None)
    # A present but blank/null wire field is not an unlabelled legacy row.
    return (isinstance(raw, Mapping) and name in raw) or getattr(account, name, None) not in (None, "")


def _legacy_accounts(rows: list[Any]) -> bool:
    return not any(_has_account_field(a, name) for a in rows for name in ("environment", "asset_class"))


def select_accounts(
    accounts: Iterable[Any], requested: tuple[str, ...], *, performance: bool = False,
    legacy_environment: str = "",
) -> list[str]:
    """Daily jobs operate only on enabled, non-simulated production securities."""
    rows = list(accounts)
    legacy = _legacy_accounts(rows)
    has_flags = any(_has_account_field(a, "performance_enabled") for a in rows)
    if rows and legacy and (has_flags or legacy_environment != "production"):
        raise ValueError("legacy securities account list requires verified production status")
    if legacy_environment and legacy_environment != "production":
        raise ValueError("daily jobs require production service status")
    # Only old, single-environment securities lists predate explicit opt-in.
    require_performance_flag = has_flags or (not legacy and any(
        _account_field(a, "environment") != "production" or _account_field(a, "asset_class") != "securities"
        for a in rows
    ))
    requested_set = {item for item in requested if item}
    seen: set[str] = set()
    selected: list[str] = []
    for account in rows:
        account_id = _account_field(account, "account_id")
        if not isinstance(account_id, str) or not account_id or account_id.strip() != account_id or account_id in seen:
            raise ValueError("missing or ambiguous account_id")
        seen.add(account_id)
        if not legacy:
            env = _account_field(account, "environment")
            asset = _account_field(account, "asset_class")
            if env not in ("production", "test") or asset not in ("securities", "futures"):
                raise ValueError("incomplete or invalid account scope")
            if env != "production" or asset != "securities":
                continue
        if _account_field(account, "enabled") is not True or _account_field(account, "simulated", False) is not False:
            continue
        if performance and require_performance_flag and _account_field(account, "performance_enabled") is not True:
            continue
        if not requested_set or account_id in requested_set:
            selected.append(account_id)
    return selected


def list_job_accounts(
    client: Any, options: JobOptions, report: dict[str, Any], *, performance: bool,
    status: Mapping[str, Any] | None = None,
) -> list[str]:
    """Validate the entire selection before the first refresh, snapshot or rebuild."""
    rows, query = capture_call("list_accounts", client.list_accounts, include_result=False)
    report["accounts_query"] = query
    report["account_scope"] = {
        "environment": "production", "asset_class": "securities", "performance_only": performance,
    }
    if query.get("error"):
        report["ok"] = False
        report["errors"].append(query["error"])
        return []
    rows = list(rows or [])
    if rows and _legacy_accounts(rows):
        if status is None:
            status, proof = capture_call("legacy_account_status", lambda: client.status(), include_result=False)
            report["legacy_account_status"] = proof
        report["account_scope"]["legacy_status_required"] = True
    selected, selection = capture_call(
        "select_accounts", select_accounts, rows, options.account_ids, performance=performance, include_result=False,
        legacy_environment=status.get("environment", "") if isinstance(status, Mapping) else "",
    )
    error = selection.get("error")
    if not error and set(options.account_ids).difference(selected):
        error = "requested accounts outside eligible selection"
    if not error and not selected:
        error = "no enabled performance accounts selected" if performance else "no eligible production securities accounts"
    if error:
        report["ok"] = False
        report["errors"].append(error)
        return []
    report["selected_account_ids"] = selected
    return selected


def daily_job_status_error(
    status: Any,
    *,
    required_dependencies: tuple[str, ...] = REQUIRED_JOB_DEPENDENCIES,
) -> str:
    if not isinstance(status, Mapping):
        return "relay status response is invalid"
    status_name = str(status.get("status", "")).strip()
    if status_name == "ok":
        return ""
    if status_name != "degraded":
        return f"relay status is {status_name!r}"
    dependencies = status.get("dependencies")
    if not isinstance(dependencies, Mapping):
        return "relay status is 'degraded' and dependency details are unavailable"
    for name in required_dependencies:
        dependency = dependencies.get(name)
        if not isinstance(dependency, Mapping):
            return f"relay required dependency {name!r} is unavailable"
        dependency_status = str(dependency.get("status", "")).strip()
        if dependency_status != "ok":
            return f"relay required dependency {name!r} is {dependency_status!r}"
    return ""


def wait_for_daily_job_dependencies(
    client: Any,
    options: JobOptions,
    *,
    required_dependencies: tuple[str, ...] = REQUIRED_JOB_DEPENDENCIES,
) -> tuple[Any, dict[str, Any], dict[str, Any]]:
    started = time.monotonic()
    deadline = started + options.dependency_ready_timeout_seconds
    attempts: list[dict[str, Any]] = []

    while True:
        status_value, status_report = capture_call("status", client.status)
        status_error = status_report.get("error") or daily_job_status_error(
            status_value,
            required_dependencies=required_dependencies,
        )
        attempts.append(
            {
                "attempt": len(attempts) + 1,
                "checked_at": now_iso(),
                "ok": not bool(status_error),
                "error": str(status_error or ""),
            }
        )
        if not status_error:
            break

        remaining = deadline - time.monotonic()
        if remaining <= 0:
            break
        time.sleep(min(options.dependency_retry_seconds, remaining))

    wait_report = {
        "attempts": len(attempts),
        "waited_seconds": round(time.monotonic() - started, 3),
        "timeout_seconds": options.dependency_ready_timeout_seconds,
        "retry_seconds": options.dependency_retry_seconds,
        "recovered": len(attempts) > 1 and not bool(attempts[-1]["error"]),
        "checks": attempts,
    }
    return status_value, status_report, wait_report


def capture_call(
    name: str,
    func: Callable[..., Any],
    *args: Any,
    include_result: bool = True,
    **kwargs: Any,
) -> tuple[Any, dict[str, Any]]:
    try:
        result = func(*args, **kwargs)
        report: dict[str, Any] = {"ok": True}
        if include_result:
            report["result"] = result_to_jsonable(result)
        return result, report
    except Exception as exc:  # noqa: BLE001 - jobs must report and continue per account.
        return None, {"ok": False, "error": f"{name}: {exc}"}


def result_to_jsonable(value: Any) -> Any:
    if isinstance(value, (str, int, float, bool)) or value is None:
        return value
    if isinstance(value, Mapping):
        return {str(key): result_to_jsonable(item) for key, item in value.items()}
    if isinstance(value, (list, tuple)):
        return [result_to_jsonable(item) for item in value]
    raw = getattr(value, "raw", None)
    if isinstance(raw, Mapping):
        return result_to_jsonable(raw)
    return model_summary(value)


def model_summary(value: Any, fields: tuple[str, ...] = ()) -> dict[str, Any]:
    if value is None:
        return {}
    names = fields or tuple(name for name in dir(value) if not name.startswith("_"))
    summary: dict[str, Any] = {}
    for name in names:
        try:
            item = getattr(value, name)
        except Exception:  # noqa: BLE001 - ignore unusual model properties.
            continue
        if callable(item):
            continue
        if isinstance(item, (str, int, float, bool)) or item is None:
            summary[name] = item
    return summary


def latest_model_datetime(values: Iterable[Any], *, fields: tuple[str, ...]) -> datetime | None:
    latest: datetime | None = None
    for value in values:
        item = model_datetime(value, fields=fields)
        if item is not None and (latest is None or item > latest):
            latest = item
    return latest


def model_datetime(value: Any, *, fields: tuple[str, ...]) -> datetime | None:
    if value is None:
        return None
    for field in fields:
        item = getattr(value, field, None)
        parsed = parse_business_datetime(item)
        if parsed is not None:
            return parsed
    raw = getattr(value, "raw", None)
    if isinstance(raw, Mapping):
        for field in fields:
            parsed = parse_business_datetime(raw.get(field))
            if parsed is not None:
                return parsed
    return None


def parse_business_datetime(value: Any) -> datetime | None:
    if value in ("", None):
        return None
    if isinstance(value, datetime):
        parsed = value
    elif isinstance(value, str):
        text = value.strip()
        if not text:
            return None
        if text.endswith("Z"):
            text = f"{text[:-1]}+00:00"
        try:
            parsed = datetime.fromisoformat(text)
        except ValueError:
            return None
    else:
        return None
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=BUSINESS_TZ)
    return parsed.astimezone(BUSINESS_TZ)


def format_optional_datetime(value: datetime | None) -> str:
    return value.isoformat() if value is not None else ""


def normalize_trade_date(value: str) -> str:
    return "".join(ch for ch in str(value).strip() if ch.isdigit())[:8]


def today_trade_date() -> str:
    return datetime.now(BUSINESS_TZ).strftime("%Y%m%d")


def now_iso() -> str:
    return datetime.now(BUSINESS_TZ).isoformat()


def finish_report(report: dict[str, Any]) -> dict[str, Any]:
    report["finished_at"] = now_iso()
    return report


def emit_report(report: Mapping[str, Any], options: JobOptions) -> None:
    text = json.dumps(report, ensure_ascii=False, indent=(options.indent or None), sort_keys=True)
    if options.output:
        output = Path(options.output)
        output.parent.mkdir(parents=True, exist_ok=True)
        output.write_text(text + "\n", encoding="utf-8")
    print(text)


def check_job_scope(options: JobOptions) -> dict[str, Any]:
    """Read the grouped API without entering the calendar, query or publication paths."""
    client = RelayClient(options.base_url, timeout=options.timeout, trust_env=False)
    report: dict[str, Any] = {
        "job": options.job_name, "ok": True, "started_at": now_iso(), "errors": [], "check_job_scope": True,
    }
    ids = list_job_accounts(client, options, report, performance=options.job_name.startswith("performance_"))
    if ids:
        status, check = capture_call("job_status", client.get_job_status, options.job_name, account_ids=ids)
        report["status"] = check
        if check.get("error") or not isinstance(status, Mapping) or status.get("status") != "ok":
            report["ok"] = False
            report["errors"].append(check.get("error") or "grouped job dependencies not ready")
    return finish_report(report)


def main_for(job_name: str, description: str, runner: Callable[[JobOptions], Mapping[str, Any]]) -> None:
    options = parse_args(job_name, description)
    try:
        report = check_job_scope(options) if options.check_job_scope else dict(runner(options))
    except Exception as exc:  # noqa: BLE001 - top-level job report.
        report = finish_report(
            {
                "ok": False,
                "job": job_name,
                "timezone": TIMEZONE_NAME,
                "base_url": options.base_url,
                "started_at": now_iso(),
                "finished_at": "",
                "errors": [str(exc)],
            }
        )
    report["trigger"] = options.trigger
    if options.check_job_scope:
        emit_report(report, options)
        raise SystemExit(0 if report.get("ok") else 1)
    persisted_run_id = ""
    if options.persist:
        trading_day_report = report.get("trading_day")
        target_trade_date = ""
        if isinstance(trading_day_report, Mapping):
            target_trade_date = normalize_trade_date(str(trading_day_report.get("target_trade_date", "")))
        if not target_trade_date:
            target_trade_date = options.target_date or normalize_trade_date(str(report.get("started_at", "")))
        persisted_value, persistence = capture_call(
            "record_job_run",
            RelayClient(options.base_url, timeout=options.timeout, trust_env=False).record_job_run,
            report,
            job_name=job_name,
            trigger=options.trigger,
            target_trade_date=target_trade_date,
            include_result=False,
        )
        if isinstance(persisted_value, Mapping):
            persisted_run_id = str(persisted_value.get("run_id") or "")
            if persisted_run_id:
                persistence["run_id"] = persisted_run_id
        report["persistence"] = persistence
        if persistence.get("error"):
            report["ok"] = False
            report.setdefault("errors", []).append(persistence["error"])
    report["alert_delivery"] = dispatch_daily_job_alert(report)
    if options.persist and persisted_run_id:
        _value, final_persistence = capture_call(
            "update_job_run_alert_delivery",
            RelayClient(options.base_url, timeout=options.timeout, trust_env=False).record_job_run,
            report,
            job_name=job_name,
            trigger=options.trigger,
            run_id=persisted_run_id,
            target_trade_date=target_trade_date,
            include_result=False,
        )
        report["persistence"]["final_report_saved"] = not bool(final_persistence.get("error"))
        if final_persistence.get("error"):
            report.setdefault("warnings", []).append(final_persistence["error"])
    emit_report(report, options)
    raise SystemExit(0 if report.get("ok") else 1)


def _split_account_ids(values: Iterable[str] | str) -> list[str]:
    if isinstance(values, str):
        values = [values]
    output: list[str] = []
    for value in values:
        for item in str(value).split(","):
            item = item.strip()
            if item:
                output.append(item)
    return output
