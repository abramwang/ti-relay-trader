const test=require("node:test");
const assert=require("node:assert/strict");
const {activityView,ConnectionObserver,threshold,routeKey}=require("../../cmd/relay-docs/web/static/futures-monitor.js");
const now=Date.parse("2026-12-02T14:00:00Z");
const account=(extra={})=>({account_id:"600102001",route:{env:"test",broker_id:"ctp_1022",gateway_id:"600102001"},connection_state:"execution",heartbeat:{counter_session_id:"first",connection_generation:1,broker_ready:true,produced_at:new Date(now).toISOString(),...extra}});
const stats={scope:"relay_published_commands",trade_date:"20261202",submit_count:6,cancel_count:1,publication_unknown:0};
test("strictly exceeding thresholds warns; never invent zero or count unknown",()=>{
  assert.equal(activityView(stats,{submit:6,cancel:1}).warnings.length,0);
  assert.equal(activityView(stats,{submit:5,cancel:1}).warnings.length,1);
  assert.equal(activityView({...stats,cancel_count:3},{submit:5,cancel:2}).warnings.length,2);
  assert.match(activityView({...stats,publication_unknown:2},{submit:6,cancel:1}).status,/2 笔发送结果未知/);
  for(const bad of [null,{...stats,error:"db_error"},{...stats,submit_count:null},{...stats,scope:"sdk_calls"},{...stats,cancel_count:-1}]){
    const v=activityView(bad,{submit:1,cancel:1});assert.equal(v.submit,"--");assert.equal(v.cancel,"--");
  }
  assert.equal(activityView(stats,{submit:1,cancel:1},"read_error").submit,"--");
});
test("thresholds are finite positive integer preferences, scoped to full route",()=>{
  for(const x of [0,-1,1.5,NaN,Infinity,10000001,"10",null])assert.equal(threshold(x),false);
  for(const x of [1,100,10000000])assert.equal(threshold(x),true);
  const a=account();assert.notEqual(routeKey(a),routeKey({...a,route:{...a.route,broker_id:"ctp_4900"}}));
});
test("connected and higher-generation reconnect are distinct from process restart",()=>{
  const o=new ConnectionObserver();assert.match(o.observe(account(),"",now).label,/连接成功/);
  o.observe(account(),"",now);assert.equal(o.events.length,1);
  assert.match(o.observe(account({connection_generation:2,produced_at:new Date(now+1000).toISOString()}),"",now+1000).label,/重连成功/);
  o.observe(account({connection_generation:2,produced_at:new Date(now+2000).toISOString()}),"",now+2000);
  assert.equal(o.events.length,2);
  assert.doesNotMatch(o.observe(account({counter_session_id:"new",connection_generation:1,produced_at:new Date(now+3000).toISOString()}),"",now+3000).label,/重连成功/);
});
test("stale/API failure and broker not ready do not invent a disconnect or reconnect",()=>{
  const o=new ConnectionObserver();o.observe(account(),"",now);
  assert.match(o.observe(account(),"",now+31000).label,/状态未知/);
  assert.match(o.observe(account(),"redis_unavailable",now).label,/状态未知/);
  assert.doesNotMatch(o.observe(account(),"",now).label,/重连成功/);
  assert.match(o.observe(account({broker_ready:false}),"",now).label,/未就绪/);
  assert.match(o.observe(account({state_text:"stopping",broker_ready:false}),"",now).label,/已停止/);
  assert.equal(o.events.some(e=>e.label==="断开连接"),false);
});
test("out-of-order heartbeats cannot regress connection generation; future time unknown",()=>{
  const o=new ConnectionObserver();o.observe(account(),"",now);
  o.observe(account({connection_generation:2,produced_at:new Date(now+2000).toISOString()}),"",now+2000);
  assert.match(o.observe(account({broker_ready:false}),"",now+2000).label,/重连成功/);
  assert.match(o.observe(account({produced_at:new Date(now+10000).toISOString()}),"",now).label,/状态未知/);
});
test("native disconnect and login slots supply original time/reason without duplicate polling",()=>{
  const o=new ConnectionObserver();
  const observation={last_front_disconnected:{reason_code:4097,observed_at:new Date(now-1000).toISOString(),connection_generation:1},
    last_login_success:{observed_at:new Date(now-2000).toISOString(),connection_generation:1,sdk_request_id:2,trade_date:"20261202"}};
  const a=account({broker_ready:false,trade_date:"20261202",connection_observation:observation});
  assert.match(o.observe(a,"",now).label,/断开连接 · 原因 4097/);
  const count=o.events.length;o.observe(a,"",now);assert.equal(o.events.length,count);
  assert.equal(o.events.find(e=>e.native_at===observation.last_front_disconnected.observed_at).label,"断开连接 · 原因 4097");
  observation.last_login_success={...observation.last_login_success,observed_at:new Date(now).toISOString(),connection_generation:2};
  a.heartbeat.connection_generation=2;
  assert.doesNotMatch(o.observe(a,"",now).label,/重连成功/); // Not ready, even with a historical success slot.
  a.heartbeat.broker_ready=true;
  assert.match(o.observe(a,"",now).label,/重连成功 · 登录回调确认/);
  const fresh=new ConnectionObserver();
  assert.match(fresh.observe(a,"",now).label,/重连成功 · 登录回调确认/);
  assert.match(fresh.observe(a,"",now+31000).label,/状态未知/);
});
