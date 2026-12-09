#!/usr/bin/env python3
"""Read-only runtime log page: synthetic API evidence, no broker calls."""
import argparse
from datetime import datetime, timezone, timedelta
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
    scope = dict(env="test", broker_id="ctp_fixture", gateway_id="runtime-fixture", account_id="990000000001")
    writes, errors, results = [], [], []
    now = datetime.now(timezone.utc)
    def row(category, action, payload, **extra):
        body = json.dumps(dict(message_id="synthetic-only", payload=payload), ensure_ascii=False, separators=(",", ":"))
        return dict(id=category+"-fixture", category=category, action=action, at=now.isoformat(), state="observed",
                    body=body, body_sha256=hashlib.sha256(body.encode()).hexdigest(), body_bytes=len(body.encode()),
                    stream="relay:test:v1:ctp_fixture:runtime-fixture:hb", entry_id="100-0", **extra)
    disconnect = dict(observed_at=(now-timedelta(seconds=5)).isoformat(), reason_code=4097, connection_generation=1)
    login = dict(observed_at=now.isoformat(), connection_generation=2, sdk_request_id=2, trade_date="20261209")
    connection = row("connection", "login_success", {}, connection=dict(last_front_disconnected=disconnect, last_login_success=login), session="synthetic-session", generation=2)
    connected = row("connection", "login_success", {}, connection=dict(last_front_disconnected=None, last_login_success={**login,"connection_generation":1}), session="synthetic-session", generation=1)
    connected.update(id="connected-fixture",at=(now-timedelta(seconds=10)).isoformat())
    disconnected = row("connection", "front_disconnected", {}, connection=dict(last_front_disconnected=disconnect,last_login_success=None), session="synthetic-session",generation=1,reason="4097")
    disconnected.update(id="disconnected-fixture",at=disconnect["observed_at"])
    connection["action"]="reconnect_success"
    order = row("order", "order.event", dict(symbol="a2701", exchange="DCE", trade_side="B", offset_type="C", order_qty=4, limit_price="5199", gateway_status="rejected", reject_code="30", reject_message="CTP:平仓量超过持仓量 <img src=x onerror=alert(1)>"))
    monitor = row("monitor", "order.submit", dict(symbol="a2701",exchange="DCE",trade_side="B",offset_type="O",order_qty=1,limit_price="5199"), monitoring=dict(scope="relay_published_commands",trade_date="20261209",submit_count=2,cancel_count=1))
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        for width, height in [(1920,1080),(1440,900),(1024,768),(390,844),(320,740)]:
            page = browser.new_page(viewport=dict(width=width,height=height), accept_downloads=True)
            page.on("pageerror", lambda e: errors.append(str(e)))
            page.on("dialog", lambda d: (errors.append("unexpected dialog"), d.dismiss()))
            key="relay.futures.monitor.thresholds.v1:"+json.dumps([scope["env"],scope["broker_id"],scope["gateway_id"],scope["account_id"]],separators=(",",":"))
            page.add_init_script(f"localStorage.setItem({json.dumps(key)},JSON.stringify({{submit:2,cancel:1}}))")
            reads, log_reads = [], []
            state = dict(blocked=False, failure=False, wrong_scope=False)
            def intercept(route):
                req, url = route.request, urlparse(route.request.url)
                if req.method not in ("GET", "HEAD"):
                    writes.append(req.method+" "+url.path); route.abort(); return
                if url.netloc != origin: route.abort(); return
                if "/v1/" not in url.path: route.continue_(); return
                assert url.path.startswith("/futures-test/v1/"), url.path
                reads.append(url.path)
                if url.path.endswith("/terminal"):
                    if state["failure"]: route.fulfill(status=503, json=dict(ok=False)); return
                    identity = {**scope, "env":"production"} if state["wrong_scope"] else scope
                    account = dict(account_id=scope["account_id"],route=identity,alias="合成 TEST", queries=[dict(action="account.positions.query",code="QUERY_FAILED",state="response_ready",message="synthetic-query-error",row_count=None,message_id="query-only-evidence",counter_session_id="synthetic-session")],
                        heartbeat=dict(age_ms=1000,produced_at=now.isoformat(),broker_ready=True,transport_recovery_clear=not state["blocked"],runtime_blocked_reason="journal_write_failed" if state["blocked"] else None,connection_generation=2,trade_date="20261209",counter_session_id="synthetic-session",state_text="running",operations=dict(accepting_query_commands=True)),
                        capture=dict(ready=True,state="running",valid_until=(now+timedelta(hours=1)).isoformat()))
                    data = dict(accounts=[account])
                elif url.path.endswith("/logs"):
                    q=parse_qs(url.query); log_reads.append(q)
                    if q.get("search")==["failure"]: route.fulfill(status=503,json=dict(ok=False)); return
                    data=dict(route=scope,items=[connection,disconnected,connected] if q.get("kind")==["connection"] else [order],read_at=now.isoformat(),coverage="persisted_connection_observations_not_full_spi_history" if q.get("kind")==["connection"] else "persisted_route_trade_records_page",connection_capture=dict(state="sampled",last_sample_at=now.isoformat()))
                    if q.get("kind")==["monitor"]: data.update(items=[monitor],coverage="durable_publication_running_totals_not_sdk_calls")
                    if q.get("search")==["none"]: data["items"]=[]
                else: raise AssertionError("unexpected API "+url.path)
                route.fulfill(json=dict(ok=True,data=data,time=now.isoformat()))
            page.route("**/*",intercept)
            page.goto(args.base_url.rstrip("/")+"/futures-test/logs",wait_until="domcontentloaded")
            page.wait_for_function("()=>document.getElementById('futuresLogRows').textContent.includes('累计报单 2 笔 / 撤单 1 笔')")
            assert "报单笔数 2 已达到当前阈值 2" in page.locator("#futuresLogRows").inner_text()
            assert "撤单笔数 1 已达到当前阈值 1" in page.locator("#futuresLogRows").inner_text()
            assert page.locator('[data-threshold-reached="true"]').count()==1
            assert "柜台登录" in page.locator("#runtimeSummary").inner_text()
            assert "查询失败" in page.locator("#runtimeQueryRows").inner_text()
            assert "未知" in page.locator("#runtimeQueryRows").inner_text()
            page.wait_for_timeout(5500)
            assert len(reads)==2 and len(log_reads)==1, reads
            assert page.locator("#orderForm").count()==0
            assert page.evaluate("document.documentElement.scrollWidth<=innerWidth+2")
            page.screenshot(path=str(out/f"runtime-{width}.png"),full_page=True)
            with page.expect_download() as download: page.locator("#futuresLogExport").click()
            download.value.save_as(str(out/f"monitor-{width}.json"))
            exported=json.loads((out/f"monitor-{width}.json").read_text())
            assert exported["page"]["items"][0]["monitoring"]["submit_count"]==2
            assert exported["threshold_comparison"]["limits"]==dict(submit=2,cancel=1)
            page.evaluate("key=>{localStorage.setItem(key,JSON.stringify({submit:3,cancel:2}));window.dispatchEvent(new Event('relay-futures-thresholds-changed'))}",key)
            assert "未达当前阈值" in page.locator("#futuresLogRows").inner_text()
            assert len(reads)==2,"threshold edits must not refetch or send commands"
            page.locator("#futuresLogKind").select_option("connection")
            page.wait_for_function("()=>document.getElementById('futuresLogRows').textContent.includes('重连成功')")
            for label in ["连接成功","断开连接","原因码 4097","重连成功"]:assert label in page.locator("#futuresLogRows").inner_text()
            assert "已留存连接事件" in page.locator("#futuresLogCoverage").inner_text()
            page.screenshot(path=str(out/f"connection-{width}.png"),full_page=True)
            with page.expect_download() as download:page.locator("#futuresLogExport").click()
            download.value.save_as(str(out/f"connection-{width}.json"))
            assert len(json.loads((out/f"connection-{width}.json").read_text())["page"]["items"])==3
            page.locator("#futuresLogKind").select_option("trade")
            page.wait_for_function("()=>document.getElementById('futuresLogRows').textContent.includes('平仓量超过持仓量')")
            assert page.locator("#futuresLogRows img").count()==0
            page.locator("#futuresLogRows summary").click()
            with page.expect_download() as download: page.locator("#futuresLogExport").click()
            download.value.save_as(str(out/f"export-{width}.json"))
            exported=json.loads((out/f"export-{width}.json").read_text())
            for record in exported["page"]["items"]:
                assert hashlib.sha256(record["body"].encode()).hexdigest()==record["body_sha256"]
            page.locator("#futuresLogSearch").fill("a2701");page.locator("#futuresLogDate").fill("2026-12-09");page.locator("#futuresLogRead").click()
            page.wait_for_function("()=>!document.getElementById('futuresLogExport').disabled")
            assert log_reads[-1]["search"]==["a2701"] and log_reads[-1]["date"]==["2026-12-09"]
            state["blocked"]=True;page.locator("#runtimeRefresh").click()
            page.wait_for_function("()=>document.getElementById('runtimeReason').textContent.includes('journal_write_failed')")
            assert "运行阻断" in page.locator("#runtimeSummary").inner_text()
            assert page.locator("#futuresLogSearch").input_value()=="a2701"
            page.screenshot(path=str(out/f"blocked-{width}.png"),full_page=True)
            state["failure"]=True;page.locator("#runtimeRefresh").click()
            page.wait_for_function("()=>document.getElementById('runtimeError').textContent.includes('HTTP 503')")
            assert page.locator("#futuresLogView").is_hidden()
            assert "已就绪" not in page.locator("#runtimeSummary").inner_text()
            state.update(failure=False,wrong_scope=True);page.locator("#runtimeRefresh").click()
            page.wait_for_function("()=>document.getElementById('runtimeError').textContent.includes('路由不匹配')")
            state.update(wrong_scope=False,blocked=False);page.locator("#runtimeRefresh").click()
            page.wait_for_function("()=>!document.getElementById('futuresLogExport').disabled")
            page.locator("#futuresLogSearch").fill("failure");page.locator("#futuresLogRead").click()
            page.wait_for_function("()=>document.getElementById('futuresLogStatus').textContent.includes('HTTP 503')")
            assert page.locator("#futuresLogExport").is_disabled()
            page.locator("#futuresLogSearch").fill("none");page.locator("#futuresLogRead").click()
            page.wait_for_function("()=>document.getElementById('futuresLogRows').textContent.includes('当前检索范围内无记录')")
            page.reload(wait_until="domcontentloaded")
            page.wait_for_function("()=>document.getElementById('futuresLogRows').textContent.includes('累计报单 2 笔 / 撤单 1 笔')")
            results.append(dict(viewport=[width,height],read_only=True,no_poll=True,raw_export_verified=True))
            page.close()
        browser.close()
    assert not errors and not writes,(errors,writes)
    (out/"result.json").write_text(json.dumps(dict(synthetic_only=True,results=results,errors=errors,writes=writes),ensure_ascii=False,indent=2))
    print(json.dumps(results))

if __name__=="__main__": main()
