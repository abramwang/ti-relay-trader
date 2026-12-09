const test=require("node:test");
const assert=require("node:assert/strict");
const {activityView,captureView,ConnectionObserver,threshold,routeKey,closeRepetitionView,closeWarning,cancelRepetitionView,targetCancels,cancelWarning}=require("../../cmd/relay-docs/web/static/futures-monitor.js");
const now=Date.parse("2026-12-02T14:00:00Z");
const account=(extra={})=>({account_id:"600102001",route:{env:"test",broker_id:"ctp_1022",gateway_id:"600102001"},connection_state:"execution",heartbeat:{counter_session_id:"first",connection_generation:1,broker_ready:true,produced_at:new Date(now).toISOString(),...extra}});
const stats={scope:"relay_published_commands",trade_date:"20261202",submit_count:6,cancel_count:1,publication_unknown:0};
const closeStats=()=>({...stats,close_repetition:{repeated_count:1,groups:[{symbol:"a2701",exchange:"DCE",trade_side:"S",offset_type:"C",hedge_type:"speculation",order_qty:1,limit_price:"5180",
  orders:[{command_id:2,gateway_order_id:"second",published_at:new Date(now).toISOString()},{command_id:1,gateway_order_id:"first",published_at:new Date(now-1000).toISOString()}]}]}});
const cancelStats=()=>({...stats,cancel_repetition:{repeated_count:1,groups:[{symbol:"a2701",exchange:"DCE",trade_side:"B",offset_type:"O",hedge_type:"speculation",order_qty:2,limit_price:"5180",
  cancels:[{command_id:4,cancel_id:"cancel-2",gateway_order_id:"second",published_at:new Date(now).toISOString()},{command_id:2,cancel_id:"cancel-1",gateway_order_id:"first",published_at:new Date(now-1000).toISOString()}]}]}});
