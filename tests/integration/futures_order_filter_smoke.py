#!/usr/bin/env python3
"""Read-only browser checks for order ownership filtering; never forward writes."""

import argparse
import json
from pathlib import Path
from urllib.parse import urlparse

from playwright.sync_api import sync_playwright


def fixture():
    def order(index, local):
        return {"account_id": "990000000001", "trade_date": "20261209",
                "gateway_order_id": ("system-" if local else "external-") + str(index),
                "native_ids": {"order_sys_id": str(1000 + index)}, "symbol": "a2701",
                "exchange": "DCE", "trade_side": "B", "offset_type": "O", "limit_price": "5199",
                "order_qty": 2, "cum_filled_qty": 0, "leaves_qty": 2, "gateway_status": "working",
                "captured_at": "2026-12-09T01:00:00Z"}
    return {"account_id": "990000000001", "alias": "Synthetic filter fixture",
            "route": {"env": "test", "broker_id": "fixture", "gateway_id": "fixture"},
            "connection_state": "unavailable", "local_orders": [order(i, True) for i in range(21)],
            "local_fills": [], "queries": [{"action": "order.list.query", "state": "response_ready",
                "response_persisted": True, "response_validated": True, "row_count": 24,
                "orders": [order(i, False) for i in range(24)]}]}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--url", default="http://127.0.0.1:19194/trade")
    parser.add_argument("--output", default="outputs/ui/futures-order-filter")
    parser.add_argument("--live", action="store_true", help="Read actual API data; still block every write")
    args = parser.parse_args()
    output = Path(args.output)
    output.mkdir(parents=True, exist_ok=True)
    results = []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True, args=["--no-sandbox"])
        for width, height in [(1600, 1000), (1024, 900), (390, 844), (320, 800)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            errors, writes = [], []
            page.on("pageerror", lambda error: errors.append(str(error)))
            if not args.live:
                page.add_init_script("window.EventSource=function(){const e=new EventTarget();e.close=()=>{};return e;}")

            def guard(route):
                request = route.request
                if request.method not in {"GET", "HEAD"}:
                    writes.append(request.url)
                    route.abort()
                    return
                path = urlparse(request.url).path
                if args.live or "/v1/" not in path:
                    route.continue_()
                    return
                data = {"data": [], "meta": {}, "accounts": [], "orders": [], "fills": []}
                if path.endswith("/futures/terminal"):
                    data = {"accounts": [fixture()]}
                elif path.endswith("/status"):
                    data = {"environment": "test", "status": "ok"}
                route.fulfill(json={"ok": True, "data": data})

            page.route("**/*", guard)

            def open_orders():
                page.goto(args.url, wait_until="domcontentloaded")
                page.locator("#futuresAccount option[value]").wait_for(state="attached")
                page.locator("#marketSelector").select_option("DCE")
                page.locator('[data-futures-query="order.list.query"]').click()
                page.locator("#futuresOrderFilter").wait_for()

            open_orders()
            toggle = page.locator("#futuresOnlySystemOrders")
            assert toggle.is_checked()
            before = page.locator("#futuresQueryCount").inner_text()
            if not args.live:
                assert "21 / 45" in before
                assert "external-" not in page.locator("#futuresQueryTable tbody").inner_text()
                page.locator("#futuresQueryNext").click()
                assert page.locator("#futuresQueryPage").inner_text() == "2 / 2"
            toggle.uncheck()
            assert page.locator("#futuresQueryPage").inner_text().startswith("1 / ")
            if not args.live:
                assert "external-" in page.locator("#futuresQueryTable tbody").inner_text()
            open_orders()
            assert not toggle.is_checked()
            toggle.check()
            page.locator("#futuresAccountRefresh").click()
            page.wait_for_timeout(2500)
            assert toggle.is_checked()
            assert page.locator("#futuresQueryCount").inner_text() == before
            facts_counts = None
            if args.live and page.locator("#futuresQueryView").is_visible():
                page.locator('[data-query-view="facts"]').click()
                coverage = page.locator("#futuresFactsCoverage").inner_text()
                filtered_count = page.locator("#futuresQueryCount").inner_text()
                toggle.uncheck()
                facts_counts = {"filtered": filtered_count, "all": page.locator("#futuresQueryCount").inner_text()}
                assert page.locator("#futuresFactsCoverage").inner_text() == coverage
                toggle.check()
                assert page.locator("#futuresFactsCoverage").inner_text() == coverage
                page.locator('[data-query-view="local"]').click()
            page.locator("#futuresOrderFilter").scroll_into_view_if_needed()
            bounds = page.locator("#futuresOrderFilter").bounding_box()
            assert bounds and bounds["width"] > 100
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
            assert not errors and not writes, (errors, writes)
            page.screenshot(path=str(output / f"orders-{width}.png"), full_page=True)
            results.append({"width": width, "count": before, "filter": page.locator("#futuresOrderFilterCount").inner_text(),
                            "errors": errors, "writes": writes, "filter_bounds": bounds, "facts_counts": facts_counts})
            page.close()
        browser.close()
    (output / "result.json").write_text(json.dumps({"live": args.live, "results": results}, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps(results, ensure_ascii=False))


if __name__ == "__main__":
    main()
