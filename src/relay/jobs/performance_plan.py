"""Inspect one grouped securities day. Never run or persist a daily job."""

from __future__ import annotations

import argparse
import json
import re
import sys
from urllib import request

from relay_sdk import RelayClient, RelayError


class _LocalOnly(request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("--base-url", required=True, help="grouped loopback API, with explicit port")
    parser.add_argument("--trade-date", required=True)
    parser.add_argument("--snapshot-account-id", required=True, action="append", help="repeat for the full capture group")
    parser.add_argument("--scope", required=True, action="append", metavar="ACCOUNT=SHA256",
                        help="repeat for each independently verified performance ledger")
    parser.add_argument("--open-run-id", required=True)
    parser.add_argument("--capture-run-id", required=True)
    parser.add_argument("--close-run-id", required=True)
    args = parser.parse_args(argv)
    url = re.fullmatch(r"http://(?:127\.0\.0\.1|\[::1\]):([1-9][0-9]{0,4})/?", args.base_url)
    if not url or int(url[1]) > 65535:
        parser.error("use an explicit loopback HTTP port")
    scopes = {}
    for arg in args.scope:
        account, _, digest = arg.partition("=")
        if account in scopes or not account or not re.fullmatch("[0-9a-f]{64}", digest):
            parser.error("expected distinct ACCOUNT=SHA256 pairs")
        scopes[account] = digest
    client = RelayClient(args.base_url, timeout=65, opener=request.build_opener(request.ProxyHandler({}), _LocalOnly()))
    try:
        result = client.plan_securities_performance(
            snapshot_account_ids=args.snapshot_account_id, expected_scopes=scopes, trade_date=args.trade_date,
            open_run_id=args.open_run_id, capture_run_id=args.capture_run_id, close_run_id=args.close_run_id,
        )
    except (ValueError, RelayError) as exc:
        code = exc.code if isinstance(exc, RelayError) else "INVALID_SELECTION"
        print(json.dumps({"error": code, "read_only": True}), file=sys.stderr)
        return 1
    states = [row["status"] for row in result["plan"]["accounts"]]
    counts = {key: states.count(key) for key in ("preview_candidate", "existing_grouped", "review_required")}
    print(json.dumps({**result, "counts": counts}, ensure_ascii=False))
    return 2 if counts["review_required"] else 0


if __name__ == "__main__":
    raise SystemExit(main())
