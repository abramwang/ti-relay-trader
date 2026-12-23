const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

const source = fs.readFileSync(path.join(__dirname, "../../cmd/relay-docs/web/static/operations-status.js"), "utf8");
function context(snapshot) {
  const ctx = vm.createContext({ state: { snapshot, accountID: "" }, elements: { gatewayCount: {}, gatewayBody: {} } });
  for (const name of ["escapeHTML", "formatNumber", "formatTime", "renderOverview", "allGateways", "futuresStatusDetails", "futuresIssue", "filteredGateways", "renderGateways",
    "filteredStreams", "checkpointState", "checkpointDetail", "renderStreams", "simulationRow", "simulationFutures"]) {
    const match = new RegExp(`^  function ${name}\\(`, "m").exec(source);
    const rest = source.slice(match.index + match[0].length);
    const end = /^  (?:async )?function /m.exec(rest);
    vm.runInContext(source.slice(match.index, match.index + match[0].length + end.index), ctx);
  }
  ctx.statusBadge = (status) => status;
  return ctx;
}

test("simulation heartbeats retain counter dates but never advertise stale trading flags", () => {
  const ctx = context({});
  const account = {account_id:"00000009", status:"online", trade_date:"2046-08-16", counter_session_id:"current",
    counter_trade_date:true, accepting_trade_commands:true, accepting_cancel_commands:false};
  assert.match(ctx.simulationRow(account), /华鑫 7×24[\s\S]*2046-08-16[\s\S]*就绪[\s\S]*未就绪/);
  assert.match(ctx.simulationRow({status:"broker_not_ready"}), /<td>ok<\/td>[\s\S]*broker_not_ready/);
  const a = {route:{account_id:account.account_id,env:"test"}, account_id:account.account_id,
    connection_state:"stale", heartbeat:{...account,broker_ready:true}};
  const [stale] = ctx.simulationFutures({accounts:[a]});
  assert.doesNotMatch(ctx.simulationRow(stale), /就绪|2046|current/);
  a.route.env = "production";
  assert.throws(() => ctx.simulationFutures({accounts:[a]}));
});

test("checkpoint filters compose, keep expanded evidence by observation and never treat last_error as active", () => {
  const error = {code: "CHECKPOINT_ERROR", stream_id: "123-9", observed_at: "2026-12-15T15:00:00Z"};
  const past = {stream_key: "demo:event", account_id: "demo", role:"event", status:"error",
    checkpoint_error_state: "historical_pending", active_error: error, last_error: "<b>original</b>"};
  const ctx = context({streams: [
    past, {...past, role: "reply", stream_key:"demo:reply", checkpoint_error_state: "observed_today"},
    {...past, account_id:"other", stream_key:"other:event"},
    {...past, active_error:null, last_recovered_error: {message:past.last_error}},
  ]});
  ctx.statusLabels = {historical_pending:"历史未决", observed_today:"当日错误"};
  ctx.elements.streamBody = {querySelectorAll: () => []};
  ctx.elements.streamCounts = {};
  ctx.state.accountID = "demo";
  ctx.state.checkpointFilter = "historical_pending";
  ctx.renderStreams();
  assert.equal(ctx.elements.streamCounts.textContent, "1 / 3 条流 · 历史未决 1 · 当日错误 1");
  const body = ctx.elements.streamBody;
  assert.match(body.innerHTML, /CHECKPOINT_ERROR 123-9/);
  assert.match(body.innerHTML, /&lt;b&gt;original/);
  assert.doesNotMatch(body.innerHTML, /<b>|recovered|other:event/);
  body.querySelectorAll = () => [{dataset:{checkpoint:JSON.stringify(["demo:event", error.stream_id, error.observed_at])}}];
  ctx.renderStreams();
  assert.match(body.innerHTML, / open>/);
  past.active_error = {...error, stream_id:"124-0"};
  ctx.renderStreams();
  assert.doesNotMatch(body.innerHTML, / open>/);
  ctx.state.streamRole = "reply";
  ctx.renderStreams();
  assert.match(body.innerHTML, /没有匹配/);
});

test("archived rejections show the missing field beside the original checkpoint, never a recovery", () => {
  const ctx = context({});
  const stream = {
    active_error: {code: "CHECKPOINT_ERROR", stream_id: "123-9", message: "<original>"},
    checkpoint_error_state: "historical_pending",
    archived_rejection: {trade_date:"2026-12-15", check_code:"<code>", no_positive_order_qty:true},
  };
  const render = () => ctx.checkpointDetail(stream, new Set());
  assert.match(render(), /历史|historical_pending/);
  assert.match(render(), /外部标识拒单 · 当时未匹配委托/);
  assert.match(render(), /2026-12-15 · 核对码 <code>&lt;code&gt;/);
  assert.match(render(), /回报累计成交 0 · 委托量无有效正值/);
  assert.match(render(), /CHECKPOINT_ERROR 123-9/);
  assert.match(render(), /&lt;original&gt;/);
  assert.doesNotMatch(render(), /限价无有效正值|recovered/);
  stream.archived_rejection = {trade_date:"2026-12-15", check_code:"abcd", no_positive_limit_price:true};
  assert.match(render(), /限价无有效正值/);
  assert.doesNotMatch(render(), /委托量无有效正值/);
  stream.active_error.code = "MULTIPLE_CHECKPOINT_ERRORS";
  stream.checkpoint_error_state = "unverified";
  assert.match(render(), /同批多条异常 · 仅显示首条，其余待核实/);
  assert.doesNotMatch(render(), /外部标识拒单/);
  stream.archived_rejection.batch_first_only = true;
  assert.match(render(), /限价无有效正值/);
  assert.match(render(), /unverified/);
  assert.doesNotMatch(render(), /历史未决|已恢复/);
  stream.active_error = null;
  stream.last_error = "previous alert";
  assert.doesNotMatch(render(), /同批多条异常|外部标识拒单|回报累计成交/);
});

