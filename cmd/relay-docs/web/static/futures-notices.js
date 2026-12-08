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
  root.RelayFuturesNotices = {update};
})(window);
