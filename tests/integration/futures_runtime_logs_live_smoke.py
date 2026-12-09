#!/usr/bin/env python3
"""Read existing isolated TEST observations only; block all browser writes."""
import argparse
import hashlib
import json
from pathlib import Path
from urllib.parse import urlparse
from playwright.sync_api import sync_playwright


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--account", required=True)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=False)
    base = args.base_url.rstrip("/")
    origin = urlparse(base).netloc
    errors, writes, reads, results = [], [], [], []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        page = browser.new_page(viewport=dict(width=1440, height=1000), accept_downloads=True)
        page.on("pageerror", lambda e: errors.append(str(e)))
        def intercept(route):
            req, url = route.request, urlparse(route.request.url)
            if req.method not in ("GET", "HEAD"):
                writes.append(req.method+" "+url.path); route.abort(); return
            if url.netloc != origin: route.abort(); return
            if "/v1/" in url.path:
                assert url.path in ("/futures-test/v1/futures/terminal", "/futures-test/v1/futures/logs"), url.path
                reads.append(url.path)
            route.continue_()
        page.route("**/*", intercept)
        page.goto(base+"/futures-test/logs", wait_until="domcontentloaded")
        page.wait_for_function("()=>!document.getElementById('futuresLogExport').disabled")
        assert page.locator("#runtimeAccount").input_value()==args.account
        assert "状态采样于" in page.locator("#runtimeReadAt").inner_text()
        assert "按柜台交易日跨会话累计" in page.locator("#futuresLogCoverage").inner_text()
        assert page.locator("#runtimeQueryRows tr").count()>0
        assert page.evaluate("Array.from(document.images).every(i=>i.complete&&i.naturalWidth>0)")
        count=len(reads);page.wait_for_timeout(6500);assert len(reads)==count,"unexpected automatic network polling"
        def export(name):
            with page.expect_download() as dl: page.locator("#futuresLogExport").click()
            dl.value.save_as(str(out/name))
            exported=json.loads((out/name).read_text())["page"]
            assert exported["route"]["env"]=="test" and exported["route"]["account_id"]==args.account
            for row in exported["items"]:
                raw=row["body"].encode()
                assert len(raw)==row["body_bytes"] and hashlib.sha256(raw).hexdigest()==row["body_sha256"]
            return len(exported["items"])
        monitoring=export("monitoring.json")
        assert monitoring>0
        page.screenshot(path=str(out/"monitoring-desktop.png"),full_page=True)
        page.locator("#futuresLogKind").select_option("connection")
        page.wait_for_function("()=>!document.getElementById('futuresLogExport').disabled")
        assert "非完整连接历史" in page.locator("#futuresLogCoverage").inner_text()
        connections=export("connection.json")
        page.screenshot(path=str(out/"connection-desktop.png"),full_page=True)
        page.locator("#futuresLogKind").select_option("trade")
        page.wait_for_function("()=>!document.getElementById('futuresLogExport').disabled")
        trades=export("trade-page.json")
        assert trades>0,"no retained trade log records"
        page.locator("#futuresLogRows summary").first.click()
        assert "SHA256" in page.locator("#futuresLogRows details[open]").inner_text()
        page.screenshot(path=str(out/"trade-raw-desktop.png"),full_page=True)
        page.locator("#futuresLogRows summary").first.click()
        page.locator("#futuresLogFormat").select_option("csv")
        with page.expect_download() as dl: page.locator("#futuresLogExport").click()
        dl.value.save_as(str(out/"trade-page.csv"))
        for width,height in [(1920,1080),(1440,900),(1024,768),(390,844),(320,740)]:
            page.set_viewport_size(dict(width=width,height=height))
            page.evaluate("window.scrollTo(0,0)")
            assert page.evaluate("document.documentElement.scrollWidth<=innerWidth+2")
            page.screenshot(path=str(out/f"runtime-{width}.png"),full_page=True)
            results.append(dict(viewport=[width,height],no_page_overflow=True))
        page.locator("#runtimeRefresh").click()
        page.wait_for_function("()=>!document.getElementById('futuresLogExport').disabled")
        assert page.locator("#futuresLogKind").input_value()=="trade"
        page.reload(wait_until="domcontentloaded")
        page.wait_for_function("()=>!document.getElementById('futuresLogExport').disabled")
        assert page.locator("#runtimeAccount").input_value()==args.account
        browser.close()
    assert not writes and not errors,(writes,errors)
    result=dict(account=args.account,monitoring_records=monitoring,connection_records=connections,trade_page_records=trades,results=results,writes=writes,errors=errors,no_automatic_poll=True)
    (out/"result.json").write_text(json.dumps(result,ensure_ascii=False,indent=2))
    print(json.dumps(result))


if __name__=="__main__": main()
