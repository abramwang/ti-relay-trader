"use strict";
const $ = id => document.getElementById(id);
const text = (id, value) => { $(id).textContent = value; };
const clock = stamp => stamp ? new Date(stamp).toLocaleTimeString("zh-CN", {timeZone:"Asia/Shanghai", hour12:false}) : "--";
const direction = value => ({B:"买入",S:"卖出"}[value] || value);
const statusName = value => ({created:"已登记", accepted:"已受理", working:"已报", partially_filled:"部分成交",
  cancelled:"已撤", rejected:"被拒绝", filled:"全部成交", failed:"失败"}[value] || value);
let state, busy=false, view="orders", dirty=false, seq=0;

function notice(message, type="", results=[]) {
  $("notice").hidden=false;
  $("notice").className=type;
  text("message",message);
  $("results").replaceChildren(...results.map(row=>{
    const el=document.createElement("div");
    el.textContent=row.target+" · "+row.message;
    return el;
  }));
}
function buttons() {
  const offline=!state || Boolean(state.problem);
  for (const id of ["pause","balances","activity","save","check"]) $(id).disabled=!state || busy;
  const paused=state?.paused;
  const sell=$("ticket").elements.side.value==="S";
  $("submit").className=sell?"sell":"buy";
  text("submit",paused?"已暂停新报单":sell?"卖出下单":"买入下单");
  $("submit").disabled=busy || offline || paused || !state.gateway.submit;
  text("pause",paused?"恢复新报单":"暂停新报单");
  text("all","一键撤单 · "+(state?.targets?.length||0));
  $("all").disabled=busy || offline || !state.gateway.cancel || !state.key;
  for(const el of document.querySelectorAll("[data-cancel]")) el.disabled=busy || offline || !state.gateway.cancel;
}
function meter(id,n,limit,suffix="") {
  text(id,(n==null?"--":n+suffix)+" / "+limit+suffix);
  $(id).classList.toggle("hit",n!=null && Number(n)>=Number(limit));
}
function render() {
  const {gateway:h,limits:l,counts:c}=state;
  text("account",state.account);
  text("day",state.day+" · 上海");
  text("connection",h.broker?"交易连接成功":"交易连接未就绪");
  $("connection").classList.toggle("ready",h.broker);
  text("asof",h.session?"心跳 "+clock(h.at):"");
  text("session",h.session);
  text("issue",state.problem || [state.paused?"暂停中 · 仍可撤单和查询":!h.submit?"柜台暂不接受新报单":"",
    !h.cancel?"柜台暂不接受撤单":""].filter(Boolean).join(" · "));
  text("cash",state.asset?"可用资金 "+state.asset.cash_available.toLocaleString("zh-CN",{minimumFractionDigits:2})+" 元 · "+clock(state.asset.updated_at):"可用资金 待核实");
  text("totals",c?"报单 "+c.orders+" 笔　撤单 "+c.cancels+" 笔":"统计待核实");
  meter("dailyMeter",c?c.orders+c.cancels:null,l.daily);
  meter("secondMeter",c?.second,l.second);
  meter("ratioMeter",c?.orders?(c.cancels*100/c.orders).toFixed(2):null,(l.cancel_bp/100).toFixed(2),"%");
  const form=$("limits").elements;
  if (!dirty) {
    form.daily.value=l.daily;
    form.second.value=l.second;
    form.ratio.value=l.cancel_bp/100;
  }
  $("recent").replaceChildren(...state.logs.slice(-8).reverse().map(e=>{
    const row=document.createElement("div");
    for(const part of [clock(e.at),e.category,e.message]) {
      const col=document.createElement("span");
      col.textContent=part;
      if(e.category==="错误") col.className="warn";
      row.append(col);
    }
    return row;
  }));
  renderTable();
  buttons();
}
function renderTable() {
  const header=document.createElement("tr"), body=document.createDocumentFragment();
  function row(values,heading=false) {
    const r=heading?header:document.createElement("tr");
    for(const item of values){
      const cell=document.createElement(heading?"th":"td");
      if(item instanceof Node) cell.append(item);
      else {
        cell.textContent=item??"--";
        if(String(item).length>24) cell.className="long";
      }
      r.append(cell);
    }
    if(!heading) body.append(r);
  }
  if(view==="orders") {
    row(["操作","证券","方向","限价","委托","成交","剩余","柜台状态","错误码 / 信息","委托标识"],true);
    const allowed=new Set((state.targets||[]).map(o=>o.id));
    for(const o of state.orders||[]) {
      let button="--";
      if(allowed.has(o.gateway_order_id)){
        button=document.createElement("button");
        button.dataset.cancel=o.gateway_order_id;
        button.textContent="撤单";
      }
      row([button,o.symbol+"."+o.exchange,direction(o.trade_side),o.limit_price,o.order_qty,o.cum_filled_qty,o.leaves_qty,
        statusName(o.status),[o.reject_code,o.reject_message].filter(Boolean).join(" ")||"--",o.gateway_order_id]);
    }
  } else if(view==="cancels") {
    row(["回报时间","原委托","撤单状态","错误码","信息","撤单标识"],true);
    for(const a of state.cancels||[]) row([clock(a.occurred_at),a.gateway_order_id,statusName(a.status),a.code,a.message,a.attempt_id]);
  } else if(view==="positions") {
    row(["证券","名称","持仓","可卖","成本","更新时间"],true);
    for(const p of state.positions||[]) row([p.symbol+"."+p.exchange,p.name,p.quantity,p.sellable_qty,p.avg_cost,p.updated_at]);
  } else {
    row(["时间","类别","内容","测评指令"],true);
    for(const e of [...state.logs].reverse()) row([e.at.slice(0,10)+" "+clock(e.at),e.category,e.message,e.request?JSON.stringify(e.request):""]);
  }
  if(!body.childNodes.length) {
    row(["暂无可显示的记录"]);
    body.firstChild.firstChild.colSpan=header.childNodes.length;
  }
  document.querySelector("thead").replaceChildren(header);
  document.querySelector("tbody").replaceChildren(body);
}
async function refresh() {
  if(busy || $("confirm").open) return;
  const version=++seq;
  try {
    const res=await fetch("/state",{cache:"no-store"});
    if(!res.ok) throw new Error();
    const value=await res.json();
    if(!value.logs) value.logs=[];
    if(version!==seq) return;
    state=value;
    render();
  } catch {
    if(version!==seq) return;
    state=null;
    text("connection","连接中断");
    $("connection").classList.remove("ready");
    text("issue","本机终端未连接，当前为历史显示");
    buttons();
  }
}
async function act(action,extra={},confirmText="") {
  if(!state||busy||$("confirm").open) return;
  ++seq;
  const id=crypto.randomUUID().replaceAll("-","");
  const request={id,action,day:state.day,session:state.gateway.session,...extra};
  if(confirmText) {
    const dialog=$("confirm");
    text("title","华鑫仿真 · "+state.account);
    text("detail",confirmText);
    dialog.returnValue="no";
    dialog.showModal();
    const yes=await new Promise(resolve=>dialog.addEventListener("close",()=>resolve(dialog.returnValue==="yes"),{once:true}));
    if(!yes) return;
  }
  busy=true;
  buttons();
  notice("正在处理 · "+id);
  try {
    const res=await fetch("/action",{method:"POST",headers:{"Content-Type":"application/json","X-Huaxin-Test":"manual"},body:JSON.stringify(request)});
    const data=await res.json();
    if(action==="limits" && res.ok) dirty=false;
    const rows=data.results||[];
    const error=!res.ok || rows.some(r=>r.status!=="sent");
    const warn=action==="rate-check" || rows.some(r=>r.message.includes("达到"));
    notice(data.message,error?"bad":warn?"warn":"",rows);
  } catch {
    notice("结果未知 · "+id+" · 请核对原指令，勿重复提交","bad");
  } finally {
    busy=false;
    await refresh();
  }
}
$("ticket").addEventListener("change",buttons);
$("ticket").onsubmit=e=>{
  e.preventDefault();
  const order=Object.fromEntries(new FormData(e.currentTarget));
  order.security=order.security.trim().toUpperCase();
  act("submit",{order},direction(order.side)+" "+order.security+"　"+(order.method==="limit"?"限价":"市价")+" "+order.price+" 元 × "+order.qty+" 股");
};
$("limits").oninput=()=>{dirty=true;};
$("limits").onsubmit=e=>{
  e.preventDefault();
  const f=e.currentTarget.elements;
  const limits={daily:Number(f.daily.value),second:Number(f.second.value),cancel_bp:Math.round(Number(f.ratio.value)*100)};
  act("limits",{limits});
};
$("pause").onclick=()=>state && act(state.paused?"resume":"pause",{},state.paused?"恢复本账户的新报单？":"");
$("all").onclick=()=>state && act("cancel-all",{target:state.key},"撤销当前会话 "+state.targets.length+" 笔可撤委托？\n"+state.targets.map(o=>o.security+"　剩余 "+o.qty+" 股　"+o.id).join("\n"));
$("table").onclick=e=>{
  const id=e.target.dataset.cancel;
  if(id) act("cancel",{target:id},"申请撤单 · "+id);
};
for(const el of document.querySelectorAll("[data-view]")) el.onclick=()=>{
  view=el.dataset.view;
  for(const b of document.querySelectorAll("[data-view]")) b.setAttribute("aria-pressed",String(b===el));
  if(state){renderTable();buttons();}
};
$("balances").onclick=()=>act("balances");
$("activity").onclick=()=>act("activity");
$("check").onclick=()=>act("rate-check");
$("dismiss").onclick=()=>{$("notice").hidden=true;};
$("refresh").onclick=refresh;
async function loop() {
  if(!document.hidden) await refresh();
  setTimeout(loop,4000);
}
loop();
