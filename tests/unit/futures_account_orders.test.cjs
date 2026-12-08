const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const test = require("node:test");
const source = fs.readFileSync("cmd/relay-docs/web/static/futures-account.js", "utf8");
const start = source.indexOf("  function orderObservation(");
const end = source.indexOf("  function render()", start);
test("broker error columns retain raw code and message without inventing missing values",()=>{
  const c=vm.createContext({action:"order.list.query"});
  vm.runInContext(source.slice(source.indexOf("  const text ="),start),c);
  const row={gateway_order_id:"order",gateway_status:"rejected",order_qty:10,limit_price:"5190",reject_code:"0031",reject_message:"CTP:资金不足 <script>raw</script>"};
  const q={local_event_view:true,orders:[row]};
  let data=c.tableData(q);
  assert.equal(data.columns[11],"柜台错误码");
  assert.equal(data.rows[0][11].display,"0031");
  assert.equal(data.rows[0][12].display,row.reject_message);
  c.value=row.reject_message;
  assert.equal(vm.runInContext("escape(value)",c),"CTP:资金不足 &lt;script&gt;raw&lt;/script&gt;");
  delete row.reject_code;delete row.reject_message;
  data=c.tableData(q);
  assert.equal(data.rows[0][11].display,"--");assert.equal(data.rows[0][12].display,"--");
  c.action="fill.list.query";
  assert.equal(c.tableData({local_event_view:true,fills:[]}).columns.length,11);
});

test("latest rejection notice is account scoped, raw, persistent and never inferred from quantity",()=>{
  const nodes=new Map(),updates=[];
  const c=vm.createContext({loadError:"",el:id=>{if(!nodes.has(id))nodes.set(id,{});return nodes.get(id);},
    text:v=>v==null?"--":String(v),date:v=>v,window:{RelayFuturesNotices:{update:(...args)=>updates.push(args)}}});
  vm.runInContext(source.slice(source.indexOf("  function renderBrokerRejection("),end),c);
  const row={account_id:"test",gateway_order_id:"r1",symbol:"a2701",exchange:"DCE",trade_side:"B",offset_type:"O",order_qty:10,limit_price:"5190",gateway_status:"rejected",reject_code:"31",reject_message:"CTP:资金不足",captured_at:"2026-12-08T12:00:00Z",trade_date:"20261208"};
  const a={account_id:"test",route:{env:"test"},local_orders:[row,{...row,account_id:"other",captured_at:"2026-12-08T12:01:00Z"}]};
  c.renderBrokerRejection(a);
  assert.match(nodes.get("futuresBrokerRejectionTitle").textContent,/错误码 31/);
  assert.equal(nodes.get("futuresBrokerRejectionMessage").textContent,row.reject_message);
  assert.match(nodes.get("futuresBrokerRejectionOrder").textContent,/买入开仓.*10 手 × 5190/);
  assert.match(nodes.get("futuresBrokerRejectionIdentity").textContent,/SysID --/);
  const signature=updates.at(-1)[1];
  c.renderBrokerRejection(structuredClone(a));assert.equal(updates.at(-1)[1],signature);
  a.local_orders=[{...row,gateway_order_id:"r2"}];c.renderBrokerRejection(a);assert.notEqual(updates.at(-1)[1],signature);
  a.local_orders=[{...row,gateway_status:"working"}];c.renderBrokerRejection(a);assert.equal(updates.at(-1)[2],false);
  a.local_orders=[row];a.ledger_error="unavailable";c.renderBrokerRejection(a);assert.equal(updates.at(-1)[2],false);
  c.renderBrokerRejection(null);assert.equal(updates.at(-1)[2],false);
});
function context(action) {
  const c = vm.createContext({action, Map, text:v=>v==null?"--":String(v)});
  vm.runInContext(source.slice(start,end),c);
  return c;
}
test("new order and fill observations appear first without changing native broker times",()=>{
  const c=context("order.list.query");
  const old=[{raw:"aaaa"},{raw:2}], latest=[{raw:"zzzz"},{raw:3}];
  old.observedAt="2026-12-07T10:00:00+08:00";latest.observedAt="2026-12-08T10:00:00+08:00";
  const rows=[old,latest];c.sortRows(rows,-1,true);assert.equal(rows[0],latest);
  c.sortRows(rows,1,true);assert.equal(rows[0],old);
});
test("local events display despite failed full query, without rewriting its evidence",()=>{
  const c=context("order.list.query");
  const q={state:"failed",reviewed:false,message:"order_association_pending"};
  const a={local_orders:[{gateway_order_id:"local",gateway_status:"cancelled"}]};
  const result=c.orderObservation(a,q);
  assert.equal(result.orders[0].gateway_status,"cancelled");
  assert.equal(result.local_event_view,true);
  assert.equal(result.reviewed,false);
  assert.equal(result.state,"failed");
  assert.equal(q.state,"failed");
  assert.equal(q.reviewed,false);
});

