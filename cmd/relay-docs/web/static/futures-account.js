(() => {
  "use strict";
  const el = (id) => document.getElementById(id);
  const picker = el("futuresAccount");
  if (!picker) return;
  let accounts = [], selected = "", action = "account.positions.query", page = 0, sort = 0, ascending = true, loading = false, loadError = "";
  let queryView = "local", factFilter = "all", renderedFactsMessage = "";
  let renderedTable = "";
  const orderFilterStorageKey = "relay.futures.orders.system-only.v1:"+(document.body?.dataset?.terminalPrefix||"/trade");
  let onlySystemOrders = true;
  try { onlySystemOrders = window.localStorage.getItem(orderFilterStorageKey) !== "false"; } catch {}
  const size = 20;
  const names = {"account.asset.query":"资金", "account.positions.query":"持仓", "order.list.query":"委托", "fill.list.query":"成交", commands:"报撤命令",logs:"日志中心"};
  const states = {not_queried:"尚未查询", publication_unknown:"查询发送结果未知", not_published:"查询未发出", awaiting_reply:"等待回复", pending_review:"回复已收 · 待独立核验", collecting:"分页未完整", failed:"查询失败", invalid:"证据校验失败", ready:"历史查询已核验", response_ready:"柜台查询快照 · 回包校验通过", facts_ready:"查询事实已收齐 · 非业务快照"};
  const connections = {read_only:"柜台在线 · 只读", assessment:"柜台测评中", execution:"柜台在线 · Relay 授权", stopped:"OC 已停止", stale:"心跳已过期", unavailable:"连接状态不可用", not_ready:"柜台未就绪", waiting:"等待交易窗口", expired:"授权窗口已结束"};
  const text = (v) => v === null || v === undefined || v === "" ? "--" : String(v);
  const date = (v) => !v || !Number.isFinite(Date.parse(v)) ? "--" : new Date(v).toLocaleString("zh-CN", {timeZone:"Asia/Shanghai", hour12:false});
  const escape = (v) => text(v).replace(/[&<>"']/g, (c) => ({"&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;","'":"&#39;"}[c]));
  const number = (v) => v === null || v === undefined || v === "" ? "--" : Number.isFinite(Number(v)) ? Number(v).toLocaleString("zh-CN", {maximumFractionDigits:2}) : text(v);
  const cell = (raw, display = text(raw)) => ({raw, display});
  const factIssues = {missing_order_sys_id:"缺少柜台委托号", order_association_pending:"委托待关联", unknown_trade_type:"成交类型未知", unsupported_native_trade_type:"成交类型未支持", unknown_biz_type:"业务范围未知", missing_biz_type:"业务范围未知", conversion_unavailable:"尚无标准转换"};
  function factsDisplayable(q) {
    const f=q?.facts, c=f?.coverage;
    return Boolean(["account.asset.query","order.list.query","fill.list.query"].includes(q?.action) && q?.state==="facts_ready" && q.response_validated && f?.representation==="ctp.query_facts.v1" &&
      f.raw_completed===true && f.facts_complete===true && f.ledger_eligible===false && f.risk_eligible===false &&
      c?.scope==="whole_result" && Array.isArray(f.items) && c.raw_rows===f.items.length && c.observed_rows===f.items.length &&
      Number.isInteger(c.mapped_rows) && c.mapped_rows>=0 && Number.isInteger(c.unresolved_rows) && c.unresolved_rows>=0 &&
      c.mapped_rows+c.unresolved_rows===f.items.length && f.items.every(r=>r?.ledger_eligible===false && r.risk_eligible===false));
  }
  function factTableData(q, filter="all") {
    if(!factsDisplayable(q))return {columns:[],rows:[]};
    const asset=q.action==="account.asset.query", fill=q.action==="fill.list.query";
    const columns=["原始行", "映射状态", "关联状态", ...(asset
      ? ["柜台资金账户", "币种", "业务类型", "权益 Balance", "可用（未核验）", "保证金", "冻结保证金", "冻结资金", "冻结手续费", "手续费", "持仓盈亏", "平仓盈亏", "入金", "出金", "范围确认"]
      : ["合约", "交易所", "柜台委托号", "OrderRef", ...(fill?["TradeID"]:[]), "买卖", "开平", "价格", "数量（手）", ...(fill?["费用", "费用完整"]:["已成交", "剩余", "状态"]), fill?"成交时间（东八区）":"委托时间（东八区）"]), "待核验原因", "采集时间（东八区）", "原生记录"];
    const rows=q.facts.items.filter(r=>filter!=="unresolved" || r.quality?.state==="unresolved").map(r=>{
      const v=r.values||{}, f=v.futures||{}, s=f.scope||{}, ids=v.native_ids||{};
      const row=[cell(r.source_index+1),cell(r.quality?.state, r.quality?.state==="mapped"?"已映射":"待核验"),cell(r.quality?.association, {verified:"已关联",unassociated:"待关联",not_applicable:"不适用"}[r.quality?.association]||text(r.quality?.association))];
      if(asset)row.push(cell(s.account_id),cell(s.currency_id),cell(s.biz_type,s.biz_type==null?"未知":s.biz_type),
        ...["balance","available","curr_margin","frozen_margin","frozen_cash","frozen_commission","commission","position_profit","close_profit","deposit","withdraw"].map(k=>cell(f[k])),cell(f.scope_verified,f.scope_verified===true?"已确认":f.scope_verified===false?"未核验":"--"));
      else row.push(cell(v.symbol),cell(v.exchange),cell(ids.order_sys_id),cell(ids.order_ref),...(fill?[cell(ids.trade_id)]:[]),
        cell(v.trade_side,{B:"买入",S:"卖出"}[v.trade_side]||text(v.trade_side)),cell(v.offset_type,{O:"开仓",C:"平仓",CT:"平今",CY:"平昨"}[v.offset_type]||text(v.offset_type)),
        cell(fill?v.price:v.limit_price),cell(fill?v.qty:v.order_qty),...(fill?[cell(v.fee),cell(v.fee_complete,v.fee_complete===true?"完整":v.fee_complete===false?"未完整":"--")]:[cell(v.cum_filled_qty),cell(v.leaves_qty),cell(v.gateway_status,{working:"已报",cancelled:"已撤单",filled:"全部成交",partially_filled:"部分成交",rejected:"已拒绝"}[v.gateway_status]||text(v.gateway_status))]),
        cell(fill?v.matched_at:v.submitted_at,date(fill?v.matched_at:v.submitted_at)));
      const issues=r.quality?.issues||[];
      row.push({...cell(issues.join(" / "),issues.map(x=>factIssues[x]||x).join(" / ")||"--"),issue:true},cell(r.native?.collected_at,date(r.native?.collected_at)),cell(""));
      row.fact=r;
      return row;
    });
    return {columns,rows};
  }
  const displayable = (q) => Boolean(q && (q.reviewed && q.state === "ready" || q.local_event_view && ["order.list.query","fill.list.query"].includes(action) || (q.response_persisted || action === "account.positions.query") && q.response_validated && q.state === "response_ready"));
  function tableData(q) {
    if (!displayable(q)) return {columns:[], rows:[]};
    if (action === "account.positions.query") return {
      columns:["合约", "交易所", "多空", "今昨仓", "投保", "投资单元", "持仓（手）", "今仓", "昨仓", "多头冻结", "空头冻结", "开仓成本", "持仓成本", "占用保证金", "采样时间（东八区）"],
      rows:(q.positions || []).map((r) => { const f=r.futures; return [cell(r.symbol),cell(r.exchange),cell(f.posi_direction, {"2":"多头","3":"空头"}[f.posi_direction] || f.posi_direction),cell(f.position_date,{"1":"今仓","2":"昨仓"}[f.position_date] || f.position_date),cell(f.hedge_flag),cell(f.invest_unit_id),...["position","today_position","yd_position","long_frozen","short_frozen","open_cost","position_cost","use_margin"].map(k=>cell(f[k],number(f[k]))),cell(r.captured_at,date(r.captured_at))]; })
    };
    if (action === "account.asset.query") return {
      columns:["柜台资金账户", "币种", "业务范围", "权益 Balance", "可用", "保证金", "冻结保证金", "冻结资金", "冻结手续费", "手续费", "持仓盈亏", "平仓盈亏", "入金", "出金", "范围确认", "采样时间（东八区）"],
      rows:(q.assets || []).map(r=>{const f=r.futures;return [cell(f.scope.account_id),cell(f.scope.currency_id),cell(f.scope.biz_type),...["balance","available","curr_margin","frozen_margin","frozen_cash","frozen_commission","commission","position_profit","close_profit","deposit","withdraw"].map(k=>cell(f[k],number(f[k]))),cell(f.scope_verified,f.scope_verified?"已确认":"未核验"),cell(r.captured_at,date(r.captured_at))];})
    };
    const fill=action === "fill.list.query";
    return {columns:[fill?"成交编号":"委托编号","柜台委托号","合约","交易所","买卖","开平","价格","数量",fill?"费用":"已成交",fill?"成交时间（东八区）":"委托时间（东八区）",fill?"费用完整":"状态",...(!fill?["柜台错误码","柜台错误原文"]:[])],rows:(fill?q.fills||[]:q.orders||[]).map(r=>[cell(fill?r.fill_id:r.gateway_order_id),cell(r.native_ids?.order_sys_id),cell(r.symbol),cell(r.exchange),cell(r.trade_side,{B:"买入",S:"卖出"}[r.trade_side]||r.trade_side),cell(r.offset_type,{O:"开仓",C:"平仓",T:"平今",Y:"平昨"}[r.offset_type]||r.offset_type),cell(Number(fill?r.price:r.limit_price),number(fill?r.price:r.limit_price)),cell(fill?r.qty:r.order_qty),cell(fill?r.fee:r.cum_filled_qty),cell(fill?r.matched_at:r.submitted_at,date(fill?r.matched_at:r.submitted_at)),cell(fill?r.fee_complete:r.gateway_status,fill?text(r.fee_complete):({working:"已报",cancelled:"已撤单",filled:"全部成交",partially_filled:"部分成交",rejected:"已拒绝"}[r.gateway_status]||r.gateway_status)),...(!fill?[cell(r.reject_code),{...cell(r.reject_message),issue:true}]:[])])};
  }
  function orderObservation(a, q) {
    const fill=action==="fill.list.query", property=fill?"fills":"orders";
    const local=localRows(a);
    if(!local.length)return q;
    const complete=q && (q.reviewed && q.state==="ready" || q.response_persisted && q.response_validated && q.state==="response_ready");
    const key=r=>[r.trade_date,fill?r.fill_id:r.gateway_order_id].join(":");
    const merged=new Map((complete?q[property]||[]:[]).map(r=>[key(r),r]));
    for(const row of local)merged.set(key(row),row);
    return {...q,[property]:[...merged.values()],local_event_view:true};
  }
  function localRows(a) {
    const rows=action==="order.list.query"?a?.local_orders:action==="fill.list.query"?a?.local_fills:null;
    return Array.isArray(rows)?rows:[];
  }
  function localViewAvailable(a) {
    return localRows(a).length>0;
  }
  function systemOrderKey(a, row) {
    if(!a?.account_id || row?.account_id!==a.account_id || !row.trade_date || !row.gateway_order_id)return null;
    return JSON.stringify([row.account_id,row.trade_date,row.gateway_order_id]);
  }
  function filterSystemOrders(a, rows) {
    // local_orders is backed by Relay's published submit commands and verified events.
    const local=new Set((a?.local_order_error?[]:a?.local_orders||[]).map(r=>systemOrderKey(a,r)).filter(Boolean));
    return rows.filter(row=>{
      const key=systemOrderKey(a,row.fact?row.fact.values:row.cancelTarget);
      return key!==null && local.has(key);
    });
  }
  function sortRows(rows, column, asc) {
    rows.sort((a,b)=>{
      if(column===-1) return (Date.parse(b.observedAt)||0)-(Date.parse(a.observedAt)||0) || text(a[0]?.raw).localeCompare(text(b[0]?.raw));
      const x=a[column]?.raw,y=b[column]?.raw,numeric=/^-?\d+(\.\d+)?$/;
      const delta=numeric.test(text(x)) && numeric.test(text(y))?Number(x)-Number(y):text(x).localeCompare(text(y),"zh-CN",{numeric:true});
      return asc?delta:-delta;
    });
  }
  function renderBrokerRejection(a) {
    const row=loadError || a?.ledger_error ? null : (a?.local_orders||[])
      .filter(r=>r.account_id===a.account_id && r.gateway_status==="rejected")
      .slice().sort((x,y)=>(Date.parse(y.captured_at)||0)-(Date.parse(x.captured_at)||0))[0];
    const signature=JSON.stringify([a?.route,row?.trade_date,row?.gateway_order_id,row?.reject_code,row?.reject_message]);
    const error=row && window.RelayFuturesNotices?.brokerError?.(row,a);
    window.RelayFuturesNotices?.update("futuresBrokerRejection",signature+JSON.stringify(error),Boolean(row));
    if(!row)return;
    el("futuresBrokerRejectionTitle").textContent=`最近柜台拒单 · ${error?.codeLabel||"柜台错误码 "+text(row.reject_code)}`;
    el("futuresBrokerRejectionOrder").textContent=`账户 ${row.account_id} · ${row.symbol}.${row.exchange} · ${{B:"买入",S:"卖出"}[row.trade_side]||text(row.trade_side)}${{O:"开仓",C:"平仓",CT:"平今",CY:"平昨"}[row.offset_type]||text(row.offset_type)} · ${row.order_qty} 手 × ${text(row.limit_price)} · 已拒绝`;
    el("futuresBrokerRejectionMessage").textContent=(error?.message || row.reject_message || "柜台未提供错误原文")+(error?.nativeMessage && error.nativeMessage!==error.message ? " · "+error.nativeMessage : "");
    el("futuresBrokerRejectionSource").textContent=error?.source || "标准拒单字段";
    el("futuresBrokerRejectionIdentity").textContent=`交易日 ${text(row.trade_date)} · 回报 ${date(row.captured_at)}（东八区） · OrderRef ${text(row.native_ids?.order_ref)} · SysID ${text(row.native_ids?.order_sys_id)} · ${row.gateway_order_id}`;
  }
  function render() {
    const a=accounts.find(a=>a.account_id===selected);
    window.RelayFuturesMonitor?.update(a,loadError);
    window.RelayFuturesTradingControl?.update(a,loadError);
    window.RelayFuturesExecution?.update(accounts,selected,loadError);
    renderBrokerRejection(a);
    const q=a && a.queries.find(q=>q.action===action);
    const hb=a && a.heartbeat;
    el("futuresAccountTitle").textContent=a?`${a.alias || a.account_id} · ${a.account_id}`:"期货账户";
    el("futuresConnection").textContent=loadError?"页面读取失败":a?(connections[a.connection_state] || a.connection_state):"未配置期货账户";
    el("futuresHeartbeatTime").textContent=`心跳：${date(hb && hb.produced_at)}（东八区）`;
    el("futuresRouteIdentity").textContent=a?`${a.route.broker_id} / ${a.route.gateway_id}${a.connection_error?" · "+a.connection_error:""}`:"";
    const permissionText=(p,label)=>{
      const fresh=p && Date.parse(p.valid_until)>Date.now() && !loadError;
      return `${label} 报单：${fresh && p.submit_enabled?"已授权":"关闭"} · 撤单：${fresh && p.cancel_enabled?"已授权":"关闭"}`;
    };
    const markets=a?.execution?.markets;
    el("futuresExecutionPermission").textContent=Array.isArray(markets)
      ? markets.map(p=>permissionText(p,`TEST ${p.exchange}`)).join("；")
      : permissionText(a?.execution,"TEST");
    for (const b of el("futuresQueryTabs").querySelectorAll("button")) {
      const query=a && a.queries.find(q=>q.action===b.dataset.futuresQuery);
      b.setAttribute("aria-selected", String(b.dataset.futuresQuery===action));
      const n=b.dataset.futuresQuery==="order.list.query"?a?.local_orders?.length:b.dataset.futuresQuery==="fill.list.query"?a?.local_fills?.length:0;
      b.textContent=names[b.dataset.futuresQuery]+(n?` · ${n} 实时`:factsDisplayable(query)?` · ${query.row_count} 查询`:query && query.row_count!==null && query.row_count!==undefined?` · ${query.row_count}`:query && query.state==="failed"?" · 失败":"");
    }
    const logView=action==="logs",commandView=action==="commands"||logView;
    el("futuresOrderFilter").hidden=action!=="order.list.query";
    el("futuresOnlySystemOrders").checked=onlySystemOrders;
    for(const id of ["futuresQueryStatus","futuresQueryWrap","futuresQueryPager","futuresQuerySource"])el(id).hidden=commandView;
    const factsAvailable=!loadError && !a?.ledger_error && factsDisplayable(q);
    const splitView=factsAvailable && localViewAvailable(a);
    const factMode=factsAvailable && (!splitView || queryView==="facts");
    el("terminalShell").classList.toggle("has-query-facts",!commandView && factMode);
    el("futuresQueryView").hidden=commandView || !splitView;
    for(const b of el("futuresQueryView").querySelectorAll("button"))b.setAttribute("aria-pressed",String(b.dataset.queryView===queryView));
    el("futuresFactsToolbar").hidden=commandView || !factMode;
    if(factMode){
      const c=q.facts.coverage;
      el("futuresFactsCoverage").textContent=`原生 ${c.raw_rows} · 收齐 ${c.observed_rows} · 已映射 ${c.mapped_rows} · 待核验 ${c.unresolved_rows}`;
      el("futuresFactsPersistence").textContent=q.response_persisted?"结果已持久化":"原文已收 · 结果待持久化";
      el("futuresFactsFilter").value=factFilter;
    }
    window.RelayFuturesCommandHistory?.update(a,action==="commands");
    window.RelayFuturesLogs?.update(a,logView);
    if(commandView)return;
    const status=el("futuresQueryStatus");
    status.dataset.failed=String(Boolean(loadError || a && a.ledger_error || q && ["failed","invalid"].includes(q.state)));
    status.textContent=loadError || a && a.ledger_error || (q?[states[q.state]||q.state,q.code!=="OK"?q.code:"",q.message,q.produced_at?`回报 ${date(q.produced_at)}`:"",q.trade_date?`交易日 ${q.trade_date}`:"",q.message_id && (!hb || hb.counter_session_id!==q.counter_session_id || !["read_only","assessment","execution"].includes(a.connection_state))?"历史会话采样":""].filter(Boolean).join(" · "):"尚无查询结果");
    if(q?.state==="facts_ready" && !factsAvailable && !loadError && !a?.ledger_error){status.textContent="查询事实不可展示 · 完整性或隔离标记未通过";status.dataset.failed="true";}
    if(localViewAvailable(a) && !factMode)status.textContent=`实时${action==="fill.list.query"?"成交":"委托"}回报 · ${localRows(a).length} 笔`;
    if(["order.list.query","fill.list.query"].includes(action) && a?.local_order_error)status.textContent += ` · ${a.local_order_error}`;
    const observation=orderObservation(a,q);
    const data=loadError || a && a.ledger_error?{columns:[],rows:[]}:factMode?factTableData(q,factFilter):tableData(observation);
    if(action==="order.list.query" && !factMode && data.columns.length){
      data.columns.push("原始 StatusMsg / ErrorMsg");
      data.rows.forEach((row,i)=>{row.push({...cell(window.RelayFuturesNotices?.brokerError?.(observation.orders[i],a)?.nativeMessage),issue:true});});
      data.columns.push("操作");
      data.rows.forEach((row,i)=>{row.cancelTarget=observation.orders[i];row.push(cell(""));});
    }
    if(!factMode && ["order.list.query","fill.list.query"].includes(action)) {
      const originals=action==="order.list.query"?observation?.orders:observation?.fills;
      data.rows.forEach((row,i)=>{row.observedAt=originals?.[i]?.captured_at;});
    }
    const totalRows=data.rows.length;
    const orderFilterActive=action==="order.list.query" && onlySystemOrders;
    if(orderFilterActive)data.rows=filterSystemOrders(a,data.rows);
    const hiddenOrders=totalRows-data.rows.length;
    el("futuresOrderFilterCount").textContent=loadError || a?.ledger_error?"读取失败":orderFilterActive
      ? `本系统 ${data.rows.length} 条 · 已隐藏 ${hiddenOrders} 条外部或未关联记录`
      : `当前视图全部 ${totalRows} 条`;
    sortRows(data.rows,sort,ascending);
    const pages=Math.max(1,Math.ceil(data.rows.length/size));page=Math.min(page,pages-1);
    const empty=loadError || a?.ledger_error?"查询读取失败，不代表空仓":orderFilterActive && hiddenOrders>0?"当前筛选无本系统委托，外部或未关联记录已隐藏":factMode?(factFilter==="unresolved"?"本次查询无待核验记录":"完整查询事实：0 条记录"):displayable(q)?"完整查询：0 条记录":q && q.state==="failed"?"持仓或查询读取失败，不代表空仓":q && q.state==="collecting"?"查询尚未完整，不代表空仓":"尚无完整可展示的查询快照，不代表空仓";
    const visible=data.rows.slice(page*size,(page+1)*size);
    for(const row of visible)if(row.cancelTarget)row.cancelAction=window.RelayFuturesExecution?.cancelAction?.(row.cancelTarget)||{enabled:false,label:"撤单",title:"撤单不可用"};
    const factsMessage=factMode?JSON.stringify([selected,q.gateway_id,q.message_id]):"";
    const tableSignature=JSON.stringify([selected,a?.route,action,queryView,factFilter,onlySystemOrders,sort,ascending,page,factsMessage,data.columns,empty,visible.map(row=>[row,row.fact,row.cancelTarget,row.cancelAction])]);
    if(tableSignature!==renderedTable){
      renderedTable=tableSignature;
      el("futuresQueryTable").querySelector("thead").innerHTML=`<tr>${data.columns.map((c,i)=>`<th><button type="button" data-sort="${i}" title="排序">${escape(c)}${i===sort?(ascending?" ↑":" ↓"):""}</button></th>`).join("")}</tr>`;
      const openFacts=new Set(factsMessage && factsMessage===renderedFactsMessage?Array.from(el("futuresQueryTable").querySelectorAll("details[data-fact-id][open]"),d=>d.dataset.factId):[]);
      renderedFactsMessage=factsMessage;
      el("futuresQueryTable").querySelector("tbody").innerHTML=visible.map((row,i)=>`<tr>${row.map((c,j)=>row.fact && j===row.length-1?`<td><details class="futures-fact-source" data-fact-id="${escape(row.fact.observation_id)}"${openFacts.has(row.fact.observation_id)?" open":""}><summary title="查询观测原文与命名原生字段">原文</summary><pre>${escape(JSON.stringify(row.fact,null,2))}</pre></details></td>`:row.cancelTarget && j===row.length-1?`<td><button type="button" data-futures-cancel="${i}" ${row.cancelAction.enabled?"":"disabled"} title="${escape(row.cancelAction.title)}">${escape(row.cancelAction.label)}</button></td>`:`<td${c.issue?' class="futures-fact-issues"':""} title="${escape(c.raw)}">${escape(c.display)}</td>`).join("")}</tr>`).join("")||`<tr><td class="empty-state" colspan="${data.columns.length||1}">${empty}</td></tr>`;
      for(const button of el("futuresQueryTable").querySelectorAll("button[data-futures-cancel]"))button.addEventListener("click",()=>window.RelayFuturesExecution?.cancel(visible[Number(button.dataset.futuresCancel)].cancelTarget));
    }
    el("futuresQueryCount").textContent=factMode?`${data.rows.length} / ${q.facts.items.length} 条 · 每页 ${size} 条`:orderFilterActive && totalRows>0?`${data.rows.length} / ${totalRows} 条 · 每页 ${size} 条`:data.rows.length?`${data.rows.length} 条 · 每页 ${size} 条`:!loadError && !a?.ledger_error && displayable(q) && q.row_count===0?"0 条":"--";
    el("futuresQueryPage").textContent=`${page+1} / ${pages}`;
    el("futuresQueryPrev").disabled=page===0;el("futuresQueryNext").disabled=page+1>=pages;
    el("futuresQueryAudit").textContent=q?JSON.stringify({message_id:q.message_id,gateway_id:q.gateway_id,counter_session_id:q.counter_session_id,trade_date:q.trade_date,requested_at:q.requested_at,produced_at:q.produced_at,reviewed:q.reviewed,response_validated:q.response_validated,response_persisted:q.response_persisted,business_published:q.business_published,...(q.facts?{facts:{...q.facts,items:undefined}}:{})},null,2):"--";
  }
  async function load() {
    if(loading)return;loading=true;el("futuresAccountRefresh").disabled=true;
    try {
      const res=await fetch((document.body?.dataset?.terminalPrefix||"")+"/v1/futures/terminal",{cache:"no-store",signal:AbortSignal.timeout(10000)});
      if(!res.ok || !res.headers.get("content-type")?.includes("application/json"))throw new Error(`读取失败 HTTP ${res.status}`);
      const body=await res.json();if(!body.ok || !Array.isArray(body.data?.accounts))throw new Error("期货查询视图不可用");
      accounts=body.data.accounts;loadError="";
      if(!accounts.some(a=>a.account_id===selected))selected=accounts[0]?.account_id||"";
      const options=accounts.map(a=>`<option value="${escape(a.account_id)}" title="${escape(a.alias)}">${escape(a.account_id)}</option>`).join("")||"<option>未配置期货账户</option>";
      if(picker.innerHTML!==options)picker.innerHTML=options;
      picker.value=selected;picker.disabled=!accounts.length;
      el("futuresAccountEntry").hidden=!accounts.length;
      if(accounts.length)el("futuresAccountEntry").textContent=`${accounts[0].alias||"期货"} · ${accounts[0].account_id} · TEST`;
    }catch(err){loadError=err.message;}finally{loading=false;el("futuresAccountRefresh").disabled=false;render();}
  }
  el("futuresAccountEntry").addEventListener("click",()=>window.dispatchEvent(new CustomEvent("relay-futures-account-open")));
  picker.addEventListener("change",()=>{selected=picker.value;page=sort=0;ascending=true;queryView="local";factFilter="all";render();});
  el("futuresQueryTabs").addEventListener("click",e=>{const b=e.target.closest("button[data-futures-query]");if(!b)return;action=b.dataset.futuresQuery;page=0;sort=["order.list.query","fill.list.query"].includes(action)?-1:0;ascending=true;queryView="local";factFilter="all";render();});
  el("futuresQueryView").addEventListener("click",e=>{const b=e.target.closest("button[data-query-view]");if(!b)return;queryView=b.dataset.queryView;page=sort=0;ascending=true;render();});
  el("futuresFactsFilter").addEventListener("change",()=>{factFilter=el("futuresFactsFilter").value;page=0;render();});
  el("futuresOnlySystemOrders").addEventListener("change",()=>{
    onlySystemOrders=el("futuresOnlySystemOrders").checked;page=0;
    try { window.localStorage.setItem(orderFilterStorageKey,String(onlySystemOrders)); } catch {}
    render();
  });
  el("futuresQueryTable").addEventListener("click",e=>{const b=e.target.closest("button[data-sort]");if(!b)return;const next=Number(b.dataset.sort);ascending=sort===next?!ascending:true;sort=next;render();});
  el("futuresQueryPrev").addEventListener("click",()=>{page=Math.max(0,page-1);render();});
  el("futuresQueryNext").addEventListener("click",()=>{page++;render();});
  el("futuresAccountRefresh").addEventListener("click",()=>{load();if(action==="commands")window.RelayFuturesCommandHistory?.refresh();});
  window.addEventListener("relay-futures-refresh",load);
  load();
  const refreshMs=document.body?.dataset?.futuresTestTrading === "true" ? 2000 : 5000;
  window.setInterval(()=>{if(!document.hidden && el("terminalShell").classList.contains("market-futures"))load();},refreshMs);
})();
