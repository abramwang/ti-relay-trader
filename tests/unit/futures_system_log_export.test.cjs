const test = require("node:test"), assert = require("node:assert/strict");
const {createHash} = require("node:crypto");
const {mkdtempSync, readFileSync, statSync, rmSync} = require("node:fs");
const {tmpdir} = require("node:os"), {join} = require("node:path");
const {readLogs, renderLog, saveLog, validateRow, validateOptions} = require("../../scripts/export-futures-system-log.cjs");
const route = {env:"test", broker_id:"ctp_fixture", gateway_id:"fixture", account_id:"fixture"};
const options = {baseURL:"http://localhost:9092", account:"fixture", date:"2026-12-09", output:"/tmp/fixture.log"};
const digest = s => createHash("sha256").update(s).digest("hex");
const coverages = {trade:"persisted_route_trade_records_page", connection:"persisted_connection_observations_not_full_spi_history", monitor:"durable_publication_running_totals_not_sdk_calls",control:"persisted_trading_control_changes"};
function row(id, category = "order", offset = "O", status = "filled") {
  const body = JSON.stringify({routing:route, message_id:id, payload:{account_id:"fixture", gateway_order_id:"order-"+id, symbol:"a2701", exchange:"DCE", trade_side:"B", offset_type:offset, order_qty:1, limit_price:"5199.00", gateway_status:status}});
  return {id, category, action:"order.event", at:"2026-12-09T10:00:00+08:00", state:"delivered", stream:"relay:test:v1:ctp_fixture:fixture:event", entry_id:"1-0", body, body_bytes:Buffer.byteLength(body), body_sha256:digest(body)};
}
function page(kind, items = [], next = "") {
  return {ok:true, data:{route, items, next_cursor:next, read_at:"2026-12-09T11:00:00+08:00", coverage:coverages[kind]}};
}
const response = b => ({ok:true, json:async()=>b});
const empty = () => ({route, reads:[], rows:{trade:[], connection:[], monitor:[],control:[]}});

test("reads all pages with GET only and fixed TEST logs path", async () => {
  const requests = [];
  const data = await readLogs(options, async (url, config) => {
    requests.push(String(url));
    assert.equal(url.pathname, "/futures-test/v1/futures/logs");
    assert.equal(config.method, "GET"); assert.equal(config.redirect, "error");
    assert.equal(url.searchParams.get("account_id"), "fixture");
    const kind = url.searchParams.get("kind");
    if (kind !== "trade") return response(page(kind));
    return response(url.searchParams.has("cursor") ? page(kind, [row("2")]) : page(kind, [row("1")], "next"));
  });
  assert.equal(requests.length, 5); assert.equal(data.rows.trade.length, 2);
});

test("rejects HTTP failure and foreign or incomplete API pages", async () => {
  await assert.rejects(readLogs(options, async()=>({ok:false,status:503})), /503/);
  for (const bad of [
    {ok:false},
    {...page("trade"), data:{...page("trade").data, route:{...route, env:"production"}}},
    {...page("trade"), data:{...page("trade").data, coverage:"latest_256_only"}},
  ]) await assert.rejects(readLogs(options, async()=>response(bad)), /invalid TEST/);
});

test("checks UTF-8 body bytes, SHA and physical/body route", () => {
  const original = row("test"); validateRow(original, route, "trade");
  for (const bad of [
    {...original, body:original.body+" "},
    {...original, body_sha256:"0".repeat(64)},
    {...original, stream:"relay:prod:v1:ctp_fixture:fixture:event"},
    {...original, category:"connection"},
  ]) assert.throws(()=>validateRow(bad, route, "trade"));
  const d = JSON.parse(original.body);d.payload.account_id="foreign";
  const body=JSON.stringify(d);
  assert.throws(()=>validateRow({...original,body,body_bytes:Buffer.byteLength(body),body_sha256:digest(body)},route,"trade"), /account mismatch/);
});

test("rejects repeated page cursors, duplicate IDs, and route change", async () => {
  let count=0;
  await assert.rejects(readLogs(options,async()=>response(page("trade",[row(String(++count))],"same"))), /cursor/);
  await assert.rejects(readLogs(options,async()=>response(page("trade",[row("same")],"next"))), /duplicate/);
  count=0;
  await assert.rejects(readLogs(options, async()=> {
    const p=page(count++ ? "connection":"trade");
    if(count===2)p.data.route={...route,gateway_id:"changed"};
    return response(p);
  }), /route changed/);
});