test("persisted response orders merge with local observations without a manual review claim",()=>{
  const q={state:"response_ready",response_validated:true,response_persisted:true,reviewed:false,orders:[{gateway_order_id:"external"}]};
  const result=context("order.list.query").orderObservation({local_orders:[{gateway_order_id:"local"}]},q);
  assert.equal(result.orders.length,2);
  assert.equal(result.reviewed,false);
  assert.equal(result.state,"response_ready");
});

test("all complete persisted query responses display, but partial or invalid ones do not",()=>{
  const c=vm.createContext({action:"account.asset.query"});
  vm.runInContext(source.slice(source.indexOf("  const text ="),source.indexOf("  function orderObservation(")),c);
  for(const action of ["account.asset.query","account.positions.query","order.list.query","fill.list.query"]) {
    c.action=action;
    c.q={state:"response_ready",response_validated:true,response_persisted:true,reviewed:false};
    assert.equal(vm.runInContext("displayable(q)",c),true,action);
    for(const state of ["failed","collecting","invalid","awaiting_reply"]) {
      c.q.state=state;assert.equal(vm.runInContext("displayable(q)",c),false);
    }
  }
});
test("same order event replaces queried state without duplicate rows",()=>{
  const c=context("order.list.query");
  const q={state:"ready",reviewed:true,orders:[{gateway_order_id:"local",gateway_status:"working"}]};
  const result=c.orderObservation({local_orders:[{gateway_order_id:"local",gateway_status:"cancelled"}]},q);
  assert.equal(result.orders.length,1);
  assert.equal(result.orders[0].gateway_status,"cancelled");
  assert.equal(q.orders[0].gateway_status,"working");
});
test("order observations do not unlock failed assets or positions",()=>{
  const q={state:"failed",reviewed:false};
  for(const action of ["account.asset.query","account.positions.query","fill.list.query"]){
    assert.equal(context(action).orderObservation({local_orders:[{}]},q),q);
  }
});

test("complete correlated position response displays without manual audit",()=>{
  const c=vm.createContext({action:"account.positions.query"});
  vm.runInContext(source.slice(source.indexOf("  const text ="),source.indexOf("  function orderObservation(")),c);
  const q={state:"response_ready",response_validated:true,reviewed:false,positions:[{symbol:"rb2701",exchange:"SHFE",futures:{position:1,posi_direction:"2"},captured_at:"2026-11-19T10:30:00+08:00"}]};
  assert.equal(c.tableData(q).rows.length,1);
  assert.equal(q.reviewed,false);
  for(const state of ["failed","collecting","pending_review","invalid"]){
    assert.equal(c.tableData({...q,state}).rows.length,0);
  }
  assert.equal(c.tableData({...q,response_validated:false}).rows.length,0);
  c.action="account.asset.query";
  assert.equal(c.tableData(q).rows.length,0);
});

test("local fills refresh independently of failed or historical facts and deduplicate by trading day",()=>{
  const c=context("fill.list.query"), q={state:"facts_ready",facts:{items:[{observation_id:"not-a-fill"}]}};
  const fills=[{fill_id:"fill-1",trade_date:"20261202",qty:1,price:"5127",fee:null}];
  const result=c.orderObservation({local_fills:fills},q);
  assert.equal(result.local_event_view,true);
  assert.equal(result.fills.length,1);
  assert.equal(result.fills[0],fills[0]);
  assert.equal(q.fills,undefined);
  const snapshot={state:"response_ready",response_validated:true,response_persisted:true,fills:[fills[0],{...fills[0],trade_date:"20261201"}]};
  assert.equal(c.orderObservation({local_fills:fills},snapshot).fills.length,2);
  assert.equal(c.localViewAvailable({local_fills:fills}),true);
});
