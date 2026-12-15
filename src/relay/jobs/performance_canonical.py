"""Rebuild provisional performance after Meridian canonical daily bars are ready."""

from __future__ import annotations

import json
import math
import os
import subprocess
from dataclasses import replace
from datetime import datetime, time
from pathlib import Path
from typing import Any, Callable, Mapping
from urllib import request

from .common import (
    BUSINESS_TZ,
    TIMEZONE_NAME,
    JobOptions,
    TradingDayInfo,
    capture_call,
    finish_report,
    list_job_accounts,
    main_for,
    normalize_trade_date,
    now_iso,
    read_performance_nav,
    resolve_trading_day,
    result_to_jsonable,
    run_daily_performance,
    today_trade_date,
)
from .performance_evidence import (
    CANONICAL_PRICE_SOURCE,
    LEVEL1_FALLBACK_FLAG,
    is_canonical_nav,
    nav_price_source,
    rebuild_receipts,
    record_publications,
    same_day,
)

try:
    from relay_sdk import RelayClient
except ModuleNotFoundError:  # pragma: no cover - same repo-local fallback as common.py.
    import sys

    REPO_ROOT = Path(__file__).resolve().parents[3]
    sys.path.insert(0, str(REPO_ROOT / "sdk" / "python"))
    from relay_sdk import RelayClient


JOB_NAME = "performance_canonical"
WATERMARK_SCHEMA = "postclose_reference_watermark.v1"
REQUIRED_DAILY_DATASETS = (
    "daily_bar_stock_none",
    "daily_bar_etf_none",
    "daily_bar_index_none",
)
DEFAULT_DELTA_WARNING_CNY = 50.0
DEFAULT_DELTA_WARNING_BP = 0.1
WATERMARK_POLL_TRIGGER = "meridian_watermark_poll"


