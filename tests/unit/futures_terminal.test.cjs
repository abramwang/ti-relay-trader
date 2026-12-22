const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

const source = fs.readFileSync(path.join(__dirname, "../../cmd/relay-docs/web/static/trade-terminal.js"), "utf8");
function context(names, overrides = {}) {
  const ctx = vm.createContext({ URLSearchParams, Map, Set, testLedger: false, switchingAccount: false, ...overrides });
  for (const name of names) {
    const match = new RegExp(`^  (?:async )?function ${name}\\(`, "m").exec(source);
    assert.ok(match, name);
    const start = match.index;
    const rest = source.slice(start + match[0].length);
    const end = /^  (?:async )?function /m.exec(rest);
    vm.runInContext(source.slice(start, start + match[0].length + end.index), ctx);
  }
  return ctx;
}

function previewContext(request) {
  const picker = {value:"300052141"};
  const els = {
    futuresOrderPreviewButton:{disabled:false}, futuresOrderPreviewResult:{textContent:""},
    futuresOffset:{value:"O"}, qtyInput:{value:"1"}, priceInput:{value:"3000.000000001"},
  };
  const state = {side:"B", marketSnapshot:{security_id:"RB2701.SHFE",trading_day:20261119}};
  let expiry;
  const ctx = context(["futuresPreviewIntent", "syncFuturesOrderPreview", "previewFuturesOrder"], {
    state, els, byID:()=>picker, currentSecurityID:()=>"RB2701.SHFE", futuresMarketSelected:()=>true,
    isFuturesSecurityID:()=>true, request,
    window:{clearTimeout:()=>{}, setTimeout:fn=>{expiry=fn;return 1;}},
  });
  return {ctx,els,state,picker,expire:()=>expiry()};
}
function previewResponse(intent) {
  return {mode:"order_preview_only",intent,can_submit:false,command_published:false,
    account_permission_enabled:false,broker_accepting_submit:true,price_valid:true,
    blockers:["publication_not_connected","relay_account_read_only"],
    quote:{preparation:{valid_until:new Date(Date.now()+4000).toISOString(),market:{price_tick:"0.000000001"}}}};
}
function priceValidationContext() {
  const intent={account_id:"600102001",security_id:"A2701.DCE",trade_date:"20261208",trade_side:"B",offset_type:"O",hedge_type:"speculation",qty:2,price:"5195.5"};
  const nodes={futuresPriceError:{},futuresPriceRejection:{}};
  const input={value:intent.price,attributes:{},setCustomValidity(s){this.validationMessage=s;},setAttribute(k,v){this.attributes[k]=v;}};
  const state={}, metadata={price_tick:1};let submits=0,futures=true;
  const ctx=context(["exactPriceUnits","futuresPriceViolation","syncFuturesPriceValidation","rejectFuturesPrice","submitOrder"],{
    state,els:{priceInput:input,orderAccount:{value:intent.account_id}},byID:id=>nodes[id],
    futuresPreviewIntent:()=>intent,futuresMarketSelected:()=>futures,isFuturesSecurityID:()=>true,
    priceMetadataCandidates:()=>[metadata],updateRisk(){},window:{RelayFuturesExecution:{submit:()=>submits++}},
  });
  return {ctx,intent,metadata,nodes,input,state,submits:()=>submits,setFutures:v=>{futures=v;}};
}
test("futures tick check is exact, preserves price, and accepts decimal-equivalent multiples",()=>{
  const p=priceValidationContext();
  for(const [price,tick,invalid] of [["5195.5",1,true],["5195.000",1,false],["10.1",0.2,true],["10.20",0.2,false],
    ["10.001",0.005,true],["10.005",0.005,false],["100",5,false],["101",5,true],
    ["1.000000001","0.1",true],["1.000000001",1e-9,false],["100.00",10,false]]) {
    p.intent.price=price;p.metadata.price_tick=tick;
    assert.equal(Boolean(p.ctx.futuresPriceViolation()),invalid,`${price}/${tick}`);
    assert.equal(p.intent.price,price);
  }
  for(const value of ["1e3","NaN","-1","01","1.0000000001","9".repeat(65)])assert.equal(p.ctx.exactPriceUnits(value),null);
  p.intent.price="5195.5";delete p.metadata.price_tick;
  assert.equal(p.ctx.futuresPriceViolation(),null); // No fabricated tick; server still validates independently.
});
test("invalid price has persistent failure evidence, bypassed HTML submit still cannot call execution",async()=>{
  const p=priceValidationContext();p.ctx.syncFuturesPriceValidation();
  assert.match(p.input.validationMessage,/5195\.5.*最小变动价位 1/);
  assert.equal(p.input.attributes["aria-invalid"],"true");
  await p.ctx.submitOrder({preventDefault(){}});
  assert.equal(p.submits(),0);assert.match(p.nodes.futuresPriceRejection.textContent,/报单失败.*Relay 校验拒绝/);
  assert.match(p.nodes.futuresPriceRejection.textContent,/2 手 × 5195\.5/);
  assert.match(p.nodes.futuresPriceRejection.textContent,/未发送柜台/);
  p.ctx.syncFuturesPriceValidation();assert.equal(p.nodes.futuresPriceRejection.hidden,false);
  p.intent.price="5195";p.ctx.syncFuturesPriceValidation();
  assert.equal(p.nodes.futuresPriceError.hidden,true);assert.equal(p.nodes.futuresPriceRejection.hidden,true);
  assert.equal(p.input.validationMessage,"");
  await p.ctx.submitOrder({preventDefault(){}});assert.equal(p.submits(),1);
  p.intent.price="5195.5";p.ctx.rejectFuturesPrice();p.setFutures(false);p.ctx.syncFuturesPriceValidation();
  assert.equal(p.input.validationMessage,"");assert.equal(p.nodes.futuresPriceRejection.hidden,true);
});
test("order preview preserves decimal price, never submits, and expires visibly", async () => {
  const calls=[];
  const p=previewContext(async (path, options)=>{calls.push([path,options]);return previewResponse(options.body);});
  await p.ctx.previewFuturesOrder();
  assert.equal(calls.length,1);
  assert.equal(p.state.priceEdited,true);
  assert.equal(calls[0][0],"/v1/futures/orders/preview");
  assert.equal(calls[0][1].body.price,"3000.000000001");
  assert.equal(calls[0][1].body.trade_date,"20261119");
  assert.match(p.els.futuresOrderPreviewResult.textContent,/Relay权限：未开放/);
  assert.match(p.els.futuresOrderPreviewResult.textContent,/未发送订单/);
  p.expire();
  assert.match(p.els.futuresOrderPreviewResult.textContent,/已过期/);
});
test("editing an in-flight preview discards its late response", async () => {
  let finish, count=0;
  const p=previewContext((path, options)=>{count++;return new Promise(resolve=>{finish=()=>resolve(previewResponse(options.body));});});
  const pending=p.ctx.previewFuturesOrder();
  await p.ctx.previewFuturesOrder();
  assert.equal(count,1);
  p.picker.value="other-account";
  p.ctx.syncFuturesOrderPreview();
  finish(); await pending;
  assert.equal(p.els.futuresOrderPreviewResult.textContent,"委托已变更 · 待核对");
});
test("expired manual preview retains reference parameters without automatically checking again",async()=>{
  let requests=0;
  const p=previewContext(async(_,options)=>{
    requests++;
    const result=previewResponse(options.body);
    result.quote.preparation.market.price_source="manual_test_limit.v1";
    return result;
  });
  await p.ctx.previewFuturesOrder();p.expire();
  assert.match(p.els.futuresOrderPreviewResult.textContent,/3000\.000000001/);
  assert.match(p.els.futuresOrderPreviewResult.textContent,/核对时状态已过期.*发送时重新校验/);
  for(let i=0;i<20;i++)p.ctx.syncFuturesOrderPreview();
  assert.equal(requests,1);
  p.els.priceInput.value="3001";p.ctx.syncFuturesOrderPreview();
  assert.equal(p.els.futuresOrderPreviewResult.textContent,"委托已变更 · 待核对");
});
test("missing TradingDay never falls back to wall date and failures do not retry", async () => {
  let count=0;
  const p=previewContext(async ()=>{count++;throw new Error("market unavailable");});
  p.state.marketSnapshot=null;
  await p.ctx.previewFuturesOrder();
  assert.equal(count,0);
  p.state.marketSnapshot={security_id:"RB2701.SHFE",trading_day:20261119};
  await p.ctx.previewFuturesOrder();
  assert.equal(count,1);
  assert.match(p.els.futuresOrderPreviewResult.textContent,/核对失败.*未发送订单/);
});
test("unexpected permission or expired preview cannot look successful", async () => {
  for(const invalid of ["permit","expired"]){
    const p=previewContext(async (_,options)=>{
      const response=previewResponse(options.body);
      if(invalid==="permit")response.can_submit=true;
      else response.quote.preparation.valid_until=new Date(Date.now()-1000).toISOString();
      return response;
    });
    await p.ctx.previewFuturesOrder();
    assert.match(p.els.futuresOrderPreviewResult.textContent,/核对失败/);
  }
});
test("SHFE and CFFEX security identities do not rewrite source instrument ids", () => {
  const ctx = context(["isFuturesSecurityID"]);
  for (const id of ["AU2612.SHFE", "rb2701.shfe", "IF2612.CFFEX", "T2612.CFFEX", "L2612F.DCE", "TA701.CZCE", "SC2612.INE", "SI2701.GFEX"]) assert.ok(ctx.isFuturesSecurityID(id));
  for (const id of ["600000.SH", "510300.SH", "AU.SHFE", "IF2612.SH"]) assert.equal(ctx.isFuturesSecurityID(id), false);
});
test("price precision follows Meridian tick, including one-letter products", () => {
  const ctx = context(["isFuturesSecurityID", "priceDigitsForItem", "priceTickForItem"], {
    itemSecurityID: (item) => item.security_id,
    priceMetadataCandidates: (item) => [item],
  });
  for (const [tick, digits] of [[0.02, 2], [0.2, 1], [5, 0], [0.005, 3]]) {
    assert.equal(ctx.priceDigitsForItem({ security_id: "AU2612.SHFE", price_tick: tick }), digits);
  }
  assert.equal(ctx.priceDigitsForItem({ security_id: "510300.SH", price_decimals: 3 }), 3);
  assert.equal(ctx.priceDigitsForItem({ security_id: "AU2612.SHFE" }), 8);
});
test("SSE batches select newest observation and cannot regress after HTTP races", () => {
  const ctx = context(["latestFuturesSnapshot"]);
  const old = {security_id: "AU2612.SHFE", received_at: "2026-11-16T21:01:00+08:00", last: 800};
  const newest = {...old, received_at: "2026-11-16T21:03:00+08:00", last: 801};
  const other = {...newest, security_id: "IF2612.CFFEX"};
  assert.equal(ctx.latestFuturesSnapshot([old, newest, other], old.security_id), newest);
  assert.equal(ctx.latestFuturesSnapshot([old], old.security_id, newest), newest);
  assert.equal(ctx.latestFuturesSnapshot([], old.security_id, newest), newest);
  assert.equal(ctx.latestFuturesSnapshot([other], old.security_id), null);
});

