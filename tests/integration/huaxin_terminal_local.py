"""Isolated browser checks. No running portal, database or command connection."""

import argparse
from pathlib import Path

from playwright.sync_api import expect, sync_playwright


WEB = Path(__file__).resolve().parents[2] / "cmd/relayctl/huaxinweb"
ORIGIN = "http://127.0.0.1:19176"


def check(browser, width, height, output):
    page = browser.new_page(viewport={"width": width, "height": height}, locale="zh-CN")
    errors, actions = [], []
    page.on("pageerror", lambda exc: errors.append(str(exc)))
    state = {
        "account": "离线样例", "day": "2026-12-18",
        "limits": {"daily": 100, "second": 20, "cancel_bp": 5000},
        "counts": {"orders": 4, "cancels": 1, "second": 2},
        "gateway": {"session": "offline", "submit": True, "cancel": True, "broker": True,
                    "at": "2026-12-18T10:15:20+08:00"},
        "targets": [{"id": "hx-a", "qty": 100, "security": "600000.SH"},
                    {"id": "hx-b", "qty": 200, "security": "000001.SZ"}],
        "key": "original-set",
        "orders": [{"gateway_order_id": "hx-a", "symbol": "600000", "exchange": "SH",
                    "trade_side": "B", "limit_price": 10, "order_qty": 100,
                    "cum_filled_qty": 0, "leaves_qty": 100, "status": "working"}],
        "logs": [{"at": "2026-12-18T10:15:20+08:00", "category": "自检",
                  "message": "离线布局验证 · 未连接柜台"}],
    }

    def handle(route):
        request = route.request
        if request.url == ORIGIN + "/state":
            return route.fulfill(json=state)
        if request.url == ORIGIN + "/action":
            payload = request.post_data_json
            actions.append(payload)
            if payload["action"] == "limits":
                state["limits"] = payload["limits"]
            if payload["action"] == "pause":
                state["paused"] = True
            if payload["action"] == "cancel-all":
                return route.fulfill(json={"message": "一键撤单 · 离线响应", "results": [
                    {"target": "hx-a", "status": "sent", "message": "已发，待柜台回报"},
                    {"target": "hx-b", "status": "blocked", "message": "全日撤单比例超限"}]})
            return route.fulfill(json={"message": payload["action"]})
        for file in ("index.html", "terminal.js", "terminal.css"):
            if request.url == ORIGIN + "/" + ("" if file == "index.html" else file):
                return route.fulfill(path=WEB / file)
        return route.abort()

    page.route("**/*", handle)
    page.goto(ORIGIN + "/")
    expect(page.locator("#all")).to_be_enabled()
    page.locator("[name=security]").fill("600000.SH")
    page.locator("[name=price]").fill("10.01")
    page.locator("[name=daily]").fill("80")
    page.locator("#refresh").click()
    expect(page.locator("[name=daily]")).to_have_value("80")
    page.locator("#save").click()
    expect(page.locator("#dailyMeter")).to_have_text("5 / 80")
    page.locator("#pause").click()
    expect(page.locator("#submit")).to_be_disabled()
    page.locator("#all").click()
    expect(page.locator("#detail")).to_contain_text("hx-b")
    page.locator("[value=no]").click()
    assert len(actions) == 2
    page.locator("#all").click()
    page.locator("[value=yes]").click()
    expect(page.locator("#notice")).to_contain_text("全日撤单比例超限")
    expect(page.locator("#results")).to_contain_text("待柜台回报")
    expect(page.locator("[name=price]")).to_have_value("10.01")
    assert len(actions) == 3 and actions[2]["target"] == "original-set"
    assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")
    if output:
        page.screenshot(path=output / f"offline-huaxin-{width}.png", full_page=True)
    page.locator("#dismiss").click()
    expect(page.locator("#notice")).to_be_hidden()
    assert not errors, errors
    page.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--screenshots", type=Path)
    args = parser.parse_args()
    with sync_playwright() as p:
        chromium = p.chromium.launch()
        for dimensions in ((1440, 900), (390, 844)):
            check(chromium, *dimensions, args.screenshots)
        chromium.close()
    print("Huaxin local terminal: offline desktop and mobile passed")
