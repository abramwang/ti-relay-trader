#!/usr/bin/env python3
"""Two duplicate closes and refresh, with every API intercepted. No broker I/O."""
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
    base = args.base_url.rstrip("/")
    origin = urlparse(base)
    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=False)
    errors, results = [], []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1440, 1000), (390, 844)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            page.on("pageerror", lambda e: errors.append(str(e)))
            page.add_init_script("window.EventSource=class extends EventTarget {close(){}}")
            dialogs, writes, orders, observations = [], [], [], []

            def dialog(d):
                dialogs.append(d.message)
                d.accept()

            page.on("dialog", dialog)

            def intercept(route):
                req = route.request
                url = urlparse(req.url)
                if url.netloc != origin.netloc:
                    route.abort()
                    return
                path = url.path.removeprefix("/futures-test")
                if not path.startswith("/v1/"):
                    if req.method not in ("GET", "HEAD"):
                        route.abort()
                    else:
                        route.continue_()
                    return
                now = datetime.now(timezone.utc).isoformat()
                if path == "/v1/futures/orders" and req.method == "POST":
                    body = req.post_data_json
                    writes.append(body)
                    assert len(writes) <= 2
                    o = body["order"]
                    assert o["offset_type"] == "C" and o["trade_side"] == "S" and o["qty"] == 1
                    gid = "relay-web-order-synthetic-close-" + str(len(writes))
                    orders.append({"account_id": "990000000001", "gateway_order_id": gid, "counter_session_id": "synthetic-only",
                        "trade_date": "20261208", "symbol": "a2701", "exchange": "DCE", "trade_side": "S", "offset_type": "C",
                        "order_qty": 1, "cum_filled_qty": 1, "leaves_qty": 0, "limit_price": o["price"], "gateway_status": "filled",
                        "submitted_at": now, "captured_at": now, "native_ids": {"order_sys_id": str(len(writes))}})
                    observations.append({"command_id": len(writes), "gateway_order_id": gid, "published_at": now})
                    data = {**body, "message_id": "synthetic-"+str(len(writes)), "gateway_order_id": gid,
                        "broker_state_known": False, "retry_safe": False,
                        "publication": {"command_id": len(writes), "state": "published", "command_published": True}}
                    route.fulfill(status=202, json={"ok": True, "data": data})
                    return
                if req.method != "GET":
                    errors.append("unexpected write " + path)
                    route.abort()
                    return
                if path == "/v1/futures/terminal":
                    group = {"symbol": "a2701", "exchange": "DCE", "trade_side": "S", "offset_type": "C", "hedge_type": "speculation",
                        "order_qty": 1, "limit_price": "5180", "orders": observations}
                    data = {"accounts": [{"account_id": "990000000001", "alias": "离线测试 · 非柜台证据",
                        "route": {"env": "test", "broker_id": "ctp_fixture", "gateway_id": "synthetic-only", "account_id": "990000000001"},
                        "connection_state": "execution", "queries": [], "local_orders": orders, "local_fills": [],
                        "heartbeat": {"counter_session_id": "synthetic-only", "trade_date": "20261208", "connection_generation": 1,
                            "broker_ready": True, "settlement_confirmed": True, "produced_at": now},
                        "execution": {"trade_date": "20261208", "price_source": "manual_test_limit.v1", "markets": [{"exchange": "DCE", "manual_test": True,
                            "max_order_qty": 10, "close_model": "combined", "submit_enabled": True, "cancel_enabled": True,
                            "valid_until": (datetime.now(timezone.utc)+timedelta(seconds=60)).isoformat()}]},
                        "activity": {"scope": "relay_published_commands", "trade_date": "20261208", "day_source": "heartbeat", "submit_count": len(writes),
                            "cancel_count": 0, "publication_unknown": 0, "close_repetition": {"repeated_count": max(0, len(writes)-1), "groups": [group] if observations else []}}}]}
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
            page.locator("#futuresAccountEntry").wait_for(state="visible")
            page.locator("#marketSelector").select_option("DCE")
            page.locator("#symbolInput").fill("A2701")
            page.locator("#symbolSuggest button").filter(has_text="A2701.DCE").click()
            page.locator('[data-side="S"]').click()
            page.locator("#futuresOffset").select_option("C")
            page.locator("#priceInput").fill("5180")
            page.locator("#qtyInput").fill("1")
            page.locator("#submitOrderButton").click()
            page.wait_for_function("document.querySelector('#futuresCloseRepeatHint').textContent.includes('第 2 笔')")
            page.locator("#priceInput").fill("5180.00")
            page.locator("#submitOrderButton").click()
            page.wait_for_function("document.querySelector('#futuresCloseRepeatSummary').textContent.includes('其中 1 笔重复')")
            assert len(writes) == 2 and len(dialogs) == 2
            assert "重复平仓提醒" in dialogs[1] and "第 2 笔" in dialogs[1]
            assert page.locator("#futuresCloseRepeatRows tr").count() == 2
            page.reload(wait_until="domcontentloaded")
            page.locator("#futuresCloseRepeatAlert").wait_for(state="visible")
            assert "其中 1 笔重复" in page.locator("#futuresCloseRepeatSummary").inner_text()
            assert page.locator("#futuresCloseRepeatRows tr").count() == 2
            page.locator("#futuresCloseRepeatAlert").scroll_into_view_if_needed()
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 2")
            page.screenshot(path=str(out / f"duplicate-close-{width}.png"), full_page=True)
            notice=page.locator("#futuresCloseRepeatAlert")
            notice.locator("summary strong").click()
            page.wait_for_timeout(2500)
            assert not notice.evaluate("n=>n.open") and page.locator("#futuresCloseRepeatRows").is_hidden()
            notice.locator("[data-futures-notice-clear]").click()
            page.wait_for_timeout(2500)
            assert notice.is_hidden() and "重复平仓 1 笔" in page.locator("#futuresCloseRepeatStatus").inner_text()
            page.locator("#futuresSubmitThreshold").fill("1")
            page.locator("#futuresSubmitThreshold").press("Tab")
            alert=page.locator("#futuresActivityAlert")
            alert.wait_for(state="visible")
            assert "报单笔数 2" in page.locator("#futuresActivityMessage").inner_text()
            alert.locator("[data-futures-notice-clear]").click()
            page.wait_for_timeout(2500)
            assert alert.is_hidden() and page.locator("#futuresSubmitCount").inner_text()=="2"
            assert len(writes)==2
            results.append({"viewport": [width, height], "simulated_closes": 2, "duplicates": 1, "survives_reload": True,
                "clear_preserves_statistics": True,"collapse_and_clear_survive_poll":True})
            page.close()
        browser.close()
    assert not errors, errors
    report = {"synthetic_only": True, "broker_commands_sent": 0, "results": results, "errors": errors}
    (out / "result.json").write_text(json.dumps(report, ensure_ascii=False, indent=2)+"\n")
    print(json.dumps(report))


if __name__ == "__main__":
    main()
