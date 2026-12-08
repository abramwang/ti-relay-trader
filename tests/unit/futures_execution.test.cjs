const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const { webcrypto } = require("node:crypto");
const source = fs.readFileSync("cmd/relay-docs/web/static/futures-execution.js", "utf8");

class Element {
  constructor() { this.childNodes=[];this.events={};this.textContent=""; }
  append(...nodes) { this.childNodes.push(...nodes); }
  replaceChildren() { this.childNodes=[]; }
  addEventListener(k,f) { this.events[k]=f; }
}
function fixture(overrides={}) {
  const panel=new Element(), calls=[], storage=new Map(), intervals=[], positionTest=new Element(), positionTestControl=new Element();
  let now=Date.now();
  class Clock extends Date {
    constructor(...args){super(...(args.length?args:[now]));}
    static now(){return now;}
  }
  const window={crypto:webcrypto,confirm:()=>true,dispatchEvent(){},setInterval(fn){intervals.push(fn);}};
  const ctx={document:{getElementById:id=>id==="futuresPositionTest"?positionTest:id==="futuresPositionTestControl"?positionTestControl:panel,createElement:()=>new Element()},window,
    sessionStorage:{getItem:k=>storage.get(k),setItem:(k,v)=>storage.set(k,v)},
    CustomEvent:class {},URLSearchParams,AbortSignal,Uint8Array,Date:Clock,
    fetch:async(url,opts)=>{calls.push([url,opts]);return response(url,opts);},...overrides};
  vm.runInNewContext(source,ctx);
  const a={account_id:"300052141",alias:"TEST",route:{env:"test",broker_id:"ctp_4900",gateway_id:"test"},
    heartbeat:{counter_session_id:"new"},local_orders:[],execution:{submit_enabled:true,cancel_enabled:true,
      price_source:"meridian_futures_snapshot.v1",trade_date:"20261119",valid_until:new Date(Date.now()+60000).toISOString()}};
  const intent={account_id:a.account_id,security_id:"RB2701.SHFE",trade_date:"20261119",trade_side:"B",offset_type:"O",hedge_type:"speculation",qty:1,price:"3000.000"};
  const engine=ctx.window.RelayFuturesExecution;
  engine.update([a],a.account_id,false);
  return {engine,a,intent,calls,panel,storage,ctx,intervals,positionTest,positionTestControl,advance:ms=>{now+=ms;}};
}

test("insufficient-position test is explicit per close and confined to Feitai TEST",async()=>{
  const p=fixture();
  Object.assign(p.a,{account_id:"600102001",route:{env:"test",broker_id:"ctp_1022",account_id:"600102001",gateway_id:"600102001"}});
  Object.assign(p.a.execution,{price_source:"manual_test_limit.v1",markets:[{exchange:"DCE",manual_test:true,max_order_qty:10,close_model:"combined",submit_enabled:true,valid_until:p.a.execution.valid_until}]});
  Object.assign(p.intent,{account_id:p.a.account_id,security_id:"M2701.DCE",offset_type:"C",trade_side:"S",qty:4});
  p.engine.update([p.a],p.a.account_id,false);p.engine.sync(p.intent);
  assert.equal(p.positionTestControl.hidden,false);assert.notEqual(p.positionTest.checked,true);
  p.positionTest.checked=true;p.engine.sync(p.intent);assert.equal(p.positionTest.checked,true);
  let confirmation="";p.ctx.window.confirm=text=>{confirmation=text;return true;};
  await p.engine.submit(p.intent);
  assert.match(confirmation,/持仓不足测评.*超量平仓/);
  assert.equal(record(p).body.test_insufficient_position,true);assert.equal(record(p).body.order.qty,4);
  assert.equal(p.positionTest.checked,false);assert.equal(p.calls.length,1);
  p.positionTest.checked=true;p.engine.sync({...p.intent,offset_type:"O"});
  assert.equal(p.positionTestControl.hidden,true);assert.equal(p.positionTest.checked,false);
  p.a.route.env="prod";p.engine.sync(p.intent);assert.equal(p.positionTestControl.hidden,true);
});
function response(url,opts) {
  const body=JSON.parse(opts.body);
  return {ok:true,status:202,headers:{get:()=>"application/json"},json:async()=>({ok:true,data:{...body,
    message_id:"original",gateway_order_id:"relay-web-order-original",cancel_id:"cancel-original",
    broker_state_known:false,retry_safe:false,publication:{command_id:1,state:"published",command_published:true}}})};
}
function record(p) { return JSON.parse([...p.storage.values()][0])[0]; }
function row(p) { return {account_id:p.a.account_id,trade_date:"20261119",counter_session_id:"new",gateway_order_id:"relay-web-order-original",symbol:"rb2701",exchange:"SHFE",gateway_status:"working",leaves_qty:1}; }

