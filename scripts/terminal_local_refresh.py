"""One authorized Huaxin TEST terminal refresh on this host. Default: GET only."""

import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import stat
from urllib.parse import parse_qs, urlsplit


ORIGIN = "http://127.0.0.1:9092"
BATCH = re.compile(r"web-[0-9a-f]{32}")
INTENT = "refresh-test-asset-positions"


def require(condition):
    if not condition:
        raise ValueError("local TEST check failed")


def private_file(path):
    info = path.lstat()
    require(info.st_uid == os.geteuid() and stat.S_ISREG(info.st_mode)
            and stat.S_IMODE(info.st_mode) == 0o400 and info.st_size <= 8192)
    return path.read_text(encoding="ascii")


def binding(directory, account):
    info = directory.lstat()
    require(directory.is_absolute() and directory.resolve() == directory and stat.S_ISDIR(info.st_mode)
            and info.st_uid == os.geteuid() and stat.S_IMODE(info.st_mode) == 0o700)
    options = json.loads(private_file(directory / "query.json"))
    key = private_file(directory / "operator.key")
    require(re.fullmatch(r"[0-9]{1,32}", account) and options["account_id"] == account
            and options["origin"] == ORIGIN and options["access_mode"] == "query"
            and re.fullmatch(r"[0-9a-f]{64}", key)
            and hashlib.sha256(key.encode()).hexdigest() == options["proxy_token_sha256"])
    return key


