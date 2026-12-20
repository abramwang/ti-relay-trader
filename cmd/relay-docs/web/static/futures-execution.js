(() => {
  "use strict";
  const storageKey = "relay.futures.test.commands.v1";
  const panel = document.getElementById("futuresExecutionRecords");
  if (!panel) return;
  let accounts = [], selected = "", unavailable = true, storageError = "", records = [], busy = false;
  let checking = false;
  const checkedAt = new Map();
  const checkAttempts = new Map();
  let renderedSignature = "";
  const positionTestControl=document.getElementById("futuresPositionTestControl");
  const positionTest=document.getElementById("futuresPositionTest");
  let positionTestKey="";
  function positionTestAllowed(a,intent) {
    return a?.route?.env==="test" && a.route.broker_id==="ctp_1022" && a.route.account_id==="600102001" && a.route.gateway_id==="600102001" &&
      intent?.account_id==="600102001" && intent.security_id?.endsWith(".DCE") && intent.offset_type==="C" &&
      a.execution?.price_source==="manual_test_limit.v1" && marketPermission(a,"DCE")?.manual_test===true;
  }
  const publicationReasons = {prepublication_gate_closed:"发送前就绪校验未通过，未发送柜台",atomic_gate_changed:"发送时状态已变化，未发送柜台",operator_verified_no_publish_attempt:"已核对未发出，未发送柜台",unregistered_request_closed:"已核对未登记并关闭原请求 · 未发送柜台"};
  const states = {sending:"发送中", unknown:"结果未知 · 待核对", registered:"已登记 · 尚未确认发送", attempted:"发送结果未知", published:"命令已发出", not_published:"未发出", rejected:"请求被拒绝"};
  const orderStates = {accepted:"柜台已受理",working:"柜台已报",partially_filled:"部分成交",filled:"全部成交",cancelled:"已撤单",rejected:"柜台拒单"};
  const routeKey = a => JSON.stringify(a.route);
  const account = () => accounts.find(a => a.account_id === selected);
  function save() {
    if (storageError) return false;
    try { sessionStorage.setItem(storageKey, JSON.stringify(records)); return true; }
    catch (_) { storageError = "请求记录保存失败 · 禁止新报撤"; return false; }
  }
  try {
    records = JSON.parse(sessionStorage.getItem(storageKey) || "[]");
    if (!Array.isArray(records) || records.length > 100 || records.some(r => !r || !["submit","cancel"].includes(r.kind) || !r.body || typeof r.body.idempotency_key !== "string" || typeof r.route !== "string" || typeof r.account !== "string" || (r.kind === "submit" && (!r.body.order || r.body.order.account_id !== r.account)) || (r.kind === "cancel" && r.body.account_id !== r.account))) throw new Error();
    records.forEach(r=>{if(r.state==="sending")r.state="unknown";});
  } catch (_) { records = []; storageError = "请求记录无法读取 · 禁止新报撤"; }
  function activeRecords(a) { return a ? records.filter(r => r.account === a.account_id && r.route === routeKey(a)) : []; }
  function observed(r, a) {
    const id = r.kind === "cancel" ? r.body.gateway_order_id : r.result?.gateway_order_id;
    const day = r.kind === "cancel" ? r.body.trade_date : r.body.order.trade_date;
    return (a?.local_orders || []).find(o => o.gateway_order_id === id && o.trade_date === day);
  }
  function marketPermission(a, exchange) {
    const p = a?.execution;
    if (Array.isArray(p?.markets)) return p.markets.find(m => m.exchange === exchange);
    if (exchange === "CFFEX") return p?.cffex;
    return exchange === "SHFE" ? p : null;
  }
  function permission(a, kind, exchange) {
    if(kind==="submit"&&(a?.execution?.trading_control?.paused||window.RelayFuturesTradingControl?.blocked(a)))return false;
    if (storageError || unavailable || !window.crypto?.getRandomValues || !a || a.route?.env !== "test" || a.connection_error || a.ledger_error || a.local_order_error) return false;
    const p = marketPermission(a, exchange);
    const priceAllowed = a.execution?.price_source === "meridian_futures_snapshot.v1" || p?.manual_test === true && a.execution?.price_source === "manual_test_limit.v1";
    return Boolean(p && Date.parse(p.valid_until) > Date.now() && p[kind + "_enabled"] === true && (kind !== "submit" || priceAllowed));
  }
  function allowedIntent(a, intent, exchange) {
    const p = marketPermission(a, exchange);
    if (!p || !["B","S"].includes(intent.trade_side) || intent.hedge_type !== "speculation" || !Number.isSafeInteger(intent.qty) || intent.qty <= 0) return false;
    if (Array.isArray(a.execution.markets)) return intent.qty <= p.max_order_qty && (intent.offset_type === "O" || intent.offset_type === "C" && p.close_model === "combined");
    if (exchange === "CFFEX") return intent.qty <= p.max_order_qty && ["O","C"].includes(intent.offset_type) && p.products?.includes(intent.security_id.match(/^([A-Z]+)\d{4}\.CFFEX$/)?.[1]);
    return intent.trade_side === "B" && intent.offset_type === "O" && intent.qty === 1;
  }
  function unavailableReason(a, exchange) {
    if(a?.execution?.trading_control?.paused||window.RelayFuturesTradingControl?.blocked(a))return "已暂停新报单或交易控制待核对 · 撤单与查询不受影响";
    if (unavailable || !a || a.connection_error) return "TEST 终端连接不可用";
    if (a.ledger_error || a.local_order_error) return "TEST 订单账本读取失败";
    if (a.execution?.reason === "relay_capture_unavailable") {
      const state = a.capture?.state;
      return state === "stopped" ? "TEST 回报收件已停止 · 暂停报单" : state === "starting" ? "TEST 回报收件正在恢复 · 暂停报单" : "TEST 回报收件未就绪 · 暂停报单";
    }
    if (a.execution?.submit_authorized === false) return "TEST 报单权限未开放";
    if (a.heartbeat?.broker_ready === false) return "TEST 柜台尚未登录";
    if (a.heartbeat?.settlement_confirmed === false) return "TEST 当日结算未确认";
    if (!exchange) return "请选择期货合约";
    return "TEST 报单状态未就绪或已过期";
  }
  function unresolved(a) {
    return activeRecords(a).some(r => r.kind === "submit" && !["rejected","not_published"].includes(r.state) && !observed(r,a));
  }
  function sync(intent) {
    const a = account();
    const testAllowed=positionTestAllowed(a,intent);
    const testKey=testAllowed ? [intent.account_id,intent.security_id,intent.trade_side,intent.trade_date].join("/") : "";
    if(positionTest && testKey!==positionTestKey)positionTest.checked=false;
    positionTestKey=testKey;
    if(positionTestControl)positionTestControl.hidden=!testAllowed;
    const exchange = intent?.security_id?.split(".")[1];
    const valid = intent && intent.account_id === selected && /^\d{8}$/.test(intent.trade_date) && intent.trade_date === a?.execution?.trade_date && /^[A-Z][A-Z0-9]{0,79}\.[A-Z][A-Z0-9]{0,7}$/.test(intent.security_id) && allowedIntent(a,intent,exchange) && /^\d+(?:\.\d+)?$/.test(intent.price) && /[1-9]/.test(intent.price);
    const enabled = !busy && records.length < 100 && permission(a,"submit",exchange) && valid && !unresolved(a);
    let label = enabled ? "TEST 报单" : "期货报单不可用";
    let reason = storageError || (unresolved(a) ? "上一笔报单待核对" : !permission(a,"submit",exchange) ? unavailableReason(a,exchange) : !valid ? "请填写有效的合约、价格、手数和开平" : busy ? "请求处理中" : records.length >= 100 ? "请求记录已满 · 待核对" : a.execution.price_source === "manual_test_limit.v1" ? "TEST · 人工限价 · 柜台受理" : "TEST · Meridian 定价");
    if (!enabled && !storageError && !unavailable && a && !a.connection_error && !a.ledger_error && !a.local_order_error) {
      if (unresolved(a)) label = "上一笔待核对";
      else if (!exchange) { label = "请选择合约"; reason = "尚未选择期货合约"; }
      else if (permission(a,"submit",exchange) && !valid) {
        if (!/^\d{8}$/.test(intent.trade_date) || intent.trade_date !== a.execution.trade_date) {
          label = "交易日待核对"; reason = "委托交易日缺失或与柜台不一致";
        } else if (!Number.isSafeInteger(intent.qty) || intent.qty <= 0) {
          label = "请填写手数"; reason = "委托手数须为正整数";
        } else if (intent.qty > marketPermission(a,exchange)?.max_order_qty) {
          label = "手数超出上限"; reason = `当前TEST每单最多 ${marketPermission(a,exchange).max_order_qty} 手`;
        } else if (!/^\d+(?:\.\d+)?$/.test(intent.price) || !/[1-9]/.test(intent.price)) {
          label = "请填写价格"; reason = a.execution.price_source === "manual_test_limit.v1" ? "TEST 人工限价 · 委托价格尚未填写或无效" : "委托价格尚未填写或无效";
        } else { label = "委托参数待核对"; }
      } else if (busy) label = "请求处理中";
    }
    return {enabled,reason,label,repetitionWarning:valid ? window.RelayFuturesMonitor?.closeWarning(a,intent)||"" : ""};
  }
  function canCancel(row) {
    const a=account();
    return Boolean(!busy && records.length < 100 && permission(a,"cancel",row?.exchange) && row && row.account_id === selected && row.trade_date === a.execution.trade_date && /^relay-web-order-/.test(row.gateway_order_id) && row.counter_session_id === a.heartbeat?.counter_session_id && ["accepted","working"].includes(row.gateway_status) && row.leaves_qty > 0 && (a.local_orders || []).some(o => o.gateway_order_id === row.gateway_order_id && o.trade_date === row.trade_date) && !activeRecords(a).some(r => r.kind === "cancel" && r.body.gateway_order_id === row.gateway_order_id && r.body.trade_date === row.trade_date));
  }
  function repeatedCancel(row) {
    const a=account();
    if(!a || a.route?.env!=="test" || row?.account_id!==selected || row.trade_date!==a.execution?.trade_date ||
      !(a.local_orders||[]).some(o=>o.gateway_order_id===row.gateway_order_id && o.trade_date===row.trade_date))return false;
    return activeRecords(a).some(r=>r.kind==="cancel" && r.body.gateway_order_id===row.gateway_order_id && r.body.trade_date===row.trade_date) ||
      Boolean(window.RelayFuturesMonitor?.targetCancels?.(a,row)?.length);
  }
  function cancelAction(row) {
    const repeated=repeatedCancel(row);
    return {enabled:repeated || canCancel(row),label:repeated?"重复撤单检查":"撤单",title:repeated?"原撤单请求已存在；再次操作仅提示并拦截，不发送柜台":"撤销本地 TEST 委托"};
  }
  function notify() { window.dispatchEvent(new CustomEvent("relay-futures-execution-change")); }
  async function api(path, options = {}) {
    const response = await fetch((document.body?.dataset?.terminalPrefix||"")+path, {cache:"no-store",signal:AbortSignal.timeout(10000),...options});
    if (!response.headers.get("content-type")?.includes("application/json")) throw new Error("响应不是 JSON · 结果待核对");
    const body = await response.json();
    if (!response.ok || !body.ok) {
      const detail=body.error?.detail;
      const tickRejected=response.status===400 && body.error?.code==="BAD_REQUEST" && detail?.reason==="price_off_tick" && detail.command_published===false &&
        typeof detail.price==="string" && typeof detail.price_tick==="string" && /^\d+(?:\.\d+)?$/.test(detail.price) && /^\d+(?:\.\d+)?$/.test(detail.price_tick);
      const error = new Error(tickRejected ? `报单失败：价格 ${detail.price} 不符合最小变动价位 ${detail.price_tick}，须为其整数倍；Relay 已拒绝，未发送柜台` : body.error?.message || `HTTP ${response.status}`);
      error.definitive = response.status === 400 || response.status===409&&["trading_paused","traffic_blocked"].includes(detail?.reason)&&detail.command_published===false;
      error.requestMissing = response.status === 404 && body.error?.code === "NOT_FOUND" && body.error?.message === "futures order request not found";
      throw error;
    }
    return body.data;
  }
  function accept(r, data) {
    if (data?.request_closed === true) {
      const p=data.publication, original=r.body.order;
      if(r.kind!=="submit" || r.result && !r.result.request_closed || data.idempotency_key!==r.body.idempotency_key ||
        data.message_id!=="" || data.gateway_order_id!=="" || data.client_order_id!=="" || data.broker_state_known!==false || data.retry_safe!==false ||
        p?.command_id!==0 || p.state!=="not_published" || p.command_published!==false || p.broker_accepted!==false || p.stream_id || p.observed_stream_id || p.reason!=="unregistered_request_closed" ||
        !data.order || !Object.keys(original).every(k=>data.order[k]===original[k]))throw new Error("未登记请求核对结果不匹配 · 待核对");
      r.result=data;r.state="not_published";r.error=publicationReasons[p.reason];return;
    }
    if (!data || data.idempotency_key !== r.body.idempotency_key || !data.message_id || data.broker_state_known !== false || data.retry_safe !== false || !Number.isSafeInteger(data.publication?.command_id) || data.publication.command_id <= 0 || !["registered","attempted","published","not_published"].includes(data.publication.state)) throw new Error("命令响应不匹配 · 待核对");
    const published = {registered:null,attempted:null,published:true,not_published:false}[data.publication.state];
    if (data.publication.command_published !== published || data.publication.broker_accepted === true) throw new Error("发布状态冲突 · 待核对");
    if (r.result && (r.result.message_id !== data.message_id || r.result.gateway_order_id !== data.gateway_order_id || r.result.cancel_id !== data.cancel_id || r.result.publication.command_id !== data.publication.command_id || (["published","not_published"].includes(r.result.publication.state) && r.result.publication.state !== data.publication.state))) throw new Error("原命令身份或发布状态变化 · 待核对");
    const original = r.kind === "submit" ? r.body.order : r.body;
    const returned = r.kind === "submit" ? data.order : data;
    if (!returned || !Object.keys(original).every(k => returned[k] === original[k])) throw new Error("命令意图不匹配 · 待核对");
    if (r.kind === "submit" && !data.gateway_order_id || r.kind === "cancel" && !data.cancel_id) throw new Error("命令身份缺失 · 待核对");
    r.result = data; r.state = data.publication.state; r.error = data.publication.traffic_warning || publicationReasons[data.publication.reason] || data.publication.reason || "";
  }
  async function send(kind, body, a) {
    if (busy || !window.crypto?.getRandomValues) return;
    const bytes = new Uint8Array(16); window.crypto.getRandomValues(bytes);
    body.idempotency_key = "web-" + Array.from(bytes,b=>b.toString(16).padStart(2,"0")).join("");
    const r = {kind, body, account:a.account_id, route:routeKey(a), state:"sending", at:new Date().toISOString()};
    records.push(r);
    if (!save()) { render(); notify(); return; }
    busy=true; render(); notify();
    try { accept(r, await api(kind === "submit" ? "/v1/futures/orders" : "/v1/futures/cancels", {method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify(body)})); }
    catch (err) { r.state=err.definitive ? "rejected" : "unknown"; r.error=err.message; }
    finally { busy=false; save(); render(); notify(); window.dispatchEvent(new CustomEvent("relay-futures-refresh")); }
  }
  async function submit(intent) {
    if (!sync(intent).enabled) return;
    const a=account();
    const warning=window.RelayFuturesMonitor?.closeWarning(a,intent)||"";
    const test=positionTestAllowed(a,intent) && positionTest?.checked===true;
    if (!window.confirm(`TEST ${a.alias || a.account_id} (${a.account_id})\n${intent.security_id} ${intent.trade_side === "B" ? "买入" : "卖出"}${intent.offset_type === "O" ? "开仓" : "平仓"} · 投机\n${intent.price} × ${intent.qty} 手\n${test?"持仓不足测评：超量平仓送柜台校验；若实际成交将改变测试持仓。\n":""}${warning ? warning+"\n" : ""}确认发送？`)) return;
    if (!sync(intent).enabled || a !== account()) return;
    const body={order:{...intent}};
    if(test)body.test_insufficient_position=true;
    await send("submit", body, a);
    if(positionTest)positionTest.checked=false;
  }
  async function cancel(row) {
    if(repeatedCancel(row)) {
      window.RelayFuturesMonitor?.noteCancelBlocked?.(account(),row);
      return;
    }
    if (!canCancel(row)) return;
    const a=account();
    const warning=window.RelayFuturesMonitor?.cancelWarning?.(a,row)||"";
    if (!window.confirm(`TEST ${a.alias || a.account_id} (${a.account_id})\n撤销 ${row.symbol} · ${row.gateway_order_id}\n${row.trade_side==="B"?"买入":"卖出"} · 原委托 ${row.order_qty} 手 × ${row.limit_price}\n剩余 ${row.leaves_qty} 手${warning?"\n"+warning:""}\n确认撤单？`)) return;
    if (repeatedCancel(row) || !canCancel(row) || a !== account()) return;
    await send("cancel", {account_id:a.account_id,gateway_order_id:row.gateway_order_id,trade_date:row.trade_date}, a);
  }
  async function check(r) {
    if (busy || checking || !activeRecords(account()).includes(r)) return;
    checking=true;
    const key=r.body.idempotency_key;
    checkAttempts.set(key,(checkAttempts.get(key)||0)+1);
    checkedAt.set(key,Date.now()); render();
    try { accept(r, await api(`/v1/futures/${r.kind === "submit" ? "order" : "cancel"}-command?` + new URLSearchParams({account_id:r.account,idempotency_key:r.body.idempotency_key}))); }
    catch (err) {
      // A plain 404 cannot prove non-execution. Close the original absent key
      // under the server's registration lock; this endpoint cannot send orders.
      if(err.requestMissing && r.kind==="submit" && !r.result && ["unknown","registered","attempted"].includes(r.state)) {
        try { accept(r,await api("/v1/futures/order-command/reconcile",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify(r.body)})); }
        catch (failure) { r.error=failure.message+" · 不重发"; }
      } else r.error=err.message + " · 不重发";
    }
    finally { checkedAt.set(key,Date.now());checking=false; save(); render(); notify(); }
  }
  function render() {
    const a=account();
    const rows=activeRecords(a).slice().reverse().map(r=>{
      const o=observed(r,a);
      const actual=o ? (r.kind === "cancel" && o.gateway_status !== "cancelled" ? "原单：" : "") + (orderStates[o.gateway_status] || o.gateway_status) : ["registered","not_published"].includes(r.state)?"未取得柜台受理":"暂无柜台回报";
      const error=o && window.RelayFuturesNotices?.brokerError?.(o,a);
      const rejection=o?.gateway_status==="rejected" ? ` · ${r.kind==="cancel"?"原单：":""}${error?.text || `柜台错误码 ${o.reject_code ?? "--"} · ${o.reject_message || "未提供错误原文"}`}` : "";
      const intent=r.kind === "submit" ? r.body.order : r.body;
      const details=r.kind==="submit" ? ` · ${intent.trade_side==="B"?"买入":"卖出"}${{O:"开仓",C:"平仓",CT:"平今",CY:"平昨"}[intent.offset_type]||intent.offset_type} · ${intent.qty} 手 × ${intent.price}` : "";
      const at=Number.isFinite(Date.parse(r.at))?new Date(r.at).toLocaleString("zh-CN",{timeZone:"Asia/Shanghai",hour12:false}):"时间未知";
      return {r,text:`${at} · ${r.kind === "submit" ? "报单请求" : "撤单请求"} · ${intent.security_id || intent.gateway_order_id}${details} · ${states[r.state] || "待核对"} · ${actual}${rejection}${r.error ? " · "+r.error : ""}`};
    });
    const signature=JSON.stringify([selected,a?.route,storageError,busy,checking,rows.map(({r,text})=>[r.body.idempotency_key,text])]);
    if(signature===renderedSignature)return;
    renderedSignature=signature;
    panel.replaceChildren();
    if (storageError) { const p=document.createElement("p");p.textContent=storageError;panel.append(p); }
    for (const {r,text} of rows) {
      const line=document.createElement("div"); line.className="futures-command-record";
      const label=document.createElement("span");
      label.textContent=text;
      const key=document.createElement("small"); key.textContent=r.body.idempotency_key;
      const button=document.createElement("button");button.type="button";button.textContent="核对状态";button.disabled=busy||checking;button.addEventListener("click",()=>check(r));
      line.append(label,button,key);panel.append(line);
    }
    if (!panel.childNodes.length) { const p=document.createElement("p");p.textContent="暂无本页报撤记录";panel.append(p); }
  }
  window.RelayFuturesExecution = {
    sync,submit,cancel,canCancel,cancelAction,
    manualTradeDate(security) {
      const a=account(), p=marketPermission(a,security?.split(".")[1]);
      return a?.route?.env === "test" && p?.manual_test === true && a.execution.price_source === "manual_test_limit.v1" ? a.execution.trade_date : "";
    },
    offsets(exchange) {
      const a=account(), p=marketPermission(a,exchange);
      if (!Array.isArray(a?.execution?.markets)) return null;
      return p ? (p.close_model === "combined" ? ["O","C"] : ["O"]) : [];
    },
    update(accountsValue,selectedValue,failed) { accounts=accountsValue;selected=selectedValue;unavailable=Boolean(failed);render();notify(); },
  };
  window.setInterval(notify,1000);
  window.setInterval(()=>{
    if(document.hidden || unavailable || busy || checking)return;
    const a=account();
    // Published commands await broker events, not another publication lookup.
    const r=activeRecords(a).find(r=>{
      const key=r.body.idempotency_key, attempts=checkAttempts.get(key)||0;
      const delay=attempts===0?3000:attempts===1?10000:30000;
      const last=checkedAt.get(key) ?? Date.parse(r.at);
      return ["unknown","registered","attempted"].includes(r.state) && (!Number.isFinite(last) || Date.now()-last>=delay);
    });
    if(r)check(r);
  },1000);
  render();
})();
