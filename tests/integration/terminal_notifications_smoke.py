"""Explicit read-only browser smoke test against a deployed TEST ledger portal."""

import argparse
import json
import re
from collections import Counter
from urllib.parse import parse_qs, urlencode, urlsplit

from playwright.sync_api import sync_playwright


def check(browser, origin, account):
    prefix = "/terminal-ledger/v1/"
    reads = {f"accounts/{account}/asset", f"accounts/{account}/positions", "orders", "fills", "transfers"}
    complete = Counter()
    streams = {}
    events = []
    errors = []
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
        print(f"PASS: scoped SSE connected + heartbeat, streams={sorted(set(streams.values()))}, reads={counts}, submit disabled")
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