test("empty futures responses are distinct from a pending quote or missing depth", () => {
  const state = {marketSnapshot:null,marketMeta:{count:0,process_running:true},marketError:""};
  const els = {depthBook:{innerHTML:""}};
  let security = "A2701.DCE";
  const ctx=context(["futuresQuoteQuality","renderDepthBook"], {
    state,els,futuresMarketSelected:()=>true,currentSecurityID:()=>security,escapeHTML:String,
    window:{RelayFuturesExecution:{manualTradeDate:()=>"20261207"}},
  });
  assert.equal(ctx.futuresQuoteQuality(null,{}).text,"等待行情");
  assert.match(ctx.futuresQuoteQuality(null,{count:0}).text,/未提供/);
  ctx.renderDepthBook();
  assert.match(els.depthBook.innerHTML,/A2701.DCE.*未提供.*人工限价/);
  state.marketSnapshot={security_id:security,last:5100};
  ctx.renderDepthBook();
  assert.match(els.depthBook.innerHTML,/无有效盘口/);
  state.marketSnapshot=null;state.marketError="行情流断开";
  ctx.renderDepthBook();
  assert.match(els.depthBook.innerHTML,/行情流断开/);
  security="";ctx.renderDepthBook();
  assert.match(els.depthBook.innerHTML,/请选择期货合约/);
});