test("real order rejection renders broker code and raw reason without automatic retry",async()=>{
  const p=fixture();await p.engine.submit(p.intent);
  p.a.local_orders=[{...row(p),gateway_status:"rejected",reject_code:"31",reject_message:"CTP:资金不足 <script>raw</script>"}];
  p.engine.update([p.a],p.a.account_id,false);
  const label=p.panel.childNodes[0].childNodes[0];
  assert.match(label.textContent,/柜台拒单 · 柜台错误码 31 · CTP:资金不足 <script>raw<\/script>/);
  assert.equal(label.childNodes.length,0);
  p.advance(6000);for(const fn of p.intervals)await fn();
  assert.equal(p.calls.length,1);
  assert.equal(p.engine.sync(p.intent).enabled,true);
});

test("server off-tick rejection preserves the original intention and is not an unknown order or retry",async()=>{
  const p=fixture();p.intent.price="3000.500";
  p.ctx.fetch=async(u,o)=>{p.calls.push([u,o]);return {ok:false,status:400,headers:{get:()=>"application/json"},json:async()=>({ok:false,error:{code:"BAD_REQUEST",message:"price off tick",detail:{reason:"price_off_tick",price:"3000.500",price_tick:"1",command_published:false}}})};};
  await p.engine.submit(p.intent);
  const r=record(p);assert.equal(r.state,"rejected");assert.equal(r.body.order.price,"3000.500");
  assert.match(r.error,/价格 3000\.500.*最小变动价位 1.*未发送柜台/);
  assert.equal(r.result,undefined);
  p.advance(6000);for(const fn of p.intervals)await fn();
  assert.equal(p.calls.length,1);
  assert.equal(p.engine.sync({...p.intent,price:"3000"}).enabled,true);
});

test("duplicate close warning is included in confirmation without disabling existing gates",async()=>{
  const p=fixture();
  p.ctx.window.RelayFuturesMonitor={closeWarning:()=>"重复平仓提醒：已发布 1 笔，本次第 2 笔"};
  p.a.execution.markets=[{exchange:"DCE",max_order_qty:10,close_model:"combined",submit_enabled:true,valid_until:p.a.execution.valid_until}];
  Object.assign(p.intent,{security_id:"A2701.DCE",offset_type:"C",trade_side:"S"});
  let confirmation="";
  p.ctx.window.confirm=text=>{confirmation=text;return false;};
  assert.equal(p.engine.sync(p.intent).enabled,true);
  assert.match(p.engine.sync(p.intent).repetitionWarning,/重复平仓/);
  await p.engine.submit(p.intent);
  assert.match(confirmation,/重复平仓.*第 2 笔/);assert.equal(p.calls.length,0);
  p.ctx.window.confirm=()=>true;
  await p.engine.submit(p.intent);assert.equal(p.calls.length,1);
  assert.equal(p.engine.sync(p.intent).enabled,false); // Still awaiting real order evidence.
  await p.engine.submit(p.intent);assert.equal(p.calls.length,1);
});

test("persistent authorization does not hide a stopped or reconnecting receiver",()=>{
  const p=fixture();
  Object.assign(p.a.execution,{authorization_persistent:true,submit_authorized:true,submit_enabled:false,reason:"relay_capture_unavailable"});
  p.a.capture={ready:false,state:"stopped"};
  assert.equal(p.engine.sync(p.intent).enabled,false);
  assert.match(p.engine.sync(p.intent).reason,/收件已停止/);
  p.a.capture.state="starting";
  assert.match(p.engine.sync(p.intent).reason,/收件正在恢复/);
  Object.assign(p.a.execution,{submit_enabled:true,reason:""});
  p.a.capture={ready:true,state:"running"};
  assert.equal(p.engine.sync(p.intent).enabled,true);
  assert.equal(p.calls.length,0);
});

