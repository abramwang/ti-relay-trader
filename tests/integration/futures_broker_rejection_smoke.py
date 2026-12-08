#!/usr/bin/env python3
"""Synthetic broker rejection display only. All API requests are intercepted."""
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
    parser.add_argument("--position-error", action="store_true", help="Synthetic ErrorID=30 / ErrorMsg display; no broker calls")
    args = parser.parse_args()
    base, origin = args.base_url.rstrip("/"), urlparse(args.base_url)
    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=False)
    errors, writes, results = [], [], []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1920, 1200), (1440, 900), (1024, 768), (390, 844), (360, 740)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            page.on("pageerror", lambda e: errors.append(str(e)))
            page.on("dialog", lambda d: (errors.append("unexpected confirmation"), d.dismiss()))
            page.add_init_script("window.EventSource=class extends EventTarget {close(){}}")
            order = {"account_id": "990000000001", "gateway_order_id": "synthetic-rejected-order-1", "trade_date": "20261208",
                "symbol": "a2701", "exchange": "DCE", "trade_side": "B", "offset_type": "O", "order_qty": 10,
                "limit_price": "5190", "cum_filled_qty": 0, "leaves_qty": 0, "gateway_status": "rejected",
                "native_ids": {"order_ref": "000000000001"}, "captured_at": "2026-12-08T06:00:00Z",
                "reject_code": "31", "reject_message": "CTP:资金不足，约缺少资金[20.00] <img src=x onerror=alert(1)>"}
            diagnostics = []
            if args.position_error:
                order.update(trade_side="S",offset_type="C",order_qty=4,reject_code="30",reject_message="CTP ErrorID=30")
                order["counter_session_id"]="synthetic-only"
                diagnostics.append({"account_id":order["account_id"],"gateway_order_id":order["gateway_order_id"],"trade_date":order["trade_date"],
                    "counter_session_id":"synthetic-only","source":"adapter_context.native_error.ErrorMsg_hex","native_error_code":"30","encoding":"GB18030",
                    "message":"CTP:平仓量超过持仓量 <img src=x onerror=alert(1)>"})

            def intercept(route):
                req, url = route.request, urlparse(route.request.url)
                if req.method not in ("GET", "HEAD"):
                    writes.append(req.method + " " + url.path)
                    route.abort()
                    return
                if url.netloc != origin.netloc:
                    route.abort()
                    return
                path = url.path.removeprefix("/futures-test")
                if not path.startswith("/v1/"):
                    route.continue_()
                    return
                now = datetime.now(timezone.utc)
                if path == "/v1/futures/terminal":
                    data = {"accounts": [{"account_id": "990000000001", "alias": "离线测试 · 非柜台证据",
                        "route": {"env": "test", "broker_id": "ctp_fixture", "gateway_id": "synthetic-only", "account_id": "990000000001"},
                        "connection_state": "execution", "queries": [], "local_orders": [order], "local_fills": [], "local_order_diagnostics": diagnostics,
                        "heartbeat": {"counter_session_id": "synthetic-only", "trade_date": "20261208", "broker_ready": True, "produced_at": now.isoformat()},
                        "execution": {"trade_date": "20261208", "price_source": "manual_test_limit.v1", "markets": [{"exchange": "DCE", "manual_test": True,
                            "max_order_qty": 10, "close_model": "combined", "submit_enabled": True, "cancel_enabled": True,
                            "valid_until": (now+timedelta(seconds=60)).isoformat()}]}}]}
                elif path == "/v1/status":
                    data = {"environment": "test", "status": "ok", "trading_day": {"date": "20261208", "trade_date": "20261208"}}
                elif path == "/v1/meridian/futures/instruments":
                    data = {"data": [{"security_id": "A2701.DCE", "source_instrument_id": "a2701", "instrument_name": "豆一", "exchange_id": "DCE",
                        "price_tick": 1, "volume_multiple": 10, "trading_status": "active"}], "meta": {}}
                else:
                    data = {"data": [], "meta": {}, "accounts": [], "positions": [], "orders": [], "fills": []}
                route.fulfill(json={"ok": True, "data": data})

            page.route("**/*", intercept)
            page.goto(base + "/futures-test/", wait_until="domcontentloaded")
            page.locator("#marketSelector").select_option("DCE")
            page.locator("#symbolInput").fill("A2701")
            page.locator("#symbolSuggest button").filter(has_text="A2701.DCE").click()
            page.locator("#priceInput").fill("5190")
            page.locator("#qtyInput").fill(str(order["order_qty"]))
            page.locator('[data-futures-query="order.list.query"]').click()
            notice = page.locator("#futuresBrokerRejection")
            notice.wait_for(state="visible")
            assert "错误码 "+order["reject_code"] in notice.inner_text()
            assert order["reject_message"] in notice.inner_text()
            assert str(order["order_qty"])+" 手 × 5190" in notice.inner_text()
            if args.position_error:
                assert diagnostics[0]["message"] in notice.inner_text()
                assert page.locator("#futuresPositionTestControl").is_hidden()  # Foreign synthetic route cannot opt in.
            assert notice.locator("img").count() == 0
            table = page.locator("#futuresQueryTable")
            assert "柜台错误码" in table.inner_text() and order["reject_message"] in table.inner_text()
            assert table.locator("img").count() == 0
            notice.scroll_into_view_if_needed()
            assert page.evaluate("document.documentElement.scrollWidth<=innerWidth+2")
            page.screenshot(path=str(out/f"rejection-{width}.png"), full_page=True)
            notice.screenshot(path=str(out/f"rejection-panel-{width}.png"))
            notice.locator("summary strong").click()
            page.wait_for_timeout(5500)
            assert not notice.evaluate("n=>n.open")
            notice.locator("[data-futures-notice-clear]").click()
            page.wait_for_timeout(5500)
            assert notice.is_hidden() and order["reject_message"] in table.inner_text()
            order["gateway_order_id"] = "synthetic-rejected-order-2"
            order["counter_session_id"] = "synthetic-only"
            order["reject_code"] = order["reject_message"] = None
            diagnostics.clear()
            diagnostics.append({"account_id":order["account_id"], "gateway_order_id":order["gateway_order_id"], "trade_date":order["trade_date"],
                "counter_session_id":"synthetic-only", "source":"adapter_context.ctp_raw.StatusMsg", "embedded_code":"50077", "encoding":"GB18030",
                "message":"50077:已撤单报单被拒绝DCE:资金不够"})
            page.wait_for_timeout(5500)
            assert notice.is_visible() and notice.evaluate("n=>n.open")
            assert "StatusMsg 内嵌码 50077" in notice.inner_text()
            assert "未提供独立 ErrorID/标准错误码" in notice.inner_text()
            assert diagnostics[0]["message"] in table.inner_text()
            notice.screenshot(path=str(out/f"native-status-panel-{width}.png"))
            assert page.locator("#priceInput").input_value() == "5190"
            results.append({"viewport": [width, height], "raw_error_visible": True, "xss_escaped": True,
                "collapse_and_clear_survive_poll": True, "new_rejection_reopens": True})
            page.close()
        browser.close()
    assert not errors and not writes, (errors, writes)
    result = {"synthetic_only": True, "broker_commands_sent": 0, "results": results, "errors": errors, "writes": writes}
    (out/"result.json").write_text(json.dumps(result, ensure_ascii=False, indent=2)+"\n")
    print(json.dumps(result))


if __name__ == "__main__":
    main()
