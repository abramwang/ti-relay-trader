((root) => {
  "use strict";
  const defaults = {submit:100,cancel:50};
  const integer = v => Number.isSafeInteger(v) && v >= 0;
  const threshold = v => typeof v === "number" && integer(v) && v > 0 && v <= 10000000;
  const routeKey = a => JSON.stringify([a?.route?.env,a?.route?.broker_id,a?.route?.gateway_id,a?.account_id]);
  const storageKey=k=>"relay.futures.monitor.thresholds.v1:"+k;
  function thresholdsFor(account,storage) {
    const limits={...defaults};let unavailable=false;
    try{const stored=JSON.parse((storage||root.localStorage).getItem(storageKey(routeKey(account))));for(const k of ["submit","cancel"])if(threshold(stored?.[k]))limits[k]=stored[k];}catch{unavailable=true;}
    return {limits,unavailable};
  }
  const decimal = v => typeof v === "string" && /^(0|[1-9][0-9]*)(\.[0-9]{1,9})?$/.test(v) ? (v.includes(".") ? v.replace(/0+$/, "").replace(/\.$/, "") : v) : null;
  function closeRepetitionView(activity, readError) {
    const data=activity?.close_repetition;
    const invalid={available:false,groups:[],repeated:0};
    if(readError || activity?.error || activity?.scope!=="relay_published_commands" || !/^\d{8}$/.test(activity.trade_date) ||
      !integer(data?.repeated_count) || !Array.isArray(data.groups))return invalid;
    const ids=new Set(), orders=new Set();let repeated=0;
    for(const g of data.groups) {
      if(!g || typeof g.symbol!=="string" || !g.symbol || typeof g.exchange!=="string" || !g.exchange ||
        !["B","S"].includes(g.trade_side) || !["C","CT","CY"].includes(g.offset_type) || g.hedge_type!=="speculation" ||
        !integer(g.order_qty) || !g.order_qty || !decimal(g.limit_price) || decimal(g.limit_price)==="0" || !Array.isArray(g.orders) || !g.orders.length)return invalid;
      for(const o of g.orders) {
        if(!integer(o?.command_id) || !o.command_id || ids.has(o.command_id) || typeof o.gateway_order_id!=="string" || !o.gateway_order_id || orders.has(o.gateway_order_id) || !Number.isFinite(Date.parse(o.published_at)))return invalid;
        ids.add(o.command_id);orders.add(o.gateway_order_id);
      }
      repeated+=g.orders.length-1;
    }
    if(repeated!==data.repeated_count)return invalid;
    return {available:true,groups:data.groups,repeated};
  }
  function closeWarning(account, intent) {
    if(!intent || !["C","CT","CY"].includes(intent.offset_type) || intent.account_id!==account?.account_id || intent.trade_date!==account.activity?.trade_date)return "";
    const view=closeRepetitionView(account.activity);
    if(!view.available)return "重复平仓统计暂不可用，请核对已有委托";
    const group=view.groups.find(g=>`${g.symbol}.${g.exchange}`.toUpperCase()===intent.security_id &&
      g.trade_side===intent.trade_side && g.offset_type===intent.offset_type && g.hedge_type===intent.hedge_type &&
      g.order_qty===intent.qty && decimal(g.limit_price)===decimal(intent.price));
    return group ? `重复平仓提醒：相同方向、数量、价格的平仓指令已发布 ${group.orders.length} 笔；本次将是第 ${group.orders.length+1} 笔。请确认不是重复操作。` : "";
  }
  function cancelRepetitionView(activity, readError) {
    const data=activity?.cancel_repetition, invalid={available:false,groups:[],repeated:0};
    if(readError || activity?.error || activity?.scope!=="relay_published_commands" || !/^\d{8}$/.test(activity.trade_date) ||
      data?.error || !integer(data?.repeated_count) || !Array.isArray(data.groups))return invalid;
    const ids=new Set(), cancels=new Set();let repeated=0;
    for(const g of data.groups) {
      if(!g || typeof g.symbol!=="string" || !g.symbol || typeof g.exchange!=="string" || !g.exchange || !["B","S"].includes(g.trade_side) || !["O","C","CT","CY"].includes(g.offset_type) ||
        g.hedge_type!=="speculation" || !integer(g.order_qty) || !g.order_qty || !decimal(g.limit_price) || decimal(g.limit_price)==="0" || !Array.isArray(g.cancels) || !g.cancels.length)return invalid;
      for(const c of g.cancels) {
        if(!integer(c?.command_id) || !c.command_id || ids.has(c.command_id) || typeof c.cancel_id!=="string" || !c.cancel_id || cancels.has(c.cancel_id) || typeof c.gateway_order_id!=="string" || !c.gateway_order_id || !Number.isFinite(Date.parse(c.published_at)))return invalid;
        ids.add(c.command_id);cancels.add(c.cancel_id);
      }
      repeated+=g.cancels.length-1;
    }
    return repeated===data.repeated_count?{available:true,groups:data.groups,repeated}:invalid;
  }
  function targetCancels(a,row) {
    if(row?.account_id!==a?.account_id || row?.trade_date!==a?.activity?.trade_date)return [];
    return cancelRepetitionView(a.activity).groups.flatMap(g=>g.cancels).filter(c=>c.gateway_order_id===row.gateway_order_id);
  }
  function cancelWarning(a,row) {
    if(row?.account_id!==a?.account_id || row?.trade_date!==a?.activity?.trade_date)return "";
    const view=cancelRepetitionView(a.activity);
    if(!view.available)return "重复撤单统计暂不可用，请核对原撤单请求";
    const g=view.groups.find(g=>g.symbol===row.symbol && g.exchange===row.exchange && g.trade_side===row.trade_side &&
      g.offset_type===row.offset_type && g.order_qty===row.order_qty && decimal(g.limit_price)===decimal(row.limit_price));
    return g?`重复撤单提醒：相同合约、方向、原委托数量和价格的撤单已发布 ${g.cancels.length} 笔；本次将是第 ${g.cancels.length+1} 笔。`:"";
  }
  function activityView(activity, limits, readError) {
    const valid = !readError && activity?.scope === "relay_published_commands" && !activity.error &&
      /^\d{8}$/.test(activity.trade_date) && [activity.submit_count,activity.cancel_count,activity.publication_unknown].every(integer);
    if (!valid) return {submit:"--",cancel:"--",status:"统计不可用，不代表零笔",warnings:[]};
    const warnings = [];
    for(const [kind,label] of [["submit","报单"],["cancel","撤单"]]) {
      if(threshold(limits[kind]) && activity[kind+"_count"] >= limits[kind])
        warnings.push(`${label}笔数 ${activity[kind+"_count"]} 已达到提示阈值 ${limits[kind]}`);
    }
    return {submit:String(activity.submit_count),cancel:String(activity.cancel_count),warnings,
      status:activity.publication_unknown ? `另有 ${activity.publication_unknown} 笔发送结果未知（未计入）` : "已确认发布 · 按命令去重"};
  }
  function captureView(capture, readError, now=Date.now()) {
    const warning=label=>({label,level:"warning"});
    if(readError || !capture)return warning("回报收件状态未知");
    const until=Date.parse(capture.valid_until);
    if(capture.state==="running" && capture.ready===true && Number.isFinite(until) && until>now)
      return {label:"回报收件正常",level:"ok"};
    const reasons={stopped:"回报收件已停止",starting:"回报收件等待就绪",backpressured:"回报收件积压",binding_changed:"回报收件绑定未对齐",stale:"回报收件状态已过期",unavailable:"回报收件不可用"};
    if(Object.hasOwn(reasons,capture.state))return warning(reasons[capture.state]);
    return warning(capture.state==="running" && Number.isFinite(until) && until<=now?"回报收件状态已过期":"回报收件状态待核验");
  }
  // Browser observations are display-only. A stale heartbeat cannot prove an
  // SDK disconnect, and an API recovery cannot prove a broker reconnection.
  class ConnectionObserver {
    constructor(){this.last=null;this.ready=null;this.events=[];this.nativeIDs=new Set();this.view={state:"unknown",label:"连接状态未知",level:"warning"};}
    rememberNative(h,now) {
      const c=h?.connection_observation, d=c?.last_front_disconnected, l=c?.last_login_success;
      const samples=[];
      if(d)samples.push({label:`断开连接 · 原因 ${d.reason_code}`,generation:d.connection_generation,at:d.observed_at,kind:"disconnected"});
      if(l)samples.push({label:this.nativeReconnected(h)?"重连成功 · 登录回调确认":"连接成功 · 登录回调确认",generation:l.connection_generation,at:l.observed_at,kind:"login"});
      samples.sort((a,b)=>{
        const time=Date.parse(a.at)-Date.parse(b.at);
        if(time || !integer(a.generation) || !integer(b.generation))return time;
        // Callback timestamps have millisecond precision. A higher generation
        // follows the old disconnect; within one generation login comes first.
        return a.generation-b.generation || (a.kind==="login"?-1:1);
      });
      for(const e of samples) {
        const at=Date.parse(e.at), id=JSON.stringify([h.counter_session_id,e.kind,e.generation,e.at]);
        if(!Number.isFinite(at) || at>Date.parse(h.produced_at) || this.nativeIDs.has(id))continue;
        this.nativeIDs.add(id);if(this.nativeIDs.size>64)this.nativeIDs.delete(this.nativeIDs.values().next().value);
        this.events.unshift({label:e.label,observed_at:now,native_at:e.at,session:h.counter_session_id,generation:e.generation,heartbeat_at:h.produced_at});
        this.events=this.events.slice(0,32);
      }
    }
    nativeReconnected(h) {
      const c=h?.connection_observation, d=c?.last_front_disconnected, l=c?.last_login_success;
      return Boolean(d && l && integer(d.connection_generation) && d.connection_generation>0 &&
        l.connection_generation>d.connection_generation && Date.parse(l.observed_at)>=Date.parse(d.observed_at));
    }
    observe(a,error,now=Date.now()) {
      const h=a?.heartbeat, at=Date.parse(h?.produced_at), age=now-at;
      const session=h?.counter_session_id, generation=h?.connection_generation;
      if(!error && h)this.rememberNative(h,now);
      let next;
      if(error || !h || a.connection_state==="unavailable") next={state:"unknown",label:"连接状态未知 · 读取不可用",level:"warning"};
      else if(!Number.isFinite(age) || age<0 || age>30000 || a.connection_state==="stale") next={state:"stale",label:"心跳中断 · 柜台连接状态未知",level:"warning"};
      else if(this.last && this.last.session===session && (at<this.last.at || generation!=null && this.last.generation!=null && generation<this.last.generation)) return this.view;
      else {
        this.last={session,generation,at};
        if(a.connection_state==="stopped" || h.state_text==="stopping") next={state:"stopped",label:"OC已停止",level:"warning"};
        else if(h.broker_ready===true && session && integer(generation) && generation>0) {
          const reconnected=this.ready?.session===session && generation>this.ready.generation;
          const unchanged=this.ready?.session===session && generation===this.ready.generation && this.view.state==="connected";
          const login=h.connection_observation?.last_login_success;
          const native=login && login.connection_generation===generation && login.trade_date===h.trade_date && Date.parse(login.observed_at)<=at;
          next={state:"connected",label:native?(this.nativeReconnected(h)?"重连成功 · 登录回调确认":"连接成功 · 登录回调确认"):reconnected?"重连成功 · 新代次登录就绪":unchanged?this.view.label:"连接成功 · 柜台登录就绪",level:"ok"};
          this.ready={session,generation};
        } else {
          const d=h.connection_observation?.last_front_disconnected, l=h.connection_observation?.last_login_success;
          const disconnected=d && Date.parse(d.observed_at)<=at && (!l || Date.parse(d.observed_at)>=Date.parse(l.observed_at)) &&
            (d.connection_generation===generation || generation==null);
          next=disconnected?{state:"disconnected",label:`断开连接 · 原因 ${d.reason_code}`,level:"warning"}:{state:"not_ready",label:"柜台未就绪",level:"warning"};
        }
      }
      const signature=JSON.stringify([next.state,next.label,session,generation]);
      if(signature!==this.signature) {
        const native=this.events.some(e=>e.native_at && e.session===session && e.generation===generation && e.label===next.label);
        if(!native)this.events.unshift({...next,observed_at:now,session,generation,heartbeat_at:h?.produced_at||null});
        this.events=this.events.slice(0,32);this.signature=signature;
      }
      this.view=next;
      return next;
    }
  }
  const exports={activityView,captureView,ConnectionObserver,threshold,routeKey,thresholdsFor,closeRepetitionView,closeWarning,cancelRepetitionView,targetCancels,cancelWarning};
  if(typeof module!=="undefined" && module.exports)module.exports=exports;
  if(!root.document)return;
  root.RelayFuturesMonitorModel=exports;
  const el=id=>root.document.getElementById(id);
  if(!el("futuresMonitor"))return;
  const observers=new Map();
  let active=null,readError="",key="",limits={...defaults},saveError=false;
  const setText=(id,value)=>{if(el(id).textContent!==value)el(id).textContent=value;};
  let closeSignature="";
  let blockKey="", blocks=[], blockError=false, cancelSignature="";
  function loadCancelBlocks() {
    const next=`relay.futures.cancel-blocks.v1:${key}:${active?.execution?.trade_date||active?.activity?.trade_date||""}`;
    if(next===blockKey)return;
    blockKey=next;blocks=[];blockError=false;
    try {
      const stored=JSON.parse(root.sessionStorage.getItem(blockKey)||"[]");
      const day=active?.execution?.trade_date||active?.activity?.trade_date;
      if(!Array.isArray(stored) || stored.length>1000 || stored.some(b=>!b || typeof b.row?.gateway_order_id!=="string" || !b.row.gateway_order_id || b.row.account_id!==active?.account_id ||
        b.row.trade_date!==day || !["B","S"].includes(b.row.trade_side) || !["O","C","CT","CY"].includes(b.row.offset_type) ||
        !integer(b.row.order_qty) || !b.row.order_qty || !decimal(b.row.limit_price) || decimal(b.row.limit_price)==="0" ||
        !integer(b.count) || b.count<1 || !Number.isFinite(Date.parse(b.at))))throw new Error();
      blocks=stored;
    } catch {blockError=true;}
  }
  function noteCancelBlocked(a,row) {
    if(routeKey(a)!==key || row?.account_id!==a?.account_id || row?.trade_date!==(a.execution?.trade_date||a.activity?.trade_date))return;
    loadCancelBlocks();
    const existing=blocks.find(b=>b.row.gateway_order_id===row.gateway_order_id);
    if(existing){existing.count++;existing.at=new Date().toISOString();}
    else if(blocks.length<1000)blocks.push({row:{...row},count:1,at:new Date().toISOString()});
    else blockError=true;
    if(!blockError)try{root.sessionStorage.setItem(blockKey,JSON.stringify(blocks));}catch{blockError=true;}
    renderCancelRepetition();
    el("futuresCancelRepeatAlert")?.scrollIntoView?.({block:"nearest"});
  }
  function renderCancelRepetition() {
    const section=el("futuresCancelRepeatAlert");if(!section)return;
    loadCancelBlocks();
    const view=cancelRepetitionView(active?.activity,readError), blocked=blocks.reduce((n,b)=>n+b.count,0);
    setText("futuresCancelRepeatStatus",`重复撤单 · 已发重复 ${view.available?view.repeated:"--"} 笔 · 本页拦截 ${blockError?"--":blocked} 次`);
    const groups=view.groups.filter(g=>g.cancels.length>1), rows=new Map();
    for(const g of groups)for(const c of g.cancels)rows.set(c.gateway_order_id,{...g,gateway_order_id:c.gateway_order_id});
    for(const b of blocks)rows.set(b.row.gateway_order_id,b.row);
    section.hidden=!rows.size;
    root.RelayFuturesNotices?.update("futuresCancelRepeatAlert",JSON.stringify([key,active?.activity?.trade_date,
      view.groups.flatMap(g=>g.cancels.map(c=>c.command_id)).sort((a,b)=>a-b),blocks.map(b=>[b.row.gateway_order_id,b.count]),blockError]),Boolean(rows.size));
    setText("futuresCancelRepeatSummary",`重复撤单提醒 · ${blocked?`已拦截 ${blocked} 次，未发送柜台`:`同条件已发布 ${view.repeated} 笔重复撤单`}${blockError?" · 本页计数保存异常":""}`);
    const states={accepted:"已受理",working:"已报",partially_filled:"部分成交",filled:"全部成交",cancelled:"已撤",rejected:"拒单"};
    const values=[...rows.values()].map(row=>{
      const actual=active?.local_orders?.find(o=>o.gateway_order_id===row.gateway_order_id && o.trade_date===active.activity?.trade_date);
      const count=view.groups.flatMap(g=>g.cancels).filter(c=>c.gateway_order_id===row.gateway_order_id).length;
      const block=blocks.find(b=>b.row.gateway_order_id===row.gateway_order_id);
      return [row.gateway_order_id,`${row.symbol}.${row.exchange}`.toUpperCase(),
        `${row.trade_side==="B"?"买入":"卖出"}${{O:"开仓",C:"平仓",CT:"平今",CY:"平昨"}[row.offset_type]||""}`,
        String(row.order_qty),row.limit_price,view.available?String(count):"--",String(block?.count||0),states[actual?.gateway_status]||"待回报"];
    });
    const signature=JSON.stringify(values);if(signature===cancelSignature)return;cancelSignature=signature;
    el("futuresCancelRepeatRows").replaceChildren(...values.map(values=>{
      const tr=root.document.createElement("tr");
      for(const value of values){const td=root.document.createElement("td");td.textContent=value;td.title=value;tr.appendChild(td);}
      return tr;
    }));
  }
  function renderCloseRepetition() {
    const view=closeRepetitionView(active?.activity,readError);
    const groups=view.groups.filter(g=>g.orders.length>1);
    setText("futuresCloseRepeatStatus",!view.available?"重复平仓统计不可用，不代表零笔":`重复平仓 ${view.repeated} 笔 · ${groups.length} 组相同指令`);
    const section=el("futuresCloseRepeatAlert");
    section.hidden=!groups.length;
    root.RelayFuturesNotices?.update("futuresCloseRepeatAlert",JSON.stringify([key,active?.activity?.trade_date,
      groups.flatMap(g=>g.orders.map(o=>o.command_id)).sort((a,b)=>a-b)]),Boolean(groups.length));
    setText("futuresCloseRepeatSummary",`重复平仓提醒：${groups.reduce((n,g)=>n+g.orders.length,0)} 笔相同条件平仓报单，其中 ${view.repeated} 笔重复（不含每组首笔）`);
    const states={accepted:"已受理",working:"已报",partially_filled:"部分成交",filled:"全部成交",cancelled:"已撤",rejected:"拒单"};
    const rows=groups.flatMap(g=>g.orders.map(o=>{
      const order=active?.local_orders?.find(r=>r.gateway_order_id===o.gateway_order_id && r.trade_date===active.activity.trade_date);
      return {id:o.gateway_order_id,values:[`#${o.command_id}`,`${g.symbol}.${g.exchange}`.toUpperCase(),
        `${g.trade_side==="B"?"买入":"卖出"}${{C:"平仓",CT:"平今",CY:"平昨"}[g.offset_type]}`,String(g.order_qty),g.limit_price,
        states[order?.gateway_status]||"已发布 · 待柜台回报"]};
    }));
    const signature=JSON.stringify(rows);
    if(signature===closeSignature)return;
    closeSignature=signature;
    el("futuresCloseRepeatRows").replaceChildren(...rows.map(r=>{
      const tr=root.document.createElement("tr");tr.title=r.id;
      for(const text of r.values){const td=root.document.createElement("td");td.textContent=text;tr.appendChild(td);}
      return tr;
    }));
  }
  function render() {
    const stats=activityView(active?.activity,limits,readError);
    setText("futuresSubmitCount",stats.submit);setText("futuresCancelCount",stats.cancel);
    setText("futuresActivityDay",`统计交易日 ${active?.activity?.trade_date||"--"}${active?.activity?.day_source==="last_publication"?" · 最近已知":""}`);
    setText("futuresActivityStatus",stats.status);
    setText("futuresThresholdStatus",saveError?"阈值仅本页生效 · 浏览器存储不可用":"本浏览器提示阈值 · 不自动拦单");
    el("futuresActivityAlert").hidden=!stats.warnings.length;
    setText("futuresActivityMessage",stats.warnings.join("；"));
    root.RelayFuturesNotices?.update("futuresActivityAlert",JSON.stringify([key,active?.activity?.trade_date,stats.warnings]),Boolean(stats.warnings.length));
    renderCloseRepetition();
    renderCancelRepetition();
    let observer=observers.get(key);
    if(!observer){observer=new ConnectionObserver();if(observers.size>=16)observers.delete(observers.keys().next().value);observers.set(key,observer);}
    const view=observer.observe(active,readError);
    setText("futuresMonitorConnection",view.label);el("futuresMonitorConnection").dataset.level=view.level;
    const capture=captureView(active?.capture,readError);
    setText("futuresCaptureStatus",capture.label);el("futuresCaptureStatus").dataset.level=capture.level;
    const hb=active?.heartbeat;
    setText("futuresMonitorSession",`会话 ${hb?.counter_session_id||"--"} · 代次 ${hb?.connection_generation??"--"}`);
    const calls=hb?.sdk_call_counts, known=!readError && calls?.scope==="counter_session";
    setText("futuresSDKCounts",`SDK本进程调用：报单 ${known && integer(calls.req_order_insert_total)?calls.req_order_insert_total:"--"} · 撤单 ${known && integer(calls.req_order_action_total)?calls.req_order_action_total:"--"}${calls?" · 非当日汇总":" · OC尚未提供"}`);
    const list=el("futuresConnectionHistory");
    list.replaceChildren(...observer.events.map(e=>{
      const li=root.document.createElement("li");
      li.textContent=`${new Date(e.native_at||e.observed_at).toLocaleString("zh-CN",{timeZone:"Asia/Shanghai",hour12:false})} · ${e.label} · 代次 ${e.generation??"--"} · ${e.native_at?"SDK回调":"页面观测"}`;
      li.title=`${e.native_at?"SDK回调时间":"本页观测时间"}；原心跳 ${e.heartbeat_at||"--"}；会话 ${e.session||"--"}`;
      return li;
    }));
  }
  for(const [kind,id] of [["submit","futuresSubmitThreshold"],["cancel","futuresCancelThreshold"]]) {
    el(id).addEventListener("change",()=>{
      const value=Number(el(id).value);
      if(!threshold(value)){el(id).setCustomValidity("请输入1至10000000的整数");el(id).reportValidity();return;}
      el(id).setCustomValidity("");limits[kind]=value;
      try{root.localStorage.setItem(storageKey(key),JSON.stringify(limits));saveError=false;}catch{saveError=true;}
      render();
      root.dispatchEvent(new Event("relay-futures-thresholds-changed"));
    });
    el(id).addEventListener("input",()=>el(id).setCustomValidity(""));
  }
  root.RelayFuturesMonitor={closeWarning,cancelWarning,targetCancels,noteCancelBlocked,update(account,error=""){
    const nextKey=routeKey(account);
    if(nextKey!==key){
      key=nextKey;const saved=thresholdsFor(account);limits=saved.limits;saveError=saved.unavailable;
      el("futuresSubmitThreshold").value=limits.submit;el("futuresCancelThreshold").value=limits.cancel;
    }
    active=account;readError=error;render();
  }};
  // Lease expiry remains visible if a fetch stalls or the tab stops polling.
  root.setInterval(()=>{if(active && !root.document.hidden)render();},1000);
})(typeof window!=="undefined"?window:globalThis);
