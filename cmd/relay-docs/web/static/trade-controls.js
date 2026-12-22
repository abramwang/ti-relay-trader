// Settings and permissions follow the selected account, never a browser credential.
window.createTradeControls = ({scope, account, ordersDay, changed, refresh, log, toast, sendSecurityOrder, newOrderID}) => {
  const el = id => document.getElementById(id);
  const dialog = el("trafficSettings"), paper = !!el("paperAccess");
  const prefix = document.body.dataset.terminalPrefix || "";
  let id = "", view = null, busy = false, epoch = 0, loading = null;
  let readError = "";
  let editorRevision = null;
  const outdated = () => paper && dialog.open && view && editorRevision !== view.revision;
  const current = () => id && id === account();
  const active = () => current() && view && !view.problem && view.counts && view.revision > 0;
  const currentOrders = () => current() && !!view?.day && ordersDay() === view.day;
  const exclusions = () => Object.keys(view?.cancel_exclusions || {}).length;
  function cancelReason(order) {
    if (!currentOrders() || order.trade_date?.replaceAll("-", "") !== view.day.replaceAll("-", "")) return "非当前交易日";
    if (order.account_id !== id || !order.gateway_order_id) return "委托待核对";
    const key = order.gateway_order_id;
    switch (view.cancel_exclusions?.[key]) {
      case "other_session": return "其他会话";
      case "missing_session": return "会话未核实";
      case "cancel_pending": return "撤单待核对";
      case "day_end_pending": return "盘后待核对";
    }
    if (order.counter_session_id && order.counter_session_id !== view.gateway.session) return "其他会话";
    if (!active() || busy || !view.gateway.cancel) return "不可撤";
    const target = view.targets?.find(r=>r.id===key);
    return target && target.security === order.symbol+"."+order.exchange && target.qty === order.leaves_qty ? "" : "待核对";
  }
  function syncCancel() {
    if (!paper) return;
    const b = el("paperCancelAll"), n = view?.targets?.length || 0, held = exclusions();
    const valid = currentOrders();
    b.textContent = !valid ? "一键撤单" : "一键撤单 ("+n+")"+(held ? " · 另 "+held+" 笔待核对" : "");
    b.title = !valid ? "需查看当前柜台交易日的委托" : "仅撤当前会话可撤委托，含其他分页";
    b.disabled = !valid || busy || !active() || !n || !view.gateway.cancel;
  }
  const notice = (msg, error = false) => {
    el("trafficNotice").textContent = msg;
    el("trafficNotice").dataset.error = String(error);
  };
  function clearView(error = "") {
    epoch++;
    view = null;
    readError = error;
    el("trafficDay").textContent = "";
    el("trafficEditor").hidden = true;
    if (paper) el("paperLog").textContent = "";
    notice(error, !!error);
    sync();
  }
  function sync() {
    el("trafficSave").disabled = busy || !view || !!outdated();
    if (paper) {
      el("paperPause").disabled = busy || !view?.revision;
      el("paperPause").textContent = view?.paused ? "恢复报单" : "暂停报单";
      el("paperBalances").disabled = el("paperActivity").disabled = busy || !view;
      syncCancel();
      el("paperRateCheck").disabled = busy || !view?.revision || !!outdated();
    }
    changed();
  }
  async function request(action) {
    if (!current()) throw new Error("当前入口未开放该账户操作");
    if (paper && view?.unified_orders && ["submit","cancel"].includes(action?.action)) {
      const data = await sendSecurityOrder(id, action);
      const state = data.replayed ? "原指令，未重复发送" : "已发，待柜台回报";
      return {message: [data.traffic_warning, state].filter(Boolean).join(" · "), results: [{
        target: data.order.gateway_order_id, status: "sent", message: data.message_id + " · " + data.stream_id
      }]};
    }
    const path = prefix + "/terminal-controls/v1/" + scope + "/" + encodeURIComponent(id);
    const res = await fetch(path, {
      method: action ? "POST" : "GET", mode: "same-origin", credentials: "omit", redirect: "error", cache: "no-store",
      headers: {"Content-Type":"application/json", "X-Relay-Control-Account":id},
      body: action ? JSON.stringify(action) : undefined,
      signal: AbortSignal.timeout(action ? 70000 : 8000)
    });
    if (res.status === 404) throw new Error("当前账户未配置操作权限");
    if (res.status === 403) throw new Error("当前入口未获该账户授权");
    const data = await res.json();
    if (!res.ok) throw new Error(data.message || "读取失败");
    return data;
  }
  function renderConnection() {
    const h = view.gateway || {};
    const fresh = h.heartbeat === "fresh";
    const stale = h.heartbeat === "stale";
    function set(id, text, state = "") {
      el(id).textContent = text;
      el(id).dataset.state = state;
    }
    const clock = new Date(h.at);
    const stamp = (fresh || stale) && Number.isFinite(clock.valueOf())
      ? clock.toLocaleString("sv-SE", {timeZone:"Asia/Shanghai",hour12:false}) : "";
    set("paperBroker", !fresh ? "交易连接待核实" : h.broker ? "交易连接成功" : "交易柜台未就绪",
      fresh && h.broker ? "ok" : "warn");
    set("paperHeartbeat", (fresh ? "OC 心跳 " : stale ? "心跳已过期 " : "心跳未核实") + stamp, fresh ? "" : "warn");
    set("paperCheckpoint", view.heartbeat_checkpoint_matched ? "一致" : "待核对");
    set("paperCredential", fresh && h.credential_version > 0 ? "已加载 v"+h.credential_version : "未核实");
    set("paperSession", fresh && h.session || "--");
    set("paperSwitch", !view.revision ? "未设置" : view.paused ? "已暂停" : "未暂停", view.paused ? "warn" : "");
    for (const [id, ready, yes, no] of [
      ["paperSnapshot", h.order_snapshot_ready, "就绪", "未就绪"],
      ["paperSubmit", h.submit, "开放", "未开放"],
      ["paperCancel", h.cancel, "开放", "未开放"]
    ]) {
      if (!fresh || typeof ready !== "boolean") set(id, "未核实");
      else set(id, ready ? yes : no, ready ? "ok" : "warn");
    }
  }
  function render(edit, problemChanged) {
    el("trafficEditor").hidden = false;
    el("trafficDay").textContent = view.day || "--";
    const c = view.counts;
    el("trafficTotal").textContent = c ? c.orders + c.cancels : "--";
    el("trafficCurrentRatio").textContent = c?.orders ? (100 * c.cancels / c.orders).toFixed(2) + "%" : "--";
    for (const [field,key] of [["Orders","orders"],["Cancels","cancels"],["Rate","second"]]) {
      el("traffic"+field).textContent = view.counts?.[key] ?? "--";
    }
    if (edit) {
      editorRevision = view.revision;
      el("trafficDaily").value = view.limits.daily;
      el("trafficSecond").value = view.limits.second;
      el("trafficRatio").value = view.limits.cancel_bp / 100;
    }
    if (outdated()) {
      notice("账户设置已在其他位置变更，请重新打开设置核对", true);
    } else if (edit || problemChanged) {
      notice(view.problem || (view.revision ? "当前设置已生效" : "未启用 · 保存后对本账户全部申报生效"), !!view.problem);
    }
    if (paper && dialog.open) {
      renderConnection();
      const logs = (view.logs || []).slice().reverse()
        .map(row => row.at.slice(0,19).replace("T"," ")+"  "+row.category+"  "+row.message).join("\n");
      if (el("paperLog").textContent !== logs) el("paperLog").textContent = logs;
    }
  }
  async function load(edit = false) {
    if (loading === epoch || !current()) return;
    const seq = epoch;
    loading = seq;
    try {
      const data = await request();
      if (seq !== epoch || !current()) return;
      if (data.account !== id || !data.limits) throw new Error("账户不匹配");
      const problemChanged = !!readError || view?.problem !== data.problem;
      const first = !view && (!dialog.open || editorRevision === null);
      const closed = paper && data.day_closed && view?.day === data.day && !view?.day_closed;
      view = data;
      readError = "";
      render(edit || first, problemChanged);
      if (closed) refresh().catch(err=>toast(err.message,"error"));
    } catch (err) {
      if (seq !== epoch) return;
      clearView(err.message);
    } finally {
      if (loading === seq) loading = null;
      if (seq === epoch) sync();
    }
  }
  function open(e) {
    e.preventDefault();
    if (id !== account()) { clearView(); id = account(); }
    if (!id) return toast("请先选择账户", "error");
    editorRevision = null;
    const paperAccount = scope === "test" && JSON.parse(document.body.dataset.testDirectory).find(a=>a.account_id===id);
    el("trafficAccount").textContent = (paperAccount?.alias || ({production:"实盘",test:"华鑫仿真",futures:"期货仿真"})[scope])+" · "+id;
    dialog.showModal();
    if (!busy) {
      if (paper) el("trafficEditor").hidden = true;
      if (!view) {
        notice("正在读取申报设置");
        if (loading === epoch) return;
      }
      epoch++;
      load(true);
    }
  }
  async function act(action, extra = {}) {
    if (busy || !view || !current()) return;
    const a = {action, day:view.day, session:view.gateway?.session || "", revision:view.revision,
      id:newOrderID(), ...extra};
    const seq = ++epoch;
    busy = true;
    sync();
    let message, details = "", failure = false;
    try {
      const res = await request(a);
      message = res.message;
      details = (res.results || []).map(r=>r.target+" · "+r.message).join("\n");
      failure = (res.results || []).some(r=>r.status!=="sent");
    } catch (err) {
      failure = true;
      message = err.name === "Error" ? err.message : "操作结果待核对，请勿重发";
    } finally {
      busy = false;
    }
    if (seq !== epoch || !current()) return;
    log(failure?"error":"info", message, details || a.id);
    await load(action === "limits");
    if (!current()) return;
    if (dialog.open) notice(message, failure);
    else if (paper) {
      el("paperSummary").textContent = message;
      el("paperResults").textContent = details || a.id;
      el("paperReceipt").showModal();
    }
    if (paper && ["submit","cancel","cancel-all","balances","activity"].includes(action)) {
      refresh().catch(err=>toast(err.message,"error"));
    }
  }
  el("trafficSettingsButton").addEventListener("click", open);
  document.querySelectorAll(".trade-settings [data-dismiss]").forEach(b=>b.addEventListener("click",()=>b.closest("dialog").close()));
  el("trafficLimits").onsubmit = e=>{
    e.preventDefault();
    if (outdated()) return;
    const limits = {daily:el("trafficDaily").valueAsNumber,second:el("trafficSecond").valueAsNumber,
      cancel_bp:Math.round(el("trafficRatio").valueAsNumber*100)};
    if (scope==="production" && !confirm("修改实盘账户 "+id+" 的全部申报阈值？")) return;
    act("limits",{limits});
  };
  if (paper) {
    el("paperAccess").onclick = open;
    el("paperPause").onclick = ()=>{
      if (!view.paused || confirm("恢复华鑫仿真账户 " + id + " 的新报单？")) act(view.paused?"resume":"pause");
    };
    el("paperBalances").onclick = ()=>act("balances");
    el("paperActivity").onclick = ()=>act("activity");
    el("paperRateCheck").onclick = ()=>{ if (!outdated()) act("rate-check"); };
    el("paperCancelAll").onclick = ()=>{
      const rows = view?.targets;
      if (!currentOrders() || !active() || !rows?.length || !view.key || !view.gateway.cancel) return;
      const list = rows.slice(0,8).map(r=>r.security+" · "+r.id+" · 余 "+r.qty).join("\n");
      const held = exclusions();
      if (confirm("华鑫仿真 "+id+" · "+view.day+" · 撤销本会话可撤委托 "+rows.length+" 笔（含其他分页）？\n"+
          (held ? "另有 "+held+" 笔挂单待核对，不在本次撤单范围。\n" : "")+list+(rows.length>8?"\n…":""))) {
        act("cancel-all",{target:view.key});
      }
    };
    setInterval(()=>{if (!document.hidden && !busy) load();}, 5000);
  }
  window.addEventListener("pagehide",()=>clearView());
  return {
    paper,
    unifiedOrders:()=>paper && current() && !!view?.unified_orders,
    day:()=>current() && view?.day || "",
    ready:()=>paper && !busy && !!active() && !view.paused && view.gateway.submit,
    message:()=>{
      if (!view) return readError || "正在核对仿真账户";
      if (busy) return "操作处理中";
      if (view.problem) return view.problem;
      if (view.paused) return "新报单已暂停";
      if (!view.revision) return "请先保存本账户的申报阈值";
      if (!view.gateway.submit) return "柜台未开放报单";
      const c=view.counts;
      return view.day+" · 申报 "+(c.orders+c.cancels)+"/"+view.limits.daily+" · 1 秒 "+c.second+"/"+view.limits.second+" · 撤单 "+c.cancels;
    },
    syncCancel, cancelReason,
    cancel:order=>{
      const reason = cancelReason(order);
      if (reason) return toast(reason+"，未发送撤单", "error");
      return act("cancel",{target:order.gateway_order_id});
    },
    submit:order=>act("submit",{order}),
    connect:()=>{
      if (paper && !id && account() === document.body.dataset.selectedAccount) {
        id = account();
        return load(true);
      }
    },
    reset:()=>{if (id && !current()) { id = ""; clearView(); dialog.close(); }}
  };
};
