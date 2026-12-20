// One account-bound settings dialog on the existing terminal. Credentials
// never survive a navigation or leave this closure.
window.createTradeControls = ({scope, account, changed, refresh, log, toast}) => {
  const el = id => document.getElementById(id);
  const dialog = el("trafficSettings"), paper = !!el("paperAccess");
  const intranet = scope === "test" && el("paperAccess")?.dataset.intranet === "true";
  const prefix = document.body.dataset.terminalPrefix || "";
  let id = "", secret = "", view = null, busy = false, epoch = 0, loading = null;
  let readError = "";
  const current = () => id && id === account();
  const access = () => intranet || (!!secret && window.isSecureContext);
  const active = () => current() && view && !view.problem && view.counts && view.revision > 0;
  const notice = (msg, error = false) => {
    el("trafficNotice").textContent = msg;
    el("trafficNotice").dataset.error = String(error);
  };
  function lock(error = "") {
    epoch++;
    secret = "";
    view = null;
    readError = error;
    if (!intranet) {
      el("trafficCredential").value = "";
      el("trafficLogin").hidden = false;
    }
    el("trafficDay").textContent = "";
    el("trafficEditor").hidden = true;
    if (paper) el("paperLog").textContent = "";
    notice(error, !!error);
    sync();
  }
  function sync() {
    el("trafficSave").disabled = busy || !view;
    if (paper) {
      el("paperAccess").textContent = access() ? "申报设置" : "解锁仿真";
      el("paperPause").disabled = busy || !view?.revision;
      el("paperPause").textContent = view?.paused ? "恢复报单" : "暂停报单";
      el("paperBalances").disabled = el("paperActivity").disabled = busy || !view;
      const n = view?.targets?.length || 0;
      el("paperCancelAll").textContent = n ? "一键撤单 (" + n + ")" : "一键撤单";
      el("paperCancelAll").disabled = busy || !active() || !n || !view.gateway.cancel;
      el("paperRateCheck").disabled = busy || !view?.revision;
    }
    changed();
  }
  async function request(action) {
    if (!current() || !access()) throw new Error("当前入口未开放该账户操作");
    const path = prefix + "/terminal-controls/v1/" + scope + "/" + encodeURIComponent(id);
    const headers = intranet ? {"X-Relay-Test-Account":id} : {"X-Relay-Operator-Key":secret};
    const res = await fetch(path, {
      method: action ? "POST" : "GET", mode: "same-origin", credentials: "omit", redirect: "error", cache: "no-store",
      headers: {"Content-Type":"application/json", ...headers},
      body: action ? JSON.stringify(action) : undefined,
      signal: AbortSignal.timeout(action ? 70000 : 8000)
    });
    if (res.status === 404) throw new Error("当前账户未配置操作权限");
    const data = await res.json();
    if (!res.ok) throw new Error(data.message || "读取失败");
    return data;
  }
  function render(edit) {
    if (!intranet) el("trafficLogin").hidden = true;
    el("trafficEditor").hidden = false;
    el("trafficDay").textContent = view.day;
    const c = view.counts;
    el("trafficTotal").textContent = c ? c.orders + c.cancels : "--";
    el("trafficCurrentRatio").textContent = c?.orders ? (100 * c.cancels / c.orders).toFixed(2) + "%" : "--";
    for (const [field,key] of [["Orders","orders"],["Cancels","cancels"],["Rate","second"]]) {
      el("traffic"+field).textContent = view.counts?.[key] ?? "--";
    }
    if (edit) {
      el("trafficDaily").value = view.limits.daily;
      el("trafficSecond").value = view.limits.second;
      el("trafficRatio").value = view.limits.cancel_bp / 100;
      notice(view.revision ? (view.problem || "当前设置已生效") : "未启用 · 保存后对本账户全部申报生效", !!view.problem);
    }
    if (paper && dialog.open) {
      el("paperLog").textContent = (view.logs || []).slice().reverse()
        .map(row => row.at.slice(0,19).replace("T"," ")+"  "+row.category+"  "+row.message).join("\n");
    }
  }
  async function load(edit = false) {
    if (!access() || loading === epoch || !current()) return;
    const seq = epoch;
    loading = seq;
    try {
      const data = await request();
      if (seq !== epoch || !current()) return;
      if (data.account !== id || !data.limits) throw new Error("账户不匹配");
      const first = !view;
      view = data;
      readError = "";
      render(edit || first);
    } catch (err) {
      if (seq !== epoch) return;
      lock(err.message);
    } finally {
      if (loading === seq) loading = null;
      if (seq === epoch) sync();
    }
  }
  function open(e) {
    e.preventDefault();
    if (id !== account()) { lock(); id = account(); }
    if (!id) return toast("请先选择账户", "error");
    const paperAccount = scope === "test" && JSON.parse(document.body.dataset.testDirectory).find(a=>a.account_id===id);
    el("trafficAccount").textContent = (paperAccount?.alias || ({production:"实盘",test:"华鑫仿真",futures:"期货仿真"})[scope])+" · "+id;
    dialog.showModal();
    if (!intranet && !window.isSecureContext) {
      el("trafficLogin").hidden = true;
      notice("当前入口未开放该账户操作", true);
      return;
    }
    if (access() && !busy) {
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
      id:Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2,"0")).join(""), ...extra};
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
  if (!intranet) {
    el("trafficLock").onclick = () => lock();
    el("trafficLogin").onsubmit = e=>{
      e.preventDefault();
      if (loading === epoch) return;
      secret = el("trafficCredential").value;
      el("trafficCredential").value = "";
      load(true);
    };
  }
  el("trafficLimits").onsubmit = e=>{
    e.preventDefault();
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
    el("paperRateCheck").onclick = ()=>act("rate-check");
    el("paperCancelAll").onclick = ()=>{
      const rows = view?.targets;
      if (!current() || !active() || !rows?.length || !view.key) return;
      const list = rows.slice(0,8).map(r=>r.security+" · "+r.id+" · 余 "+r.qty).join("\n");
      if (confirm("华鑫仿真 "+id+" · 撤销当日所有可撤委托，共 "+rows.length+" 笔（含其他分页）？\n"+list+(rows.length>8?"\n…":""))) {
        act("cancel-all",{target:view.key});
      }
    };
    setInterval(()=>{if (!document.hidden && !busy && !dialog.open) load();}, 5000);
  }
  window.addEventListener("pagehide",()=>lock());
  return {
    paper,
    day:()=>current() && view?.day || "",
    ready:()=>paper && !busy && !!active() && !view.paused && view.gateway.submit,
    unlocked:()=>access() && current(),
    message:()=>{
      if (!view) return readError || (access()?"正在核对仿真账户":"请解锁本账户的仿真操作");
      if (busy) return "操作处理中";
      if (view.problem) return view.problem;
      if (view.paused) return "新报单已暂停";
      if (!view.revision) return "请先保存本账户的申报阈值";
      if (!view.gateway.submit) return "柜台未开放报单";
      const c=view.counts;
      return view.day+" · 申报 "+(c.orders+c.cancels)+"/"+view.limits.daily+" · 1 秒 "+c.second+"/"+view.limits.second+" · 撤单 "+c.cancels;
    },
    canCancel:target=>paper && !busy && !!active() && view.gateway.cancel && view.targets?.some(r=>r.id===target),
    cancel:target=>act("cancel",{target}),
    submit:order=>act("submit",{order}),
    connect:()=>{
      if (intranet && !id && account() === document.body.dataset.selectedAccount) {
        id = account();
        return load(true);
      }
    },
    reset:()=>{if (id && !current()) { id = ""; lock(); dialog.close(); }}
  };
};
