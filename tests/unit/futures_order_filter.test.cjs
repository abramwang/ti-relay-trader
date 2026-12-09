const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const test = require("node:test");
const source = fs.readFileSync("cmd/relay-docs/web/static/futures-account.js", "utf8");
const storageKey = "relay.futures.orders.system-only.v1:/futures-test";

function order(id, extra = {}) {
  return {account_id:"test-account",trade_date:"20261209",gateway_order_id:id,
    symbol:"a2701",exchange:"DCE",trade_side:"B",offset_type:"O",limit_price:"5199",
    order_qty:2,cum_filled_qty:0,gateway_status:"working",captured_at:"2026-12-09T01:00:00Z",...extra};
}
function account(local = [order("system")], queried = [order("external")]) {
  return {account_id:"test-account",route:{env:"test",broker_id:"fixture",gateway_id:"fixture"},
    local_orders:local,local_fills:[],queries:[{action:"order.list.query",state:"response_ready",
      response_validated:true,response_persisted:true,row_count:queried.length,orders:queried}]};
}
function helpers() {
  const c = vm.createContext({});
  vm.runInContext(source.slice(source.indexOf("  function systemOrderKey("), source.indexOf("  function sortRows(")), c);
  return c;
}
function tableRow(target) { const row=[];row.cancelTarget=target;return row; }

test("ownership uses verified local identity, never order prefixes, SysID or the current session", () => {
  const c=helpers(),local=order("arbitrary-id",{counter_session_id:"old-session"});
  const a=account([local]);
  const rows=[tableRow(order("relay-web-order-fake")),tableRow(local),
    tableRow({...local,account_id:"another"}),tableRow({...local,trade_date:"20261208"}),
    tableRow({...local,gateway_order_id:"",native_ids:{order_sys_id:"123"}}),tableRow({})];
  const before=structuredClone(a);
  const filtered=c.filterSystemOrders(a,rows);
  assert.equal(filtered.length,1);assert.equal(filtered[0],rows[1]);
  assert.equal(filtered[0].cancelTarget,local);
  assert.deepEqual(a,before);assert.equal(rows.length,6);
  assert.equal(c.filterSystemOrders({...a,local_order_error:"conflict"},rows).length,0);
  assert.equal(c.filterSystemOrders(null,rows).length,0);
});

test("query quality and observation IDs are not ownership; filtering preserves original facts", () => {
  const c=helpers(),a=account(),original={values:order("system"),observation_id:"observation",
    quality:{association:"unassociated"},ledger_eligible:false,risk_eligible:false};
  const rows=[Object.assign([],{fact:original}),Object.assign([],{fact:{...original,values:order("external"),quality:{association:"verified"}}}),
    Object.assign([],{fact:{...original,values:null}})];
  const before=JSON.stringify(rows.map(r=>r.fact));
  const filtered=c.filterSystemOrders(a,rows);
  assert.equal(filtered.length,1);assert.equal(filtered[0].fact,original);
  assert.equal(filtered[0].cancelTarget,undefined);
  assert.equal(JSON.stringify(rows.map(r=>r.fact)),before);
});

// Run the complete module with a read-only API and minimal DOM, including refresh handlers.
async function terminal(a, stored = new Map(), storageDenied = false) {
  const nodes=new Map(),intervals=[],reads=[],updates=[];
  function node(id) {
    if(!nodes.has(id))nodes.set(id,{id,hidden:false,checked:false,value:"",innerHTML:"",textContent:"",dataset:{},listeners:{},
      classList:{toggle(){},contains(){return true;}},setAttribute(){},
      addEventListener(event,fn){this.listeners[event]=fn;},
      querySelector(selector){return node(id+selector);},querySelectorAll(){return [];}});
    return nodes.get(id);
  }
  const tabs=["account.asset.query","account.positions.query","order.list.query","fill.list.query","commands","logs"].map(action=>({dataset:{futuresQuery:action},setAttribute(){}}));
  node("futuresQueryTabs").querySelectorAll=()=>tabs;
  const storage={getItem(k){if(storageDenied)throw new Error("denied");return stored.get(k)??null;},setItem(k,v){if(storageDenied)throw new Error("denied");stored.set(k,v);}};
  const c=vm.createContext({document:{getElementById:node,body:{dataset:{terminalPrefix:"/futures-test",futuresTestTrading:"true"}},hidden:false},
    window:{localStorage:storage,addEventListener(){},setInterval(fn){intervals.push(fn);},
      RelayFuturesExecution:{update(...args){updates.push(args);},cancelAction(){return {enabled:true,label:"Cancel",title:"Cancel"};}}},
    AbortSignal,fetch:async(url,options)=>{reads.push({url,options});return {ok:true,headers:{get:()=>"application/json"},json:async()=>({ok:true,data:{accounts:[a]}})};}});
  vm.runInContext(source,c);
  await new Promise(resolve=>setImmediate(resolve));
  return {node,stored,reads,updates,
    tab(action){node("futuresQueryTabs").listeners.click({target:{closest:()=>tabs.find(t=>t.dataset.futuresQuery===action)}});},
    filter(value){node("futuresOnlySystemOrders").checked=value;node("futuresOnlySystemOrders").listeners.change();},
    view(value){node("futuresQueryView").listeners.click({target:{closest:()=>({dataset:{queryView:value}})}});},
    async refresh(){intervals[0]();await new Promise(resolve=>setImmediate(resolve));}};
}