test("manual TEST price needs explicit market policy and uses counter trading day",async()=>{
  const p=fixture();
  p.a.execution.price_source="manual_test_limit.v1";
  const policy={exchange:"DCE",max_order_qty:10,close_model:"combined",submit_enabled:true,cancel_enabled:true,valid_until:p.a.execution.valid_until};
  p.a.execution.markets=[policy];p.intent.security_id="C2703.DCE";p.intent.price="1.000";p.intent.qty=2;
  assert.equal(p.engine.sync(p.intent).enabled,false);
  assert.equal(p.engine.manualTradeDate(p.intent.security_id),"");
  policy.manual_test=true;
  assert.equal(p.engine.manualTradeDate(p.intent.security_id),p.a.execution.trade_date);
  assert.equal(p.engine.manualTradeDate("RB2701.SHFE"),"");
  assert.equal(p.engine.sync(p.intent).enabled,true);
  assert.match(p.engine.sync(p.intent).reason,/人工限价/);
  p.a.route.env="prod";assert.equal(p.engine.sync(p.intent).enabled,false);
  assert.equal(p.engine.manualTradeDate(p.intent.security_id),"");
  p.a.route.env="test";
  await p.engine.submit(p.intent);assert.equal(p.calls.length,1);
  assert.equal(record(p).body.order.price,"1.000");
  assert.equal(record(p).body.order.qty,2);
});

test("manual form omissions are not reported as revoked trading permission",()=>{
  const p=fixture();
  p.a.execution.price_source="manual_test_limit.v1";
  p.a.execution.markets=[{exchange:"DCE",manual_test:true,max_order_qty:10,close_model:"combined",submit_enabled:true,cancel_enabled:true,valid_until:p.a.execution.valid_until}];
  p.intent.security_id="A2701.DCE";
  assert.equal(p.engine.sync({...p.intent,security_id:""}).label,"请选择合约");
  for (const price of ["", "0", "0.00", "-1", "bad"]) {
    const result=p.engine.sync({...p.intent,price});
    assert.equal(result.enabled,false);
    assert.equal(result.label,"请填写价格");
    assert.match(result.reason,/人工限价/);
  }
  assert.equal(p.engine.sync({...p.intent,qty:0}).label,"请填写手数");
  assert.equal(p.engine.sync({...p.intent,qty:11}).label,"手数超出上限");
  assert.equal(p.engine.sync({...p.intent,trade_date:""}).label,"交易日待核对");
  assert.equal(p.engine.sync(p.intent).label,"TEST 报单");
  p.a.execution.markets[0].submit_enabled=false;
  assert.equal(p.engine.sync({...p.intent,price:""}).label,"期货报单不可用");
  assert.equal(p.calls.length,0);
});

