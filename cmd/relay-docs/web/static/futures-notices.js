((root) => {
  "use strict";
  const states = new WeakMap();
  // Display preferences only: no request, statistics or validation is changed.
  function update(id, signature, visible, force = false) {
    const node = root.document.getElementById(id);
    if (!node) return;
    let state = states.get(node);
    if (!state || state.signature !== signature || force) {
      state = {signature, dismissed:false};
      states.set(node, state);
      if (visible) node.open = true;
    }
    node.hidden = !visible || state.dismissed;
  }
  for (const button of root.document.querySelectorAll("[data-futures-notice-clear]")) {
    button.addEventListener("click", event => {
      event.preventDefault();
      event.stopPropagation();
      const node = button.closest("details");
      const state = states.get(node);
      if (state) state.dismissed = true;
      node.hidden = true;
    });
  }
  function brokerError(order, account) {
    const d=(account?.local_order_diagnostics||[]).find(x=>x.account_id===order.account_id && x.gateway_order_id===order.gateway_order_id && x.trade_date===order.trade_date && x.counter_session_id===order.counter_session_id && ["adapter_context.ctp_raw.StatusMsg","adapter_context.native_error.ErrorMsg_hex"].includes(x.source));
    const raw=d?.message, standard=order.reject_code!=null || Boolean(order.reject_message);
    const codeLabel=standard || !d?.embedded_code ? `柜台错误码 ${order.reject_code ?? "--"}` : `StatusMsg 内嵌码 ${d.embedded_code}`;
    const message=order.reject_message || raw || (d?.decode_error?"StatusMsg 编码待核验":"柜台未提供错误原文");
    const field=d?.source==="adapter_context.native_error.ErrorMsg_hex" ? "ErrorMsg" : "StatusMsg";
    const source=raw ? `原始 ${field} · ${d.encoding} · ${standard?"与标准拒单字段分列":"未提供独立 ErrorID/标准错误码"}` : "标准拒单字段";
    return {codeLabel,message,source,nativeMessage:raw||"",text:`${codeLabel} · ${message}${raw && raw!==message?` · ${field}：`+raw:""}`};
  }
  root.RelayFuturesNotices = {update,brokerError};
})(window);