test("same-contract empty quote refresh preserves an entered manual limit", async () => {
  const state={quoteSeq:0,quoteSecurityID:"A2701.DCE",marketSnapshot:null,marketMeta:{count:0},marketError:"",priceEdited:true};
  const els={priceInput:{value:"5179.000"}};
  const ctx=context(["loadQuoteForInput","applyQuotePrice"],{
    state,els,normalizeSecurityID:String,currentSecurityID:()=>"A2701.DCE",isFuturesSecurityID:()=>true,
    splitSecurityID:()=>({exchange:"DCE"}),renderQuote(){},renderDepthBook(){},updateRisk(){},connectQuoteStream(){},
    loadFuturesInstruments:async()=>[],request:async()=>({data:[],meta:{count:0,process_running:true}}),
    latestFuturesSnapshot:()=>null,adoptFuturesChartDate(){},pushLog(){},marketErrorMessage:e=>e.message,
    quoteOrderPrice:()=>NaN,syncFuturesOrderPreview(){},
  });
  await ctx.loadQuoteForInput();
  await ctx.loadQuoteForInput();
  assert.equal(els.priceInput.value,"5179.000");
  assert.equal(state.priceEdited,true);
  assert.equal(state.marketSnapshot,null);
  state.quoteSecurityID="M2701.DCE";
  await ctx.loadQuoteForInput();
  assert.equal(els.priceInput.value,"");
  assert.equal(state.priceEdited,false);
});
test("catalog uses authoritative instruments and follows pagination", async () => {
  const calls = [];
  const ctx = context(["loadFuturesInstruments", "isFuturesSecurityID"], {
    state: { instrumentCache: new Map() }, els: {}, currentBusinessDate: () => "20261116",
    splitSecurityID: (id) => { const [symbol, exchange] = id.split("."); return { symbol, exchange }; },
    futuresDisplayName: (item) => item.instrument_name, registerInstrument: () => {},
    request: async (url) => {
      calls.push(url);
      return { data: [{ security_id: calls.length === 1 ? "AU2612.SHFE" : "IF2612.CFFEX", instrument_name: "官方名称", price_tick: 0.2 }], meta: { next_cursor: calls.length === 1 ? "p2" : "" } };
    },
  });
  const rows = await ctx.loadFuturesInstruments();
  assert.equal(rows.length, 2);
  assert.equal(rows[0].name, "官方名称");
  assert.ok(calls.every((url) => url.startsWith("/v1/meridian/futures/instruments?")));
  assert.match(calls[0], /trading_statuses=active%2Cactive_observed/);
  assert.doesNotMatch(calls[0], /exchange_ids=/);
  assert.match(calls[1], /cursor=p2/);
  await ctx.loadFuturesInstruments();
  assert.equal(calls.length, 2);
});
test("catalog duplicate cursor fails rather than silently truncating", async () => {
  const ctx = context(["loadFuturesInstruments"], {
    state: { instrumentCache: new Map() }, currentBusinessDate: () => "20261116",
    request: async () => ({ data: [], meta: { next_cursor: "same" } }),
  });
  await assert.rejects(ctx.loadFuturesInstruments("SHFE"), /游标重复/);
  assert.equal(ctx.state.instrumentCache.size, 0);
});
test("night session date updates chart only, respects manual dates", () => {
  const state = { futuresChartManualDate: false, defaultTradeDate: "20261116" };
  const els = { chartTradeDateInput: { value: "20261116" }, ordersTradeDate: { value: "20261116" } };
  const ctx = context(["adoptFuturesChartDate"], {
    state, els, compactDate: String, futuresMarketSelected: () => true, scheduleTradeChartLoad: () => {},
  });
  ctx.adoptFuturesChartDate(20261117);
  assert.equal(els.chartTradeDateInput.value, "20261117");
  assert.equal(els.ordersTradeDate.value, "20261116");
  assert.equal(state.defaultTradeDate, "20261116");
  state.futuresChartManualDate = true;
  ctx.adoptFuturesChartDate(20261118);
  assert.equal(els.chartTradeDateInput.value, "20261117");
});
test("night chart labels keep natural date and ordering", () => {
  const ctx = context(["isFuturesSecurityID", "barChartLabel", "shortDateTime", "compareBarRows", "barRowTimeValue"], { state: {} });
  const night = { security_id: "AU2612.SHFE", datetime: "2026-11-16T21:01:00+08:00" };
  const day = { security_id: "AU2612.SHFE", datetime: "2026-11-17T09:01:00+08:00" };
  assert.equal(ctx.barChartLabel(night), "11-16 21:01");
  assert.equal(ctx.barChartLabel(day), "11-17 09:01");
  assert.ok(ctx.compareBarRows(night, day) < 0);
});
test("futures source timestamps display Shanghai time rather than slicing UTC", () => {
  const ctx=context(["futuresDateTime"]);
  assert.equal(ctx.futuresDateTime("2026-11-18T23:33:14Z"),"2026-11-19 07:33:14");
  assert.equal(ctx.futuresDateTime("2026-11-19T07:33:14+08:00"),"2026-11-19 07:33:14");
  assert.equal(ctx.futuresDateTime("2026-11-19 07:33:14"),"--");
});
test("a query-enabled TEST ledger or account switch cannot submit even via the form handler", async () => {
  for (const switchingAccount of [false, true]) {
    let writes = 0;
    const ctx = context(["submitOrder"], {
      testLedger: !switchingAccount, switchingAccount, testQueryButton: {}, controls: null,
      els: { orderAccount: { value: "paper" } }, state: {},
      futuresMarketSelected: () => true, rejectFuturesPrice: () => false, futuresPreviewIntent: () => ({}),
      window: { RelayFuturesExecution: { submit: () => writes++ } }, updateRisk: () => {},
      request: async () => { writes++; },
    });
    await ctx.submitOrder({ preventDefault() {} });
    assert.equal(writes, 0);
  }
});
test("autocomplete does not replace an unfinished or conflicting exchange with the inferred market", async () => {
  const els = {symbolInput: {value: ""}, exchangeInput: {value: "SZ"}};
  let hidden = 0;
  const ctx = context(["normalizeSymbol", "normalizeExchangeCode", "splitSecurityID", "currentSecurityID", "loadSymbolSuggestions"], {
    els, hideSuggestions: () => hidden++
  });
  for (const value of ["000001.", "000001.S", "000001.SH", "000001.SZ.SZ"]) {
    els.symbolInput.value = value;
    await ctx.loadSymbolSuggestions();
  }
  assert.equal(hidden, 4);
});
test("stock orders use the selected exchange once and preserve leading zeros", async () => {
  const sent = [];
  const els = {
    orderAccount: {value: "fixture"}, symbolInput: {value: ""}, exchangeInput: {value: "SZ"},
    qtyInput: {value: "100"}, priceInput: {value: "10.12"}, submitOrderButton: {}
  };
  const ctx = context(["normalizeSymbol", "normalizeExchangeCode", "splitSecurityID", "currentSecurityID",
    "setSymbolFromSecurityID", "sendSecurityOrder", "submitOrder"], {
    byID: () => ({value: "limit"}), newOrderID: () => "unique-" + sent.length, AbortSignal,
    els, state: {side: "B"}, accountTradingEnabled: () => true, futuresMarketSelected: () => false,
    showToast() {}, pushLog() {}, updateRisk() {}, refreshNow() {}, formatTime() {},
    request: async (path, opts) => {
      assert.equal(path, "/v1/orders");
      sent.push([opts.body.symbol, opts.body.exchange]);
      return {account_id:"fixture", action:"order.submit", order:opts.body, message_id:"m", stream_id:"1-0", idempotency_key:opts.body.idempotency_key};
    }
  });
  const submit = () => ctx.submitOrder({preventDefault() {}});
  for (const input of ["000001", "000001.SZ", "000001.sz"]) {
    els.symbolInput.value = input;
    await submit();
  }
  assert.deepEqual(sent, Array(3).fill(["000001", "SZ"]));
  for (const input of ["000001.", "000001.S", "000001.SH", "000001.SZ.SZ", "00-0001.SZ"]) {
    els.symbolInput.value = input;
    await submit();
  }
  assert.equal(sent.length, 3);
  ctx.setSymbolFromSecurityID("A2701.DCE");
  assert.equal(els.symbolInput.value, "A2701.DCE");
  assert.equal(els.exchangeInput.value, "DCE");
  assert.equal(ctx.currentSecurityID(), "A2701.DCE");
});
test("paper and live securities use one order API, with no alternate write on failure", async () => {
  for (const testLedger of [true, false]) {
    const sent = [];
    const ctx = context(["apiURL", "request", "sendSecurityOrder"], {
      testLedger, selectedID:"fixture", state:{activeAccount:"fixture"}, scopedTerminal:true, terminalPrefix:"",
      document:{body:{dataset:{standardReads:"true"}}}, controls:{unifiedOrders:()=>true}, AbortSignal,
      fetch:async (path, init) => {
        const body = JSON.parse(init.body);
        sent.push({path,body});
        return {ok:true,text:async()=>JSON.stringify({ok:true,data:{
          account_id:"fixture", action:body.cancel_id?"order.cancel":"order.submit",
          message_id:"m",stream_id:"5-0",order:body,idempotency_key:body.idempotency_key,cancel_id:body.cancel_id
        }})};
      }
    });
    const a = {action:"submit",id:"abc",order:{method:"limit", security:"000001.SZ",qty:"100",price:"11.02",side:"S"}};
    await ctx.sendSecurityOrder("fixture",a);
    await ctx.sendSecurityOrder("fixture",{action:"cancel",id:"def",target:"hx-abc"});
    assert.deepEqual(sent.map(x=>x.path),["/v1/orders","/v1/orders/hx-abc/cancel"]);
    assert.deepEqual(sent.map(x=>x.body.idempotency_key),["order:fixture:hx-abc","cancel:fixture:hx-def"]);
    assert.equal(sent[0].body.trade_side,"S");
    await assert.rejects(ctx.sendSecurityOrder("fixture",{...a,order:{...a.order,qty:"100.2"}}), /数量/);
    if (testLedger) {
      await assert.rejects(ctx.sendSecurityOrder("different",a), /不可执行/);
      await assert.rejects(ctx.request("/v1/orders/batch",{method:"POST",body:{account_id:"fixture"}}), /不可执行/);
      ctx.controls.unifiedOrders=()=>false;
      await assert.rejects(ctx.sendSecurityOrder("fixture",a), /不可执行/);
      ctx.controls.unifiedOrders=()=>true;
    }
    ctx.fetch=async path=>{sent.push({path});throw new Error("unknown");};
    await assert.rejects(ctx.sendSecurityOrder("fixture",a), /unknown/);
    assert.equal(sent.length,3);
  }
});
test("manual futures submission cannot fall through to the stock endpoint", async () => {
  let writes = 0;
  const ctx = context(["submitOrder"], {
    els: { orderAccount: { value: "00030484" } }, state: {}, window:{},
    futuresMarketSelected: () => true, rejectFuturesPrice: () => false, updateRisk: () => {}, showToast: () => {},
    request: async () => { writes++; },
  });
  await ctx.submitOrder({ preventDefault() {} });
  assert.equal(writes, 0);
});
test("upstream market failure remains actionable", () => {
  const ctx = context(["marketErrorMessage"]);
  assert.equal(ctx.marketErrorMessage({ message: "proxy failed", payload: { error: { detail: { error: { code: "archive_incomplete", message: "归档未通过门禁" } } } } }), "archive_incomplete · 归档未通过门禁");
});
test("futures chart never queries stock account markers", async () => {
  const state = { activeAccount: "00030484", chartOrders: [1], chartFills: [1] };
  const ctx = context(["loadChartMarkers", "isFuturesSecurityID"], { state });
  await ctx.loadChartMarkers("AU2612.SHFE", "20261117");
  assert.equal(state.chartOrders.length, 0);
  assert.equal(state.chartFills.length, 0);
});

