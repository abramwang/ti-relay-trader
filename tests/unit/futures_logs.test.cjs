const test=require("node:test"),assert=require("node:assert/strict");
const {describe,csv,monitoring}=require("../../cmd/relay-docs/web/static/futures-logs.js");
const base={at:"2026-12-08T06:45:59Z",id:"inbox:1",category:"order",action:"order.event",state:"delivered",stream:"test:event",entry_id:"1-0",body_sha256:"a".repeat(64)};
test("log preserves error text, exact price, IDs and separates receipt from fill",()=>{
  const p={symbol:"m2701",exchange:"DCE",trade_side:"S",offset_type:"C",order_qty:4,limit_price:"3158.00",gateway_status:"rejected",reject_code:"0030",reject_message:"CTP ErrorID=30",native_ids:{order_ref:"000000010052"}};
  const row={...base,body:JSON.stringify({message_id:"m",payload:p}),diagnostic:{message:"CTP:平仓量超过持仓量"}};
  const d=describe(row);assert.match(d.intent,/3158.00/);assert.match(d.identity,/000000010052/);assert.match(d.detail,/0030.*CTP ErrorID=30.*平仓量超过持仓量/);assert.equal(d.result,"拒单");
  assert.equal(describe({...base,category:"reply",body:JSON.stringify({status:"accepted",payload:{}})}).result,"已受理（非成交）");
  assert.match(describe({...base,category:"fill",body:JSON.stringify({payload:{qty:1,price:"3158.00"}})}).result,/成交 1 手/);
});
test("reconnect label needs actual earlier disconnect and success, never generation alone",()=>{
  const row={...base,category:"connection",action:"login_success",generation:4,at:"2026-12-08T01:00:01Z",body:"{}"};assert.equal(describe(row).action,"连接成功");
  row.connection={last_front_disconnected:{observed_at:"2026-12-08T01:00:00Z",connection_generation:3},last_login_success:{observed_at:"2026-12-08T01:00:01Z",connection_generation:4}};
  assert.equal(describe(row).action,"重连成功");row.connection.last_front_disconnected.connection_generation=null;assert.equal(describe(row).action,"连接成功");
  assert.equal(describe({...row,action:"reconnect_success"}).action,"重连成功");
  const dis=describe({...row,action:"front_disconnected",reason:"4097",generation:null});assert.equal(dis.action,"断开连接");assert.match(dis.result,/原因码 4097.*代次 --/);
  assert.match(csv({items:[{...row,action:"reconnect_success"},{...row,action:"front_disconnected",reason:"4097"}]}),/重连成功/);
});
test("CSV summary escapes formulas, quotes and preserves separate raw JSON export responsibility",()=>{
  const row={...base,body:JSON.stringify({payload:{reject_message:'=HYPERLINK("bad")\ntext'}})};
  const s=csv({items:[row]});assert.ok(s.startsWith("\uFEFF"));assert.ok(s.includes(`"'=HYPERLINK(""bad"")\ntext"`));assert.ok(s.includes("原文SHA256"));
});
test("monitoring log records daily counts and reaches current thresholds at equality",()=>{
 const row={...base,category:"monitor",action:"order.submit",monitoring:{scope:"relay_published_commands",trade_date:"20261209",submit_count:2,cancel_count:1},body:JSON.stringify({payload:{symbol:"a2701",exchange:"DCE"}})};
 const limits={submit:2,cancel:1};assert.equal(monitoring(row,limits).warnings.length,2);
 assert.match(describe(row,limits).result,/累计报单 2 笔 \/ 撤单 1 笔/);
 assert.match(describe(row,limits).result,/报单笔数 2 已达到当前阈值 2/);
 assert.match(describe(row,limits).result,/撤单笔数 1 已达到当前阈值 1/);
 assert.equal(monitoring(row,{submit:3,cancel:2}).warnings.length,0);
 row.monitoring.submit_count=4;assert.equal(monitoring(row,limits).warnings.length,2);
 assert.equal(monitoring(row,null).warnings.length,0);
 assert.match(csv({items:[row]},limits),/统计交易日.*累计报单笔数.*当前报单阈值/);
 row.monitoring.cancel_count=null;assert.match(monitoring(row,limits).summary,/统计不可用/);
});
