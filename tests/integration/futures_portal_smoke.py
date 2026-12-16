#!/usr/bin/env python3
"""Opt-in same-site production/TEST navigation check; browser writes are blocked."""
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
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    base = args.base_url.rstrip("/")
    origin = urlparse(base)
    assert origin.scheme in ("http", "https") and origin.hostname
    assert not origin.username and not origin.password and not origin.query and origin.path in ("", "/")
    http = build_opener(ProxyHandler({}))

    def get(path):
        with http.open(base + path, timeout=15) as response:
            body = json.load(response)
        assert body["ok"]
        return body["data"]

    production = get("/v1/status")
    assert production["environment"] == "production"
    test = get("/futures-test/v1/status")
    assert test["environment"] == "test" and test["accounts"]["trading_enabled"] == 0
    terminal = get("/futures-test/v1/futures/terminal")
    assert terminal["mode"] == "query_observation_only"
    assert not terminal["trading_enabled"] and not terminal["cancel_enabled"]
    assert args.account in [a["account_id"] for a in terminal["accounts"]]
    assert all(a["route"]["env"] == "test" for a in terminal["accounts"])
    assert args.account not in [a["account_id"] for a in get("/v1/accounts")["accounts"]]
    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=True)
    writes, crossed, errors, checks = [], [], [], []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1600, 1000), (390, 844)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            page.on("pageerror", lambda error: errors.append(str(error)))

            def guard(route):
                request = route.request
                url = urlparse(request.url)
                if request.method != "GET":
                    writes.append(request.method + " " + url.path)
                    route.abort()
                elif url.netloc != origin.netloc:
                    route.abort()
                elif urlparse(page.url).path.startswith("/futures-test/") and url.path.startswith("/v1/"):
                    crossed.append(url.path)
                    route.abort()
                else:
                    route.continue_()

            page.route("**/*", guard)
            page.goto(base + "/trade", wait_until="domcontentloaded")
            page.wait_for_function("document.querySelector('#environmentBadge').dataset.environment === 'production'")
            assert not page.locator("#isolatedFuturesLink, #futuresAccountEntry").count()
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 2")
            page.screenshot(path=str(out / f"production-{width}.png"))
            page.locator('[data-scope="test"]').click()
            page.locator("body[data-test-ledger=true]").wait_for()
            assert page.locator("#isolatedFuturesLink").inner_text() == "飞泰期货 TEST · 只读"
            page.locator("#isolatedFuturesLink").click()
            page.wait_for_url(base + "/futures-test/")
            page.locator("#futuresAccountEntry").wait_for(state="visible")
            assert page.locator("#environmentBadge").get_attribute("data-environment") == "test"
            assert "只读" in page.locator("#environmentBadge").inner_text()
            assert page.locator("#accountTabs").is_hidden()
            assert page.locator("#redisStatus").is_hidden()
            assert page.locator("#dbStatus").is_hidden()
            assert page.locator("#submitOrderButton").is_disabled()
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 2")
            page.screenshot(path=str(out / f"test-{width}.png"))
            page.locator("#securitiesReturnLink").click()
            page.wait_for_url(base + "/trade")
            page.wait_for_function("document.querySelector('#environmentBadge').dataset.environment === 'production'")
            checks.append({"viewport": [width, height], "roundtrip": True})
            page.close()
        browser.close()
    assert not writes and not crossed and not errors, (writes, crossed, errors)
    report = {"checks": checks, "production_accounts": production["accounts"],
              "test_account": args.account, "write_requests": writes, "crossed_api_paths": crossed, "errors": errors}
    (out / "result.json").write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps(report))


if __name__ == "__main__":
    main()
