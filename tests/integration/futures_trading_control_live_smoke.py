#!/usr/bin/env python3
"""Read-only by default. Explicit --exercise-controls pauses/resumes Feitai TEST, never orders."""
import argparse
import hashlib
import json
from pathlib import Path
from urllib.parse import urlparse
from playwright.sync_api import sync_playwright


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--output", required=True)
    parser.add_argument("--exercise-controls", action="store_true")
    args = parser.parse_args()
    out = Path(args.output)
    out.mkdir(parents=True, exist_ok=False)
    base = args.base_url.rstrip("/")
    origin = urlparse(base).netloc
    writes, errors, responses, sizes = [], [], [], []
    control = "/futures-test/v1/futures/trading-control"
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        page = browser.new_page(viewport=dict(width=1440, height=1000))
        page.on("pageerror", lambda error: errors.append(str(error)))
        page.on("dialog", lambda dialog: dialog.accept())

        def intercept(route):
            req, url = route.request, urlparse(route.request.url)
            if url.netloc != origin:
                route.abort()
                return
            if req.method not in ("GET", "HEAD"):
                assert args.exercise_controls and req.method == "POST" and url.path == control, "unexpected write"
                body = req.post_data_json
                assert body["account_id"] == "600102001" and len(writes) < 2
                writes.append(body)
            route.continue_()

        page.route("**/*", intercept)

        def get(path):
            response = page.request.get(base + path)
            assert response.ok, (path, response.status)
            data = response.json()
            assert data["ok"]
            return data["data"]

        def account():
            values = get("/futures-test/v1/futures/terminal")["accounts"]
            result = next(a for a in values if a["account_id"] == "600102001")
            assert result["route"] == dict(env="test", broker_id="ctp_1022", gateway_id="600102001", account_id="600102001")
            return result

        initial = get(control + "?account_id=600102001")
        before = account()
        (out / "before.json").write_text(json.dumps(dict(control=initial, execution=before["execution"]), ensure_ascii=False, indent=2))
        page.goto(base + "/futures-test/", wait_until="domcontentloaded")
        page.locator("#futuresTradingControl").wait_for(state="visible")
        page.wait_for_function("!document.getElementById('futuresTradingPause').disabled")
        if args.exercise_controls:
            assert initial["paused"] is False, "do not override an existing pause"
            page.locator("#futuresTradingControlDetails summary").click()
            page.locator("#futuresTradingOperator").fill("Relay联调操作（用户授权）")
            page.locator("#futuresTradingReason").fill("验证TEST暂停新报单及真实操作日志，不发送交易指令")
            try:
                with page.expect_response(lambda r: r.request.method == "POST" and urlparse(r.url).path == control) as pending:
                    page.locator("#futuresTradingPause").click()
                result = pending.value.json()
                responses.append(result)
                assert pending.value.ok and result["ok"] and result["data"]["state"]["paused"]
                page.wait_for_function("document.getElementById('futuresTradingPause').checked && !document.getElementById('futuresTradingPause').disabled")
                paused = account()["execution"]
                assert paused["trading_control"]["paused"] and not paused["submit_authorized"] and not paused["submit_enabled"]
                assert paused["cancel_authorized"] == before["execution"]["cancel_authorized"]
                (out / "paused.json").write_text(json.dumps(paused, ensure_ascii=False, indent=2))
                page.screenshot(path=str(out / "paused-desktop.png"), full_page=True)
                page.reload(wait_until="domcontentloaded")
                page.wait_for_function("document.getElementById('futuresTradingPause').checked && !document.getElementById('futuresTradingPause').disabled")
            finally:
                # Read current state, then explicitly restore only our confirmed revision.
                current = get(control + "?account_id=600102001")
                if current["paused"] and current["revision"] == initial["revision"] + 1 and responses and responses[0].get("ok"):
                    page.locator("#futuresTradingControlDetails").evaluate("e=>e.open=true")
                    page.locator("#futuresTradingOperator").fill("Relay联调操作（用户授权）")
                    page.locator("#futuresTradingReason").fill("完成TEST暂停验证，恢复原有授权判断；不绕过柜台及风控门禁")
                    with page.expect_response(lambda r: r.request.method == "POST" and urlparse(r.url).path == control) as pending:
                        page.locator("#futuresTradingPause").click()
                    result = pending.value.json()
                    responses.append(result)
                    assert pending.value.ok and result["ok"] and not result["data"]["state"]["paused"]
        final = get(control + "?account_id=600102001")
        if args.exercise_controls:
            assert not final["paused"] and final["revision"] == initial["revision"] + 2 and len(writes) == 2
        for width, height in [(1920, 1080), (1440, 1000), (1024, 768), (390, 844), (320, 740)]:
            page.set_viewport_size(dict(width=width, height=height))
            assert page.evaluate("document.documentElement.scrollWidth<=innerWidth+2")
            assert page.locator("#futuresTradingControl").is_visible()
            page.screenshot(path=str(out / f"terminal-{width}.png"), full_page=True)
            sizes.append([width, height])
        page.set_viewport_size(dict(width=1440, height=1000))
        page.goto(base + "/futures-test/logs", wait_until="domcontentloaded")
        page.locator("#futuresLogKind").select_option("control")
        page.wait_for_function("!document.getElementById('futuresLogExport').disabled")
        page.screenshot(path=str(out / "control-logs-desktop.png"), full_page=True)
        logs = get("/futures-test/v1/futures/logs?account_id=600102001&kind=control&limit=50")
        assert logs["coverage"] == "persisted_trading_control_changes"
        for row in logs["items"]:
            raw = row["body"].encode()
            assert len(raw) == row["body_bytes"] and hashlib.sha256(raw).hexdigest() == row["body_sha256"]
        for response in responses:
            key = response["data"]["event"]["request"]["idempotency_key"]
            assert any(json.loads(row["body"])["request"]["idempotency_key"] == key for row in logs["items"])
        (out / "control-logs.json").write_text(json.dumps(logs, ensure_ascii=False, indent=2))
        (out / "requests-responses.json").write_text(json.dumps(dict(requests=writes, responses=responses), ensure_ascii=False, indent=2))
        result = dict(initial=initial, final=final, real_control_operations=len(writes), broker_commands=0, viewports=sizes, page_errors=errors)
        (out / "result.json").write_text(json.dumps(result, ensure_ascii=False, indent=2))
        browser.close()
    assert not errors, errors
    print(json.dumps(result, ensure_ascii=False))


if __name__ == "__main__":
    main()
