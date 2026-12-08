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
  return {nodes,clear,update:window.RelayFuturesNotices.update};
}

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
