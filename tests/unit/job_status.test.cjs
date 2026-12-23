const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

const source = fs.readFileSync(path.join(__dirname, "../../cmd/relay-docs/web/static/job-status.js"), "utf8");
const end = source.indexOf("  els.refresh.addEventListener(");
assert.ok(end > 0);
const nodes = {};
const document = { getElementById(id) { return nodes[id] = { querySelectorAll: () => [] }; } };
const jobs = vm.runInNewContext(source.slice(0, end) + "return {renderCards, renderTable, renderReview, finalResult, dailyState, simulationJobCells}; })()", { document });
const status = { trading_day: { date: "20261214" } };
const daily = { job_name: "performance_daily", target_trade_date: "2026-12-14", status: "succeeded" };
const canonical = { ...daily, job_name: "performance_canonical" };

test("simulation runs distinguish zero holdings, unconfirmed publication and absent history", () => {
  const account = "00000009", job = "pre_open_init", day = daily.target_trade_date;
  const scope = {environment:"test", asset_class:"securities", job_name:job, account_ids:[account]};
  const render = data => jobs.simulationJobCells({scope, count:0, runs:[], ...data}, account, job, day, status);
  const run = {...daily, job_name:job, report:{open_snapshot:{result:{asset_snapshots:1, position_snapshots:0}}}};
  assert.match(render({count:1, runs:[run]}), /已完成.*[\s\S]*持仓 0 行/);
  assert.match(render({}), /暂无记录/);
  const pending = render({collection:{trade_date:day, state:"collected", asset_rows:1, position_rows:30}});
  assert.match(pending, /快照未确认[\s\S]*回包：资金 1 条 · 持仓 30 行/);
  assert.doesNotMatch(pending, /已完成/);
  assert.throws(() => render({scope:{...scope, environment:"production"}}));
  assert.throws(() => render({count:1, runs:[{...run,target_trade_date:"2026-12-13"}]}));
});

test("simulation valuation needs its own recorded close and links the source capture", () => {
  const account = "00000009", job = "post_close_settlement", day = daily.target_trade_date;
  const scope = {environment:"test", asset_class:"securities", job_name:job, account_ids:[account]};
  const render = runs => jobs.simulationJobCells({scope, count:runs.length, runs}, account, job, day, status);
  const result = {run_id:"close", input_snapshot_type:"broker_close", snapshot_type:"close",
    status:"completed", asset_snapshots:1, position_snapshots:0};
  const run = {...daily, job_name:job, run_id:"close", report:{capture_run_id:"original", settlement_snapshot:{result}}};
  assert.match(render([]), /暂无估值记录/);
  assert.match(render([run]), /已完成[\s\S]*持仓 0 行[\s\S]*来源 <code>original/);
  assert.match(render([{...run, status:"failed", error_summary:"缺收盘价"}]), /失败[\s\S]*缺收盘价/);
  assert.match(render([{...run, report:{broker_close_snapshot:{result}}}]), /估值待核对/);
  assert.match(render([{...run, run_id:"other"}]), /估值待核对/);
});

test("capture reports samples and verified fee pages, never placeholder settlement zeros", () => {
  const counts = {orders_count: 0, fills_count: 0, non_terminal_orders: 0, reconciliation_breaks: 0};
  const sample = {orders_scope: "sample", fills_scope: "sample", orders_count: 500, fills_count: 3,
    fees_scope: "ledger_pages_complete", fees_count: 601, complete_fees_count: 600};
  const accounts = [{snapshot: sample}, {snapshot: {...sample, orders_count: 0, fills_count: 0}}];
  const run = {job_name: "post_close_capture", report: {accounts, broker_close_snapshot: {result: counts}}};
  const summary = jobs.finalResult(run);
  assert.match(summary, /订单样本 500.*成交样本 3.*费用完整 1,200\/1,202/);
  assert.doesNotMatch(summary, /订单 0|成交 0|未终态 0|差异 0/);
  run.report.selected_account_ids = ["a", "b"];
  accounts[0].account_id = "a";
  accounts[1].account_id = "a";
  assert.match(jobs.finalResult(run), /账户范围未核实/);
  assert.doesNotMatch(jobs.finalResult(run), /订单样本|费用完整/);
  accounts[1].account_id = "b";
  assert.equal(jobs.finalResult(run), summary);
  accounts[1].snapshot = {orders_scope: "unavailable", orders_count: null, fills_count: 0, fees_count: 0};
  assert.match(jobs.finalResult(run), /订单样本 --.*成交样本 --.*费用未核实/);
  const close = {job_name:"post_close_settlement", report:{accounts, settlement_snapshot:{result:counts}}};
  assert.match(jobs.finalResult(close), /订单 0.*成交 0.*未终态 0/);
  counts.snapshot_only = true;
  assert.doesNotMatch(jobs.finalResult(close), /订单 0|成交 0/);
  delete counts.snapshot_only;
  counts.account_error_count = 1;
  assert.doesNotMatch(jobs.finalResult(close), /订单 0|成交 0/);
});