def run_canonical_performance(
    options: JobOptions,
    *,
    client: Any | None = None,
    trading_day: TradingDayInfo | None = None,
    watermark_loader: Callable[[str, float], Mapping[str, Any]] | None = None,
    relayctl_builder: Callable[[], Path] | None = None,
    command_runner: Callable[..., subprocess.CompletedProcess[str]] = subprocess.run,
    quality_runner: Callable[..., dict[str, Any]] = run_daily_performance,
    current_time: datetime | None = None,
) -> dict[str, Any]:
    relay_client = client or RelayClient(options.base_url, timeout=options.timeout, trust_env=False)
    requested_date = options.target_date or today_trade_date()
    report: dict[str, Any] = {
        "ok": True,
        "job": JOB_NAME,
        "timezone": TIMEZONE_NAME,
        "base_url": options.base_url,
        "started_at": now_iso(),
        "finished_at": "",
        "skipped": False,
        "errors": [],
        "canonical_completed": False,
        "poll_finished": False,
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
            report["ok"] = False
            report["errors"].append(
                trading_day_report.get("error", "resolve_trading_day: invalid result")
            )
            report["trading_day"] = {
                "requested_date": requested_date,
                "target_trade_date": requested_date,
                "is_trading_day": None,
                "source": "unavailable",
                "raw": {},
            }
            return finish_report(report)
        trading_day = trading_day_value
    report["trading_day"] = trading_day.to_dict()
    target_trade_date = normalize_trade_date(trading_day.target_trade_date)
    if not trading_day.is_trading_day and not options.allow_non_trading_day:
        report["skipped"] = True
        report["poll_finished"] = True
        report["skip_reason"] = "target date is not an A-share trading day"
        return finish_report(report)

    existing_runs, existing_runs_report = capture_call(
        "list_canonical_job_runs",
        relay_client.list_job_runs,
        job_names=[JOB_NAME],
        trade_date=target_trade_date,
        limit=20,
        include_result=False,
    )
    report["previous_run_query"] = existing_runs_report
    if existing_runs_report.get("error") or not isinstance(existing_runs, list) or any(
        not isinstance(run, Mapping) or not same_day(run.get("target_trade_date"), target_trade_date)
        or run.get("job_name") != JOB_NAME or not isinstance(run.get("report"), Mapping)
        or not run.get("run_id") or run.get("status") not in ("succeeded", "skipped", "failed", "completed")
        for run in existing_runs
    ):
        report["ok"] = False
        report["errors"].append("prior canonical run status unavailable")
        return finish_report(report)

    # A completed poll owns its run ID. Never overwrite it with a new waiting
    # report, even if the watermark endpoint subsequently becomes unavailable.
    prior = previous_terminal_run(existing_runs, target_trade_date)
    if prior:
        account_ids = list_job_accounts(relay_client, options, report, performance=True)
        if account_ids:
            reuse_terminal_report(report, prior, account_ids)
        return finish_report(report)

    if options.trigger == WATERMARK_POLL_TRIGGER:
        report["run_id"] = canonical_poll_run_id(target_trade_date)

    loader = watermark_loader or load_meridian_watermark
    watermark_value, watermark_report = capture_call(
        "load_meridian_canonical_watermark",
        loader,
        options.meridian_base_url,
        options.timeout,
        include_result=False,
    )
    if watermark_report.get("error") or not isinstance(watermark_value, Mapping):
        report["ok"] = False
        report["errors"].append(
            watermark_report.get("error", "Meridian canonical watermark response is invalid")
        )
        report["meridian_watermark"] = {"ready": False, "reasons": ["watermark_unavailable"]}
        return finish_report(report)
    watermark = evaluate_canonical_watermark(watermark_value, target_trade_date)
    report["meridian_watermark"] = watermark
    if not watermark["ready"]:
        if options.trigger == WATERMARK_POLL_TRIGGER:
            checked_at = current_time or datetime.now(BUSINESS_TZ)
            if checked_at.tzinfo is None:
                checked_at = checked_at.replace(tzinfo=BUSINESS_TZ)
            checked_at = checked_at.astimezone(BUSINESS_TZ)
            deadline = canonical_watermark_deadline(
                target_trade_date,
                options.watermark_retry_until,
            )
            report["watermark_poll"] = {
                "checked_at": checked_at.isoformat(),
                "retry_until": options.watermark_retry_until,
                "deadline_at": deadline.isoformat(),
                "deadline_exceeded": checked_at >= deadline,
            }
            if checked_at >= deadline:
                report["ok"] = False
                report["blocked_by_meridian"] = True
                report["errors"].append(
                    "Meridian canonical daily watermark did not reach the target trade date "
                    f"before {options.watermark_retry_until} Asia/Shanghai"
                )
                return finish_report(report)
        report["skipped"] = True
        report["waiting_for_meridian"] = True
        report["skip_reason"] = "Meridian canonical daily watermark has not reached the target trade date"
        return finish_report(report)

    account_ids = list_job_accounts(relay_client, options, report, performance=True)
    if not account_ids:
        return finish_report(report)
    if options.dry_run:
        report["skipped"] = True
        report["skip_reason"] = "dry run; no canonical writes"
        return finish_report(report)

    previous_navs: dict[str, Mapping[str, Any]] = {}
    candidate_accounts: list[str] = []
    nav_query_errors: list[str] = []
    for account_id in account_ids:
        current, error = read_performance_nav(relay_client, account_id, target_trade_date)
        if error:
            nav_query_errors.append(f"{account_id}: {error}")
            continue
        if current:
            previous_navs[account_id] = current
        if not current or (
            current["status"] == "provisional"
            and nav_price_source(current) == "meridian_level1_pre_close_and_last"
            and LEVEL1_FALLBACK_FLAG in (current.get("quality_flags") or [])
        ):
            candidate_accounts.append(account_id)
    if nav_query_errors:
        report["ok"] = False
        report["errors"].extend(nav_query_errors)
        return finish_report(report)

    report["rebuild_account_ids"] = candidate_accounts
    report["already_canonical_account_ids"] = [
        account_id for account_id, row in previous_navs.items() if is_canonical_nav(row) and row["status"] != "blocked"
    ]
    receipts = {}
    # Stop automated polling once we enter the write/verification phase.
    # This says nothing about the business outcome of any individual account.
    report["poll_finished"] = True
    if candidate_accounts:
        try:
            relayctl = (relayctl_builder or build_relayctl)()
            rebuild_report = run_relayctl_rebuild(
                relayctl,
                target_trade_date,
                candidate_accounts,
                command_runner=command_runner,
            )
            receipts = rebuild_receipts(rebuild_report, target_trade_date, candidate_accounts)
            report["rebuild"] = {
                "date_from": rebuild_report["date_from"], "date_to": rebuild_report["date_to"],
                "persist": True, "items": list(receipts.values()),
            }
        except Exception as exc:  # noqa: BLE001 - retain a structured cron failure.
            report["errors"].append(f"canonical performance rebuild: {exc}")
            receipts = {account: {"error": "rebuild outcome unknown"} for account in candidate_accounts}

    quality_options = replace(
        options,
        job_name="performance_daily",
        account_ids=tuple(account_ids),
        target_date=target_trade_date,
        persist=False,
        publication_report="",
        publication_failed=False,
        trigger="meridian_canonical_ready",
        skip_refresh=True,
    )
    try:
        quality_report = quality_runner(quality_options, client=relay_client, trading_day=trading_day)
    except Exception as exc:  # read back any completed writes even if the review failed
        quality_report = {"ok": False, "errors": [str(exc)]}
    quality_report["trigger"] = "meridian_canonical_ready"
    for label in ("ready", "attention", "blocked", "not_applicable"):
        key = f"performance_{label}_accounts"
        quality_report.setdefault(key, [])
    groups = [quality_report[f"performance_{label}_accounts"]
              for label in ("ready", "attention", "blocked", "not_applicable")]
    reviewed = [account for group in groups for account in group]
    if sorted(reviewed) != sorted(account_ids) or sorted(quality_report.get("selected_account_ids", reviewed)) != sorted(account_ids):
        report["errors"].append("canonical quality selection incomplete or different")
    quality_report.setdefault("performance_summary", {"accounts": len(account_ids)})
    comparisons = []
    after, errors = {}, {}
    for account_id in account_ids:
        row, error = read_performance_nav(relay_client, account_id, target_trade_date)
        after[account_id], errors[account_id] = row, error
        if (row and row["status"] != "blocked" and is_canonical_nav(row)
                and account_id in previous_navs and previous_navs[account_id]["status"] != "blocked"):
            comparisons.append(compare_nav_versions(account_id, previous_navs[account_id], row))
    record_publications(quality_report, account_ids, after, errors, receipts)
    report["performance_quality"] = performance_quality_summary(quality_report)
    for key, value in quality_report.items():
        if key.startswith("performance_") or key == "publication_summary":
            report[key] = value
    report["nav_version_comparisons"] = comparisons
    report["comparison_summary"] = summarize_comparisons(comparisons)
    if not quality_report.get("ok"):
        report["errors"].append("canonical performance quality task failed")
    if any(report["publication_summary"][key] for key in ("unknown", "write_unknown", "unverified")):
        report["errors"].append("canonical publication or ledger readback could not be verified")

    if options.persist:
        quality_value, quality_persistence = capture_call(
            "record_canonical_performance_daily",
            relay_client.record_job_run,
            quality_report,
            job_name="performance_daily",
            trigger="meridian_canonical_ready",
            target_trade_date=target_trade_date,
            include_result=False,
        )
        if isinstance(quality_value, Mapping):
            quality_persistence["run_id"] = str(quality_value.get("run_id") or "")
        report["performance_daily_persistence"] = quality_persistence
        if quality_persistence.get("error"):
            report["errors"].append(quality_persistence["error"])

    verified, unresolved = [], []
    ready, attention, blocked, not_applicable = groups
    for item in report["performance_publications"]:
        account = item["account_id"]
        state, write = item["publication_status"], item["write_status"]
        if account in not_applicable and state == "missing" and write == "not_written":
            continue
        if account in receipts:
            proven = write in ("created", "reused")
        else:
            before = previous_navs.get(account, {})
            proven = (write == "existing" and before.get("performance_nav_pk") == item["performance_nav_pk"]
                      and before.get("version") == item["version"])
        if (account in ready or account in attention) and proven and state == "published" and item["canonical_price"] and not item["formula_mismatch"]:
            verified.append(account)
        else:
            unresolved.append(account)
    report["canonical_verified_accounts"] = verified
    report["canonical_unverified_accounts"] = unresolved
    if blocked:
        report.setdefault("warnings", []).append(
            "canonical prices are ready but account performance remains blocked: " + ",".join(blocked)
        )
    if unresolved:
        report.setdefault("warnings", []).append("canonical results unverified: " + ",".join(unresolved))
    report["ok"] = not report["errors"]
    report["completed_with_account_issues"] = bool(unresolved)
    report["canonical_completed"] = report["ok"] and not unresolved and bool(verified)
    if report["ok"] and not unresolved and not verified:
        report["skipped"] = True
        report["skip_reason"] = "no applicable performance accounts"

    comparison_summary = report["comparison_summary"]
    if comparison_summary["warning_accounts"]:
        report.setdefault("warnings", []).append(
            "canonical daily bars changed NAV beyond the configured comparison tolerance"
        )
    return finish_report(report)


def canonical_poll_run_id(target_trade_date: str) -> str:
    return f"{JOB_NAME}-{normalize_trade_date(target_trade_date)}-watermark-poll"


def canonical_watermark_deadline(target_trade_date: str, retry_until: str) -> datetime:
    try:
        hour_text, minute_text = retry_until.strip().split(":", 1)
        deadline_time = time(hour=int(hour_text), minute=int(minute_text))
        trade_date = datetime.strptime(normalize_trade_date(target_trade_date), "%Y%m%d").date()
    except (TypeError, ValueError) as exc:
        raise ValueError(f"invalid canonical watermark retry deadline: {retry_until!r}") from exc
    return datetime.combine(trade_date, deadline_time, tzinfo=BUSINESS_TZ)


def load_meridian_watermark(base_url: str, timeout: float) -> Mapping[str, Any]:
    url = f"{base_url.rstrip('/')}/v1/quality/postclose-reference"
    opener = request.build_opener(request.ProxyHandler({}))
    with opener.open(url, timeout=timeout) as response:
        payload = json.loads(response.read().decode("utf-8"))
    if not isinstance(payload, Mapping):
        raise RuntimeError("Meridian watermark response is not an object")
    return payload


def evaluate_canonical_watermark(payload: Mapping[str, Any], target_trade_date: str) -> dict[str, Any]:
    target = int(normalize_trade_date(target_trade_date) or 0)
    meta = payload.get("meta") if isinstance(payload.get("meta"), Mapping) else {}
    data = payload.get("data") if isinstance(payload.get("data"), Mapping) else {}
    datasets = data.get("datasets") if isinstance(data.get("datasets"), list) else []
    by_name = {
        str(item.get("name") or ""): item
        for item in datasets
        if isinstance(item, Mapping)
    }
    reasons: list[str] = []
    if str(meta.get("schema_version") or "") != WATERMARK_SCHEMA:
        reasons.append("unexpected_watermark_schema")
    if int_value(data.get("target_trade_date")) != target:
        reasons.append("target_trade_date_not_reached")
    if str(data.get("status") or "") != "ready":
        reasons.append("watermark_status_not_ready")
    required: list[dict[str, Any]] = []
    for name in REQUIRED_DAILY_DATASETS:
        item = by_name.get(name, {})
        status = str(item.get("status") or "")
        published = int_value(item.get("published_watermark"))
        required.append({"name": name, "status": status or "missing", "published_watermark": published})
        if status != "ready" or published < target:
            reasons.append(f"{name}_not_ready")
    pipeline = data.get("pipeline") if isinstance(data.get("pipeline"), Mapping) else {}
    return {
        "ready": not reasons,
        "schema_version": str(meta.get("schema_version") or ""),
        "target_trade_date": int_value(data.get("target_trade_date")),
        "requested_trade_date": target,
        "status": str(data.get("status") or ""),
        "generated_at": str(data.get("generated_at") or ""),
        "pipeline": {
            "status": str(pipeline.get("status") or ""),
            "target_trade_date": int_value(pipeline.get("target_trade_date")),
            "started_at": str(pipeline.get("started_at") or ""),
            "finished_at": str(pipeline.get("finished_at") or ""),
            "error": str(pipeline.get("error") or ""),
        },
        "required_datasets": required,
        "reasons": reasons,
    }


def previous_terminal_run(runs: list[Any], day: str) -> Mapping[str, Any] | None:
    for run in runs:
        if not isinstance(run, Mapping) or not same_day(run.get("target_trade_date"), day):
            continue
        prior = run.get("report")
        if (isinstance(prior, Mapping) and not prior.get("completed_run_id")
                and (prior.get("poll_finished") is True or prior.get("canonical_completed") is True)):
            return run
    return None


def reuse_terminal_report(report: dict[str, Any], run: Mapping[str, Any], accounts: list[str]) -> None:
    """A prior stop prevents automatic rewrites, not proof of another cohort's success."""
    prior = run["report"]
    report["poll_finished"] = True
    report["completed_run_id"] = str(run.get("run_id") or "")
    selected = prior.get("selected_account_ids")
    if (prior.get("poll_finished") is not True or not isinstance(selected, list)
            or not all(isinstance(v, str) for v in selected) or sorted(selected) != sorted(accounts)):
        report["ok"] = False
        report["errors"].append("prior canonical run has different or unverified account scope; review required")
        return
    for key, value in prior.items():
        if key.startswith("performance_") or key in (
            "publication_summary", "comparison_summary", "completed_with_account_issues",
            "canonical_verified_accounts", "canonical_unverified_accounts",
        ):
            report[key] = value
    verified = prior.get("canonical_verified_accounts", [])
    excluded = prior.get("performance_not_applicable_accounts", [])
    if (prior.get("ok") is not True or run.get("status") not in ("succeeded", "completed")
            or prior.get("canonical_completed") is not True or prior.get("completed_with_account_issues")
            or prior.get("canonical_unverified_accounts") or prior.get("performance_blocked_accounts")
            or prior.get("performance_publication_issue_accounts") or not verified
            or not isinstance(verified, list) or not isinstance(excluded, list)
            or not all(isinstance(v, str) for v in verified + excluded)
            or sorted(verified + excluded) != sorted(accounts)):
        report["ok"] = False
        report["errors"].append("prior canonical poll ended without verified completion; review required")
        return
    report["canonical_completed"] = True
    report["skipped"] = True
    report["skip_reason"] = "canonical performance already verified for this account selection"


def build_relayctl() -> Path:
    root = Path(__file__).resolve().parents[3]
    configured = os.getenv("RELAYCTL_BIN", "").strip()
    target = Path(configured) if configured else root / ".runtime" / "bin" / "relayctl"
    source_roots = (root / "cmd" / "relayctl", root / "internal")
    source_files = [root / "go.mod", root / "go.sum"]
    for source_root in source_roots:
        source_files.extend(path for path in source_root.rglob("*.go") if path.is_file())
    newest_source = max((path.stat().st_mtime for path in source_files if path.exists()), default=0.0)
    if target.is_file() and target.stat().st_mtime >= newest_source:
        return target
    target.parent.mkdir(parents=True, exist_ok=True)
    candidate = target.with_name(f"{target.name}.build.{os.getpid()}")
    try:
        completed = subprocess.run(
            ["go", "build", "-o", str(candidate), "./cmd/relayctl"],
            cwd=root,
            check=False,
            capture_output=True,
            text=True,
        )
        if completed.returncode != 0:
            raise RuntimeError(completed.stderr.strip() or "go build relayctl failed")
        candidate.replace(target)
    finally:
        candidate.unlink(missing_ok=True)
    return target


def run_relayctl_rebuild(
    relayctl: Path,
    target_trade_date: str,
    account_ids: list[str],
    *,
    command_runner: Callable[..., subprocess.CompletedProcess[str]],
) -> Mapping[str, Any]:
    root = Path(__file__).resolve().parents[3]
    config_path = os.getenv("RELAY_CONFIG_PATH", "").strip() or str(root / "config" / "relay.prod.yaml")
    command = [
        str(relayctl),
        "performance-rebuild",
        "-config",
        config_path,
        "-accounts",
        ",".join(account_ids),
        "-date-from",
        target_trade_date,
        "-date-to",
        target_trade_date,
        "-persist",
        "-timeout",
        "10m",
    ]
    completed = command_runner(
        command,
        cwd=root,
        check=False,
        capture_output=True,
        text=True,
    )
    if completed.returncode != 0:
        raise RuntimeError(completed.stderr.strip() or f"relayctl exited {completed.returncode}")
    try:
        payload = json.loads(completed.stdout)
    except json.JSONDecodeError as exc:
        raise RuntimeError(f"relayctl returned invalid JSON: {exc}") from exc
    if not isinstance(payload, Mapping):
        raise RuntimeError("relayctl rebuild report is not an object")
    return payload


def performance_quality_summary(report: Mapping[str, Any]) -> dict[str, Any]:
    return {
        "ok": bool(report.get("ok")),
        "finished_at": str(report.get("finished_at") or ""),
        "summary": result_to_jsonable(report.get("performance_summary", {})),
        "ready_accounts": list(report.get("performance_ready_accounts", [])),
        "attention_accounts": list(report.get("performance_attention_accounts", [])),
        "blocked_accounts": list(report.get("performance_blocked_accounts", [])),
        "not_applicable_accounts": list(report.get("performance_not_applicable_accounts", [])),
        "published_accounts": list(report.get("performance_published_accounts", [])),
        "preview_only_accounts": list(report.get("performance_preview_only_accounts", [])),
        "warnings": list(report.get("warnings", [])),
        "errors": list(report.get("errors", [])),
    }


def compare_nav_versions(
    account_id: str,
    previous: Mapping[str, Any],
    canonical: Mapping[str, Any],
) -> dict[str, Any]:
    previous_close = float_value(previous.get("close_economic_nav"))
    canonical_close = float_value(canonical.get("close_economic_nav"))
    close_delta = canonical_close - previous_close
    pnl_delta = float_value(canonical.get("account_day_pnl")) - float_value(previous.get("account_day_pnl"))
    return_delta = float_value(canonical.get("daily_return")) - float_value(previous.get("daily_return"))
    warning_cny = env_float("RELAY_CANONICAL_NAV_DELTA_WARNING_CNY", DEFAULT_DELTA_WARNING_CNY)
    warning_bp = env_float("RELAY_CANONICAL_NAV_DELTA_WARNING_BP", DEFAULT_DELTA_WARNING_BP)
    threshold = max(warning_cny, abs(previous_close) * warning_bp / 10000)
    return {
        "account_id": account_id,
        "previous": nav_audit_summary(previous),
        "canonical": nav_audit_summary(canonical),
        "close_economic_nav_delta": round(close_delta, 6),
        "account_day_pnl_delta": round(pnl_delta, 6),
        "daily_return_delta": round(return_delta, 12),
        "daily_return_delta_bp": round(return_delta * 10000, 6),
        "warning_threshold_cny": round(threshold, 6),
        "exceeds_warning": abs(close_delta) > threshold,
    }


def nav_audit_summary(nav: Mapping[str, Any]) -> dict[str, Any]:
    return {
        "performance_nav_pk": int_value(nav.get("performance_nav_pk")),
        "version": int_value(nav.get("version")),
        "status": str(nav.get("status") or ""),
        "source": str(nav.get("source") or ""),
        "price_source": nav_price_source(nav),
        "close_economic_nav": float_value(nav.get("close_economic_nav")),
        "account_day_pnl": float_value(nav.get("account_day_pnl")),
        "daily_return": float_value(nav.get("daily_return")),
        "quality_flags": [str(flag) for flag in nav.get("quality_flags") or []],
        "created_at": str(nav.get("created_at") or ""),
        "updated_at": str(nav.get("updated_at") or ""),
    }


def summarize_comparisons(comparisons: list[Mapping[str, Any]]) -> dict[str, Any]:
    warning_accounts = [
        str(item.get("account_id") or "")
        for item in comparisons
        if item.get("exceeds_warning")
    ]
    return {
        "compared_accounts": len(comparisons),
        "changed_accounts": sum(
            1 for item in comparisons if abs(float_value(item.get("close_economic_nav_delta"))) > 0.000001
        ),
        "warning_accounts": warning_accounts,
        "max_abs_close_economic_nav_delta": round(
            max((abs(float_value(item.get("close_economic_nav_delta"))) for item in comparisons), default=0.0),
            6,
        ),
        "max_abs_daily_return_delta_bp": round(
            max((abs(float_value(item.get("daily_return_delta_bp"))) for item in comparisons), default=0.0),
            6,
        ),
    }


def int_value(value: Any) -> int:
    try:
        return int(value or 0)
    except (TypeError, ValueError):
        return 0


def float_value(value: Any) -> float:
    try:
        result = float(value or 0)
    except (TypeError, ValueError):
        return 0.0
    return result if math.isfinite(result) else 0.0


def env_float(name: str, default: float) -> float:
    value = float_value(os.getenv(name, default))
    return value if value >= 0 else default


def main() -> None:
    main_for(
        JOB_NAME,
        "Rebuild daily performance after Meridian canonical daily-bar watermarks reach the trade date.",
        run_canonical_performance,
    )


if __name__ == "__main__":
    main()
