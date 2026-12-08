#!/usr/bin/env python3
"""Read-only TEST log export and screenshot acceptance; never issues broker commands."""
import argparse
import hashlib
import json
from pathlib import Path
from urllib.parse import urlencode
from urllib.request import build_opener, ProxyHandler
from playwright.sync_api import sync_playwright


def main():
    parser=argparse.ArgumentParser()
    parser.add_argument("--base-url",required=True)
    parser.add_argument("--output",required=True)
    parser.add_argument("--account",required=True)
    parser.add_argument("--date",required=True)
    parser.add_argument("--symbol",required=True)
    args=parser.parse_args()
    base=args.base_url.rstrip("/")
    out=Path(args.output);out.mkdir(parents=True,exist_ok=False)
    opener=build_opener(ProxyHandler({}))
    def get(path,params=None):
        with opener.open(base+path+("?"+urlencode(params) if params else ""),timeout=15) as response:
            body=json.load(response)
        assert body["ok"] is True
        return body["data"]
    def save(name,obj):(out/name).write_text(json.dumps(obj,ensure_ascii=False,indent=2)+"\n")
    def verify(page):
        assert page["route"]["env"]=="test" and page["route"]["account_id"]==args.account
        for row in page["items"]:
            original=row["body"].encode()
            assert len(original)==row["body_bytes"] and hashlib.sha256(original).hexdigest()==row["body_sha256"]
    terminal=get("/v1/futures/terminal");save("terminal-before.json",terminal)
    pages=[];cursor="";seen=set()
    for _ in range(50):
        params=dict(account_id=args.account,kind="trade",date=args.date,limit=100)
        if cursor:params["cursor"]=cursor
        page=get("/v1/futures/logs",params);verify(page)
        for row in page["items"]:
            assert row["id"] not in seen;seen.add(row["id"])
        pages.append(page);cursor=page.get("next_cursor","")
        if not cursor:break
    assert not cursor,"export exceeds explicit page budget"
    save("trade-pages.json",pages)
    connection=get("/v1/futures/logs",dict(account_id=args.account,kind="connection",date=args.date));verify(connection);save("connection.json",connection)
    cancels=[json.loads(row["body"])["payload"] for page in pages for row in page["items"] if row["category"]=="command" and row["action"]=="order.cancel"]
    assert cancels,"no retained single-cancel command for this date"
    target=cancels[0]["gateway_order_id"]
    errors,writes,reads,views=[],[],[],[]
    with sync_playwright() as p:
        browser=p.chromium.launch(headless=True)
        page=browser.new_page(viewport=dict(width=1920,height=1400),accept_downloads=True)
        page.on("pageerror",lambda e:errors.append(str(e)))
        page.on("dialog",lambda d:(errors.append("unexpected dialog"),d.dismiss()))
        def intercept(route):
            if route.request.method not in ("GET","HEAD"):
                writes.append(route.request.method+" "+route.request.url);route.abort()
            else:route.continue_()
        page.route("**/*",intercept)
        page.on("request",lambda r:reads.append(r.url) if "/v1/futures/logs?" in r.url else None)
        page.goto(base+"/",wait_until="domcontentloaded")
        page.locator('[data-futures-query="logs"]').click()
        page.wait_for_function("()=>!document.getElementById('futuresLogExport').disabled")
        page.locator("#futuresLogDate").fill(args.date)
        def ready():page.wait_for_function("()=>!document.getElementById('futuresLogExport').disabled")
        def shot(name):
            page.locator("#futuresLogView").scroll_into_view_if_needed()
            page.locator("#futuresLogView").screenshot(path=str(out/name))
        page.locator("#futuresLogKind").select_option("connection");ready()
        assert "断开连接" in page.locator("#futuresLogRows").inner_text()
        assert "登录成功" in page.locator("#futuresLogRows").inner_text()
        shot("01-connectivity.png")
        page.screenshot(path=str(out/"01-connectivity-terminal.png"))
        with page.expect_download() as dl:page.locator("#futuresLogExport").click()
        dl.value.save_as(str(out/"connectivity-export.json"))
        page.locator("#futuresLogSearch").fill(args.symbol)
        page.locator("#futuresLogKind").select_option("trade");ready()
        text=page.locator("#futuresLogRows").inner_text()
        assert "命令登记" in text and "成交回报" in text and "平仓量超过持仓量" in text,text
        shot("02-basic-trading.png")
        page.screenshot(path=str(out/"02-basic-trading-terminal.png"))
        with page.expect_download() as dl:page.locator("#futuresLogExport").click()
        dl.value.save_as(str(out/"basic-trading-export.json"))
        exported=json.loads((out/"basic-trading-export.json").read_text());verify(exported["page"])
        page.locator("#futuresLogFormat").select_option("csv")
        with page.expect_download() as dl:page.locator("#futuresLogExport").click()
        dl.value.save_as(str(out/"basic-trading-export.csv"))
        page.locator("#futuresLogSearch").fill(target);page.locator("#futuresLogRead").click();ready()
        text=page.locator("#futuresLogRows").inner_text();assert "撤单" in text and "已撤单" in text,text
        shot("03-single-cancel.png")
        page.locator("#futuresLogRows details").first.locator("summary").click()
        shot("04-raw-trace.png")
        with page.expect_download() as dl:
            page.locator("#futuresLogFormat").select_option("json");page.locator("#futuresLogExport").click()
        dl.value.save_as(str(out/"single-cancel-export.json"))
        before=len(reads);page.wait_for_timeout(6500);assert len(reads)==before,"logs polled automatically"
        for width,height in [(1920,1200),(1440,900),(1024,768),(390,844),(360,740)]:
            page.set_viewport_size(dict(width=width,height=height));page.locator("#futuresLogForm").scroll_into_view_if_needed()
            assert page.evaluate("document.documentElement.scrollWidth<=innerWidth+2")
            shot(f"logs-{width}.png");views.append([width,height])
        page.reload(wait_until="domcontentloaded")
        page.locator('[data-futures-query="logs"]').click();ready()
        page.locator("#futuresLogDate").fill(args.date)
        page.locator("#futuresLogSearch").fill(args.symbol)
        page.locator("#futuresLogRead").click();ready()
        assert "平仓量超过持仓量" in page.locator("#futuresLogRows").inner_text()
        browser.close()
    assert not errors and not writes,(errors,writes)
    save("result.json",dict(read_only=True,broker_commands_sent=0,trade_log_rows=len(seen),connection_rows=len(connection["items"]),
        batch_cancel_implemented=False,viewports=views,errors=errors,writes=writes,reload_preserved=True,no_log_autopoll=True))
    print(json.dumps(dict(output=str(out),trade_log_rows=len(seen),connection_rows=len(connection["items"]),writes=writes)))

if __name__=="__main__":main()
