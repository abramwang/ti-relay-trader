"""Inspect one grouped securities day. Never run or persist a daily job."""

from __future__ import annotations

import argparse
import json
import re
import sys
from collections import Counter
from http.client import HTTPException
from urllib import request

from relay_sdk import RelayClient, RelayError


class _LocalOnly(request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def preview_accounts(client: RelayClient, selection: dict) -> list[dict]:
    """Price candidates only. Never carry an unverified digest into a later write."""
    rows = []
    for source, scope in zip(selection["plan"]["accounts"], selection["account_scopes"]):
        account = source["account_id"]
        row = {"account_id": account, "status": source["status"]}
        rows.append(row)
        if source["status"] != "preview_candidate":
            if "reason" in source:
                row["reason"] = source["reason"]
            continue
        inputs = source["inputs"]
        try:
            result = client.preview_securities_performance(
                account_id=account, account_ids=selection["snapshot_account_ids"],
                expected_scope_sha256=scope["scope_sha256"], trade_date=selection["trade_date"],
                baseline_id=inputs["baseline_id"],
            )
        except (RelayError, OSError, HTTPException, ValueError):
            row.update(status="preview_error", reason="preview_unavailable")
            continue
        if result["scope"] != scope or result["inputs"] != inputs:
            row.update(status="preview_error", reason="snapshot_or_binding_changed")
            continue
        cost, nav = result["cost_ledger"], result["economic_nav"]
        flags = [part.get("quality_flags", []) for part in (cost, nav)]
        formula = nav.get("formula_version")
        if (not isinstance(formula, str) or not formula or nav["nav"].get("formula_version") != formula
                or not all(isinstance(items, list) and all(isinstance(f, str) for f in items) for items in flags)):
            row.update(status="preview_error", reason="invalid_calculation_evidence")
            continue
        row.update(cost_status=cost["status"], cost_rows=len(cost.get("positions") or []),
                   nav_status=nav["status"], formula_version=formula, quality_flags=sorted(set(flags[0] + flags[1])))
        if result["status"] == "blocked":
            row.update(status="blocked", reason="calculation_blocked")
        elif not result.get("preview_sha256"):
            row.update(status="preview_error", reason="preview_digest_missing")
        else:
            row.update(status="preview", preview_sha256=result["preview_sha256"])
    return rows


def selection_parser(description: str) -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=description, allow_abbrev=False)
    parser.add_argument("--base-url", required=True, help="grouped loopback API, with explicit port")
    parser.add_argument("--trade-date", required=True)
    parser.add_argument("--snapshot-account-id", required=True, action="append", help="repeat for the full capture group")
    parser.add_argument("--scope", required=True, action="append", metavar="ACCOUNT=SHA256",
                        help="repeat for each independently verified performance ledger")
    parser.add_argument("--open-run-id", required=True)
    parser.add_argument("--capture-run-id", required=True)
    parser.add_argument("--close-run-id", required=True)
    return parser


def account_digests(parser: argparse.ArgumentParser, pairs: list[str]) -> dict[str, str]:
    scopes = {}
    for arg in pairs:
        account, _, digest = arg.partition("=")
        if account in scopes or not account or not re.fullmatch("[0-9a-f]{64}", digest):
            parser.error("expected distinct ACCOUNT=SHA256 pairs")
        scopes[account] = digest
    return scopes


def selection_options(parser: argparse.ArgumentParser, args: argparse.Namespace) -> tuple[RelayClient, dict]:
    url = re.fullmatch(r"http://(?:127\.0\.0\.1|\[::1\]):([1-9][0-9]{0,4})/?", args.base_url)
    if not url or int(url[1]) > 65535:
        parser.error("use an explicit loopback HTTP port")
    scopes = account_digests(parser, args.scope)
    client = RelayClient(args.base_url, timeout=65, opener=request.build_opener(request.ProxyHandler({}), _LocalOnly()))
    return client, dict(
        snapshot_account_ids=args.snapshot_account_id, expected_scopes=scopes, trade_date=args.trade_date,
        open_run_id=args.open_run_id, capture_run_id=args.capture_run_id, close_run_id=args.close_run_id,
    )


def main(argv: list[str] | None = None) -> int:
    parser = selection_parser(__doc__)
    parser.add_argument("--preview", action="store_true", help="also calculate candidates with historical prices, without writing")
    args = parser.parse_args(argv)
    client, options = selection_options(parser, args)
    try:
        result = client.plan_securities_performance(**options)
    except (ValueError, RelayError, OSError, HTTPException) as exc:
        code = exc.code if isinstance(exc, RelayError) else "PLAN_UNAVAILABLE"
        print(json.dumps({"error": code, "read_only": True}), file=sys.stderr)
        return 1
    states = [row["status"] for row in result["plan"]["accounts"]]
    counts = {key: states.count(key) for key in ("preview_candidate", "existing_grouped", "review_required")}
    output = {**result, "counts": counts}
    if args.preview:
        previews = preview_accounts(client, result)
        output["previews"] = previews
        output["preview_counts"] = Counter(row["status"] for row in previews)
    print(json.dumps(output, ensure_ascii=False))
    if counts["review_required"] or any(row["status"] in ("blocked", "preview_error") for row in output.get("previews", [])):
        return 2
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
