#!/usr/bin/env python3
"""Browser-only synthetic history: no broker, DB or production writes."""

import argparse
import json
from pathlib import Path
from playwright.sync_api import sync_playwright


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base-url", default="http://127.0.0.1:19098")
    parser.add_argument("--output-dir", default="outputs/recovery/performance_lifecycle_20261211")
    args = parser.parse_args()
    output = Path(args.output_dir)
    output.mkdir(parents=True, exist_ok=True)
    with sync_playwright() as p:
        browser = p.chromium.launch()
        for width in (1440, 390):
            page = browser.new_page(viewport={"width": width, "height": 1100})
            errors, writes = [], []
            page.on("pageerror", lambda e: errors.append(str(e)))

            def mock(route):
                req = route.request
                if req.method != "GET":
                    writes.append(req.method + " " + req.url)
                    route.abort()
                    return
                if req.url.split("?")[0].endswith("/accounts"):
                    data = {"accounts": [{"account_id": "lifecycle-fixture", "alias": "Lifecycle Fixture", "enabled": True, "trading_enabled": False}]}
                elif "/performance/lifecycle" in req.url:
                    data = {"events": [
                        {"effective_date": "2026-11-18", "effective_time": "15:11", "action": "account_disabled", "reason": "Synthetic pause", "evidence_ref": "fixture/source"},
                        {"effective_date": "2026-11-24", "effective_time": None, "action": "account_enabled", "reason": "Synthetic resume", "evidence_ref": "fixture/source"},
                        {"effective_date": "2026-12-08", "effective_time": None, "action": "trading_paused", "reason": "Synthetic read-only", "evidence_ref": "fixture/source"},
                    ]}
                elif "/performance/default-range" in req.url:
                    data = {"default_range": {"available": False}}
                elif "/events/stream" in req.url:
                    route.abort()
                    return
                else:
                    data = {"accounts": [], "positions": [], "orders": [], "fills": [], "series": [], "rules": [], "entries": [], "baselines": []}
                route.fulfill(status=200, content_type="application/json", body=json.dumps({"ok": True, "data": data}))

            page.route("**/v1/**", mock)
            page.goto(args.base_url + "/trade#performance", wait_until="domcontentloaded")
            page.locator("#performanceLifecycleBody tr").first.wait_for(timeout=20000)
            assert page.locator("#performanceLifecycleBody tr").count() == 3
            text = page.locator("#performanceLifecycleBody").inner_text()
            assert "15:11" in text and "15:11:00" not in text and "00:00" not in text
            assert "具体时刻未留存" in text and "暂停交易" in text
            panel = page.locator("details.performance-lifecycle")
            panel.scroll_into_view_if_needed()
            assert page.evaluate("""() => {
                const panel = document.querySelector('details.performance-lifecycle').getBoundingClientRect();
                const last = document.querySelector('#performanceLifecycleBody tr:last-child').getBoundingClientRect();
                return last.bottom <= panel.bottom && last.right <= panel.right;
            }"""), "history rows clipped by the chart layout"
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 1")
            panel.screenshot(path=str(output / f"history-{width}.png"))
            panel.locator("summary").click()
            assert not page.locator("#performanceLifecycleBody").is_visible()
            panel.locator("summary").click()
            assert page.locator("#performanceLifecycleBody").is_visible()
            assert not writes and not errors, (writes, errors)
            page.close()
        browser.close()
    print(json.dumps({"synthetic_only": True, "broker_calls": 0, "viewports": [1440, 390], "passed": True}))


if __name__ == "__main__":
    main()
