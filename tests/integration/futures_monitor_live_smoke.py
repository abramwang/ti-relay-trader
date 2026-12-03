#!/usr/bin/env python3
"""Opt-in TEST monitor check using real GETs only; never submit broker commands."""
import argparse
import json
from pathlib import Path
from urllib.parse import urlparse

from playwright.sync_api import sync_playwright


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--session", required=True)
    parser.add_argument("--trade-date", required=True)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    base = args.base_url.rstrip("/")
    origin = urlparse(base)
    assert origin.scheme == "http" and origin.hostname in ("127.0.0.1", "localhost")
    assert not origin.username and not origin.password and origin.path in ("", "/")
    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=False)
    errors, writes, crossed, results = [], [], [], []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1440, 1000), (390, 844)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            page.on("pageerror", lambda e: errors.append(str(e)))

            def protect(route):
                request = route.request
                url = urlparse(request.url)
                if request.method not in ("GET", "HEAD"):
                    writes.append({"method": request.method, "path": url.path})
                    route.abort()
                elif url.netloc != origin.netloc:
                    route.abort()
                elif url.path.startswith("/v1/"):
                    crossed.append(url.path)
                    route.abort()
                else:
                    route.continue_()

            page.route("**/*", protect)
            page.goto(base + "/futures-test/", wait_until="domcontentloaded")
            page.wait_for_function(
                "session => document.querySelector('#futuresMonitorSession')?.textContent.includes(session)",
                arg=args.session, timeout=30000,
            )
            assert page.locator("#environmentBadge").get_attribute("data-environment") == "test"
            assert args.trade_date in page.locator("#futuresActivityDay").inner_text()
            assert "连接成功" in page.locator("#futuresMonitorConnection").inner_text()
            assert "登录回调确认" in page.locator("#futuresMonitorConnection").inner_text()
            assert page.locator("#futuresCaptureStatus").inner_text() == "回报收件正常"
            assert page.locator("#futuresCaptureStatus").get_attribute("data-level") == "ok"
            counts = page.locator("#futuresSDKCounts").inner_text()
            assert "OC尚未提供" not in counts and "--" not in counts
            assert "非当日汇总" in counts
            page.locator(".futures-monitor-history > summary").click()
            assert "SDK回调" in page.locator("#futuresConnectionHistory").inner_text()
            assert page.locator("#futuresSubmitCount").inner_text().isdigit()
            assert page.locator("#futuresCancelCount").inner_text().isdigit()
            page.locator("#futuresMonitor").scroll_into_view_if_needed()
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 2")
            page.screenshot(path=str(out / f"{width}.png"), full_page=True)
            results.append({"width": width, "monitor": page.locator("#futuresMonitor").inner_text()})
            page.close()
        browser.close()
    assert not errors and not writes and not crossed, (errors, writes, crossed)
    report = {"real_get_responses": True, "session": args.session, "results": results,
              "errors": errors, "write_requests": writes, "production_api_requests": crossed}
    (out / "summary.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps({"viewports": len(results), "errors": errors, "write_requests": writes}))


if __name__ == "__main__":
    main()
