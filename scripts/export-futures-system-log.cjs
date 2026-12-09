#!/usr/bin/env node
"use strict";

// Read the existing log API only. This does not query the broker or send commands.
const {createHash} = require("node:crypto");
const {mkdirSync, writeFileSync, existsSync} = require("node:fs");
const {resolve, dirname} = require("node:path");
const {parseArgs} = require("node:util");
const {describe, monitoring} = require("../cmd/relay-docs/web/static/futures-logs.js");

const kinds = ["trade", "connection", "monitor", "control"];
const coverage = {
  trade: "persisted_route_trade_records_page",
  connection: "persisted_connection_observations_not_full_spi_history",
  monitor: "durable_publication_running_totals_not_sdk_calls",
  control: "persisted_trading_control_changes",
};
const label = {
  point: "\u6d4b\u8bd5\u70b9", open: "\u5f00\u4ed3", close: "\u5e73\u4ed3", cancel: "\u64a4\u5355",
  funds: "\u8d44\u91d1\u4e0d\u8db3", position: "\u6301\u4ed3\u4e0d\u8db3", market: "\u5e02\u573a\u72b6\u6001\u9519\u8bef",
};
const sha = text => createHash("sha256").update(text, "utf8").digest("hex");
const safe = value => String(value ?? "null").replace(/[\x00-\x1f\x7f]/g, c => JSON.stringify(c).slice(1, -1));
const routeKey = r => JSON.stringify([r?.env, r?.broker_id, r?.gateway_id, r?.account_id]);
const doc = row => JSON.parse(row.body);
const payload = row => doc(row).payload || {};

function validateOptions(options) {
  const url = new URL(options.baseURL);
  if (!/^https?:$/.test(url.protocol) || url.username || url.password || url.search || url.hash || url.pathname !== "/") throw Error("base-url must be an HTTP(S) origin without credentials");
  if (!/^[A-Za-z0-9_-]{1,64}$/.test(options.account)) throw Error("invalid account");
  if (!/^\d{4}-\d{2}-\d{2}$/.test(options.date) || !Number.isFinite(Date.parse(options.date)) || new Date(options.date).toISOString().slice(0, 10) !== options.date) throw Error("invalid date");
}

function validateRow(row, route, kind) {
  const raw = row?.body;
  if (!row?.id || !Number.isFinite(Date.parse(row.at)) || typeof raw !== "string" || Buffer.byteLength(raw) !== row.body_bytes || sha(raw) !== row.body_sha256) throw Error("log body/time integrity failure");
  const d = doc(row), p = d.payload || {};
  if (p.account_id !== undefined && p.account_id !== route.account_id) throw Error("body account mismatch");
  if (d.routing && routeKey(d.routing) !== routeKey(route)) throw Error("body route mismatch");
  const prefix = `relay:test:v1:${route.broker_id}:${route.gateway_id}:`;
  const suffixes = kind === "connection" ? ["hb"] : kind === "monitor" ? ["cmd.trade"] : ["cmd.trade", "reply", "event"];
  if (kind === "control" ? row.stream !== "relay.local.trading_control" || d.schema_version !== "relay.trading_control_event.v1" : !suffixes.some(s => row.stream === prefix + s)) throw Error("physical stream mismatch");
  const categories = kind === "trade" ? ["command", "reply", "order", "fill"] : [kind];
  if (!categories.includes(row.category)) throw Error("log category mismatch");
  if (kind === "monitor") {
    const m = row.monitoring;
    if (m?.scope !== "relay_published_commands" || !/^\d{8}$/.test(m.trade_date) || ![m.submit_count, m.cancel_count].every(n => Number.isSafeInteger(n) && n >= 0)) throw Error("invalid monitoring counts");
  }
}

async function readLogs(options, request = fetch) {
  validateOptions(options);
  const result = {route: null, reads: [], rows: {trade: [], connection: [], monitor: [], control: []}};
  for (const kind of kinds) {
    let cursor = "";
    const cursors = new Set(), ids = new Set();
    for (let page = 0; ; page++) {
      if (page >= 100) throw Error("page budget reached; no complete export produced");
      const url = new URL("/futures-test/v1/futures/logs", options.baseURL);
      url.search = new URLSearchParams({account_id: options.account, kind, date: options.date, limit: "100", ...(cursor ? {cursor} : {})});
      const response = await request(url, {method: "GET", redirect: "error", cache: "no-store", signal: AbortSignal.timeout(15000)});
      if (!response.ok) throw Error(`log read failed: HTTP ${response.status}`);
      const b = await response.json(), p = b.data;
      if (b.ok !== true || p?.route?.env !== "test" || p.route.account_id !== options.account || !p.route.broker_id || !p.route.gateway_id || p.coverage !== coverage[kind] || !Array.isArray(p.items) || p.items.length > 100 || !Number.isFinite(Date.parse(p.read_at))) throw Error("invalid TEST log page");
      if (result.route && routeKey(p.route) !== routeKey(result.route)) throw Error("route changed between pages");
      result.route = p.route;
      result.reads.push({kind, page: page + 1, read_at: p.read_at, coverage: p.coverage, rows: p.items.length, connection_capture: p.connection_capture});
      for (const row of p.items) {
        validateRow(row, p.route, kind);
        if (ids.has(row.id)) throw Error("duplicate log ID across pages");
        ids.add(row.id);
        result.rows[kind].push(row);
      }
      cursor = p.next_cursor || "";
      if (!cursor) break;
      if (typeof cursor !== "string" || cursors.has(cursor) || !p.items.length) throw Error("invalid pagination cursor");
      cursors.add(cursor);
    }
  }
  return result;
}