test("cancel repetition matches original quantity, not remaining, with exact prices and day scope",()=>{
  const a={...account(),activity:cancelStats()};
  const row={account_id:a.account_id,trade_date:"20261202",gateway_order_id:"first",symbol:"a2701",exchange:"DCE",trade_side:"B",offset_type:"O",order_qty:2,leaves_qty:1,limit_price:"5180.000"};
  assert.equal(cancelRepetitionView(a.activity).repeated,1);
  assert.equal(targetCancels(a,row).length,1);
  assert.match(cancelWarning(a,row),/已发布 2 笔.*第 3 笔/);
  for(const change of [{trade_side:"S"},{order_qty:3},{limit_price:"5180.000000001"},{offset_type:"C"},{symbol:"a2703"},{account_id:"another"},{trade_date:"20261203"}])
    assert.equal(cancelWarning(a,{...row,...change}),"");
  assert.equal(targetCancels(a,{...row,trade_date:"20261203"}).length,0);
  a.activity.cancel_repetition.groups[0].cancels[0].gateway_order_id="first";
  assert.equal(cancelRepetitionView(a.activity).available,true); // Two actual attempts on one target remain two publications.
  assert.equal(targetCancels(a,row).length,2);
});
test("missing or corrupt duplicate cancel observations are not zero reassurance",()=>{
  for(const mutate of [a=>delete a.cancel_repetition,a=>a.cancel_repetition.error="missing_parent",a=>a.error="db",a=>a.cancel_repetition.repeated_count=3,
    a=>a.cancel_repetition.groups[0].cancels[0].cancel_id="cancel-1",a=>a.cancel_repetition.groups[0].cancels[0].command_id=2,
    a=>a.cancel_repetition.groups[0].symbol={},a=>a.cancel_repetition.groups[0].cancels[0].gateway_order_id=42,
    a=>a.cancel_repetition.groups[0].limit_price="NaN"]){
    const a=cancelStats();mutate(a);assert.equal(cancelRepetitionView(a).available,false);
  }
  assert.equal(cancelRepetitionView(cancelStats(),"offline").available,false);
});
test("duplicate close counts and confirmation use exact decimals and durable day scope",()=>{
  const a={...account(),activity:closeStats()};
  const intent={account_id:a.account_id,trade_date:"20261202",security_id:"A2701.DCE",trade_side:"S",offset_type:"C",hedge_type:"speculation",qty:1,price:"5180.000000000"};
  assert.equal(closeRepetitionView(a.activity).repeated,1);
  assert.match(closeWarning(a,intent),/已发布 2 笔.*第 3 笔/);
  for(const change of [{trade_side:"B"},{qty:2},{price:"5180.000000001"},{offset_type:"O"},{offset_type:"CT"},{security_id:"A2703.DCE"},{account_id:"another"},{trade_date:"20261203"},{hedge_type:"hedge"}])
    assert.equal(closeWarning(a,{...intent,...change}),"");
  a.activity.close_repetition.groups[0].orders.pop();a.activity.close_repetition.repeated_count=0;
  assert.match(closeWarning(a,intent),/已发布 1 笔.*第 2 笔/);
  assert.equal(closeWarning(JSON.parse(JSON.stringify(a)),intent),closeWarning(a,intent));
  assert.equal(closeWarning(a,{...intent,price:"5181"}),"");
});
test("missing/inconsistent duplicate statistics stay unknown, never show zero reassurance",()=>{
  for(const change of [a=>delete a.close_repetition,a=>a.error="db_error",a=>a.close_repetition.repeated_count=2,
    a=>a.close_repetition.groups[0].orders[0].command_id=1,a=>a.close_repetition.groups[0].orders[0].gateway_order_id="first",
    a=>a.close_repetition.groups[0].limit_price="NaN",a=>a.close_repetition.groups[0].offset_type="O"]){
    const a=closeStats();change(a);assert.equal(closeRepetitionView(a).available,false);
  }
  assert.equal(closeRepetitionView(closeStats(),"offline").available,false);
  const a={...account(),activity:{...stats,close_repetition:{repeated_count:0,groups:[]}}};
  assert.equal(closeRepetitionView(a.activity).available,true);
  a.activity.error="unavailable";
  assert.match(closeWarning(a,{account_id:a.account_id,trade_date:"20261202",offset_type:"C"}),/统计暂不可用/);
});
test("capture readiness is separate from broker login and expires without a new response",()=>{
  const healthy={state:"running",ready:true,valid_until:new Date(now+15000).toISOString()};
  assert.equal(captureView(healthy,"",now).level,"ok");
  assert.match(captureView(healthy,"",now+15000).label,/已过期/);
  for(const [state,text] of [["stopped","已停止"],["starting","等待就绪"],["backpressured","积压"],["binding_changed","未对齐"],["stale","已过期"],["unavailable","不可用"]]){
    const capture={...healthy,state,ready:false};
    assert.match(captureView(capture,"",now).label,new RegExp(text));
    assert.equal(captureView(capture,"",now).level,"warning");
    const o=new ConnectionObserver();
    assert.match(o.observe({...account(),capture},"",now).label,/连接成功/);
    assert.equal(o.events.some(e=>e.label.includes("断开")),false);
  }
  for(const bad of [null,{...healthy,ready:false},{...healthy,valid_until:null},{...healthy,valid_until:"bad"},{...healthy,state:"unknown"}])
    assert.equal(captureView(bad,"",now).level,"warning");
  assert.match(captureView(healthy,"api_error",now).label,/状态未知/);
});
test("reaching either threshold warns, including equality and later counts",()=>{
  for(const [kind,label] of [["submit","报单"],["cancel","撤单"]]) {
    for(const count of [0,1,2,3]) {
      const activity={...stats,submit_count:0,cancel_count:0,[kind+"_count"]:count};
      const warnings=activityView(activity,{submit:2,cancel:2}).warnings;
      assert.deepEqual(warnings,count>=2?[`${label}笔数 ${count} 已达到提示阈值 2`]:[]);
    }
  }
  assert.equal(activityView(stats,{submit:7,cancel:2}).warnings.length,0);
  assert.deepEqual(activityView(stats,{submit:6,cancel:1}).warnings,["报单笔数 6 已达到提示阈值 6","撤单笔数 1 已达到提示阈值 1"]);
  assert.equal(activityView(stats,{submit:6,cancel:2}).warnings.length,1);
  assert.equal(activityView(stats,{submit:7,cancel:1}).warnings.length,1);
  assert.equal(activityView({...stats,cancel_count:3},{submit:5,cancel:2}).warnings.length,2);
});
test("threshold warnings never invent zero or count unknown publications",()=>{
  const unknown=activityView({...stats,publication_unknown:2},{submit:7,cancel:2});
  assert.match(unknown.status,/2 笔发送结果未知/);
  assert.deepEqual(unknown.warnings,[]);
  for(const bad of [null,{...stats,error:"db_error"},{...stats,submit_count:null},{...stats,scope:"sdk_calls"},{...stats,cancel_count:-1}]){
    const v=activityView(bad,{submit:1,cancel:1});assert.equal(v.submit,"--");assert.equal(v.cancel,"--");
    assert.deepEqual(v.warnings,[]);
  }
  assert.equal(activityView(stats,{submit:1,cancel:1},"read_error").submit,"--");
  for(const invalid of [0,-1,1.5,NaN,Infinity,10000001,"1",null])
    assert.deepEqual(activityView(stats,{submit:invalid,cancel:invalid}).warnings,[]);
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
test("equal millisecond native callbacks use generation for reconnect and history ordering",()=>{
  const at=new Date(now).toISOString();
  const a=account({trade_date:"20261202",connection_generation:3,connection_observation:{
    last_front_disconnected:{reason_code:4097,observed_at:at,connection_generation:1},
    last_login_success:{observed_at:at,connection_generation:3,sdk_request_id:17,trade_date:"20261202"}
  }});
  const o=new ConnectionObserver();
  assert.match(o.observe(a,"",now).label,/重连成功 · 登录回调确认/);
  assert.match(o.events[0].label,/重连成功/);
  assert.match(o.events[1].label,/断开连接/);
  o.observe(a,"",now);assert.equal(o.events.length,2);
  a.heartbeat.broker_ready=false;
  assert.doesNotMatch(o.observe(a,"",now).label,/连接成功/);

  a.heartbeat.connection_generation=1;
  a.heartbeat.connection_observation.last_login_success.connection_generation=1;
  const fresh=new ConnectionObserver();
  assert.match(fresh.observe(a,"",now).label,/断开连接/);
  assert.match(fresh.events[0].label,/断开连接/);
  assert.match(fresh.events[1].label,/^连接成功/);
});
test("unknown disconnect generation or reversed source time cannot prove a native reconnect",()=>{
  for(const [generation,delta] of [[null,0],[1,-1]]){
    const a=account({trade_date:"20261202",connection_generation:3,connection_observation:{
      last_front_disconnected:{reason_code:-2147483648,observed_at:new Date(now).toISOString(),connection_generation:generation},
      last_login_success:{observed_at:new Date(now+delta).toISOString(),connection_generation:3,sdk_request_id:17,trade_date:"20261202"}
    }});
    const o=new ConnectionObserver();
    assert.doesNotMatch(o.observe(a,"",now).label,/重连成功/);
    assert.equal(o.nativeReconnected(a.heartbeat),false);
  }
});
