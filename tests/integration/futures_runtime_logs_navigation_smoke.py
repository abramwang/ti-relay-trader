#!/usr/bin/env python3
"""Verify the published TEST terminal navigation without submitting any commands."""
import argparse
import json
from pathlib import Path
from urllib.parse import urlparse

from playwright.sync_api import sync_playwright


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    base = args.base_url.rstrip("/")
    origin = urlparse(base).netloc
    output = Path(args.output)
    output.mkdir(parents=True, exist_ok=False)
    errors, writes, results = [], [], []
    def palette(page):
        return page.evaluate("""() => Object.fromEntries([
          ['body','body',['backgroundColor','color','fontFamily']],
          ['header','.terminal-topbar',['backgroundColor','borderBottomColor']],
          ['sidebar','.terminal-sidebar',['backgroundColor','borderRightColor']],
          ['active','.terminal-nav a.active',['backgroundColor','color','borderLeftColor']],
          ['brand','.brand-mark',['backgroundColor','color','borderTopColor']],
          ['control','#futuresLogKind',['backgroundColor','color','borderTopColor']]
        ].map(([key,selector,properties])=>[key,Object.fromEntries(properties.map(p=>[p,getComputedStyle(document.querySelector(selector))[p]]))]))""")
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1920, 1080), (1440, 900), (1024, 768), (390, 844), (320, 740)]:
            page = browser.new_page(viewport=dict(width=width, height=height))
            page.on("pageerror", lambda error: errors.append(str(error)))

            def guard(route):
                request = route.request
                if request.method not in ("GET", "HEAD"):
                    writes.append(request.method + " " + urlparse(request.url).path)
                    route.abort()
                elif urlparse(request.url).netloc != origin:
                    route.abort()
                else:
                    route.continue_()

            page.route("**/*", guard)
            page.goto(base + "/futures-test/", wait_until="domcontentloaded")
            page.locator("#terminalShell.market-futures").wait_for()
            link = page.locator(".terminal-sidebar #futuresRuntimeLogsLink")
            assert link.count() == 1 and link.is_visible()
            assert link.inner_text().endswith("系统运行日志")
            assert link.get_attribute("href") == "/futures-test/logs"
            bounds = link.bounding_box()
            assert bounds and bounds["x"] >= 0 and bounds["y"] >= 0
            assert bounds["x"] + bounds["width"] <= width + 1
            assert bounds["y"] + bounds["height"] <= height
            link.click(trial=True)
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 2")
            page.screenshot(path=str(output / f"terminal-nav-{width}.png"))
            terminal_palette = palette(page)
            link.click()
            page.wait_for_url(base + "/futures-test/logs")
            assert page.locator("h1").inner_text() == "系统运行日志"
            assert page.locator("#futuresLogKind").input_value() == "monitor"
            log_palette = palette(page)
            # Mobile navigation has no right border, so only compare its background.
            if width <= 700:
                terminal_palette["sidebar"].pop("borderRightColor")
                log_palette["sidebar"].pop("borderRightColor")
            assert log_palette == terminal_palette, (width, terminal_palette, log_palette)
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 2")
            page.screenshot(path=str(output / f"log-theme-{width}.png"), full_page=True)
            page.locator('.runtime-sidebar a[href="/futures-test/"]').click()
            page.wait_for_url(base + "/futures-test/")
            assert page.locator("#futuresRuntimeLogsLink").is_visible()
            results.append(dict(viewport=[width, height],bounds=bounds,
                                terminal_entry_visible=True,roundtrip=True,theme_matches=True))
            page.close()
        browser.close()
    assert not writes and not errors, (writes, errors)
    result = dict(results=results, writes=writes, errors=errors)
    (output / "result.json").write_text(json.dumps(result, ensure_ascii=False, indent=2))
    print(json.dumps(result, ensure_ascii=False))


if __name__ == "__main__":
    main()
