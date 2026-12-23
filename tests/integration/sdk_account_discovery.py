"""Offline client side of TestSecuritiesAccountSDKCompatibility (Go supplies the HTTP bodies)."""

from __future__ import annotations

import hashlib
import io
import json
import sys
import tarfile
import tempfile
from pathlib import Path
from urllib.parse import parse_qsl, urlencode, urlsplit


ROOT = Path(__file__).resolve().parents[2]


def published_sdk(version: str, dest: Path) -> Path:
    name = f"relay-sdk-{version}.tar.gz"
    manifest = (ROOT / "cmd/relay-docs/public-sdk.sha256").read_text().splitlines()
    package = (ROOT / "public/sdk" / name).read_bytes()
    assert f"{hashlib.sha256(package).hexdigest()}  {name}" in manifest
    module = dest / "relay_sdk"
    module.mkdir()
    with tarfile.open(fileobj=io.BytesIO(package), mode="r:gz") as archive:
        for entry in archive:
            path = Path(entry.name)
            if path.parent == Path(f"relay_sdk-{version}/relay_sdk") and path.suffix == ".py":
                assert entry.isfile()
                (module / path.name).write_bytes(archive.extractfile(entry).read())
    return dest


class Directory:
    def __init__(self, bodies):
        self.bodies = bodies
        self.requests = []

    def open(self, request, *, timeout):
        url = urlsplit(request.full_url)
        assert request.get_method() == "GET"
        query = urlencode(sorted(parse_qsl(url.query, keep_blank_values=True)))
        key = url.path + ("?" + query if query else "")
        self.requests.append(key)
        response = io.BytesIO(json.dumps(self.bodies[key]).encode())
        response.status = 200
        return response