test("futures shares account table and filter; missing PEL is not zero", () => {
  const ctx = context({gateways: [{account_id: "00030484"}], futures_accounts: [{account_id: "300052141", alias: "CTP", route: {broker_id: "ctp_4900", gateway_id: "test"}, connection_state: "unavailable", connection_error: "epoch_missing_or_changed"}]});
  assert.equal(ctx.allGateways().length, 2);
  ctx.state.accountID = "300052141";
  assert.equal(ctx.filteredGateways().length, 1);
  ctx.renderGateways();
  assert.match(ctx.elements.gatewayBody.innerHTML, /期货 · CTP/);
  assert.match(ctx.elements.gatewayBody.innerHTML, /路由绑定缺失/);
  assert.match(ctx.elements.gatewayBody.innerHTML, /终端报撤：未开放/);
  assert.equal((ctx.elements.gatewayBody.innerHTML.match(/class="mono-cell">--<\/td>/g) || []).length, 3);
});

test("stopped and stale advertised readiness is explicitly historical", () => {
  const ctx = context({});
  for (const state of ["stopped", "stale"]) {
    const account = {connection_state: state, heartbeat: {accepting_trade_commands: true, accepting_cancel_commands: true, broker_ready: true, runtime_mode: "test_broker_assessment"}};
    assert.match(ctx.futuresStatusDetails(account), /历史OC报单/);
    assert.doesNotMatch(ctx.futuresStatusDetails(account), /当前心跳/);
    assert.notEqual(ctx.futuresIssue(account), "--");
  }
});

test("query readiness never grants terminal trading; source text is escaped", () => {
  const ctx = context({});
  const html = ctx.futuresStatusDetails({connection_state: "read_only", heartbeat: {runtime_mode: "test_broker_read_only", broker_ready: true, query_collection_ready: true, counter_session_id: "<img>"}});
  assert.match(html, /查询 就绪/);
  assert.match(html, /终端报撤：未开放/);
  assert.match(html, /&lt;img&gt;/);
  assert.doesNotMatch(html, /<img>/);
});

test("resident execution heartbeat is current but missing history stays visible", () => {
  const ctx = context({});
  const account = {connection_state: "execution", heartbeat: {runtime_mode: "test_broker_assessment", authorization_owner: "relay", broker_ready: true, query_collection_ready: true, runtime_blocked_reason: "historical_state_missing_read_only", trade_date: "20261119", connection_generation: 1, counter_session_id: "current-session"}};
  const html = ctx.futuresStatusDetails(account);
  assert.match(html, /当前心跳 · Relay执行模式/);
  assert.doesNotMatch(html, /历史OC/);
  assert.match(html, /柜台登录 就绪 · 查询 就绪/);
  assert.match(html, /交易日 20261119 · 连接代次 1/);
  assert.match(html, /终端报撤：未开放/);
  assert.match(html, /historical_state_missing_read_only/);
  assert.match(ctx.futuresIssue(account), /历史状态缺失，仅允许只读/);
});

test("resident query-ready account counts as connected, not as trading permission", () => {
  const ctx = context({monitoring_active: true, summary: {gateways_online: 1}, gateways: [{account_id: "stock"}], futures_accounts: [{account_id: "future", connection_state: "execution", trading_enabled: false}]});
  ctx.monitoringLabels = {};
  for (const key of ["monitoringWindow", "monitoringReason", "gatewayOnline", "gatewayAttention", "streamLag", "streamAttention", "pendingDLQ", "updatedAt", "dlqWriteMode"]) ctx.elements[key] = {style: {}};
  ctx.renderOverview();
  assert.equal(ctx.elements.gatewayOnline.textContent, "2 / 2");
  assert.match(ctx.elements.gatewayAttention.textContent, /期货 0 个未就绪/);
  assert.equal(ctx.state.snapshot.futures_accounts[0].trading_enabled, false);
});

test("paused securities are separate from monitored gateways and do not claim zero pending", () => {
  const ctx = context({monitoring_active: true, summary: {gateways_online: 1, gateways_paused: 1, gateways_attention: 0},
    gateways: [{account_id: "active"}, {account_id: "paused", status: "trading_paused", pending_trade_count: 0, pending_query_count: 0}]});
  ctx.monitoringLabels = {};
  for (const key of ["monitoringWindow", "monitoringReason", "gatewayOnline", "gatewayAttention", "streamLag", "streamAttention", "pendingDLQ", "updatedAt", "dlqWriteMode"]) ctx.elements[key] = {style: {}};
  ctx.renderOverview();
  assert.equal(ctx.elements.gatewayOnline.textContent, "1 / 1");
  assert.match(ctx.elements.gatewayAttention.textContent, /0 个需关注 · 1 个暂停交易/);
  ctx.state.accountID = "paused";
  ctx.renderGateways();
  assert.match(ctx.elements.gatewayBody.innerHTML, /不检查柜台登录/);
  assert.doesNotMatch(ctx.elements.gatewayBody.innerHTML, /class="mono-cell">0</);
});
