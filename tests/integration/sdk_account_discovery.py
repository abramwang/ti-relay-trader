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
        return io.BytesIO(json.dumps(self.bodies[key]).encode())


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
    if version != "source":
        return

    transport.bodies = bodies
    assert client.list_accounts(environment="production") == [live]
    paper, = client.list_accounts(environment="test", asset_class="securities")
    assert (paper.account_id, paper.environment, paper.asset_class) == ("paper-001", "test", "securities")
    assert client.list_accounts(environment="all") == [live, paper]

    client.account_id = live.account_id
    pending = client.get_command_status("waiting")
    assert pending.state == "pending" and not pending.terminal and not pending.account_id
    observed = client.get_command_status("observed", account_id=paper.account_id)
    assert observed.success and observed.terminal and observed.account_id == paper.account_id
    assert observed.replies[0].account_id == paper.account_id

    key = directory + "?asset_class=securities&environment=test"
    for wrong in (legacy, bodies[directory], bodies[directory + "?environment=all"]):
        transport.requests.clear()
        transport.bodies = {key: wrong, directory: bodies[directory]}
        try:
            client.list_accounts(environment="test", asset_class="securities")
        except RelayError as error:
            assert error.code == "ACCOUNT_SCOPE_MISMATCH"
        else:
            raise AssertionError("unverified test selection returned accounts")
        assert transport.requests == [key], "must not retry against the default production directory"


if __name__ == "__main__":
    sdk = sys.argv[1]
    with tempfile.TemporaryDirectory() as tmp:
        source = ROOT / "sdk/python" if sdk == "source" else published_sdk(sdk, Path(tmp))
        sys.path.insert(0, str(source))
        check(sdk, json.load(sys.stdin))
