"""Offline browser exercise driven by TestTerminalAccountBrowser's loopback server."""

import os
import sys
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import expect, sync_playwright


def verify(browser, base, width, height, *, notifications=False):
    page = browser.new_page(viewport={"width": width, "height": height})
    page.set_default_timeout(6000)
    errors = []
    calls = []
    page.on("pageerror", lambda err: errors.append(str(err)))
    paper_prefix = "/terminal-ledger"
    mismatch = False
    paper_cash = 222
    paper_positions = []
    asset_time = "2026-12-15T17:02:03Z"

    if notifications:
        page.add_init_script("""
            const NativeStream = window.EventSource;
            window.EventSource = class extends EventTarget {
                constructor(path) {
                    super();
                    if (!path.startsWith('/terminal-ledger/')) return new NativeStream(path);
                    this.path = path;
                    window.paperStream = this;
                }
                close() { this.closed = true; }
            };
            window.emitLedger = (type, accounts, reason) => {
                const data = JSON.stringify({type, account_ids: accounts, data: {reason}});
                window.paperStream.dispatchEvent(new MessageEvent(type, {data}));
            };
        """)

    def serve(route):
        url = urlsplit(route.request.url)
        path = url.path
        if url.netloc != urlsplit(base).netloc or route.request.method != "GET":
            errors.append(f"unexpected {route.request.method} {path}")
            return route.abort()
        if path == "/trade" or path.startswith("/assets/") or path == "/":
            return route.continue_()
        if path == "/favicon.ico":
            return route.fulfill(status=204)
        query = parse_qs(url.query)
        calls.append(path)
        if path == "/v1/status":
            data = {"status": "ok", "environment": "production", "dependencies": {}}
        elif path == "/v1/accounts":
            data = {"accounts": [
                dict(account_id=name, alias=f"实盘 {idx}", environment="production", asset_class="securities",
                     broker_id="huaxin", gateway_id=name, enabled=True, trading_enabled=not idx)
                for idx, name in enumerate(["live", "two", "three", "four", "five", "six"])
            ]}
        elif path.startswith("/v1/meridian/") or path.startswith("/v1/futures/"):
            data = {}
        elif path.endswith("/events/stream"):
            return route.fulfill(content_type="text/event-stream", body=": test\n\n")
        else:
            paper = path.startswith(paper_prefix + "/")
            account = "paper" if paper else "live"
            if path.endswith("/asset"):
                if not path.endswith(f"/{account}/asset"):
                    errors.append(f"crossed asset {path}")
                data = {"asset": {"account_id": "live" if mismatch else account, "cash_available": paper_cash if paper else 111,
                                  "updated_at": asset_time}}
            elif path.endswith("/positions") or path.endswith("/positions/history"):
                if f"/{account}/positions" not in path:
                    errors.append(f"crossed positions {path}")
                data = {"positions": paper_positions if paper else []}
            elif path.endswith(("/orders", "/transfers", "/fills")):
                if query.get("account_id") != [account]:
                    errors.append(f"crossed query {path}")
                data = {path.split("/")[-1]: []}
            else:
                errors.append(f"unexpected GET {path}")
                return route.abort()
        return route.fulfill(json={"ok": True, "data": data})

    page.route("**/*", serve)
    out = os.getenv("RELAY_TERMINAL_SCREENSHOTS")

    def screenshot(name):
        if out:
            page.screenshot(path=Path(out) / f"{name}-{width}.png")

    def check_frame():
        assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth + 1")
        for selector in ("#accountScopes", "#environmentBadge", "#accountTabs"):
            box = page.locator(selector).bounding_box()
            assert box and box["x"] >= 0 and box["x"] + box["width"] <= width + 1, (selector, box)

    try:
        page.goto(base + "/trade")
        expect(page.locator("#accountScopes")).to_contain_text("仿真 1")
        expect(page.locator("#environmentBadge")).to_have_text("实盘")
        expect(page.locator("#availableCash")).to_have_text("111.00")
        expect(page.locator(".ledger-times")).to_have_count(0)
        for kind, label in [("Asset", "资金"), ("Positions", "持仓"), ("Orders", "委托"), ("Fills", "成交")]:
            expect(page.locator(f"#refresh{kind}Button")).to_have_text("刷新" + label)
        check_frame()
        screenshot("live")
        page.fill("#priceInput", "99.99")
        with page.expect_navigation():
            page.click('[data-scope="test"]')
        expect(page.locator("#environmentBadge")).to_have_text("仿真 · 只读账本")
        expect(page.locator("#submitOrderButton")).to_be_disabled()
        expect(page.locator("#orderAccount")).to_have_value("paper")
        expect(page.locator("#availableCash")).to_have_text("222.00")
        expect(page.locator("#priceInput")).not_to_have_value("99.99")
        expect(page.locator('[data-view-link="batch"]')).not_to_be_visible()
        check_frame()
        screenshot("paper")
        expect(page.locator("#refreshPositionsButton")).to_have_text("重读账本")
        expect(page.locator("#refreshOrdersButton")).to_have_text("重读账本")
        expect(page.locator("#refreshAssetButton, #refreshFillsButton")).to_have_count(0)
        expect(page.locator("#ledgerAssetTime")).to_have_text("2026-12-16 01:02:03")
        expect(page.locator("#ledgerPositionTime")).to_have_text("--")
        calls.clear()
        page.click('[data-view-link="asset"]')
        paper_positions = [
            {"account_id": "paper", "symbol": "600002", "exchange": "SH", "quantity": 80, "sellable_qty": 60,
             "updated_at": "2026-12-16T10:03:15+08:00"},
            {"account_id": "paper", "symbol": "600001", "exchange": "SH", "quantity": 120, "sellable_qty": 100,
             "updated_at": "2026-12-16T02:03:14Z"},
        ]
        page.click("#refreshPositionsButton")
        expect(page.locator("#positionsBody .position-row")).to_have_count(2)
        expect(page.locator("#ledgerPositionTime")).to_have_text("2026-12-16 10:03:15")
        page.evaluate("document.querySelector('#orderForm').requestSubmit()")
        page.wait_for_function("document.querySelector('#cashAvailable').textContent.includes('222.00')")
        assert any(p.startswith(paper_prefix) for p in calls), calls
        assert all(p.startswith((paper_prefix, "/v1/meridian/")) or p == "/v1/status" for p in calls), calls
        assert "terminal_scope=test" in page.url
        expect(page.locator("#ledgerWarning")).to_be_hidden()
        assert "terminal_scope=test" in page.locator('[data-view-link="trade"]').get_attribute("href")
        check_frame()
        screenshot("paper-asset")
        paper_positions = None
        page.click("#refreshPositionsButton")
        expect(page.locator("#ledgerWarning")).to_be_visible()
        expect(page.locator("#positionsBody .empty-state")).to_have_text("持仓账本读取失败")
        expect(page.locator("#positionsPageInfo")).to_have_text("持仓数量未知")
        expect(page.locator("#ledgerPositionTime")).to_have_text("--")
        expect(page.locator("#positionsBody .position-row")).to_have_count(0)
        paper_positions = []
        page.click("#refreshPositionsButton")
        expect(page.locator("#ledgerWarning")).to_be_hidden()
        expect(page.locator("#positionsBody .empty-state")).to_contain_text("暂无")
        expect(page.locator("#positionsPageInfo")).to_contain_text("0 条")
        expect(page.locator("#positionsBody .position-row")).to_have_count(0)
        expect(page.locator("#ledgerPositionTime")).to_have_text("--")
        expect(page.locator("#ledgerAssetTime")).to_have_text("2026-12-16 01:02:03")
        if notifications:
            assert page.evaluate("paperStream.path") == paper_prefix + "/v1/events/stream?account_id=paper"
            paper_cash = 223
            asset_time = "2026-12-16T02:05:46.987Z"
            page.evaluate("emitLedger('relay.connected', ['paper'])")
            expect(page.locator("#footerRedis")).to_contain_text("通知已连接")
            expect(page.locator("#cashAvailable")).to_have_text("223.00")
            expect(page.locator("#ledgerAssetTime")).to_have_text("2026-12-16 10:05:46")
            calls.clear()
            paper_cash = 224
            page.evaluate("""() => {
                for (const accounts of [[], ['live'], ['live', 'paper']]) emitLedger('asset.changed', accounts);
            }""")
            page.wait_for_timeout(350)
            assert not any(p.endswith("/asset") for p in calls), calls
            page.evaluate("""() => {
                for (let i = 0; i < 20; i++) emitLedger('asset.changed', ['paper']);
            }""")
            expect(page.locator("#cashAvailable")).to_have_text("224.00")
            assert sum(p.endswith("/asset") for p in calls) == 1
            paper_positions = [{"account_id": "paper", "symbol": "600001", "exchange": "SH",
                                "quantity": 120, "sellable_qty": 100}]
            page.evaluate("emitLedger('positions.changed', ['paper'])")
            expect(page.locator("#positionsBody .position-row")).to_contain_text("600001")
            expect(page.locator("#ledgerPositionTime")).to_have_text("--")
            paper_positions = []
            page.evaluate("emitLedger('positions.changed', ['paper'])")
            expect(page.locator("#positionsBody .empty-state")).to_be_visible()
            expect(page.locator("#positionsBody .position-row")).to_have_count(0)
            expect(page.locator("#submitOrderButton")).to_be_disabled()
            page.evaluate("emitLedger('relay.gap', ['paper'], 'event_bridge_disconnected')")
            page.evaluate("emitLedger('relay.heartbeat', ['paper'])")
            expect(page.locator("#footerRedis")).to_contain_text("通知未连接")
            paper_positions = [{"account_id": "paper", "symbol": "600002", "exchange": "SH",
                                "quantity": 120, "sellable_qty": 100, "updated_at": "2026-12-16T02:06:45Z"}]
            page.click("#refreshPositionsButton")
            expect(page.locator("#ledgerPositionTime")).to_have_text("2026-12-16 10:06:45")
            paper_positions = []
            page.click("#refreshPositionsButton")
            expect(page.locator("#positionsBody .position-row")).to_have_count(0)
            expect(page.locator("#ledgerPositionTime")).to_have_text("--")
            expect(page.locator("#footerRedis")).to_contain_text("通知未连接")
            paper_cash = 222
            page.evaluate("emitLedger('relay.gap', ['paper'], 'event_bridge_reconnected')")
            expect(page.locator("#footerRedis")).to_contain_text("通知已连接")
            expect(page.locator("#cashAvailable")).to_have_text("222.00")
        else:
            expect(page.locator("#footerRedis")).to_contain_text("手动刷新")
        mismatch = True
        page.click("#refreshPositionsButton")
        expect(page.locator("#ledgerWarning")).to_be_visible()
        expect(page.locator("#ledgerAssetTime")).to_have_text("--")
        expect(page.locator("#cashAvailable")).not_to_have_text("222.00")
        mismatch = False
        page.click('[data-view-link="orders"]')
        check_frame()
        screenshot("paper-orders")
        page.click('[data-view-link="asset"]')
        with page.expect_navigation():
            page.click('[data-scope="production"]')
        expect(page.locator("#environmentBadge")).to_have_text("实盘")
        expect(page.locator("#cashAvailable")).to_have_text("111.00")
        assert not errors, errors
    except Exception:
        screenshot("error")
        print("browser:", errors, calls[-12:], file=sys.stderr)
        raise
    finally:
        page.close()


if __name__ == "__main__":
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for viewport in ((1440, 900), (390, 844)):
            verify(browser, sys.argv[1], *viewport)
        verify(browser, sys.argv[2], 1440, 900, notifications=True)
        browser.close()