function barsContext(overrides = {}) {
  return context(["loadBarsFor", "syncFuturesBarsScope", "isFuturesSecurityID", "marketErrorMessage", "futuresBarsErrorMessage"], {
    state: { barsSeq: 0, marketSnapshot: {trading_day: "20261117"}, marketMeta: {process_running: true, stale_data: true} },
    els: { futuresBarsScope: {value: "auto"}, minuteChartStatus: {} },
    normalizeSecurityID: String, compactDate: String,
    currentSecurityID: () => "AU2612.SHFE", defaultQueryDate: () => "20261116",
    isCurrentBusinessDate: (value) => value === "20261116",
    effectiveBarsTradeDate: (value) => value, syncBarsInputs: () => {},
    renderBars: () => {}, pushLog: () => {}, showToast: () => {},
    ...overrides,
  });
}
test("night bar query uses TradingDay, not wall date or equity hours, and follows pages", async () => {
  const calls = [];
  const ctx = barsContext({request: async (url) => {
    calls.push(url);
    return {data: [{security_id: "AU2612.SHFE"}], meta: {next_cursor: calls.length === 1 ? "p2" : ""}};
  }});
  await ctx.loadBarsFor({source: "trade", tradeDate: "20261117", startTime: "09:30:00", endTime: "15:00:00"});
  assert.equal(ctx.state.barsRows.length, 2);
  assert.match(calls[0], /data_scope=auto/);
  assert.match(calls[0], /trade_date=20261117/);
  assert.doesNotMatch(calls[0], /start_time|end_time/);
  assert.match(calls[1], /cursor=p2/);
});
test("automatic futures bars leave source selection to Meridian for all dates and capture states", async () => {
  for (const security of ["M2701.DCE", "L2701F.DCE", "AU2612.SHFE", "IF2612.CFFEX"]) {
    for (const processRunning of [true, false]) {
      for (const tradeDate of ["20261116", "20261117"]) {
        const calls = [];
        const ctx = barsContext({currentSecurityID: () => security, request: async url => {
          calls.push(new URL(url, "http://localhost"));
          return {data: [{security_id: security, close: 123}], meta: {read: {finality: "provisional"}}};
        }});
        ctx.state.marketMeta.process_running = processRunning;
        await ctx.loadBarsFor({source: "trade", tradeDate});
        assert.equal(calls.length, 1);
        assert.equal(calls[0].searchParams.get("data_scope"), "auto");
        assert.equal(calls[0].searchParams.get("trade_date"), tradeDate);
        assert.equal(ctx.state.barsRows.length, 1);
        assert.equal(ctx.state.barsMeta.read.finality, "provisional");
      }
    }
  }
});
test("DCE disables unsupported realtime HTTP bars and restores it for other markets", async () => {
  const select = {value: "realtime", options: [{value: "auto"}, {value: "realtime"}, {value: "historical"}]};
  const calls = [];
  const ctx = barsContext({
    els: {futuresBarsScope: select, minuteChartStatus: {}}, currentSecurityID: () => "M2701.DCE",
    request: async url => {calls.push(url); return {data: [], meta: {}};},
  });
  await ctx.loadBarsFor({source: "trade", tradeDate: "20261117"});
  assert.match(calls[0], /data_scope=auto/);
  assert.equal(select.value, "auto");
  assert.equal(select.options[1].disabled, true);
  select.value = "historical";
  assert.equal(ctx.syncFuturesBarsScope("M2701.DCE"), "historical");
  ctx.syncFuturesBarsScope("AU2612.SHFE");
  assert.equal(select.options[1].disabled, false);
  select.value = "realtime";
  assert.equal(ctx.syncFuturesBarsScope("AU2612.SHFE"), "realtime");
});
test("provisional bars are not presented as complete archives", () => {
  const ctx = context(["futuresBarsReadLabel"]);
  for (const read of [{provisional: true}, {finality: "provisional"}, {finality: "mixed"}]) {
    assert.match(ctx.futuresBarsReadLabel({read}), /暂定分钟.*非完整归档/);
  }
  assert.equal(ctx.futuresBarsReadLabel({read: {finality: "archived"}}), "已归档");
  assert.equal(ctx.futuresBarsReadLabel({}), "");
});
test("explicit archive choice is retained and errors clear old candles", async () => {
  const calls = [];
  const ctx = barsContext({
    els: {futuresBarsScope: {value: "historical"}, minuteChartStatus: {}},
    request: async (url) => { calls.push(url); throw new Error("archive_incomplete"); },
  });
  ctx.state.barsRows = [{close: 123}];
  await ctx.loadBarsFor({source: "trade", tradeDate: "20261117"});
  assert.match(calls[0], /data_scope=historical/);
  assert.equal(ctx.state.barsRows.length, 0);
  assert.equal(ctx.state.barsError, "archive_incomplete");
});
test("old contract HTTP result cannot overwrite new contract chart", async () => {
  let resolve;
  const ctx = barsContext({request: () => new Promise((r) => {resolve = r;})});
  const pending = ctx.loadBarsFor({source: "trade", tradeDate: "20261117"});
  ctx.state.barsSeq++;
  ctx.state.barsRows = [{security_id: "IF2612.CFFEX", close: 4000}];
  resolve({data: [{security_id: "AU2612.SHFE", close: 800}], meta: {}});
  await pending;
  assert.equal(ctx.state.barsRows[0].security_id, "IF2612.CFFEX");
});

