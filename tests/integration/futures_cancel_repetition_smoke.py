#!/usr/bin/env python3
"""Duplicate cancellation UI, entirely intercepted. No broker/Redis writes."""
import argparse
from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
from urllib.parse import urlparse

from playwright.sync_api import sync_playwright


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    base, origin = args.base_url.rstrip("/"), urlparse(args.base_url)
    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=False)
    errors, results = [], []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1440, 1100), (390, 844)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            page.on("pageerror", lambda e: errors.append(str(e)))
            page.on("dialog", lambda d: d.accept())
            page.add_init_script("window.EventSource=class extends EventTarget {close(){}}")
            writes, cancels = [], []
            order = {"account_id": "990000000001", "gateway_order_id": "relay-web-order-synthetic-cancel",
                "counter_session_id": "synthetic-only", "trade_date": "20261208", "symbol": "a2701", "exchange": "DCE",
                "trade_side": "B", "offset_type": "O", "order_qty": 2, "cum_filled_qty": 0, "leaves_qty": 2,
                "limit_price": "5180", "gateway_status": "working", "captured_at": "2026-12-08T10:00:00+08:00",
                "native_ids": {"order_sys_id": "synthetic-001"}}

            def intercept(route):
                req, url = route.request, urlparse(route.request.url)
                if url.netloc != origin.netloc:
                    route.abort()
                    return
                path = url.path.removeprefix("/futures-test")
                now = datetime.now(timezone.utc).isoformat()
                if path == "/v1/futures/cancels" and req.method == "POST":
                    body = req.post_data_json
                    writes.append(body)
                    assert len(writes) == 1 and body["gateway_order_id"] == order["gateway_order_id"]
                    cancels.append({"command_id": 2, "cancel_id": "synthetic-cancel-1", "gateway_order_id": order["gateway_order_id"], "published_at": now})
                    order.update(gateway_status="cancelled", leaves_qty=0)
                    route.fulfill(status=202, json={"ok": True, "data": {**body, "message_id": "synthetic-cancel",
                        "cancel_id": "synthetic-cancel-1", "broker_state_known": False, "retry_safe": False,
                        "publication": {"command_id": 2, "state": "published", "command_published": True}}})
                    return
                if req.method not in ("GET", "HEAD"):
                    errors.append("unexpected write " + path)
                    route.abort()
                    return
                if not path.startswith("/v1/"):
                    route.continue_()
                    return
                if path == "/v1/futures/terminal":
                    group = {"symbol": "a2701", "exchange": "DCE", "trade_side": "B", "offset_type": "O", "hedge_type": "speculation",
                        "order_qty": 2, "limit_price": "5180.00", "cancels": cancels}
                    data = {"accounts": [{"account_id": "990000000001", "alias": "离线测试 · 非柜台证据",
                        "route": {"env": "test", "broker_id": "ctp_fixture", "gateway_id": "synthetic-only", "account_id": "990000000001"},
                        "connection_state": "execution", "queries": [], "local_orders": [order], "local_fills": [],
                        "heartbeat": {"counter_session_id": "synthetic-only", "trade_date": "20261208", "connection_generation": 1,
                            "broker_ready": True, "settlement_confirmed": True, "produced_at": now},
                        "execution": {"trade_date": "20261208", "price_source": "manual_test_limit.v1", "markets": [{"exchange": "DCE", "manual_test": True,
                            "max_order_qty": 10, "close_model": "combined", "submit_enabled": True, "cancel_enabled": True,
                            "valid_until": (datetime.now(timezone.utc)+timedelta(seconds=60)).isoformat()}]},
                        "activity": {"scope": "relay_published_commands", "trade_date": "20261208", "day_source": "heartbeat", "submit_count": 1,
                            "cancel_count": len(cancels), "publication_unknown": 0, "close_repetition": {"repeated_count": 0, "groups": []},
                            "cancel_repetition": {"repeated_count": 0, "groups": [group] if cancels else []}}}]}
                elif path == "/v1/status":
                    data = {"environment": "test", "status": "ok", "trading_day": {"date": "20261208", "trade_date": "20261208"}}
                else:
                    data = {"data": [], "meta": {}, "accounts": [], "positions": [], "orders": [], "fills": []}
                route.fulfill(json={"ok": True, "data": data})

            page.route("**/*", intercept)
            page.goto(base + "/futures-test/", wait_until="domcontentloaded")
            page.locator('[data-futures-query="order.list.query"]').click()
            button = page.locator("#futuresQueryTable button[data-futures-cancel]")
            page.wait_for_function("!document.querySelector('[data-futures-cancel]').disabled")
            button.click()
            page.wait_for_function("document.getElementById('futuresCancelCount').textContent==='1'")
            assert button.inner_text() == "重复撤单检查"
            button.click()
            page.wait_for_function("document.getElementById('futuresCancelRepeatSummary').textContent.includes('已拦截 1 次')")
            assert "未发送柜台" in page.locator("#futuresCancelRepeatSummary").inner_text()
            assert len(writes) == 1
            cells = page.locator("#futuresCancelRepeatRows tr").first.locator("td").all_inner_texts()
            assert cells[1:] == ["A2701.DCE", "买入开仓", "2", "5180", "1", "1", "已撤"], cells
            page.reload(wait_until="domcontentloaded")
            page.locator("#futuresCancelRepeatAlert").wait_for(state="visible")
            assert "已拦截 1 次" in page.locator("#futuresCancelRepeatSummary").inner_text()
            assert len(writes) == 1
            page.locator("#futuresCancelRepeatAlert").scroll_into_view_if_needed()
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 2")
            page.screenshot(path=str(out / f"duplicate-cancel-{width}.png"), full_page=True)
            page.locator("#futuresCancelRepeatAlert").screenshot(path=str(out / f"duplicate-cancel-evidence-{width}.png"))
            notice=page.locator("#futuresCancelRepeatAlert")
            notice.locator("summary strong").click()
            page.wait_for_timeout(2500)
            assert not notice.evaluate("n=>n.open")
            assert page.locator("#futuresCancelRepeatRows").is_hidden()
            notice.locator("[data-futures-notice-clear]").click()
            page.wait_for_timeout(2500)
            assert notice.is_hidden() and "1 次" in page.locator("#futuresCancelRepeatStatus").inner_text()
            page.locator('[data-futures-query="order.list.query"]').click()
            page.locator("#futuresQueryTable button[data-futures-cancel]").click()
            notice.wait_for(state="visible")
            assert notice.evaluate("n=>n.open") and "已拦截 2 次" in page.locator("#futuresCancelRepeatSummary").inner_text()
            assert len(writes)==1
            results.append({"viewport": [width, height], "simulated_cancel_publications": 1, "blocked_repeats": 2, "survives_reload": True,
                "collapse_and_clear_survive_poll":True,"clear_preserves_counts_and_cancel_guard":True})
            page.close()
        browser.close()
    assert not errors, errors
    report = {"synthetic_only": True, "broker_commands_sent": 0, "results": results, "errors": errors}
    (out / "result.json").write_text(json.dumps(report, ensure_ascii=False, indent=2)+"\n")
    print(json.dumps(report))


if __name__ == "__main__":
    main()
