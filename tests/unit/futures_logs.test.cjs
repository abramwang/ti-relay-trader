const test=require("node:test"),assert=require("node:assert/strict");
const {describe,csv}=require("../../cmd/relay-docs/web/static/futures-logs.js");
const base={at:"2026-12-08T06:45:59Z",id:"inbox:1",category:"order",action:"order.event",state:"delivered",stream:"test:event",entry_id:"1-0",body_sha256:"a".repeat(64)};
test("log preserves error text, exact price, IDs and separates receipt from fill",()=>{
  const p={symbol:"m2701",exchange:"DCE",trade_side:"S",offset_type:"C",order_qty:4,limit_price:"3158.00",gateway_status:"rejected",reject_code:"0030",reject_message:"CTP ErrorID=30",native_ids:{order_ref:"000000010052"}};
  const row={...base,body:JSON.stringify({message_id:"m",payload:p}),diagnostic:{message:"CTP:平仓量超过持仓量"}};
  const d=describe(row);assert.match(d.intent,/3158.00/);assert.match(d.identity,/000000010052/);assert.match(d.detail,/0030.*CTP ErrorID=30.*平仓量超过持仓量/);assert.equal(d.result,"拒单");
  assert.equal(describe({...base,category:"reply",body:JSON.stringify({status:"accepted",payload:{}})}).result,"已受理（非成交）");
  assert.match(describe({...base,category:"fill",body:JSON.stringify({payload:{qty:1,price:"3158.00"}})}).result,/成交 1 手/);
});
test("reconnect label needs actual earlier disconnect and success, never generation alone",()=>{
  const row={...base,category:"connection",action:"login_success",generation:4,body:"{}"};assert.equal(describe(row).action,"登录成功");
  row.connection={last_front_disconnected:{observed_at:"2026-12-08T01:00:00Z",connection_generation:3},last_login_success:{observed_at:"2026-12-08T01:00:01Z",connection_generation:4}};
  assert.equal(describe(row).action,"重连登录成功");row.connection.last_front_disconnected.connection_generation=null;assert.equal(describe(row).action,"登录成功");
});
test("CSV summary escapes formulas, quotes and preserves separate raw JSON export responsibility",()=>{
  const row={...base,body:JSON.stringify({payload:{reject_message:'=HYPERLINK("bad")\ntext'}})};
  const s=csv({items:[row]});assert.ok(s.startsWith("\uFEFF"));assert.ok(s.includes(`"'=HYPERLINK(""bad"")\ntext"`));assert.ok(s.includes("原文SHA256"));
});
