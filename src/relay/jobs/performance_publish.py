"""Publish explicitly approved grouped securities previews once, then verify the ledger."""

from __future__ import annotations

import json
import sys
from collections import Counter
from datetime import datetime, timedelta, timezone
from http.client import HTTPException
from uuid import uuid4

from relay_sdk import RelayClient, RelayError

from .performance_plan import account_digests, preview_accounts, selection_options, selection_parser


_UNAVAILABLE = (RelayError, OSError, HTTPException, ValueError)
_CST = timezone(timedelta(hours=8))


def _publish(client: RelayClient, plan: dict, approvals: dict[str, str]) -> list[dict]:
    previews = preview_accounts(client, plan)
    rows = []
    uncertain = False
    for source, scope, preview in zip(plan["plan"]["accounts"], plan["account_scopes"], previews):
        account = source["account_id"]
        expected = approvals[account]
        row = dict(account_id=account, scope_sha256=scope["scope_sha256"], approved_preview_sha256=expected,
                   preview_status=preview["status"], write_status="not_requested", publication_status="unknown")
        rows.append(row)
        if source["status"] == "existing_grouped":
            row["write_status"] = "existing"
            continue
        if preview["status"] != "preview":
            row["reason"] = preview["reason"]
            continue
        if preview["preview_sha256"] != expected:
            row["reason"] = "approval_mismatch"
            continue
        if uncertain:
            row["reason"] = "previous_write_unconfirmed"
            continue
        try:
            saved = client.publish_securities_performance(
                account_id=account, account_ids=plan["snapshot_account_ids"], trade_date=plan["trade_date"],
                baseline_id=source["inputs"]["baseline_id"], expected_scope_sha256=scope["scope_sha256"],
                expected_preview_sha256=expected,
            )
        except _UNAVAILABLE as exc:
            if isinstance(exc, RelayError) and exc.status_code in (400, 403, 409):
                row.update(write_status="not_written", reason="publication_refused")
            else:
                row.update(write_status="unknown", reason="receipt_unavailable")
                uncertain = True
            continue
        if (saved["scope"] != scope or saved["inputs"] != source["inputs"] or saved["version"] != 1
                or saved["cost_status"] != preview["cost_status"] or saved["cost_rows"] != preview["cost_rows"]):
            row.update(write_status="unverified", reason="receipt_mismatch")
            uncertain = True
            continue
        row["receipt"] = {k: saved[k] for k in ("performance_nav_pk", "version", "reconciliation_id",
                                              "cost_rows", "cost_status", "publication")}
        row["receipt"]["formula_version"] = preview["formula_version"]
        row["write_status"] = "unverified"
    return rows


def _verify(rows: list[dict], before: dict, after: dict) -> None:
    # A matching current version after a lost response establishes presence,
    # not that this invocation created it.
    for row, original, current in zip(rows, before["plan"]["accounts"], after["plan"]["accounts"]):
        if current["status"] != "existing_grouped":
            row["publication_status"] = "missing" if current["status"] == "preview_candidate" else "blocked"
            row.setdefault("reason", current.get("reason", "publication_not_observed"))
            continue
        if row["approved_preview_sha256"] != current["recorded_preview_sha256"]:
            row.setdefault("reason", "approval_mismatch")
            continue
        if (original.get("inputs") != current["inputs"]
                or (row["write_status"] == "existing" and original != current)):
            row.setdefault("reason", "ledger_evidence_mismatch")
            continue
        row.update({k: current[k] for k in ("version", "performance_nav_pk", "reconciliation_id",
                                           "formula_version", "cost_rows", "nav_status")})
        row["publication_status"] = "published"
        receipt = row.get("receipt")
        if receipt:
            if all(receipt[k] == row[k] for k in ("version", "performance_nav_pk", "reconciliation_id",
                                                 "formula_version", "cost_rows")):
                row["write_status"] = receipt["publication"]
            else:
                row["reason"] = "ledger_receipt_mismatch"


def publish_group(client: RelayClient, options: dict, approvals: dict[str, str]) -> dict:
    if not approvals or approvals.keys() != options["expected_scopes"].keys():
        raise ValueError("approval set must match the performance subset")
    started = datetime.now(_CST)
    plan = client.plan_securities_performance(**options)
    rows = _publish(client, plan, approvals)
    try:
        after = client.plan_securities_performance(**options)
        if after["account_scopes"] != plan["account_scopes"]:
            raise ValueError("binding changed")
        _verify(rows, plan, after)
    except _UNAVAILABLE:
        for row in rows:
            row["reason"] = "readback_unavailable"
    published = [row["account_id"] for row in rows if row["publication_status"] == "published"]
    issues = [row["account_id"] for row in rows if row["publication_status"] != "published"
              or row["write_status"] not in ("created", "reused", "existing")]
    finished = datetime.now(_CST)
    summary = Counter(row["publication_status"] for row in rows)
    summary.update(row["write_status"] for row in rows if row["write_status"] != "unknown")
    summary["write_unknown"] = sum(row["write_status"] == "unknown" for row in rows)
    return {
        "job": "performance_daily", "run_id": "performance-group-" + uuid4().hex, "ok": not issues,
        "started_at": started.isoformat(), "finished_at": finished.isoformat(), "dry_run": False,
        "account_scope": {"environment": "production", "asset_class": "securities", "performance_only": True},
        "trading_day": {"target_trade_date": plan["trade_date"]}, "selected_account_ids": sorted(approvals),
        "snapshot_runs": {k: plan[k] for k in ("open_run_id", "capture_run_id", "close_run_id")},
        "performance_publications": rows, "performance_published_accounts": published,
        "performance_publication_issue_accounts": issues, "publication_summary": dict(summary),
        "errors": ["grouped publication requires review"] if issues else [],
    }


def record_report(client: RelayClient, report: dict) -> str:
    day = report["trading_day"]["target_trade_date"]
    status = "succeeded" if report["ok"] else "failed"
    ids = report["selected_account_ids"]
    try:
        saved = client.record_job_run(
            report, account_ids=ids, status=status, target_trade_date=day,
            started_at=report["started_at"], finished_at=report["finished_at"],
        )
        if saved.get("run_id") != report["run_id"] or saved.get("report") != report:
            return "unverified"
        history = client.list_job_runs(
            account_ids=ids, job_names=[report["job"]], trade_date=day, limit=20,
        )
    except _UNAVAILABLE:
        return "unknown"
    found = [run for run in history if run.get("run_id") == report["run_id"]]
    if (len(found) == 1 and found[0].get("report") == report and found[0].get("status") == status
            and found[0].get("target_trade_date") == day):
        return "verified"
    return "unverified"


def main(argv: list[str] | None = None) -> int:
    parser = selection_parser(__doc__)
    parser.add_argument("--approve-preview", required=True, action="append", metavar="ACCOUNT=SHA256")
    parser.add_argument("--execute", action="store_true", required=True)
    parser.add_argument("--record-report", action="store_true", help="also save and verify a scoped job report")
    args = parser.parse_args(argv)
    client, options = selection_options(parser, args)
    approvals = account_digests(parser, args.approve_preview)
    try:
        report = publish_group(client, options, approvals)
    except _UNAVAILABLE:
        print(json.dumps({"error": "PLAN_UNAVAILABLE"}), file=sys.stderr)
        return 1
    recorded = record_report(client, report) if args.record_report else "not_requested"
    print(json.dumps({"report": report, "report_recording": recorded}, ensure_ascii=False))
    return 0 if report["ok"] and recorded in ("not_requested", "verified") else 2


if __name__ == "__main__":
    raise SystemExit(main())
