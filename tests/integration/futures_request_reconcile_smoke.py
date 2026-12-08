#!/usr/bin/env python3
"""Absent request reconciliation and order sorting. All APIs intercepted."""
import argparse
from datetime import datetime, timedelta, timezone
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
    base, origin = args.base_url.rstrip("/"), urlparse(args.base_url)
    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=False)
    errors, results = [], []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1440, 1000), (390, 844)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            page.on("pageerror", lambda e: errors.append(str(e)))
            a = account()
            a["queries"] = []
            a["local_orders"] = [{**a["local_orders"][0], "gateway_order_id": gid,
                "captured_at": f"2026-12-08T09:00:0{i}+08:00", "order_qty": qty,
                "leaves_qty": qty, "trade_date": "20261208"}
                for i, gid, qty in [(1, "synthetic-a-older", 2), (2, "synthetic-z-newer", 3)]]
            a["heartbeat"].update(trade_date="20261208", broker_ready=True, settlement_confirmed=True)
            intent = {"account_id": a["account_id"], "security_id": "M2701.DCE", "trade_date": "20261208",
                "trade_side": "B", "offset_type": "O", "hedge_type": "speculation", "qty": 2, "price": "2400.000"}
            body = {"idempotency_key": "synthetic-absent-request", "order": intent}
            record = {"kind": "submit", "account": a["account_id"], "route": json.dumps(a["route"], separators=(",", ":")),
                "body": body, "state": "unknown", "at": "2026-12-08T08:53:18+08:00", "error": "HTTP 503"}
            page.add_init_script("""window.EventSource=class extends EventTarget {close(){}};
                if(!sessionStorage.getItem('relay.futures.test.commands.v1'))
                sessionStorage.setItem('relay.futures.test.commands.v1', %s);""" % json.dumps(json.dumps([record])))
            reconciles, writes, closed = [], [], []

            def intercept(route):
                req, url = route.request, urlparse(route.request.url)
                if url.netloc != origin.netloc:
                    route.abort()
                    return
                path = url.path.removeprefix("/futures-test")
                if path == "/v1/futures/order-command/reconcile" and req.method == "POST":
                    assert req.post_data_json == body
                    reconciles.append(req.post_data_json)
                    closed.append(True)
                    route.fulfill(json={"ok": True, "data": {**body, "request_closed": True,
                        "message_id": "", "gateway_order_id": "", "client_order_id": "",
                        "broker_state_known": False, "retry_safe": False,
                        "publication": {"command_id": 0, "state": "not_published", "command_published": False,
                            "broker_accepted": False, "reason": "unregistered_request_closed"}}})
                    return
                if req.method not in ("GET", "HEAD"):
                    writes.append(path)
                    route.abort()
                    return
                if not path.startswith("/v1/"):
                    route.continue_()
                    return
                if path == "/v1/futures/order-command":
                    route.fulfill(status=404, json={"ok": False, "error": {"code": "NOT_FOUND", "message": "futures order request not found"}})
                    return
                if path == "/v1/futures/terminal":
                    a["heartbeat"]["produced_at"] = datetime.now(timezone.utc).isoformat()
                    a["execution"] = {"trade_date": "20261208", "price_source": "manual_test_limit.v1",
                        "markets": [{"exchange": "DCE", "manual_test": True, "max_order_qty": 10,
                            "close_model": "combined", "submit_enabled": True, "cancel_enabled": True,
                            "valid_until": (datetime.now(timezone.utc)+timedelta(seconds=60)).isoformat()}]}
                    data = {"accounts": [a]}
                elif path == "/v1/status":
                    data = {"environment": "test", "status": "ok", "trading_day": {"trade_date": "20261208", "date": "20261208"}}
                elif path == "/v1/meridian/futures/instruments":
                    data = {"data": [{"security_id": "M2701.DCE", "source_instrument_id": "m2701", "instrument_name": "豆粕",
                        "exchange_id": "DCE", "price_tick": 1, "volume_multiple": 10, "trading_status": "active"}], "meta": {}}
                else:
                    data = {"data": [], "meta": {}, "accounts": [], "positions": [], "orders": [], "fills": []}
                route.fulfill(json={"ok": True, "data": data})

            page.route("**/*", intercept)
            page.goto(base + "/futures-test/", wait_until="domcontentloaded")
            page.wait_for_function("document.getElementById('futuresExecutionRecords').textContent.includes('已核对未登记')")
            assert len(reconciles) == 1
            text = page.locator("#futuresExecutionRecords").inner_text()
            assert "2 手 × 2400.000" in text and "未发送柜台" in text
            page.locator("#marketSelector").select_option("DCE")
            page.locator("#symbolInput").fill("M2701")
            page.locator("#symbolSuggest button").filter(has_text="M2701.DCE").click()
            page.locator("#priceInput").fill("2400")
            page.locator("#qtyInput").fill("3")
            page.wait_for_function("!document.getElementById('submitOrderButton').disabled")
            page.locator('[data-futures-query="order.list.query"]').click()
            rows = page.locator("#futuresQueryTable tbody tr")
            assert rows.count() == 2 and "synthetic-z-newer" in rows.first.inner_text()
            assert "3" in rows.first.inner_text() and "synthetic-a-older" in rows.nth(1).inner_text()
            panel = page.locator("#futuresExecutionRecords")
            panel.scroll_into_view_if_needed()
            assert panel.evaluate("e=>e.getBoundingClientRect().top < document.getElementById('futuresQueryTabs').getBoundingClientRect().top")
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 2")
            page.screenshot(path=str(out / f"request-reconciled-{width}.png"), full_page=True)
            page.reload(wait_until="domcontentloaded")
            page.wait_for_function("document.getElementById('futuresExecutionRecords').textContent.includes('已核对未登记')")
            assert len(reconciles) == 1 and not writes
            results.append({"viewport": [width, height], "reconciliation_calls": len(reconciles),
                "resubmits": 0, "request_quantity_preserved": True, "latest_order_first": True})
            page.close()
        browser.close()
    assert not errors, errors
    report = {"synthetic_only": True, "broker_commands_sent": 0, "results": results, "errors": errors}
    (out / "result.json").write_text(json.dumps(report, ensure_ascii=False, indent=2)+"\n")
    print(json.dumps(report))


if __name__ == "__main__":
    main()