test("default filter, counts, pagination and persistence are display-only", async () => {
  const local=Array.from({length:21},(_,i)=>order("system-"+i));
  const a=account(local,Array.from({length:22},(_,i)=>order("external-"+i))),before=structuredClone(a);
  const t=await terminal(a);t.tab("order.list.query");
  assert.equal(t.node("futuresOrderFilter").hidden,false);
  assert.equal(t.node("futuresOnlySystemOrders").checked,true);
  assert.match(t.node("futuresOrderFilterCount").textContent,/21.*22/);
  assert.equal(t.node("futuresQueryPage").textContent,"1 / 2");
  assert.doesNotMatch(t.node("futuresQueryTabletbody").innerHTML,/external-/);
  t.node("futuresQueryNext").listeners.click();assert.equal(t.node("futuresQueryPage").textContent,"2 / 2");
  t.filter(false);
  assert.equal(t.node("futuresQueryPage").textContent,"1 / 3");
  assert.match(t.node("futuresQueryTabletbody").innerHTML,/external-/);
  assert.equal(t.stored.get(storageKey),"false");
  assert.equal(t.reads.length,1);
  await t.refresh();assert.equal(t.node("futuresOnlySystemOrders").checked,false);
  const reloaded=await terminal(a,t.stored);reloaded.tab("order.list.query");
  assert.equal(reloaded.node("futuresOnlySystemOrders").checked,false);
  t.filter(true);assert.equal(t.node("futuresQueryPage").textContent,"1 / 2");
  assert.equal(t.updates.at(-1)[0][0],a);
  assert.deepEqual(a,before);
  assert.ok(t.reads.every(r=>r.url==="/futures-test/v1/futures/terminal" && !r.options.method));
});

test("filter persists across tabs but does not filter positions, fills, assets or commands", async () => {
  const a=account();a.local_fills=[{...order("system"),fill_id:"fill",qty:1,price:"5199"}];
  const t=await terminal(a);t.tab("order.list.query");t.filter(false);
  for(const action of ["fill.list.query","account.positions.query","account.asset.query","commands","logs"]){
    t.tab(action);assert.equal(t.node("futuresOrderFilter").hidden,true);
    if(action==="fill.list.query")assert.match(t.node("futuresQueryTabletbody").innerHTML,/fill/);
  }
  t.tab("order.list.query");assert.equal(t.node("futuresOnlySystemOrders").checked,false);
});

test("unknown source is hidden without presenting an empty full query, and blocked storage is tolerated", async () => {
  const t=await terminal(account([]),new Map(),true);t.tab("order.list.query");
  assert.match(t.node("futuresQueryTabletbody").innerHTML,/当前筛选无本系统委托/);
  assert.doesNotMatch(t.node("futuresQueryTabletbody").innerHTML,/完整查询：0/);
  assert.match(t.node("futuresQueryCount").textContent,/0 \/ 1/);
  t.filter(false);await t.refresh();assert.match(t.node("futuresQueryTabletbody").innerHTML,/external/);
  assert.equal(t.node("futuresOnlySystemOrders").checked,false);
});

test("facts quality and source filters combine without altering coverage, review or eligibility", async () => {
  const a=account(),q=a.queries[0];q.state="facts_ready";
  const fact=(id,state)=>({source_index:id==="system"?0:1,observation_id:id,native:{},values:order(id),
    quality:{state,association:"verified"},ledger_eligible:false,risk_eligible:false});
  q.facts={representation:"ctp.query_facts.v1",raw_completed:true,facts_complete:true,ledger_eligible:false,risk_eligible:false,
    coverage:{scope:"whole_result",raw_rows:2,observed_rows:2,mapped_rows:1,unresolved_rows:1},items:[fact("system","unresolved"),fact("external","mapped")]};
  const before=structuredClone(q),t=await terminal(a);t.tab("order.list.query");t.view("facts");
  assert.match(t.node("futuresQueryCount").textContent,/1 \/ 2/);
  const coverage=t.node("futuresFactsCoverage").textContent;
  t.filter(false);assert.match(t.node("futuresQueryCount").textContent,/2 \/ 2/);
  t.node("futuresFactsFilter").value="unresolved";t.node("futuresFactsFilter").listeners.change();
  assert.match(t.node("futuresQueryCount").textContent,/1 \/ 2/);
  t.filter(true);assert.match(t.node("futuresQueryCount").textContent,/1 \/ 2/);
  assert.equal(t.node("futuresFactsCoverage").textContent,coverage);
  assert.deepEqual(q,before);
  assert.doesNotMatch(t.node("futuresQueryTabletbody").innerHTML,/data-futures-cancel/);
});
