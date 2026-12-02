#!/usr/bin/env python3
"""Synthetic monitoring UI only. Every API intercepted, all writes blocked."""
import argparse
from datetime import datetime, timezone, timedelta
import json
from pathlib import Path
from urllib.parse import urlparse

from playwright.sync_api import sync_playwright
from futures_query_facts_smoke import account


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    base = args.base_url.rstrip("/")
    origin = urlparse(base)
    assert origin.scheme in ("http", "https") and origin.hostname and origin.path in ("", "/")
    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=False)
    errors, writes, results = [], [], []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1440, 1000), (390, 844)]:
            context = browser.new_context(viewport={"width": width, "height": height})
            page = context.new_page()
            page.on("pageerror", lambda error: errors.append(str(error)))
            page.add_init_script("window.EventSource=class extends EventTarget {close(){}}")
            a = account()
            a["heartbeat"].update(broker_ready=True, connection_generation=1, trade_date="20261202")
            a["activity"] = {"scope": "relay_published_commands", "trade_date": "20261202", "day_source": "heartbeat",
                             "submit_count": 6, "cancel_count": 1, "publication_unknown": 0}
            state = {"fail": False, "stale": False, "reads": 0}

            def intercept(route):
                request = route.request
                url = urlparse(request.url)
                if request.method not in ("GET", "HEAD"):
                    writes.append(request.method + " " + url.path)
                    route.abort()
                    return
                if url.netloc != origin.netloc:
                    route.abort()
                    return
                path = url.path.removeprefix("/futures-test")
                if not path.startswith("/v1/"):
                    route.continue_()
                    return
                if path == "/v1/futures/terminal":
                    state["reads"] += 1
                    if state["fail"]:
                        route.fulfill(status=503, json={"ok": False})
                        return
                    at = datetime.now(timezone.utc) - timedelta(seconds=40 if state["stale"] else 0)
                    a["heartbeat"]["produced_at"] = at.isoformat()
                    data = {"accounts": [a]}
                elif path == "/v1/status":
                    data = {"environment": "test", "status": "ok", "trading_day": {"trade_date": "20261202", "date": "20261202"}}
                else:
                    data = {"data": [], "meta": {}, "accounts": [], "positions": [], "orders": [], "fills": []}
                route.fulfill(json={"ok": True, "data": data})

            page.route("**/*", intercept)
            page.goto(base + "/futures-test/", wait_until="domcontentloaded")
            page.wait_for_function("document.getElementById('futuresSubmitCount').textContent==='6'")
            assert "连接成功" in page.locator("#futuresMonitorConnection").inner_text()
            assert "报单 --" in page.locator("#futuresSDKCounts").inner_text()
            for ident, value in [("futuresSubmitThreshold", "5"), ("futuresCancelThreshold", "1")]:
                page.locator("#" + ident).fill(value)
                page.locator("#" + ident).press("Tab")
            assert "报单笔数 6 已超过" in page.locator("#futuresActivityAlert").inner_text()
            assert "撤单笔数" not in page.locator("#futuresActivityAlert").inner_text()
            a["activity"]["cancel_count"] = 2
            page.evaluate("window.dispatchEvent(new CustomEvent('relay-futures-refresh'))")
            page.wait_for_function("document.getElementById('futuresActivityAlert').textContent.includes('撤单笔数 2')")
            a["heartbeat"]["broker_ready"] = False
            a["heartbeat"]["connection_observation"] = {
                "last_front_disconnected": {"reason_code": 4097, "observed_at": datetime.now(timezone.utc).isoformat(), "connection_generation": 1},
                "last_login_success": None}
            page.evaluate("window.dispatchEvent(new CustomEvent('relay-futures-refresh'))")
            page.wait_for_function("document.getElementById('futuresMonitorConnection').textContent.includes('断开连接 · 原因 4097')")
            a["heartbeat"].update(broker_ready=True, connection_generation=2)
            a["heartbeat"]["connection_observation"]["last_login_success"] = {
                "observed_at": datetime.now(timezone.utc).isoformat(), "connection_generation": 2, "sdk_request_id": 4, "trade_date": "20261202"}
            a["heartbeat"]["sdk_call_counts"] = {"scope": "counter_session", "req_order_insert_total": 6, "req_order_action_total": 2}
            page.evaluate("window.dispatchEvent(new CustomEvent('relay-futures-refresh'))")
            page.wait_for_function("document.getElementById('futuresMonitorConnection').textContent.includes('重连成功 · 登录回调确认')")
            assert "报单 6 · 撤单 2" in page.locator("#futuresSDKCounts").inner_text()
            page.locator(".futures-monitor-history summary").click()
            assert "连接成功" in page.locator("#futuresConnectionHistory").inner_text()
            assert "断开连接" in page.locator("#futuresConnectionHistory").inner_text()
            page.locator("#futuresMonitor").scroll_into_view_if_needed()
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 2")
            page.screenshot(path=str(out / f"monitor-{width}.png"), full_page=True)
            page.reload(wait_until="domcontentloaded")
            page.wait_for_function("document.getElementById('futuresSubmitCount').textContent==='6'")
            assert page.locator("#futuresSubmitThreshold").input_value() == "5"
            assert page.locator("#futuresCancelThreshold").input_value() == "1"
            assert "重连成功 · 登录回调确认" in page.locator("#futuresMonitorConnection").inner_text()
            state["stale"] = True
            page.evaluate("window.dispatchEvent(new CustomEvent('relay-futures-refresh'))")
            page.wait_for_function("document.getElementById('futuresMonitorConnection').textContent.includes('心跳中断')")
            state["fail"] = True
            page.evaluate("window.dispatchEvent(new CustomEvent('relay-futures-refresh'))")
            page.wait_for_function("document.getElementById('futuresSubmitCount').textContent==='--'")
            assert "状态未知" in page.locator("#futuresMonitorConnection").inner_text()
            results.append({"width": width, "api_reads": state["reads"], "synthetic_only": True})
            context.close()
        browser.close()
    assert not errors, errors
    assert not writes, writes
    (out / "results.json").write_text(json.dumps({"results": results, "page_errors": errors, "writes": writes}, indent=2) + "\n")
    print(json.dumps({"viewports": len(results), "page_errors": errors, "writes": writes}))


if __name__ == "__main__":
    main()