def check(version, bodies):
    from relay_sdk import RelayClient, RelayError, __version__

    if version != "source":
        assert __version__ == version
    transport = Directory(bodies)
    client = RelayClient("http://relay.invalid", opener=transport)
    live, = client.list_accounts()
    directory = "/v1/accounts"
    assert transport.requests == [directory]
    assert (live.account_id, live.broker_id, live.gateway_id) == ("live-001", "huaxin", "live-001")
    assert live.enabled and not live.simulated and not live.trading_enabled
    assert live.raw["alias"] == "alias-live-001"

    # Pre-profile servers have no scope echo and may ignore unknown query parameters.
    legacy_fields = ("account_id", "broker_id", "gateway_id", "enabled", "simulated", "trading_enabled", "alias")
    legacy = {"ok": True, "data": {"accounts": [{k: live.raw[k] for k in legacy_fields}]}}
    transport.bodies = {directory: legacy}
    old, = client.list_accounts()
    assert old.account_id == live.account_id and old.raw["alias"] == live.raw["alias"]
    if version == "0.1.43":
        return

    transport.bodies = bodies
    assert client.list_accounts(environment="production") == [live]
    paper, = client.list_accounts(environment="test", asset_class="securities", require_profiled=True)
    assert (paper.account_id, paper.environment, paper.asset_class) == ("paper-001", "test", "securities")
    assert client.list_accounts(environment="all") == [live, paper]

    path = "/v1/accounts/paper-001/status"
    client.account_id = paper.account_id
    status = client.get_account_status(expected_environment="test", required_capabilities=["ledger.cursor_pagination.v1"])
    assert status.status == "ok" and status.account.account_id == paper.account_id
    assert status.account.environment == "test" and status.schema.supports("ledger.cursor_pagination.v1")
    readiness = client.get_account_readiness(force=True, expected_account=status.account)
    assert readiness.trade_date == "2026-12-21" and readiness.accepting_cancel_commands is True
    assert not readiness.order_entry_ready
    original = bodies[path]["data"]
    degraded = {**original, "status": "degraded", "dependencies": {
        **original["dependencies"], "worker": {"configured": True, "status": "error"},
    }}
    transport.bodies = {path: {"ok": True, "data": degraded}}
    assert client.get_account_status(expected_environment="test").status == "degraded"
    for change, code in (
        ({"account": live.raw}, "ACCOUNT_SCOPE_MISMATCH"),
        ({"account": {**paper.raw, "environment": "production"}}, "ACCOUNT_SCOPE_MISMATCH"),
        ({"account": {**paper.raw, "trading_enabled": "false"}}, "ACCOUNT_SCOPE_MISMATCH"),
        ({"capabilities": []}, "CAPABILITY_MISSING"),
        ({"version": "unknown"}, "SCHEMA_VERSION_MISMATCH"),
        ({"dependencies": {}}, "INVALID_ACCOUNT_STATUS"),
        ({"dependencies": degraded["dependencies"]}, "INVALID_ACCOUNT_STATUS"),
    ):
        transport.bodies = {path: {"ok": True, "data": {**original, **change}}}
        transport.requests.clear()
        try:
            client.get_account_status(expected_environment="test", required_capabilities=["ledger.cursor_pagination.v1"])
        except RelayError as error:
            assert error.code == code
        else:
            raise AssertionError("unverified account status accepted")
        assert transport.requests == [path]
    ready = "/v1/accounts/paper-001/readiness?force=true"
    row = bodies[ready]["data"]["readiness"]
    transport.bodies = {ready: {"ok": True, "data": {"readiness": {**row, "gateway_id": "other"}}}}
    try:
        client.get_account_readiness(force=True, expected_account=status.account)
    except RelayError as error:
        assert error.code == "ACCOUNT_SCOPE_MISMATCH"
    else:
        raise AssertionError("gateway drift accepted")
    transport.bodies = bodies
    client.account_id = live.account_id
    pending = client.get_command_status("waiting")
    assert pending.state == "pending" and not pending.terminal and not pending.account_id
    observed = client.get_command_status("observed", account_id=paper.account_id)
    assert observed.success and observed.terminal and observed.account_id == paper.account_id
    assert observed.replies[0].account_id == paper.account_id

    key = directory + "?asset_class=securities&environment=test"
    unprofiled = {"ok": True, "data": {**bodies[key]["data"], "scope": {**bodies[key]["data"]["scope"], "profiled": False}}}
    for wrong in (legacy, unprofiled, bodies[directory], bodies[directory + "?environment=all"]):
        transport.requests.clear()
        transport.bodies = {key: wrong, directory: bodies[directory]}
        try:
            client.list_accounts(environment="test", asset_class="securities", require_profiled=True)
        except RelayError as error:
            assert error.code == "ACCOUNT_SCOPE_MISMATCH"
        else:
            raise AssertionError("unverified test selection returned accounts")
        assert transport.requests == [key], "must not retry against the default production directory"


def check_snapshot_runs(bodies):
    from relay_sdk import RelayClient

    transport = Directory(bodies)
    client = RelayClient("http://relay.invalid", opener=transport)
    for job in ("pre_open_init", "post_close_capture", "post_close_settlement"):
        day = "2026-10-13" if job == "pre_open_init" else "2026-10-12"
        runs = client.list_job_runs(job_names=[job], account_ids=["00000009"], limit=1,
                                    trade_date=day, expected_environment="test")
        assert len(runs) == 1 and runs[0]["status"] == "succeeded"
        if job == "post_close_capture":
            source = runs[0]["run_id"]
        if job == "post_close_settlement":
            assert runs[0]["report"]["capture_run_id"] == source
    assert len(transport.requests) == 3


def check_baseline(pages, kind):
    from relay_sdk import RelayClient

    bodies = {}
    for page in pages:
        q = page["data"]["query"]
        assert "account_ids" not in q
        params = {k: q[k] for k in ("baseline_id", "cursor", "limit", "snapshot_type", "trade_date") if q[k]}
        bodies[f"/v1/accounts/{q['account_id']}/positions/baseline?{urlencode(sorted(params.items()))}"] = page
    transport = Directory(bodies)
    client = RelayClient("http://relay.invalid", opener=transport, account_id="00000009")
    options = {"snapshot_type": "open"} if kind == "open" else {}
    day = "2026-10-13" if kind == "open" else "2026-10-12"
    result = client.get_position_baseline(trade_date=day, expected_environment="test", **options)
    assert result.baseline.snapshot_type == kind
    assert result.baseline.is_complete and len(result.positions) == 501
    assert len(transport.requests) == 2