def reserve(path, batch):
    # A timeout or process exit after this point permits inspection, never a second click.
    require(BATCH.fullmatch(batch))
    with os.fdopen(os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o400), "wb") as f:
        f.write(batch.encode("ascii"))
        f.flush()
        os.fsync(f.fileno())
    fd = os.open(path.parent, os.O_DIRECTORY | os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


class Refresh:
    def __init__(self, directory, account):
        self.key = binding(directory, account)
        self.marker = directory / "refresh.batch"
        self.account = account
        self.selection = "/trade?terminal_scope=test&terminal_account=" + account
        self.prefix = "/terminal-query/v1/accounts/" + account
        self.armed = False
        self.blocked = False
        self.result = None

    def request(self, path, *, submit=False):
        # Dedicated client, no redirects, shell proxy, retry or browser-visible secret.
        headers = {"X-Relay-Test-Query-Access": self.key}
        if submit:
            headers.update({"Origin": ORIGIN, "X-Relay-Intent": INTENT})
        conn = http.client.HTTPConnection("127.0.0.1", urlsplit(ORIGIN).port, timeout=42)
        try:
            conn.request("POST" if submit else "GET", path, headers=headers)
            response = conn.getresponse()
            body = response.read(2 << 20)
            require(response.status == (204 if path.endswith("/access") else 200)
                    and response.getheader("Cache-Control") == "no-store"
                    and response.getheader("X-Relay-Test-Query-Access") is None
                    and len(body) < 2 << 20 and self.key.encode() not in body)
            if path == self.selection or path.endswith("/access"):
                require(response.getheader("X-Relay-Test-Query-Mode") == "query")
            return body
        finally:
            conn.close()

    def read_result(self, batch, *, submit=False):
        require(BATCH.fullmatch(batch))
        raw = self.request(self.prefix + "/refresh/" + batch, submit=submit)
        result = json.loads(raw)
        require(result["account_id"] == self.account and result["batch"] == batch)
        self.result = result
        return raw

    def guard(self, route):
        req = route.request
        try:
            require(req.url.startswith(ORIGIN + "/") and req.post_data_buffer in (None, b""))
            path = req.url[len(ORIGIN):]
            if req.method == "POST":
                require(self.armed and not self.blocked)
                self.armed = False
                prefix = self.prefix + "/refresh/"
                require(path.startswith(prefix) and req.headers.get("origin") == ORIGIN
                        and req.headers.get("x-relay-intent") == INTENT)
                batch = path[len(prefix):]
                reserve(self.marker, batch)
                raw = self.read_result(batch, submit=True)
                return route.fulfill(body=raw, content_type="application/json")
            require(req.method == "GET")
            if path == self.selection:
                return route.fulfill(body=self.request(path), content_type="text/html; charset=utf-8",
                                     headers={"Cache-Control": "no-store"})
            url = urlsplit(req.url)
            if url.path.startswith("/terminal-ledger/v1/"):
                part = url.path.removeprefix("/terminal-ledger/v1/")
                ids = parse_qs(url.query, keep_blank_values=True).get("account_id")
                require((part in {f"accounts/{self.account}/asset", f"accounts/{self.account}/positions"} and not ids)
                        or (part in {"events/stream", "orders", "fills", "transfers", "history/orders",
                                     "history/fills"} and ids == [self.account]))
            else:
                require(url.path in {"/v1/accounts", "/v1/status", "/favicon.ico"}
                        or url.path.startswith(("/assets/", "/v1/meridian/")))
            return route.continue_()
        except Exception:
            self.blocked = True
            return route.abort()

    def run(self, action):
        require(action in ("check", "execute", "inspect"))
        self.request(self.prefix + "/access")
        if action == "inspect":
            self.read_result(private_file(self.marker))
            return self.summary()
        if action == "execute":
            require(not os.path.lexists(self.marker))
        from playwright.sync_api import sync_playwright

        with sync_playwright() as playwright:
            browser = playwright.chromium.launch(headless=True)
            try:
                page = browser.new_page(service_workers="block")
                page.context.route("**/*", self.guard)
                page.goto(ORIGIN + self.selection, wait_until="domcontentloaded", timeout=15000)
                page.click('[data-view-link="asset"]', timeout=6000)
                page.wait_for_function("""id => document.body.dataset.testLedger === "true"
                    && document.body.dataset.selectedAccount === id
                    && document.querySelector("#orderAccount").value === id
                    && document.querySelector("#submitOrderButton").disabled
                    && document.querySelector("#ledgerWarning").hidden
                    && document.querySelector("#footerRedis").textContent.includes("通知已连接")
                    && document.querySelector("#testQueryButton")?.dataset.origin === location.origin
                    && !document.querySelector("#testQueryButton").disabled""",
                    arg=self.account, timeout=15000)
                button = page.locator("#testQueryButton")
                require(not self.blocked and button.inner_text() == "查询柜台")
                if action == "check":
                    return {"state": "page_verified", "clicked": False}
                self.armed = True
                button.click(timeout=5000)
                page.wait_for_function("""() => !document.querySelector("#testQueryButton").disabled""",
                                       timeout=50000)
                require(not self.blocked and self.result is not None)
                summary = self.summary()
                if summary["state"] == "completed":
                    expected = f"柜台已回 · 资金 1 条 · 持仓 {summary['positions']} 条"
                    require(page.locator("#testQueryStatus").inner_text() == expected)
                return summary
            finally:
                self.armed = False
                browser.close()

    def summary(self):
        result = self.result
        state = result["state"]
        require(state in {"completed", "failed", "pending", "unknown", "incomplete", "blocked", "ready"})
        output = {"state": state, "batch": result["batch"]}
        if state == "completed":
            a, p = result["asset"], result["positions"]
            require(a["state"] == p["state"] == "completed" and type(a["rows"]) is int and a["rows"] == 1
                    and type(p["rows"]) is int and p["rows"] >= 0)
            output.update(asset=1, positions=p["rows"])
        return output


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--directory", required=True, type=Path)
    parser.add_argument("--account", required=True)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--execute", dest="action", action="store_const", const="execute")
    mode.add_argument("--inspect", dest="action", action="store_const", const="inspect")
    args = parser.parse_args()
    try:
        output = Refresh(args.directory, args.account).run(args.action or "check")
    except Exception:
        parser.exit(1, "Stopped. If refresh.batch exists, inspect it; do not repeat execution.\n")
    print(json.dumps(output))
    raise SystemExit(0 if output["state"] in {"page_verified", "completed"} else 1)