test("export marks missing facts, preserves exact raw body, separates counts and error codes", () => {
  const data=empty(), opened=row("open"), closed=row("close","order","C");
  // Whitespace inside the original JSON is intentionally significant to its digest.
  opened.body="  "+opened.body+"\n";opened.body_bytes=Buffer.byteLength(opened.body);opened.body_sha256=digest(opened.body);
  const error=row("funds","order","O","rejected");
  error.diagnostic={message:"50077:\u8d44\u91d1\u4e0d\u591f",embedded_code:"50077",native_error_code:null,source:"adapter_context.ctp_raw.StatusMsg"};
  data.rows.trade=[opened,closed,error];
  const m={...opened,id:"monitor:1",category:"monitor",monitoring:{scope:"relay_published_commands",trade_date:"20261209",submit_count:14,cancel_count:1}};
  data.rows.monitor=[m];
  const {text,sections}=renderLog(data,options,"2026-12-09T03:00:00Z");
  assert.match(text,/\u5f00\u4ed3/);assert.match(text,/\u5e73\u4ed3/);
  assert.match(text,/\u7d2f\u8ba1\u62a5\u5355 14 \u7b14 \/ \u64a4\u5355 1 \u7b14/);
  assert.match(text,/native_ErrorID=null StatusMsg_embedded_code=50077/);
  assert.match(text,/Historical thresholds are unknown/);
  assert.equal(sections.filter(s=>s.title.includes("31")).every(s=>s.records===0),true);
  const raw=text.split("\n").filter(s=>s.startsWith('{"kind":')).map(s=>JSON.parse(s));
  assert.equal(raw[0].row.body,opened.body);assert.equal(digest(raw[0].row.body),opened.body_sha256);
  for(const s of sections)assert.ok(text.split("\n")[s.line-1].includes(s.title));
});

test("generation alone does not create reconnect or disconnect records", () => {
  const data=empty();
  data.rows.connection=[{...row("login"),category:"connection",action:"login_success",generation:8,session:"session"}];
  const rendered=renderLog(data,options);
  const sections=rendered.sections.filter(s=>s.title.includes("31"));
  assert.deepEqual(sections.map(s=>s.records),[1,0,0,0]);
  assert.match(rendered.text,/No matching real record/);
});

test("cancellation is linked by gateway order ID and requires real local cancel command", () => {
  const data=empty(), event=row("target","order","O","cancelled");data.rows.trade=[event];
  assert.equal(renderLog(data,options).sections[2].records,0);
  data.rows.trade.push({...event,id:"command:1",category:"command",action:"order.cancel",state:"published"});
  assert.equal(renderLog(data,options).sections[2].records,2);
});

test("malformed input and unknown counts fail rather than becoming zero", () => {
  for(const bad of [ {...options,baseURL:"http://user:secret@localhost"}, {...options,date:"2026-02-30"}, {...options,account:"../foo"} ])assert.throws(()=>validateOptions(bad));
  const m={...row("m"),category:"monitor",stream:"relay:test:v1:ctp_fixture:fixture:cmd.trade",monitoring:{scope:"relay_published_commands",trade_date:"20261209",submit_count:1,cancel_count:null}};
  assert.throws(()=>validateRow(m,route,"monitor"),/counts/);
});

test("summary text escapes control characters but raw appendix remains unchanged", () => {
  const data=empty(), r=row("bad","order","O","rejected");
  r.diagnostic={message:"\u8d44\u91d1\u4e0d\u591f\nFAKE\u001b[2J"};data.rows.trade=[r];
  const {text}=renderLog(data,options);
  assert.ok(!text.includes("\nFAKE"));assert.ok(!text.includes("\u001b"));
  assert.match(text,/\\nFAKE/);
});

test("writes a standalone private file and checksum without overwriting evidence", () => {
  const dir=mkdtempSync(join(tmpdir(),"relay-system-log-")), file=join(dir,"test.log");
  try {
    const content=renderLog(empty(),options).text, result=saveLog(file,content);
    assert.equal(readFileSync(file,"utf8"),content);assert.equal(result.sha256,digest(content));
    assert.match(readFileSync(file+".sha256","utf8"),new RegExp("^"+result.sha256));
    assert.equal(statSync(file).mode&0o777,0o600);
    assert.throws(()=>saveLog(file,"overwritten"),/exists/);
    assert.equal(readFileSync(file,"utf8"),content);
  } finally {rmSync(dir,{recursive:true,force:true});}
});

test("control export preserves actual pause/resume and self-reported attribution", () => {
  const data=empty();
  for(const paused of [true,false]){
    const action=paused?"trading.pause":"trading.resume";
    const body=JSON.stringify({schema_version:"relay.trading_control_event.v1",routing:route,action,
      previous_paused:!paused,state:{paused,revision:paused?1:2},
      operator_source:"operator_supplied_not_authenticated",request:{idempotency_key:action,operator:"operator",reason:"controlled TEST verification"}});
    const r={...row(action),category:"control",action,stream:"relay.local.trading_control",body,body_bytes:Buffer.byteLength(body),body_sha256:digest(body)};
    validateRow(r,route,"control");data.rows.control.push(r);
  }
  const result=renderLog(data,options);
  assert.equal(result.sections.find(s=>s.title.includes("交易控制")).records,2);
  assert.match(result.text,/trading\.pause/);assert.match(result.text,/trading\.resume/);
  assert.match(result.text,/operator_supplied_not_authenticated/);
  const r=data.rows.control[0];assert.throws(()=>validateRow({...r,stream:"relay:prod:v1:ctp_fixture:fixture:event"},route,"control"));
});