def check_day(samples):
    from relay_sdk import RelayClient

    for environment, data in zip(("test", "production"), samples, strict=True):
        base = "/v1/accounts/00030484/baselines/"
        fixed = base + data["manifest"]["baseline_id"]
        replies = {
            "/v1/schema": {"version": "relay.trading.v1alpha1", "capabilities": ["accounts.current_baseline.v1"]},
            base + "current?trade_date=20261119": data["manifest"],
            fixed: data["manifest"],
            fixed + "/validity": data["validity"],
        }
        for resource in data["manifest"]["resources"]:
            replies[fixed + "/" + resource + "?limit=500"] = data[resource]
        transport = Directory({k: {"ok": True, "data": v} for k, v in replies.items()})
        client = RelayClient("http://relay.invalid", opener=transport, account_id="00030484")
        expected = {"expected_environment": environment, "trade_date": "2026-11-19"}
        current = client.get_current_account_baseline(**expected)
        pinned = client.get_account_baseline(baseline_id=current.baseline_id, **expected)
        assert pinned.resources == current.resources and pinned.manifest == current.manifest
        coverage = pinned.manifest["consistency"]["fill_coverage"]
        assert coverage["policy"] == "huaxin_cash_equity_day.v1"
        assert coverage["matched_fills"] == len(pinned.resources["fills"]) == len(data["fills"]["items"])
        assert coverage["fee_reconciliation_verified"] is False


def check_day_failure(url, day):
    from relay_sdk import AccountBaselineReadError, RelayClient

    client = RelayClient(url, account_id="a")
    try:
        client.get_current_account_baseline(trade_date=day, expected_environment="test")
    except AccountBaselineReadError as exc:
        assert exc.status_code == 409 and exc.code == "ACCOUNT_BASELINE_UNAVAILABLE"
        assert exc.raw_response["error"]["detail"]["reasons"] == ["four_queries_required"]
        assert exc.request_id
    else:
        raise AssertionError("unverified collection was accepted")


def check_refresh(bodies, sdk):
    from relay_sdk import RelayClient

    explicit_key = sdk in ("0.1.47", "0.1.48", "0.1.49", "0.1.50", "0.1.51")

    class Refresh(Directory):
        def open(self, request, *, timeout):
            path = urlsplit(request.full_url)
            if path.path.endswith("/refresh"):
                assert request.get_method() == "POST" and not path.query and not request.data
                if explicit_key and len(self.requests) < 11:
                    assert request.get_header("X-request-id") == self.bodies[path.path]["data"]["request_id"]
                self.requests.append(path.path)
                return io.BytesIO(json.dumps(self.bodies[path.path]).encode())
            return super().open(request, timeout=timeout)

    transport = Refresh(bodies)
    client = RelayClient("http://relay.invalid", opener=transport, account_id="00000003")
    status = client.get_account_status(expected_environment="test", required_capabilities=["accounts.query_refresh.v1"])
    assert not status.account.trading_enabled
    for name in ("asset", "fills", "orders", "positions", "fees"):
        key = bodies[f"/v1/accounts/{client.account_id}/{name}/refresh"]["data"]["request_id"]
        receipt = getattr(client, "refresh_" + name)(**({"request_id": key} if explicit_key else {}))
        assert receipt.request_id and receipt.message_id and receipt.account_id == client.account_id
        assert receipt.stream_id == receipt.published["stream_id"] and not receipt.replayed
        result = client.wait_for_refresh(receipt) if explicit_key else client.get_command_status(receipt.message_id)
        assert result.action == receipt.action and result.success and result.terminal and not result.contradictory
    assert len(transport.requests) == len(set(transport.requests)) == 11
    if sdk != "0.1.44":
        path = f"/v1/accounts/{client.account_id}/positions"
        msg = bodies[path + "/refresh"]["data"]["message_id"]
        assert client.get_positions_raw(refresh=True) == []
        assert transport.requests[11:] == [
            path + "/refresh", f"/v1/command-status/{msg}?account_id={client.account_id}", path + "?enrich=false&limit=500",
        ]
    if sdk in ("0.1.48", "0.1.49", "0.1.50", "0.1.51"):
        path = next(k for k in bodies if "/fees?" in k)
        day = dict(parse_qsl(urlsplit(path).query))["trade_date"]
        page, = client.iter_order_fee_pages(trade_date=day, gateway_order_id="sample-filled")
        assert page.is_complete and page.request_id and page.count == 1
        fee, = page.items
        assert fee.raw["origin_message_id"] == receipt.message_id and receipt.action == "fee.list.query"
        assert fee.fee_complete and fee.association_complete and fee.record_scope == "order"
        assert fee.fee_source == "broker_order_fund_detail" and fee.total_fee == 0.15