function renderLog(data, options, exportedAt = new Date().toISOString()) {
  const {trade, connection, monitor, control} = data.rows;
  const lines = [], sections = [];
  const add = text => lines.push(text);
  const section = (title, rows) => {
    sections.push({title, line: lines.length + 1, records: rows.length});
    add(`================ ${title} ================`);
    if (!rows.length) add("[MISSING] No matching real record in this export. Not a test pass; no event was fabricated.");
    for (const row of rows) {
      const d = describe(row), b = doc(row), p = payload(row), n = p.native_ids || {}, diagnostic = row.diagnostic;
      add(`[${safe(d.at)} Asia/Shanghai] ${safe(d.kind)} | ${safe(d.action)} | ${safe(row.id)}`);
      add(`  account=${safe(data.route.account_id)} instrument=${safe(d.symbol)} intent=${safe(d.intent)}`);
      add(`  result=${safe(row.category === "monitor" ? monitoring(row).summary : d.result)}`);
      if (d.detail) add(`  detail=${safe(d.detail)}`);
      add(`  recorded_or_observed_at=${safe(row.at)} source_produced_at=${safe(d.produced)}`);
      if (row.category === "control") add(`  request_id=${safe(b.request?.idempotency_key)} revision=${safe(b.state?.revision)} operator_source=${safe(b.operator_source)}`);
      else if (row.category === "connection") add(`  session=${safe(row.session)} generation=${safe(row.generation)} disconnect_reason=${safe(row.reason)}`);
      else add(`  gateway_order_id=${safe(p.gateway_order_id)} OrderRef=${safe(n.order_ref)} OrderSysID=${safe(n.order_sys_id)}`);
      if (diagnostic) {
        add(`  native_ErrorID=${safe(diagnostic.native_error_code)} StatusMsg_embedded_code=${safe(diagnostic.embedded_code)}`);
        add(`  native_message=${safe(diagnostic.message)} source=${safe(diagnostic.source)} encoding=${safe(diagnostic.encoding)}`);
      }
      add(`  message_id=${safe(b.message_id)} origin_message_id=${safe(b.origin_message_id)}`);
      add(`  stream=${safe(row.stream)} entry_id=${safe(row.entry_id)}`);
      add(`  body_sha256=${row.body_sha256} bytes=${row.body_bytes}`);
      add("");
    }
  };
  add("relay\u671f\u8d27\u91cf\u5316\u4ea4\u6613\u7cfb\u7edf | LOCAL SYSTEM LOG | tests 30-33");
  add("Format: relay.futures.system_log_export.v1 | UTF-8");
  add(`Local file: ${safe(resolve(options.output))}`);
  add(`Exported at: ${exportedAt} | filter date: ${options.date} (Asia/Shanghai)`);
  add(`Route: ${routeKey(data.route)} | source: ${safe(options.baseURL)}/futures-test/v1/futures/logs`);
  add("Read-only export of real persisted records, not a new broker test or original process stdout.");
  add("30/33 highlight selected real order chains; appendix contains ALL pages read for this date.");
  add("Times are retained as received; recorded time and broker/source time are not interchangeable.");
  add("31 covers observed connection events only; generation changes or stale heartbeat do not prove disconnect/reconnect.");
  add("32 counts confirmed Relay publications per broker TradingDay, not SDK calls/fills. Historical thresholds are unknown; no past alarm is inferred.");
  add("33 preserves native ErrorID separately from numbers embedded in StatusMsg. null means unknown, not zero.");
  add("Pages are individually read, not a cross-page atomic snapshot. No broker/Redis writes, restart or new execution.");
  add("");

  // Only label a cancellation chain as local when its actual cancel command exists.
  const latest = rows => [...rows].sort((a, b) => Date.parse(b.at) - Date.parse(a.at))[0];
  const chain = row => row && payload(row).gateway_order_id ? trade.filter(r => payload(r).gateway_order_id === payload(row).gateway_order_id).sort((a,b) => Date.parse(a.at) - Date.parse(b.at)) : [];
  for (const [title, offsets] of [[label.open, ["O"]], [label.close, ["C", "CT", "CY"]]]) {
    const target = latest(trade.filter(r => r.category === "order" && payload(r).gateway_status === "filled" && offsets.includes(payload(r).offset_type)));
    section(`${label.point}30 ${title}`, chain(target));
  }
  const cancel = latest(trade.filter(r => r.category === "command" && r.action === "order.cancel" && r.state === "published"));
  section(`${label.point}30 ${label.cancel}`, chain(cancel));
  for (const [action, title] of [["login_success", "\u8fde\u63a5\u6210\u529f"], ["front_disconnected", "\u65ad\u5f00\u8fde\u63a5"], ["reconnect_success", "\u91cd\u8fde\u6210\u529f"]]) {
    section(`${label.point}31 ${title}`, connection.filter(r => r.action === action));
  }
  section(`${label.point}31 \u4ea4\u6613\u63a7\u5236 / \u6682\u505c\u4ea4\u6613 / \u6062\u590d\u4ea4\u6613`, [...control].sort((a,b)=>Date.parse(a.at)-Date.parse(b.at)));
  section(`${label.point}32 \u62a5\u5355\u7b14\u6570 / \u64a4\u5355\u7b14\u6570\u7edf\u8ba1`, [...monitor].sort((a,b) => Date.parse(a.at) - Date.parse(b.at)));
  for (const [title, match] of [[label.funds, /\u8d44\u91d1(?:\u4e0d\u8db3|\u4e0d\u591f)/], [label.position, /\u5e73\u4ed3\u91cf\u8d85\u8fc7\u6301\u4ed3\u91cf|\u6301\u4ed3\u4e0d\u8db3/], [label.market, /\u5e02\u573a\u72b6\u6001/]]) {
    const target = latest(trade.filter(r => r.category === "order" && payload(r).gateway_status === "rejected" && match.test(r.diagnostic?.message || "")));
    section(`${label.point}33 ${title}`, chain(target));
  }
  add("================ INDEX (1-based file line numbers) ================");
  for (const item of sections) add(`line=${item.line} records=${item.records} ${item.title}`);
  add("================ ORIGINAL RECORDS APPENDIX ================");
  add("Each JSON line contains the API row including body as a JSON string. Decode body, then hash its exact UTF-8 bytes; do not reserialize its object.");
  add(`export_metadata=${JSON.stringify({route:data.route, exported_at:exportedAt, date:options.date, reads:data.reads})}`);
  for (const kind of kinds) for (const row of data.rows[kind]) add(JSON.stringify({kind, row}));
  add("END OF EXPORT");
  return {text: lines.join("\n") + "\n", sections};
}

