#!/usr/bin/env python3
"""Synthetic facts UI regression. Every API is intercepted; no broker/Redis I/O."""
import argparse
import copy
import hashlib
import json
from pathlib import Path
from urllib.parse import urlparse

from playwright.sync_api import sync_playwright


STAMP = "2026-12-01T18:31:07+08:00"
ACCOUNT = "990000000001"


def fact(index, values, issue=None):
    fields = {"OrderRef": "30303030303030303030313600", "RequestID": "00000000"}
    encoded = json.dumps(fields, sort_keys=True, separators=(",", ":")).encode()
    return {"observation_id": "ctp-query-observation-v1-" + f"{index:064x}", "source_index": index,
            "native": {"format": "ctp.6.7.13.named-member-hex.le.v1", "fields_hex": fields,
                       "fields_sha256": hashlib.sha256(encoded).hexdigest(), "collected_at": STAMP},
            "values": values, "quality": {"state": "unresolved" if issue else "mapped",
                                          "association": "unassociated" if issue else "verified",
                                          "issues": [issue] if issue else []},
            "ledger_eligible": False, "risk_eligible": False}


def query(action, items):
    unresolved = sum(r["quality"]["state"] == "unresolved" for r in items)
    return {"action": action, "message_id": "synthetic-query-" + action, "gateway_id": ACCOUNT,
            "counter_session_id": "synthetic-current-session", "trade_date": "20261201",
            "requested_at": STAMP, "produced_at": STAMP, "code": "OK", "state": "facts_ready",
            "reviewed": False, "response_validated": True, "response_persisted": True,
            "business_published": False, "row_count": len(items),
            "facts": {"representation": "ctp.query_facts.v1", "raw_completed": True, "facts_complete": True,
                      "standard_status": "failed" if unresolved else "completed", "standard_reason": "synthetic_quality" if unresolved else None,
                      "ledger_eligible": False, "risk_eligible": False,
                      "coverage": {"scope": "whole_result", "raw_rows": len(items), "observed_rows": len(items),
                                   "mapped_rows": len(items) - unresolved, "unresolved_rows": unresolved}, "items": items}}


