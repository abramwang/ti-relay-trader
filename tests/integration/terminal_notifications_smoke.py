"""Explicit read-only browser smoke test against a deployed TEST ledger portal."""

import argparse
import json
import re
from collections import Counter
from datetime import datetime, timedelta, timezone
from urllib.parse import parse_qs, urlencode, urlsplit

from playwright.sync_api import sync_playwright


def ledger_time(value):
    if not value or value.startswith("0001-"):
        return "--"
    at = datetime.fromisoformat(value.replace("Z", "+00:00"))
    return at.astimezone(timezone(timedelta(hours=8))).strftime("%Y-%m-%d %H:%M:%S")


def check(browser, origin, account):
    prefix = "/terminal-ledger/v1/"
    reads = {f"accounts/{account}/asset", f"accounts/{account}/positions", "orders", "fills", "transfers"}
    complete = Counter()
    streams = {}
    events = []
    errors = []
    latest = {}
    page = browser.new_page(service_workers="block")

    def guard(route):
        req = route.request
        url = urlsplit(req.url)
        path = url.path
        allowed = req.method == "GET" and f"{url.scheme}://{url.netloc}" == origin
        if path.startswith(prefix):
            key = path[len(prefix):]
            ids = parse_qs(url.query, keep_blank_values=True).get("account_id")
            allowed &= key in reads or key in {"events/stream", "history/orders", "history/fills"}
            allowed &= ids == [account] or (key.startswith("accounts/") and ids is None)
        else:
            allowed &= path in {"/trade", "/favicon.ico", "/v1/accounts", "/v1/status"} or path.startswith(("/assets/", "/v1/meridian/"))
        if not allowed:
            errors.append("unexpected request blocked")
            return route.abort()
        return route.continue_()

    def requested(message):
        url = urlsplit(message["request"]["url"])
        if url.path == prefix + "events/stream":
            streams[message["requestId"]] = "ledger"
        elif url.path.startswith("/v1/meridian/stream/"):
            streams[message["requestId"]] = "market"

    def received(message):
        stream = streams.get(message["requestId"])
        if stream == "market":
            return
        if stream != "ledger":
            errors.append("unexpected SSE connection")
            return
        body = json.loads(message["data"])
        if body.get("account_ids") != [account] or body.get("type") != message["eventName"]:
            errors.append("wrong event scope")
        if message["eventName"] in ("relay.connected", "relay.heartbeat"):
            events.append(message["eventName"])

    def response(res):
        path = urlsplit(res.url).path
        if not path.startswith(prefix):
            return
        key = path[len(prefix):]
        if res.status != 200:
            errors.append(f"ledger HTTP {res.status}")
        elif key in reads:
            latest[key] = res
            complete[key] += 1

    try:
        page.route("**/*", guard)
        page.on("pageerror", lambda _: errors.append("browser error"))
        page.on("response", response)
        cdp = page.context.new_cdp_session(page)
        cdp.send("Network.enable")
        cdp.on("Network.requestWillBeSent", requested)
        cdp.on("Network.eventSourceMessageReceived", received)
        query = urlencode({"terminal_scope": "test", "terminal_account": account})
        page.goto(f"{origin}/trade?{query}", wait_until="domcontentloaded", timeout=20000)
        for _ in range(120):
            if errors or (all(complete[key] >= 2 for key in reads) and "relay.heartbeat" in events):
                break
            page.wait_for_timeout(250)
        if errors:
            raise RuntimeError(sorted(set(errors)))
        counts = sorted(complete[key] for key in reads)
        if events[:2] != ["relay.connected", "relay.heartbeat"] or min(counts) < 2:
            raise RuntimeError(f"SSE handshake or rereads incomplete: events={events}, reads={counts}")
        if not page.evaluate("""id => document.body.dataset.testLedger === "true"
                && document.body.dataset.ledgerEvents === "true"
                && document.querySelector("#orderAccount").value === id
                && document.querySelector("#submitOrderButton").disabled
                && document.querySelector("#ledgerWarning").hidden
                && document.querySelector("#footerRedis").textContent.includes("通知已连接")""", account):
            raise RuntimeError("TEST ledger is incomplete, disconnected or not read-only")
        page.click('[data-view-link="asset"]', timeout=6000)
        button = page.locator("#refreshPositionsButton")
        if button.inner_text(timeout=5000) != "重读账本" or page.locator("#refreshAssetButton, #refreshFillsButton").count():
            raise RuntimeError("unexpected refresh controls")
        before = complete.copy()
        latest.clear()
        button.click(timeout=5000)
        for _ in range(60):
            page.wait_for_timeout(200)
            if errors:
                raise RuntimeError(sorted(set(errors)))
            if not all(complete[key] > before[key] for key in reads):
                continue
            # Read bodies here, not in a response handler that can outlive page.close().
            asset = latest[f"accounts/{account}/asset"].json()["data"]["asset"]
            data = latest[f"accounts/{account}/positions"].json()["data"]
            positions = data["positions"]
            if asset["account_id"] != account or any(row["account_id"] != account for row in positions):
                raise RuntimeError("wrong ledger account")
            position_time = max((ledger_time(row.get("updated_at")) for row in positions), default="--")
            display = page.evaluate("""() => ({
                asset: document.querySelector("#ledgerAssetTime").textContent,
                positions: document.querySelector("#ledgerPositionTime").textContent,
                rows: document.querySelectorAll("#positionsBody .position-row").length,
                singlePage: document.querySelector("#positionsNextPage").disabled,
                healthy: document.querySelector("#ledgerWarning").hidden &&
                  document.querySelector("#submitOrderButton").disabled
            })""")
            if not display["healthy"] or ledger_time(asset.get("updated_at")) != display["asset"]:
                continue
            # Only a full result can be compared directly with a sorted page.
            if display["singlePage"] and (data.get("next_cursor") or len(positions) != display["rows"]
                                          or position_time != display["positions"]):
                continue
            if errors:
                raise RuntimeError(sorted(set(errors)))
            print(f"PASS: scoped SSE + heartbeat, streams={sorted(set(streams.values()))}, reads={counts}, "
                  f"manual GET reread, asset time, single-page positions verified={display['singlePage']}, submit disabled")
            break
        else:
            raise RuntimeError("ledger reread or timestamps not verified")
    finally:
        page.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--origin", required=True)
    parser.add_argument("--account", required=True)
    args = parser.parse_args()
    if not re.fullmatch(r"https?://[A-Za-z0-9.-]+(?::[0-9]+)?", args.origin) or not args.account.isascii() or not args.account.isdigit():
        parser.error("expected an explicit HTTP(S) origin without a path and a numeric TEST account")
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        try:
            check(browser, args.origin, args.account)
        finally:
            browser.close()