function saveLog(file, content) {
  const output = resolve(file);
  if (existsSync(output) || existsSync(output + ".sha256")) throw Error("output already exists; choose a new file, do not overwrite evidence");
  mkdirSync(dirname(output), {recursive: true, mode: 0o700});
  writeFileSync(output, content, {encoding: "utf8", flag: "wx", mode: 0o600});
  const digest = sha(content);
  writeFileSync(output + ".sha256", `${digest}  ${output}\n`, {flag: "wx", mode: 0o600});
  return {file: output, bytes: Buffer.byteLength(content), sha256: digest};
}

async function main() {
  const {values} = parseArgs({options: {"base-url": {type:"string", default:"http://127.0.0.1:9092"}, account:{type:"string"}, date:{type:"string"}, output:{type:"string"}, help:{type:"boolean"}}});
  if (values.help) {
    console.log("node scripts/export-futures-system-log.cjs --account ACCOUNT --date YYYY-MM-DD --output /absolute/new-file.log [--base-url http://127.0.0.1:9092]");
    return;
  }
  if (!values.account || !values.date || !values.output || !values.output.endsWith(".log")) throw Error("account, date and new .log output are required");
  const options = {baseURL:values["base-url"], account:values.account, date:values.date, output:values.output};
  const data = await readLogs(options), rendered = renderLog(data, options);
  console.log(JSON.stringify({...saveLog(options.output, rendered.text), counts:Object.fromEntries(kinds.map(k=>[k,data.rows[k].length])), sections:rendered.sections}));
}

module.exports = {readLogs, renderLog, saveLog, validateRow, validateOptions};
if (require.main === module) main().catch(error => {console.error(`Export failed: ${error.message}`); process.exitCode = 1;});
