const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const source = fs.readFileSync('cmd/relay-docs/web/static/trade-terminal.js', 'utf8');
const start = source.indexOf('  function performanceLifecycleRows(');
const end = source.indexOf('\n  function ', start + 1);
const ctx = vm.createContext({escapeHTML: v => String(v).replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;')});
vm.runInContext(source.slice(start, end), ctx);
test('date-only and minute history never gains invented seconds or midnight', () => {
  const rows = ctx.performanceLifecycleRows([
    {effective_date:'2026-11-24',effective_time:null,action:'account_enabled',reason:'approved',evidence_ref:'archive'},
    {effective_date:'2026-11-18',effective_time:'15:11',action:'account_disabled',reason:'<script>',evidence_ref:'archive'},
    {effective_date:'2026-12-08',effective_time:null,action:'trading_paused',reason:'queries retained',evidence_ref:'archive'},
  ]);
  assert.match(rows, /具体时刻未留存/);
  assert.match(rows, /2026-11-18 15:11<\/td>/);
  assert.match(rows, /暂停交易/);
  assert.match(rows, /停用账户/);
  assert.match(rows, /&lt;script&gt;/);
  assert.doesNotMatch(rows, /00:00|15:11:00|<script>/);
});
test('history request precedes NAV range early-return and guards against stale accounts', () => {
  const load = source.slice(source.indexOf('  async function loadPerformance('));
  assert.ok(load.indexOf('/performance/lifecycle') < load.indexOf('/performance/default-range'));
  assert.match(load, /if \(!isCurrentLoad\(\)\) return;\n        els.performanceLifecycleBody/);
});
