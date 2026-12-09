#!/usr/bin/env python3
"""Synthetic monitoring UI only. Every API intercepted, all writes blocked."""
import argparse
import copy
from datetime import datetime, timezone, timedelta
import hashlib
import json
from pathlib import Path
from urllib.parse import urlparse

from playwright.sync_api import sync_playwright
from futures_query_facts_smoke import account


def review_oc_display(page, directory, out, width):
    """Display-only mapping: the bundle's minimal admission is not live wire acceptance."""
    bundle = json.loads((directory / "heartbeat-examples.json").read_text())
    assert bundle["synthetic_only"] and not bundle["real_sdk_calls"] and not bundle["real_redis"]
    assert not bundle["deployed"] and len(bundle["cases"]) == 10
    expected = {
        "unknown": "柜台未就绪", "initial_connecting": "柜台未就绪",
        "normal": "连接成功 · 登录回调确认", "disconnected": "断开连接 · 原因 4097",
        "retry_failed": "柜台未就绪", "reconnected": "重连成功 · 登录回调确认",
        "blocked": "柜台未就绪", "new_process": "柜台未就绪",
        "disconnect_before_generation": "断开连接 · 原因 -2147483648",
        "precision_limit": "重连成功 · 登录回调确认",
    }
    # Pause the clock installed before application scripts, then let any
    # in-flight mocked fetch settle before rendering the private display cases.
    page.clock.pause_at(datetime.fromtimestamp(page.evaluate("Date.now()") / 1000 + 1, timezone.utc))
    page.wait_for_load_state("networkidle")
    results = []
    for sample in bundle["cases"]:
        name = sample["name"]
        assert name in expected
        raw = (directory / (name + ".body.json")).read_bytes()
        assert raw == sample["body_utf8"].encode("utf-8")
        assert hashlib.sha256(raw).hexdigest() == sample["sha256"]
        body = json.loads(raw)
        view = account()
        view.update(route=body["routing"], account_id=body["routing"]["account_id"], connection_state="execution")
        view["heartbeat"] = copy.deepcopy(body["payload"])
        view["heartbeat"].update(produced_at=body["produced_at"], counter_session_id=body["counter_session_id"])
        for key in ("connection_generation", "connection_observation", "sdk_call_counts"):
            view["heartbeat"][key] = body["adapter_context"][key]
        page.clock.set_system_time(datetime.fromisoformat(body["produced_at"]))
        page.evaluate("a => window.RelayFuturesMonitor.update(a)", view)
        assert page.locator("#futuresMonitorConnection").inner_text() == expected[name], name
        counts = body["adapter_context"]["sdk_call_counts"]
        rendered = ["--" if counts[k] is None else str(counts[k]) for k in ("req_order_insert_total", "req_order_action_total")]
        assert f"报单 {rendered[0]} · 撤单 {rendered[1]}" in page.locator("#futuresSDKCounts").inner_text(), name
        assert page.locator("#futuresSubmitCount").inner_text() == "--"  # SDK totals are not daily publication counts.
        before = page.locator("#futuresConnectionHistory li").count()
        page.evaluate("a => window.RelayFuturesMonitor.update(a)", view)
        assert page.locator("#futuresConnectionHistory li").count() == before, name
        if name == "disconnected":
            history = page.locator("#futuresConnectionHistory li").all_text_contents()
            assert "断开连接" in history[0], history
        if name in ("reconnected", "precision_limit", "disconnect_before_generation"):
            page.locator("#futuresMonitor").scroll_into_view_if_needed()
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 2")
            page.locator("#futuresMonitor").screenshot(path=str(out / f"oc-{name}-{width}.png"))
        results.append({"case": name, "label": expected[name], "sha256": sample["sha256"]})
    return results


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--output", required=True)
    parser.add_argument("--local-assets", action="store_true", help="preview working-tree monitor script without deployment")
    parser.add_argument("--oc-review-directory", type=Path, help="optional private OC synthetic display examples")
    args = parser.parse_args()
    base = args.base_url.rstrip("/")
    origin = urlparse(base)
    assert origin.scheme in ("http", "https") and origin.hostname and origin.path in ("", "/")
    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=False)
    errors, writes, results = [], [], []
    local_script = Path(__file__).resolve().parents[2] / "cmd/relay-docs/web/static/futures-monitor.js"
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1440, 1000), (390, 844)]:
            context = browser.new_context(viewport={"width": width, "height": height})
            page = context.new_page()
            page.clock.install()
            page.on("pageerror", lambda error: errors.append(str(error)))
            page.add_init_script("window.EventSource=class extends EventTarget {close(){}}")
            a = account()
            a["heartbeat"].update(broker_ready=True, connection_generation=1, trade_date="20261202")
            a["activity"] = {"scope": "relay_published_commands", "trade_date": "20261202", "day_source": "heartbeat",
                             "submit_count": 6, "cancel_count": 1, "publication_unknown": 0}
            a["capture"] = {"state": "running", "ready": True}
            state = {"fail": False, "stale": False, "reads": 0, "held_terminal": []}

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
                if args.local_assets and path == "/assets/futures-monitor.js":
                    route.fulfill(content_type="application/javascript", body=local_script.read_text())
                    return
                if not path.startswith("/v1/"):
                    route.continue_()
                    return
                if path == "/v1/futures/terminal":
                    state["reads"] += 1
                    if state.get("hold_terminal"):
                        state["held_terminal"].append(route)
                        return
                    if state["fail"]:
                        route.fulfill(status=503, json={"ok": False})
                        return
                    at = datetime.now(timezone.utc) - timedelta(seconds=40 if state["stale"] else 0)
                    a["heartbeat"]["produced_at"] = at.isoformat()
                    a["capture"]["valid_until"] = (datetime.now(timezone.utc) + timedelta(seconds=15)).isoformat()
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
            assert page.locator("#futuresCaptureStatus").inner_text() == "回报收件正常"
            assert "报单 --" in page.locator("#futuresSDKCounts").inner_text()
            for capture_state, label in [("stopped", "已停止"), ("starting", "等待就绪"),
                                         ("backpressured", "积压"), ("binding_changed", "绑定未对齐")]:
                a["capture"].update(state=capture_state, ready=False)
                page.evaluate("window.dispatchEvent(new CustomEvent('relay-futures-refresh'))")
                page.wait_for_function("label => document.getElementById('futuresCaptureStatus').textContent.includes(label)", arg=label)
                assert page.locator("#futuresCaptureStatus").get_attribute("data-level") == "warning"
                assert "连接成功" in page.locator("#futuresMonitorConnection").inner_text()
                assert "断开连接" not in page.locator("#futuresConnectionHistory").inner_text()
                if capture_state == "stopped":
                    page.locator("#futuresMonitor").screenshot(path=str(out / f"capture-stopped-{width}.png"))
            # A lease must expire in the page even without a new API response.
            page.clock.pause_at(datetime.fromtimestamp(page.evaluate("Date.now()") / 1000 + 1, timezone.utc))
            page.wait_for_load_state("networkidle")
            state["hold_terminal"] = True
            now = page.evaluate("Date.now()")
            a["heartbeat"]["produced_at"] = datetime.fromtimestamp(now / 1000, timezone.utc).isoformat()
            a["capture"].update(state="running", ready=True,
                                valid_until=datetime.fromtimestamp((now + 500) / 1000, timezone.utc).isoformat())
            page.evaluate("a => window.RelayFuturesMonitor.update(a)", a)
            assert page.locator("#futuresCaptureStatus").inner_text() == "回报收件正常"
            page.clock.run_for(1100)
            assert page.locator("#futuresCaptureStatus").inner_text() == "回报收件状态已过期"
            assert "断开连接" not in page.locator("#futuresConnectionHistory").inner_text()
            a["heartbeat"]["produced_at"] = datetime.now(timezone.utc).isoformat()
            a["capture"]["valid_until"] = (datetime.now(timezone.utc) + timedelta(seconds=15)).isoformat()
            state["hold_terminal"] = False
            for held in state["held_terminal"]:
                held.fulfill(json={"ok": True, "data": {"accounts": [a]}})
            state["held_terminal"].clear()
            page.clock.set_system_time(datetime.now(timezone.utc))
            page.clock.resume()
            page.evaluate("window.dispatchEvent(new CustomEvent('relay-futures-refresh'))")
            page.wait_for_function("document.getElementById('futuresCaptureStatus').textContent==='回报收件正常'")
            for ident, value in [("futuresSubmitThreshold", "7"), ("futuresCancelThreshold", "2")]:
                page.locator("#" + ident).fill(value)
                page.locator("#" + ident).press("Tab")
            assert page.locator("#futuresActivityAlert").is_hidden()
            for ident, value in [("futuresSubmitThreshold", "6"), ("futuresCancelThreshold", "1")]:
                page.locator("#" + ident).fill(value)
                page.locator("#" + ident).press("Tab")
            alert = page.locator("#futuresActivityAlert")
            assert alert.is_visible()
            assert "报单笔数 6 已达到提示阈值 6" in alert.inner_text()
            assert "撤单笔数 1 已达到提示阈值 1" in alert.inner_text()
            if not args.local_assets:
                assert "报撤笔数达到阈值" in alert.locator("summary").inner_text()
            alert.screenshot(path=str(out / f"threshold-equality-{width}.png"))
            alert.locator("summary").click()
            assert not alert.evaluate("e => e.open")
            alert.locator("[data-futures-notice-clear]").click()
            assert alert.is_hidden()
            page.evaluate("window.dispatchEvent(new CustomEvent('relay-futures-refresh'))")
            page.wait_for_load_state("networkidle")
            assert alert.is_hidden()  # Same threshold/count stays dismissed.
            page.locator("#futuresSubmitThreshold").fill("5")
            page.locator("#futuresSubmitThreshold").press("Tab")
            assert alert.is_visible()
            assert "报单笔数 6 已达到提示阈值 5" in page.locator("#futuresActivityMessage").text_content()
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
            assert page.locator("#futuresCaptureStatus").inner_text() == "回报收件状态未知"
            oc_cases = review_oc_display(page, args.oc_review_directory, out, width) if args.oc_review_directory else []
            results.append({"width": width, "api_reads": state["reads"], "synthetic_only": True,
                            "threshold_equality_checked": True, "threshold_dismissal_checked": True,
                            "capture_states_checked": True, "lease_expiry_without_response_checked": True,
                            "local_assets": args.local_assets, "oc_display_cases": oc_cases})
            context.close()
        browser.close()
    assert not errors, errors
    assert not writes, writes
    (out / "results.json").write_text(json.dumps({"results": results, "page_errors": errors, "writes": writes}, indent=2) + "\n")
    print(json.dumps({"viewports": len(results), "page_errors": errors, "writes": writes}))


if __name__ == "__main__":
    main()
