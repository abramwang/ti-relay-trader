const test=require("node:test"),assert=require("node:assert/strict"),fs=require("node:fs"),vm=require("node:vm");
const {webcrypto}=require("node:crypto");
const {describe}=require("../../cmd/relay-docs/web/static/futures-logs.js");
const source=fs.readFileSync("cmd/relay-docs/web/static/futures-trading-control.js","utf8");
function fixture(){
  const elements={},calls=[],events=[];
  const el=id=>elements[id]||(elements[id]={value:"",events:{},dataset:{},addEventListener(k,fn){this.events[k]=fn;}});
  el("futuresTradingOperator").value="tester";el("futuresTradingReason").value="synthetic only";
  let fail=false;
  const ctx={document:{getElementById:el,body:{dataset:{terminalPrefix:"/futures-test",futuresTestTrading:"true"}}},window:{crypto:webcrypto,confirm:()=>true,dispatchEvent:e=>events.push(e.type)},CustomEvent:class{constructor(type){this.type=type;}},AbortSignal,Uint8Array,encodeURIComponent,
    fetch:async(url,opts)=>{
      calls.push({url,opts});
      if(fail&&opts.method==="POST")throw Error("lost response");
      let data={paused:false,revision:2,updated_at:"2026-12-09T00:00:00Z"};
      if(opts.method==="POST"){
        const request=JSON.parse(opts.body);data={state:{paused:request.paused,revision:request.expected_revision+1},event:{routing:{account_id:"600102001"},request,state:{paused:request.paused}}};
      }
      return {ok:true,status:200,headers:{get:()=>"application/json"},json:async()=>({ok:true,data})};
    }};
  vm.runInNewContext(source,ctx);
  const account={account_id:"600102001",route:{env:"test",broker_id:"ctp_1022",gateway_id:"600102001",account_id:"600102001"},execution:{trading_control:{paused:false,revision:0}}};
  const model=ctx.window.RelayFuturesTradingControl;model.update(account,false);
  return{ctx,el,calls,account,model,events,fail:()=>{fail=true;},change:async value=>{el("futuresTradingPause").checked=value;await el("futuresTradingPause").events.change();}};
}
test("real control requires reason, sends explicit request, and does not send orders",async()=>{
  const f=fixture();f.el("futuresTradingReason").value="";await f.change(true);assert.equal(f.calls.length,0);
  f.el("futuresTradingReason").value="synthetic only";await f.change(true);
  assert.equal(f.calls.length,1);assert.equal(f.calls[0].url,"/futures-test/v1/futures/trading-control");
  const r=JSON.parse(f.calls[0].opts.body);assert.equal(r.paused,true);assert.equal(r.expected_revision,0);assert.equal(r.operator,"tester");
  assert.equal(f.el("futuresTradingPause").checked,true);assert.equal(f.model.blocked(f.account),true);
  assert.ok(f.events.includes("relay-futures-refresh"));
  f.model.update(f.account,false);assert.equal(f.el("futuresTradingPause").checked,true,"stale sample cannot undo confirmed state");
});
test("resume is a new revision and does not mutate broker permissions",async()=>{
  const f=fixture();f.account.execution.trading_control={paused:true,revision:4};f.account.execution.submit_enabled=false;f.model.update(f.account,false);
  await f.change(false);const request=JSON.parse(f.calls[0].opts.body);
  assert.equal(request.paused,false);assert.equal(request.expected_revision,4);assert.equal(f.account.execution.submit_enabled,false);
});
test("unknown write result only reads status and never retries or claims success",async()=>{
  const f=fixture();f.fail();await f.change(true);
  assert.equal(f.calls.length,2);assert.equal(f.calls.filter(c=>c.opts.method==="POST").length,1);
  assert.match(f.calls[1].url,/account_id=600102001/);assert.match(f.el("futuresTradingControlStatus").textContent,/未确认/);
});
test("production or another account has no control and cannot write",async()=>{
  const f=fixture();f.account.route.env="prod";f.model.update(f.account,false);await f.change(true);
  assert.equal(f.el("futuresTradingControl").hidden,true);assert.equal(f.calls.length,0);
});
test("control logs show actual transition, operator attribution and immutable intent",()=>{
  const row={category:"control",action:"trading.pause",at:"2026-12-09T00:00:00Z",body:JSON.stringify({previous_paused:false,routing:{account_id:"fixture"},state:{paused:true,revision:1},request:{idempotency_key:"pause-1",operator:"tester <script>",reason:"test only"}})};
  const d=describe(row);assert.match(d.result,/未暂停.*已暂停新报单/);assert.match(d.detail,/自报.*tester <script>/);assert.match(d.identity,/修订 1/);
  row.action="trading.resume";const b=JSON.parse(row.body);b.previous_paused=true;b.state.paused=false;row.body=JSON.stringify(b);
  assert.match(describe(row).result,/仍按原准入校验/);
});
