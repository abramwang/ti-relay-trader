#!/usr/bin/env python3
"""Opt-in TEST terminal chart check using actual GETs; every write is blocked."""
import argparse
import json
from pathlib import Path
from urllib.parse import parse_qs, urlparse

from playwright.sync_api import sync_playwright


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--security", required=True)
    parser.add_argument("--trade-date", required=True)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    base = args.base_url.rstrip("/")
    origin = urlparse(base)
    assert origin.scheme in ("http", "https") and not origin.username and not origin.password
    assert origin.path in ("", "/") and not origin.query and not origin.fragment
    assert args.security.endswith(".DCE") and len(args.trade_date) == 8 and args.trade_date.isdigit()
    output = Path(args.output)
    output.mkdir(parents=True, exist_ok=True)
    results, writes, errors = [], [], []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1600, 1000), (390, 844)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            page.on("pageerror", lambda error: errors.append(str(error)))
            bar_responses = []

            def guard(route):
                request = route.request
                if request.method not in ("GET", "HEAD", "OPTIONS"):
                    writes.append(request.url)
                    route.abort()
                elif urlparse(request.url).netloc != origin.netloc:
                    route.abort()
                else:
                    route.continue_()

            def response_seen(response):
                url = urlparse(response.url)
                query = parse_qs(url.query)
                if url.path.endswith("/futures/bars") and query.get("security_id") == [args.security] and query.get("trade_date") == [args.trade_date]:
                    bar_responses.append(response)

            page.route("**/*", guard)
            page.on("response", response_seen)
            page.goto(base + "/futures-test/", wait_until="domcontentloaded")
            page.locator("#marketSelector").select_option("DCE")
            page.locator("#symbolInput").fill(args.security.split(".")[0])
            page.locator("#symbolSuggest button").filter(has_text=args.security).first.click()
            page.locator("#priceInput").click()
            page.locator("#chartTradeDateInput").fill(args.trade_date)
            page.locator("#chartTradeDateInput").dispatch_event("change")
            page.locator("#reloadChartButton").click()
            page.wait_for_function("() => document.querySelector('#minuteChartStatus').textContent.includes(' 条')", timeout=30000)
            matching = [r for r in bar_responses if r.status == 200]
            assert matching, "no successful response for selected date and contract"
            response = matching[-1]
            payload = response.json()
            assert payload["ok"] and not payload["data"].get("error")
            data = payload["data"]
            assert parse_qs(urlparse(response.url).query)["data_scope"] == ["auto"]
            expected = data["meta"].get("total_count", len(data["data"]))
            assert expected > 0
            page.wait_for_function("n => document.querySelector('#minuteChartStatus').textContent.includes(n + ' 条')", arg=expected)
            assert page.locator("#futuresBarsScope option[value=realtime]").evaluate("e => e.disabled")
            page.locator("#tradeChartPanel").scroll_into_view_if_needed()
            chart = page.evaluate("""() => {
              const el = document.querySelector('#minuteChart');
              const chart = echarts.getInstanceByDom(el);
              const canvas = el.querySelector('canvas');
              const pixels = canvas.getContext('2d').getImageData(0, 0, canvas.width, canvas.height).data;
              let visible = 0; for (let i=3;i<pixels.length;i+=4) if(pixels[i]) visible++;
              return {rows:chart.getOption().series[0].data.length, visible};
            }""")
            assert chart["rows"] == expected and chart["visible"] > 1000, chart
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 2")
            page.screenshot(path=str(output / f"bars-{width}.png"), full_page=True)
            results.append({"viewport": [width, height], "chart": chart,
                            "status": page.locator("#minuteChartStatus").inner_text(), "read": data["meta"].get("read")})
            page.close()
        browser.close()
    assert not writes and not errors, (writes, errors)
    report = {"security": args.security, "trade_date": args.trade_date, "results": results,
              "write_requests": writes, "page_errors": errors, "synthetic": False}
    (output / "result.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps(report, ensure_ascii=False))


if __name__ == "__main__":
    main()
