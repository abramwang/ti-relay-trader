#!/usr/bin/env python3
"""Browser-only live event updates. All APIs intercepted; every write blocked."""
import argparse
from datetime import datetime, timezone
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
        for width, height in [(1920, 1080), (1440, 1000), (1366, 768), (1024, 768), (390, 844)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            page.on("pageerror", lambda error: errors.append(str(error)))
            page.add_init_script("window.EventSource=class extends EventTarget {close(){}}")
            a = account()
            a["local_fills"] = []
            order = a["local_orders"][0]
            order["limit_price"] = "2400"
            intent = {"account_id": a["account_id"], "security_id": "M2701.DCE", "trade_date": "20261201",
                      "trade_side": "B", "offset_type": "O", "hedge_type": "speculation", "qty": 2, "price": "2400"}
            record = {"kind": "submit", "account": a["account_id"], "route": json.dumps(a["route"], separators=(",", ":")),
                      "body": {"idempotency_key": "synthetic-unsent", "order": intent}, "state": "registered"}
            page.add_init_script("sessionStorage.setItem('relay.futures.test.commands.v1', " + json.dumps(json.dumps([record])) + ");")
            state = {"reads": 0, "checks": 0}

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
                    a["heartbeat"]["produced_at"] = datetime.now(timezone.utc).isoformat()
                    data = {"accounts": [a]}
                elif path == "/v1/futures/order-command":
                    state["checks"] += 1
                    data = {"idempotency_key": "synthetic-unsent", "message_id": "synthetic-unsent",
                            "gateway_order_id": "relay-web-order-unsent", "order": intent,
                            "broker_state_known": False, "retry_safe": False,
                            "publication": {"command_id": 1, "state": "not_published", "command_published": False,
                                            "reason": "prepublication_gate_closed"}}
                elif path == "/v1/status":
                    data = {"environment": "test", "status": "ok", "trading_day": {"trade_date": "20261201", "date": "20261201"}}
                else:
                    data = {"data": [], "meta": {}, "accounts": [], "positions": [], "orders": [], "fills": []}
                route.fulfill(json={"ok": True, "data": data})

            page.route("**/*", intercept)
            page.goto(base + "/futures-test/", wait_until="domcontentloaded")
            page.locator('[data-futures-query="order.list.query"]').click()
            page.wait_for_function("document.getElementById('futuresQueryStatus').textContent.includes('实时委托')")
            assert page.locator('[data-query-view="local"]').get_attribute("aria-pressed") == "true"
            assert page.locator("#futuresQueryTable tbody tr").count() == 1
            assert "已报" in page.locator("#futuresQueryTable").inner_text()
            page.wait_for_function("document.getElementById('futuresExecutionRecords').textContent.includes('未发送柜台')")
            assert state["checks"] == 1
            reads = state["reads"]
            order.update(gateway_status="filled", cum_filled_qty=2, leaves_qty=0)
            a["local_fills"] = [{"fill_id": "synthetic-live-fill", "gateway_order_id": order["gateway_order_id"],
                                 "trade_date": "20261201", "symbol": "m2701", "exchange": "DCE", "trade_side": "B",
                                 "offset_type": "O", "price": "2400", "qty": 2, "fee": None, "fee_complete": False,
                                 "matched_at": "2026-12-01T18:40:01+08:00", "native_ids": {"order_sys_id": "00031234"}}]
            # No refresh click: the existing terminal timer must fetch new events.
            page.wait_for_function("document.getElementById('futuresQueryTable').textContent.includes('全部成交')", timeout=10000)
            assert state["reads"] > reads
            page.locator('[data-futures-query="fill.list.query"]').click()
            page.wait_for_function("document.getElementById('futuresQueryStatus').textContent.includes('实时成交')")
            assert page.locator("#futuresQueryTable tbody tr").count() == 1
            assert "synthetic-live-fill" in page.locator("#futuresQueryTable").inner_text()
            assert page.locator("#futuresQueryTable tbody td").nth(8).inner_text() == "--"
            page.locator('[data-query-view="facts"]').click()
            assert "成交类型未知" in page.locator("#futuresQueryTable").inner_text()
            assert "synthetic-live-fill" not in page.locator("#futuresQueryTable").inner_text()
            page.locator('[data-query-view="local"]').click()
            a["local_orders"] = [{**order, "gateway_order_id": f"synthetic-order-{i}"} for i in range(12)]
            a["local_orders"][0]["gateway_order_id"] = "synthetic-order-" + "f" * 64
            a["local_fills"] = [{**a["local_fills"][0], "fill_id": f"synthetic-fill-{i}"} for i in range(12)]
            page.locator("#futuresAccountRefresh").click()
            page.wait_for_function("document.querySelectorAll('#futuresQueryTable tbody tr').length === 12")
            table_sizes = {}
            for action in ("order.list.query", "fill.list.query"):
                page.locator(f'[data-futures-query="{action}"]').click()
                page.locator("#futuresQueryWrap").scroll_into_view_if_needed()
                table_sizes[action] = page.evaluate("""() => {
                    const wrap = document.getElementById('futuresQueryWrap');
                    wrap.scrollTop = 0;
                    const box = wrap.getBoundingClientRect();
                    const panel = document.querySelector('.futures-ledger-panel').getBoundingClientRect();
                    const head = document.querySelector('#futuresQueryTable thead').getBoundingClientRect();
                    const top = Math.max(box.top, panel.top, head.bottom, 0);
                    const bottom = Math.min(box.bottom, panel.bottom, innerHeight);
                    const rows = [...document.querySelectorAll('#futuresQueryTable tbody tr')];
                    return {height: box.height, visible_rows: rows.filter(row => {
                        const r = row.getBoundingClientRect();
                        return r.top >= top - 1 && r.bottom <= bottom + 1;
                    }).length, scrollable: wrap.scrollHeight > wrap.clientHeight};
                }""")
                assert table_sizes[action]["height"] >= 300, table_sizes
                assert table_sizes[action]["visible_rows"] >= 6, table_sizes
                assert table_sizes[action]["scrollable"], table_sizes
                page.locator("#futuresQueryPager").scroll_into_view_if_needed()
                assert page.locator("#futuresQueryNext").is_visible()
            page.locator("#futuresQueryWrap").scroll_into_view_if_needed()
            layout = page.evaluate("""() => {
                const rect = selector => {
                    const r = document.querySelector(selector).getBoundingClientRect();
                    return {top:r.top, bottom:r.bottom, left:r.left, right:r.right, height:r.height, width:r.width};
                };
                return {main:rect('.terminal-main'), order:rect('#marketPanel'),
                    chart:rect('#tradeChartPanel'), ledger:rect('.futures-ledger-panel'),
                    contract:rect('.futures-contract-panel'),
                    center_scroll:document.querySelector('.futures-center-column').scrollTop};
            }""")
            if width > 1100:
                assert abs(layout["order"]["height"] - layout["main"]["height"]) <= 1, layout
                assert abs(layout["order"]["top"] - layout["main"]["top"]) <= 1, layout
                assert abs(layout["chart"]["left"] - layout["ledger"]["left"]) <= 1, layout
                assert abs(layout["chart"]["width"] - layout["ledger"]["width"]) <= 1, layout
                assert layout["order"]["right"] <= layout["ledger"]["left"], layout
                assert layout["ledger"]["right"] <= layout["contract"]["left"], layout
                assert layout["center_scroll"] > 0, layout
                page.locator("#submitOrderButton").scroll_into_view_if_needed()
                assert page.evaluate("""() => {
                    const order=document.getElementById('marketPanel').getBoundingClientRect();
                    const button=document.getElementById('submitOrderButton').getBoundingClientRect();
                    return button.top >= order.top && button.bottom <= order.bottom &&
                        button.left >= order.left && button.right <= order.right;
                }"""), layout
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 2")
            page.screenshot(path=str(out / f"live-events-{width}.png"), full_page=True)
            results.append({"viewport": [width, height], "terminal_reads": state["reads"],
                            "status_gets": state["checks"], "live_fills": 12, "table_sizes": table_sizes, "layout": layout,
                            "automatic_order_transition": True})
            page.close()
        browser.close()
    assert not errors and not writes, (errors, writes)
    report = {"synthetic_only": True, "broker_commands_sent": 0, "results": results, "errors": errors, "writes": writes}
    (out / "result.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps(report))


if __name__ == "__main__":
    main()
