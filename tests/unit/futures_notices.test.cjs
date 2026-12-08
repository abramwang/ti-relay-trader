const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const source = fs.readFileSync("cmd/relay-docs/web/static/futures-notices.js", "utf8");

function fixture() {
  const nodes = {price:{hidden:true,open:true},repeat:{hidden:true,open:true}};
  const clicks = {};
  const buttons = Object.keys(nodes).map(id => ({
    closest:()=>nodes[id],addEventListener:(_,callback)=>{clicks[id]=callback;}
  }));
  const window = {document:{getElementById:id=>nodes[id],querySelectorAll:()=>buttons}};
  vm.runInNewContext(source, {window});
  const clear = id => {
    let prevented=false,stopped=false;
    clicks[id]({preventDefault(){prevented=true;},stopPropagation(){stopped=true;}});
    assert.ok(prevented && stopped);
  };
  return {nodes,clear,...window.RelayFuturesNotices};
}

test("StatusMsg embedded code is labelled separately and cannot invent an ErrorID",()=>{
  const f=fixture(),order={account_id:"test",gateway_order_id:"order",counter_session_id:"s",trade_date:"20261208"};
  const d={...order,source:"adapter_context.ctp_raw.StatusMsg",embedded_code:"50077",encoding:"GB18030",message:"50077:已撤单报单被拒绝DCE:资金不够"};
  const account={local_order_diagnostics:[d]};
  let error=f.brokerError(order,account);
  assert.equal(error.codeLabel,"StatusMsg 内嵌码 50077");assert.equal(error.message,d.message);
  assert.match(error.source,/未提供独立 ErrorID/);
  assert.equal(order.reject_code,undefined);
  for(const field of ["account_id","gateway_order_id","counter_session_id","trade_date","source"]) {
    assert.equal(f.brokerError(order,{local_order_diagnostics:[{...d,[field]:"other"}]}).codeLabel,"柜台错误码 --");
  }
  error=f.brokerError({...order,reject_code:"0031",reject_message:"native rejection"},account);
  assert.equal(error.codeLabel,"柜台错误码 0031");assert.match(error.text,/StatusMsg：50077:/);
});

test("folded notice remains folded across unchanged polling and reopens for new evidence",()=>{
  const f=fixture();f.update("repeat","route/day/commands-1-2",true);
  assert.equal(f.nodes.repeat.hidden,false);
  f.nodes.repeat.open=false;
  for(let i=0;i<20;i++)f.update("repeat","route/day/commands-1-2",true);
  assert.equal(f.nodes.repeat.open,false);
  f.update("repeat","route/day/commands-1-2-3",true);
  assert.equal(f.nodes.repeat.open,true);
});
test("dismissal only hides this notice; repeated explicit action shows it again",()=>{
  const f=fixture();f.update("price","same-intent",true);f.update("repeat","other",true);
  f.clear("price");assert.equal(f.nodes.price.hidden,true);
  for(let i=0;i<20;i++)f.update("price","same-intent",true);
  assert.equal(f.nodes.price.hidden,true);assert.equal(f.nodes.repeat.hidden,false);
  f.update("price","same-intent",true,true);
  assert.equal(f.nodes.price.hidden,false);assert.equal(f.nodes.price.open,true);
});
test("changed account/day or input is not suppressed by dismissal of an older notice",()=>{
  const f=fixture();f.update("repeat","account-1/day-1",true);f.clear("repeat");
  f.update("repeat","account-2/day-1",true);assert.equal(f.nodes.repeat.hidden,false);
  f.clear("repeat");f.update("repeat","account-2/day-2",true);assert.equal(f.nodes.repeat.hidden,false);
  f.update("price","invalid",true);f.clear("price");
  f.update("price","null",false);assert.equal(f.nodes.price.hidden,true);
  f.update("price","invalid",true);assert.equal(f.nodes.price.hidden,false);
});