test("configured markets select their own permission, quantity and close model",async()=>{
  for (const [exchange,symbol] of [["DCE","L2612F"],["CZCE","TA701"],["INE","SC2701"],["GFEX","SI2701"]]) {
    const p=fixture();
    p.a.execution.markets=[{exchange,max_order_qty:3,close_model:"combined",submit_enabled:true,cancel_enabled:true,valid_until:p.a.execution.valid_until}];
    Object.assign(p.intent,{security_id:symbol+"."+exchange,trade_side:"S",offset_type:"C",qty:3});
    assert.equal(p.engine.sync(p.intent).enabled,true);
    assert.equal(p.engine.sync({...p.intent,offset_type:"CT"}).enabled,false);
    assert.equal(p.engine.sync({...p.intent,qty:4}).enabled,false);
    assert.equal(p.engine.sync({...p.intent,security_id:"RB2701.SHFE"}).enabled,false);
    await p.engine.submit(p.intent);
    assert.equal(p.calls.length,1);assert.equal(record(p).body.order.security_id,symbol+"."+exchange);
  }
});
test("market cancel ignores new-order cap but cannot borrow another market readiness",async()=>{
  const p=fixture();
  const policy={exchange:"DCE",max_order_qty:1,close_model:"none",submit_enabled:false,cancel_enabled:true,valid_until:p.a.execution.valid_until};
  p.a.execution.markets=[policy];
  p.a.local_orders=[{...row(p),exchange:"DCE",symbol:"m2701",leaves_qty:10}];
  assert.equal(p.engine.canCancel(p.a.local_orders[0]),true);
  policy.valid_until=new Date(0).toISOString();
  assert.equal(p.engine.canCancel(p.a.local_orders[0]),false);
  policy.valid_until=p.a.execution.valid_until;
  assert.equal(p.engine.canCancel({...p.a.local_orders[0],exchange:"SHFE"}),false);
  await p.engine.cancel(p.a.local_orders[0]);assert.equal(p.calls.length,1);
});
test("second cancel is visibly intercepted while first is pending and after cancellation, never posted twice",async()=>{
  const p=fixture();const order=row(p);p.a.local_orders=[order];let blocked=0;
  p.ctx.window.RelayFuturesMonitor={noteCancelBlocked:(a,r)=>{assert.equal(r.gateway_order_id,order.gateway_order_id);blocked++;}};
  let finish;
  p.ctx.fetch=async(u,o)=>{p.calls.push([u,o]);return new Promise(resolve=>{finish=()=>resolve(response(u,o));});};
  const first=p.engine.cancel(order);
  await p.engine.cancel(order);assert.equal(blocked,1);assert.equal(p.calls.length,1);
  finish();await first;
  order.gateway_status="cancelled";order.leaves_qty=0;
  assert.equal(p.engine.canCancel(order),false);
  assert.match(p.engine.cancelAction(order).label,/重复撤单/);
  await p.engine.cancel(order);assert.equal(blocked,2);assert.equal(p.calls.length,1);
  const fresh=fixture({sessionStorage:p.ctx.sessionStorage});fresh.a.local_orders=[order];
  fresh.ctx.window.RelayFuturesMonitor={noteCancelBlocked:()=>blocked++};
  await fresh.engine.cancel(order);assert.equal(blocked,3);assert.equal(fresh.calls.length,0);
});
test("published cancel from durable statistics also blocks a new tab without borrowing another target",async()=>{
  const p=fixture(),order=row(p);p.a.local_orders=[order];let blocked=0;
  p.ctx.window.RelayFuturesMonitor={targetCancels:()=>[{command_id:2}],noteCancelBlocked:()=>blocked++};
  assert.equal(p.engine.cancelAction(order).enabled,true);
  await p.engine.cancel(order);assert.equal(blocked,1);assert.equal(p.calls.length,0);
  await p.engine.cancel({...order,gateway_order_id:"other"});assert.equal(blocked,1);
  await p.engine.cancel({...order,account_id:"other"});assert.equal(blocked,1);
});
test("submit preserves intention and blocks another order until broker observation",async()=>{
  const p=fixture(); assert.equal(p.engine.sync(p.intent).enabled,true);
  await p.engine.submit(p.intent);await p.engine.submit(p.intent);
  assert.equal(p.calls.length,1);assert.equal(p.calls[0][0],"/v1/futures/orders");
  const r=record(p);assert.equal(r.body.order.price,"3000.000");assert.equal(r.state,"published");
  assert.equal(p.engine.sync(p.intent).enabled,false);
  p.a.local_orders=[row(p)];p.engine.update([p.a],p.a.account_id,false);
  assert.equal(p.engine.sync(p.intent).enabled,true);
});
test("double click during in-flight POST creates one request",async()=>{
  let finish,count=0;
  const p=fixture({fetch:(u,o)=>{count++;return new Promise(resolve=>{finish=()=>resolve(response(u,o));});}});
  const first=p.engine.submit(p.intent);await p.engine.submit(p.intent);
  assert.equal(count,1);finish();await first;
});
test("unknown publication persists across reload without POST replay",async()=>{
  let writes=0;
  const p=fixture({fetch:async()=>{writes++;throw new Error("timeout");}});
  await p.engine.submit(p.intent);assert.equal(record(p).state,"unknown");
  const q=fixture({sessionStorage:p.ctx.sessionStorage,fetch:async()=>{writes++;throw new Error();}});
  await q.engine.submit(q.intent);assert.equal(writes,1);
  assert.equal(q.engine.sync(q.intent).enabled,false);
});
test("explicit status check only GETs original key; 404 cannot unlock resend",async()=>{
  const p=fixture();await p.engine.submit(p.intent);
  const key=record(p).body.idempotency_key;
  p.ctx.fetch=async(url,opts)=>{p.calls.push([url,opts]);return {ok:false,status:404,headers:{get:()=>"application/json"},json:async()=>({ok:false,error:{message:"not found"}})};};
  await p.panel.childNodes[0].childNodes[1].events.click();
  assert.equal(p.calls.length,2);assert.match(p.calls[1][0],new RegExp("idempotency_key="+key));
  assert.equal(p.calls[1][1].method,undefined);assert.equal(p.engine.sync(p.intent).enabled,false);
});

