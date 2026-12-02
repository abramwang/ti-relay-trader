#!/usr/bin/env python3
"""Opt-in local TEST viewer verification. Real GET responses, no injected facts."""
import argparse
import json
from pathlib import Path
from urllib.parse import urlparse
from urllib.request import ProxyHandler, build_opener

from playwright.sync_api import sync_playwright


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--account", required=True)
    parser.add_argument("--output", required=True, help="Private screenshots/evidence directory")
    parser.add_argument("--mount-path", default="", choices=("", "/futures-test"))
    args = parser.parse_args()
    base = args.base_url.rstrip("/")
    origin = urlparse(base)
    assert origin.scheme == "http" and origin.hostname in ("127.0.0.1", "localhost"), "local viewer only"
    assert not origin.username and not origin.password and origin.path in ("", "/")
    local = build_opener(ProxyHandler({}))

    def get(path):
        with local.open(base + args.mount_path + path, timeout=15) as response:
            body = json.load(response)
        assert body["ok"] is True
        return body["data"]

    status = get("/v1/status")
    assert status["environment"] == "test" and status["accounts"]["trading_enabled"] == 0
    snapshot = get("/v1/futures/terminal")
    assert snapshot["mode"] == "query_observation_only"
    assert not snapshot["trading_enabled"] and not snapshot["cancel_enabled"]
    account = next(a for a in snapshot["accounts"] if a["account_id"] == args.account)
    assert not account.get("ledger_error") and not account.get("local_order_error")
    assert not account["trading_enabled"] and not account["cancel_enabled"]
    facts = [q for q in account["queries"] if q["state"] == "facts_ready"]
    assert facts, "no persisted facts to verify"
    for q in facts:
        f = q["facts"]
        assert q["response_persisted"] and q["response_validated"] and not q["business_published"]
        assert f["facts_complete"] and f["raw_completed"]
        assert not f["ledger_eligible"] and not f["risk_eligible"]
        assert f["coverage"]["raw_rows"] == f["coverage"]["observed_rows"] == q["row_count"] == len(f["items"])

    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=True)
    errors, writes, results, crossed_api_paths = [], [], [], []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1600, 1000), (390, 844)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            page.on("pageerror", lambda error: errors.append(str(error)))

            def guard(route):
                request = route.request
                if request.method != "GET":
                    writes.append({"method": request.method, "path": urlparse(request.url).path})
                    route.abort()
                elif urlparse(request.url).netloc != origin.netloc:
                    route.abort()
                elif args.mount_path and urlparse(request.url).path.startswith("/v1/"):
                    crossed_api_paths.append(urlparse(request.url).path)
                    route.abort()
                else:
                    route.continue_()

            page.route("**/*", guard)
            page.goto(base + (args.mount_path + "/" if args.mount_path else "/trade"), wait_until="domcontentloaded")
            if args.mount_path:
                assert page.locator("#environmentBadge").get_attribute("data-environment") == "test"
                assert "只读" in page.locator("#environmentBadge").inner_text()
                assert page.locator("#securitiesReturnLink").get_attribute("href") == "/trade"
            page.locator("#futuresAccountEntry").click()
            page.locator("#futuresAccount").select_option(args.account)
            for q in facts:
                action = q["action"]
                page.locator(f'[data-futures-query="{action}"]').click()
                page.wait_for_function("count => document.querySelector('#futuresFactsCoverage').textContent.includes('原生 ' + count)", arg=q["row_count"])
                assert "事实已收齐" in page.locator("#futuresQueryStatus").inner_text()
                if q["counter_session_id"] != (account.get("heartbeat") or {}).get("counter_session_id"):
                    assert "历史会话采样" in page.locator("#futuresQueryStatus").inner_text()
                assert "未用于账本 / 风控" in page.locator("#futuresFactsToolbar").inner_text()
                assert page.locator("#futuresQueryTable [data-futures-cancel]").count() == 0
                assert page.locator("#submitOrderButton").is_disabled()
                assert page.locator("#futuresQueryTable tbody tr").count() == min(20, q["row_count"])
                if q["facts"]["items"]:
                    row = page.locator("#futuresQueryTable details").first
                    row.locator("summary").click()
                    actual = json.loads(row.locator("pre").inner_text())
                    assert actual in q["facts"]["items"], "native evidence differs from persisted API fact"
                    row.locator("summary").click()
                page.locator("#futuresQueryWrap").evaluate("e=>e.scrollLeft=0")
                page.locator(".futures-ledger-panel").scroll_into_view_if_needed()
                assert page.evaluate("document.documentElement.scrollWidth <= innerWidth+2")
                assert page.locator("#futuresFactsToolbar").evaluate("e=>e.scrollWidth <= e.clientWidth+2")
                page.locator(".futures-ledger-panel").screenshot(path=str(out / f"{action}-{width}.png"))
                page.locator("#futuresFactsFilter").select_option("unresolved")
                count = q["facts"]["coverage"]["unresolved_rows"]
                if count:
                    assert page.locator("#futuresQueryTable tbody tr").count() == min(20, count)
                else:
                    assert "无待核验记录" in page.locator("#futuresQueryTable").inner_text()
                page.locator("#futuresFactsFilter").select_option("all")
                results.append({"viewport": [width, height], "action": action, "rows": q["row_count"],
                                "unresolved": count, "query_session": q["counter_session_id"], "trade_date": q["trade_date"]})
            with page.expect_response(lambda r: urlparse(r.url).path == args.mount_path + "/v1/futures/terminal"):
                page.locator("#futuresAccountRefresh").click()
            page.screenshot(path=str(out / f"viewer-{width}.png"), full_page=True)
            page.close()
        browser.close()
    assert not errors and not writes and not crossed_api_paths, (errors, writes, crossed_api_paths)
    report = {"synthetic": False, "results": results, "errors": errors, "write_requests": writes,
              "observed_heartbeat": account.get("heartbeat"), "query_count": len(facts), "crossed_api_paths": crossed_api_paths}
    (out / "browser-result.json").write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps({"results": results, "errors": errors, "write_requests": writes}))


if __name__ == "__main__":
    main()