test("DCE searches native codes, F suffix and Chinese names without changing the source", async () => {
  const instruments = [
    {symbol:"L2701",security_id:"L2701.DCE",source_instrument_id:"l2701",name:"聚乙烯",product_id:"L"},
    {symbol:"L2701F",security_id:"L2701F.DCE",source_instrument_id:"l2701F",name:"聚乙烯月均价",product_id:"L-F"},
    {symbol:"M2701",security_id:"M2701.DCE",source_instrument_id:"m2701",name:"豆粕",product_id:"M"},
  ];
  for (const [query,want] of [["l2701F","L2701F.DCE"],["豆粕","M2701.DCE"],["l-f","L2701F.DCE"],["m2701.DCE","M2701.DCE"]]) {
    const ctx = context(["normalizeSymbol", "normalizeExchangeCode", "splitSecurityID", "currentSecurityID", "loadSymbolSuggestions"], {
      state:{suggestionSeq:0}, els:{symbolInput:{value:query}, exchangeInput:{value:"DCE"}},
      futuresMarketSelected:()=>true, loadFuturesInstruments:async exchange=>{assert.equal(exchange,"DCE");return instruments;},
      instrumentSuggestion:item=>item, renderSymbolSuggestions:()=>{}, pushLog:()=>{},
    });
    await ctx.loadSymbolSuggestions();
    assert.equal(ctx.state.symbolSuggestions.length,1);
    assert.equal(ctx.state.symbolSuggestions[0].security_id,want);
  }
  assert.equal(instruments[1].source_instrument_id,"l2701F");
});

