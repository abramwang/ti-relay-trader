(() => {
  "use strict";
  const el=id=>document.getElementById(id), panel=el("futuresTradingControl");
  if(!panel)return;
  let account=null,state=null,busy=false,error="";
  const valid=s=>s&&typeof s.paused==="boolean"&&Number.isSafeInteger(s.revision)&&s.revision>=0;
  const supported=a=>document.body.dataset.futuresTestTrading==="true"&&a?.route?.env==="test"&&a.route.broker_id==="ctp_1022"&&a.route.gateway_id==="600102001"&&a.account_id==="600102001";
  function render(){
    panel.hidden=!supported(account);
    el("futuresTradingPause").checked=state?.paused===true;
    el("futuresTradingPause").disabled=busy||!valid(state)||!supported(account);
    el("futuresTradingControlStatus").textContent=error||(busy?"正在提交交易控制操作":!state?"交易控制状态不可用":state.paused?"已暂停新报单 · 撤单与查询不受影响":"未暂停 · 报单仍按当前准入校验");
    el("futuresTradingControlStatus").dataset.failed=String(Boolean(error));
  }
  async function api(options){
    const suffix=options?"":"?account_id="+encodeURIComponent(account.account_id);
    const response=await fetch((document.body.dataset.terminalPrefix||"")+"/v1/futures/trading-control"+suffix,{cache:"no-store",signal:AbortSignal.timeout(10000),...options});
    if(!response.headers.get("content-type")?.includes("application/json"))throw Error("交易控制响应不可用");
    const body=await response.json();
    if(!response.ok||!body.ok)throw Error(response.status===409?"状态已变化，请重新核对后操作":"交易控制操作未获确认");
    return body.data;
  }
  el("futuresTradingPause").addEventListener("change",async()=>{
    const paused=el("futuresTradingPause").checked, a=account, previous=state;
    render();
    if(busy||!supported(a)||!valid(previous)||paused===previous.paused)return;
    const operator=el("futuresTradingOperator").value.trim(),reason=el("futuresTradingReason").value.trim();
    if(!operator||!reason){error="请填写操作者和本次操作原因";el("futuresTradingControlDetails").open=true;render();return;}
    if(!window.confirm(`${a.account_id} · ${paused?"暂停交易（仅新报单）":"恢复交易"}\n${reason}\n已发订单不撤回，撤单、查询及回报继续。确认？`))return;
    if(a!==account||state?.revision!==previous.revision)return;
    const bytes=new Uint8Array(16);window.crypto.getRandomValues(bytes);
    const request={account_id:a.account_id,idempotency_key:"control-"+Array.from(bytes,b=>b.toString(16).padStart(2,"0")).join(""),expected_revision:previous.revision,paused,operator,reason};
    busy=true;error="";render();window.dispatchEvent(new CustomEvent("relay-futures-execution-change"));
    try{
      const result=await api({method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify(request)});
      if(!valid(result.state)||result.event?.routing?.account_id!==a.account_id||result.event?.request?.idempotency_key!==request.idempotency_key||result.event.state?.paused!==paused)throw Error("交易控制回执不匹配");
      if(account?.account_id===a.account_id){state=result.state;error="";}
    }catch(e){
      if(account?.account_id===a.account_id){
        state=null;error=e.message+"；正在只读核对";
        try{const current=await api();if(!valid(current))throw Error();state=current;error="操作回执未确认，当前状态已重新读取；请核对控制日志";}catch(_){error="操作结果待核对 · 请刷新账户状态，不自动重试";}
      }
    }finally{
      busy=false;render();
      window.dispatchEvent(new CustomEvent("relay-futures-execution-change"));
      window.dispatchEvent(new CustomEvent("relay-futures-refresh"));
    }
  });
  window.RelayFuturesTradingControl={
    blocked(a){return supported(a)&&(busy||!valid(state)||state.paused);},
    update(a,failed){
      const changed=account?.account_id!==a?.account_id;
      if(changed){state=null;error="";}
      account=a;
      const incoming=a?.execution?.trading_control;
      if(!failed&&valid(incoming)&&(!state||incoming.revision>=state.revision))state=incoming;
      if(failed||!valid(incoming))state=null;
      render();
    }
  };
})();