def account():
    order = {"account_id": ACCOUNT, "trade_date": "20261201", "symbol": "m2701", "exchange": "DCE",
             "trade_side": "B", "offset_type": "O", "limit_price": "2400.12345678", "order_qty": 2,
             "cum_filled_qty": 0, "leaves_qty": 2, "gateway_status": "working", "submitted_at": STAMP,
             "native_ids": {"order_sys_id": "00031234", "order_ref": "000000000016"}}
    orders = [fact(i, copy.deepcopy(order), "missing_order_sys_id" if i < 4 else None) for i in range(23)]
    for row in orders[:4]:
        row["values"]["native_ids"]["order_sys_id"] = ""
    orders[0]["quality"]["issues"].append('<img src=x onerror="window.badFact=true">')
    orders[1]["values"] = None
    fill = {"symbol": "m2701", "exchange": "DCE", "trade_side": "B", "offset_type": "O", "price": "2400.12345678",
            "qty": 1, "fee": None, "fee_complete": False, "native_trade_type": None,
            "native_ids": {"trade_id": "000451", "order_ref": "000000000016", "order_sys_id": "00031234"}, "matched_at": STAMP}
    funds = {"futures": {"scope": {"account_id": ACCOUNT, "currency_id": "CNY", "biz_type": None},
                         "scope_verified": False, "balance": "123456.78901234", "available": "0", "curr_margin": None}}
    return {"account_id": ACCOUNT, "alias": "合成期货事实账户", "route": {"env": "test", "broker_id": "ctp_fixture", "gateway_id": ACCOUNT, "account_id": ACCOUNT},
            "connection_state": "execution", "heartbeat": {"produced_at": STAMP, "counter_session_id": "synthetic-current-session"},
            "queries": [query("order.list.query", orders), query("fill.list.query", [fact(0, fill, "unknown_trade_type")]),
                        query("account.asset.query", [fact(0, funds, "unknown_biz_type")]),
                        {"action": "account.positions.query", "state": "not_queried", "row_count": None}],
            "local_orders": [{**order, "gateway_order_id": "relay-web-order-local", "counter_session_id": "synthetic-current-session"}]}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--base-url", default="http://127.0.0.1:19194")
    parser.add_argument("--output", default="outputs/recovery/futures-query-facts-20261201")
    args = parser.parse_args()
    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=True)
    errors, writes, results = [], [], []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1600, 1000), (390, 844)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            page.on("pageerror", lambda error: errors.append(str(error)))
            page.add_init_script("window.EventSource=class extends EventTarget {close(){}}")
            a = account()
            other = {**account(), "account_id": "990000000002", "queries": [], "local_orders": []}
            other["route"] = {**other["route"], "account_id": other["account_id"], "gateway_id": other["account_id"]}
            state = {"fail": False, "reads": 0}

            def intercept(route):
                req = route.request
                path = urlparse(req.url).path
                if not req.url.startswith(args.base_url):
                    route.abort()
                    return
                if not path.startswith("/v1/"):
                    route.continue_()
                    return
                if req.method != "GET":
                    writes.append(req.url)
                    route.abort()
                    return
                if path == "/v1/futures/terminal":
                    state["reads"] += 1
                    if state["fail"]:
                        route.fulfill(status=503, json={"ok": False})
                        return
                    data = {"accounts": [a, other]}
                elif path == "/v1/status":
                    data = {"environment": "test", "status": "ok", "trading_day": {"date": "20261201", "trade_date": "20261201"}}
                else:
                    data = {"data": [], "meta": {}, "accounts": [], "positions": [], "orders": [], "fills": []}
                route.fulfill(json={"ok": True, "data": data})

            page.route("**/*", intercept)
            page.goto(args.base_url + "/trade", wait_until="domcontentloaded")
            page.locator("#futuresAccountEntry").click()
            page.locator('[data-futures-query="order.list.query"]').click()
            page.locator('[data-query-view="facts"]').click()
            page.wait_for_function("document.querySelector('#futuresFactsCoverage').textContent.includes('原生 23')")
            assert "事实已收齐" in page.locator("#futuresQueryStatus").inner_text()
            assert "历史会话" not in page.locator("#futuresQueryStatus").inner_text()
            assert "未用于账本 / 风控" in page.locator("#futuresFactsToolbar").inner_text()
            assert page.locator("#futuresQueryTable tbody tr").count() == 20
            assert page.locator("#futuresQueryTable [data-futures-cancel]").count() == 0
            assert page.locator("#futuresQueryTable img").count() == 0
            assert page.evaluate("window.badFact") is None
            assert "2400.12345678" in page.locator("#futuresQueryTable tbody").inner_text()
            page.locator("#futuresQueryNext").click()
            assert page.locator("#futuresQueryTable tbody tr").count() == 3
            assert page.locator("#futuresQueryNext").is_disabled()
            page.locator("#futuresFactsFilter").select_option("unresolved")
            assert page.locator("#futuresQueryTable tbody tr").count() == 4
            assert "4 / 23" in page.locator("#futuresQueryCount").inner_text()
            page.locator("#futuresQueryTable th button").first.click()
            assert page.locator("#futuresQueryTable tbody td").first.inner_text() == "4"
            raw = page.locator("#futuresQueryTable details").first
            raw.locator("summary").click()
            original = json.loads(raw.locator("pre").inner_text())
            assert original == a["queries"][0]["facts"]["items"][3]
            page.wait_for_timeout(5500)
            assert raw.evaluate("e=>e.open"), "polling must not close native evidence"
            assert "00000000" in raw.locator("pre").inner_text()
            raw.locator("summary").click()
            page.locator("#futuresQueryWrap").evaluate("e=>e.scrollLeft=0")
            page.locator(".futures-ledger-panel").scroll_into_view_if_needed()
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth+2")
            assert page.locator("#futuresFactsToolbar").evaluate("e=>e.scrollWidth<=e.clientWidth+2")
            assert page.locator("#futuresQueryWrap").evaluate("e=>e.clientHeight>=178")
            page.screenshot(path=str(out / f"facts-{width}.png"), full_page=True)
            page.locator(".futures-ledger-panel").screenshot(path=str(out / f"panel-{width}.png"))
            page.locator('[data-query-view="local"]').click()
            assert page.locator("#futuresFactsToolbar").is_hidden()
            assert page.locator("#futuresQueryTable tbody tr").count() == 1
            assert page.locator("#futuresQueryTable [data-futures-cancel]").is_disabled()
            assert "relay-web-order-local" in page.locator("#futuresQueryTable").inner_text()
            page.locator('[data-query-view="facts"]').click()
            assert page.locator("#futuresQueryTable [data-futures-cancel]").count() == 0
            page.locator('[data-futures-query="account.asset.query"]').click()
            assert page.locator("#futuresQueryView").is_hidden()
            assert "业务范围未知" in page.locator("#futuresQueryTable").inner_text()
            assert "123456.78901234" in page.locator("#futuresQueryTable").inner_text()
            headers = page.locator("#futuresQueryTable th").all_text_contents()
            cells = page.locator("#futuresQueryTable tbody tr").first.locator("td")
            column = lambda name: next(i for i, text in enumerate(headers) if text.startswith(name))
            assert cells.nth(column("可用（未核验）")).inner_text() == "0"
            assert cells.nth(column("保证金")).inner_text() == "--"
            assert cells.nth(column("业务类型")).inner_text() == "未知"
            page.locator('[data-futures-query="fill.list.query"]').click()
            assert "成交类型未知" in page.locator("#futuresQueryTable").inner_text()
            assert "000451" in page.locator("#futuresQueryTable").inner_text()
            page.locator("#futuresQuerySource summary").click()
            assert '"ledger_eligible": false' in page.locator("#futuresQueryAudit").inner_text()

            def refresh():
                with page.expect_response(lambda r: urlparse(r.url).path == "/v1/futures/terminal"):
                    page.locator("#futuresAccountRefresh").click()
                page.wait_for_timeout(150)

            fills = a["queries"][1]
            fills["counter_session_id"] = "synthetic-old-session"
            refresh()
            assert "历史会话采样" in page.locator("#futuresQueryStatus").inner_text()
            fills["response_persisted"] = False
            refresh()
            assert "结果待持久化" in page.locator("#futuresFactsToolbar").inner_text()
            fills["facts"]["items"] = []
            fills["facts"]["coverage"] = {"scope": "whole_result", "raw_rows": 0, "observed_rows": 0, "mapped_rows": 0, "unresolved_rows": 0}
            fills["row_count"] = 0
            refresh()
            assert "完整查询事实：0" in page.locator("#futuresQueryTable").inner_text()
            page.locator("#futuresFactsFilter").select_option("unresolved")
            assert "无待核验记录" in page.locator("#futuresQueryTable").inner_text()
            fills["state"] = "collecting"
            refresh()
            assert "分页未完整" in page.locator("#futuresQueryStatus").inner_text()
            assert "不代表空仓" in page.locator("#futuresQueryTable").inner_text()
            assert page.locator("#futuresFactsToolbar").is_hidden()
            fills["state"] = "facts_ready"
            fills["facts"]["risk_eligible"] = True
            refresh()
            assert "不可展示" in page.locator("#futuresQueryStatus").inner_text()
            assert "不代表空仓" in page.locator("#futuresQueryTable").inner_text()
            state["fail"] = True
            refresh()
            assert "读取失败" in page.locator("#futuresQueryStatus").inner_text()
            assert "不代表空仓" in page.locator("#futuresQueryTable").inner_text()
            assert page.locator("#futuresQueryCount").inner_text() == "--"
            state["fail"] = False
            refresh()
            page.locator("#futuresAccount").select_option(other["account_id"])
            assert "尚无查询结果" in page.locator("#futuresQueryStatus").inner_text()
            assert page.locator("#futuresFactsToolbar").is_hidden()
            assert page.locator("#futuresQueryTable details").count() == 0
            assert page.locator("#submitOrderButton").is_disabled()
            results.append({"viewport": [width, height], "readonly": True, "api_gets": state["reads"], "isolated_facts": True})
            page.close()
        browser.close()
    assert not errors and not writes, (errors, writes)
    (out / "browser-result.json").write_text(json.dumps({"results": results, "errors": errors, "writes": writes}, indent=2) + "\n")
    print(json.dumps(results))


if __name__ == "__main__":
    main()
