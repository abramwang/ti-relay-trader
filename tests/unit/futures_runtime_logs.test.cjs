const test=require("node:test"),assert=require("node:assert/strict");
const {summarize,queryDescription,validAccounts}=require("../../cmd/relay-docs/web/static/futures-runtime-logs.js");
const now="2026-12-09T03:00:00Z";
test("runtime logs inherit terminal theme tokens and shared navigation instead of a private palette",()=>{
 const fs=require("node:fs"),path=require("node:path");
 const css=fs.readFileSync(path.join(__dirname,"../../cmd/relay-docs/web/static/futures-runtime-logs.css"),"utf8");
 const html=fs.readFileSync(path.join(__dirname,"../../cmd/relay-docs/web/templates/futures_runtime_logs.html"),"utf8");
 assert.doesNotMatch(css,/#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?)\s*\(|--[\w-]+\s*:/i);
 for(const token of ["line","panel","text","muted","primary","sell","warning","buy","buy-soft"])assert.ok(css.includes(`var(--${token})`),token);
 for(const name of ["terminal-topbar runtime-topbar","terminal-sidebar runtime-sidebar","terminal-brand runtime-brand","terminal-nav","brand-product","env-badge test runtime-badge"])assert.ok(html.includes(`class="${name}"`),name);
 assert.ok(html.indexOf("assets/trade-terminal.css")<html.indexOf("assets/futures-runtime-logs.css"));
});
test("log page uses the exact existing terminal threshold storage scope",()=>{
 const {thresholdsFor,routeKey}=require("../../cmd/relay-docs/web/static/futures-monitor.js");
 const a=account(),storage={getItem(k){assert.equal(k,"relay.futures.monitor.thresholds.v1:"+routeKey(a));return JSON.stringify({submit:13,cancel:1});}};
 assert.deepEqual(thresholdsFor(a,storage),{limits:{submit:13,cancel:1},unavailable:false});
 assert.equal(thresholdsFor(a,{getItem(){throw Error("disabled");}}).unavailable,true);
});
function account(){return {account_id:"990000001",route:{env:"test",broker_id:"ctp_fixture",gateway_id:"fixture",account_id:"990000001"},heartbeat:{age_ms:1000,broker_ready:true,transport_recovery_clear:true,accepting_trade_commands:true,accepting_cancel_commands:true,operations:{accepting_query_commands:true},counter_session_id:"fixture",trade_date:"20261209",connection_generation:6,produced_at:now},capture:{ready:true,state:"running",valid_until:"2026-12-09T03:00:15Z"}};}
test("runtime snapshot keeps source time, identity and receiver readiness separate",()=>{
 const s=summarize(account(),now);assert.ok(s.metrics.every(m=>m.tone==="ok"));
 assert.equal(s.context[0][1],"20261209 / 6");assert.equal(s.context[2][1],"fixture");assert.equal(s.context[4][1],"可接收 / 可接收 / 可接收");
});
test("stale or unavailable heartbeat never retains apparent ready state",()=>{
 for(const mutate of [a=>a.heartbeat.age_ms=5001,a=>a.heartbeat.age_ms=-1,a=>a.heartbeat.age_ms=null,a=>a.heartbeat=null,a=>a.connection_error="source_changed"]){
  const a=account();mutate(a);const s=summarize(a,now);assert.notEqual(s.metrics[0].tone,"ok");assert.notEqual(s.metrics[1].tone,"ok");assert.match(s.context[4][1],/不可/);
 }
 const a=account();a.heartbeat.transport_recovery_clear=null;assert.equal(summarize(a,now).metrics[2].value,"未知");
});
test("runtime block remains visible even with contradictory accepting flags",()=>{
 const a=account();a.heartbeat.runtime_blocked_reason="journal_write_failed";const s=summarize(a,now);
 assert.equal(s.metrics[2].tone,"error");assert.match(s.reasons,/journal_write_failed/);assert.match(s.context[4][1],/不可/);
});
test("receiver availability is not implied by broker login",()=>{
 for(const capture of [null,{ready:true},{ready:true,valid_until:"2026-12-09T03:00:00Z"},{ready:false,valid_until:"2026-12-09T03:00:15Z"}]){
  const a=account();a.capture=capture;assert.notEqual(summarize(a,now).metrics[3].tone,"ok");
 }
});
test("query failure is not an empty completed baseline",()=>{
 const q={action:"account.positions.query",state:"response_ready",code:"QUERY_FAILED",message:"order_association_pending",row_count:null};
 const r=queryDescription(q);assert.match(r[2],/查询失败.*QUERY_FAILED.*order_association_pending/);assert.equal(r[3],"未知");
 q.code="OK";assert.match(queryDescription(q)[2],/待核验/);
 q.response_validated=true;q.response_persisted=true;q.row_count=0;assert.match(queryDescription(q)[2],/结果已验证/);assert.equal(queryDescription(q)[3],"0");
});
test("system log context rejects production, mismatched and duplicate account identities",()=>{
 assert.equal(validAccounts({accounts:[account()]}).length,1);
 for(const mutate of [a=>a.route.env="production",a=>a.route.account_id="different",a=>a.route.gateway_id="",a=>a.account_id=null]){const a=account();mutate(a);assert.throws(()=>validAccounts({accounts:[a]}));}
 assert.throws(()=>validAccounts({accounts:[account(),account()]}));assert.throws(()=>validAccounts({}));assert.deepEqual(validAccounts({accounts:[]}),[]);
});
