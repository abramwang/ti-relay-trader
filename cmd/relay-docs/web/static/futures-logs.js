(function(root) {
  "use strict";
  const kinds={command:"命令登记",reply:"命令回执",order:"委托回报",fill:"成交回报",connection:"系统运行",monitor:"笔数监测",control:"交易控制"};
  const actions={"order.submit":"报单","order.batch.submit":"批量报单","order.cancel":"撤单","order.event":"委托","fill.event":"成交","order.cancel.event":"撤单结果",login_success:"连接成功",reconnect_success:"重连成功",front_disconnected:"断开连接","trading.pause":"暂停交易","trading.resume":"恢复交易"};
  const states={registered:"已登记 · 未确认发布",attempted:"发布未知",published:"已发至 OC",not_published:"明确未发布",accepted:"已受理（非成交）",failed:"命令失败",working:"已报",partially_filled:"部分成交",filled:"全部成交",cancelled:"已撤单",rejected:"拒单"};
  const day=v=>new Date(v).toLocaleString("zh-CN",{timeZone:"Asia/Shanghai",hour12:false});
  const text=v=>v==null?"--":String(v);
  function monitoring(row,limits) {
    const m=row.monitoring,valid=m?.scope==="relay_published_commands"&&/^\d{8}$/.test(m.trade_date)&&[m.submit_count,m.cancel_count].every(n=>Number.isSafeInteger(n)&&n>=0);
    if(!valid)return {summary:"统计不可用，不代表零笔",comparison:"",warnings:[],limits:null};
    const validLimit=n=>Number.isSafeInteger(n)&&n>0&&n<=10000000;
    const known=validLimit(limits?.submit)&&validLimit(limits?.cancel);
    const warnings=[];
    if(known)for(const [kind,label] of [["submit","报单"],["cancel","撤单"]])if(m[kind+"_count"]>=limits[kind])warnings.push(`${label}笔数 ${m[kind+"_count"]} 已达到当前阈值 ${limits[kind]}`);
    return {summary:`交易日 ${m.trade_date} · 累计报单 ${m.submit_count} 笔 / 撤单 ${m.cancel_count} 笔`,comparison:known?(warnings.join("；")||`未达当前阈值 · 报单 ${limits.submit} / 撤单 ${limits.cancel}`):"当前阈值不可读取",warnings,limits:known?limits:null};
  }
  function describe(row,limits) {
    const d=JSON.parse(row.body), p=d.payload||{}, native=p.native_ids||{};
    if(row.category==="control")return {at:day(row.at),kind:kinds.control,action:actions[row.action]||row.action,
      result:`${d.previous_paused?"已暂停":"未暂停"} → ${d.state?.paused?"已暂停新报单":"已解除暂停，仍按原准入校验"}`,
      detail:`操作者（自报）：${text(d.request?.operator)} · 原因：${text(d.request?.reason)}`,
      symbol:d.routing?.account_id||"--",intent:"仅新报单 · 撤单、查询与回报不受影响",
      identity:`操作 ${text(d.request?.idempotency_key)}\n修订 ${text(d.state?.revision)}`,
      produced:d.state?.updated_at||null};
    let result, action=actions[row.action]||row.action;
    if(row.category==="monitor") {
      const m=monitoring(row,limits);result=m.summary+"\n"+m.comparison;
    } else if(row.category==="connection") {
      // A successful login with a later generation is not by itself proof of reconnect.
      const c=row.connection, dis=c?.last_front_disconnected, login=c?.last_login_success;
      if(row.action==="login_success" && dis && login && Date.parse(row.at)===Date.parse(login.observed_at) && Date.parse(dis.observed_at)<Date.parse(login.observed_at) && dis.connection_generation!=null && login.connection_generation>dis.connection_generation && row.generation===login.connection_generation)action="重连成功";
      result=row.action==="front_disconnected"?`柜台断连 · 原因码 ${text(row.reason)} · 代次 ${text(row.generation)}`:`柜台登录成功 · 代次 ${text(row.generation)} · 交易日 ${text(login?.trade_date)}`;
    } else if(row.category==="command")result=states[row.state]||row.state;
    else if(row.category==="fill")result=`成交 ${text(p.qty ?? p.fill_qty)} 手 × ${text(p.price ?? p.fill_price)}`;
    else result=states[p.gateway_status||p.cancel_status||d.status]||p.gateway_status||p.cancel_status||d.status||row.state;
    const code=p.reject_code??p.code??(d.code!=="OK"?d.code:null), msg=p.reject_message||p.message||d.message;
    const messages=row.category==="connection"?[]:[code!=null?`错误码 ${code}`:"",msg||"",row.diagnostic?.message && row.diagnostic.message!==msg?row.diagnostic.message:"",row.reason||""];
    const identity=[p.gateway_order_id?`委托 ${p.gateway_order_id}`:"",native.order_ref?`Ref ${native.order_ref}`:"",native.order_sys_id?`SysID ${native.order_sys_id}`:"",p.fill_id?`成交 ${p.fill_id}`:"",d.message_id?`消息 ${d.message_id}`:"",d.origin_message_id?`原命令 ${d.origin_message_id}`:"",(row.session||p.counter_session_id)?`会话 ${row.session||p.counter_session_id}`:""].filter(Boolean).join("\n");
    const intent=p.symbol?`${p.trade_side==="B"?"买":p.trade_side==="S"?"卖":"--"} / ${{O:"开",C:"平",CT:"平今",CY:"平昨"}[p.offset_type]||p.offset_type||"--"} · ${text(p.order_qty??p.qty??p.fill_qty)} 手 × ${text(p.limit_price??p.price??p.fill_price)}`:"--";
    return {at:day(row.at),kind:kinds[row.category]||row.category,action,result,detail:messages.filter(Boolean).join(" · "),symbol:p.symbol?`${p.symbol}.${p.exchange}`:"--",intent,identity,produced:d.produced_at||d.sent_at||null};
  }
  function csv(page,limits) {
    const cell=v=>'"'+String(v??"").replace(/^[\s]*[=+\-@]/,"'$&").replaceAll('"','""')+'"';
    const rows=[["日志时间(东八区)","类型","操作","结果","合约","委托参数","错误/原因","关联身份","Stream","entry ID","原文SHA256","统计交易日","累计报单笔数","累计撤单笔数","当前报单阈值","当前撤单阈值"]];
    for(const row of page.items){const d=describe(row,limits),m=row.category==="monitor"?monitoring(row,limits):null;rows.push([d.at,d.kind,d.action,d.result,d.symbol,d.intent,d.detail,d.identity,row.stream,row.entry_id,row.body_sha256,row.monitoring?.trade_date,row.monitoring?.submit_count,row.monitoring?.cancel_count,m?.limits?.submit,m?.limits?.cancel]);}
    return "\uFEFF"+rows.map(r=>r.map(cell).join(",")).join("\r\n");
  }
  const exports={describe,csv,monitoring};
  if(typeof module!=="undefined" && module.exports)module.exports=exports;
  if(!root.document)return;
  const el=id=>root.document.getElementById(id),view=el("futuresLogView");if(!view)return;
  const scope=r=>JSON.stringify([r?.env,r?.broker_id,r?.gateway_id,r?.account_id]);
  let account,active=false,request,version=0,busy=false,page=null,filters=null,cursors=[""],index=0,error="";
  function currentLimits(){const saved=root.RelayFuturesMonitorModel?.thresholdsFor(account);return saved&&!saved.unavailable?saved.limits:null;}
  function currentFilters(){return {kind:el("futuresLogKind").value,date:el("futuresLogDate").value,category:el("futuresLogKind").value==="trade"?el("futuresLogCategory").value:"",search:el("futuresLogSearch").value.trim()};}
  function invalidate(){version++;request?.abort();request=null;busy=false;}
  function reset(){page=null;error="";cursors=[""];index=0;filters=currentFilters();}
  async function load(){
    if(!active || !account)return;
    invalidate();const stamp=version,expected=scope(account.route),controller=new AbortController();request=controller;
    const timeout=root.setTimeout(()=>controller.abort(),12000);busy=true;error="";page=null;render();
    const query=new URLSearchParams({account_id:account.account_id,limit:"50"});
    for(const [k,v] of Object.entries(filters))if(v)query.set(k,v);
    if(cursors[index])query.set("cursor",cursors[index]);
    try {
      const r=await fetch((root.document.body.dataset.terminalPrefix||"")+"/v1/futures/logs?"+query,{cache:"no-store",signal:controller.signal});
      if(!r.headers.get("content-type")?.includes("application/json"))throw Error(`日志读取失败 · HTTP ${r.status}`);
      const b=await r.json();if(!r.ok || b.ok!==true)throw Error(`日志读取失败 · HTTP ${r.status}`);
      const p=b.data;
      if(scope(p.route)!==expected || !Array.isArray(p.items) || p.items.length>512 || !p.read_at)throw Error("日志账户或响应不匹配");
      for(const row of p.items){if(!row.id || !Number.isFinite(Date.parse(row.at)) || !/^[0-9a-f]{64}$/.test(row.body_sha256) || typeof row.body!=="string" || new TextEncoder().encode(row.body).length!==row.body_bytes)throw Error("日志原文长度或摘要格式无效");JSON.parse(row.body);}
      if(stamp===version)page=p;
    }catch(e){if(stamp===version)error=e.name==="AbortError"?"日志读取超时；不代表没有记录":e.message;}
    finally{root.clearTimeout(timeout);if(stamp===version){busy=false;request=null;render();}}
  }
  function td(tr,value,cls){const node=document.createElement("td");node.textContent=value;node.title=value;if(cls)node.className=cls;tr.append(node);return node;}
  function render(){
    view.hidden=!active;el("futuresLogCategory").disabled=busy||el("futuresLogKind").value!=="trade";
    el("futuresLogStatus").textContent=error||(busy?"正在读取日志":page?`${page.route.account_id} · ${page.route.broker_id} / ${page.route.gateway_id} · 读取于 ${day(page.read_at)}`:"尚未读取日志");
    el("futuresLogStatus").dataset.failed=String(Boolean(error));
    const limits=currentLimits();
    el("futuresLogCoverage").textContent=page?.coverage==="latest_256_retained_heartbeats_not_full_connection_history"?`Redis 留存 ${page.heartbeat_samples} 条心跳中的回调记录 · 非完整连接历史 · ${page.window_first||"--"} 至 ${page.window_last||"--"}`:page?.coverage==="durable_publication_running_totals_not_sdk_calls"?`已确认发布笔数 · 按柜台交易日跨会话累计 · 非 SDK 调用数 / 非成交数 · ${limits?`当前阈值：报单 ${limits.submit} / 撤单 ${limits.cancel}`:"当前阈值不可读取"} · 历史阈值未留存，不追溯认定告警`:page?"持久命令及原始回报 · 已发布不等于已成交 · 归档时间按东八区检索":"";
    if(page?.coverage==="persisted_connection_observations_not_full_spi_history") {
      const c=page.connection_capture;
      el("futuresLogCoverage").textContent=`已留存连接事件 · 时间为柜台回调观测时间 · ${c?.state==="sampled"?"采集正常":"采集不可用 / 等待采集"} · 最近采集 ${c?.last_sample_at?day(c.last_sample_at):"--"} · 未观测的历史不补造；心跳超时不等于断连`;
    }
    if(page?.coverage==="persisted_trading_control_changes")el("futuresLogCoverage").textContent="已生效的 Relay TEST 交易控制 · 操作者为填写值，非登录认证身份 · 不撤回已发布订单 · 恢复不跳过原准入";
    el("futuresLogPrev").disabled=busy||index===0;el("futuresLogNext").disabled=busy||!page?.next_cursor;
    el("futuresLogExport").disabled=busy||!page||Boolean(error);el("futuresLogRead").disabled=busy||!account;
    el("futuresLogCount").textContent=page?`第 ${index+1} 页 · ${page.items.length} 条`:"--";
    const tbody=el("futuresLogRows");tbody.replaceChildren();
    for(const row of page?.items||[]){
      const d=describe(row,limits),tr=document.createElement("tr");tr.dataset.logId=row.id;
      if(row.category==="monitor")tr.dataset.thresholdReached=String(monitoring(row,limits).warnings.length>0);
      td(tr,d.at);td(tr,d.kind+(row.category==="connection"?"\n":" / ")+d.action);td(tr,row.category==="connection"?`${page.route.account_id}\n${page.route.broker_id} / ${page.route.gateway_id}`:d.symbol+"\n"+d.intent);td(tr,[d.result,d.detail].filter(Boolean).join("\n"),"futures-log-result");
      const cell=td(tr,""),details=document.createElement("details"),summary=document.createElement("summary"),pre=document.createElement("pre");
      summary.textContent=row.category==="connection"?`${row.session} · 代次 ${text(row.generation)}`:d.identity.split("\n").find(s=>s.startsWith("Ref "))||row.id;
      pre.textContent=[d.identity,row.monitoring?`监测统计 ${JSON.stringify(row.monitoring)}`:"",`柜台/发送时间 ${d.produced||"--"}`,`物理流 ${row.stream}`,`entry ${row.entry_id||"--"}`,`SHA256 ${row.body_sha256}`,`原文 ${row.body_bytes} UTF-8字节`,row.body].filter(Boolean).join("\n");
      details.append(summary,pre);cell.append(details);tbody.append(tr);
    }
    if(!page?.items.length){const tr=document.createElement("tr");td(tr,error?"读取失败，未生成空结果":busy?"正在读取":page?"当前检索范围内无记录":"尚未读取","empty-state").colSpan=5;tbody.append(tr);}
  }
  function refresh(){invalidate();reset();return load();}
  el("futuresLogForm").addEventListener("submit",e=>{e.preventDefault();refresh();});
  el("futuresLogKind").addEventListener("change",()=>{el("futuresLogCategory").value="";refresh();});
  el("futuresLogPrev").addEventListener("click",()=>{if(!busy&&index>0){index--;load();}});
  el("futuresLogNext").addEventListener("click",()=>{if(!busy&&page?.next_cursor){cursors[++index]=page.next_cursor;load();}});
  el("futuresLogExport").addEventListener("click",()=>{
    if(!page||busy||error)return;const format=el("futuresLogFormat").value;
    const limits=currentLimits();
    const content=format==="csv"?csv(page,limits):JSON.stringify({schema_version:"relay.terminal_logs.v1",filters,page,...(filters.kind==="monitor"?{threshold_comparison:{scope:"current_browser_settings_not_historical_alerts",exported_at:new Date().toISOString(),limits}}:{})},null,2);
    const blob=new Blob([content],{type:format==="csv"?"text/csv;charset=utf-8":"application/json;charset=utf-8"}),url=URL.createObjectURL(blob),a=document.createElement("a");
    a.href=url;a.download=`relay-test-logs-${page.route.account_id}-${filters.kind}-${index+1}.${format}`;a.click();root.setTimeout(()=>URL.revokeObjectURL(url),1000);
  });
  root.RelayFuturesLogs={refresh,update(a,visible){
    const changed=scope(account?.route)!==scope(a?.route);
    if(changed||!visible&&active)invalidate();account=a?.route?.env==="test"?a:undefined;active=Boolean(visible);
    if(changed)reset();view.hidden=!active;
    if(changed||!account)render();
    if(active&&!page&&!busy&&!error){filters=filters||currentFilters();load();}
  }};
  root.addEventListener?.("storage",e=>{if(active&&e.key?.startsWith("relay.futures.monitor.thresholds.v1:"))render();});
  root.addEventListener?.("relay-futures-thresholds-changed",()=>{if(active)render();});
})(typeof window!=="undefined"?window:globalThis);