def check_budget(bodies):
    from datetime import datetime
    from unittest.mock import patch
    from relay_sdk import RelayClient

    account = "00000004"
    path = f"/v1/accounts/{account}/order-traffic"
    transport = Directory(bodies)
    client = RelayClient("http://relay.invalid", opener=transport, account_id=account)
    status = client.get_account_status(expected_environment="test",
                                       required_capabilities=["accounts.fee_rules.v1", "accounts.order_traffic.v1"])
    fees = client.get_fee_rules(expected_account=status.account, effective_on="20261010")
    assert fees.is_complete and len(fees.rules) == 1 and fees.rules[0].minimum_commission == 5
    # Offline replay at the server response time, independent of process startup.
    with patch("relay_sdk.order_traffic.datetime") as clock:
        clock.now.return_value = datetime.fromisoformat(bodies[path]["time"].replace("Z", "+00:00"))
        traffic = client.get_order_traffic(expected_account=status.account, trade_date=bodies[path]["data"]["trade_date"])
    assert traffic["complete"] and traffic["counts"]["orders"] == 0
    assert traffic["remaining"]["daily"] == 2 and len(transport.requests) == 3


def check_single_order(action, response):
    from relay_sdk import RelayClient

    class Orders(Directory):
        def open(self, request, *, timeout):
            url = urlsplit(request.full_url)
            assert request.get_method() == "POST" and not url.query
            assert url.path == ("/v1/orders" if action == "submit" else "/v1/orders/sample/cancel")
            self.requests.append(request.data)
            return io.BytesIO(json.dumps(response).encode())

    transport = Orders({})
    client = RelayClient("http://relay.invalid", opener=transport, account_id="00000004")
    if action == "submit":
        receipt = client.submit_order(
            symbol="515300", exchange="SH", side="B", offset_type="O", price=1.243, qty=100,
            gateway_order_id="sample", client_order_id="client", strategy_id="strategy", idempotency_key="submit-key",
        )
    else:
        receipt = client.cancel_order("sample", cancel_id="cancel1", idempotency_key="cancel-key")
    assert receipt.account_id == client.account_id and receipt.message_id and receipt.stream_id and not receipt.replayed
    assert len(transport.requests) == 1
    sys.stdout.buffer.write(transport.requests[0])


if __name__ == "__main__":
    sdk = sys.argv[1]
    with tempfile.TemporaryDirectory() as tmp:
        source = ROOT / "sdk/python" if sdk == "source" else published_sdk(sdk, Path(tmp))
        sys.path.insert(0, str(source))
        if sys.argv[2:] in (["close"], ["open"]):
            check_baseline(json.load(sys.stdin), sys.argv[2])
        elif sys.argv[2:] == ["snapshot-runs"]:
            check_snapshot_runs(json.load(sys.stdin))
        elif sys.argv[2:] == ["day"]:
            check_day(json.load(sys.stdin))
        elif sys.argv[2:3] == ["day-error"]:
            check_day_failure(*sys.argv[3:])
        elif sys.argv[2:] == ["refresh"]:
            check_refresh(json.load(sys.stdin), sdk)
        elif sys.argv[2:] == ["budget"]:
            check_budget(json.load(sys.stdin))
        elif sys.argv[2:] in (["submit"], ["cancel"]):
            check_single_order(sys.argv[2], json.load(sys.stdin))
        else:
            check(sdk, json.load(sys.stdin))
