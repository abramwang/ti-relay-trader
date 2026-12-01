const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const test = require("node:test");
const source = fs.readFileSync("cmd/relay-docs/web/static/futures-account.js", "utf8");

function context(action = "order.list.query") {
  const c = vm.createContext({action});
  vm.runInContext(source.slice(source.indexOf("  const text ="), source.indexOf("  function render()")), c);
  return c;
}
function query(action = "order.list.query") {
  return {action, state:"facts_ready", response_validated:true, response_persisted:true, reviewed:false, business_published:false,
    facts:{representation:"ctp.query_facts.v1", raw_completed:true, facts_complete:true, ledger_eligible:false, risk_eligible:false,
      coverage:{scope:"whole_result", raw_rows:1, observed_rows:1, mapped_rows:0, unresolved_rows:1},
      items:[{observation_id:"synthetic-observation", source_index:0,
        native:{collected_at:"2026-12-01T10:31:07Z", fields_hex:{RequestID:"00000000"}},
        values:{symbol:"m2701", exchange:"DCE", native_ids:{order_sys_id:"", order_ref:"000000000016"},
          limit_price:"1234.12345678", order_qty:2, cum_filled_qty:0, leaves_qty:2, trade_side:"B", offset_type:"CT"},
        quality:{state:"unresolved", association:"unassociated", issues:["missing_order_sys_id"]}, ledger_eligible:false, risk_eligible:false}]}};
}
function value(data, column) { return data.rows[0][data.columns.indexOf(column)]; }

test("facts are observations, not snapshots or local orders", () => {
  const c=context(), q=query(), before=structuredClone(q);
  assert.equal(c.factsDisplayable(q),true);
  assert.equal(c.tableData(q).rows.length,0);
  const data=c.factTableData(q);
  assert.equal(data.rows.length,1);
  assert.equal(data.rows[0].fact,q.facts.items[0]);
  assert.equal(data.rows[0].cancelTarget,undefined);
  assert.equal(data.columns.includes("操作"),false);
  assert.equal(value(data,"柜台委托号").display,"--");
  assert.equal(value(data,"OrderRef").display,"000000000016");
  assert.equal(value(data,"价格").display,"1234.12345678");
  assert.equal(value(data,"已成交").display,"0");
  assert.equal(value(data,"开平").display,"平今");
  assert.match(value(data,"采集时间（东八区）").display,/18:31:07/);
  assert.deepEqual(q,before);
});

test("incomplete, invalid and business-eligible facts cannot be displayed", () => {
  const c=context();
  const edits=[q=>{q.state="collecting";},q=>{q.state="invalid";},q=>{q.response_validated=false;},
    q=>{q.facts.facts_complete=false;},q=>{q.facts.raw_completed=null;},q=>{q.facts.coverage.raw_rows=2;},
    q=>{q.facts.coverage.mapped_rows=-1;q.facts.coverage.unresolved_rows=2;},q=>{q.facts.coverage.observed_rows=0;},
    q=>{q.facts.coverage.scope="page";},q=>{q.facts.ledger_eligible=true;},q=>{q.facts.risk_eligible=true;},
    q=>{q.facts.items[0].risk_eligible=true;},q=>{q.facts.items[0]=null;},q=>{q.facts.items[0].ledger_eligible=true;},
    q=>{q.action="account.positions.query";},q=>{q.facts.representation="unknown";}];
  for(const edit of edits){const q=query();edit(q);assert.equal(c.factsDisplayable(q),false);assert.equal(c.factTableData(q).rows.length,0);}
});

test("unknown asset scope preserves known balances without rounding or risk eligibility", () => {
  const c=context("account.asset.query"),q=query("account.asset.query");
  q.facts.items[0].values={futures:{scope:{account_id:"990000000001",currency_id:"CNY",biz_type:null},scope_verified:false,balance:"900000000000.12345678",available:"0",curr_margin:null}};
  q.facts.items[0].quality={state:"unresolved",association:"not_applicable",issues:["unknown_biz_type"]};
  const data=c.factTableData(q);
  assert.equal(value(data,"业务类型").display,"未知");
  assert.equal(value(data,"权益 Balance").display,"900000000000.12345678");
  assert.equal(value(data,"可用（未核验）").display,"0");
  assert.equal(value(data,"保证金").display,"--");
  assert.equal(value(data,"范围确认").display,"未核验");
  assert.equal(value(data,"待核验原因").display,"业务范围未知");
});

test("unknown fills and raw-only rows do not acquire an economic ID or invented values", () => {
  const c=context("fill.list.query"),q=query("fill.list.query");
  q.facts.items[0].values={native_ids:{trade_id:"000451"},qty:1,fee:null,fee_complete:false,native_trade_type:null};
  q.facts.items[0].quality.issues=["unknown_trade_type","new_diagnostic"];
  const data=c.factTableData(q);
  assert.equal(value(data,"TradeID").display,"000451");
  assert.equal(value(data,"费用").display,"--");
  assert.equal(value(data,"费用完整").display,"未完整");
  assert.equal(value(data,"待核验原因").display,"成交类型未知 / new_diagnostic");
  assert.equal(q.facts.items[0].values.fill_id,undefined);
  q.facts.items[0].values=null;
  assert.equal(value(c.factTableData(q),"数量（手）").display,"--");
  assert.equal(value(c.factTableData(q),"价格").display,"--");
});

test("mapped rows remain isolated and filtering does not change coverage or raw evidence", () => {
  const c=context(),q=query();
  const mapped=structuredClone(q.facts.items[0]);mapped.source_index=1;mapped.observation_id="other";
  mapped.quality={state:"mapped",association:"verified",issues:[]};q.facts.items.push(mapped);
  q.facts.coverage={scope:"whole_result",raw_rows:2,observed_rows:2,mapped_rows:1,unresolved_rows:1};
  const before=structuredClone(q);
  assert.equal(c.factTableData(q).rows.length,2);
  assert.equal(c.factTableData(q,"unresolved").rows.length,1);
  assert.equal(c.factTableData(q,"unresolved").rows[0].fact,q.facts.items[0]);
  assert.deepEqual(q,before);
});

test("nonpersisted complete API observations and explicit complete-empty facts stay distinct", () => {
  const c=context(),q=query();q.response_persisted=false;
  assert.equal(c.factsDisplayable(q),true);
  q.facts.items=[];q.facts.coverage={scope:"whole_result",raw_rows:0,observed_rows:0,mapped_rows:0,unresolved_rows:0};
  assert.equal(c.factsDisplayable(q),true);assert.equal(c.factTableData(q).rows.length,0);
  q.state="awaiting_reply";assert.equal(c.factsDisplayable(q),false);
});

test("local order view never merges facts into its cancel targets", () => {
  const c=context(),q=query(),row={gateway_order_id:"relay-web-order-local",gateway_status:"working"};
  const view=c.orderObservation({local_orders:[row]},q);
  assert.equal(view.orders.length,1);assert.equal(view.orders[0],row);
  assert.equal(q.orders,undefined);assert.equal(q.facts.items.length,1);
});