test("background status checks never resend and show a durable preflight refusal",async()=>{
  const p=fixture({fetch:async(u,o)=>{
    const r=await response(u,o), b=await r.json();
    b.data.publication={command_id:1,state:"registered",command_published:null};
    return {...r,json:async()=>b};
  }});
  await p.engine.submit(p.intent);
  const original=record(p), reads=[];
  p.ctx.fetch=async(url,opts)=>{
    reads.push([url,opts]);
    return {ok:true,headers:{get:()=>"application/json"},json:async()=>({ok:true,data:{...original.result,publication:{command_id:1,state:"not_published",command_published:false,reason:"prepublication_gate_closed"}}})};
  };
  p.advance(3000);
  p.intervals[1]();
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(reads.length,1);assert.equal(reads[0][1].method,undefined);
  assert.match(reads[0][0],new RegExp(original.body.idempotency_key));
  assert.equal(record(p).state,"not_published");
  assert.match(p.panel.childNodes[0].childNodes[0].textContent,/未发送柜台/);
  assert.equal(p.engine.sync(p.intent).enabled,true);
  p.intervals[1]();await new Promise(resolve=>setImmediate(resolve));
  assert.equal(reads.length,1);
});

test("an absent old request is fenced by reconciliation, never resubmitted or invented as an order",async()=>{
  const p=fixture({fetch:async()=>{throw new Error("HTTP 503");}});
  await p.engine.submit(p.intent);
  const original=record(p),calls=[];
  p.ctx.fetch=async(url,opts)=>{
    calls.push([url,opts]);
    if(!opts.method)return {ok:false,status:404,headers:{get:()=>"application/json"},json:async()=>({ok:false,error:{code:"NOT_FOUND",message:"futures order request not found"}})};
    assert.equal(url,"/v1/futures/order-command/reconcile");assert.deepEqual(JSON.parse(opts.body),original.body);
    return {ok:true,status:200,headers:{get:()=>"application/json"},json:async()=>({ok:true,data:{...original.body,request_closed:true,message_id:"",gateway_order_id:"",client_order_id:"",broker_state_known:false,retry_safe:false,publication:{command_id:0,state:"not_published",command_published:false,broker_accepted:false,reason:"unregistered_request_closed"}}})};
  };
  await p.panel.childNodes[0].childNodes[1].events.click();
  assert.equal(calls.length,2);assert.equal(record(p).state,"not_published");assert.equal(p.engine.sync(p.intent).enabled,true);
  assert.match(p.panel.childNodes[0].childNodes[0].textContent,/1 手 × 3000.000.*未发出.*未发送柜台/);
  const fresh=fixture({sessionStorage:p.ctx.sessionStorage});assert.equal(fresh.engine.sync(fresh.intent).enabled,true);
});
test("failed or contradictory absent-request reconciliation keeps execution unknown",async()=>{
  for(const mode of ["offline","foreign","published","entry"]){
    const p=fixture({fetch:async()=>{throw new Error("timeout");}});await p.engine.submit(p.intent);
    const original=record(p);
    p.ctx.fetch=async(url,opts)=>{
      if(!opts.method)return {ok:false,status:404,headers:{get:()=>"application/json"},json:async()=>({ok:false,error:{code:"NOT_FOUND",message:"futures order request not found"}})};
      if(mode==="offline")throw new Error("offline");
      const data={...original.body,request_closed:true,message_id:"",gateway_order_id:"",client_order_id:"",broker_state_known:false,retry_safe:false,publication:{command_id:0,state:"not_published",command_published:false,broker_accepted:false,reason:"unregistered_request_closed"}};
      if(mode==="foreign")data.order={...data.order,qty:2};
      else if(mode==="entry")data.publication.stream_id="123-0";
      else data.publication.command_published=true;
      return {ok:true,status:200,headers:{get:()=>"application/json"},json:async()=>({ok:true,data})};
    };
    await p.panel.childNodes[0].childNodes[1].events.click();assert.equal(record(p).state,"unknown");assert.equal(p.engine.sync(p.intent).enabled,false);
  }
});
test("confirmed publication stops automatic lookups even before the broker event",async()=>{
  const p=fixture();await p.engine.submit(p.intent);
  const node=p.panel.childNodes[0];
  for(let i=0;i<6;i++){
    p.advance(30000);p.intervals[1]();
    p.engine.update([structuredClone(p.a)],p.a.account_id,false);
    await new Promise(resolve=>setImmediate(resolve));
    assert.equal(p.panel.childNodes[0],node);
  }
  assert.equal(p.calls.length,1);
  assert.equal(p.engine.sync(p.intent).enabled,false);
  p.a.local_orders=[row(p)];p.engine.update([p.a],p.a.account_id,false);
  assert.notEqual(p.panel.childNodes[0],node);
  assert.match(p.panel.childNodes[0].childNodes[0].textContent,/柜台已报/);
});
test("unknown publication GETs back off without retries or a false terminal state",async()=>{
  const p=fixture({fetch:async()=>{throw new Error("timeout");}});
  await p.engine.submit(p.intent);
  let reads=0;
  p.ctx.fetch=async(url,opts)=>{assert.equal(opts.method,undefined);reads++;throw new Error("offline");};
  const poll=async(ms)=>{p.advance(ms);p.intervals[1]();await new Promise(resolve=>setImmediate(resolve));};
  await poll(2999);assert.equal(reads,0);
  await poll(1);assert.equal(reads,1);
  await poll(9999);assert.equal(reads,1);
  await poll(1);assert.equal(reads,2);
  await poll(29999);assert.equal(reads,2);
  await poll(1);assert.equal(reads,3);
  assert.equal(record(p).state,"unknown");assert.equal(p.engine.sync(p.intent).enabled,false);
  await p.panel.childNodes[0].childNodes[1].events.click();assert.equal(reads,4);
});
test("cancel is independent of submit and no market request or second cancel is made",async()=>{
  const p=fixture();p.a.execution.submit_enabled=false;p.a.local_orders=[row(p)];
  assert.equal(p.engine.canCancel(p.a.local_orders[0]),true);
  await p.engine.cancel(p.a.local_orders[0]);await p.engine.cancel(p.a.local_orders[0]);
  assert.equal(p.calls.length,1);assert.equal(p.calls[0][0],"/v1/futures/cancels");
  assert.deepEqual(Object.keys(record(p).body).sort(),["account_id","gateway_order_id","idempotency_key","trade_date"]);
});
test("production, stale, revoked and unsupported intentions never POST",async()=>{
  for(const kind of ["prod","stale","revoked","read_error","day","side","offset","qty","exchange","account"]){
    const p=fixture();
    if(kind==="prod")p.a.route.env="prod";
    if(kind==="stale")p.a.execution.valid_until=new Date(0).toISOString();
    if(kind==="revoked")p.a.execution.submit_enabled=false;
    if(kind==="read_error")p.engine.update([p.a],p.a.account_id,true);
    if(kind==="day")p.intent.trade_date="20261118";
    if(kind==="side")p.intent.trade_side="S";
    if(kind==="offset")p.intent.offset_type="C";
    if(kind==="qty")p.intent.qty=2;
    if(kind==="exchange")p.intent.security_id="IF2701.CFFEX";
    if(kind==="account")p.intent.account_id="other";
    await p.engine.submit(p.intent);assert.equal(p.calls.length,0,kind);
  }
});
test("confirmation cancellation and revocation during confirmation never POST",async()=>{
  const p=fixture();p.ctx.window.confirm=()=>false;await p.engine.submit(p.intent);assert.equal(p.calls.length,0);
  p.ctx.window.confirm=()=>{p.a.execution.submit_enabled=false;return true;};await p.engine.submit(p.intent);assert.equal(p.calls.length,0);
});
test("storage failure before POST blocks new trading",async()=>{
  let writes=0;
  const p=fixture({sessionStorage:{getItem:()=>null,setItem(){throw new Error();}},fetch:async()=>{writes++;}});
  await p.engine.submit(p.intent);assert.equal(writes,0);assert.equal(p.engine.sync(p.intent).enabled,false);
});
test("old scope requests remain stored but are never checked on a new route",async()=>{
  const p=fixture();await p.engine.submit(p.intent);
  const button=p.panel.childNodes[0].childNodes[1];p.a.route.gateway_id="changed";p.engine.update([p.a],p.a.account_id,false);
  await button.events.click();assert.equal(p.calls.length,1);assert.equal(JSON.parse([...p.storage.values()][0]).length,1);
});
test("contradictory publication response is unknown and cannot unlock another POST",async()=>{
  const p=fixture({fetch:async(u,o)=>{
    const reply=response(u,o), body=await reply.json();body.data.publication.command_published=false;
    reply.json=async()=>body;return reply;
  }});
  await p.engine.submit(p.intent);assert.equal(record(p).state,"unknown");assert.equal(p.engine.sync(p.intent).enabled,false);
});
