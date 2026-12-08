#!/usr/bin/env python3
"""Off-tick form rejection; every API is intercepted, no broker side effects."""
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
    errors, writes, results = [], [], []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1440, 1100), (390, 844)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            page.on("pageerror", lambda e: errors.append(str(e)))
            page.on("dialog", lambda d: (errors.append("unexpected order confirmation"), d.dismiss()))
            page.add_init_script("window.EventSource=class extends EventTarget {close(){}}")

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
                        "connection_state": "execution", "queries": [], "local_orders": [], "local_fills": [],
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
            page.locator("#priceInput").fill("5195.5")
            page.locator("#qtyInput").fill("2")
            page.locator("#futuresPriceError").wait_for(state="visible")
            assert "最小变动价位 1" in page.locator("#futuresPriceError").inner_text()
            page.locator("#submitOrderButton").click()
            page.locator("#futuresPriceRejection").wait_for(state="visible")
            message = page.locator("#futuresPriceRejection").inner_text()
            assert "报单失败" in message and "未发送柜台" in message and "2 手 × 5195.5" in message
            page.wait_for_timeout(2500)
            assert page.locator("#priceInput").input_value() == "5195.5"
            assert page.locator("#futuresPriceRejection").is_visible()
            # Bypassing HTML validation still hits the terminal's submit guard.
            page.evaluate("document.getElementById('orderForm').dispatchEvent(new Event('submit',{cancelable:true}))")
            page.locator("#futuresPriceRejection").scroll_into_view_if_needed()
            assert page.evaluate("document.documentElement.scrollWidth<=innerWidth+2")
            page.screenshot(path=str(out/f"price-rejection-{width}.png"), full_page=True)
            page.locator("#orderForm").screenshot(path=str(out/f"price-rejection-form-{width}.png"))
            notice=page.locator("#futuresPriceNotice")
            notice.locator("summary span").click()
            page.wait_for_timeout(2500)
            assert not notice.evaluate("n=>n.open") and page.locator("#futuresPriceRejection").is_hidden()
            assert not page.locator("#priceInput").evaluate("n=>n.validity.valid")
            notice.screenshot(path=str(out/f"price-collapsed-{width}.png"))
            notice.locator("[data-futures-notice-clear]").click()
            page.wait_for_timeout(2500)
            assert notice.is_hidden()
            assert not page.locator("#priceInput").evaluate("n=>n.validity.valid")
            page.locator("#submitOrderButton").click()
            page.locator("#futuresPriceRejection").wait_for(state="visible")
            assert notice.evaluate("n=>n.open")
            notice.locator("[data-futures-notice-clear]").click()
            page.locator("#priceInput").fill("5196.5")
            assert notice.is_visible() and "5196.5" in page.locator("#futuresPriceError").inner_text()
            page.locator("#priceInput").fill("5195")
            assert page.locator("#futuresPriceError").is_hidden()
            assert page.locator("#futuresPriceRejection").is_hidden()
            assert page.locator("#priceInput").evaluate("n=>n.validity.valid")
            # A valid price is not automatically submitted after correction.
            page.wait_for_timeout(500)
            results.append({"viewport": [width, height], "invalid_price": "5195.5", "tick": "1", "local_rejected": True, "price_preserved": True,
                "collapse_and_clear_survive_poll": True,"dismiss_does_not_bypass_validation": True,"new_attempt_reopens": True})
            page.close()
        browser.close()
    assert not errors and not writes, (errors, writes)
    result = {"synthetic_only": True, "broker_commands_sent": 0, "results": results, "errors": errors, "writes": writes}
    (out/"result.json").write_text(json.dumps(result, ensure_ascii=False, indent=2)+"\n")
    print(json.dumps(result))


if __name__ == "__main__":
    main()
