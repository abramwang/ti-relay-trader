"""Offline browser exercise driven by TestTerminalAccountBrowser's loopback server."""

import os
import re
import sys
from http.client import HTTPConnection
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import expect, sync_playwright


def verify(browser, base, width, height, *, notifications=False, authorized=False, controls=False, standard=False):
    page = browser.new_page(viewport={"width": width, "height": height})
    intranet = urlsplit(base).hostname == "terminal.test"
    page.set_default_timeout(6000)
    errors = []
    calls = []
    refreshes = []
    actions = []
    counter_days = {"00000002": "2045-08-06", "00000003": "2046-08-16"}
    counter_calls = {account: [] for account in counter_days}
    ordinary_calls = []
    policy = dict(account="paper", day="2026-12-18", revision=1, paused=False, key="snapshot",
                  counts=dict(orders=22, cancels=4, second=0), limits=dict(daily=1000, second=20, cancel_bp=10000),
                  heartbeat_checkpoint_matched=True,
                  gateway=dict(heartbeat="fresh", at="2026-12-18T02:15:40Z", credential_version=1,
                               order_snapshot_ready=True, broker=True, session="S", submit=True, cancel=True),
                  cancel_exclusions={"old": "other_session", "unknown": "missing_session", "pending": "cancel_pending"},
                  targets=[dict(id="A", security="600000.SH", qty=100), dict(id="B", security="600001.SH", qty=200)])
    page.on("pageerror", lambda err: errors.append(str(err)))
    paper_prefix = "" if standard else "/terminal-ledger"
    mismatch = False
    paper_cash = 222
    paper_positions = []
    asset_time = "2026-12-15T17:02:03Z"
    capture_done = False
    page.add_init_script("""
        const interval = window.setInterval;
        window.setInterval = (fn, ms, ...args) => {
            if (ms === 10000) window.checkStatus = fn;
            return interval(fn, ms, ...args);
        };
    """)

    if notifications:
        page.add_init_script("""
            const NativeStream = window.EventSource;
            window.EventSource = class extends EventTarget {
                constructor(path) {
                    super();
                    if (!path.startsWith('/terminal-ledger/') && path !== '/v1/events/stream?account_id=paper')
                        return new NativeStream(path);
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
        if authorized and url.netloc == urlsplit(base).netloc and path.startswith("/terminal-query/"):
            method = route.request.method
            assert re.fullmatch(r"/terminal-query/v1/accounts/paper/refresh/web-[a-f0-9]{32}", path)
            assert not url.query and not route.request.post_data
            if method == "POST":
                assert route.request.headers["x-relay-intent"] == "refresh-test-asset-positions"
            refreshes.append((method, path))
            batch = path.split("/")[-1]
            reply = {"batch": batch, "account_id": "paper", "state": "completed",
                     "asset": {"state": "completed", "rows": 1},
                     "positions": {"state": "completed", "rows": 0}}
            if len(refreshes) == 1:
                return route.abort()
            if len(refreshes) == 2:
                reply.update(state="pending", positions={"state": "pending"})
            if len(refreshes) == 4:
                reply["account_id"] = "live"
            if len(refreshes) == 5:
                reply.update(state="failed", positions={"state": "failed"})
            if len(refreshes) == 6:
                reply.update(state="blocked", positions={"state": "blocked", "problem": "batch_asset_superseded_or_stale"})
            return route.fulfill(json=reply)
        if controls and path.startswith("/terminal-controls/"):
            assert "x-relay-operator-key" not in route.request.headers
            assert route.request.headers["x-relay-control-account"] == path.split("/")[-1]
            if route.request.method == "POST":
                assert route.request.headers["origin"] == base
        control_account = path.split("/")[-1]
        if controls and path.startswith("/terminal-controls/v1/test/") and control_account in counter_days:
            assert url.netloc == urlsplit(base).netloc
            assert route.request.method == "GET"
            return route.fulfill(json=dict(policy, account=control_account, day=counter_days[control_account],
                                           paused=False, targets=[], cancel_exclusions={}, gateway=dict(
                                               heartbeat="fresh", at="2026-12-18T02:15:42Z", broker=True,
                                               session="S"+control_account, submit=False, cancel=True)))
        if controls and path == "/terminal-controls/v1/test/paper" and url.netloc == urlsplit(base).netloc:
            if route.request.method == "GET":
                return route.fulfill(json=policy)
            data = route.request.post_data_json
            actions.append(data)
            assert data["day"] == policy["day"] and data["session"] == "S"
            if data["action"] == "limits":
                policy.update(limits=data["limits"], revision=policy["revision"] + 1)
            if data["action"] == "pause":
                policy.update(paused=True, revision=policy["revision"] + 1)
            if data["action"] == "cancel-all":
                return route.fulfill(json=dict(message="已发 1，未发 1", results=[
                    dict(target="A", status="sent", message="待柜台回报"),
                    dict(target="B", status="blocked", message="全日撤单比例超限")]))
            return route.fulfill(json={"message": "操作完成"})
        if url.netloc != urlsplit(base).netloc or route.request.method != "GET":
            errors.append(f"unexpected {route.request.method} {path}")
            return route.abort()
        if path == "/trade" and authorized:
            return route.continue_(headers={**route.request.headers, "X-Relay-Test-Query-Access": "fixture-" * 5})
        if path == "/trade" or path.startswith("/assets/") or path == "/":
            if intranet:
                # Keep the real HTTP origin in Chromium; serve only from the
                # loopback fixture, independently of machine DNS and proxies.
                conn = HTTPConnection("127.0.0.1", url.port, timeout=5)
                try:
                    conn.request("GET", path + ("?" + url.query if url.query else ""), headers={"Host": url.netloc})
                    res = conn.getresponse()
                    return route.fulfill(status=res.status, content_type=res.getheader("Content-Type"), body=res.read())
                finally:
                    conn.close()
            return route.continue_()
        if path == "/favicon.ico":
            return route.fulfill(status=204)
        query = parse_qs(url.query)
        calls.append(path)
        if path == "/v1/status":
            data = {"status": "ok", "environment": "production", "dependencies": {}}
            if capture_done:
                data["job_runs"] = {"post_close_capture": dict(run_id="capture", finished_at=asset_time)}
        elif path == "/v1/accounts":
            data = {"accounts": [
                dict(account_id=name, alias=f"实盘 {idx}", environment="production", asset_class="securities",
                     broker_id="huaxin", gateway_id=name, enabled=True, trading_enabled=not idx)
                for idx, name in enumerate(["live", "two", "three", "four", "five", "six"])
            ]}
        elif controls and path == "/v1/meridian/metadata/instruments" and query.get("instrument_type") == ["stock"]:
            codes = {"SH": "600000", "SZ": "000001", "BJ": "920001"}
            market = query["exchange"][0]
            data = {"data": [{"security_id": codes[market] + "." + market, "instrument_type": "stock"}]}
        elif path.startswith("/v1/meridian/") or path.startswith("/v1/futures/"):
            data = {}
        elif path.endswith("/events/stream"):
            return route.fulfill(content_type="text/event-stream", body=": test\n\n")
        else:
            paper = path.startswith("/terminal-ledger/") or (
                standard and (path.startswith("/v1/accounts/paper/") or query.get("account_id") == ["paper"]))
            account = "paper" if paper else "live"
            if controls and paper:
                account = parse_qs(urlsplit(page.url).query)["terminal_account"][0]
                counter_calls.get(account, ordinary_calls).append((path, query))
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
                if controls and paper and account == "paper" and path.endswith("/orders"):
                    data["orders"] = [
                        dict(account_id=account, gateway_order_id=key, trade_date=query["trade_date"][0],
                             symbol="600000", exchange="SH", trade_side="B", order_qty=100, cum_filled_qty=0,
                             leaves_qty=100, status="working", gateway_status="working", is_terminal=False)
                        for key in ("A", "old", "unknown", "pending")
                    ]
                    if policy.get("day_closed"):
                        data["orders"][0].update(
                            status="cancelled", is_terminal=True, leaves_qty=0, cancelled_qty=100,
                            terminal_at="2026-12-18T15:00:00+08:00",
                            day_end=dict(reason="day_end_expired", basis="simulation_day_rule", raw_status="working"))
                if not paper and path.endswith("/orders"):
                    data["orders"] = [
                        dict(account_id=account, gateway_order_id=key, symbol="600000", exchange="SH",
                             trade_side="B", order_qty=1000, cum_filled_qty=qty, cancelled_qty=1000-qty,
                             leaves_qty=0, status="cancelled", gateway_status="working", is_terminal=True,
                             terminal_at="2026-12-15T15:00:00+08:00",
                             day_end=dict(reason="day_end_expired", raw_status="partially_filled" if qty else "working"))
                        for key, qty in [("closed", 0), ("partial", 300)]
                    ]
                    if not capture_done:
                        for order in data["orders"]:
                            order.update(status=order["day_end"]["raw_status"], is_terminal=False,
                                         leaves_qty=order["cancelled_qty"], cancelled_qty=0, terminal_at=None)
                            del order["day_end"]
            else:
                errors.append(f"unexpected GET {path}")
                return route.abort()
        return route.fulfill(json={"ok": True, "data": data})

    page.route("**/*", serve)
    out = os.getenv("RELAY_TERMINAL_SCREENSHOTS")

    def screenshot(name):
        if out:
            page.screenshot(path=Path(out) / f"{name}-{width}.png")

    def check_frame(*extra):
        assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth + 1")
        for selector in ("#accountScopes", "#environmentBadge", "#accountTabs", *extra):
            box = page.locator(selector).bounding_box()
            assert box and box["x"] >= 0 and box["x"] + box["width"] <= width + 1, (selector, box)

    def check_live():
        expect(page.locator("#trafficLogin, #trafficCredential, #trafficLock")).to_have_count(0)
        expect(page.locator("#environmentBadge")).to_have_text("实盘")
        expect(page.locator("#isolatedFuturesLink, #futuresAccountEntry, a[href^='/futures-test/']")).to_have_count(0)
        assert "/v1/futures/terminal" not in calls

    try:
        if controls:
            paper_positions = [{"account_id": "paper", "symbol": "600001", "exchange": "SH",
                                "quantity": 200, "sellable_qty": 100, "updated_at": asset_time}]
            response = page.goto(base + "/trade?terminal_account=paper&terminal_scope=test#trade")
            assert response and response.ok and page.locator("#orderAccount").count(), (
                page.url, response and response.status, page.content()[:450])
            expect(page.locator("#orderAccount")).to_have_value("paper")
            if intranet:
                assert not page.evaluate("window.isSecureContext")
            expect(page.locator("#trafficLogin, #trafficCredential, #trafficLock")).to_have_count(0)
            expect(page.locator("#submitOrderButton")).to_be_enabled()
            expect(page.locator("#tradeDate")).to_have_text("柜台 2026-12-18")
            expect(page.locator("#assetTradeDate")).to_have_value("20261218")
            expect(page.locator("#ordersTradeDate")).to_have_value("20261218")
            page.locator('.side-switch [data-side="S"]').click()
            expect(page.locator("#submitOrderButton")).to_have_text("仿真卖出")
            page.locator('.side-switch [data-side="B"]').click()
            expect(page.locator("#submitOrderButton")).to_have_text("仿真买入")
            page.click('.terminal-nav [data-view-link="asset"]')
            page.locator('[data-sell-security-id="600001.SH"]').click()
            symbol = page.locator("#symbolInput")
            market = page.locator("#exchangeInput")
            expect(symbol).to_have_value("600001.SH")
            expect(page.locator("#submitOrderButton")).to_have_text("仿真卖出")
            expect(page.locator("#orderAccount")).to_have_value("paper")
            page.locator('.side-switch [data-side="S"]').scroll_into_view_if_needed()
            screenshot("sell-side")
            page.locator('.side-switch [data-side="B"]').click()
            assert not actions
            page.click("#trafficSettingsButton")
            expect(page.locator("#trafficDay")).to_have_text("2026-12-18")
            expect(page.locator("#trafficOrders")).to_have_text("22")
            expect(page.locator("#paperBroker")).to_have_text("交易连接成功")
            expect(page.locator("#paperSession")).to_have_text("S")
            expect(page.locator("#paperHeartbeat")).to_contain_text("2026-12-18 10:15:40")
            expect(page.locator("#paperCredential")).to_have_text("已加载 v1")
            expect(page.locator("#paperSnapshot")).to_have_text("就绪")
            expect(page.locator("#paperCheckpoint")).to_have_text("一致")
            assert page.locator("#trafficSettings").evaluate("e => e.scrollWidth <= e.clientWidth + 1")
            assert any(p == "/v1/history/orders" and q.get("trade_date") == ["20261218"] for p, q in ordinary_calls)
            assert all(p.startswith("/v1/") for p, _ in ordinary_calls)
            if width == 1440 and not intranet:
                page.fill("#trafficDaily", "99")
                policy.update(revision=2, heartbeat_checkpoint_matched=False)
                policy["gateway"]["at"] = "2026-12-18T02:15:45Z"
                expect(page.locator("#paperHeartbeat")).to_contain_text("10:15:45", timeout=8500)
                expect(page.locator("#paperCheckpoint")).to_have_text("待核对")
                expect(page.locator("#trafficDaily")).to_have_value("99")
                expect(page.locator("#trafficSave")).to_be_disabled()
                expect(page.locator("#paperRateCheck")).to_be_disabled()
                expect(page.locator("#trafficNotice")).to_contain_text("设置已在其他位置变更")
                page.keyboard.press("Escape")
                page.click("#trafficSettingsButton")
                expect(page.locator("#trafficDaily")).to_have_value("1000")
                expect(page.locator("#trafficSave")).to_be_enabled()
                assert not actions
            page.fill("#trafficRatio", "25.50")
            page.click("#trafficSave")
            expect(page.locator("#trafficNotice")).to_have_text("操作完成")
            assert actions[-1]["limits"] == dict(daily=1000, second=20, cancel_bp=2550)
            screenshot("traffic")
            page.keyboard.press("Escape")
            symbol.fill("0000")
            page.locator("#symbolSuggest button").filter(has_text="000001.SZ").click()
            expect(symbol).to_have_value("000001.SZ")
            expect(market).to_have_value("SZ")
            expect(page.locator("#quoteSymbol")).to_have_text("000001.SZ")
            symbol.fill("920001.bj")
            expect(symbol).to_have_value("920001.BJ")
            expect(market).to_have_value("BJ")
            symbol.fill("600000")
            symbol.press_sequentially(".sh")
            expect(symbol).to_have_value("600000.SH")
            market.select_option("SZ")
            expect(symbol).to_have_value("600000.SZ")
            symbol.fill("60000")
            expect(page.locator("#symbolSuggest button.active strong")).to_have_text("600000.SH")
            symbol.press("Enter")
            expect(symbol).to_have_value("600000.SH")
            expect(market).to_have_value("SH")
            page.fill("#priceInput", "10.12")
            page.fill("#qtyInput", "100")
            page.click("#submitOrderButton")
            expect(page.locator("#paperReceipt")).to_be_visible()
            assert actions[-1]["order"]["security"] == "600000.SH"
            assert actions[-1]["order"]["price"] == "10.12"
            page.keyboard.press("Escape")
            page.click("#paperPause")
            expect(page.locator("#paperReceipt")).to_be_visible()
            page.keyboard.press("Escape")
            expect(page.locator("#submitOrderButton")).to_be_disabled()
            page.click('.terminal-nav [data-view-link="orders"]')
            expect(page.locator("#paperCancelAll")).to_be_enabled()
            expect(page.locator("#paperCancelAll")).to_contain_text("另 3 笔待核对")
            expect(page.locator("[data-cancel-id]")).to_have_count(1)
            expect(page.locator('[data-cancel-id="A"]')).to_be_visible()
            for key, reason in [("old", "其他会话"), ("unknown", "会话未核实"), ("pending", "撤单待核对")]:
                expect(page.locator(f'tr[data-order-id="{key}"]')).to_contain_text(reason)
            page.fill("#ordersTradeDate", "20261217")
            expect(page.locator("#paperCancelAll")).to_be_disabled()
            expect(page.locator("[data-cancel-id]")).to_have_count(0)
            page.click("#queryOrdersButton")
            expect(page.locator('[data-order-id="A"]')).to_contain_text("非当前交易日")
            page.fill("#ordersTradeDate", "20261218")
            expect(page.locator("#paperCancelAll")).to_be_disabled()
            page.click("#queryOrdersButton")
            expect(page.locator("#paperCancelAll")).to_be_enabled()
            page.locator("#paperCancelAll").scroll_into_view_if_needed()
            screenshot("cancel")
            page.once("dialog", lambda d: d.dismiss())
            page.click("#paperCancelAll")
            assert len(actions) == 3
            page.once("dialog", lambda d: d.accept())
            page.click("#paperCancelAll")
            expect(page.locator("#paperResults")).to_contain_text("全日撤单比例超限")
            assert actions[-1]["target"] == "snapshot"
            assert [a["action"] for a in actions] == ["limits", "submit", "pause", "cancel-all"]
            assert len({a["id"] for a in actions}) == 4
            page.keyboard.press("Escape")
            if width == 1440 and not intranet:
                policy.update(day_closed=True, targets=[])
                row = page.locator('tr[data-order-id="A"]')
                expect(row.locator(".status-badge")).to_have_text("已撤", timeout=9000)
                expect(row.locator("[data-cancel-id]")).to_have_count(0)
                expect(page.locator("#paperCancelAll")).to_be_disabled()
                row.click()
                expect(page.locator(".timeline-item").filter(has_text="仿真日单失效")).to_contain_text("撤余 100")
                assert len(actions) == 4
                policy.update(day_closed=False)
            policy.update(day="", problem="等待华鑫柜台登录交易日")
            policy["gateway"].update(heartbeat="stale", submit=False, cancel=False, broker=False)
            page.click("#trafficSettingsButton")
            expect(page.locator("#paperBroker")).to_have_text("交易连接待核实")
            expect(page.locator("#paperHeartbeat")).to_contain_text("心跳已过期")
            for field in ("Credential", "Snapshot", "Cancel", "Submit"):
                expect(page.locator("#paper"+field)).to_have_text("未核实")
            expect(page.locator("#paperSession")).to_have_text("--")
            expect(page.locator("#paperSwitch")).to_have_text("已暂停")
            expect(page.locator("#tradeDate")).to_have_text("柜台日待确认")
            expect(page.locator("#ordersTradeDate")).to_have_value("")
            expect(page.locator("#assetTradeDate")).to_have_value("")
            expect(page.locator("#paperCancelAll")).to_be_disabled()
            expect(page.locator("#paperBalances")).to_be_enabled()
            page.keyboard.press("Escape")
            policy["gateway"].update(heartbeat="fresh", order_snapshot_ready=False)
            page.click("#trafficSettingsButton")
            expect(page.locator("#paperBroker")).to_have_text("交易柜台未就绪")
            expect(page.locator("#paperSnapshot")).to_have_text("未就绪")
            expect(page.locator("#paperSubmit")).to_have_text("未开放")
            page.keyboard.press("Escape")
            policy.update(day="2026-12-21", problem="")
            policy["gateway"].update(broker=True, order_snapshot_ready=True, submit=True, cancel=True)
            page.click("#trafficSettingsButton")
            expect(page.locator("#tradeDate")).to_have_text("柜台 2026-12-21")
            expect(page.locator("#ordersTradeDate")).to_have_value("20261221")
            expect(page.locator("#assetTradeDate")).to_have_value("20261221")
            page.keyboard.press("Escape")
            page.fill("#ordersTradeDate", "20261217")
            policy.update(day="2026-12-22")
            page.click("#trafficSettingsButton")
            expect(page.locator("#trafficDay")).to_have_text("2026-12-22")
            expect(page.locator("#ordersTradeDate")).to_have_value("20261217")
            expect(page.locator("#assetTradeDate")).to_have_value("20261222")
            page.keyboard.press("Escape")
            expect(page.locator("#accountScopes")).to_contain_text("仿真 3")
            for label, account in [("华鑫 7×24", "00000002"), ("华鑫 7×24 二号", "00000003")]:
                day = counter_days[account]
                compact = day.replace("-", "")
                page.locator("#accountTabs").get_by_text(label, exact=True).click()
                expect(page.locator("#orderAccount")).to_have_value(account)
                expect(page.locator("#paperCancelAll")).to_be_disabled()
                page.click("#trafficSettingsButton")
                expect(page.locator("#trafficLogin, #trafficCredential, #trafficLock")).to_have_count(0)
                expect(page.locator("#paperAccess")).to_have_text("申报设置")
                expect(page.locator("#trafficDay")).to_have_text(day)
                expect(page.locator("#paperSession")).to_have_text("S"+account)
                expect(page.locator("#paperCredential")).to_have_text("未核实")
                expect(page.locator("#paperSnapshot")).to_have_text("未核实")
                expect(page.locator("#paperSubmit")).to_have_text("未开放")
                expect(page.locator("#paperCancel")).to_have_text("开放")
                expect(page.locator("#paperHeartbeat")).to_contain_text("2026-12-18 10:15:42")
                page.keyboard.press("Escape")
                expect(page.locator("#ordersTradeDate")).to_have_value(compact)
                expect(page.locator("#assetTradeDate")).to_have_value(compact)
                expect(page.locator("#tradeDate")).to_have_text("柜台 " + day)
                expect(page.locator("#environmentBadge")).to_have_text("仿真 · 7×24")
                expect(page.locator("#accountTabs button.active")).to_be_in_viewport(ratio=0.9)
                expect(page.locator("#paperCancelAll")).to_be_disabled()
                page.wait_for_function("id => window.paperStream?.path?.endsWith('account_id=' + id)", arg=account)
                orders = [(p, q) for p, q in counter_calls[account] if p.endswith("/orders")]
                assert all(p.startswith("/terminal-ledger/v1/") for p, _ in orders)
                assert any(p.endswith("/history/orders") for p, _ in orders)
                assert all(q.get("trade_date") == [compact] for _, q in orders)
                check_frame()
                screenshot("counter-" + account)
            assert not errors, errors
            return
        page.goto(base + "/trade")
        expect(page.locator("#accountScopes")).to_contain_text("仿真 1")
        expect(page.locator("#availableCash")).to_have_text("111.00")
        check_live()
        expect(page.locator("#activeOrderCount")).to_have_text("2")
        page.wait_for_function("() => typeof window.checkStatus === 'function'")
        capture_done = True
        page.evaluate("() => window.checkStatus()")
        for key, label in [("closed", "已撤"), ("partial", "部成部撤")]:
            row = page.locator(f'tr[data-order-id="{key}"]')
            expect(row.locator(".status-badge")).to_have_text(label)
            expect(row.locator("[data-cancel-id]")).to_have_count(0)
        expect(page.locator("#activeOrderCount")).to_have_text("0")
        page.locator('tr[data-order-id="partial"]').click()
        expect(page.locator(".timeline-item").filter(has_text="当日失效")).to_contain_text("撤余 700")
        page.locator('tr[data-order-id="partial"] .status-badge').scroll_into_view_if_needed()
        expect(page.locator(".ledger-times")).to_have_count(0)
        expect(page.locator("#testQueryButton")).to_have_count(0)
        for kind, label in [("Asset", "资金"), ("Positions", "持仓"), ("Orders", "委托"), ("Fills", "成交")]:
            expect(page.locator(f"#refresh{kind}Button")).to_have_text("刷新" + label)
        check_frame()
        screenshot("live")
        page.fill("#priceInput", "99.99")
        with page.expect_navigation():
            page.click('[data-scope="test"]')
        expect(page.locator("#environmentBadge")).to_have_text("仿真 · 仅查询" if authorized else "仿真 · 只读账本")
        link = page.locator("#isolatedFuturesLink")
        expect(link).to_be_visible()
        expect(link).to_have_attribute("href", "/futures-test/")
        expect(link).to_have_text("飞泰期货 TEST")
        expect(page.locator("#testQueryButton")).to_have_count(1 if authorized else 0)
        expect(page.locator("#submitOrderButton")).to_be_disabled()
        expect(page.locator("#orderAccount")).to_have_value("paper")
        expect(page.locator("#availableCash")).to_have_text("222.00")
        expect(page.locator("#priceInput")).not_to_have_value("99.99")
        expect(page.locator('[data-view-link="batch"]')).not_to_be_visible()
        check_frame("#isolatedFuturesLink")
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
        assert paper_prefix + "/v1/accounts/paper/asset" in calls, calls
        assert all(p.startswith((paper_prefix + "/v1/", "/v1/meridian/")) or p == "/v1/status" for p in calls), calls
        assert "terminal_scope=test" in page.url
        expect(page.locator("#ledgerWarning")).to_be_hidden()
        assert "terminal_scope=test" in page.locator('[data-view-link="trade"]').get_attribute("href")
        assert page.evaluate("""() => ['.metric-strip', '.asset-detail-strip', '#assetPanel .section-toolbar']
            .every(s => {
                const el = document.querySelector(s);
                return el.scrollHeight <= el.clientHeight + 1;
            })""")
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
        if authorized:
            button = page.locator("#testQueryButton")
            status = page.locator("#testQueryStatus")
            expect(button).to_be_enabled()
            original = page.input_value("#assetTradeDate")
            page.fill("#assetTradeDate", "20200101")
            expect(button).to_be_disabled()
            page.fill("#assetTradeDate", original)
            expect(button).to_be_enabled()
            assert refreshes == []
            page.evaluate("() => { const b = document.querySelector('#testQueryButton'); b.click(); b.click(); }")
            expect(status).to_have_text("查询结果待核对")
            expect(button).to_have_text("核对结果")
            page.reload()
            page.click('[data-view-link="asset"]')
            expect(button).to_have_text("核对结果")
            assert len(refreshes) == 1
            button.click()
            expect(status).to_have_text("持仓回执待核对")
            paper_cash = 226
            button.click()
            expect(status).to_have_text("柜台已回 · 资金 1 条 · 持仓 0 条")
            expect(page.locator("#cashAvailable")).to_have_text("226.00")
            expect(button).to_have_text("查询柜台")
            expect(page.locator("#submitOrderButton")).to_be_disabled()
            check_frame()
            screenshot("paper-query")
            assert button.evaluate("b => b.getBoundingClientRect().right <= innerWidth+1")
            button.click()
            expect(status).to_have_text("查询结果待核对")
            button.click()
            expect(status).to_have_text("持仓查询失败")
            button.click()
            expect(status).to_have_text("仅资金完成 · 持仓未发")
            expect(button).to_have_text("查询柜台")
            assert [method for method, _ in refreshes] == ["POST", "GET", "GET", "POST", "GET", "POST"]
            assert refreshes[0][1] == refreshes[1][1] == refreshes[2][1] != refreshes[3][1] == refreshes[4][1]
            paper_cash = 222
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
        expect(page.locator("#cashAvailable")).to_have_text("111.00")
        check_live()
        expect(page.locator("#testQueryButton")).to_have_count(0)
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
            verify(browser, sys.argv[4], *viewport, notifications=True, controls=True, standard=True)
            verify(browser, sys.argv[4].replace("127.0.0.1", "terminal.test"), *viewport, notifications=True,
                   controls=True, standard=True)
        for viewport in ((1440, 900), (390, 844)):
            verify(browser, sys.argv[1], *viewport)
        verify(browser, sys.argv[2], 1440, 900, notifications=True, standard=True)
        for viewport in ((1440, 900), (390, 844)):
            verify(browser, sys.argv[3], *viewport, notifications=True, authorized=True)
        browser.close()
