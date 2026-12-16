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
const jobs = vm.runInNewContext(source.slice(0, end) + "return {renderCards, renderTable, renderReview, finalResult, dailyState}; })()", { document });
const status = { trading_day: { date: "20261214" } };
const daily = { job_name: "performance_daily", target_trade_date: "2026-12-14", status: "succeeded" };
const canonical = { ...daily, job_name: "performance_canonical" };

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
