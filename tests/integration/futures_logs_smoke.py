#!/usr/bin/env python3
"""Read-only synthetic log UI test: every API is intercepted, no broker calls."""
import argparse
from datetime import datetime, timezone
import hashlib
import json
from pathlib import Path
from urllib.parse import urlparse, parse_qs
from playwright.sync_api import sync_playwright


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=False)
    origin = urlparse(args.base_url).netloc
    route_id = dict(env="test", broker_id="ctp_fixture", gateway_id="log-fixture", account_id="990000000001")
    errors, writes, results = [], [], []
    def row(category, action, payload, **extra):
        body = json.dumps(dict(protocol="relay.stream.v1", message_type="event", message_id="synthetic-only",
            origin_message_id="synthetic-command", payload=payload), ensure_ascii=False, separators=(",", ":"))
        return dict(id=category+"-fixture", category=category, action=action, at="2026-12-08T06:45:59Z", state="delivered",
            body=body, body_sha256=hashlib.sha256(body.encode()).hexdigest(), body_bytes=len(body.encode()),
            stream="relay:test:v1:ctp_fixture:log-fixture:event", entry_id="100-0", **extra)
    order = row("order", "order.event", dict(symbol="m2701", exchange="DCE", trade_side="S", offset_type="C", order_qty=4,
        limit_price="3158.00", gateway_status="rejected", reject_code="30", reject_message='CTP:平仓量超过持仓量 <img src=x onerror=alert(1)>',
        native_ids=dict(order_ref="000000010052")))
    fill = row("fill", "fill.event", dict(symbol="m2701", exchange="DCE", trade_side="B", offset_type="O", qty=1, price="3161.00"))
    disconnect = dict(observed_at="2026-12-08T06:00:00Z", reason_code=4097, connection_generation=1)
    login = dict(observed_at="2026-12-08T06:00:01Z", connection_generation=2, sdk_request_id=2, trade_date="20261208")
    connection = row("connection", "login_success", {}, connection=dict(last_front_disconnected=disconnect,last_login_success=login), session="synthetic-only",generation=2)
    connection["at"]=login["observed_at"]
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width,height in [(1920,1200),(1440,900),(1024,768),(390,844),(360,740)]:
            page = browser.new_page(viewport=dict(width=width,height=height), accept_downloads=True)
            page.on("pageerror",lambda e:errors.append(str(e)))
            page.on("dialog",lambda d:(errors.append("unexpected dialog"),d.dismiss()))
            page.add_init_script("window.EventSource=class extends EventTarget {close(){}}")
            reads=[]
            def intercept(route):
                req,url=route.request,urlparse(route.request.url)
                if req.method not in ("GET","HEAD"):
                    writes.append(req.method+" "+url.path);route.abort();return
                if url.netloc!=origin:route.abort();return
                if not url.path.startswith("/v1/"):route.continue_();return
                q=parse_qs(url.query)
                if url.path=="/v1/futures/terminal":
                    data=dict(accounts=[dict(account_id=route_id["account_id"],route=route_id,alias="合成测试 · 非柜台证据",connection_state="stale",queries=[],local_orders=[],local_fills=[])])
                elif url.path=="/v1/futures/logs":
                    reads.append(q)
                    if q.get("search")==["failure"]:route.fulfill(status=503,json=dict(ok=False));return
                    items=[order,fill] if "cursor" not in q else [fill]
                    if q.get("search")==["none"]:items=[]
                    data=dict(route=route_id,items=items,read_at=datetime.now(timezone.utc).isoformat(),coverage="persisted_route_trade_records_page")
                    if "cursor" not in q and items:data["next_cursor"]="second-page"
                    if q.get("kind")==["connection"]:
                        data.update(items=[connection],coverage="latest_256_retained_heartbeats_not_full_connection_history",heartbeat_samples=256,window_first="1-0",window_last="256-0")
                        data.pop("next_cursor",None)
                elif url.path=="/v1/status":data=dict(environment="test",status="ok")
                else:data=dict(data=[],accounts=[],positions=[],orders=[],fills=[],meta={})
                route.fulfill(json=dict(ok=True,data=data))
            page.route("**/*",intercept)
            page.goto(args.base_url.rstrip("/")+"/trade",wait_until="domcontentloaded")
            page.locator("#marketSelector").select_option("DCE")
            page.locator('[data-futures-query="logs"]').click()
            page.wait_for_function("()=>document.getElementById('futuresLogRows').textContent.includes('平仓量超过持仓量')")
            assert page.locator("#futuresLogRows img").count()==0
            page.wait_for_timeout(5000);assert len(reads)==1,reads
            with page.expect_download() as dl:page.locator("#futuresLogExport").click()
            dl.value.save_as(str(out/f"page-{width}.json"))
            exported=json.loads((out/f"page-{width}.json").read_text())
            for record in exported["page"]["items"]:
                assert hashlib.sha256(record["body"].encode()).hexdigest()==record["body_sha256"]
            page.locator("#futuresLogFormat").select_option("csv")
            with page.expect_download() as dl:page.locator("#futuresLogExport").click()
            dl.value.save_as(str(out/f"page-{width}.csv"))
            page.locator("#futuresLogNext").click()
            page.wait_for_function("()=>document.getElementById('futuresLogCount').textContent.includes('第 2 页')")
            assert reads[-1]["cursor"]==["second-page"]
            page.locator("#futuresLogPrev").click()
            page.wait_for_function("()=>document.getElementById('futuresLogCount').textContent.includes('第 1 页')")
            page.locator("#futuresLogSearch").fill("m2701");page.locator("#futuresLogDate").fill("2026-12-08");page.locator("#futuresLogRead").click()
            page.wait_for_function("()=>!document.getElementById('futuresLogExport').disabled")
            assert reads[-1]["search"]==["m2701"] and reads[-1]["date"]==["2026-12-08"]
            page.locator("#futuresLogView").scroll_into_view_if_needed()
            assert page.evaluate("document.documentElement.scrollWidth<=innerWidth+2")
            page.locator("#futuresLogView").screenshot(path=str(out/f"trade-{width}.png"))
            page.locator("#futuresLogKind").select_option("connection")
            page.wait_for_function("()=>document.getElementById('futuresLogRows').textContent.includes('重连成功')")
            assert "非完整连接历史" in page.locator("#futuresLogCoverage").inner_text()
            page.locator("#futuresLogView").screenshot(path=str(out/f"connection-{width}.png"))
            page.locator("#futuresLogSearch").fill("failure");page.locator("#futuresLogRead").click()
            page.wait_for_function("()=>document.getElementById('futuresLogStatus').textContent.includes('HTTP 503')")
            assert page.locator("#futuresLogExport").is_disabled()
            page.locator("#futuresLogSearch").fill("none");page.locator("#futuresLogKind").select_option("trade")
            page.wait_for_function("()=>document.getElementById('futuresLogRows').textContent.includes('当前检索范围内无记录')")
            results.append(dict(viewport=[width,height],raw_export_verified=True,no_automatic_poll=True))
            page.close()
        browser.close()
    assert not errors and not writes,(errors,writes)
    (out/"result.json").write_text(json.dumps(dict(synthetic_only=True,results=results,errors=errors,writes=writes),ensure_ascii=False,indent=2))
    print(json.dumps(results))

if __name__=="__main__":main()
