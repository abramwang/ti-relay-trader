(function(root) {
  "use strict";
  const names={"account.asset.query":"资金", "account.positions.query":"持仓", "order.list.query":"委托", "fill.list.query":"成交", "instrument.constraints.query":"合约事实"};
  const text=v=>v==null||v===""?"--":String(v);
  const date=v=>Number.isFinite(Date.parse(v))?new Date(v).toLocaleString("zh-CN",{timeZone:"Asia/Shanghai",hour12:false}):"--";
  const flag=(value,yes,no)=>value===true?yes:value===false?no:"未知";
  function summarize(account, sampledAt) {
    const h=account?.heartbeat, age=h?.age_ms;
    const fresh=!!h&&Number.isFinite(age)&&age>=0&&age<=5000&&!account.connection_error;
    const capture=account?.capture, expires=Date.parse(capture?.valid_until);
    const receiverReady=capture?.ready===true&&Number.isFinite(expires)&&expires>Date.parse(sampledAt);
    const operational=fresh&&h.transport_recovery_clear===true&&h.broker_ready===true&&!h.runtime_blocked_reason;
    return {
      metrics:[
        {label:"OC 心跳",value:!h?"未收到":fresh?"采样新鲜":"陈旧 / 不可核验",tone:fresh?"ok":"warn"},
        {label:"柜台登录",value:!fresh?"不可据旧心跳判断":flag(h.broker_ready,"已就绪","未就绪"),tone:fresh&&h.broker_ready?"ok":"warn"},
        {label:"执行恢复",value:!fresh?"待新鲜状态":h.runtime_blocked_reason?"运行阻断":flag(h.transport_recovery_clear,"无恢复阻断","恢复阻断"),tone:!fresh?"warn":h.runtime_blocked_reason||h.transport_recovery_clear===false?"error":h.transport_recovery_clear===true?"ok":"warn"},
        {label:"Relay 回报收件",value:receiverReady?"采样正常":capture?"不可用 / 已过期":"未知",tone:receiverReady?"ok":"warn"}
      ],
      context:[
        ["交易日 / 连接代次",`${text(h?.trade_date)} / ${text(h?.connection_generation)}`],
        ["心跳采集时间",`${date(h?.produced_at)} · 采样时延 ${Number.isFinite(age)?(age/1000).toFixed(1)+"s":"--"}`],
        ["会话",text(h?.counter_session_id)],
        ["路由",`${text(account?.route?.env)} / ${text(account?.route?.broker_id)} / ${text(account?.route?.gateway_id)}`],
        ["查询 / 报单 / 撤单入口",operational?[h.operations?.accepting_query_commands,h.accepting_trade_commands,h.accepting_cancel_commands].map(v=>flag(v,"可接收","不可接收")).join(" / "):"不可据当前观测放行"],
        ["OC 状态 / 收件状态",`${text(h?.state_text)} / ${text(capture?.state)}`]
      ],
      reasons:[account?.connection_error,h?.runtime_blocked_reason,account?.local_order_error,account?.ledger_error,capture?.reason].filter(Boolean).join(" · ")
    };
  }
  function queryDescription(q) {
    const failed=q.code&&q.code!=="OK";
    const success=q.state==="response_ready"&&q.code==="OK"&&q.response_validated&&q.response_persisted;
    const state=failed?"查询失败":success?"结果已验证 / 已收件":q.state==="awaiting_reply"?"等待回包":"待核验";
    return [date(q.requested_at),names[q.action]||text(q.action),[state,q.code,q.message].filter(Boolean).join(" · "),q.row_count==null?"未知":text(q.row_count),`${text(q.message_id)}\n${text(q.counter_session_id)} / ${text(q.trade_date)}`];
  }
  function validAccounts(data) {
    if(!Array.isArray(data?.accounts)||data.accounts.length>16)throw Error("运行状态响应无效");
    const seen=new Set();
    for(const a of data.accounts) {
      if(a.route?.env!=="test"||typeof a.account_id!=="string"||!a.account_id||a.route.account_id!==a.account_id||!a.route.broker_id||!a.route.gateway_id||seen.has(a.account_id))throw Error("日志账户或 TEST 路由不匹配");
      seen.add(a.account_id);
    }
    return data.accounts;
  }
  if(typeof module!=="undefined"&&module.exports)module.exports={summarize,queryDescription,validAccounts};
  if(!root.document)return;
  const el=id=>document.getElementById(id);
  if(!el("runtimeAccount"))return;
  let accounts=[],sampledAt=null,controller,version=0;
  function pairs(id,rows) {
    el(id).replaceChildren();
    for(const r of rows){const div=document.createElement("div"),dt=document.createElement("dt"),dd=document.createElement("dd");dt.textContent=r.label||r[0];dd.textContent=r.value||r[1];if(r.tone)dd.dataset.tone=r.tone;div.append(dt,dd);el(id).append(div);}
  }
  function render() {
    const a=accounts.find(a=>a.account_id===el("runtimeAccount").value),s=summarize(a,sampledAt);
    pairs("runtimeSummary",s.metrics);pairs("runtimeContext",s.context);
    el("runtimeReason").textContent=s.reasons;el("runtimeReason").hidden=!s.reasons;
    root.RelayFuturesLogs.update(a,Boolean(a));
    const tbody=el("runtimeQueryRows");tbody.replaceChildren();
    for(const q of a?.queries||[]){const tr=document.createElement("tr");for(const value of queryDescription(q)){const td=document.createElement("td");td.textContent=value;tr.append(td);}tbody.append(tr);}
    if(!tbody.children.length){const tr=document.createElement("tr"),td=document.createElement("td");td.colSpan=5;td.textContent=a?"当前账户暂无已登记查询观测":"尚无可核验账户";tr.append(td);tbody.append(tr);}
  }
  async function load() {
    controller?.abort();const c=new AbortController();controller=c;const stamp=++version;
    const timer=root.setTimeout(()=>c.abort(),12000),selected=el("runtimeAccount").value;
    accounts=[];render();el("runtimeRefresh").disabled=true;el("runtimeAccount").disabled=true;
    el("runtimeError").hidden=true;el("runtimeReadAt").textContent="正在读取运行状态";
    try {
      const res=await fetch(document.body.dataset.terminalPrefix+"/v1/futures/terminal",{cache:"no-store",signal:c.signal});
      if(!res.ok||!res.headers.get("content-type")?.includes("application/json"))throw Error(`运行状态读取失败 · HTTP ${res.status}`);
      const result=await res.json();if(!result.ok||!Number.isFinite(Date.parse(result.time)))throw Error("运行状态响应无效");
      const parsed=validAccounts(result.data);if(stamp!==version)return;
      accounts=parsed;sampledAt=result.time;el("runtimeAccount").replaceChildren();
      for(const a of accounts){const option=document.createElement("option");option.value=a.account_id;option.textContent=`${a.alias||a.route.broker_id} · ${a.account_id}`;el("runtimeAccount").append(option);}
      if(accounts.some(a=>a.account_id===selected))el("runtimeAccount").value=selected;
      el("runtimeReadAt").textContent=`状态采样于 ${date(sampledAt)} · 手动刷新`;
      if(!accounts.length)el("runtimeReadAt").textContent="未配置可读取的 TEST 账户";
      render();
    } catch(e) {
      if(stamp!==version)return;
      accounts=[];render();el("runtimeReadAt").textContent="状态采样失败";
      el("runtimeError").textContent=e.name==="AbortError"?"运行状态读取超时；不代表进程已停止或没有日志":e.message;
      el("runtimeError").hidden=false;
    } finally {root.clearTimeout(timer);if(stamp===version){controller=null;el("runtimeRefresh").disabled=false;el("runtimeAccount").disabled=!accounts.length;}}
  }
  el("runtimeRefresh").addEventListener("click",load);
  el("runtimeAccount").addEventListener("change",render);
  root.addEventListener("pagehide",()=>{version++;controller?.abort();root.RelayFuturesLogs.update(undefined,false);});
  load();
})(typeof window!=="undefined"?window:globalThis);