test("capture ledger totals require all account pages and keep old samples distinct", () => {
  const done = {orders_scope:"ledger_pages_complete", fills_scope:"ledger_pages_complete", non_terminal_orders:0};
  const a = {account_id:"a", snapshot:{...done, orders_count:520, fills_count:600}};
  const b = {account_id:"b", snapshot:{...done, orders_count:501, fills_count:0}};
  const run = {job_name:"post_close_capture", report:{selected_account_ids:["a","b"], accounts:[a,b],
    broker_close_snapshot:{result:{snapshot_type:"broker_close", orders_count:0, fills_count:0}}}};
  assert.match(jobs.finalResult(run), /账本订单 1,021.*账本未终态 0.*账本成交 600/);
  a.snapshot.non_terminal_orders = 521;
  assert.match(jobs.finalResult(run), /账本未终态 --/);
  b.snapshot.orders_scope = "sample";
  b.snapshot.fills_scope = "unavailable";
  const partial = jobs.finalResult(run);
  assert.doesNotMatch(partial, /1,021|未终态|600/);
  assert.match(partial, /订单样本 --.*账本成交 --/);
});

test("review distinguishes a confirmed zero, unavailable count and current ledger observation", () => {
  const close = {positions_count: 602, orders_count: 0, fills_count: 0, non_terminal_orders: 2,
    count_sources: {positions_count:"ledger_pages_complete", orders_count:"snapshot",
      fills_count:"unavailable", non_terminal_orders:"sample"}};
  jobs.renderReview({accounts:[{account_id:"demo", close}]});
  const html = nodes.reviewAccountsBody.innerHTML;
  assert.match(html, /日终持仓">账本 602</);
  assert.match(html, /订单">0</);
  assert.match(html, /成交">--</);
  assert.match(html, /采集时未终态">样本 2</);
});

test("capture gaps keep all review reasons and distinguish unknown observation times", () => {
  jobs.renderReview({accounts: [{account_id:"demo", status:"attention", issues:[
    {source:"reconciliation", message:"<broker>"},
    {source:"close_coverage", message:"资金观测后新增 14 笔成交，涉及 1 笔委托"},
    {source:"close_coverage", message:"无法核验本批费用观测时间"},
  ],close_coverage:{cash:{later_fills:14,observed_at:"2026-12-16T07:01:01Z"},fees:null}}]});
  const html = nodes.reviewAccountsBody.innerHTML;
  assert.match(html,/待复核/);
  assert.match(html,/资金观测后 14 笔成交 · 3 项/);
  assert.match(html,/资金 15:01:01/);
  assert.match(html,/费用 未核实/);
  assert.match(html,/涉及 1 笔委托/);
  assert.match(html,/无法核验本批费用观测时间/);
  assert.doesNotMatch(html,/<broker>|费用 0/);
  assert.match(html,/&lt;broker&gt;/);
  jobs.renderReview({accounts:[{account_id:"legacy",status:"passed"}]});
  assert.doesNotMatch(nodes.reviewAccountsBody.innerHTML,/details|资金观测后/);
});

test("reply-only rows show ETF facts apart from late executions, not assumed trades", () => {
  const reply = {reply_only:13, reply_only_orders:12, reply_only_samples:[
    {check_code:"ff0000111122", rows:2, etf_purchases:2, missing_symbol:2},
    {check_code:"<unsafe>", rows:1, etf_redemptions:1},
  ]};
  const account = {account_id:"demo", status:"attention", issues:[
    {source:"close_coverage", message:"仅查询 13 笔"}
  ],close_coverage:{capture_run_id:"r", fill_reply:reply}};
  const body = nodes.reviewAccountsBody;
  jobs.renderReview({accounts:[account]});
  assert.match(body.innerHTML, /仅成交查询有记录 · 前 2 \/ 12 笔委托/);
  assert.match(body.innerHTML, /ff0000111122.*2 行/);
  assert.match(body.innerHTML, /ETF 申购 2 行 · 缺证券代码 2 行/);
  assert.match(body.innerHTML, /ETF 赎回 1 行/);
  assert.doesNotMatch(body.innerHTML, /<unsafe>|末笔成交|晚于|缺证券代码 0/);
  for (const value of [null, {reply_only:13}, {...reply, reply_only:0}]) {
    account.close_coverage.fill_reply = value;
    jobs.renderReview({accounts:[account]});
    assert.doesNotMatch(body.innerHTML, /仅成交查询有记录|ff0000111122/);
  }
});

test("close order samples separate cutoff counts from fee gaps and retain only the same capture expansion", () => {
  const account = { account_id:"demo", status:"blocked", issues:[
    {source:"reconciliation", severity:"critical", message:"优先阻断"},
    {source:"close_coverage", message:"费用待核验"},
  ], close_coverage:{capture_run_id:"run-1", fill_reply:{}, fees:{}, timing_or_fee_orders:12, order_samples:[
    {check_code:"ffa63583dfa6", last_matched_at:"2026-12-16T07:04:08Z", fills_after_cash:14, fills_after_fill_reply:14, fills_after_fees:14, fee_gap:"no_complete_fee"},
    {check_code:"<unsafe>", fee_gap:"before_last_fill"},
  ]}};
  const report = {trade_date:"2026-12-16", accounts:[account]};
  const body = nodes.reviewAccountsBody;
  const original = body.querySelectorAll;
  body.querySelectorAll = (selector) => selector === "details[open]" ?
    [{dataset:{reviewKey:JSON.stringify([report.trade_date,"demo","run-1"])}}] : [];
  try {
    jobs.renderReview(report);
    assert.match(body.innerHTML, /<details [^>]* open>/);
    assert.match(body.innerHTML, /优先阻断 · 2 项/);
    assert.match(body.innerHTML, /最近 2 \/ 12 笔/);
    assert.match(body.innerHTML, /ffa63583dfa6.*末笔 15:04:08/);
    assert.match(body.innerHTML, /14 笔成交晚于资金观测、成交末页、费用观测 · 无完整费用记录/);
    assert.match(body.innerHTML, /费用早于最后成交/);
    assert.doesNotMatch(body.innerHTML, /<unsafe>/);
    account.close_coverage.capture_run_id = "run-2";
    account.close_coverage.fees = null;
    account.close_coverage.order_samples[0].fills_after_fill_reply = 2;
    jobs.renderReview(report);
    assert.match(body.innerHTML, /14 笔成交晚于资金观测 · 2 笔成交晚于成交末页/);
    assert.doesNotMatch(body.innerHTML, /<details [^>]* open>|晚于费用观测|无完整费用记录|费用早于最后成交/);
  } finally {
    body.querySelectorAll = original;
  }
});

test("both views show the published NAV despite a failed review", () => {
  const run = { ...daily, report: {
    performance_summary: { ready: 0, blocked: 2, published: 1 },
    publication_summary: { published: 1, created: 1, business_blocked: 1, review_errors: 1, missing: 1 },
  }};
  jobs.renderCards(status, [run]);
  jobs.renderTable(status, [run]);
  for (const node of [nodes.jobCards, nodes.jobRunsBody]) {
    for (const text of ["已执行 · 待核对", "阻断 1", "已确认发布 1", "新建 1", "复核异常 1", "无净值 1"]) {
      assert.ok(node.innerHTML.includes(text), text);
    }
  }
});

test("price comparisons never suppress unresolved accounts or claim an empty ledger", () => {
  const run = { ...canonical, report: {
    canonical_verified_accounts: ["a"], canonical_unverified_accounts: ["b"],
    performance_summary: { ready: 2, published: 1 },
    publication_summary: { published: 1, reused: 1, unknown: 1 },
    comparison_summary: { compared_accounts: 1, changed_accounts: 1, max_abs_close_economic_nav_delta: 3 },
  }};
  assert.equal(jobs.dailyState(run, { enabled: true }, status).className, "review");
  const result = jobs.finalResult(run);
  assert.match(result, /权威核验 1.*未通过 1.*对比 1.*复用 1.*读取未知 1/);
  assert.doesNotMatch(result, /仅试算|无净值|权威复算完成/);
  const legacy = { canonical_completed: true, completed_with_account_issues: true,
    comparison_summary: {}, performance_summary: { blocked: 1 } };
  assert.match(jobs.finalResult({ ...canonical, report: legacy }), /权威复算未完成.*阻断 1/);
});

test("task failure, watermark wait, disabled and clean runs stay distinct", () => {
  const state = (run, enabled = true) => jobs.dailyState(run, { enabled }, status).label;
  assert.equal(state({ ...daily, status: "failed", report: { performance_summary: { blocked: 1 } } }), "失败");
  assert.equal(state({ ...canonical, report: { waiting_for_meridian: true } }), "等待 Meridian 日线");
  assert.equal(state(daily, false), "未启用");
  assert.equal(state(daily), "已完成");
});
