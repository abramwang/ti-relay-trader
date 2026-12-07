#!/usr/bin/env python3
"""Opt-in TEST portal preview. All broker-changing browser requests are blocked."""
import argparse
import json
from pathlib import Path
from urllib.parse import urlparse

from playwright.sync_api import sync_playwright


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--account", required=True)
    parser.add_argument("--security", required=True)
    parser.add_argument("--price", required=True)
    parser.add_argument("--qty", type=int, default=2)
    parser.add_argument("--output", required=True)
    parser.add_argument("--assets-root", help="Override only the two local JS assets for pre-deployment checks")
    parser.add_argument("--expect-empty-quotes", action="store_true", help="Verify explicit empty-quote status without a fabricated price")
    args = parser.parse_args()
    base = args.base_url.rstrip("/")
    origin = urlparse(base)
    assert origin.scheme in ("http", "https") and origin.hostname
    assert not origin.username and not origin.password and not origin.query and origin.path in ("", "/")
    symbol, exchange = args.security.split(".")
    assert args.account.isdigit() and args.qty > 0
    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=False)
    errors, blocked, previews, checks = [], [], [], []
    assets = {}
    if args.assets_root:
        for name in ("trade-terminal.js", "futures-execution.js"):
            assets[name] = (Path(args.assets_root) / name).read_bytes()
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1440, 1000), (390, 844)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            page.on("pageerror", lambda error: errors.append(str(error)))

            def guard(route):
                request = route.request
                url = urlparse(request.url)
                preview = request.method == "POST" and url.path == "/futures-test/v1/futures/orders/preview" and not url.query
                if url.netloc != origin.netloc or url.path.startswith("/v1/") or request.method not in ("GET", "HEAD") and not preview:
                    blocked.append(request.method + " " + url.path)
                    route.abort()
                    return
                if request.method == "GET" and url.path.startswith("/futures-test/assets/") and Path(url.path).name in assets:
                    route.fulfill(content_type="application/javascript", body=assets[Path(url.path).name])
                    return
                if preview:
                    intention = request.post_data_json
                    assert intention["account_id"] == args.account
                    assert intention["security_id"] == args.security
                    assert intention["price"] == args.price and intention["qty"] == args.qty
                    previews.append(intention)
                route.continue_()

            page.route("**/*", guard)
            page.goto(base + "/futures-test/", wait_until="domcontentloaded")
            assert page.locator("body").get_attribute("data-futures-test-trading") == "true"
            page.locator(f"#futuresAccount option[value='{args.account}']").wait_for(state="attached")
            page.locator("#marketSelector").select_option(exchange)
            page.locator("#symbolInput").fill(args.security if width > 600 else symbol)
            # Input before the 320ms quote debounce, then refresh the same
            # contract. Neither an empty reply nor refresh may erase it.
            page.locator("#priceInput").fill(args.price)
            page.locator("#qtyInput").fill(str(args.qty))
            page.wait_for_timeout(1800)
            assert page.locator("#priceInput").input_value() == args.price
            with page.expect_response(lambda response: "/v1/meridian/futures/snapshots?" in response.url, timeout=15000):
                page.locator("#refreshFuturesMarketButton").click()
            page.wait_for_timeout(300)
            assert page.locator("#priceInput").input_value() == args.price
            if args.expect_empty_quotes:
                assert "未提供" in page.locator("#depthBook").inner_text()
                assert "人工限价" in page.locator("#depthBook").inner_text()
                assert page.locator("#quoteLast").inner_text() == "--"
                page.locator("#priceInput").fill("")
                page.wait_for_function("document.getElementById('submitOrderButton').textContent==='请填写价格'")
                assert page.locator("#submitOrderButton").is_disabled()
                page.locator("#priceInput").fill(args.price)
            page.wait_for_function("!document.getElementById('futuresOrderPreviewButton').disabled")
            page.locator("#futuresOrderPreviewButton").click()
            page.wait_for_function("document.getElementById('futuresOrderPreviewResult').textContent.includes('\u4eba\u5de5\u9650\u4ef7')")
            # Observe eligibility, never click the submit or cancel control.
            page.wait_for_function("!document.getElementById('submitOrderButton').disabled")
            submit = page.locator("#submitOrderButton")
            submit.scroll_into_view_if_needed()
            assert submit.is_visible() and submit.is_enabled()
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 2")
            checks.append({"viewport": [width, height], "preview": page.locator("#futuresOrderPreviewResult").inner_text(), "permission": page.locator("#futuresExecutionPermission").inner_text(), "submit_text": submit.inner_text(), "submit_enabled": submit.is_enabled(), "manual_price_preserved": page.locator("#priceInput").input_value() == args.price, "depth": page.locator("#depthBook").inner_text()})
            page.screenshot(path=str(out / f"test-{width}.png"), full_page=True)
            page.close()
        browser.close()
    assert not blocked and not errors and len(previews) == 2, (blocked, errors, previews)
    report = {"checks": checks, "preview_requests": previews, "blocked_requests": blocked, "errors": errors, "broker_commands_sent": 0}
    (out / "result.json").write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps(report))


if __name__ == "__main__":
    main()