test("DCE recovered diagnostics do not imply current quarantine or live prices", () => {
  const ctx=context(["futuresQuoteQuality"]);
  const now=Date.parse("2026-11-23T10:00:00+08:00");
  const snapshot={security_id:"M2701.DCE",exchange_timestamp:"2026-11-23T10:00:00+08:00",received_at:"2026-11-23T10:00:00+08:00"};
  const meta={quarantined_snapshot_count:250,recovered_bootstrap_count:250,selected_quarantine_count:0};
  assert.equal(ctx.futuresQuoteQuality(snapshot,meta,"",now).warning,false);
  for (const value of [1,-1,null,"0"]) assert.match(ctx.futuresQuoteQuality(snapshot,{...meta,selected_quarantine_count:value},"",now).text,/隔离/);
  for(const stale of [{...meta,stale_data:true},{...meta,process_running:false}]) assert.match(ctx.futuresQuoteQuality(snapshot,stale,"",now).text,/非实时/);
  assert.match(ctx.futuresQuoteQuality(snapshot,meta,"",now+6000).text,/非实时/);
  assert.match(ctx.futuresQuoteQuality(snapshot,meta,"行情流断开",now+6000).text,/断开/);
});

test("paged futures catalog pins publication and refuses a mixed directory", async () => {
  for(const changed of [false,true]){
    const urls=[];
    const ctx=context(["loadFuturesInstruments","isFuturesSecurityID"],{
      state:{instrumentCache:new Map()},els:{},currentBusinessDate:()=>"20261123",registerInstrument:()=>{},futuresDisplayName:()=>"豆粕",
      splitSecurityID:id=>({symbol:id.split(".")[0],exchange:"DCE"}),
      request:async url=>{urls.push(url);return {data:[{security_id:"M2701.DCE",source_instrument_id:"m2701"}],meta:{publication_snapshot_id:urls.length===2&&changed?"other":"frozen",next_cursor:urls.length===1?"p2":""}};},
    });
    if(changed) await assert.rejects(ctx.loadFuturesInstruments("DCE"),/目录版本变化/);
    else assert.equal((await ctx.loadFuturesInstruments("DCE"))[0].source_instrument_id,"m2701");
    assert.match(urls[1],/publication_snapshot_id=frozen/);
    assert.equal(ctx.state.instrumentCache.size,changed?0:1);
  }
});

test("DCE missing minute bars remain unavailable, with original evidence retained", async () => {
  const upstream={error:{code:"invalid_argument",message:"期货 security_id 必须形如 IF2609.CFFEX 或 AU2612.SHFE"}};
  const err=Object.assign(new Error("meridian futures request failed"),{payload:{error:{detail:upstream}}});
  const ctx=barsContext({currentSecurityID:()=>"M2701.DCE",request:async()=>{throw err;}});
  ctx.state.barsRows=[{security_id:"AU2612.SHFE",close:800}];
  await ctx.loadBarsFor({source:"trade",tradeDate:"20261123"});
  assert.equal(ctx.state.barsRows.length,0);
  assert.match(ctx.state.barsError,/大商所分钟线尚未发布/);
  assert.match(ctx.state.barsErrorDetail,/invalid_argument/);
  assert.match(ctx.futuresBarsErrorMessage(err,"AU2612.SHFE"),/invalid_argument/);
});
