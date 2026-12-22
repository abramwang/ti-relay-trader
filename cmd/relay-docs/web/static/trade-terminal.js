(() => {
  const terminalPrefix = document.body?.dataset?.terminalPrefix || "";
  const futuresOnly = terminalPrefix === "/futures-test";
  const scopedTerminal = !futuresOnly && Boolean(document.body.dataset.testDirectory);
  const testLedger = scopedTerminal && document.body.dataset.testLedger === "true";
  const ledgerNotifications = testLedger && document.body.dataset.ledgerEvents === "true";
  const testQueryButton = ledgerNotifications && byID("testQueryButton");
  const selectedID = scopedTerminal ? document.body.dataset.selectedAccount : "";
  const ledgerViews = ["trade", "asset", "orders", "logs"];
  let switchingAccount = false;
  let controls;
  const state = {
    accounts: [],
    activeAccount: "",
    environment: "unknown",
    asset: null,
    positions: [],
    ledgerPositionsFailed: false,
    allPositions: [],
    allPositionsAccount: "",
    allPositionsLoadedDate: "",
    positionStatsDirty: true,
    positionStatsSeq: 0,
    metricFills: [],
    metricFillsAccount: "",
    metricFillsLoadedDate: "",
    metricFillsDirty: true,
    metricFillsSeq: 0,
    orders: [],
    fills: [],
    transfers: [],
    ordersPage: { cursor: "", previous: [], next: "", page: 1, pageSize: 50 },
    loadedOrdersDay: "",
    fillsPage: { cursor: "", previous: [], next: "", page: 1, pageSize: 50 },
    transfersPage: { cursor: "", previous: [], next: "", page: 1, pageSize: 50 },
    positionsPage: { cursor: "", previous: [], next: "", page: 1, pageSize: 50 },
    selectedOrderID: "",
    selectedTab: "orders",
    side: "B",
    logs: [],
    lastPayload: {},
    orderSignatures: new Map(),
    changedOrders: new Map(),
    marketSnapshot: null,
    marketMeta: null,
    marketError: "",
    futuresChartManualDate: false,
    barsSeq: 0,
    symbolSuggestions: [],
    instrumentCache: new Map(),
    instrumentBySecurityID: new Map(),
    instrumentMisses: new Map(),
    activeSuggestion: -1,
    suggestionSeq: 0,
    symbolSuggestionTimer: 0,
    quoteInputTimer: 0,
    quoteSeq: 0,
    quoteSecurityID: "",
    quoteEventSource: null,
    quoteEventSourceKey: "",
    quoteStreamErrorAt: 0,
    priceEdited: false,
    activeView: "trade",
    performanceSummary: null,
    performanceSeries: [],
    performanceCycleReview: null,
    performanceCycleError: "",
    performanceCycleLoading: false,
    performanceCyclePage: 0,
	performanceCycleDailyPage: 0,
	attributionReviewPage: 0,
    performanceDaily: null,
    performanceContribution: null,
    performanceTradeQuality: null,
    performanceCostLedger: null,
    performanceTableView: "contributions",
    performanceEconomicNAV: null,
    performanceNAVReconciliation: null,
    performanceChart: null,
    performanceShowCapitalReference: false,
    performanceLoadSeq: 0,
    performanceAbortController: null,
    performanceReviewBusy: false,
    performanceReviewSettingsError: "",
    performanceLoaded: false,
    performanceDetailsLoading: false,
    performanceError: "",
    performanceSelectedDate: "",
    performanceSeriesFallback: false,
    performanceRangeMode: "default",
    performanceDefaultRange: null,
    performanceSettings: null,
    feeRules: [],
    cashLedgerEntries: [],
    navBaselines: [],
    reverseRepo: null,
    performanceSettingsLoaded: false,
    performanceSettingsError: "",
    barsRows: [],
    barsMeta: null,
    barsSecurityID: "",
    barsTradeDate: "",
    barsLoaded: false,
    barsError: "",
    barsErrorDetail: "",
    defaultTradeDate: "",
    defaultTradeDateSource: "",
    lastDefaultTradeDate: "",
    chartOrders: [],
    chartFills: [],
    minuteChart: null,
    systemStatus: null,
    initialized: false,
    eventSource: null,
    eventSourceAccount: "",
    streamConnected: false,
    positionQuotes: new Map(),
    positionQuoteStreams: [],
    positionQuoteStreamKey: "",
    positionQuoteLive: false,
    positionQuoteStreamErrorAt: 0,
    streamRefreshTimer: 0,
    streamRetryTimer: 0,
    chartMarkerRefreshTimer: 0,
    chartLoadTimer: 0,
    chartAutoRefreshTimer: 0,
    chartAutoRefreshRunning: false,
    chartAutoRefreshErrorAt: 0,
    streamErrorLoggedAt: 0,
    toastTimer: 0,
    batchRows: [],
    batchValidatedSignature: "",
    batchValidationErrors: new Map(),
    batchResult: null,
    batchSubmitting: false,
    tableSorts: {
      positions: { key: "market_value", direction: "desc" },
      orders: { key: "created_at", direction: "desc" },
      fills: { key: "matched_at", direction: "desc" },
      transfers: { key: "matched_at", direction: "desc" }
    }
  };

  const chartAutoRefreshIntervalMs = 30000;

  const els = {
    shell: byID("terminalShell"),
    viewLinks: Array.from(document.querySelectorAll("[data-view-link]")),
    apiStatus: byID("apiStatus"),
    environmentBadge: byID("environmentBadge"),
    redisStatus: byID("redisStatus"),
    dbStatus: byID("dbStatus"),
    accountTabs: byID("accountTabs"),
    tradeDate: byID("tradeDate"),
    serverClock: byID("serverClock"),
    footerClock: byID("footerClock"),
    footerApi: byID("footerApi"),
    footerRedis: byID("footerRedis"),
    footerMarket: byID("footerMarket"),
    orderAccount: byID("orderAccount"),
    orderForm: byID("orderForm"),
    marketSelector: byID("marketSelector"),
    futuresOffset: byID("futuresOffset"),
    futuresOrderPreviewButton: byID("futuresOrderPreviewButton"),
    futuresOrderPreviewResult: byID("futuresOrderPreviewResult"),
    futuresBarsScope: byID("futuresBarsScope"),
    futuresContractFacts: byID("futuresContractFacts"),
    futuresQuoteStatus: byID("futuresQuoteStatus"),
    refreshFuturesMarketButton: byID("refreshFuturesMarketButton"),
    qtyLabel: byID("qtyLabel"),
    symbolInput: byID("symbolInput"),
    symbolSuggest: byID("symbolSuggest"),
    exchangeInput: byID("exchangeInput"),
    priceInput: byID("priceInput"),
    qtyInput: byID("qtyInput"),
    maxBuy: byID("maxBuy"),
    availableCash: byID("availableCash"),
    riskAlert: byID("riskAlert"),
    submitOrderButton: byID("submitOrderButton"),
    resetOrderButton: byID("resetOrderButton"),
    batchAccount: byID("batchAccount"),
    batchIdempotencyKey: byID("batchIdempotencyKey"),
    regenerateBatchKeyButton: byID("regenerateBatchKeyButton"),
    batchWorkspaceStatus: byID("batchWorkspaceStatus"),
    batchGuard: byID("batchGuard"),
    batchGuardTitle: byID("batchGuardTitle"),
    batchGuardMessage: byID("batchGuardMessage"),
    batchPasteInput: byID("batchPasteInput"),
    importBatchButton: byID("importBatchButton"),
    addBatchRowButton: byID("addBatchRowButton"),
    resetBatchButton: byID("resetBatchButton"),
    batchOrderCount: byID("batchOrderCount"),
    batchBuyAmount: byID("batchBuyAmount"),
    batchSellAmount: byID("batchSellAmount"),
    batchETFCount: byID("batchETFCount"),
    batchValidationCount: byID("batchValidationCount"),
    batchOrdersBody: byID("batchOrdersBody"),
    batchResultStatus: byID("batchResultStatus"),
    batchMessageID: byID("batchMessageID"),
    batchStreamID: byID("batchStreamID"),
    batchRequestID: byID("batchRequestID"),
    batchPublishStatus: byID("batchPublishStatus"),
    batchResultJSON: byID("batchResultJSON"),
    copyBatchResultButton: byID("copyBatchResultButton"),
    batchValidationTitle: byID("batchValidationTitle"),
    batchValidationMessage: byID("batchValidationMessage"),
    validateBatchButton: byID("validateBatchButton"),
    submitBatchButton: byID("submitBatchButton"),
    batchConfirmDialog: byID("batchConfirmDialog"),
    batchConfirmHeadline: byID("batchConfirmHeadline"),
    batchConfirmDetail: byID("batchConfirmDetail"),
    batchConfirmInput: byID("batchConfirmInput"),
    confirmBatchSubmitButton: byID("confirmBatchSubmitButton"),
    refreshAssetButton: byID("refreshAssetButton"),
    refreshPositionsButton: byID("refreshPositionsButton"),
    refreshOrdersButton: byID("refreshOrdersButton"),
    refreshFillsButton: byID("refreshFillsButton"),
    queryAssetButton: byID("queryAssetButton"),
    queryOrdersButton: byID("queryOrdersButton"),
    exportAssetButton: byID("exportAssetButton"),
    assetTradeDate: byID("assetTradeDate"),
    ordersTradeDate: byID("ordersTradeDate"),
    netAsset: byID("netAsset"),
    cashAvailable: byID("cashAvailable"),
    marketValue: byID("marketValue"),
    dayProfit: byID("dayProfit"),
    cashTotal: byID("cashTotal"),
    stockValue: byID("stockValue"),
    fundValue: byID("fundValue"),
    reverseRepoReceivable: byID("reverseRepoReceivable"),
    positionProfit: byID("positionProfit"),
    closeProfit: byID("closeProfit"),
    commission: byID("commission"),
    positionsBody: byID("positionsBody"),
    positionsPageInfo: byID("positionsPageInfo"),
    positionsPrevPage: byID("positionsPrevPage"),
    positionsNextPage: byID("positionsNextPage"),
    orderCount: byID("orderCount"),
    activeOrderCount: byID("activeOrderCount"),
    fillCount: byID("fillCount"),
    transferCount: byID("transferCount"),
    lastEventTime: byID("lastEventTime"),
    blotterTabs: byID("blotterTabs"),
    blotterContent: byID("blotterContent"),
    ordersPageInfo: byID("ordersPageInfo"),
    ordersPrevPage: byID("ordersPrevPage"),
    ordersNextPage: byID("ordersNextPage"),
    detailSub: byID("detailSub"),
    timeline: byID("timeline"),
    rawJson: byID("rawJson"),
    executionList: byID("executionList"),
    closeDetailButton: byID("closeDetailButton"),
    toast: byID("terminalToast"),
    depthBook: byID("depthBook"),
    quoteSymbol: byID("quoteSymbol"),
    quoteName: byID("quoteName"),
    quoteSource: byID("quoteSource"),
    quotePrice: byID("quotePrice"),
    quoteLast: byID("quoteLast"),
    quoteChange: byID("quoteChange"),
    performanceTitle: byID("performanceTitle"),
    performanceRangeHint: byID("performanceRangeHint"),
    perfDateFrom: byID("perfDateFrom"),
    perfDateTo: byID("perfDateTo"),
    perfBenchmarkInput: byID("perfBenchmarkInput"),
    loadPerformanceButton: byID("loadPerformanceButton"),
    downloadPerformanceButton: byID("downloadPerformanceButton"),
    performanceFocus: byID("performanceFocus"),
    perfFocusDate: byID("perfFocusDate"),
    perfCalculationStatus: byID("perfCalculationStatus"),
    perfCalculationMeta: byID("perfCalculationMeta"),
    perfOpenEconomicNav: byID("perfOpenEconomicNav"),
    perfOpenEconomicBreakdown: byID("perfOpenEconomicBreakdown"),
    perfCloseEconomicNav: byID("perfCloseEconomicNav"),
    perfCloseEconomicBreakdown: byID("perfCloseEconomicBreakdown"),
    perfAccountDayPnl: byID("perfAccountDayPnl"),
    perfPnlBreakdown: byID("perfPnlBreakdown"),
    perfAccountDailyReturn: byID("perfAccountDailyReturn"),
    perfReturnDenominator: byID("perfReturnDenominator"),
    perfExternalFlow: byID("perfExternalFlow"),
    perfOperatingTurnover: byID("perfOperatingTurnover"),
    perfActualFee: byID("perfActualFee"),
    perfActualFeeLabel: byID("perfActualFeeLabel"),
    perfQuantityBridge: byID("perfQuantityBridge"),
    perfFormulaVersion: byID("perfFormulaVersion"),
    perfValuationSource: byID("perfValuationSource"),
    perfCostSource: byID("perfCostSource"),
    perfFeeCoverage: byID("perfFeeCoverage"),
    perfTotalReturn: byID("perfTotalReturn"),
    perfMaxDrawdown: byID("perfMaxDrawdown"),
    perfBenchmarkReturn: byID("perfBenchmarkReturn"),
    perfExcessReturn: byID("perfExcessReturn"),
    performanceChart: byID("performanceChart"),
    performanceChartRange: byID("performanceChartRange"),
    performanceCapitalReferenceToggle: byID("performanceCapitalReferenceToggle"),
    performanceQualityPanel: byID("performanceQualityPanel"),
    cycleReviewMeta: byID("cycleReviewMeta"),
    cycleReviewStatus: byID("cycleReviewStatus"),
    cycleReviewRows: byID("cycleReviewRows"),
    cycleAccountState: byID("cycleAccountState"),
    cycleFeeState: byID("cycleFeeState"),
    cycleDailyState: byID("cycleDailyState"),
    cycleReviewScope: byID("cycleReviewScope"),
    cycleReviewPrev: byID("cycleReviewPrev"),
    cycleReviewNext: byID("cycleReviewNext"),
    cycleReviewPage: byID("cycleReviewPage"),
    cycleDailyMeta: byID("cycleDailyMeta"),
    cycleDailyStatus: byID("cycleDailyStatus"),
    cycleDailyRows: byID("cycleDailyRows"),
    cycleDailyPrev: byID("cycleDailyPrev"),
    cycleDailyNext: byID("cycleDailyNext"),
    cycleDailyPage: byID("cycleDailyPage"),
    attributionReviewMeta: byID("attributionReviewMeta"),
    attributionReviewStatus: byID("attributionReviewStatus"),
    attributionReviewRows: byID("attributionReviewRows"),
    attributionReviewPrev: byID("attributionReviewPrev"),
    attributionReviewNext: byID("attributionReviewNext"),
    attributionReviewPage: byID("attributionReviewPage"),
    performanceQualityDate: byID("performanceQualityDate"),
    performanceQualityStatus: byID("performanceQualityStatus"),
    performanceQualityPassed: byID("performanceQualityPassed"),
    performanceQualityWarnings: byID("performanceQualityWarnings"),
    performanceQualityBlocked: byID("performanceQualityBlocked"),
    performanceQualityList: byID("performanceQualityList"),
    performanceStatus: byID("performanceStatus"),
    performanceLifecycleStatus: byID("performanceLifecycleStatus"),
    performanceLifecycleBody: byID("performanceLifecycleBody"),
    performanceSeriesBody: byID("performanceSeriesBody"),
    performanceCashImpactBody: byID("performanceCashImpactBody"),
    performanceContributionBody: byID("performanceContributionBody"),
    tradeQualityBody: byID("tradeQualityBody"),
    performanceTableViewButtons: Array.from(document.querySelectorAll("[data-performance-table-view]")),
    performanceTablePanels: Array.from(document.querySelectorAll("[data-performance-table-panel]")),
    contributionNetTotal: byID("contributionNetTotal"),
    contributionBPSTotal: byID("contributionBPSTotal"),
    contributionQualityCount: byID("contributionQualityCount"),
    performanceStrategySummary: byID("performanceStrategySummary"),
    tradeQualityOrders: byID("tradeQualityOrders"),
    tradeQualityExecutionRate: byID("tradeQualityExecutionRate"),
    tradeQualityFullRate: byID("tradeQualityFullRate"),
    tradeQualityQuantityRate: byID("tradeQualityQuantityRate"),
    tradeQualityCancelReject: byID("tradeQualityCancelReject"),
    tradeQualityRejectEvidence: byID("tradeQualityRejectEvidence"),
    tradeQualityOpen: byID("tradeQualityOpen"),
    tradeQualityAnomalies: byID("tradeQualityAnomalies"),
    minuteChart: byID("minuteChart"),
    minuteChartStatus: byID("minuteChartStatus"),
    minuteChartEmpty: byID("minuteChartEmpty"),
    chartTradeDateInput: byID("chartTradeDateInput"),
    reloadChartButton: byID("reloadChartButton"),
    perfDailyDate: byID("perfDailyDate"),
    perfPositions: byID("perfPositions"),
    perfPositionValue: byID("perfPositionValue"),
    perfUnrealizedPnl: byID("perfUnrealizedPnl"),
    perfFills: byID("perfFills"),
    perfTurnover: byID("perfTurnover"),
    perfFee: byID("perfFee"),
    perfCapturedAt: byID("perfCapturedAt"),
    navReconciliationPanel: byID("navReconciliationPanel"),
    navReconciliationStatus: byID("navReconciliationStatus"),
    navReconciliationHeadline: byID("navReconciliationHeadline"),
    navReconciliationDates: byID("navReconciliationDates"),
    navReconciliationBookNAV: byID("navReconciliationBookNAV"),
    navReconciliationObservedNAV: byID("navReconciliationObservedNAV"),
    navReconciliationResidual: byID("navReconciliationResidual"),
    navReconciliationResidualBar: byID("navReconciliationResidualBar"),
    navReconciliationThresholds: byID("navReconciliationThresholds"),
    navReconciliationCash: byID("navReconciliationCash"),
    navReconciliationPositions: byID("navReconciliationPositions"),
    navReconciliationReviewMeta: byID("navReconciliationReviewMeta"),
    navReconciliationWriteState: byID("navReconciliationWriteState"),
    navReviewOperator: byID("navReviewOperator"),
    navReviewNote: byID("navReviewNote"),
    navReviewForce: byID("navReviewForce"),
    blockNAVReconciliationButton: byID("blockNAVReconciliationButton"),
    confirmNAVReconciliationButton: byID("confirmNAVReconciliationButton"),
    barSecurityInput: byID("barSecurityInput"),
    barTradeDateInput: byID("barTradeDateInput"),
    barFrequencyInput: byID("barFrequencyInput"),
    barAdjustmentInput: byID("barAdjustmentInput"),
    barStartTimeInput: byID("barStartTimeInput"),
    barEndTimeInput: byID("barEndTimeInput"),
    loadBarsButton: byID("loadBarsButton"),
    barsStatus: byID("barsStatus"),
    barClose: byID("barClose"),
    barVolume: byID("barVolume"),
    barCount: byID("barCount"),
    barTime: byID("barTime"),
    barsBody: byID("barsBody"),
    performanceSettingsStatus: byID("performanceSettingsStatus"),
    repoTradeDateInput: byID("repoTradeDateInput"),
    loadPerformanceSettingsButton: byID("loadPerformanceSettingsButton"),
    previewRepoButton: byID("previewRepoButton"),
    persistRepoButton: byID("persistRepoButton"),
    settingsFormulaVersion: byID("settingsFormulaVersion"),
    settingsWriteState: byID("settingsWriteState"),
    settingsAutoTolerance: byID("settingsAutoTolerance"),
    settingsWarningTolerance: byID("settingsWarningTolerance"),
    repoPrincipal: byID("repoPrincipal"),
    repoNetInterest: byID("repoNetInterest"),
    feeRuleStatus: byID("feeRuleStatus"),
    feeRuleForm: byID("feeRuleForm"),
    feeRuleName: byID("feeRuleName"),
    feeRuleEffectiveFrom: byID("feeRuleEffectiveFrom"),
    feeRuleStatusInput: byID("feeRuleStatusInput"),
    feeRuleBusinessType: byID("feeRuleBusinessType"),
    feeRuleTradeSide: byID("feeRuleTradeSide"),
    feeRuleCommissionRate: byID("feeRuleCommissionRate"),
    feeRuleMinimumCommission: byID("feeRuleMinimumCommission"),
    feeRuleStampDutyRate: byID("feeRuleStampDutyRate"),
    feeRuleTransferFeeRate: byID("feeRuleTransferFeeRate"),
    feeRuleRepoFeeRate: byID("feeRuleRepoFeeRate"),
    feeRuleFrictionRate: byID("feeRuleFrictionRate"),
    feeRulesBody: byID("feeRulesBody"),
    cashLedgerStatus: byID("cashLedgerStatus"),
    cashLedgerForm: byID("cashLedgerForm"),
    cashTradeDateInput: byID("cashTradeDateInput"),
    cashLedgerTypeInput: byID("cashLedgerTypeInput"),
    cashFlowClassInput: byID("cashFlowClassInput"),
    cashAmountInput: byID("cashAmountInput"),
    cashBucketInput: byID("cashBucketInput"),
    cashDescriptionInput: byID("cashDescriptionInput"),
    cashLedgerBody: byID("cashLedgerBody"),
    navBaselineStatus: byID("navBaselineStatus"),
    navBaselineForm: byID("navBaselineForm"),
    navBaselineDateInput: byID("navBaselineDateInput"),
    navBaselineValueInput: byID("navBaselineValueInput"),
    navBaselineDescriptionInput: byID("navBaselineDescriptionInput"),
    navBaselinesBody: byID("navBaselinesBody"),
    repoStatus: byID("repoStatus"),
    reverseRepoBody: byID("reverseRepoBody")
  };

  function byID(id) {
    return document.getElementById(id);
  }

  function apiURL(path) {
    if (testLedger && document.body.dataset.standardReads !== "true" && !path.startsWith("/v1/meridian/") && path !== "/v1/status" && path !== "/v1/accounts") {
      return "/terminal-ledger" + path;
    }
    return terminalPrefix + path;
  }

  async function request(path, options = {}) {
    const paperOrder = testLedger && options.method === "POST" && document.body.dataset.standardReads === "true" &&
      controls?.unifiedOrders() && options.body?.account_id === selectedID && state.activeAccount === selectedID &&
      (path === "/v1/orders" || /^\/v1\/orders\/[^/%]+\/cancel$/.test(path));
    if (switchingAccount || (testLedger && (options.method || "GET") !== "GET" && !paperOrder)) {
      throw new Error("当前账户不可执行此操作");
    }
    const init = {
      method: options.method || "GET",
      headers: {
        "X-Request-ID": options.requestID || "relay-trade-" + Date.now()
      }
    };
    if (options.body) {
      init.headers["Content-Type"] = "application/json";
      init.body = JSON.stringify(options.body);
    }
    if (options.signal) {
      init.signal = options.signal;
    }
    if (paperOrder) Object.assign(init, {mode: "same-origin", credentials: "omit", redirect: "error"});
    const response = await fetch(apiURL(path), init);
    const text = await response.text();
    if (switchingAccount) throw new Error("账户已切换");
    let payload = {};
    if (text) {
      try {
        payload = JSON.parse(text);
      } catch (err) {
        const contentType = response.headers.get("content-type") || "unknown content-type";
        const snippet = text.slice(0, 120).replace(/\s+/g, " ").trim();
        const error = new Error((init.method || "GET") + " " + path + " 返回非 JSON：" + response.status + " " + contentType + (snippet ? "，响应片段：" + snippet : ""));
        error.cause = err;
        error.responseText = text;
        throw error;
      }
    }
    if (!response.ok || payload.ok === false) {
      const message = paperOrder && payload.error?.code === "BAD_REQUEST" && typeof payload.error.detail === "string"
        ? payload.error.detail : payload.error?.message || "HTTP " + response.status;
      const error = new Error(message);
      error.payload = payload;
      throw error;
    }
    const data = Object.prototype.hasOwnProperty.call(payload, "data") ? payload.data : payload;
    if (testLedger && /^\/v1\/accounts\/[^/]+\/positions(?:\/history)?(?:\?|$)/.test(path) &&
        !Array.isArray(data?.positions)) {
      throw new Error("仿真账本缺少持仓列表");
    }
    if (scopedTerminal && init.method === "GET" && state.activeAccount && /^\/v1\/(?:accounts\/[^/]+\/(?:asset|positions)|(?:history\/)?(?:orders|fills|transfers)(?:\?|$))/.test(path)) {
      const rows = [data.asset, data.order, ...(data.positions || []), ...(data.orders || []), ...(data.fills || []), ...(data.transfers || [])];
      if (rows.some(row => row && row.account_id !== state.activeAccount) ||
          (data.query?.account_id && data.query.account_id !== state.activeAccount)) {
        throw new Error("账本响应账户不匹配");
      }
    }
    if (!testLedger || (path !== "/v1/status" && path !== "/v1/accounts")) state.lastPayload = payload;
    return data;
  }

  function formatNumber(value, digits = 2) {
    if (value === null || value === undefined || value === "") {
      return "--";
    }
    const number = Number(value);
    if (!Number.isFinite(number)) {
      return "--";
    }
    return number.toLocaleString("en-US", {
      minimumFractionDigits: digits,
      maximumFractionDigits: digits
    });
  }

  function formatPercent(value, digits = 2) {
    const number = Number(value);
    if (!Number.isFinite(number)) {
      return "--";
    }
    const prefix = number > 0 ? "+" : "";
    return prefix + (number * 100).toLocaleString("en-US", {
      minimumFractionDigits: digits,
      maximumFractionDigits: digits
    }) + "%";
  }

  function compactDate(value) {
    const text = String(value || "").trim();
    if (!text) {
      return "";
    }
    const digits = text.replace(/[^0-9]/g, "");
    if (digits.length === 8) {
      return digits;
    }
    return "";
  }

  function businessDateCompact(date = new Date()) {
    const parts = new Intl.DateTimeFormat("zh-CN", {
      timeZone: "Asia/Shanghai",
      year: "numeric",
      month: "2-digit",
      day: "2-digit"
    }).formatToParts(date);
    const byType = {};
    for (const part of parts) {
      byType[part.type] = part.value;
    }
    return String(byType.year || "").padStart(4, "0") +
      String(byType.month || "").padStart(2, "0") +
      String(byType.day || "").padStart(2, "0");
  }

  function currentBusinessDate() {
    return businessDateCompact();
  }

  function shiftCompactDate(value, days) {
    const digits = compactDate(value);
    if (!digits) {
      return "";
    }
    const date = new Date(Date.UTC(
      Number(digits.slice(0, 4)),
      Number(digits.slice(4, 6)) - 1,
      Number(digits.slice(6, 8))
    ));
    date.setUTCDate(date.getUTCDate() + Number(days || 0));
    return date.getUTCFullYear().toString().padStart(4, "0") +
      String(date.getUTCMonth() + 1).padStart(2, "0") +
      String(date.getUTCDate()).padStart(2, "0");
  }

  function shiftCompactMonth(value, months) {
    const digits = compactDate(value);
    if (!digits) {
      return "";
    }
    const year = Number(digits.slice(0, 4));
    const month = Number(digits.slice(4, 6)) - 1;
    const day = Number(digits.slice(6, 8));
    const targetMonth = new Date(Date.UTC(year, month + Number(months || 0), 1));
    const lastTargetDay = new Date(Date.UTC(
      targetMonth.getUTCFullYear(),
      targetMonth.getUTCMonth() + 1,
      0
    )).getUTCDate();
    targetMonth.setUTCDate(Math.min(day, lastTargetDay));
    return targetMonth.getUTCFullYear().toString().padStart(4, "0") +
      String(targetMonth.getUTCMonth() + 1).padStart(2, "0") +
      String(targetMonth.getUTCDate()).padStart(2, "0");
  }

  function displayDate(value) {
    const digits = compactDate(value);
    if (!digits) {
      return String(value || "--");
    }
    return digits.slice(0, 4) + "-" + digits.slice(4, 6) + "-" + digits.slice(6, 8);
  }

  function classForNumber(value) {
    const number = Number(value);
    if (!Number.isFinite(number) || number === 0) {
      return "";
    }
    return number < 0 ? "down" : "up";
  }

  function defaultLedgerDate() {
    return controls?.paper ? counterLedgerDate : terminalDefaultDate();
  }

  function defaultOrderLedgerDate() {
    if (controls?.paper) return counterLedgerDate;
    return state.environment === "test" ? currentBusinessDate() : defaultLedgerDate();
  }

  function isCurrentBusinessDate(value) {
    const date = compactDate(value);
    return date !== "" && date === currentBusinessDate();
  }

  function isCurrentPositionLedgerDate(value) {
    const date = compactDate(value);
    if (controls?.paper) return date !== "" && date === counterLedgerDate;
    return date !== "" && (date === currentBusinessDate() ||
      (state.environment === "test" && date === compactDate(defaultLedgerDate())));
  }

  function terminalDefaultDate() {
    return compactDate(state.defaultTradeDate) ||
      compactDate(state.marketSnapshot && state.marketSnapshot.trade_date) ||
      (!controls?.paper && compactDate(els.tradeDate.textContent)) ||
      currentBusinessDate();
  }

  function shouldReplaceDefaultDateInput(input, previousDefault) {
    if (!input) {
      return false;
    }
    const value = compactDate(input.value);
    if (!value) {
      return true;
    }
    return value === previousDefault || (!state.initialized && value === currentBusinessDate());
  }

  function applyDefaultDateInput(input, nextDate, previousDefault) {
    if (!shouldReplaceDefaultDateInput(input, previousDefault)) {
      return false;
    }
    if (input.value !== nextDate) {
      input.value = nextDate;
      return true;
    }
    return false;
  }

  function setTerminalDefaultDate(value, source, options = {}) {
    const nextDate = compactDate(value);
    if (!nextDate) {
      return { changed: false, ledgerChanged: false, chartChanged: false, performanceChanged: false };
    }
    const previousDefault = compactDate(state.defaultTradeDate) ||
      compactDate(state.lastDefaultTradeDate) ||
      currentBusinessDate();
    const changed = compactDate(state.defaultTradeDate) !== nextDate;
    state.lastDefaultTradeDate = previousDefault;
    state.defaultTradeDate = nextDate;
    state.defaultTradeDateSource = source || state.defaultTradeDateSource || "terminal";
    const result = {
      changed,
      ledgerChanged: false,
      chartChanged: false,
      performanceChanged: false
    };
    if (!options.applyToInputs) {
      return result;
    }
    const orderDate = compactDate(options.orderDate) || nextDate;
    if (!controls?.paper) {
      result.ledgerChanged = [
        applyDefaultDateInput(els.ordersTradeDate, orderDate, previousDefault),
        applyDefaultDateInput(els.assetTradeDate, nextDate, previousDefault)
      ].some(Boolean);
    }
    result.chartChanged = [
      applyDefaultDateInput(els.chartTradeDateInput, nextDate, previousDefault),
      applyDefaultDateInput(els.barTradeDateInput, nextDate, previousDefault)
    ].some(Boolean);
    result.performanceChanged = [
      applyDefaultDateInput(els.perfDateFrom, nextDate, previousDefault),
      applyDefaultDateInput(els.perfDateTo, nextDate, previousDefault)
    ].some(Boolean);
    [
      els.repoTradeDateInput,
      els.feeRuleEffectiveFrom,
      els.cashTradeDateInput,
      els.navBaselineDateInput
    ].forEach((input) => applyDefaultDateInput(input, nextDate, previousDefault));
    return result;
  }

  function maybeAdoptMarketDefaultDate(value, source, requestedDate = "") {
    const nextDate = compactDate(value);
    if (!nextDate) {
      return { changed: false, ledgerChanged: false, chartChanged: false, performanceChanged: false };
    }
    const requested = compactDate(requestedDate);
    const current = currentBusinessDate();
    const previousDefault = compactDate(state.defaultTradeDate) || current;
    if (requested && requested !== current && requested !== previousDefault) {
      return { changed: false, ledgerChanged: false, chartChanged: false, performanceChanged: false };
    }
    return setTerminalDefaultDate(nextDate, source, { applyToInputs: true });
  }

  function priceDigitsForItem(item) {
    const candidates = priceMetadataCandidates(item);
    for (const candidate of candidates) {
      const rawDecimals = candidate && candidate.price_decimals;
      if (rawDecimals === null || rawDecimals === undefined || rawDecimals === "") {
        continue;
      }
      const decimals = Number(rawDecimals);
      if (Number.isInteger(decimals) && decimals >= 0 && decimals <= 8) {
        return decimals;
      }
    }
    if (isFuturesSecurityID(itemSecurityID(item))) {
      const tick = priceTickForItem(item);
      if (tick !== null) {
        for (let digits = 0; digits <= 8; digits += 1) {
          if (Number(tick.toFixed(digits)) === tick) return digits;
        }
      }
      return 8;
    }
    return 2;
  }

  function priceTickForItem(item) {
    const candidates = priceMetadataCandidates(item);
    for (const candidate of candidates) {
      const tick = Number(candidate && candidate.price_tick);
      if (Number.isFinite(tick) && tick > 0) {
        return tick;
      }
    }
    return null;
  }

  function priceMetadataCandidates(item) {
    const securityID = itemSecurityID(item);
    const instrument = instrumentForSecurityID(securityID);
    const snapshot = securityID && state.marketSnapshot && state.marketSnapshot.security_id === securityID
      ? state.marketSnapshot
      : null;
    return [item, instrument, snapshot].filter(Boolean);
  }

  function hasAuthoritativePriceMetadata(item) {
    const rawTick = item && item.price_tick;
    const rawDecimals = item && item.price_decimals;
    if (rawTick === null || rawTick === undefined || rawTick === "" || rawDecimals === null || rawDecimals === undefined || rawDecimals === "") {
      return false;
    }
    const tick = Number(rawTick);
    const decimals = Number(rawDecimals);
    return Number.isFinite(tick) && tick > 0 && Number.isInteger(decimals) && decimals >= 0 && decimals <= 8;
  }

  function instrumentTypeForItem(item) {
    if (item && item.instrument_type) {
      return item.instrument_type;
    }
    const securityID = itemSecurityID(item);
    const instrument = instrumentForSecurityID(securityID);
    if (instrument && instrument.instrument_type) {
      return instrument.instrument_type;
    }
    if (securityID && state.marketSnapshot && state.marketSnapshot.security_id === securityID) {
      return state.marketSnapshot.instrument_type || "";
    }
    return "";
  }

  function instrumentForSecurityID(securityID) {
    const normalized = normalizeSecurityID(securityID);
    if (!normalized) {
      return null;
    }
    return state.instrumentBySecurityID.get(normalized) || null;
  }

  function registerInstrument(instrument) {
    if (!instrument) {
      return null;
    }
    const securityID = normalizeSecurityID(instrument.security_id || "");
    if (!securityID) {
      return null;
    }
    const parsed = splitSecurityID(securityID);
    const existing = state.instrumentBySecurityID.get(securityID) || {};
    const normalized = Object.assign({}, existing, instrument, {
      security_id: securityID,
      symbol: instrument.symbol || existing.symbol || parsed.symbol,
      exchange: normalizeExchangeCode(instrument.exchange || existing.exchange || parsed.exchange, parsed.symbol),
      name: instrument.name || existing.name || ""
    });
    state.instrumentBySecurityID.set(securityID, normalized);
    state.instrumentMisses.delete(securityID);
    return normalized;
  }

  function instrumentMissExpired(securityID) {
    const missedAt = state.instrumentMisses.get(normalizeSecurityID(securityID));
    return !missedAt || Date.now() - missedAt > 60000;
  }

  function rememberInstrumentMiss(securityID) {
    const normalized = normalizeSecurityID(securityID);
    if (normalized) {
      state.instrumentMisses.set(normalized, Date.now());
    }
  }

  function itemSecurityID(item) {
    if (!item) {
      return "";
    }
    if (item.security_id) {
      return normalizeSecurityID(item.security_id);
    }
    if (item.symbol) {
      const symbol = normalizeSymbol(item.symbol);
      if (symbol.includes(".")) {
        return normalizeSecurityID(symbol);
      }
      return symbol + "." + normalizeExchangeCode(item.exchange, symbol);
    }
    return "";
  }

  function formatPrice(value, item) {
    return formatNumber(value, priceDigitsForItem(item));
  }

  function formatSignedPrice(value, item) {
    const number = Number(value);
    if (!Number.isFinite(number)) {
      return "--";
    }
    const prefix = number > 0 ? "+" : "";
    return prefix + formatNumber(number, priceDigitsForItem(item));
  }

  function applyPriceInputPrecision(item) {
    const candidate = item || state.marketSnapshot;
    const tick = priceTickForItem(candidate);
    els.priceInput.step = tick === null ? "any" : String(tick);
  }

  function formatInt(value) {
    if (value === null || value === undefined || value === "") {
      return "--";
    }
    const number = Number(value);
    if (!Number.isFinite(number)) {
      return "--";
    }
    return Math.trunc(number).toLocaleString("en-US");
  }

  function formatTime(value) {
    if (!value) {
      return "--";
    }
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) {
      return String(value);
    }
    return date.toLocaleTimeString("zh-CN", { hour12: false, timeZone: "Asia/Shanghai" });
  }

  function formatShortDateTime(value) {
    if (!value) {
      return "--";
    }
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) {
      return String(value);
    }
    const compact = businessDateCompact(date);
    const time = date.toLocaleTimeString("zh-CN", { hour12: false, timeZone: "Asia/Shanghai" });
    if (compact === currentBusinessDate()) {
      return time;
    }
    return compact.slice(4, 6) + "-" + compact.slice(6, 8) + " " + time;
  }

  function symbolText(item) {
    if (!item) {
      return "--";
    }
    const securityID = itemSecurityID(item);
    if (securityID) {
      return securityID;
    }
    return item.symbol + (item.exchange ? "." + item.exchange : "");
  }

  function securityNameText(item, fallback) {
    const name = String(item && item.name || "").trim();
    if (name) {
      return name;
    }
    const instrument = instrumentForSecurityID(itemSecurityID(item));
    if (instrument && instrument.name) {
      return instrument.name;
    }
    const fallbackName = String(fallback && fallback.name || "").trim();
    if (fallbackName) {
      return fallbackName;
    }
    const fallbackInstrument = instrumentForSecurityID(itemSecurityID(fallback));
    return fallbackInstrument && fallbackInstrument.name ? fallbackInstrument.name : "--";
  }

  function normalizeSymbol(value) {
    return String(value || "").trim().toUpperCase().replace(/[^0-9A-Z.]/g, "");
  }

  function splitSecurityID(securityID) {
    const normalized = normalizeSymbol(securityID);
    const parts = normalized.split(".");
    return {
      symbol: parts[0] || "",
      exchange: normalizeExchangeCode(parts[1], parts[0] || "")
    };
  }

  function normalizeExchangeCode(value, symbol = "") {
    const raw = normalizeSymbol(value).replace(/\..*$/, "");
    if (raw === "SH" || raw === "XSHG" || raw === "SHSE" || raw === "SSE") {
      return "SH";
    }
    if (raw === "SZ" || raw === "XSHE" || raw === "SZSE") {
      return "SZ";
    }
    if (raw === "BJ" || raw === "XBSE" || raw === "BSE") {
      return "BJ";
    }
    if (raw === "CFFEX" || raw === "CCFX") {
      return "CFFEX";
    }
    if (/^[A-Z][A-Z0-9]{0,7}$/.test(raw)) return raw;
    return inferExchange(symbol || raw);
  }

  function inferExchange(symbol) {
    const code = normalizeSymbol(symbol).replace(/\..*$/, "");
    for (const instrument of state.instrumentBySecurityID.values()) {
      if (instrument.symbol === code) return instrument.exchange;
    }
    if (/^(IF|IH|IC|IM)\d{0,4}$/.test(code)) {
      return "CFFEX";
    }
    if (/^(6|5|9)/.test(code)) {
      return "SH";
    }
    if (/^(0|1|2|3)/.test(code)) {
      return "SZ";
    }
    if (/^(4|8)/.test(code)) {
      return "BJ";
    }
    return els.exchangeInput.value || "SH";
  }

  function isFuturesSecurityID(value) {
    return /^[A-Z][A-Z0-9]*\d[A-Z0-9]*\.[A-Z][A-Z0-9]{0,7}$/.test(String(value || "").trim().toUpperCase()) && !/\.(SH|SZ|BJ)$/.test(String(value || "").trim().toUpperCase());
  }

  function futuresDisplayName(item) {
    const instrument = instrumentForSecurityID(item && item.security_id || "");
    return item && item.instrument_name || instrument && instrument.instrument_name || "期货合约";
  }

  function futuresMarketSelected() {
    return !["", "SH", "SZ", "BJ"].includes(els.exchangeInput.value) || isFuturesSecurityID(currentSecurityID());
  }

  function latestFuturesSnapshot(rows, securityID, previous = null) {
    let latest = previous && previous.security_id === securityID ? previous : null;
    for (const row of rows) {
      if (row.security_id !== securityID) continue;
      if (!latest || Date.parse(row.received_at || row.exchange_timestamp || "") >= Date.parse(latest.received_at || latest.exchange_timestamp || "")) latest = row;
    }
    return latest;
  }

  function marketErrorMessage(err) {
    const detail = err.payload && err.payload.error && err.payload.error.detail;
    const error = detail && detail.error;
    return error ? [error.code, error.message].filter(Boolean).join(" · ") : err.message;
  }

  function adoptFuturesChartDate(value) {
    const date = compactDate(value);
    if (!date || state.futuresChartManualDate || !futuresMarketSelected()) return;
    if (els.chartTradeDateInput.value !== date) {
      els.chartTradeDateInput.value = date;
      scheduleTradeChartLoad(120);
    }
  }

  function futuresQuoteQuality(snapshot, meta = {}, error = "", now = Date.now()) {
    if (Object.prototype.hasOwnProperty.call(meta, "selected_quarantine_count") && meta.selected_quarantine_count !== 0) return {text: "当前合约行情隔离", warning: true};
    if (!snapshot || !snapshot.security_id) {
      const empty = Object.prototype.hasOwnProperty.call(meta, "count");
      return {text: error || (empty ? "Meridian 未提供当前合约快照" : "等待行情"), warning: Boolean(error) || empty};
    }
    const event = Date.parse(snapshot.exchange_timestamp || "");
    const received = Date.parse(snapshot.received_at || "");
    if (meta.stale_data === true || meta.process_running === false || ["stale", "stopped", "session_idle"].includes(meta.cache_status) ||
        !Number.isFinite(event) || !Number.isFinite(received) || Math.min(event, received) < now - 5000 || Math.max(event, received) > now + 250) {
      return {text: "陈旧快照 · 非实时" + (error ? " · " + error : ""), warning: true};
    }
    return {text: error || "行情更新中", warning: Boolean(error)};
  }

  function renderFuturesQuoteStatus() {
    const snapshot = state.marketSnapshot && state.marketSnapshot.security_id === currentSecurityID() ? state.marketSnapshot : null;
    const quality = futuresQuoteQuality(snapshot, state.marketMeta || {}, state.marketError);
    els.futuresQuoteStatus.textContent = quality.text;
    els.futuresQuoteStatus.title = state.marketError || quality.text;
    els.futuresQuoteStatus.classList.toggle("warning", quality.warning);
    els.quoteSource.textContent = ["Meridian CTP", snapshot && snapshot.trading_day, quality.text].filter(Boolean).join(" · ");
  }

  function futuresBarsErrorMessage(err, securityID) {
    const upstream = err.payload && err.payload.error && err.payload.error.detail && err.payload.error.detail.error;
    // Keep the legacy unsupported-symbol diagnostic separate from current
    // archive/quality errors; never substitute data from another day.
    if (/\.DCE$/.test(securityID) && upstream && upstream.code === "invalid_argument" && /security_id/.test(upstream.message || "")) {
      return "大商所分钟线尚未发布";
    }
    return marketErrorMessage(err);
  }

  async function refreshFuturesMarket() {
    if (!futuresMarketSelected() || els.refreshFuturesMarketButton.disabled) return;
    els.refreshFuturesMarketButton.disabled = true;
    const market = els.exchangeInput.value;
    const securityID = currentSecurityID();
    state.instrumentCache.delete("futures:" + market + ":" + currentBusinessDate());
    try {
      await loadFuturesInstruments(market);
      if (els.exchangeInput.value !== market || currentSecurityID() !== securityID) return;
      if (securityID) await loadQuoteForInput({securityID});
      else await loadSymbolSuggestions();
      renderQuote();
    } catch (err) {
      if (els.exchangeInput.value === market && currentSecurityID() === securityID) {
        state.marketError = marketErrorMessage(err);
        renderQuote();
      }
    } finally {
      els.refreshFuturesMarketButton.disabled = false;
    }
  }

  function syncFuturesBarsScope(securityID) {
    const dce = /(^|\.)DCE$/i.test(securityID);
    const select = els.futuresBarsScope;
    for (const option of select.options || []) {
      if (option.value === "realtime") option.disabled = dce;
    }
    if (dce && select.value === "realtime") select.value = "auto";
    return select.value || "auto";
  }

  function futuresBarsReadLabel(meta = {}) {
    const read = meta.read || {};
    if (read.provisional === true || ["provisional", "mixed"].includes(read.finality)) return "暂定分钟 · 非完整归档";
    if (read.finality === "archived") return "已归档";
    return "";
  }

  function renderFuturesContext() {
    const futures = futuresMarketSelected();
    const changed = els.shell.classList.contains("market-futures") !== futures;
    els.shell.classList.toggle("market-futures", futures);
    els.marketSelector.value = futures ? els.exchangeInput.value : "stock";
    syncFuturesBarsScope(els.exchangeInput.value);
    els.qtyLabel.textContent = futures ? "数量（手）" : "数量（股）";
    els.qtyInput.step = futures ? "1" : "100";
    els.qtyInput.min = futures ? "1" : "100";
    if (changed) els.qtyInput.value = futures ? "1" : "100";
    els.orderAccount.disabled = futures;
    const offsets = window.RelayFuturesExecution?.offsets(els.exchangeInput.value);
    for (const option of els.futuresOffset.options) {
      option.disabled = offsets ? !offsets.includes(option.value) : els.exchangeInput.value === "CFFEX" && ["CT", "CY"].includes(option.value);
    }
    if (els.futuresOffset.selectedOptions[0].disabled) els.futuresOffset.value = "O";
    if (!futures) return;
    const securityID = currentSecurityID();
    const instrument = instrumentForSecurityID(securityID) || {};
    const snapshot = state.marketSnapshot && state.marketSnapshot.security_id === securityID ? state.marketSnapshot : {};
    renderFuturesQuoteStatus();
    const facts = [
      ["合约", instrument.instrument_name || securityID], ["交易所", instrument.exchange_id || els.exchangeInput.value],
      ["原生代码", instrument.source_instrument_id || "--"], ["品种", instrument.product_id || "--"],
      ["交易日", snapshot.trading_day ? displayDate(String(snapshot.trading_day)) : "--"],
      ["行情时间（东八区）", futuresDateTime(snapshot.exchange_timestamp)],
      ["接收时间（东八区）", futuresDateTime(snapshot.received_at)],
      ["最小价位", instrument.price_tick ?? "--"], ["合约乘数", instrument.volume_multiple ?? "--"],
      ["昨结算", formatPrice(snapshot.pre_settlement, instrument)], ["昨收", formatPrice(snapshot.pre_close, instrument)],
      ["涨停 / 跌停", formatPrice(snapshot.upper_limit_price, instrument) + " / " + formatPrice(snapshot.lower_limit_price, instrument)],
      ["成交量（手）", formatInt(snapshot.volume)], ["持仓量（手）", formatInt(snapshot.open_interest)],
      ["上市 / 到期", displayDate(String(instrument.open_date || "")) + " / " + displayDate(String(instrument.expire_date || ""))],
      ["目录状态", ({active_observed: "目录收录 · 非交易许可", active: "存续"})[instrument.trading_status] || instrument.trading_status || "--"],
      ["目录采集时间", futuresDateTime(instrument.known_at || instrument.ingested_at)], ["目录来源", instrument.source || "--"]
    ];
    els.futuresContractFacts.innerHTML = facts.map(([label, value]) => `<div><dt>${escapeHTML(label)}</dt><dd>${escapeHTML(String(value))}</dd></div>`).join("");
  }

  function futuresDateTime(value) {
    if (!value || !/(Z|[+-]\d{2}:\d{2})$/i.test(value) || !Number.isFinite(Date.parse(value))) return "--";
    return new Date(value).toLocaleString("sv-SE", {timeZone:"Asia/Shanghai",hour12:false});
  }

  function clearSelectedMarketData() {
    state.quoteSeq += 1;
    state.quoteSecurityID = currentSecurityID();
    state.priceEdited = false;
    state.barsSeq += 1;
    closeQuoteStream();
    state.marketSnapshot = null;
    state.marketMeta = null;
    state.marketError = "";
    state.barsRows = [];
    state.barsMeta = null;
    state.barsError = "";
    state.barsErrorDetail = "";
    state.barsLoaded = false;
    state.chartOrders = [];
    state.chartFills = [];
    els.priceInput.value = "";
    renderQuote();
    renderDepthBook();
    renderMinuteChart();
    updateRisk();
  }

  async function selectMarket(market) {
    const futures = market !== "stock";
    els.exchangeInput.value = futures ? market : "SH";
    els.symbolInput.value = futures ? "" : "600000.SH";
    state.futuresChartManualDate = false;
    els.chartTradeDateInput.value = defaultQueryDate();
    clearSelectedMarketData();
    hideSuggestions();
    if (futures) {
      try {
        const rows = await loadFuturesInstruments(market);
        if (els.exchangeInput.value !== market || els.symbolInput.value) return;
        state.symbolSuggestions = rows.map(instrumentSuggestion).slice(0, 10);
        state.activeSuggestion = state.symbolSuggestions.length ? 0 : -1;
        renderSymbolSuggestions();
        els.symbolInput.focus();
      } catch (err) {
        if (els.exchangeInput.value !== market) return;
        state.marketError = marketErrorMessage(err);
        renderQuote();
        showToast("合约目录读取失败：" + state.marketError, "error");
      }
      return;
    }
    await loadQuoteForInput();
    scheduleTradeChartLoad(120);
  }

  function currentSecurityID() {
    const raw = els.symbolInput.value.trim();
    const market = els.exchangeInput.value;
    // Never infer a different market from a partial or malformed suffix.
    if (!market || !/^[a-z0-9]+(?:\.[a-z][a-z0-9]{0,7})?$/i.test(raw)) return "";
    if (!raw.includes(".")) return raw.toUpperCase() + "." + market;
    const {symbol, exchange} = splitSecurityID(raw);
    return exchange === market ? symbol + "." + exchange : "";
  }

  function normalizeSecurityID(value) {
    const raw = normalizeSymbol(value);
    if (!raw) {
      return "";
    }
    if (raw.includes(".")) {
      const parsed = splitSecurityID(raw);
      return parsed.symbol ? parsed.symbol + "." + parsed.exchange : "";
    }
    return raw + "." + inferExchange(raw);
  }

  function setSymbolFromSecurityID(securityID) {
    const parsed = splitSecurityID(securityID);
    els.symbolInput.value = parsed.symbol + "." + parsed.exchange;
    els.exchangeInput.value = parsed.exchange;
  }

  function focusTradeSymbol(securityID, options = {}) {
    const normalized = normalizeSecurityID(securityID);
    if (!normalized) {
      return;
    }
    setSymbolFromSecurityID(normalized);
    state.priceEdited = false;
    hideSuggestions();
    navigateView("trade");
    if (options.side) {
      updateSide(options.side);
    }
    loadQuoteForInput({ securityID: normalized }).catch((err) => pushLog("warn", "行情刷新失败", err.message));
    loadTradeChartBars({ securityID: normalized, tradeDate: currentChartTradeDate(), silent: true })
      .catch((err) => pushLog("warn", "K线查询失败", err.message))
      .finally(() => scheduleChartAutoRefresh());
  }

  function sideCode(item) {
    if (typeof item === "string") {
      return item.toUpperCase();
    }
    return String(item && item.trade_side || "").toUpperCase();
  }

  function businessTypeCode(item, linkedOrder) {
    return String(
      item && (item.business_type || adapterText(item, "business_type")) ||
      linkedOrder && (linkedOrder.business_type || adapterText(linkedOrder, "business_type")) ||
      ""
    ).toUpperCase();
  }

  function sideText(item, linkedOrder) {
    const side = sideCode(item);
    const businessType = businessTypeCode(item, linkedOrder);
    if (side === "R") {
      return businessType === "E" ? "ETF赎回" : "赎回";
    }
    if (side === "P") {
      return businessType === "E" ? "ETF申购" : "申购";
    }
    if (side === "S") {
      return "卖出";
    }
    if (side === "B") {
      return "买入";
    }
    return side || "--";
  }

  function sideKind(item, linkedOrder) {
    const side = sideCode(item);
    const businessType = businessTypeCode(item, linkedOrder);
    if (side === "R") {
      return businessType === "E" ? "redeem" : "sell";
    }
    if (side === "P") {
      return businessType === "E" ? "create" : "buy";
    }
    if (side === "S") {
      return "sell";
    }
    return "buy";
  }

  function sideBadge(item, linkedOrder) {
    const kind = sideKind(item, linkedOrder);
    const label = sideText(item, linkedOrder);
    return '<span class="side-badge ' + escapeHTML(kind) + '">' + escapeHTML(label) + "</span>";
  }

  function statusText(status) {
    return {
      created: "已提交",
      accepted: "已受理",
      working: "已报待成",
      partially_filled: "部分成交",
      filled: "全部成交",
      cancelled: "已撤",
      rejected: "废单"
    }[status] || status || "--";
  }

  function orderStatusText(order) {
    if (order.day_end?.reason === "pending_review") return "待核对";
    if (order.day_end?.reason === "day_end_expired" && Number(order.cum_filled_qty) > 0) return "部成部撤";
    return statusText(order.status);
  }

  function escapeHTML(value) {
    return String(value ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function setStatus(el, ok, label) {
    el.classList.toggle("danger", !ok);
    const text = el.childNodes[1];
    if (text) {
      text.nodeValue = label;
    } else {
      el.append(label);
    }
  }

  function dependencyOK(dep) {
    return dep && dep.status === "ok";
  }

  function dependencyLabel(name, dep) {
    return name + ": " + (dep && dep.status ? dep.status : "unknown");
  }

  function pushLog(level, message, detail) {
    state.logs.unshift({
      at: new Date(),
      level,
      message,
      detail: detail || ""
    });
    state.logs = state.logs.slice(0, 80);
    if (state.selectedTab === "logs") {
      renderBlotter();
    }
  }

  function showToast(message, type = "info") {
    window.clearTimeout(state.toastTimer);
    els.toast.textContent = message;
    els.toast.classList.toggle("error", type === "error");
    els.toast.classList.add("show");
    state.toastTimer = window.setTimeout(() => {
      els.toast.classList.remove("show");
      state.toastTimer = 0;
    }, type === "error" ? 6000 : 3200);
  }

  function viewFromLocation() {
    if (futuresOnly) return "trade";
    const hash = String(window.location.hash || "").replace("#", "");
    const pathView = String(window.location.pathname || "").replace(/^\/trade\/?/, "").replace(/^\/+|\/+$/g, "");
    const viewToken = hash || pathView;
    if (viewToken === "asset") {
      return "asset";
    }
    if (viewToken === "batch") {
      return "batch";
    }
    if (viewToken === "performance") {
      return "performance";
    }
    if (viewToken === "research") return "research";
    if (viewToken === "snapshots") {
      return "snapshots";
    }
    if (viewToken === "logs") {
      state.selectedTab = "logs";
      return "logs";
    }
    if (viewToken === "performance-settings") {
      return "performance-settings";
    }
    if (viewToken === "orders" || viewToken === "fills") {
      if (viewToken === "fills") {
        state.selectedTab = "fills";
      }
      return "orders";
    }
    return "trade";
  }

  function navigateView(view) {
    const url = "/trade" + (scopedTerminal ? window.location.search : "") + (view === "trade" ? "" : "#" + view);
    window.history.pushState({ view }, "", url);
    setActiveView(view);
  }

  function viewUsesLiveAccountData(view = state.activeView) {
    return ["trade", "batch", "orders", "asset", "logs"].includes(view);
  }

  function viewUsesPositionQuotes(view = state.activeView) {
    return view === "trade" || view === "asset";
  }

  function setActiveView(view) {
    if (testLedger && !ledgerViews.includes(view)) view = "asset";
    if (!["trade", "batch", "orders", "asset", "performance", "research", "snapshots", "logs", "performance-settings"].includes(view)) {
      view = "trade";
    }
    if (view === "logs") {
      state.selectedTab = "logs";
    }
    const previousView = state.activeView;
    state.activeView = view;
    if (!viewUsesPositionQuotes(view)) {
      closePositionQuoteStreams();
    }
    els.shell.classList.toggle("view-trade", view === "trade");
    els.shell.classList.toggle("view-batch", view === "batch");
    els.shell.classList.toggle("view-orders", view === "orders" || view === "logs");
    els.shell.classList.toggle("view-asset", view === "asset");
    els.shell.classList.toggle("view-performance", view === "performance" || view === "snapshots");
    els.shell.classList.toggle("view-snapshots", view === "snapshots");
    els.shell.classList.toggle("view-logs", view === "logs");
    els.shell.classList.toggle("view-performance-settings", view === "performance-settings");
    els.shell.classList.toggle("view-research", view === "research");
    notifyResearchContext();
    for (const link of els.viewLinks) {
      link.classList.toggle("active", link.dataset.viewLink === view);
    }
    renderMonitorSummary();
    renderBlotter();
    renderDetail();
    if (view === "batch") {
      renderBatchEditor();
    }
    if (view === "trade" && state.initialized) {
      loadQuoteForInput().catch((err) => pushLog("warn", "行情刷新失败", err.message));
      ensureChartDefaults();
      const securityID = currentSecurityID();
      const tradeDate = currentChartTradeDate();
      if (!state.barsLoaded || !barsMatch(securityID, tradeDate)) {
        loadTradeChartBars({ silent: true })
          .catch((err) => pushLog("warn", "K线查询失败", err.message))
          .finally(() => scheduleChartAutoRefresh());
      } else {
        window.setTimeout(() => {
          refreshMinuteChartMarkers()
            .catch((err) => pushLog("warn", "图表买卖点刷新失败", err.message))
            .finally(() => {
              renderMinuteChart();
              resizeMinuteChart();
              scheduleChartAutoRefresh();
            });
        }, 0);
      }
    } else {
      stopChartAutoRefresh();
    }
    if (els.performanceTitle) {
      els.performanceTitle.textContent = view === "snapshots" ? "日终快照" : "绩效分析";
    }
    if (view === "snapshots") {
      setPerformanceTableView("series");
    }
    if ((view === "performance" || view === "snapshots") && state.initialized) {
      ensurePerformanceDefaults();
      if (state.activeAccount && !state.performanceLoaded) {
        loadPerformance().catch((err) => pushLog("warn", "绩效查询失败", err.message));
      } else {
        renderPerformance();
        window.requestAnimationFrame(resizePerformanceChart);
      }
    }
    if (view === "performance-settings" && state.initialized) {
      ensurePerformanceSettingsDefaults();
      if (state.activeAccount && !state.performanceSettingsLoaded) {
        loadPerformanceSettings().catch((err) => pushLog("warn", "绩效设置查询失败", err.message));
      }
    }
    if (state.initialized && previousView !== view && viewUsesLiveAccountData(view)) {
      loadAccountData().catch((err) => pushLog("warn", "账户数据刷新失败", err.message));
    }
  }

  async function loadStatus() {
    try {
      const data = await request("/v1/status");
      const previousCapture = state.systemStatus?.job_runs?.post_close_capture;
      const capture = data.job_runs?.post_close_capture;
      state.systemStatus = data;
      const dependencies = data.dependencies || {};
      const apiOK = futuresOnly ? data.environment === "test" : data.status === "ok";
      updateEnvironmentBadge(testLedger ? "test" : data.environment);
      const tradingDay = data.trading_day || {};
      const statusTradeDate = compactDate(tradingDay.previous_or_current_trading_date || tradingDay.trade_date);
      if (statusTradeDate) {
        const orderDate = state.environment === "test"
          ? compactDate(tradingDay.date) || currentBusinessDate()
          : statusTradeDate;
        setTerminalDefaultDate(statusTradeDate, "meridian-trading-day", { applyToInputs: true, orderDate });
      }
      setStatus(els.apiStatus, apiOK, (futuresOnly ? "观察 API: " : "API: ") + (apiOK ? "connected" : data.status || "degraded"));
      if (!futuresOnly && !testLedger) {
        setStatus(els.redisStatus, dependencyOK(dependencies.redis), dependencyLabel("Redis", dependencies.redis));
        setStatus(els.dbStatus, dependencyOK(dependencies.database), dependencyLabel("DB", dependencies.database));
      }
      els.footerApi.textContent = futuresOnly ? terminalPrefix : data.public_url || window.RELAY_PUBLIC_URL || "connected";
      updateStreamFooter();
      if (data.time) {
        syncClock(data.time);
      }
      if (state.performanceLoaded) {
        renderPerformanceQuality();
      }
      // The final ledger event can precede the capture report commit.
      if (state.initialized && !futuresOnly && !testLedger && capture?.finished_at && !capture.skipped &&
          (capture.run_id !== previousCapture?.run_id || capture.finished_at !== previousCapture?.finished_at)) {
        scheduleStreamRefresh();
      }
    } catch (err) {
      setStatus(els.apiStatus, false, "API: error");
      updateEnvironmentBadge(state.environment);
      setStatus(els.redisStatus, false, "Redis: unknown");
      setStatus(els.dbStatus, false, "DB: unknown");
      pushLog("error", "状态接口失败", err.message);
    }
  }

  function updateEnvironmentBadge(environment) {
    const normalized = String(environment || "unknown").trim().toLowerCase() || "unknown";
    state.environment = normalized;
    if (!els.environmentBadge) {
      return;
    }
    els.environmentBadge.classList.toggle("production", normalized === "production");
    els.environmentBadge.classList.toggle("test", normalized === "test");
    els.environmentBadge.textContent = normalized === "production" ? "生产环境" : normalized === "test" ? "测试环境" : "环境检查中";
    if (futuresOnly && normalized === "test") els.environmentBadge.textContent = document.body.dataset.futuresTestTrading === "true" ? "期货 TEST" : "期货 TEST · 只读";
    els.environmentBadge.title = normalized === "production"
      ? "当前服务连接生产环境"
      : normalized === "test" ? "当前服务连接测试环境" : "尚未确认服务环境";
    if (scopedTerminal) {
      els.environmentBadge.textContent = testQueryButton ? "仿真 · 仅查询" : testLedger ? "仿真 · 只读账本" : normalized === "production" ? "实盘" : "账户未核验";
      els.environmentBadge.title = testLedger ? "华鑫仿真账本 · 未开放交易" : "当前证券账户为实盘";
      if (controls?.paper) {
        const counter = state.accounts.some(a => a.account_id === selectedID && a.counter_trade_date);
        els.environmentBadge.textContent = counter ? "仿真 · 7×24" : "仿真 · 华鑫";
        els.environmentBadge.title = controls.message();
      }
    }
    updateBatchGuard();
  }

  async function loadAccounts() {
    const data = await request("/v1/accounts");
    state.accounts = data.accounts || [];
    if (scopedTerminal) {
      const paper = JSON.parse(document.body.dataset.testDirectory);
      const live = state.accounts;
      state.accounts = [];
      if (state.systemStatus?.environment !== "production" || !Array.isArray(live) || !Array.isArray(paper) ||
          live.some(a => (a.environment && a.environment !== "production") || (a.asset_class && a.asset_class !== "securities")) ||
          paper.some(a => a.environment !== "test" || a.asset_class !== "securities" || a.trading_enabled !== false)) {
        throw new Error("账户目录环境校验失败");
      }
      const accounts = [...live.map(a => ({...a, environment: "production"})), ...paper];
      if (accounts.some(a => !a.account_id) || new Set(accounts.map(a => a.account_id)).size !== accounts.length) {
        throw new Error("账户目录存在重号或缺少账户标识");
      }
      const target = selectedID ? accounts.find(a => a.account_id === selectedID) : live[0];
      if (!target || (target.environment === "test") !== testLedger) throw new Error("所选账户不可用");
      state.accounts = accounts;
      state.activeAccount = target.account_id;
    }
    if (!state.activeAccount && state.accounts.length > 0) {
      state.activeAccount = state.accounts[0].account_id;
    }
    renderAccounts();
  }

  function connectEventStream() {
    if (switchingAccount || (testLedger && !ledgerNotifications) || !window.EventSource || !state.activeAccount) {
      updateStreamFooter();
      return;
    }
    if (state.eventSource && state.eventSourceAccount === state.activeAccount) {
      updateStreamFooter();
      return;
    }
    closeEventStream();
    const accountID = state.activeAccount;
    const source = new EventSource(apiURL("/v1/events/stream?account_id=" + encodeURIComponent(accountID)));
    const current = () => !switchingAccount && state.eventSource === source && state.activeAccount === accountID;
    state.eventSource = source;
    state.eventSourceAccount = accountID;
    state.streamConnected = false;
    updateStreamFooter();

    source.addEventListener("open", () => {
      if (!current() || testLedger) return;
      state.streamConnected = true;
      updateStreamFooter();
    });
    source.addEventListener("relay.connected", (event) => {
      if (!current()) return;
      const payload = parseStreamPayload(event);
      if (testLedger && (!payload || !streamEventMatchesActiveAccount(payload))) return;
      state.streamConnected = true;
      updateStreamFooter();
      pushLog("info", testLedger ? "账本通知已连接" : "实时通道已连接", payload && payload.account_ids ? payload.account_ids.join(",") : accountID);
      // The first ledger read may precede subscription. Re-read on reconnect
      // even when the browser did not supply a Last-Event-ID.
      if (testLedger) reconcileLedgerStream();
    });
    source.addEventListener("relay.heartbeat", () => {
      if (!current() || testLedger) return;
      state.streamConnected = true;
      updateStreamFooter();
    });
    source.addEventListener("relay.gap", event => {
      if (!current()) return;
      const payload = parseStreamPayload(event);
      if (!payload || !streamEventMatchesActiveAccount(payload)) return;
      const reason = payload.data?.reason;
      if (testLedger && reason === "event_bridge_disconnected") state.streamConnected = false;
      if (testLedger && reason === "event_bridge_reconnected") state.streamConnected = true;
      updateStreamFooter();
      pushLog("warn", "账本通知需重新核对", reason || "relay.gap");
      reconcileLedgerStream();
    });
    for (const type of ["order.changed", "order.cancel.rejected", "fill.changed", "asset.changed", "positions.changed"]) {
      source.addEventListener(type, (event) => {
        if (current()) handleLedgerStreamEvent(type, event);
      });
    }
    source.onerror = () => {
      if (!current()) return;
      state.streamConnected = false;
      updateStreamFooter();
      // Native EventSource retries network interruptions, but an initial
      // HTTP 503 while LISTEN is reconnecting can permanently close it.
      if (testLedger && source.readyState === EventSource.CLOSED) {
        window.clearTimeout(state.streamRetryTimer);
        state.streamRetryTimer = window.setTimeout(() => {
          if (!current()) return;
          closeEventStream();
          connectEventStream();
        }, 15000);
      }
      const now = Date.now();
      if (now - state.streamErrorLoggedAt > 10000) {
        state.streamErrorLoggedAt = now;
        if (testLedger) pushLog("warn", "账本通知中断", "保留手动刷新");
        else pushLog("warn", "实时通道重连中", "保留 3 秒轮询兜底");
      }
    };
  }

  function closeEventStream() {
    if (state.eventSource) {
      state.eventSource.close();
      state.eventSource = null;
    }
    state.eventSourceAccount = "";
    state.streamConnected = false;
    window.clearTimeout(state.streamRetryTimer);
    window.clearTimeout(state.streamRefreshTimer);
    state.streamRefreshTimer = 0;
    window.clearTimeout(state.chartMarkerRefreshTimer);
    updateStreamFooter();
  }

  function closeTerminalStreams() {
    closeEventStream();
    closeQuoteStream();
    closePositionQuoteStreams();
    stopChartAutoRefresh();
  }

  function closeQuoteStream() {
    if (state.quoteEventSource) {
      state.quoteEventSource.close();
      state.quoteEventSource = null;
    }
    state.quoteEventSourceKey = "";
  }

  function connectQuoteStream(securityID) {
    const normalized = normalizeSecurityID(securityID);
    if (!window.EventSource || !isFuturesSecurityID(normalized)) {
      closeQuoteStream();
      return;
    }
    if (state.quoteEventSource && state.quoteEventSourceKey === normalized) {
      return;
    }
    closeQuoteStream();
    const params = new URLSearchParams({
      security_id: normalized,
      include_existing: "true"
    });
    const source = new EventSource(apiURL("/v1/meridian/stream/futures/snapshots?" + params.toString()));
    state.quoteEventSource = source;
    state.quoteEventSourceKey = normalized;
    source.addEventListener("futures_snapshots", (event) => {
      const payload = parseStreamPayload(event);
      const rows = payload && Array.isArray(payload.data) ? payload.data : [];
      const snapshot = latestFuturesSnapshot(rows, normalized, state.marketSnapshot);
      if (!snapshot || snapshot === state.marketSnapshot || currentSecurityID() !== normalized || state.quoteEventSource !== source) {
        return;
      }
      state.marketSnapshot = snapshot;
      state.marketMeta = payload.meta || {};
      state.marketError = "";
      adoptFuturesChartDate(snapshot.trading_day);
      renderQuote();
      renderDepthBook();
      applyQuotePrice();
    });
    source.onerror = () => {
      if (state.quoteEventSource !== source) return;
      state.marketError = "行情流断开 · 等待重连";
      renderQuote();
      const now = Date.now();
      if (now - state.quoteStreamErrorAt > 10000) {
        state.quoteStreamErrorAt = now;
        pushLog("warn", "期货行情流重连中", normalized);
      }
    };
  }

  function closePositionQuoteStreams() {
    for (const source of state.positionQuoteStreams) {
      source.close();
    }
    state.positionQuoteStreams = [];
    state.positionQuoteStreamKey = "";
    state.positionQuoteLive = false;
  }

  function resetPositionStats() {
    closePositionQuoteStreams();
    state.positionStatsSeq += 1;
    state.metricFillsSeq += 1;
    state.allPositions = [];
    state.allPositionsAccount = "";
    state.allPositionsLoadedDate = "";
    state.positionStatsDirty = true;
    state.positionQuotes.clear();
    state.metricFills = [];
    state.metricFillsAccount = "";
    state.metricFillsLoadedDate = "";
    state.metricFillsDirty = true;
  }

  function markPositionStatsDirty() {
    state.positionStatsDirty = true;
  }

  function markMetricFillsDirty() {
    state.metricFillsDirty = true;
  }

  function uniquePositionSecurityIDs(positions) {
    const ids = [];
    const seen = new Set();
    for (const position of positions || []) {
      const securityID = itemSecurityID(position);
      if (!securityID || seen.has(securityID)) {
        continue;
      }
      seen.add(securityID);
      ids.push(securityID);
    }
    return ids;
  }

  async function ensureInstrumentsForItems(items) {
    const ids = [];
    const seen = new Set();
    for (const item of items || []) {
      const securityID = itemSecurityID(item);
      if (!securityID || seen.has(securityID)) {
        continue;
      }
      seen.add(securityID);
      const instrument = instrumentForSecurityID(securityID);
      if ((!instrument || !hasAuthoritativePriceMetadata(instrument)) && instrumentMissExpired(securityID)) {
        ids.push(securityID);
      }
    }
    if (ids.length === 0) {
      return;
    }
    const chunkSize = 100;
    for (let offset = 0; offset < ids.length; offset += chunkSize) {
      const chunk = ids.slice(offset, offset + chunkSize);
      const params = new URLSearchParams({
        security_ids: chunk.join(","),
        limit: String(Math.max(chunk.length, 100))
      });
      const data = await request("/v1/meridian/metadata/instruments?" + params.toString());
      if (data.error) {
        throw new Error(data.error.message || data.error.code || "Meridian metadata error");
      }
      const rows = Array.isArray(data.data) ? data.data : [];
      const found = new Set();
      for (const row of rows) {
        const instrument = registerInstrument(row);
        if (instrument) {
          found.add(instrument.security_id);
        }
      }
      for (const securityID of chunk) {
        if (!found.has(securityID)) {
          rememberInstrumentMiss(securityID);
        }
      }
    }
  }

  function refreshPositionQuoteStreams() {
    const tradeDate = selectedAssetTradeDateSafe();
    if (!viewUsesPositionQuotes() || !window.EventSource || !state.activeAccount || !isCurrentBusinessDate(tradeDate)) {
      closePositionQuoteStreams();
      return;
    }
    if (state.allPositionsAccount !== state.activeAccount || state.allPositionsLoadedDate !== tradeDate) {
      closePositionQuoteStreams();
      return;
    }
    const securityIDs = uniquePositionSecurityIDs(state.allPositions);
    if (securityIDs.length === 0) {
      closePositionQuoteStreams();
      return;
    }
    const streamKey = state.activeAccount + "|" + tradeDate + "|" + securityIDs.join(",");
    if (state.positionQuoteStreamKey === streamKey && state.positionQuoteStreams.length > 0) {
      return;
    }
    closePositionQuoteStreams();
    state.positionQuoteStreamKey = streamKey;

    const chunkSize = 200;
    for (let offset = 0; offset < securityIDs.length; offset += chunkSize) {
      const chunk = securityIDs.slice(offset, offset + chunkSize);
      const params = new URLSearchParams({
        security_ids: chunk.join(","),
        trade_date: tradeDate,
        market_level: "level1",
        include_existing: "true",
        watch_interval_ms: "1000"
      });
      const source = new EventSource(apiURL("/v1/meridian/stream/market/snapshots?" + params.toString()));
      source.addEventListener("open", () => {
        state.positionQuoteLive = true;
      });
      source.addEventListener("market_snapshots", handlePositionQuoteEvent);
      source.onerror = () => {
        state.positionQuoteLive = false;
        const now = Date.now();
        if (now - state.positionQuoteStreamErrorAt > 10000) {
          state.positionQuoteStreamErrorAt = now;
          pushLog("warn", "持仓行情流重连中", "Meridian level1 SSE");
        }
      };
      state.positionQuoteStreams.push(source);
    }
  }

  function handlePositionQuoteEvent(event) {
    let payload;
    try {
      payload = JSON.parse(event.data || "{}");
    } catch (err) {
      pushLog("warn", "持仓行情解析失败", err.message);
      return;
    }
    const rows = Array.isArray(payload.data) ? payload.data : [];
    let changed = false;
    for (const row of rows) {
      const securityID = itemSecurityID(row);
      if (!securityID) {
        continue;
      }
      registerInstrument(row);
      state.positionQuotes.set(securityID, row);
      changed = true;
    }
    if (changed) {
      renderMetrics();
      renderPositions();
    }
  }

  function updateStreamFooter() {
    if (!els.footerRedis) {
      return;
    }
    if (testLedger) {
      els.footerRedis.textContent = !ledgerNotifications || !window.EventSource ? "仿真账本 · 手动刷新"
        : state.streamConnected ? "仿真账本 · 通知已连接" : "仿真账本 · 通知未连接";
    } else if (state.streamConnected) {
      els.footerRedis.textContent = "sse live";
    } else if (state.eventSource) {
      els.footerRedis.textContent = "sse reconnecting / poll 3s";
    } else {
      els.footerRedis.textContent = "poll 3s";
    }
  }

  function parseStreamPayload(event) {
    try {
      return JSON.parse(event.data || "{}");
    } catch (err) {
      pushLog("warn", "实时事件解析失败", err.message);
      return null;
    }
  }

  function handleLedgerStreamEvent(type, event) {
    const payload = parseStreamPayload(event);
    if (!payload || !streamEventMatchesActiveAccount(payload)) {
      return;
    }
    if (!testLedger) state.streamConnected = true;
    state.lastPayload = payload;
    updateStreamFooter();
    pushLog("info", testLedger ? "账本变更" : "实时事件", type + (payload.last_stream_id ? " " + payload.last_stream_id : ""));
    if (type === "asset.changed" || type === "positions.changed" || type === "fill.changed") {
      markPositionStatsDirty();
    }
    if (type === "fill.changed") {
      markMetricFillsDirty();
    }
    scheduleStreamRefresh();
    scheduleChartMarkerRefresh(type);
  }

  function streamEventMatchesActiveAccount(payload) {
    const accountIDs = Array.isArray(payload.account_ids) ? payload.account_ids : [];
    if (testLedger) return accountIDs.length === 1 && accountIDs[0] === state.activeAccount;
    return accountIDs.length === 0 || accountIDs.includes(state.activeAccount);
  }

  function reconcileLedgerStream() {
    markPositionStatsDirty();
    markMetricFillsDirty();
    scheduleStreamRefresh();
    scheduleChartMarkerRefresh("fill.changed");
  }

  function scheduleStreamRefresh() {
    if (testLedger && state.streamRefreshTimer) return;
    window.clearTimeout(state.streamRefreshTimer);
    if (!viewUsesLiveAccountData()) {
      return;
    }
    state.streamRefreshTimer = window.setTimeout(() => {
      state.streamRefreshTimer = 0;
      if (switchingAccount || !viewUsesLiveAccountData()) return;
      loadAccountData().catch((err) => pushLog("error", "实时刷新失败", err.message));
    }, 150);
  }

  function scheduleChartMarkerRefresh(type) {
    if (type !== "order.changed" && type !== "fill.changed") {
      return;
    }
    if (state.activeView !== "trade" || !state.barsLoaded || !state.activeAccount) {
      return;
    }
    window.clearTimeout(state.chartMarkerRefreshTimer);
    state.chartMarkerRefreshTimer = window.setTimeout(async () => {
      try {
        await refreshMinuteChartMarkers();
      } catch (err) {
        pushLog("warn", "图表买卖点刷新失败", err.message);
      }
    }, 350);
  }

  function scheduleTradeChartLoad(delay = 360) {
    window.clearTimeout(state.chartLoadTimer);
    if (!state.initialized || state.activeView !== "trade") {
      return;
    }
    state.chartLoadTimer = window.setTimeout(() => {
      loadTradeChartBars({ silent: true })
        .catch((err) => pushLog("warn", "K线查询失败", err.message))
        .finally(() => scheduleChartAutoRefresh());
    }, delay);
  }

  function stopChartAutoRefresh() {
    window.clearTimeout(state.chartAutoRefreshTimer);
    state.chartAutoRefreshTimer = 0;
  }

  function shouldAutoRefreshTradeChart() {
    if (!state.initialized || state.activeView !== "trade" || document.hidden) {
      return false;
    }
    const securityID = normalizeSecurityID(currentSecurityID());
    const tradeDate = currentChartTradeDate();
    return Boolean(securityID && tradeDate && (isFuturesSecurityID(securityID)
      ? els.futuresBarsScope.value !== "historical" && (!state.futuresChartManualDate || tradeDate === compactDate(state.marketSnapshot && state.marketSnapshot.trading_day))
      : isCurrentBusinessDate(tradeDate)));
  }

  function scheduleChartAutoRefresh(delay = chartAutoRefreshIntervalMs) {
    stopChartAutoRefresh();
    if (!shouldAutoRefreshTradeChart()) {
      return;
    }
    state.chartAutoRefreshTimer = window.setTimeout(refreshTradeChartAutomatically, delay);
  }

  async function refreshTradeChartAutomatically() {
    if (!shouldAutoRefreshTradeChart()) {
      stopChartAutoRefresh();
      return;
    }
    if (state.chartAutoRefreshRunning) {
      scheduleChartAutoRefresh();
      return;
    }
    state.chartAutoRefreshRunning = true;
    try {
      await loadTradeChartBars({ silent: true, auto: true });
    } catch (err) {
      const now = Date.now();
      if (now - state.chartAutoRefreshErrorAt > 30000) {
        state.chartAutoRefreshErrorAt = now;
        pushLog("warn", "分钟K线自动刷新失败", err.message);
      }
    } finally {
      state.chartAutoRefreshRunning = false;
      scheduleChartAutoRefresh();
    }
  }

  async function refreshMinuteChartMarkers() {
    const securityID = normalizeSecurityID(state.barsSecurityID || currentSecurityID());
    const tradeDate = effectiveBarsTradeDate(state.barsTradeDate || currentChartTradeDate());
    if (!securityID || !tradeDate) {
      return;
    }
    await loadChartMarkers(securityID, tradeDate);
    renderMinuteChart();
  }

  let pendingLedgerRead = null;
  let ledgerReadAgain = false;

  async function loadAccountData() {
    if (!ledgerNotifications) return readAccountData();
    if (pendingLedgerRead) {
      ledgerReadAgain = true;
      return pendingLedgerRead;
    }
    pendingLedgerRead = readAccountData();
    try {
      await pendingLedgerRead;
    } finally {
      pendingLedgerRead = null;
      if (ledgerReadAgain && !switchingAccount) scheduleStreamRefresh();
      ledgerReadAgain = false;
    }
  }

  async function readAccountData() {
    if (!state.activeAccount) {
      return;
    }
    ensureLedgerQueryDefaults();
    const [assetResult, positionsResult, ordersResult, fillsResult, transfersResult] = await Promise.allSettled([
      fetchAssetForSelectedDate(),
      fetchPositionsPage(),
      fetchOrdersPage(),
      fetchFillsPage(),
      fetchComponentTransfersPage()
    ]);

    if (testLedger) {
      const warning = byID("ledgerWarning");
      const results = [assetResult, positionsResult, ordersResult, fillsResult, transfersResult];
      const failed = ["资金", "持仓", "委托", "成交", "划转"].filter((_, i) =>
        results[i].status !== "fulfilled" || !results[i].value);
      warning.hidden = failed.length === 0;
      warning.title = failed.join("、") + "缺少有效数据";
      state.ledgerPositionsFailed = positionsResult.status !== "fulfilled";
      if (state.ledgerPositionsFailed) {
        state.positions = [];
        state.positionsPage.next = "";
        resetPositionStats();
      }
      if (ordersResult.status !== "fulfilled") {
        state.orders = [];
        state.loadedOrdersDay = "";
      }
      if (fillsResult.status !== "fulfilled") state.fills = [];
      if (transfersResult.status !== "fulfilled") state.transfers = [];
    }

    if (assetResult.status === "fulfilled") {
      state.asset = assetResult.value;
    } else {
      state.asset = null;
      pushLog("warn", "资金读取失败", assetResult.reason.message);
    }
    if (positionsResult.status === "fulfilled") {
      state.positions = positionsResult.value.positions || [];
      state.positionsPage.next = positionsResult.value.next_cursor || "";
    } else {
      pushLog("warn", "持仓读取失败", positionsResult.reason.message);
    }
    if (ordersResult.status === "fulfilled") {
      state.ordersPage.next = ordersResult.value.next_cursor || "";
      updateOrders(ordersResult.value);
    } else {
      pushLog("warn", "订单读取失败", ordersResult.reason.message);
    }
    if (fillsResult.status === "fulfilled") {
      state.fills = fillsResult.value.fills || [];
      state.fillsPage.next = fillsResult.value.next_cursor || "";
    } else {
      pushLog("warn", "成交读取失败", fillsResult.reason.message);
    }
    if (transfersResult.status === "fulfilled") {
      state.transfers = transfersResult.value.transfers || [];
      state.transfersPage.next = transfersResult.value.next_cursor || "";
    } else {
      pushLog("warn", "ETF 划转读取失败", transfersResult.reason.message);
    }

    try {
      if (!state.ledgerPositionsFailed) await refreshPositionStatsSource();
    } catch (err) {
      state.positionStatsDirty = true;
      pushLog("warn", "全量持仓统计读取失败", err.message);
    }
    try {
      await refreshMetricFillsSource();
    } catch (err) {
      state.metricFillsDirty = true;
      pushLog("warn", "成交费用统计读取失败", err.message);
    }
    await enrichVisibleLedgerInstruments();

    renderAll();
  }

  function ensureLedgerQueryDefaults() {
    const day = defaultLedgerDate();
    if (!els.ordersTradeDate.value) {
      els.ordersTradeDate.value = defaultOrderLedgerDate();
    }
    if (!els.assetTradeDate.value) {
      els.assetTradeDate.value = day;
    }
  }

  function selectedOrdersTradeDate() {
    ensureLedgerQueryDefaults();
    const day = compactDate(els.ordersTradeDate.value);
    if (!day) {
      throw new Error("订单交易日需为 YYYYMMDD 或 YYYY-MM-DD");
    }
    return day;
  }

  function selectedAssetTradeDate() {
    ensureLedgerQueryDefaults();
    const day = compactDate(els.assetTradeDate.value);
    if (!day) {
      throw new Error("持仓交易日需为 YYYYMMDD 或 YYYY-MM-DD");
    }
    return day;
  }

  function resetPage(page) {
    page.cursor = "";
    page.previous = [];
    page.next = "";
    page.page = 1;
  }

  function resetLedgerPages() {
    resetPage(state.ordersPage);
    resetPage(state.fillsPage);
    resetPage(state.transfersPage);
    resetPage(state.positionsPage);
  }

  async function fetchAssetForSelectedDate() {
    const accountID = encodeURIComponent(state.activeAccount);
    const tradeDate = selectedAssetTradeDate();
    return fetchAssetForExport(accountID, tradeDate, true);
  }

  async function fetchAssetForExport(accountID, tradeDate, encoded = false) {
    const encodedAccountID = encoded ? accountID : encodeURIComponent(accountID);
    if (isCurrentPositionLedgerDate(tradeDate)) {
      const data = await request("/v1/accounts/" + encodedAccountID + "/asset");
      return data.asset || null;
    }
    const data = await request("/v1/accounts/" + encodedAccountID + "/asset?trade_date=" + encodeURIComponent(tradeDate));
    return data.asset || null;
  }

  async function fetchPositionsPage() {
    const accountID = encodeURIComponent(state.activeAccount);
    const tradeDate = selectedAssetTradeDate();
    const params = new URLSearchParams({
      limit: String(state.positionsPage.pageSize)
    });
    if (state.positionsPage.cursor) {
      params.set("cursor", state.positionsPage.cursor);
    }
    let path = "/v1/accounts/" + accountID + "/positions";
    if (!isCurrentPositionLedgerDate(tradeDate)) {
      path = "/v1/accounts/" + accountID + "/positions/history";
      params.set("trade_date", tradeDate);
    }
    return request(path + "?" + params.toString());
  }

  async function fetchAllPositionsForExport(accountID, tradeDate) {
    const encodedAccountID = encodeURIComponent(accountID);
    const current = isCurrentPositionLedgerDate(tradeDate);
    const path = current
      ? "/v1/accounts/" + encodedAccountID + "/positions"
      : "/v1/accounts/" + encodedAccountID + "/positions/history";
    const positions = [];
    const seenCursors = new Set();
    let cursor = "";
    for (let page = 0; page < 100; page += 1) {
      const params = new URLSearchParams({ limit: "2000" });
      if (!current) {
        params.set("trade_date", tradeDate);
      }
      if (cursor) {
        params.set("cursor", cursor);
      }
      const data = await request(path + "?" + params.toString());
      positions.push(...(Array.isArray(data.positions) ? data.positions : []));
      const nextCursor = String(data.next_cursor || "");
      if (!nextCursor) {
        return positions;
      }
      if (seenCursors.has(nextCursor)) {
        throw new Error("持仓分页游标重复，导出已停止");
      }
      seenCursors.add(nextCursor);
      cursor = nextCursor;
    }
    throw new Error("持仓记录超过前端导出上限，请缩小查询范围");
  }

  function exportPositionView(position, useLiveQuote) {
    if (useLiveQuote) {
      return livePositionView(position);
    }
    const qty = finiteNumber(position.quantity);
    const avgCost = finiteNumber(position.avg_cost);
    const price = finiteNumber(position.last_price);
    const marketValue = finiteNumber(position.market_value);
    const pnl = finiteNumber(position.unrealized_pnl);
    const dayPnl = finiteNumber(position.day_unrealized_pnl);
    const costAmount = qty !== null && avgCost !== null ? qty * avgCost : null;
    const dayBase = marketValue !== null && dayPnl !== null ? marketValue - dayPnl : null;
    return {
      quote: null,
      quoteItem: position,
      previousClosePrice: null,
      openPrice: null,
      price,
      marketValue,
      pnl,
      pnlRatio: pnl !== null && costAmount ? pnl / costAmount * 100 : null,
      dayPnl,
      dayPnlRatio: dayPnl !== null && dayBase ? dayPnl / dayBase * 100 : null
    };
  }

  function sortedExportPositions(positions, useLiveQuote) {
    const sort = state.tableSorts.positions;
    if (!sort || !sort.key) {
      return positions.slice();
    }
    return positions.map((position, index) => ({
      position,
      index,
      view: exportPositionView(position, useLiveQuote)
    })).sort((left, right) => {
      const compared = compareSortValues(
        exportPositionSortValue(left.position, left.view, sort.key),
        exportPositionSortValue(right.position, right.view, sort.key),
        sort.direction
      );
      return compared || left.index - right.index;
    }).map((item) => item.position);
  }

  function exportPositionSortValue(position, view, key) {
    switch (key) {
    case "symbol":
      return symbolText(position);
    case "name":
      return securityNameText(position);
    case "quantity":
      return finiteNumber(position.quantity);
    case "sellable_qty":
      return finiteNumber(position.sellable_qty);
    case "avg_cost":
      return finiteNumber(position.avg_cost);
    case "last_price":
      return finiteNumber(view.price);
    case "pre_close":
      return finiteNumber(view.previousClosePrice);
    case "open_price":
      return finiteNumber(view.openPrice);
    case "market_value":
      return finiteNumber(view.marketValue);
    case "pnl":
      return finiteNumber(view.pnl);
    case "day_pnl":
      return finiteNumber(view.dayPnl);
    case "updated_at":
      return timeSortValue(position.updated_at);
    default:
      return "";
    }
  }

  function exportAssetMetrics(asset, accountID, tradeDate, positions, useLiveQuote) {
    let marketValue = 0;
    let positionProfit = 0;
    let dayPositionProfit = 0;
    let hasMarketValue = false;
    let hasPositionProfit = false;
    let hasDayPositionProfit = false;
    for (const position of positions) {
      const view = exportPositionView(position, useLiveQuote);
      const rowMarketValue = finiteNumber(view.marketValue);
      const rowPositionProfit = finiteNumber(view.pnl);
      const rowDayPositionProfit = finiteNumber(view.dayPnl);
      if (rowMarketValue !== null) {
        marketValue += rowMarketValue;
        hasMarketValue = true;
      }
      if (rowPositionProfit !== null) {
        positionProfit += rowPositionProfit;
        hasPositionProfit = true;
      }
      if (rowDayPositionProfit !== null) {
        dayPositionProfit += rowDayPositionProfit;
        hasDayPositionProfit = true;
      }
    }
    const assetMarketValue = finiteNumber(asset.market_value);
    const effectiveMarketValue = hasMarketValue ? marketValue : assetMarketValue;
    const cashTotal = finiteNumber(asset.cash_total);
    const reverseRepoReceivable = finiteNumber(asset.reverse_repo_receivable) || 0;
    const commission = accountID === state.activeAccount && tradeDate === selectedAssetTradeDateSafe()
      ? metricCommission(asset)
      : finiteNumber(asset.commission);
    const closeProfit = accountDayProfitUnavailable(asset) ? null : accountID === state.activeAccount && tradeDate === selectedAssetTradeDateSafe()
      ? metricCloseProfit(asset)
      : finiteNumber(asset.close_profit);
    const effectiveDayPositionProfit = hasDayPositionProfit
      ? dayPositionProfit
      : finiteNumber(asset.day_unrealized_pnl);
    return {
      netAsset: cashTotal !== null && effectiveMarketValue !== null
        ? cashTotal + effectiveMarketValue + reverseRepoReceivable
        : finiteNumber(asset.net_asset),
      cashAvailable: finiteNumber(asset.cash_available),
      cashTotal,
      marketValue: effectiveMarketValue,
      stockValue: finiteNumber(asset.stock_value),
      fundValue: finiteNumber(asset.fund_value),
      reverseRepoReceivable,
      positionProfit: hasPositionProfit ? positionProfit : finiteNumber(asset.position_profit),
      closeProfit,
      commission,
      dayProfit: publishedAccountDayProfit(asset, accountID, tradeDate) ?? metricDayProfit(asset, effectiveDayPositionProfit, closeProfit, commission, hasDayPositionProfit),
      updatedAt: asset.updated_at || asset.captured_at || ""
    };
  }

  function csvCell(value) {
    if (value === null || value === undefined) {
      return "";
    }
    return '"' + String(value).replace(/"/g, '""') + '"';
  }

  function csvLine(values) {
    return values.map(csvCell).join(",");
  }

  function csvNumber(value) {
    const number = finiteNumber(value);
    return number === null ? "" : String(number);
  }

  function downloadCSVFile(filename, lines) {
    const blob = new Blob(["\ufeff" + lines.join("\r\n") + "\r\n"], {
      type: "text/csv;charset=utf-8"
    });
    const url = URL.createObjectURL(blob);
    const link = document.createElement("a");
    link.href = url;
    link.download = filename;
    document.body.appendChild(link);
    link.click();
    link.remove();
    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  async function exportAssetPositionsCSV() {
    if (!state.activeAccount) {
      showToast("请先选择账户", "error");
      return;
    }
    let tradeDate;
    try {
      tradeDate = selectedAssetTradeDate();
    } catch (err) {
      showToast(err.message, "error");
      return;
    }
    const accountID = state.activeAccount;
    const account = state.accounts.find((item) => item.account_id === accountID);
    const originalText = els.exportAssetButton.textContent;
    els.exportAssetButton.disabled = true;
    els.exportAssetButton.textContent = "导出中";
    try {
      const [assetResult, positions] = await Promise.all([
        fetchAssetForExport(accountID, tradeDate).then((asset) => ({ asset: asset || {}, error: "" }))
          .catch((err) => ({ asset: {}, error: err.message })),
        fetchAllPositionsForExport(accountID, tradeDate)
      ]);
      const useLiveQuote = isCurrentBusinessDate(tradeDate) && accountID === state.activeAccount;
      const sortedPositions = sortedExportPositions(positions, useLiveQuote);
      const metrics = exportAssetMetrics(assetResult.asset, accountID, tradeDate, positions, useLiveQuote);
      const exportedAt = new Date().toLocaleString("zh-CN", {
        timeZone: "Asia/Shanghai",
        hour12: false
      });
      const lines = [
        csvLine(["资金摘要"]),
        csvLine(["字段", "值"]),
        csvLine(["账户ID", accountID]),
        csvLine(["账户别名", account ? accountLabel(account) : accountID]),
        csvLine(["所属券商", account ? accountBrokerLabel(account) : "--"]),
        csvLine(["Broker ID", account && account.broker_id ? account.broker_id : "--"]),
        csvLine(["交易日", tradeDate]),
        csvLine(["导出时间(Asia/Shanghai)", exportedAt]),
        csvLine(["资金数据状态", assetResult.error ? "不可用: " + assetResult.error : "正常"]),
        csvLine(["总资产", csvNumber(metrics.netAsset)]),
        csvLine(["可用资金", csvNumber(metrics.cashAvailable)]),
        csvLine(["资金总额", csvNumber(metrics.cashTotal)]),
        csvLine(["证券市值", csvNumber(metrics.marketValue)]),
        csvLine(["股票市值", csvNumber(metrics.stockValue)]),
        csvLine(["基金市值", csvNumber(metrics.fundValue)]),
        csvLine(["逆回购应收", csvNumber(metrics.reverseRepoReceivable)]),
        csvLine(["持仓盈亏", csvNumber(metrics.positionProfit)]),
        csvLine(["平仓盈亏", csvNumber(metrics.closeProfit)]),
        csvLine(["手续费", csvNumber(metrics.commission)]),
        csvLine(["当日盈亏", csvNumber(metrics.dayProfit)]),
        csvLine(["当日盈亏状态", accountDayProfitStatusLabel(assetResult.asset)]),
        csvLine(["当日盈亏来源", publishedAccountDayProfit(assetResult.asset, accountID, tradeDate) !== null ? assetResult.asset.account_day_pnl_source : (accountDayProfitUnavailable(assetResult.asset) ? "暂无匹配的已发布账户绩效" : "持仓与柜台数据估算")]),
        csvLine(["当日盈亏绩效日", assetResult.asset.account_day_pnl_trade_date || ""]),
        csvLine(["资金更新时间", metrics.updatedAt]),
        "",
        csvLine(["持仓明细"]),
        csvLine([
          "账户ID", "交易日", "代码", "市场", "证券名称", "持仓数量", "可用数量",
          "日初数量", "当日数量", "成本价", "账本现价", "导出现价", "昨日收盘价", "今日开盘价", "市值",
          "持仓盈亏", "盈亏比例(%)", "当日盈亏", "当日盈亏比例(%)", "已结算盈亏",
          "股东代码", "快照类型", "更新时间"
        ])
      ];
      for (const position of sortedPositions) {
        const view = exportPositionView(position, useLiveQuote);
        lines.push(csvLine([
          accountID,
          tradeDate,
          symbolText(position),
          position.exchange || "",
          securityNameText(position) === "--" ? "" : securityNameText(position),
          csvNumber(position.quantity),
          csvNumber(position.sellable_qty),
          csvNumber(position.initial_qty),
          csvNumber(position.today_qty),
          csvNumber(position.avg_cost),
          csvNumber(position.last_price),
          csvNumber(view.price),
          csvNumber(view.previousClosePrice),
          csvNumber(view.openPrice),
          csvNumber(view.marketValue),
          csvNumber(view.pnl),
          csvNumber(view.pnlRatio),
          csvNumber(view.dayPnl),
          csvNumber(view.dayPnlRatio),
          csvNumber(position.settled_profit),
          position.shareholder_id || "",
          position.snapshot_type || (isCurrentPositionLedgerDate(tradeDate) ? "current" : "close"),
          position.updated_at || ""
        ]));
      }
      const filename = [
        "relay-asset-positions",
        accountID.replace(/[^0-9A-Za-z_-]/g, ""),
        tradeDate
      ].join("-") + ".csv";
      downloadCSVFile(filename, lines);
      pushLog("info", "资金持仓已导出", accountID + " / " + displayDate(tradeDate) + " / " + formatInt(sortedPositions.length) + " 条");
      showToast("已导出 " + formatInt(sortedPositions.length) + " 条持仓");
    } catch (err) {
      pushLog("error", "资金持仓导出失败", err.message);
      showToast("导出失败：" + err.message, "error");
    } finally {
      els.exportAssetButton.disabled = false;
      els.exportAssetButton.textContent = originalText;
    }
  }

  async function refreshPositionStatsSource(options = {}) {
    const tradeDate = selectedAssetTradeDateSafe();
    const accountID = state.activeAccount;
    const force = Boolean(options.force);
    if (!accountID || !isCurrentPositionLedgerDate(tradeDate)) {
      closePositionQuoteStreams();
      state.allPositions = [];
      state.allPositionsAccount = accountID || "";
      state.allPositionsLoadedDate = tradeDate;
      state.positionStatsDirty = false;
      return;
    }
    if (!force &&
      !state.positionStatsDirty &&
      state.allPositionsAccount === accountID &&
      state.allPositionsLoadedDate === tradeDate) {
      refreshPositionQuoteStreams();
      return;
    }

    const seq = ++state.positionStatsSeq;
    const allPositions = [];
    let cursor = "";
    for (let page = 0; page < 20; page += 1) {
      const params = new URLSearchParams({ limit: "2000" });
      if (cursor) {
        params.set("cursor", cursor);
      }
      const data = await request("/v1/accounts/" + encodeURIComponent(accountID) + "/positions?" + params.toString());
      allPositions.push(...(data.positions || []));
      cursor = data.next_cursor || "";
      if (!cursor) {
        break;
      }
    }
    if (cursor) {
      pushLog("warn", "全量持仓统计超过前端查询上限", "已读取 " + formatInt(allPositions.length) + " 条");
    }
    if (seq !== state.positionStatsSeq) {
      return;
    }
    state.allPositions = allPositions;
    state.allPositionsAccount = accountID;
    state.allPositionsLoadedDate = tradeDate;
    state.positionStatsDirty = false;
    refreshPositionQuoteStreams();
  }

  async function refreshMetricFillsSource(options = {}) {
    const tradeDate = selectedAssetTradeDateSafe();
    const accountID = state.activeAccount;
    const force = Boolean(options.force);
    if (!accountID || !tradeDate) {
      state.metricFills = [];
      state.metricFillsAccount = accountID || "";
      state.metricFillsLoadedDate = tradeDate || "";
      state.metricFillsDirty = false;
      return;
    }
    if (!force &&
      !state.metricFillsDirty &&
      state.metricFillsAccount === accountID &&
      state.metricFillsLoadedDate === tradeDate) {
      return;
    }

    const seq = ++state.metricFillsSeq;
    const allFills = [];
    let cursor = "";
    for (let page = 0; page < 20; page += 1) {
      const params = new URLSearchParams({
        account_id: accountID,
        limit: "500"
      });
      if (cursor) {
        params.set("cursor", cursor);
      }
      let path = "/v1/fills";
      if (controls?.paper || !isCurrentBusinessDate(tradeDate)) {
        path = "/v1/history/fills";
        params.set("trade_date", tradeDate);
      }
      const data = await request(path + "?" + params.toString());
      allFills.push(...(data.fills || []));
      cursor = data.next_cursor || "";
      if (!cursor) {
        break;
      }
    }
    if (cursor) {
      pushLog("warn", "成交费用统计超过前端查询上限", "已读取 " + formatInt(allFills.length) + " 条");
    }
    if (seq !== state.metricFillsSeq) {
      return;
    }
    state.metricFills = allFills;
    state.metricFillsAccount = accountID;
    state.metricFillsLoadedDate = tradeDate;
    state.metricFillsDirty = false;
  }

  async function fetchOrdersPage() {
    const tradeDate = selectedOrdersTradeDate();
    const params = new URLSearchParams({
      account_id: state.activeAccount,
      limit: String(state.ordersPage.pageSize)
    });
    if (state.ordersPage.cursor) {
      params.set("cursor", state.ordersPage.cursor);
    }
    let path = "/v1/orders";
    if (controls?.paper || !isCurrentBusinessDate(tradeDate)) {
      path = "/v1/history/orders";
      params.set("trade_date", tradeDate);
    }
    const page = await request(path + "?" + params.toString());
    return {...page, requestedDay: tradeDate};
  }

  async function fetchFillsPage() {
    const tradeDate = selectedOrdersTradeDate();
    const params = new URLSearchParams({
      account_id: state.activeAccount,
      limit: String(state.fillsPage.pageSize)
    });
    if (state.fillsPage.cursor) {
      params.set("cursor", state.fillsPage.cursor);
    }
    let path = "/v1/fills";
    if (controls?.paper || !isCurrentBusinessDate(tradeDate)) {
      path = "/v1/history/fills";
      params.set("trade_date", tradeDate);
    }
    return request(path + "?" + params.toString());
  }

  async function fetchComponentTransfersPage() {
    const tradeDate = selectedOrdersTradeDate();
    const params = new URLSearchParams({
      account_id: state.activeAccount,
      limit: String(state.transfersPage.pageSize)
    });
    if (state.transfersPage.cursor) {
      params.set("cursor", state.transfersPage.cursor);
    }
    let path = "/v1/transfers";
    if (controls?.paper || !isCurrentBusinessDate(tradeDate)) {
      path = "/v1/history/transfers";
      params.set("trade_date", tradeDate);
    }
    return request(path + "?" + params.toString());
  }

  async function enrichVisibleLedgerInstruments() {
    try {
      await ensureInstrumentsForItems([
        ...state.positions,
        ...state.orders,
        ...state.fills,
        ...state.transfers
      ]);
    } catch (err) {
      pushLog("warn", "证券名称补齐失败", err.message);
    }
  }

  async function loadQuoteForInput(options = {}) {
    const securityID = normalizeSecurityID(options.securityID || currentSecurityID());
    if (!securityID) {
      return;
    }
    const seq = ++state.quoteSeq;
    const futures = isFuturesSecurityID(securityID);
    if (state.quoteSecurityID !== securityID) {
      state.quoteSecurityID = securityID;
      state.marketSnapshot = null;
      state.marketMeta = null;
      state.marketError = "";
      state.priceEdited = false;
      els.priceInput.value = "";
      renderQuote();
      renderDepthBook();
    }
    updateRisk();
    connectQuoteStream(securityID);
    const params = new URLSearchParams({ security_id: securityID, limit: "1" });
    if (futures) params.set("allow_stale", "true");
    if (!futures) {
      params.set("market_level", "level1");
      params.set("data_scope", "realtime");
    }
    try {
      const metadataPromise = futures
        ? loadFuturesInstruments(splitSecurityID(securityID).exchange).catch((err) => {
          pushLog("warn", "期货合约目录读取失败", marketErrorMessage(err));
        })
        : ensureInstrumentsForItems([{ security_id: securityID }]).catch((err) => {
          pushLog("warn", "证券价位元数据刷新失败", err.message);
        });
      const path = futures ? "/v1/meridian/futures/snapshots?" : "/v1/meridian/market/snapshots?";
      const data = await request(path + params.toString(), {
        signal: options.signal
      });
      await metadataPromise;
      if (seq !== state.quoteSeq || securityID !== currentSecurityID()) {
        return;
      }
      if (data.error) {
        throw new Error(data.error.message || data.error.code || "Meridian quote error");
      }
      const items = Array.isArray(data.data) ? data.data : [];
      const incoming = futures ? latestFuturesSnapshot(items, securityID, state.marketSnapshot) : items.find((item) => item.security_id === securityID) || null;
      // A delayed HTTP snapshot must not replace a newer SSE observation.
      if (!state.marketSnapshot || incoming !== state.marketSnapshot || !futures) {
        state.marketSnapshot = incoming;
        state.marketMeta = data.meta || null;
      }
      state.marketError = "";
      if (!futures) registerInstrument(state.marketSnapshot);
      const marketDate = state.marketSnapshot && (state.marketSnapshot.trading_day || state.marketSnapshot.trade_date);
      const adopted = futures ? {} : maybeAdoptMarketDefaultDate(marketDate, "snapshot");
      if (futures) adoptFuturesChartDate(marketDate);
      renderQuote();
      renderDepthBook();
      applyQuotePrice();
      connectQuoteStream(securityID);
      if (adopted.ledgerChanged && state.initialized && state.activeAccount) {
        resetLedgerPages();
        loadAccountData().catch((err) => pushLog("warn", "交易日默认值刷新失败", err.message));
      }
    } catch (err) {
      if (err.name === "AbortError") {
        return;
      }
      if (seq !== state.quoteSeq || securityID !== currentSecurityID()) return;
      state.marketError = marketErrorMessage(err);
      renderQuote();
      renderDepthBook();
      pushLog("warn", "行情刷新失败", securityID + " " + state.marketError);
    }
  }

  async function loadSymbolSuggestions() {
    const [query, suffix] = els.symbolInput.value.trim().toUpperCase().split(".");
    if (suffix !== undefined && !currentSecurityID()) {
      hideSuggestions();
      return;
    }
    const seq = ++state.suggestionSeq;
    if (futuresMarketSelected() || /^[A-Z]/.test(query)) {
      try {
        const exchange = futuresMarketSelected() ? els.exchangeInput.value : "";
        const instruments = await loadFuturesInstruments(exchange);
        if (seq !== state.suggestionSeq) {
          return;
        }
        state.symbolSuggestions = instruments
          .filter((item) => [item.symbol, item.security_id, item.source_instrument_id, item.name, item.product_id].some(value => String(value || "").toUpperCase().includes(query)))
          .sort((a, b) => Number(b.symbol === query) - Number(a.symbol === query) || a.security_id.localeCompare(b.security_id))
          .map(instrumentSuggestion)
          .slice(0, 10);
        state.activeSuggestion = state.symbolSuggestions.length > 0 ? 0 : -1;
        renderSymbolSuggestions();
        return;
      } catch (err) {
        if (err.name !== "AbortError") {
          pushLog("warn", "期货代码补全失败", err.message);
        }
        if (seq === state.suggestionSeq) { state.symbolSuggestions = []; renderSymbolSuggestions(); }
        return;
      }
    }
    const exchange = suffix ? els.exchangeInput.value : inferExchange(query);
    const local = localSymbolSuggestions(query).filter(item => !suffix || item.exchange === exchange);
    if (query.length < 3) {
      state.symbolSuggestions = local;
      state.activeSuggestion = state.symbolSuggestions.length > 0 ? 0 : -1;
      renderSymbolSuggestions();
      return;
    }
    try {
      const instruments = await loadInstruments(exchange);
      if (seq !== state.suggestionSeq) {
        return;
      }
      state.symbolSuggestions = mergeSuggestions(
        instruments.filter((item) => item.exchange === exchange && item.symbol.startsWith(query)).map(instrumentSuggestion),
        local
      );
      state.activeSuggestion = state.symbolSuggestions.length > 0 ? 0 : -1;
      renderSymbolSuggestions();
    } catch (err) {
      if (err.name !== "AbortError") {
        pushLog("warn", "代码补全失败", err.message);
      }
      if (seq === state.suggestionSeq) {
        state.symbolSuggestions = local;
        state.activeSuggestion = state.symbolSuggestions.length > 0 ? 0 : -1;
        renderSymbolSuggestions();
      }
    }
  }

  async function loadInstruments(exchange) {
    const cacheKey = exchange || "SH";
    if (state.instrumentCache.has(cacheKey)) {
      return state.instrumentCache.get(cacheKey);
    }
    const pages = [];
    for (const instrumentType of ["stock", "etf", "convertible_bond"]) {
      let cursor = "";
      for (let page = 0; page < 3; page += 1) {
        const params = new URLSearchParams({
          exchange: cacheKey,
          instrument_type: instrumentType,
          status: "active",
          limit: "1000"
        });
        if (cursor) {
          params.set("cursor", cursor);
        }
        const data = await request("/v1/meridian/metadata/instruments?" + params.toString());
        if (data.error) {
          throw new Error(data.error.message || data.error.code || "Meridian metadata error");
        }
        const items = Array.isArray(data.data) ? data.data : [];
        pages.push(...items.map((item) => {
          const parsed = splitSecurityID(item.security_id || "");
          const instrument = {
            ...item,
            symbol: parsed.symbol,
            exchange: parsed.exchange
          };
          registerInstrument(instrument);
          return instrument;
        }));
        cursor = data.meta && data.meta.next_cursor ? String(data.meta.next_cursor) : "";
        if (!cursor) {
          break;
        }
      }
    }
    state.instrumentCache.set(cacheKey, pages);
    return pages;
  }

  async function loadFuturesInstruments(exchange = "") {
    const cacheKey = "futures:" + exchange + ":" + currentBusinessDate();
    if (state.instrumentCache.has(cacheKey)) {
      return state.instrumentCache.get(cacheKey);
    }
    const params = new URLSearchParams({ trading_statuses: "active,active_observed", limit: "1000" });
    if (exchange) params.set("exchange_ids", exchange);
    const items = [];
    const cursors = new Set();
    let publication = "";
    for (let page = 0; ; page += 1) {
      if (page >= 20) throw new Error("合约目录超过分页上限");
      const data = await request("/v1/meridian/futures/instruments?" + params.toString());
      if (data.error) throw new Error(data.error.message || "Meridian futures catalog error");
      const snapshotID = data.meta && data.meta.publication_snapshot_id;
      if (publication && snapshotID !== publication) throw new Error("合约目录版本变化，请刷新重试");
      if (snapshotID) { publication = snapshotID; params.set("publication_snapshot_id", publication); }
      items.push(...(Array.isArray(data.data) ? data.data : []));
      const cursor = data.meta && data.meta.next_cursor;
      if (!cursor) break;
      if (cursors.has(cursor)) throw new Error("合约目录游标重复");
      cursors.add(cursor);
      params.set("cursor", cursor);
    }
    const rows = items.filter((item) => isFuturesSecurityID(item.security_id)).map((item) => {
      const parsed = splitSecurityID(item.security_id || "");
      const instrument = {
        ...item,
        symbol: parsed.symbol,
        exchange: parsed.exchange,
        name: futuresDisplayName(item),
        instrument_type: "futures",
        status: item.trading_status || ""
      };
      registerInstrument(instrument);
      for (const select of [els.exchangeInput, els.marketSelector]) {
        if (select && !Array.from(select.options).some(option => option.value === parsed.exchange)) {
          const option = document.createElement("option");
          option.value = parsed.exchange;
          option.textContent = parsed.exchange;
          select.append(option);
        }
      }
      return instrument;
    });
    state.instrumentCache.set(cacheKey, rows);
    return rows;
  }

  function instrumentSuggestion(instrument) {
    const securityID = String(instrument.security_id || "");
    const parsed = splitSecurityID(securityID);
    return {
      security_id: securityID,
      symbol: parsed.symbol,
      exchange: parsed.exchange,
      name: instrument.name || "",
      instrument_type: instrument.instrument_type || "",
      price_tick: instrument.price_tick,
      price_decimals: instrument.price_decimals,
      price_tick_source: instrument.price_tick_source || "",
      price_tick_as_of_date: instrument.price_tick_as_of_date,
      status: instrument.status || "",
      trade_date: "",
      last: ""
    };
  }

  function localSymbolSuggestions(query) {
    const rows = []
      .concat(state.positions || [])
      .concat(state.orders || [])
      .concat(state.fills || []);
    return mergeSuggestions(rows.map((item) => {
      const securityID = itemSecurityID(item);
      const {symbol, exchange} = splitSecurityID(securityID);
      return {
        security_id: securityID,
        symbol,
        exchange,
        name: item.name || "",
        instrument_type: item.instrument_type || "",
        status: "",
        trade_date: "",
        last: item.last_price || item.limit_price || item.price || ""
      };
    })).filter((item) => !query || item.symbol.startsWith(query) || item.security_id.startsWith(query));
  }

  function mergeSuggestions(...groups) {
    const merged = [];
    const seen = new Set();
    for (const group of groups) {
      for (const item of group || []) {
        if (!item || !item.security_id || seen.has(item.security_id)) {
          continue;
        }
        seen.add(item.security_id);
        merged.push(item);
      }
    }
    return merged.slice(0, 10);
  }

  function updateOrders(page) {
    const nextOrders = page.orders || [];
    state.loadedOrdersDay = page.requestedDay;
    const now = Date.now();
    for (const order of nextOrders) {
      const id = order.gateway_order_id || order.client_order_id || "";
      const signature = [
        order.status,
        order.day_end?.reason,
        order.gateway_status,
        order.cum_filled_qty,
        order.leaves_qty,
        order.last_updated_at,
        order.reject_message
      ].join("|");
      const previous = state.orderSignatures.get(id);
      if (previous && previous !== signature) {
        if (order.day_end) state.changedOrders.delete(id);
        else state.changedOrders.set(id, now);
        pushLog("info", "订单状态更新", id + " -> " + orderStatusText(order));
      }
      state.orderSignatures.set(id, signature);
    }
    state.orders = nextOrders;
    if (!state.selectedOrderID && state.orders.length > 0) {
      state.selectedOrderID = state.orders[0].gateway_order_id;
    }
  }

  function notifyResearchContext() {
    const account = state.accounts.find((item) => item.account_id === state.activeAccount);
    window.dispatchEvent(new CustomEvent("relay:research-context", {detail: {
      active: state.activeView === "research", accountID: state.activeAccount || "",
      label: account ? accountLabel(account) : ""
    }}));
  }

  // A new document separates request callbacks, subscriptions and unsent
  // drafts. Only carry a verified directory selection and a supported view.
  function openAccount(id) {
    const target = state.accounts.find(a => a.account_id === id);
    if (!target || id === state.activeAccount || switchingAccount) return;
    switchingAccount = true;
    closeTerminalStreams();
    document.body.inert = true;
    els.priceInput.value = "";
    els.qtyInput.value = "";
    els.batchPasteInput.value = "";
    state.batchRows = [];
    state.selectedOrderID = "";
    const query = new URLSearchParams({terminal_account: id, terminal_scope: target.environment});
    let view = state.activeView;
    if (target.environment === "test" && !ledgerViews.includes(view)) view = "asset";
    window.location.assign("/trade?" + query + (view === "trade" ? "" : "#" + view));
  }

  function renderAccountScopes() {
    const group = byID("accountScopes");
    group.replaceChildren();
    for (const [env, label] of [["production", "实盘"], ["test", "仿真"]]) {
      const rows = state.accounts.filter(a => a.environment === env);
      const button = document.createElement("button");
      button.type = "button";
      button.dataset.scope = env;
      button.textContent = label + " " + rows.length;
      button.setAttribute("aria-pressed", String((env === "test") === testLedger));
      button.disabled = !rows.length;
      button.addEventListener("click", () => {
        if ((env === "test") !== testLedger && rows.length) openAccount(rows[0].account_id);
      });
      group.appendChild(button);
    }
  }

  function renderAccounts() {
    controls?.reset();
    notifyResearchContext();
    els.accountTabs.innerHTML = "";
    els.orderAccount.innerHTML = "";
    els.batchAccount.innerHTML = "";
    if (scopedTerminal) renderAccountScopes();
    if (state.accounts.length === 0) {
      els.accountTabs.innerHTML = '<button type="button" class="active">无账户</button>';
      updateBatchGuard();
      return;
    }
    for (const account of state.accounts) {
      const label = accountLabel(account);
      const suffix = accountSuffix(account);
      const tab = document.createElement("button");
      tab.type = "button";
      tab.className = account.account_id === state.activeAccount ? "active" : "";
      tab.title = label + " / " + suffix;
      const strong = document.createElement("strong");
      strong.textContent = label;
      const small = document.createElement("small");
      small.textContent = suffix;
      tab.appendChild(strong);
      tab.appendChild(small);
      tab.addEventListener("click", async () => {
        if (scopedTerminal) return openAccount(account.account_id);
        state.activeAccount = account.account_id;
        state.selectedOrderID = "";
        state.performanceLoaded = false;
        state.performanceContribution = null;
        resetLedgerPages();
        resetPositionStats();
        renderAccounts();
        if (state.activeView === "batch") {
          els.batchIdempotencyKey.value = newBatchIdempotencyKey();
          invalidateBatchValidation("账户已切换，请重新校验批次。");
          renderBatchEditor();
        }
        connectEventStream();
        if (viewUsesLiveAccountData()) {
          await refreshNow();
        }
        if (state.activeView === "trade") {
          await loadTradeChartBars({ silent: true });
        }
        if (state.activeView === "performance" || state.activeView === "snapshots") {
          await loadPerformance();
        }
      });
      if (!scopedTerminal || (account.environment === "test") === testLedger) els.accountTabs.appendChild(tab);

      const option = document.createElement("option");
      option.value = account.account_id;
      option.textContent = label === account.account_id
        ? suffix
        : label + " - " + account.account_id + " / " + accountBrokerLabel(account);
      option.selected = account.account_id === state.activeAccount;
      if (scopedTerminal) option.textContent = (account.environment === "test" ? "仿真 · " : "实盘 · ") + option.textContent;
      els.orderAccount.appendChild(option);

      const batchOption = option.cloneNode(true);
      els.batchAccount.appendChild(batchOption);
    }
    const editButton = document.createElement("button");
    editButton.type = "button";
    editButton.className = "alias-edit";
    editButton.textContent = "别名";
    editButton.title = "编辑当前账户的服务端显示别名";
    editButton.disabled = !state.activeAccount;
    editButton.addEventListener("click", editActiveAccountAlias);
    if (!testLedger) els.accountTabs.appendChild(editButton);
    if (testLedger) {
      const active = els.accountTabs.querySelector("button.active");
      if (active) els.accountTabs.scrollLeft += active.getBoundingClientRect().left - els.accountTabs.getBoundingClientRect().left;
    }
    if (state.activeAccount && /^manual-batch-account-/.test(els.batchIdempotencyKey.value)) {
      els.batchIdempotencyKey.value = newBatchIdempotencyKey();
      invalidateBatchValidation("账户上下文已就绪，请校验批次。");
    }
    updateRisk();
    updateBatchGuard();
  }

  function accountLabel(account) {
    const accountID = account && account.account_id ? String(account.account_id) : "";
    return String(account && account.alias || accountID || "未命名账户").trim();
  }

  function accountSuffix(account) {
    const parts = [];
    if (account && account.account_id) {
      parts.push(account.account_id);
    }
    if (account && account.broker_id) {
      parts.push(accountBrokerLabel(account));
    }
    if (account && account.trading_enabled === false) {
      parts.push(account.environment === "test" && account.manual_controls ? "仿真" :
        testQueryButton && account.account_id === selectedID ? "仅查询" : "只读");
    }
    if (account && account.simulated) {
      parts.push("模拟");
    }
    return parts.join(" / ") || "--";
  }

  function accountBrokerLabel(account) {
    const brokerID = String(account && account.broker_id || "").trim();
    if (brokerID.toLowerCase() === "huaxin") {
      return "华鑫证券";
    }
    return brokerID || "未标注券商";
  }

  function accountTradingEnabled(accountID) {
    if (switchingAccount || testLedger || (scopedTerminal && (accountID !== state.activeAccount || state.environment !== "production"))) return false;
    const account = state.accounts.find((item) => item.account_id === accountID);
    return Boolean(account && account.enabled !== false && account.trading_enabled === true);
  }

  function selectedOrderAccountCanTrade() {
    return accountTradingEnabled(els.orderAccount.value || state.activeAccount);
  }

  function activeAccountLabel() {
    const account = state.accounts.find((item) => item.account_id === state.activeAccount);
    return account ? accountLabel(account) : state.activeAccount;
  }

  async function editActiveAccountAlias() {
    const account = state.accounts.find((item) => item.account_id === state.activeAccount);
    if (!account) {
      showToast("请先选择账户", "error");
      return;
    }
    const current = accountLabel(account) === account.account_id ? "" : accountLabel(account);
    const next = window.prompt("账户别名：" + account.account_id + "\n留空则恢复配置默认别名", current);
    if (next === null) {
      return;
    }
    const alias = String(next).trim().slice(0, 24);
    try {
      const data = await request("/v1/accounts/" + encodeURIComponent(account.account_id) + "/alias", {
        method: "PATCH",
        body: { alias }
      });
      const updated = data.account || {};
      state.accounts = state.accounts.map((item) => {
        if (item.account_id !== account.account_id) {
          return item;
        }
        return Object.assign({}, item, { alias: updated.alias || "" });
      });
      renderAccounts();
      renderPerformance();
      showToast(alias ? "账户别名已保存" : "已恢复配置默认别名");
    } catch (err) {
      pushLog("error", "账户别名保存失败", err.message);
      showToast("账户别名保存失败：" + err.message, "error");
    }
  }

  function setLedgerTime(element, timestamp) {
    if (element.dataset.timestamp === String(timestamp)) return;
    element.dataset.timestamp = String(timestamp);
    if (!(timestamp > 0)) {
      element.textContent = "--";
      return;
    }
    const at = new Date(timestamp);
    element.textContent = displayDate(businessDateCompact(at)) + " " + formatTime(at);
  }

  function renderMetrics() {
    const asset = state.asset || {};
    if (testLedger) setLedgerTime(byID("ledgerAssetTime"), timeSortValue(asset.updated_at));
    const liveTotals = livePortfolioTotals();
    const marketValue = liveTotals ? liveTotals.marketValue : asset.market_value;
    const positionProfit = liveTotals ? liveTotals.positionProfit : asset.position_profit;
    const dayPositionProfit = liveTotals ? liveTotals.dayPositionProfit : asset.day_unrealized_pnl;
    const stockValue = liveTotals ? liveTotals.stockValue : asset.stock_value;
    const fundValue = liveTotals ? liveTotals.fundValue : asset.fund_value;
    const commission = metricCommission(asset);
    const closeProfit = metricCloseProfit(asset);
    const dayProfit = metricDayProfit(asset, dayPositionProfit, closeProfit, commission, Boolean(liveTotals));
    const netAsset = liveTotals ? liveTotals.netAsset : asset.net_asset;
    els.netAsset.textContent = formatNumber(netAsset);
    els.netAsset.title = "资金总额 " + formatNumber(asset.cash_total) + " + 证券市值 " + formatNumber(marketValue) + " + 逆回购应收 " + formatNumber(asset.reverse_repo_receivable);
    els.cashAvailable.textContent = formatNumber(asset.cash_available);
    els.marketValue.textContent = formatNumber(marketValue);
    els.dayProfit.textContent = accountDayProfitUnavailable(asset) ? accountDayProfitStatusLabel(asset) : formatSigned(dayProfit);
    els.dayProfit.className = dayProfit === null ? "" : (Number(dayProfit) < 0 ? "down" : "up");
    els.dayProfit.title = publishedAccountDayProfit(asset) !== null
      ? displayDate(asset.account_day_pnl_trade_date) + " · 已发布账户绩效 · " + asset.account_day_pnl_source
      : (accountDayProfitUnavailable(asset) ? "收盘资产已保存；" + accountDayProfitStatusLabel(asset) + "，不使用柜台成本估算账户收益" : "持仓与柜台数据估算，非已发布账户绩效");
    els.cashTotal.textContent = formatNumber(asset.cash_total);
    els.stockValue.textContent = formatNumber(stockValue);
    els.fundValue.textContent = formatNumber(fundValue);
    els.reverseRepoReceivable.textContent = formatNumber(asset.reverse_repo_receivable);
    els.positionProfit.textContent = formatSigned(positionProfit);
    els.positionProfit.className = Number(positionProfit) < 0 ? "down" : "up";
    els.closeProfit.textContent = formatSigned(closeProfit);
    els.closeProfit.className = Number(closeProfit) < 0 ? "down" : "up";
    els.commission.textContent = formatNumber(commission);
    els.availableCash.textContent = formatNumber(asset.cash_available);
    const price = Number(els.priceInput.value);
    const maxBuy = price > 0 ? Math.floor(Number(asset.cash_available || 0) / price / 100) * 100 : 0;
    els.maxBuy.textContent = maxBuy > 0 ? formatInt(maxBuy) : "--";
  }

  function formatSigned(value) {
    if (value === null || value === undefined || value === "") {
      return "--";
    }
    const number = Number(value);
    if (!Number.isFinite(number)) {
      return "--";
    }
    const prefix = number > 0 ? "+" : "";
    return prefix + formatNumber(number);
  }

  function metricCommission(asset) {
    const assetCommission = finiteNumber(asset && asset.commission);
    if (assetCommission !== null) {
      return assetCommission;
    }
    if (state.metricFillsAccount !== state.activeAccount ||
      state.metricFillsLoadedDate !== selectedAssetTradeDateSafe() ||
      state.metricFillsDirty) {
      return null;
    }
    return state.metricFills.reduce((total, fill) => total + fillFee(fill), 0);
  }

  function fillFee(fill) {
    const direct = finiteNumber(fill && fill.fee);
    if (direct !== null) {
      return direct;
    }
    const context = fill && fill.adapter_context;
    const adapterFee = finiteNumber(context && (context.fee ?? context.nFee));
    return adapterFee !== null ? adapterFee : 0;
  }

  function metricCloseProfit(asset) {
    if (accountDayProfitUnavailable(asset)) {
      return null;
    }
    const assetCloseProfit = finiteNumber(asset && asset.close_profit);
    if (assetCloseProfit !== null) {
      return assetCloseProfit;
    }
    if (publishedAccountDayProfit(asset) !== null) {
      return null;
    }
    return estimatedCloseProfit();
  }

  function accountDayProfitUnavailable(asset) {
    const status = String(asset && asset.account_day_pnl_status || "");
    return status !== "" && status !== "available";
  }

  function accountDayProfitStatusLabel(asset) {
    const status = String(asset && asset.account_day_pnl_status || "");
    if (status === "available") return "已发布";
    if (status === "blocked") return "待复核";
    if (status === "snapshot_mismatch") return "待核对";
    return status ? "待核算" : "估算";
  }

  function publishedAccountDayProfit(asset, accountID = state.activeAccount, tradeDate = selectedAssetTradeDateSafe()) {
    if (!asset || accountDayProfitUnavailable(asset) || asset.account_id !== accountID ||
      !String(asset.account_day_pnl_source || "").startsWith("performance_economic_nav.v2.") ||
      compactDate(asset.account_day_pnl_trade_date) !== compactDate(tradeDate)) {
      return null;
    }
    return finiteNumber(asset.account_day_pnl);
  }

  function metricDayProfit(asset, dayPositionProfit, closeProfit, commission, preferComputed = false) {
    if (accountDayProfitUnavailable(asset)) {
      return null;
    }
    const published = publishedAccountDayProfit(asset);
    if (published !== null) {
      return published;
    }
    const assetDayProfit = finiteNumber(asset && asset.day_profit);
    if (!preferComputed && assetDayProfit !== null) {
      return assetDayProfit;
    }
    const parts = [dayPositionProfit, closeProfit, commission].map(finiteNumber);
    if (parts.every((value) => value === null)) {
      return assetDayProfit;
    }
    return (parts[0] || 0) + (parts[1] || 0) - (parts[2] || 0);
  }

  function estimatedCloseProfit() {
    const tradeDate = selectedAssetTradeDateSafe();
    if (state.metricFillsAccount !== state.activeAccount ||
      state.metricFillsLoadedDate !== tradeDate ||
      state.metricFillsDirty ||
      state.allPositionsAccount !== state.activeAccount ||
      state.allPositionsLoadedDate !== tradeDate ||
      state.positionStatsDirty) {
      return null;
    }
    const avgCostBySecurity = new Map();
    for (const position of state.allPositions) {
      const securityID = itemSecurityID(position);
      const avgCost = finiteNumber(position.avg_cost);
      if (securityID && avgCost !== null) {
        avgCostBySecurity.set(securityID, avgCost);
      }
    }
    let total = 0;
    let hasEstimate = false;
    for (const fill of state.metricFills) {
      if (String(fill.trade_side || "").toUpperCase() !== "S") {
        continue;
      }
      const securityID = itemSecurityID(fill);
      const avgCost = avgCostBySecurity.get(securityID);
      const price = finiteNumber(fill.price);
      const qty = finiteNumber(fill.qty);
      if (avgCost === undefined || price === null || qty === null) {
        continue;
      }
      total += (price - avgCost) * qty;
      hasEstimate = true;
    }
    return hasEstimate ? total : null;
  }

  function quoteForPosition(position) {
    const securityID = itemSecurityID(position);
    if (!securityID) {
      return null;
    }
    return state.positionQuotes.get(securityID) || null;
  }

  function finiteNumber(value) {
    if (value === null || value === undefined || value === "") {
      return null;
    }
    const number = Number(value);
    return Number.isFinite(number) ? number : null;
  }

  function livePositionView(position) {
    const quote = quoteForPosition(position);
    const qty = finiteNumber(position.quantity);
    const avgCost = finiteNumber(position.avg_cost);
    const quotedLast = finiteNumber(quote && quote.last);
    const previousClosePrice = finiteNumber(quote && quote.pre_close);
    const openPrice = finiteNumber(quote && quote.open);
    const ledgerLast = finiteNumber(position.last_price);
    const price = quotedLast !== null && quotedLast > 0 ? quotedLast : ledgerLast;
    const ledgerMarketValue = finiteNumber(position.market_value);
    const marketValue = qty !== null && price !== null ? qty * price : ledgerMarketValue;
    const costAmount = qty !== null && avgCost !== null ? qty * avgCost : null;
    const ledgerPnl = finiteNumber(position.unrealized_pnl);
    let pnl = ledgerPnl;
    if (marketValue !== null && costAmount !== null) {
      pnl = marketValue - costAmount;
    }
    let pnlRatio = null;
    if (pnl !== null && costAmount !== null && costAmount !== 0) {
      pnlRatio = pnl / costAmount * 100;
    }
    const ledgerDayPnl = finiteNumber(position.day_unrealized_pnl);
    let dayPnl = ledgerDayPnl;
    let dayCostAmount = null;
    if (ledgerMarketValue !== null && ledgerDayPnl !== null) {
      dayCostAmount = ledgerMarketValue - ledgerDayPnl;
    } else if (qty !== null && price !== null) {
      const todayQty = effectiveTodayPositionQty(position);
      const oldQty = Math.max(qty - todayQty, 0);
      if (oldQty > 0 && openPrice !== null && openPrice > 0) {
        dayCostAmount = oldQty * openPrice;
      }
      if (todayQty > 0 && avgCost !== null && avgCost > 0) {
        dayCostAmount = (dayCostAmount || 0) + todayQty * avgCost;
      }
    }
    if (marketValue !== null && dayCostAmount !== null && dayCostAmount > 0) {
      dayPnl = marketValue - dayCostAmount;
    }
    let dayPnlRatio = null;
    if (dayPnl !== null && dayCostAmount !== null && dayCostAmount !== 0) {
      dayPnlRatio = dayPnl / dayCostAmount * 100;
    }
    return {
      quote,
      quoteItem: quote || position,
      previousClosePrice,
      openPrice,
      price,
      marketValue,
      pnl,
      pnlRatio,
      dayPnl,
      dayPnlRatio
    };
  }

  function effectiveTodayPositionQty(position) {
    const qty = finiteNumber(position && position.quantity);
    if (qty === null || qty <= 0) {
      return 0;
    }
    const todayQty = finiteNumber(position.today_qty);
    if (todayQty !== null && todayQty > 0) {
      return Math.min(todayQty, qty);
    }
    const sellableQty = finiteNumber(position.sellable_qty);
    if (sellableQty !== null && sellableQty >= 0 && sellableQty < qty) {
      return qty - sellableQty;
    }
    return 0;
  }

  function sortedRows(rows, table) {
    const sort = state.tableSorts[table];
    if (!sort || !sort.key) {
      return rows.slice();
    }
    return rows.map((row, index) => ({ row, index }))
      .sort((left, right) => {
        const compared = compareSortValues(
          tableSortValue(left.row, table, sort.key),
          tableSortValue(right.row, table, sort.key),
          sort.direction
        );
        return compared || left.index - right.index;
      })
      .map((item) => item.row);
  }

  function compareSortValues(left, right, direction) {
    const dir = direction === "asc" ? 1 : -1;
    const leftEmpty = left === null || left === undefined || left === "";
    const rightEmpty = right === null || right === undefined || right === "";
    if (leftEmpty && rightEmpty) {
      return 0;
    }
    if (leftEmpty) {
      return 1;
    }
    if (rightEmpty) {
      return -1;
    }
    if (typeof left === "number" && typeof right === "number") {
      return (left - right) * dir;
    }
    return String(left).localeCompare(String(right), "zh-CN", {
      numeric: true,
      sensitivity: "base"
    }) * dir;
  }

  function tableSortValue(row, table, key) {
    if (table === "positions") {
      return positionSortValue(row, key);
    }
    if (table === "orders") {
      return orderSortValue(row, key);
    }
    if (table === "fills") {
      return fillSortValue(row, key);
    }
    if (table === "transfers") {
      return transferSortValue(row, key);
    }
    return "";
  }

  function positionSortValue(position, key) {
    const view = livePositionView(position);
    switch (key) {
    case "symbol":
      return symbolText(position);
    case "name":
      return securityNameText(position);
    case "quantity":
      return finiteNumber(position.quantity);
    case "sellable_qty":
      return finiteNumber(position.sellable_qty);
    case "avg_cost":
      return finiteNumber(position.avg_cost);
    case "last_price":
      return finiteNumber(view.price);
    case "pre_close":
      return finiteNumber(view.previousClosePrice);
    case "open_price":
      return finiteNumber(view.openPrice);
    case "market_value":
      return finiteNumber(view.marketValue);
    case "pnl":
      return finiteNumber(view.pnl);
    case "day_pnl":
      return finiteNumber(view.dayPnl);
    case "updated_at":
      return timeSortValue(position.updated_at);
    default:
      return "";
    }
  }

  function orderSortValue(order, key) {
    switch (key) {
    case "req_id":
      return order.client_order_id || order.gateway_order_id || "";
    case "symbol":
      return symbolText(order);
    case "name":
      return securityNameText(order);
    case "side":
      return String(order.trade_side || "");
    case "price":
      return finiteNumber(order.limit_price);
    case "quantity":
      return finiteNumber(order.order_qty);
    case "filled_qty":
      return finiteNumber(order.cum_filled_qty);
    case "counter":
      return String(order.order_id || order.order_stream_id || "");
    case "status":
      return String(order.status || "");
    case "created_at":
      return timeSortValue(order.created_at || order.inserted_at);
    case "updated_at":
      return timeSortValue(order.last_updated_at || order.terminal_at || order.accepted_at || order.created_at || order.inserted_at);
    default:
      return "";
    }
  }

  function fillSortValue(fill, key) {
    const order = orderForFill(fill);
    switch (key) {
    case "fill_id":
      return fill.fill_id || "";
    case "req_id":
      return order.client_order_id || fill.gateway_order_id || "";
    case "counter":
      return String(fill.order_id || order.order_id || fill.order_stream_id || order.order_stream_id || "");
    case "symbol":
      return symbolText(fill);
    case "name":
      return securityNameText(fill, order);
    case "side":
      return String(fill.trade_side || order.trade_side || "");
    case "price":
      return finiteNumber(fill.price);
    case "quantity":
      return finiteNumber(fill.qty);
    case "matched_at":
      return timeSortValue(fill.matched_at);
    default:
      return "";
    }
  }

  function transferSortValue(transfer, key) {
    const order = orderForFill(transfer);
    switch (key) {
    case "fill_id":
      return transfer.fill_id || "";
    case "req_id":
      return order.client_order_id || transfer.gateway_order_id || "";
    case "counter":
      return String(transfer.order_id || order.order_id || transfer.order_stream_id || order.order_stream_id || "");
    case "symbol":
      return symbolText(transfer);
    case "name":
      return securityNameText(transfer, order);
    case "side":
      return String(transfer.trade_side || order.trade_side || "");
    case "quantity":
      return finiteNumber(transfer.component_qty || transfer.qty);
    case "matched_at":
      return timeSortValue(transfer.matched_at);
    default:
      return "";
    }
  }

  function timeSortValue(value) {
    if (!value) {
      return null;
    }
    const timestamp = new Date(value).getTime();
    return Number.isFinite(timestamp) ? timestamp : null;
  }

  function defaultSortDirection(_table, key) {
    if (key === "symbol" || key === "name" || key === "req_id" || key === "fill_id" || key === "side" || key === "status") {
      return "asc";
    }
    return "desc";
  }

  function setTableSort(table, key) {
    if (!state.tableSorts[table]) {
      return;
    }
    const current = state.tableSorts[table];
    if (current.key === key) {
      current.direction = current.direction === "asc" ? "desc" : "asc";
    } else {
      state.tableSorts[table] = {
        key,
        direction: defaultSortDirection(table, key)
      };
    }
    if (table === "positions") {
      if (clientPositionPagingEnabled()) {
        state.positionsPage.page = 1;
      }
      renderPositions();
      return;
    }
    if (table === "orders" || table === "fills" || table === "transfers") {
      renderBlotter();
    }
  }

  function updateSortHeaders(table) {
    const sort = state.tableSorts[table];
    const headers = document.querySelectorAll('th.sortable[data-sort-table="' + table + '"]');
    for (const header of headers) {
      const active = sort && header.dataset.sortKey === sort.key;
      header.classList.toggle("sorted", active);
      header.classList.toggle("asc", active && sort.direction === "asc");
      header.classList.toggle("desc", active && sort.direction === "desc");
      header.setAttribute("aria-sort", active ? (sort.direction === "asc" ? "ascending" : "descending") : "none");
    }
  }

  function livePortfolioTotals() {
    const tradeDate = selectedAssetTradeDateSafe();
    if (!isCurrentPositionLedgerDate(tradeDate) ||
      state.positionStatsDirty ||
      state.allPositionsAccount !== state.activeAccount ||
      state.allPositionsLoadedDate !== tradeDate) {
      return null;
    }
    let marketValue = 0;
    let positionProfit = 0;
    let dayPositionProfit = 0;
    let stockValue = 0;
    let fundValue = 0;
    let unclassifiedValue = 0;
    for (const position of state.allPositions) {
      const view = livePositionView(position);
      const quantity = finiteNumber(position.quantity);
      const rowMarketValue = finiteNumber(view.marketValue);
      const rowPnl = finiteNumber(view.pnl);
      if (quantity !== null && quantity > 0 && (rowMarketValue === null || rowMarketValue <= 0)) {
        return null;
      }
      if (rowMarketValue !== null) {
        marketValue += rowMarketValue;
      }
      if (rowPnl !== null) {
        positionProfit += rowPnl;
      }
      const rowDayPnl = finiteNumber(view.dayPnl);
      if (rowDayPnl !== null) {
        dayPositionProfit += rowDayPnl;
      }
      if (rowMarketValue !== null) {
        const instrumentType = String(instrumentTypeForItem(view.quoteItem) || "").toLowerCase();
        if (instrumentType === "etf") {
          fundValue += rowMarketValue;
        } else if (instrumentType) {
          stockValue += rowMarketValue;
        } else {
          unclassifiedValue += rowMarketValue;
        }
      }
    }
    const cashTotal = finiteNumber(state.asset && state.asset.cash_total);
    const reverseRepoReceivable = finiteNumber(state.asset && state.asset.reverse_repo_receivable) || 0;
    return {
      marketValue,
      positionProfit,
      dayPositionProfit,
      stockValue: unclassifiedValue > 0 ? null : stockValue,
      fundValue: unclassifiedValue > 0 ? null : fundValue,
      netAsset: cashTotal !== null ? cashTotal + marketValue + reverseRepoReceivable : (state.asset && state.asset.net_asset)
    };
  }

  function renderPositions() {
    const rows = positionTableRows();
    if (testLedger) {
      const latest = rows.reduce((max, row) => Math.max(max, timeSortValue(row.updated_at) || 0), 0);
      setLedgerTime(byID("ledgerPositionTime"), latest);
    }
    if (rows.length === 0) {
      const message = state.ledgerPositionsFailed ? "持仓账本读取失败" : "暂无 " + displayDate(selectedAssetTradeDateSafe()) + " 持仓数据";
      els.positionsBody.innerHTML = '<tr><td colspan="11"><div class="empty-state">' + escapeHTML(message) + '</div></td></tr>';
      updateSortHeaders("positions");
      renderPositionsPager();
      return;
    }
    els.positionsBody.innerHTML = rows.map((position) => {
      const view = livePositionView(position);
      const pnl = view.pnl;
      const pnlClass = Number(pnl) < 0 ? "down" : "up";
      const pnlRatio = view.pnlRatio;
      const dayPnl = view.dayPnl;
      const dayPnlClass = Number(dayPnl) < 0 ? "down" : "up";
      const dayPnlRatio = view.dayPnlRatio;
      const avgCost = finiteNumber(position.avg_cost);
      const priceClass = view.price !== null && avgCost !== null && view.price < avgCost ? "down" : "up";
      const pnlRatioText = pnlRatio === null ? "--" : formatSigned(pnlRatio) + "%";
      const dayPnlRatioText = dayPnlRatio === null ? "--" : formatSigned(dayPnlRatio) + "%";
      const securityID = itemSecurityID(position);
      return `
        <tr class="position-row" data-position-security-id="${escapeHTML(securityID)}">
          <td>${escapeHTML(symbolText(position))}</td>
          <td class="security-name">${escapeHTML(securityNameText(position))}</td>
          <td class="num">${formatInt(position.quantity)}<br><span class="muted">${formatInt(position.sellable_qty)}</span></td>
          <td class="num">${formatPrice(position.avg_cost, view.quoteItem)}<br><span class="${priceClass}">${formatPrice(view.price, view.quoteItem)}</span></td>
          <td class="num position-reference-price position-pre-close-price">${formatPrice(view.previousClosePrice, view.quoteItem)}</td>
          <td class="num position-open-price">${formatPrice(view.openPrice, view.quoteItem)}</td>
          <td class="num">${formatNumber(view.marketValue)}</td>
          <td class="num ${pnlClass}">${formatSigned(pnl)}<br>${pnlRatioText}</td>
          <td class="num ${dayPnlClass}">${formatSigned(dayPnl)}<br>${dayPnlRatioText}</td>
          <td class="time-cell">${formatShortDateTime(position.updated_at)}</td>
          <td><button type="button" class="row-action" data-sell-security-id="${escapeHTML(securityID)}">卖出</button></td>
        </tr>`;
    }).join("");
    updateSortHeaders("positions");
    renderPositionsPager();
  }

  function positionTableRows() {
    const source = clientPositionPagingEnabled() ? state.allPositions : state.positions;
    const sorted = sortedRows(source, "positions");
    if (!clientPositionPagingEnabled()) {
      return sorted;
    }
    const totalPages = Math.max(1, Math.ceil(sorted.length / state.positionsPage.pageSize));
    state.positionsPage.page = Math.min(Math.max(1, state.positionsPage.page), totalPages);
    const start = (state.positionsPage.page - 1) * state.positionsPage.pageSize;
    return sorted.slice(start, start + state.positionsPage.pageSize);
  }

  function clientPositionPagingEnabled() {
    const tradeDate = selectedAssetTradeDateSafe();
    return isCurrentPositionLedgerDate(tradeDate) &&
      !state.positionStatsDirty &&
      state.allPositionsAccount === state.activeAccount &&
      state.allPositionsLoadedDate === tradeDate &&
      state.allPositions.length >= state.positions.length;
  }

  function renderMonitorSummary() {
    const terminalStatuses = new Set(["filled", "cancelled", "rejected"]);
    const activeOrders = state.orders.filter((order) => {
      const status = String(order.status || "").toLowerCase();
      return !order.is_terminal && !terminalStatuses.has(status);
    });
    els.orderCount.textContent = formatInt(state.orders.length);
    els.activeOrderCount.textContent = formatInt(activeOrders.length);
    els.fillCount.textContent = formatInt(state.fills.length);
    els.transferCount.textContent = formatInt(state.transfers.length);
    const latest = latestOrderOrFillTime();
    els.lastEventTime.textContent = latest ? formatTime(latest) : "--";
  }

  function latestOrderOrFillTime() {
    let latest = null;
    const note = (value) => {
      if (!value) {
        return;
      }
      const date = new Date(value);
      if (Number.isNaN(date.getTime())) {
        return;
      }
      if (!latest || date > latest) {
        latest = date;
      }
    };
    for (const order of state.orders) {
      note(order.last_updated_at || order.terminal_at || order.accepted_at || order.created_at || order.inserted_at);
    }
    for (const fill of state.fills) {
      note(fill.matched_at);
    }
    for (const transfer of state.transfers) {
      note(transfer.matched_at);
    }
    return latest;
  }

  function renderBlotter() {
    controls?.syncCancel();
    for (const button of els.blotterTabs.querySelectorAll("button")) {
      button.classList.toggle("active", button.dataset.tab === state.selectedTab);
    }
    if (state.selectedTab === "orders") {
      renderOrdersTable();
      renderBlotterPager();
      return;
    }
    if (state.selectedTab === "fills") {
      renderFillsTable();
      renderBlotterPager();
      return;
    }
    if (state.selectedTab === "transfers") {
      renderComponentTransfersTable();
      renderBlotterPager();
      return;
    }
    if (state.selectedTab === "logs") {
      renderLogs();
      renderBlotterPager();
      return;
    }
    if (state.selectedTab === "raw") {
      els.blotterContent.innerHTML = '<pre class="raw-block">' + escapeHTML(JSON.stringify(state.lastPayload || {}, null, 2)) + "</pre>";
      renderBlotterPager();
      return;
    }
    els.blotterContent.innerHTML = '<div class="empty-state">撤单记录将在撤单查询接口完成后展示</div>';
    renderBlotterPager();
  }

  function renderOrdersTable() {
    if (state.orders.length === 0) {
      els.blotterContent.innerHTML = '<div class="empty-state">暂无 ' + escapeHTML(displayDate(selectedOrdersTradeDateSafe())) + ' 委托</div>';
      return;
    }
    const now = Date.now();
    els.blotterContent.innerHTML = `
      <table>
        <thead>
          <tr>
            <th class="sortable" data-sort-table="orders" data-sort-key="req_id">ReqID</th>
            <th class="sortable" data-sort-table="orders" data-sort-key="symbol">代码</th>
            <th class="sortable" data-sort-table="orders" data-sort-key="name">证券名称</th>
            <th class="sortable" data-sort-table="orders" data-sort-key="side">方向</th>
            <th class="num sortable" data-sort-table="orders" data-sort-key="price">委托价格</th>
            <th class="num sortable" data-sort-table="orders" data-sort-key="quantity">委托/成交</th>
            <th class="sortable" data-sort-table="orders" data-sort-key="counter">柜台/交易所</th>
            <th class="sortable" data-sort-table="orders" data-sort-key="status">状态</th>
            <th>错误/柜台信息</th>
            <th class="sortable" data-sort-table="orders" data-sort-key="created_at">委托时间</th>
            <th>操作</th>
          </tr>
        </thead>
        <tbody>
          ${sortedRows(state.orders, "orders").map((order) => {
            const id = order.gateway_order_id || order.client_order_id || "";
            const changedAt = state.changedOrders.get(id) || 0;
            const className = [
              id === state.selectedOrderID ? "selected" : "",
              now - changedAt < 3600 ? "flash" : ""
            ].join(" ");
            const debugText = orderDebugText(order);
            const cancelReason = controls?.paper ? controls.cancelReason(order) : "只读";
            const cancelAction = order.is_terminal
              ? '<span class="muted">已完成</span>'
              : accountTradingEnabled(state.activeAccount) || !cancelReason
                ? '<button type="button" class="row-action" data-cancel-id="' + escapeHTML(id) + '">撤单</button>'
                : '<span class="muted">' + escapeHTML(cancelReason) + '</span>';
            return `
              <tr class="${className}" data-order-id="${escapeHTML(id)}">
                <td><span class="row-title"><strong>${escapeHTML(order.client_order_id || id)}</strong><span>${escapeHTML(id)}</span></span></td>
                <td>${escapeHTML(symbolText(order))}</td>
                <td class="security-name">${escapeHTML(securityNameText(order))}</td>
                <td>${sideBadge(order)}</td>
                <td class="num">${formatPrice(order.limit_price, order)}</td>
                <td class="num">${formatInt(order.order_qty)} / ${formatInt(order.cum_filled_qty)}</td>
                <td><span class="row-title"><strong>${escapeHTML(order.order_id || "--")}</strong><span>${escapeHTML(order.order_stream_id || "--")}</span></span></td>
                <td><span class="status-badge ${escapeHTML(order.status)}">${escapeHTML(orderStatusText(order))}</span></td>
                <td class="debug-cell"><span class="row-title"><strong class="${debugText ? "down" : "muted"}">${escapeHTML(debugText || "--")}</strong><span>${escapeHTML(order.reject_code || adapterText(order, "relay_error_code") || "")}</span></span></td>
                <td>${formatTime(order.created_at || order.inserted_at)}</td>
                <td>${cancelAction}</td>
              </tr>`;
          }).join("")}
        </tbody>
      </table>`;
    updateSortHeaders("orders");
  }

  function orderDebugText(order) {
    return firstText(
      order.reject_message,
      adapterText(order, "relay_error_message"),
      adapterText(order, "error_message"),
      adapterText(order, "error_msg"),
      adapterText(order, "err_msg"),
      adapterText(order, "error_text"),
      adapterText(order, "status_msg"),
      adapterText(order, "status_message"),
      adapterText(order, "cancel_reason"),
      adapterText(order, "broker_status_text")
    );
  }

  function adapterText(item, key) {
    const context = item && item.adapter_context;
    if (!context || !Object.prototype.hasOwnProperty.call(context, key)) {
      return "";
    }
    const value = context[key];
    if (value === null || value === undefined) {
      return "";
    }
    return String(value).trim();
  }

  function firstText(...values) {
    for (const value of values) {
      const text = String(value || "").trim();
      if (text) {
        return text;
      }
    }
    return "";
  }

  function renderFillsTable() {
    if (state.fills.length === 0) {
      els.blotterContent.innerHTML = '<div class="empty-state">暂无 ' + escapeHTML(displayDate(selectedOrdersTradeDateSafe())) + ' 成交</div>';
      return;
    }
    els.blotterContent.innerHTML = `
      <table>
        <thead>
          <tr>
            <th class="sortable" data-sort-table="fills" data-sort-key="fill_id">成交编号</th>
            <th class="sortable" data-sort-table="fills" data-sort-key="matched_at">成交时间</th>
            <th class="sortable" data-sort-table="fills" data-sort-key="req_id">ReqID</th>
            <th class="sortable" data-sort-table="fills" data-sort-key="counter">柜台/交易所</th>
            <th class="sortable" data-sort-table="fills" data-sort-key="symbol">代码</th>
            <th class="sortable" data-sort-table="fills" data-sort-key="name">证券名称</th>
            <th class="sortable" data-sort-table="fills" data-sort-key="side">方向</th>
            <th class="num sortable" data-sort-table="fills" data-sort-key="price">成交价格</th>
            <th class="num sortable" data-sort-table="fills" data-sort-key="quantity">成交数量</th>
          </tr>
        </thead>
        <tbody>
          ${sortedRows(state.fills, "fills").map((fill) => {
            const order = orderForFill(fill);
            return `
              <tr>
                <td>${escapeHTML(fill.fill_id)}</td>
                <td>${formatTime(fill.matched_at)}</td>
                <td><span class="row-title"><strong>${escapeHTML(order.client_order_id || "--")}</strong><span>${escapeHTML(fill.gateway_order_id)}</span></span></td>
                <td><span class="row-title"><strong>${escapeHTML(fill.order_id || order.order_id || "--")}</strong><span>${escapeHTML(fill.order_stream_id || order.order_stream_id || "--")}</span></span></td>
                <td>${escapeHTML(symbolText(fill))}</td>
                <td class="security-name">${escapeHTML(securityNameText(fill, order))}</td>
                <td>${sideBadge(fill, order)}</td>
                <td class="num">${formatPrice(fill.price, fill)}</td>
                <td class="num">${formatInt(fill.qty)}</td>
              </tr>`;
          }).join("")}
        </tbody>
      </table>`;
    updateSortHeaders("fills");
  }

  function renderComponentTransfersTable() {
    if (state.transfers.length === 0) {
      els.blotterContent.innerHTML = '<div class="empty-state">暂无 ' + escapeHTML(displayDate(selectedOrdersTradeDateSafe())) + ' ETF 成分股划转</div>';
      return;
    }
    els.blotterContent.innerHTML = `
      <table>
        <thead>
          <tr>
            <th class="sortable" data-sort-table="transfers" data-sort-key="fill_id">划转编号</th>
            <th class="sortable" data-sort-table="transfers" data-sort-key="req_id">关联委托</th>
            <th class="sortable" data-sort-table="transfers" data-sort-key="counter">柜台/交易所</th>
            <th class="sortable" data-sort-table="transfers" data-sort-key="symbol">成分证券</th>
            <th class="sortable" data-sort-table="transfers" data-sort-key="name">证券名称</th>
            <th class="sortable" data-sort-table="transfers" data-sort-key="side">申赎方向</th>
            <th>划转类型</th>
            <th class="num sortable" data-sort-table="transfers" data-sort-key="quantity">划转数量</th>
            <th>成分金额</th>
            <th class="sortable" data-sort-table="transfers" data-sort-key="matched_at">划转时间</th>
          </tr>
        </thead>
        <tbody>
          ${sortedRows(state.transfers, "transfers").map((transfer) => {
            const order = orderForFill(transfer);
            const componentValue = transfer.component_value === null || transfer.component_value === undefined
              ? "--"
              : formatMoney(transfer.component_value);
            return `
              <tr>
                <td>${escapeHTML(transfer.fill_id || "--")}</td>
                <td><span class="row-title"><strong>${escapeHTML(order.client_order_id || "--")}</strong><span>${escapeHTML(transfer.gateway_order_id || "--")}</span></span></td>
                <td><span class="row-title"><strong>${escapeHTML(transfer.order_id || order.order_id || "--")}</strong><span>${escapeHTML(transfer.order_stream_id || order.order_stream_id || "--")}</span></span></td>
                <td>${escapeHTML(symbolText({ symbol: transfer.component_symbol || transfer.symbol, exchange: transfer.component_exchange || transfer.exchange }))}</td>
                <td class="security-name">${escapeHTML(transfer.component_name || securityNameText(transfer, order))}</td>
                <td>${sideBadge(transfer, order)}</td>
                <td>${escapeHTML(transfer.transfer_type || transfer.record_type || "--")}</td>
                <td class="num">${formatInt(transfer.component_qty || transfer.qty)}</td>
                <td class="num">${componentValue}</td>
                <td>${formatTime(transfer.matched_at)}</td>
              </tr>`;
          }).join("")}
        </tbody>
      </table>`;
    updateSortHeaders("transfers");
  }

  function selectedOrdersTradeDateSafe() {
    try {
      return selectedOrdersTradeDate();
    } catch {
      return defaultLedgerDate();
    }
  }

  function selectedAssetTradeDateSafe() {
    try {
      return selectedAssetTradeDate();
    } catch {
      return defaultLedgerDate();
    }
  }

  function renderPositionsPager() {
    if (state.ledgerPositionsFailed) {
      els.positionsPageInfo.textContent = "持仓数量未知";
      els.positionsPrevPage.disabled = true;
      els.positionsNextPage.disabled = true;
      return;
    }
    if (clientPositionPagingEnabled()) {
      const total = state.allPositions.length;
      const start = total > 0 ? (state.positionsPage.page - 1) * state.positionsPage.pageSize + 1 : 0;
      const end = total > 0 ? Math.min(start + state.positionsPage.pageSize - 1, total) : 0;
      els.positionsPageInfo.textContent = [
        displayDate(selectedAssetTradeDateSafe()),
        "持仓",
        "第 " + state.positionsPage.page + " 页",
        total > 0 ? start + "-" + end + " / " + total : "0 条",
        end < total ? "还有下一页" : "已到末页"
      ].join(" · ");
      els.positionsPrevPage.disabled = state.positionsPage.page <= 1;
      els.positionsNextPage.disabled = end >= total;
      return;
    }
    renderPager({
      page: state.positionsPage,
      count: state.positions.length,
      info: els.positionsPageInfo,
      prev: els.positionsPrevPage,
      next: els.positionsNextPage,
      label: "持仓",
      tradeDate: selectedAssetTradeDateSafe()
    });
  }

  function renderBlotterPager() {
    if (state.selectedTab === "orders") {
      renderPager({
        page: state.ordersPage,
        count: state.orders.length,
        info: els.ordersPageInfo,
        prev: els.ordersPrevPage,
        next: els.ordersNextPage,
        label: "委托",
        tradeDate: selectedOrdersTradeDateSafe()
      });
      return;
    }
    if (state.selectedTab === "fills") {
      renderPager({
        page: state.fillsPage,
        count: state.fills.length,
        info: els.ordersPageInfo,
        prev: els.ordersPrevPage,
        next: els.ordersNextPage,
        label: "成交",
        tradeDate: selectedOrdersTradeDateSafe()
      });
      return;
    }
    if (state.selectedTab === "transfers") {
      renderPager({
        page: state.transfersPage,
        count: state.transfers.length,
        info: els.ordersPageInfo,
        prev: els.ordersPrevPage,
        next: els.ordersNextPage,
        label: "ETF 划转",
        tradeDate: selectedOrdersTradeDateSafe()
      });
      return;
    }
    els.ordersPageInfo.textContent = state.selectedTab === "logs" ? "推送日志无分页" : "当前视图无分页";
    els.ordersPrevPage.disabled = true;
    els.ordersNextPage.disabled = true;
  }

  function renderPager(options) {
    const page = options.page;
    const start = options.count > 0 ? (page.page - 1) * page.pageSize + 1 : 0;
    const end = options.count > 0 ? start + options.count - 1 : 0;
    options.info.textContent = [
      displayDate(options.tradeDate),
      options.label,
      "第 " + page.page + " 页",
      options.count > 0 ? start + "-" + end : "0 条",
      page.next ? "还有下一页" : "已到末页"
    ].join(" · ");
    options.prev.disabled = page.previous.length === 0;
    options.next.disabled = !page.next;
  }

  function orderForFill(fill) {
    return state.orders.find((order) => order.gateway_order_id === fill.gateway_order_id) || {};
  }

  function renderLogs() {
    if (state.logs.length === 0) {
      els.blotterContent.innerHTML = '<div class="empty-state">暂无推送日志</div>';
      return;
    }
    els.blotterContent.innerHTML = '<ul class="log-list">' + state.logs.map((log) => `
      <li>[${formatTime(log.at)}] ${escapeHTML(log.level.toUpperCase())} ${escapeHTML(log.message)} ${escapeHTML(log.detail)}</li>
    `).join("") + "</ul>";
  }

  function renderDetail() {
    const order = state.orders.find((item) => item.gateway_order_id === state.selectedOrderID);
    if (!order) {
      els.detailSub.textContent = "请选择订单";
      els.timeline.innerHTML = '<div class="empty-state">暂无状态轨迹</div>';
      els.rawJson.textContent = "{}";
      els.executionList.textContent = "暂无成交执行记录...";
      return;
    }
    els.detailSub.textContent = "ReqID: " + (order.client_order_id || "--") + " · OID: " + order.gateway_order_id;
    const debugText = orderDebugText(order);
    const orderClockLabel = state.environment === "test" ? "（测试柜台状态时钟）" : "";
    const events = [
      ["下单指令生成", order.created_at || order.inserted_at],
      ["柜台受理" + orderClockLabel, order.accepted_at],
      ["状态刷新 " + statusText(order.day_end?.raw_status || order.status) + orderClockLabel, order.last_updated_at],
      debugText ? ["柜台/前置信息：" + debugText, order.last_updated_at || order.terminal_at] : null,
      order.day_end?.reason === "day_end_expired"
        ? [(order.day_end.basis === "simulation_day_rule" ? "仿真日单失效（非柜台撤单）" : "当日失效") +
            " · " + orderStatusText(order) + " · 撤余 " + formatInt(order.cancelled_qty), order.terminal_at]
        : order.terminal_at ? ["终态确认" + orderClockLabel, order.terminal_at] : null
    ].filter(Boolean);
    els.timeline.innerHTML = events.map((item) => `
      <div class="timeline-item">
        <strong>${escapeHTML(item[0])}</strong>
        <span>${formatTime(item[1])}</span>
      </div>
    `).join("");
    els.rawJson.textContent = JSON.stringify(order, null, 2);
    const fills = state.fills.filter((fill) => fill.gateway_order_id === order.gateway_order_id);
    if (fills.length === 0) {
      els.executionList.textContent = "暂无成交执行记录...";
      return;
    }
    els.executionList.innerHTML = `
      <table>
        <thead><tr><th>成交编号</th><th>方向</th><th>订单 ID</th><th class="num">价格</th><th class="num">数量</th><th>成交时间</th></tr></thead>
        <tbody>${fills.map((fill) => `
          <tr>
            <td>${escapeHTML(fill.fill_id)}</td>
            <td>${sideBadge(fill, order)}</td>
            <td><span class="row-title"><strong>${escapeHTML(fill.order_id || order.order_id || "--")}</strong><span>${escapeHTML(fill.order_stream_id || order.order_stream_id || "--")}</span></span></td>
            <td class="num">${formatPrice(fill.price, fill)}</td>
            <td class="num">${formatInt(fill.qty)}</td>
            <td>${formatTime(fill.matched_at)}</td>
          </tr>
        `).join("")}</tbody>
      </table>`;
  }

  function defaultQueryDate() {
    const terminalDate = compactDate(state.defaultTradeDate);
    if (terminalDate) {
      return terminalDate;
    }
    const snapshotDate = state.marketSnapshot && state.marketSnapshot.trade_date;
    const snapshotDigits = compactDate(snapshotDate);
    if (snapshotDigits) {
      return snapshotDigits;
    }
    const latestPoint = state.performanceSeries[state.performanceSeries.length - 1];
    const latestDigits = compactDate(latestPoint && latestPoint.trade_date);
    if (latestDigits) {
      return latestDigits;
    }
    const screenDate = !controls?.paper && compactDate(els.tradeDate.textContent);
    if (screenDate) {
      return screenDate;
    }
    return currentBusinessDate();
  }

  function ensurePerformanceDefaults() {
    const day = defaultQueryDate();
    if (!els.perfDateFrom.value) {
      els.perfDateFrom.value = shiftCompactMonth(day, -1);
    }
    if (!els.perfDateTo.value) {
      els.perfDateTo.value = day;
    }
    if (els.perfBenchmarkInput && !els.perfBenchmarkInput.value) {
      els.perfBenchmarkInput.value = "000001.SH";
    }
    if (!els.barTradeDateInput.value) {
      els.barTradeDateInput.value = els.perfDateTo.value || day;
    }
    if (!els.barSecurityInput.value) {
      els.barSecurityInput.value = currentSecurityID() || "600000.SH";
    }
    ensureChartDefaults();
  }

  function ensureChartDefaults() {
    if (!els.chartTradeDateInput) {
      return;
    }
    if (!els.chartTradeDateInput.value) {
      els.chartTradeDateInput.value = defaultQueryDate();
    }
  }

  function currentChartTradeDate() {
    ensureChartDefaults();
    return compactDate(els.chartTradeDateInput && els.chartTradeDateInput.value) || defaultQueryDate();
  }

  function syncBarsInputs(securityID, tradeDate) {
    if (els.chartTradeDateInput && tradeDate) {
      els.chartTradeDateInput.value = tradeDate;
    }
    if (els.barSecurityInput && securityID) {
      els.barSecurityInput.value = securityID;
    }
    if (els.barTradeDateInput && tradeDate) {
      els.barTradeDateInput.value = tradeDate;
    }
  }

  function barsMatch(securityID, tradeDate) {
    const loadedSecurityID = normalizeSecurityID(state.barsSecurityID || "");
    const requestedSecurityID = normalizeSecurityID(securityID || "");
    const loadedDate = compactDateLoose(state.barsTradeDate);
    const requestedDate = compactDateLoose(tradeDate);
    return Boolean(loadedSecurityID && requestedSecurityID && loadedSecurityID === requestedSecurityID && loadedDate && requestedDate && loadedDate === requestedDate);
  }

  function performanceParams() {
    ensurePerformanceDefaults();
    const dateFrom = compactDate(els.perfDateFrom.value);
    const dateTo = compactDate(els.perfDateTo.value || els.perfDateFrom.value);
    if (!dateFrom || !dateTo) {
      throw new Error("请输入 YYYYMMDD 或 YYYY-MM-DD 日期");
    }
    if (dateFrom > dateTo) {
      throw new Error("起始日不能晚于结束日");
    }
    const benchmarkSecurityID = normalizeSecurityID(els.perfBenchmarkInput && els.perfBenchmarkInput.value);
    return { dateFrom, dateTo, benchmarkSecurityID };
  }

  async function loadPerformance(options = {}) {
    if (!state.activeAccount) {
      renderPerformance();
      return;
    }
    const loadSeq = ++state.performanceLoadSeq;
    state.performanceCycleReview = null;
    state.performanceCycleError = "";
    state.performanceCycleLoading = true;
    state.performanceCyclePage = 0;
    state.performanceCycleDailyPage = 0;
    state.attributionReviewPage = 0;
    renderCycleReview();
    const accountID = encodeURIComponent(state.activeAccount);
    const isCurrentLoad = () => loadSeq === state.performanceLoadSeq && accountID === encodeURIComponent(state.activeAccount);
    if (state.performanceAbortController) {
      state.performanceAbortController.abort();
    }
    const controller = new AbortController();
    state.performanceAbortController = controller;
    const performanceRequest = (path) => request(path, { signal: controller.signal });
    // History remains visible even when the NAV range/valuation is unavailable.
    if (els.performanceLifecycleBody && els.performanceLifecycleStatus) {
      els.performanceLifecycleBody.innerHTML = "";
      els.performanceLifecycleStatus.textContent = "查询中...";
      performanceRequest("/v1/accounts/" + accountID + "/performance/lifecycle").then((history) => {
        if (!isCurrentLoad()) return;
        els.performanceLifecycleBody.innerHTML = performanceLifecycleRows(history.events || []);
        els.performanceLifecycleStatus.textContent = history.events && history.events.length
          ? "已留存记录 · 暂停不代表清仓或零收益，启用不补齐历史净值"
          : "尚无已留存启停记录，不代表从未暂停";
      }).catch((err) => {
        if (!isCurrentLoad() || err.name === "AbortError") return;
        els.performanceLifecycleStatus.textContent = "启停记录暂不可用";
      });
    }
    const useDefaultRange = options.defaultRange !== false && state.performanceRangeMode === "default";
    els.performanceStatus.textContent = "查询中...";
    els.loadPerformanceButton.disabled = true;
    state.performanceDetailsLoading = true;
    try {
      let defaultRange = null;
      if (useDefaultRange) {
        const referenceDate = defaultQueryDate();
        const resolved = await performanceRequest(
          "/v1/accounts/" + accountID + "/performance/default-range?reference_date=" + encodeURIComponent(referenceDate)
        );
        if (!isCurrentLoad()) {
          return;
        }
        defaultRange = resolved.default_range || null;
        state.performanceDefaultRange = defaultRange;
        if (!defaultRange || defaultRange.available !== true) {
          state.performanceError = "";
          state.performanceSelectedDate = "";
          state.performanceSeriesFallback = false;
          state.performanceSummary = null;
          state.performanceSeries = [];
          state.performanceDaily = null;
          state.performanceContribution = null;
          state.performanceTradeQuality = null;
          state.performanceCostLedger = null;
          state.performanceEconomicNAV = null;
          state.performanceNAVReconciliation = null;
          state.performanceLoaded = true;
          state.performanceDetailsLoading = false;
          renderPerformance();
          return;
        }
        els.perfDateFrom.value = compactDate(defaultRange.date_from);
        els.perfDateTo.value = compactDate(defaultRange.date_to);
      } else {
        state.performanceDefaultRange = null;
      }
      const params = performanceParams();
      const query = new URLSearchParams({
        date_from: params.dateFrom,
        date_to: params.dateTo
      });
      if (params.benchmarkSecurityID) {
        query.set("benchmark_security_id", params.benchmarkSecurityID);
      }
      let data = await performanceRequest("/v1/accounts/" + accountID + "/performance/series?" + query.toString());
      const selectedDate = params.dateTo;
      let seriesFallback = Boolean(defaultRange && defaultRange.fallback_applied);
      if (!isCurrentLoad()) {
        return;
      }
      if ((!Array.isArray(data.series) || data.series.length === 0) && params.dateFrom === params.dateTo) {
        const fallbackQuery = new URLSearchParams({
          date_from: shiftCompactDate(params.dateTo, -45),
          date_to: params.dateTo
        });
        const fallbackData = await performanceRequest("/v1/accounts/" + accountID + "/performance/series?" + fallbackQuery.toString());
        if (!isCurrentLoad()) {
          return;
        }
        const fallbackSeries = Array.isArray(fallbackData.series) ? fallbackData.series : [];
        if (fallbackSeries.length > 0) {
          data = fallbackData;
          seriesFallback = true;
          const latestDate = compactDate(fallbackSeries[fallbackSeries.length - 1] && fallbackSeries[fallbackSeries.length - 1].trade_date);
          pushLog("info", "绩效图表使用最近正式序列", displayDate(selectedDate) + " 当日试算 · 序列截至 " + displayDate(latestDate));
        }
      }
      state.performanceError = "";
      state.performanceContribution = null;
      state.performanceTradeQuality = null;
      state.performanceCostLedger = null;
      state.performanceEconomicNAV = null;
      state.performanceNAVReconciliation = null;
      state.performanceSelectedDate = selectedDate;
      state.performanceSeriesFallback = seriesFallback;
      state.performanceSummary = data.summary || null;
      state.performanceSeries = Array.isArray(data.series) ? data.series : [];
      state.performanceDaily = state.performanceSeries.find((item) => compactDate(item && item.trade_date) === selectedDate) || null;
      state.performanceLoaded = true;
      state.performanceDetailsLoading = true;
      renderPerformance();
      els.loadPerformanceButton.disabled = false;
      const dailyDate = selectedDate;
      const qualityQuery = new URLSearchParams({
        date_from: params.dateFrom,
        date_to: params.dateTo
      });
      let reconciliations = [];
      const updateReconciliation = () => {
        state.performanceNAVReconciliation = selectPerformanceNAVReconciliation(
          reconciliations, state.performanceEconomicNAV && state.performanceEconomicNAV.nav
        );
      };
      const loadDetail = async (path, apply, errorTitle, onError) => {
        try {
          const result = await performanceRequest(path);
          if (!isCurrentLoad()) return;
          apply(result);
        } catch (err) {
          if (!isCurrentLoad() || err.name === "AbortError") return;
          if (onError) onError(err);
          pushLog("warn", errorTitle, err.message);
        }
        if (isCurrentLoad()) renderPerformance();
      };
      const dailyQuery = "?trade_date=" + encodeURIComponent(dailyDate);
      const root = "/v1/accounts/" + accountID + "/performance/";
      const loadEconomic = async () => {
        try {
          const published = await performanceRequest(root + "economic-nav" + dailyQuery);
          if (!isCurrentLoad()) return;
          const nav = (published.navs || []).find((item) => item.is_current === true &&
            item.account_id === state.activeAccount && compactDate(item.trade_date) === dailyDate &&
            (String(item.formula_version || "").startsWith("performance_economic_nav.v2") || item.formula_version === "broker_statement_nav.v1" || item.formula_version === "broker_cash_repo_carveout.v1" || item.formula_version === "broker_reconstructed_economic_nav.v1" || item.formula_version === "broker_reconstructed_provisional_nav.v1"));
          if (nav) {
            state.performanceEconomicNAV = publishedPerformanceEconomicView(nav);
            updateReconciliation();
            renderPerformance();
            return;
          }
          await loadDetail(root + "economic-nav/preview" + dailyQuery, (result) => {
            state.performanceEconomicNAV = result.economic_nav || null;
            updateReconciliation();
          }, "经济净值预览失败");
        } catch (err) {
          if (isCurrentLoad() && err.name !== "AbortError") {
            pushLog("warn", "已发布净值读取失败", err.message);
          }
        }
      };
      const publishedCarveout = state.performanceDaily && ["broker_cash_repo_carveout.v1", "broker_reconstructed_economic_nav.v1", "broker_reconstructed_provisional_nav.v1"].includes(state.performanceDaily.formula_version);
      const detailRequests = [
        loadDetail(root + "cycle-reviews?" + qualityQuery.toString(), (result) => {
          state.performanceCycleReview = result;
          state.performanceCycleLoading = false;
        }, "申赎周期核对读取失败", (err) => {
          state.performanceCycleError = err.message;
          state.performanceCycleLoading = false;
        }),
        loadDetail("/v1/performance/settings", (result) => {
          state.performanceSettings = result;
          state.performanceReviewSettingsError = "";
        }, "绩效写权限读取失败", (err) => {
          state.performanceSettings = null;
          state.performanceReviewSettingsError = err.message;
        }),
        loadEconomic()
      ];
      if (!publishedCarveout) detailRequests.push(
        loadDetail(root + "daily" + dailyQuery, (result) => {
          state.performanceDaily = result.performance || state.performanceDaily;
        }, "日终快照读取失败"),
        loadDetail(root + "contributions" + dailyQuery, (result) => {
          state.performanceContribution = result.contribution || null;
        }, "证券贡献读取失败"),
        loadDetail(root + "trade-quality?" + qualityQuery.toString(), (result) => {
          state.performanceTradeQuality = result.trade_quality || null;
        }, "交易质量读取失败"),
        loadDetail(root + "cost-ledger/preview" + dailyQuery, (result) => {
          state.performanceCostLedger = result.cost_ledger || null;
        }, "持仓成本账读取失败"),
        loadDetail(root + "nav-reconciliations" + dailyQuery, (result) => {
          reconciliations = result.reconciliations || [];
          updateReconciliation();
        }, "经济净值对账读取失败")
      );
      await Promise.all(detailRequests);
      if (!isCurrentLoad()) return;
      state.performanceDetailsLoading = false;
      renderPerformance();
      showToast("绩效数据已更新");
    } catch (err) {
      if (!isCurrentLoad()) {
        return;
      }
      state.performanceLoaded = false;
      state.performanceDetailsLoading = false;
      state.performanceError = err.message;
      state.performanceSelectedDate = "";
      state.performanceSeriesFallback = false;
      state.performanceSummary = null;
      state.performanceSeries = [];
      state.performanceDaily = null;
      state.performanceContribution = null;
      state.performanceTradeQuality = null;
      state.performanceCostLedger = null;
      state.performanceEconomicNAV = null;
      state.performanceNAVReconciliation = null;
      pushLog("error", "绩效查询失败", err.message);
      showToast("绩效查询失败：" + err.message, "error");
      renderPerformance();
    } finally {
      if (isCurrentLoad()) {
        state.performanceCycleLoading = false;
        renderCycleReview();
        els.loadPerformanceButton.disabled = false;
      }
    }
  }

  function publishedPerformanceEconomicView(nav) {
    const components = nav.pnl_components || {};
    const bridge = components.cash_bridge || {};
    const management = components.cash_management || {};
    return {
      account_id: nav.account_id,
      trade_date: nav.trade_date,
      status: nav.status,
      formula_version: nav.formula_version,
      persisted: true,
      nav,
      quality_flags: nav.quality_flags || [],
      valuation: components.market_valuation || {},
      etf_settlement: components.etf_settlement || {},
      cash_flows: {
        external_net_flow: nav.external_net_flow,
        settlement_adjust: nav.settlement_adjustment,
        income_expense: management.known_income_expense,
        internal_transfer: bridge.internal_transfer_net
      }
    };
  }

  function downloadPerformanceCSV() {
    if (!state.activeAccount) {
      return;
    }
    let params;
    try {
      params = performanceParams();
    } catch (err) {
      showToast(err.message, "error");
      return;
    }
    const accountID = encodeURIComponent(state.activeAccount);
    const query = new URLSearchParams({
      date_from: params.dateFrom,
      date_to: params.dateTo
    });
    if (params.benchmarkSecurityID) {
      query.set("benchmark_security_id", params.benchmarkSecurityID);
    }
    window.open(apiURL("/v1/accounts/" + accountID + "/performance/series.csv?" + query.toString()), "_blank", "noopener");
  }

  function selectPerformanceNAVReconciliation(items, nav) {
    const rows = Array.isArray(items) ? items : [];
    if (rows.length === 0) {
      return null;
    }
    const navPK = nav && nav.performance_nav_pk;
    if (navPK) {
      const matched = rows.find((item) => item && item.performance_nav_pk === navPK);
      if (matched) {
        return matched;
      }
    }
    const priority = { blocked: 0, review_required: 1, auto_completed: 2, confirmed: 3 };
    return rows
      .slice()
      .sort((a, b) => (priority[a && a.status] ?? 9) - (priority[b && b.status] ?? 9))[0] || null;
  }

  function navReconciliationStatusInfo(status) {
    switch (status) {
    case "auto_completed":
      return { label: "自动通过", headline: "对账差异在自动阈值内" };
    case "review_required":
      return { label: "待人工确认", headline: "对账差异需要人工复核" };
    case "blocked":
      return { label: "已阻断", headline: "经济净值已被阻断" };
    case "confirmed":
      return { label: "已确认", headline: "对账已确认，经济净值已定稿" };
    default:
      return { label: "暂无记录", headline: "当前交易日暂无 NAV 对账记录" };
    }
  }

  function renderNAVReconciliation(reconciliation, nav) {
    if (!els.navReconciliationPanel) {
      return;
    }
    const item = reconciliation && reconciliation.reconciliation_id ? reconciliation : {};
    const status = item.status || "missing";
    const statusInfo = navReconciliationStatusInfo(status);
    const autoThreshold = Number(item.auto_threshold);
    const warningThreshold = Number(item.warning_threshold);
    const residual = Number(item.residual);
    const thresholdForBar = Number.isFinite(warningThreshold) && warningThreshold > 0
      ? warningThreshold
      : (Number.isFinite(autoThreshold) && autoThreshold > 0 ? autoThreshold : 0);
    const residualRatio = thresholdForBar > 0 && Number.isFinite(residual)
      ? Math.min(Math.abs(residual) / thresholdForBar * 100, 100)
      : 0;
    const writeEnabled = Boolean(state.performanceSettings && state.performanceSettings.settings_write_enabled);
    const hasRecord = Boolean(item.reconciliation_id);
    const reviewedBy = item.reviewed_by || "";
    const reviewedAt = item.reviewed_at ? shortDateTime(item.reviewed_at) : "";
    const reviewedText = reviewedBy
      ? "复核 " + reviewedBy + (reviewedAt ? " · " + reviewedAt : "")
      : "尚未人工复核";

    els.navReconciliationPanel.dataset.status = status;
    els.navReconciliationStatus.textContent = statusInfo.label;
    els.navReconciliationHeadline.textContent = statusInfo.headline;
    els.navReconciliationDates.textContent = hasRecord
      ? [
        "归属 " + displayDate(item.trade_date),
        "观测 " + displayDate(item.observed_trade_date),
        item.reconciliation_id
      ].filter(Boolean).join(" · ")
      : "--";
    els.navReconciliationBookNAV.textContent = formatNumber(item.provisional_close_nav ?? nav.close_economic_nav);
    els.navReconciliationObservedNAV.textContent = formatNumber(item.observed_open_assets);
    els.navReconciliationResidual.textContent = formatSigned(item.residual);
    els.navReconciliationResidualBar.style.width = residualRatio.toFixed(2) + "%";
    els.navReconciliationThresholds.textContent = formatNumber(item.auto_threshold) + " / " + formatNumber(item.warning_threshold);
    els.navReconciliationCash.textContent = formatNumber(item.observed_visible_cash);
    els.navReconciliationPositions.textContent = formatNumber(item.observed_position_value);
    els.navReconciliationReviewMeta.textContent = reviewedText;

    els.navReconciliationWriteState.className = "";
    if (state.performanceReviewSettingsError) {
      els.navReconciliationWriteState.textContent = "权限读取失败";
      els.navReconciliationWriteState.classList.add("error");
    } else if (writeEnabled) {
      els.navReconciliationWriteState.textContent = "允许复核写入";
    } else {
      els.navReconciliationWriteState.textContent = "只读模式";
      els.navReconciliationWriteState.classList.add("readonly");
    }

    const disabledReason = state.performanceReviewSettingsError
      ? "绩效写权限读取失败"
      : (!writeEnabled ? "服务端未开启 performance.settings_write_enabled" : (!hasRecord ? "当前交易日暂无可复核记录" : ""));
    const commonDisabled = state.performanceReviewBusy || !writeEnabled || !hasRecord;
    els.navReviewOperator.disabled = commonDisabled;
    els.navReviewNote.disabled = commonDisabled;
    els.navReviewForce.disabled = commonDisabled || status === "confirmed";
    els.confirmNAVReconciliationButton.disabled = commonDisabled || status === "confirmed";
    els.blockNAVReconciliationButton.disabled = commonDisabled || status === "blocked";
    els.confirmNAVReconciliationButton.textContent = state.performanceReviewBusy ? "处理中..." : "确认并定稿";
    els.blockNAVReconciliationButton.textContent = state.performanceReviewBusy ? "处理中..." : "阻断";
    els.confirmNAVReconciliationButton.title = disabledReason;
    els.blockNAVReconciliationButton.title = disabledReason;
  }

  function setPerformanceTableView(view) {
    const supported = new Set(["contributions", "series", "cash-impact", "trade-quality"]);
    state.performanceTableView = supported.has(view) ? view : "contributions";
    for (const button of els.performanceTableViewButtons) {
      const active = button.dataset.performanceTableView === state.performanceTableView;
      button.classList.toggle("active", active);
      button.setAttribute("aria-selected", active ? "true" : "false");
    }
    for (const panel of els.performanceTablePanels) {
      panel.classList.toggle("active", panel.dataset.performanceTablePanel === state.performanceTableView);
    }
  }

  function performanceStrategyLabel(value) {
    return {
      stock_cross_section: "股票截面",
      etf_cross_section: "ETF 截面",
      etf_redemption_t0: "ETF 申赎 T0",
      cash_management: "现金管理",
      etf_component_transfer: "ETF 成分划转",
      unattributed: "待归因"
    }[value] || value || "待归因";
  }

  function contributionStatusLabel(value) {
    return {
      calculated: "已计算",
      estimated: "估算",
      missing: "缺失",
      excluded: "已排除"
    }[value] || value || "--";
  }

  function renderPerformanceContributions() {
    if (!els.performanceContributionBody) {
      return;
    }
    const contribution = state.performanceContribution || {};
    const summary = contribution.summary || {};
    const rows = Array.isArray(contribution.contributions) ? contribution.contributions : [];
    const strategies = Array.isArray(contribution.strategies) ? contribution.strategies : [];
    els.contributionNetTotal.textContent = formatSigned(summary.net_contribution);
    els.contributionNetTotal.className = classForNumber(summary.net_contribution);
    els.contributionBPSTotal.textContent = formatSigned(summary.contribution_bps);
    els.contributionBPSTotal.className = classForNumber(summary.contribution_bps);
    els.contributionQualityCount.textContent = formatInt(summary.estimated_items) + " / " + formatInt(summary.missing_items);
    els.performanceStrategySummary.innerHTML = strategies.slice(0, 5).map((item) => {
      const label = performanceStrategyLabel(item.strategy_type);
      return `<span title="${escapeHTML(label + " " + formatSigned(item.net_contribution))}">${escapeHTML(label)} ${formatSigned(item.net_contribution)}</span>`;
    }).join("");

    if (rows.length === 0) {
      const emptyText = state.performanceDetailsLoading ? "证券贡献计算中..." : "当前交易日暂无可归因证券，或归因输入尚未完成";
      els.performanceContributionBody.innerHTML = '<tr><td colspan="10"><div class="empty-state">' + emptyText + '</div></td></tr>';
      return;
    }
    els.performanceContributionBody.innerHTML = rows.map((item) => {
      const flags = Array.isArray(item.quality_flags) ? item.quality_flags : [];
      const qualityText = flags.length ? flags.join(" / ") : "quality ok";
      const status = item.pnl_status || "missing";
      const valuation = item.estimated_exit_value ?? item.sell_amount;
      return `
        <tr>
          <td><span class="contribution-status ${escapeHTML(status)}">${escapeHTML(performanceStrategyLabel(item.strategy_type))}</span></td>
          <td class="contribution-security">
            <strong>${escapeHTML(item.security_id || item.symbol || "--")}</strong>
            <span>${escapeHTML(item.name || item.instrument_type || "--")}</span>
          </td>
          <td class="num">${formatInt(item.open_quantity)} / ${formatInt(item.close_quantity)}</td>
          <td class="num">${formatNumber(item.buy_amount)}</td>
          <td class="num">${formatNumber(valuation)}</td>
          <td class="num">${formatNumber(item.turnover)}</td>
          <td class="num">${formatNumber(item.effective_fee)}</td>
          <td class="num ${classForNumber(item.net_contribution)}">${formatSigned(item.net_contribution)}</td>
          <td class="num ${classForNumber(item.contribution_bps)}">${formatSigned(item.contribution_bps)}</td>
          <td class="contribution-quality" title="${escapeHTML(qualityText)}">
            <strong>${escapeHTML(contributionStatusLabel(status))} · ${escapeHTML(item.fee_source || "--")}</strong>
            <span>${escapeHTML(item.estimation_method || qualityText)}</span>
          </td>
        </tr>
      `;
    }).join("");
  }

  function tradeQualityFlagLabel(value) {
    return {
      rejected_order: "拒单",
      rejected_order_missing_reason: "拒单缺少原因",
      non_terminal_order: "未终态",
      invalid_order_quantity: "委托量无效",
      invalid_quantity: "废单数量",
      order_fill_quantity_mismatch: "成交量不一致",
      filled_quantity_exceeds_order: "成交量超委托",
      terminal_flag_conflict: "终态标记冲突",
      status_gateway_conflict: "状态冲突",
      filled_status_quantity_conflict: "成交终态冲突",
      fill_order_security_mismatch: "成交证券错配",
      fill_order_side_mismatch: "成交方向错配",
      fill_order_business_type_mismatch: "业务类型错配",
      terminal_time_missing: "终态时间缺失",
      terminal_before_created: "终态早于委托",
      terminal_trade_date_mismatch: "终态跨交易日",
      broker_error_message: "柜台错误",
      orphan_fill: "成交缺委托"
    }[value] || value || "异常";
  }

  function formatQualityRate(value) {
    const number = Number(value);
    return Number.isFinite(number) ? formatNumber(number * 100, 2) + "%" : "--";
  }

  function renderPerformanceTradeQuality() {
    if (!els.tradeQualityBody) {
      return;
    }
    const quality = state.performanceTradeQuality || {};
    const summary = quality.summary || {};
    const rows = Array.isArray(quality.anomalies) ? quality.anomalies : [];
    els.tradeQualityOrders.textContent = formatInt(summary.orders);
    els.tradeQualityExecutionRate.textContent = formatQualityRate(summary.executed_order_rate);
    els.tradeQualityFullRate.textContent = formatQualityRate(summary.full_fill_rate);
    els.tradeQualityQuantityRate.textContent = formatQualityRate(summary.quantity_fill_rate);
    els.tradeQualityCancelReject.textContent = formatInt(summary.cancelled_orders) + " / " + formatInt(summary.rejected_orders);
    els.tradeQualityRejectEvidence.textContent = formatInt(summary.rejected_orders_with_reason) + " / " + formatInt(summary.rejected_orders_missing_reason);
    els.tradeQualityOpen.textContent = formatInt(summary.non_terminal_orders) + " / " + formatInt(summary.day_end_expired_orders);
    els.tradeQualityAnomalies.textContent = formatInt(summary.anomaly_items);

    if (rows.length === 0) {
      const message = summary.orders > 0 ? "当前区间未发现交易质量异常" : "当前区间暂无委托记录";
      els.tradeQualityBody.innerHTML = '<tr><td colspan="8"><div class="empty-state">' + escapeHTML(message) + "</div></td></tr>";
      return;
    }
    els.tradeQualityBody.innerHTML = rows.map((item) => {
      const flags = Array.isArray(item.flags) ? item.flags : [];
      const flagText = flags.map(tradeQualityFlagLabel);
      const reason = item.broker_message || item.reject_message || flagText.join(" / ");
      const status = item.status || "orphan";
      const statusLabel = item.status ? statusText(item.status) : "成交无委托";
      const security = item.security_id || "--";
      const quantityDelta = Number(item.fill_quantity_delta);
      return `
        <tr>
          <td>${escapeHTML(displayDate(item.trade_date))}</td>
          <td class="trade-quality-security">
            <strong>${escapeHTML(security)}</strong>
            <span>${escapeHTML(item.name || item.gateway_order_id || "--")}</span>
          </td>
          <td>${sideBadge(item)}<br><span class="muted">${escapeHTML(item.business_type || "--")}</span></td>
          <td class="num">${formatInt(item.order_quantity)} / ${formatInt(item.reported_filled_quantity)} / ${formatInt(item.ledger_filled_quantity)}</td>
          <td><span class="status-badge ${escapeHTML(status)}">${escapeHTML(statusLabel)}</span></td>
          <td class="num ${classForNumber(quantityDelta)}">${formatSigned(quantityDelta)}</td>
          <td class="trade-quality-reason" title="${escapeHTML(reason)}">
            <strong>${flags.slice(0, 2).map((flag) => '<i class="quality-flag">' + escapeHTML(tradeQualityFlagLabel(flag)) + "</i>").join("")}</strong>
            <span>${escapeHTML(reason || item.gateway_order_id || "--")}</span>
          </td>
          <td>${escapeHTML(shortDateTime(item.last_updated_at))}</td>
        </tr>
      `;
    }).join("");
  }

  function performanceQualityFlagLabel(value) {
    return {
      missing_open_asset: "缺少日初资产",
      open_asset_fallback: "日初资产使用回退值",
      overnight_adjustment_unclassified: "隔夜调整待分类",
      missing_nav_baseline: "缺少经济净值基线",
      missing_previous_economic_nav: "缺少上一日经济净值",
      reverse_repo_accrual_preview: "逆回购应计为预估",
      missing_repo_fee: "缺少逆回购费用",
      reverse_repo_principal_treatment_inferred: "逆回购本金归属由账表推断",
      reverse_repo_principal_treatment_ambiguous: "逆回购本金归属不明确",
      reverse_repo_principal_embedded_in_cash: "逆回购本金已包含在资金中",
      reverse_repo_principal_separate_from_cash: "逆回购本金独立于可见资金",
      reverse_repo_estimated_interest_excluded: "逆回购预估利息延后确认",
      strategy_attribution_pending: "策略归因待完成",
      broker_asset_basis_reconciled: "券商资产基数已闭合",
      broker_asset_statement_one_time_audit: "一次性券商资产审计",
      broker_asset_basis_account_nav_authoritative: "账户净值已由券商资产确认",
      partial_counter_visibility_reconciled: "多柜台可见资金差异已对账",
      modified_dietz_external_flow_weighting: "外部资金按发生时点加权",
      missing_iopv: "缺少 IOPV",
      minute_iopv_fallback: "IOPV 使用分钟回退",
      missing_meridian_etf_redemption_unit: "缺少 ETF 最小申赎单位",
      redemption_quantity_not_pcf_unit_multiple: "赎回量未通过 PCF 单位校验",
      ambiguous_t0_order_group: "T0 订单组存在歧义",
      incomplete_t0_order_group: "T0 订单组未闭合",
      missing_transfer_link: "缺少成分划转关联",
      component_sale_linked_to_transfer: "成分卖出已关联实际划转",
      component_sales_linked_to_transfer: "成分卖出已关联实际划转",
      component_transfer_quantity_reconciled: "成分划转与卖出数量已闭合",
      component_transfer_sell_quantity_mismatch: "成分划转与卖出数量不一致",
      component_sales_excluded_from_position_cost: "实际划转成分卖出已从成本账剥离",
      etf_t0_execution_fee_incomplete: "ETF T0 实际费用不完整",
      etf_redemption_settlement_estimated: "ETF 赎回待结算资产使用估值",
      etf_settlement_pending: "等待 ETF 最终清算到账",
      etf_settlement_receipt_confirmed: "ETF 公募返款已确认",
      etf_settlement_estimate_released: "ETF 待结算应收已冲销",
      etf_settlement_variance_recognized: "ETF 清算差额已确认",
      etf_settlement_receipt_time_date_only: "ETF 返款时间仅精确到交易日",
      etf_settlement_receipt_invalid: "ETF 返款记录缺少来源日或估值依据",
      attribution_residual_within_tolerance: "净值与贡献残差处于容差内",
      research_position_valuation: "持仓使用 Meridian 行情重估",
      broker_position_cost_excluded: "柜台持仓成本已隔离",
      broker_unrealized_pnl_excluded: "柜台累计浮盈已隔离",
      performance_inception_baseline: "使用可信绩效起算点",
      meridian_level1_close_fallback: "当日估值使用 Meridian Level1",
      previous_cost_state_gap_reanchored: "成本断档已按可信日初重锚",
      broker_open_cost_reanchor: "使用柜台日初成本重锚",
      missing_previous_cost_state_reanchored: "缺失前序成本已按可信日初重锚",
      previous_cost_state_gap: "上一交易日成本状态缺失",
      nav_contribution_residual_exceeds_warning: "净值与贡献残差超限",
      net_performance_fee_incomplete: "净收益费用不完整",
      performance_nav_blocked: "正式绩效已阻断",
      user_confirmed_cash_repo_carveout: "用户确认的现金及逆回购历史段",
      broker_dual_ledger_account_nav: "券商源日及记账日双账复原",
      historical_actual_cash_restatement: "历史实际收付回溯重述",
      security_attribution_separate: "账户净值与证券归因独立核对",
      as_of_export_not_private_final_clearing_certificate: "截至导出日事实，不代表私有清算最终证明",
      broker_reported_other_asset_retained_unclassified: "券商未拆分资产按原总资产保留",
      benchmark_bars_unavailable: "Meridian 基准行情暂不可用",
      prior_bond_strategy_excluded: "已剔除另一债券策略",
      cash_posting_income_basis: "结息按实际到账确认",
      daily_end_net_flow_convention: "采用日末净流量计权约定",
      not_full_account_accrual_nav: "不是全账户权责净值",
      observed_opening_anchor_no_daily_return: "观察锚点，不推算此前当日收益",
      strategy_capital_transfer_time_date_only: "策略间资本转移仅有日期精度",
      interest_ownership_confirmed_accrual_cutoff_unverified: "结息归属已确认，未追溯应计期间",
      excluded_from_official_performance_series: "未纳入正式绩效曲线",
      official_performance_nav_unavailable: "正式净值尚未发布",
      cash_only_snapshot_not_performance_nav: "现金快照不作为绩效净值",
      position_quantity_not_reconciled: "持仓数量未闭合",
      position_quantity_bridge_incomplete: "持仓数量桥不完整",
      corporate_action_quantity_adjusted: "公司行为数量已校正",
      corporate_action_price_adjustment: "公司行为仅作价格除权",
      corporate_action_mismatch: "公司行为因子与券商持仓不一致",
      corporate_action_check_unavailable: "公司行为因子检查不可用",
      unexplained_open_quantity_change: "日初持仓数量变化无法解释",
      opening_position_without_previous_cost: "日初持仓缺少上一日成本状态",
      etf_t0_cost_separated: "ETF T0 成本已与底仓隔离",
      etf_t0_redemption_cost_released: "ETF 赎回已释放 T0 买入成本",
      etf_t0_cost_bucket_incomplete: "ETF T0 成本池未闭合",
      external_flow_time_estimated_mid_session: "外部资金发生时间按盘中估算",
      external_flow_after_close_snapshot: "已计入收盘快照后的外部资金变动",
      order_fee_day_incomplete: "当日成交订单费用覆盖不完整",
      broker_delivery_statement_pending: "等待券商交割单补齐费用",
      net_performance_fee_estimated: "净收益仍使用估算费用",
      missing_positive_economic_nav: "缺少正经济净值",
      missing_open_economic_nav: "缺少日初经济净值",
      open_asset_observation_unavailable: "日初资产观测不可用",
      open_cash_derived_from_economic_nav: "日初现金由经济净值推导",
      close_asset_observation_unavailable: "日终资产观测不可用"
    }[value] || value || "未知质量标记";
  }

  function performanceValuationSourceLabel(value) {
    return {
      meridian_level1_pre_close_and_last: "Meridian Level1 · pre_close / last",
      meridian_1d_pre_close_and_close: "Meridian 1d · pre_close / close",
      meridian_pre_close_and_close: "Meridian · pre_close / close",
      verified_broker_cash_and_actual_repo_principal: "券商现金及实际逆回购本金",
      meridian_1d_close_and_verified_broker_ledgers: "Meridian收盘估值及券商双账"
    }[value] || value || "--";
  }

  function performanceCostSourceLabel(value) {
    return {
      broker_open_snapshot_cost_reanchor: "可信柜台日初成本重锚",
      broker_open_snapshot: "可信柜台日初成本",
      meridian_pre_close_mark_to_market: "Meridian 前收盘盯市起算",
      relay_previous_close_cost: "Relay 上一日移动成本",
      relay_moving_average: "Relay 移动加权成本"
    }[value] || value || "--";
  }

  function performanceAccountNotApplicable(daily, economic, nav, costLedger, tradeQuality) {
    const costSummary = costLedger && costLedger.summary || {};
    const tradeSummary = tradeQuality && tradeQuality.summary || {};
    const cashFlows = economic && economic.cash_flows || {};
    const flags = new Set(
      (Array.isArray(costLedger && costLedger.quality_flags) ? costLedger.quality_flags : [])
        .concat(Array.isArray(economic && economic.quality_flags) ? economic.quality_flags : [])
        .concat(Array.isArray(nav && nav.quality_flags) ? nav.quality_flags : [])
        .map(String)
    );
    if (!daily || !economic || !costLedger || !tradeQuality) return false;
    if (compactDate(daily.trade_date) !== compactDate(state.performanceSelectedDate)) return false;
    if (nav.status !== "blocked" || costLedger.status === "blocked") return false;
    if (!flags.has("empty_clean_start_continuation") || !flags.has("missing_positive_economic_nav")) return false;
    const activityValues = [
      daily.cash_available,
      daily.cash_total,
      daily.net_asset,
      daily.positions_count,
      daily.position_market_value,
      daily.fills_count,
      daily.buy_amount,
      daily.sell_amount,
      daily.turnover,
      tradeSummary.orders,
      tradeSummary.fills,
      tradeSummary.turnover,
      costSummary.open_quantity,
      costSummary.buy_quantity,
      costSummary.sell_quantity,
      costSummary.close_quantity,
      cashFlows.external_flow_count,
      cashFlows.settlement_count,
      cashFlows.income_expense_count,
      cashFlows.internal_flow_count,
      cashFlows.external_net_flow,
      cashFlows.settlement_adjustment,
      cashFlows.income_expense,
      cashFlows.internal_transfer
    ];
    return activityValues.every((value) => {
      const number = numericOrNull(value);
      return number !== null && Math.abs(number) <= 0.000001;
    });
  }

  function performanceCalculationState(nav, costLedger, feeSummary, published, notApplicable) {
    if (notApplicable) {
      return { status: "ready", label: "当日不适用" };
    }
    if (!nav || numericOrNull(nav.close_economic_nav) === null) {
      return { status: "waiting", label: "暂无结果" };
    }
    if (nav.status === "blocked" || costLedger.status === "blocked") {
      return { status: "blocked", label: "计算阻断" };
    }
    if (nav.status === "finalized") {
      return { status: "finalized", label: "正式定稿" };
    }
    if (published) {
      return { status: "ready", label: "已发布" };
    }
    if (costLedger.status === "calculated" && feeSummary.fee_coverage_complete === true) {
      return { status: "ready", label: "试算可用" };
    }
    return { status: "attention", label: "需要关注" };
  }

  function performancePublicationCheck(series, daily, economic, notApplicable) {
    const nav = economic.nav || {};
    const missingDates = Array.from(new Set(series.concat([daily])
      .filter((item) => item && Array.isArray(item.quality_flags)
        && item.quality_flags.includes("official_performance_nav_unavailable"))
      .map((item) => compactDate(item.trade_date)).filter(Boolean))).sort();
    const blockedDates = Array.from(new Set(series
      .filter((item) => item && item.performance_status === "blocked")
      .map((item) => compactDate(item.trade_date)).filter(Boolean))).sort();
    const dateRange = (dates) => dates.length === 1 ? displayDate(dates[0])
      : displayDate(dates[0]) + " 至 " + displayDate(dates[dates.length - 1]);
    if (missingDates.length) {
      return { label: "区间净值发布", status: "blocked",
        detail: formatInt(missingDates.length) + " 个交易日尚未发布（" + dateRange(missingDates)
          + "）；不等同于资金或持仓快照缺失" };
    }
    if (blockedDates.length) {
      return { label: "区间净值发布", status: "blocked",
        detail: formatInt(blockedDates.length) + " 个交易日净值阻断（" + dateRange(blockedDates) + "）" };
    }
    if (notApplicable) {
      return { label: "区间净值发布", status: "passed", detail: "当日可信空账户，净值发布不适用" };
    }
    if (economic.persisted === true && nav.status) {
      return { label: "区间净值发布", status: nav.status === "blocked" ? "blocked" : "passed",
        detail: nav.status === "blocked" ? "当日已保存版本仍为阻断"
          : "当日净值已发布" + (nav.status === "provisional" ? "（暂定，非最终清算）" : "") };
    }
    return { label: "区间净值发布", status: nav.status === "blocked" ? "blocked" : "warning",
      detail: nav.status ? "当日仅有" + (nav.status === "blocked" ? "阻断" : "只读") + "试算，尚未发布"
        : "当日未取得已发布净值，不能据此判断快照缺失" };
  }

  function performanceQualityChecks() {
    const series = state.performanceSeries || [];
    const summary = state.performanceSummary || {};
    const daily = state.performanceDaily || series[series.length - 1] || {};
    const contribution = state.performanceContribution || {};
    const contributionSummary = contribution.summary || {};
    const tradeQuality = state.performanceTradeQuality || {};
    const tradeSummary = tradeQuality.summary || {};
    const economic = state.performanceEconomicNAV || {};
    const nav = economic.nav || {};
    const costLedger = state.performanceCostLedger || {};
    const notApplicable = performanceAccountNotApplicable(daily, economic, nav, costLedger, tradeQuality);
    const reconciliation = state.performanceNAVReconciliation || economic.reconciliation || {};
    const selectedDateFlags = Array.from(new Set(
      (Array.isArray(daily.quality_flags) ? daily.quality_flags : [])
        .concat(Array.isArray(economic.quality_flags) ? economic.quality_flags : [])
        .concat(Array.isArray(nav.quality_flags) ? nav.quality_flags : [])
    ));
    const publication = performancePublicationCheck(series, daily, economic, notApplicable);
    if (daily.formula_version === "broker_reconstructed_provisional_nav.v1") {
      const components = nav.pnl_components || {};
      const authorization = components.authorization || {};
      const reconstruction = components.reconstruction || {};
      const approved = authorization.approved === true && authorization.scope === "provisional_only" && components.continuity_verified === true && nav.status === "provisional";
      return [
        publication,
        { label: "资产快照与资金桥", status: approved ? "warning" : "blocked", detail: approved ? "按确认口径连续发布暂定净值；保留券商原始总资产，权益包含关系尚未核实" : "未取得完整的暂定重建授权或连续性证据" },
        { label: "ETF待结权益与实际收付", status: "warning", detail: "已知待收 " + formatSigned(reconstruction.known_receivable || 0) + " 元，待付 " + formatSigned(reconstruction.known_payable || 0) + " 元；推定源日待收/待付 " + formatSigned(reconstruction.inferred_receivable || 0) + "/" + formatSigned(reconstruction.inferred_payable || 0) + " 元；实际收付日释放，非最终结清" },
        { label: "未核验项目", status: "warning", detail: "未命名资产分项 " + formatSigned(reconstruction.unclassified_broker_component || 0) + " 元；当天 " + formatInt((reconstruction.unresolved_cash_source_ids || []).length) + " 笔现金源日为同ETF历史申赎及PCF推定，保留实际记账日" },
        { label: "证券与策略归因", status: "warning", detail: "账户暂定净值与策略归因分开；历史成本、隔夜申赎及逐证券贡献仍有未验收项" },
        { label: "Meridian 基准行情", status: Number(summary.benchmark_observation_days) === series.length ? "passed" : "warning", detail: formatInt(summary.benchmark_observation_days) + "/" + formatInt(series.length) + " 个日期" }
      ];
    }
    if (daily.formula_version === "broker_reconstructed_economic_nav.v1") {
      const verified = (nav.pnl_components || {}).account_ledger_verified === true && nav.status !== "blocked";
      const matching = (nav.pnl_components || {}).ledger_matching || {};
      return [
        publication,
        { label: "账户经济资产与资本桥", status: verified ? "passed" : "blocked", detail: "券商总资产保留未拆分项目，结合Meridian估值、公司行为和真实资本流逐日复原" },
        { label: "ETF源日与记账日双账", status: verified ? "passed" : "blocked", detail: "导出内 " + formatInt(matching.matched_actual_rows) + " 条实收实付匹配；不能证明导出后的权益已结清" },
        { label: "证券与策略归因", status: "warning", detail: "账户净值已复原；历史成本和逐证券贡献另行核对，不使用受申赎污染的柜台成本" },
        { label: "资产范围与清算截止", status: "warning", detail: "截至 " + (matching.export_cutoff || "--") + " 的实际导出事实；券商未拆分资产不擅自归类，未宣称私有最终清算完备" },
        { label: "Meridian 基准行情", status: Number(summary.benchmark_observation_days) === series.length ? "passed" : "warning", detail: summary.benchmark_error ? "历史基准暂不可用，未补造超额收益" : formatInt(summary.benchmark_observation_days) + "/" + formatInt(series.length) + " 个日期" }
      ];
    }
    if (daily.formula_version === "broker_cash_repo_carveout.v1") {
      return [
        publication,
        { label: "历史资产与资本桥", status: nav.status === "finalized" ? "passed" : "blocked", detail: nav.status === "finalized" ? "当日现金、逆回购及资本流闭合；按确认口径发布" : "当日历史净值未定稿" },
        { label: "策略与现金归属", status: "passed", detail: "初始现金及整笔56.93元结息归属已确认；债券收付作为策略资本" },
        { label: "收益确认与计权", status: "warning", detail: "结息按到账日确认，采用日末净流量约定；不是完整权责或精确盘中计权" },
        { label: "历史订单边界", status: "warning", detail: "本次发布不证明未成交、撤单、废单历史完整，也不放开7月8日后的ETF清算门槛" },
        { label: "Meridian 基准行情", status: Number(summary.benchmark_observation_days) === series.length ? "passed" : "warning", detail: summary.benchmark_error ? "Meridian历史基准暂不可用；未补造行情或超额收益，不影响已确认净值" : formatInt(summary.benchmark_observation_days) + "/" + formatInt(series.length) + " 个交易日" }
      ];
    }
    const checks = [publication];

    const hasEconomicNAV = numericOrNull(nav.open_economic_nav) !== null && numericOrNull(nav.close_economic_nav) !== null;
    const blockingNAVFlagNames = new Set([
      "missing_open_economic_nav",
      "missing_positive_economic_nav",
      "open_asset_observation_unavailable",
      "close_asset_observation_unavailable",
      "performance_nav_blocked",
      "nav_contribution_residual_exceeds_warning",
      "etf_settlement_receipt_invalid"
    ]);
    const blockingNAVFlags = selectedDateFlags.filter((flag) => blockingNAVFlagNames.has(String(flag)));
    let snapshotStatus = hasEconomicNAV || notApplicable ? "passed" : "warning";
    let snapshotDetail = hasEconomicNAV
      ? "当日已有经济净值计算结果 · " + performanceValuationSourceLabel((economic.valuation || {}).price_source)
      : "当日计算明细未取得，不能仅凭区间样本判断资金桥正常";
    if (notApplicable) {
      snapshotDetail = "可信空账户：当日零资金、零持仓、零委托成交，资金桥不适用";
    } else if (nav.status === "blocked" || blockingNAVFlags.length > 0) {
      snapshotStatus = "blocked";
      snapshotDetail = blockingNAVFlags.map(performanceQualityFlagLabel).join(" / ") || "当日计算已阻断，接口未提供具体原因";
      const residual = numericOrNull(((nav.pnl_components || {}).unattributed || {}).pnl);
      if (selectedDateFlags.includes("nav_contribution_residual_exceeds_warning") && residual !== null) {
        snapshotDetail += " · 归因残差 " + formatSigned(residual) + " 元";
      }
      if (economic.asset_basis && economic.asset_basis.applied === false) {
        snapshotDetail += " · 券商经济资产基准未应用";
      }
    } else if (!hasEconomicNAV && series.length === 0) {
      snapshotStatus = "blocked";
      snapshotDetail = "所选交易日没有可用经济净值或 close 资产快照";
    }
    checks.push({
      label: "当日资产与资金桥",
      detail: snapshotDetail,
      status: snapshotStatus
    });

    const benchmarkDays = Number(summary.benchmark_observation_days) || 0;
    let benchmarkStatus = "passed";
    let benchmarkDetail = (summary.benchmark_security_id || "未设置基准") + " · " + formatInt(benchmarkDays) + "/" + formatInt(series.length) + " 个交易日";
    if (!summary.benchmark_security_id || benchmarkDays === 0) {
      benchmarkStatus = "blocked";
      benchmarkDetail = "缺少 Meridian 基准 bars，无法计算超额与基准回撤";
    } else if (benchmarkDays < series.length) {
      benchmarkStatus = "warning";
      benchmarkDetail += "，存在行情缺口";
    }
    checks.push({
      label: "Meridian 基准行情",
      detail: benchmarkDetail,
      status: benchmarkStatus
    });

    const missingItems = Number(contributionSummary.missing_items) || 0;
    const estimatedItems = Number(contributionSummary.estimated_items) || 0;
    let contributionStatus = "passed";
    let contributionDetail = "证券贡献完整，未使用缺失或估算输入";
    if (!state.performanceContribution) {
      contributionStatus = "warning";
      contributionDetail = "证券贡献接口未返回结果";
    } else if (missingItems > 0) {
      contributionStatus = "blocked";
      contributionDetail = formatInt(missingItems) + " 个缺失项，" + formatInt(estimatedItems) + " 个估算项";
    } else if (estimatedItems > 0) {
      contributionStatus = "warning";
      contributionDetail = formatInt(estimatedItems) + " 个估算项，明细可在证券贡献表核对";
    }
    checks.push({
      label: "收益归因输入",
      detail: contributionDetail,
      status: contributionStatus
    });

    const anomalyItems = Number(tradeSummary.anomaly_items) || 0;
    const nonTerminalOrders = Number(tradeSummary.non_terminal_orders) || 0;
    const rejectedOrders = Number(tradeSummary.rejected_orders) || 0;
    const rejectedOrdersWithReason = Number(tradeSummary.rejected_orders_with_reason) || 0;
    let ledgerStatus = "passed";
    let ledgerDetail = formatInt(tradeSummary.orders) + " 笔委托，未发现账本一致性异常";
    if (rejectedOrders > 0 && rejectedOrdersWithReason === rejectedOrders) {
      ledgerDetail = formatInt(tradeSummary.orders) + " 笔委托，" + formatInt(rejectedOrders) + " 笔业务拒单均有完整原因";
    }
    const expiredPartialOrders = Number(tradeSummary.day_end_expired_partial_orders) || 0;
    if (expiredPartialOrders > 0) {
      ledgerDetail = formatInt(tradeSummary.orders) + " 笔委托，" + formatInt(expiredPartialOrders) + " 笔部分成交余量已跨日失效，原始回报保留";
    }
    if (!state.performanceTradeQuality) {
      ledgerStatus = "warning";
      ledgerDetail = "交易质量接口未返回结果";
    } else if (nonTerminalOrders > 0) {
      ledgerStatus = "blocked";
      ledgerDetail = formatInt(nonTerminalOrders) + " 笔未终态，" + formatInt(anomalyItems) + " 个异常项";
    } else if (anomalyItems > 0) {
      ledgerStatus = "warning";
      ledgerDetail = formatInt(anomalyItems) + " 个异常项，进入交易质量表核对";
    }
    checks.push({
      label: "订单与成交账本",
      detail: ledgerDetail,
      status: ledgerStatus
    });

    const costSummary = costLedger.summary || {};
    let costStatus = "warning";
    let costDetail = "当前交易日暂无可信持仓成本结果";
    if (costLedger.status === "calculated") {
      costStatus = "passed";
      costDetail = formatInt(costSummary.securities) + " 个证券，数量桥全部闭合";
    } else if (costLedger.status === "estimated") {
      costDetail = formatInt(costSummary.securities) + " 个证券，" + formatInt(costSummary.missing_fee_items) + " 个费用待配置";
    } else if (costLedger.status === "blocked") {
      costStatus = "blocked";
      costDetail = formatInt(costSummary.quantity_breaks) + " 个数量差异，" + formatInt(costSummary.blocked_items) + " 个成本项阻断";
    }
    checks.push({
      label: "持仓成本连续性",
      detail: costDetail,
      status: costStatus
    });

    const reconciliationStatus = reconciliation.status || "";
    let navStatus = "warning";
    let navDetail = "当前交易日暂无 T+1 NAV 对账记录";
    if (notApplicable) {
      navStatus = "passed";
      navDetail = "可信空账户无经济净值，T+1 对账不适用";
    } else if (reconciliationStatus === "auto_completed" || reconciliationStatus === "confirmed") {
      navStatus = "passed";
      navDetail = navReconciliationStatusInfo(reconciliationStatus).label + " · 残差 " + formatSigned(reconciliation.residual);
    } else if (reconciliationStatus === "blocked") {
      navStatus = "blocked";
      const cashResidual = numericOrNull(reconciliation.residual);
      navDetail = "资金对账阻断 · 资金残差 " + (cashResidual === null ? "未提供" : formatSigned(cashResidual))
        + "；不代表净值归因已闭合";
    } else if (reconciliationStatus === "review_required") {
      navDetail = "待人工确认 · 残差 " + formatSigned(reconciliation.residual);
    } else if (nav.status === "finalized") {
      navStatus = "passed";
      navDetail = "经济净值已定稿";
    } else if (nav.status) {
      navDetail = "经济净值 " + nav.status + "，等待 T+1 对账";
    }
    checks.push({
      label: "经济净值与 T+1 对账",
      detail: navDetail,
      status: navStatus
    });

    const targetDate = compactDateLoose(daily.trade_date);
    const jobRuns = state.systemStatus && state.systemStatus.job_runs || {};
    const expectedJobs = ["pre_open_init", "post_close_settlement"];
    const exactRuns = expectedJobs.map((name) => jobRuns[name]).filter((run) => run && compactDateLoose(run.target_trade_date) === targetDate);
    const failedRun = exactRuns.find((run) => run.status === "failed");
    const unfinishedRun = exactRuns.find((run) => !["succeeded", "skipped"].includes(run.status));
    let jobStatus = "passed";
    let jobDetail = "盘前初始化、盘后结算均已完成";
    if (!targetDate || exactRuns.length < expectedJobs.length) {
      jobStatus = "warning";
      const latestDates = expectedJobs.map((name) => compactDateLoose(jobRuns[name] && jobRuns[name].target_trade_date)).filter(Boolean);
      jobDetail = latestDates.length
        ? "所选日无完整任务记录，最近 " + displayDate(latestDates.sort().pop())
        : "尚未读取到日流程任务状态";
    } else if (failedRun) {
      jobStatus = "blocked";
      jobDetail = failedRun.job_name + " 执行失败：" + (failedRun.error_summary || "查看任务中心");
    } else if (unfinishedRun) {
      jobStatus = "warning";
      jobDetail = unfinishedRun.job_name + " 状态 " + unfinishedRun.status;
    }
    checks.push({
      label: "盘前初始化与盘后结算",
      detail: jobDetail,
      status: jobStatus
    });

    return checks;
  }

  function renderAttributionReview() {
    if (!els.attributionReviewRows) return;
    const data = state.performanceCycleReview?.account_id === state.activeAccount ? state.performanceCycleReview : null;
    const review = data?.attribution_review;
    const rows = review?.days || [];
    const statements = new Map((review?.statement_daily_comparison?.days || []).map((d) => [d.trade_date, d]));
    const money = (value, digits = 2) => value !== undefined && value !== null && value !== "" && Number.isFinite(Number(value)) ? formatNumber(Number(value), digits) : "--";
    const empty = state.performanceCycleLoading ? "读取中" : state.performanceCycleError ? "读取失败，原质量标记保留" : review ? "所选日期超出策略核对范围" : "尚无策略核对版本";
    els.attributionReviewStatus.textContent = rows.length ? rows.length + " 日 · 条件性归因" : empty;
    els.attributionReviewMeta.textContent = review ? data.version_id + " · " + displayDate(data.daily_coverage_from) + " 至 " + displayDate(data.observed_through) : "未发布不代表无异常";
    const pages = Math.ceil(rows.length / 10);
    state.attributionReviewPage = Math.max(0, Math.min(state.attributionReviewPage, pages - 1));
    els.attributionReviewPage.textContent = (pages ? state.attributionReviewPage + 1 : 0) + " / " + pages;
    els.attributionReviewPrev.disabled = state.attributionReviewPage === 0;
    els.attributionReviewNext.disabled = !pages || state.attributionReviewPage + 1 >= pages;
    els.attributionReviewRows.innerHTML = rows.length ? rows.slice(state.attributionReviewPage * 10, (state.attributionReviewPage + 1) * 10).map((r) => {
      const s = r.conditional_strategies || {}, check = statements.get(r.trade_date);
      const label = check ? Number(check.statement_pnl_difference) === 0 ? "券商独立验算一致" : "券商独立验算有差异" : Number(r.other_asset_component_change) !== 0 ? "资产分项待核验" : "条件性核对";
      const details = `<p>原模型合计 ${escapeHTML(money(r.model_net))} · 申赎修正 ${escapeHTML(money(r.t0_correction))}</p><p>逆回购利息时序 ${escapeHTML(money(r.repo_timing_correction))} · 费用补证影响 ${escapeHTML(money(r.repo_fee_correction ?? "0"))}</p><p>未核验资产分项变动 ${escapeHTML(money(r.other_asset_component_change))} · 比较后差额 ${escapeHTML(money(r.residual_after_asset_component_comparison, 6))}</p>`;
      const statement = check ? `<p>券商验算盈亏 ${escapeHTML(money(check.statement_based_pnl))} · 与账户差额 ${escapeHTML(money(check.statement_pnl_difference, 6))}</p><p>费用金额影响 ${escapeHTML(money(check.fee_amount_effect, 6))} · 成交金额影响 ${escapeHTML(money(check.turnover_precision_effect, 6))} · 估值精度影响 ${escapeHTML(money(check.valuation_precision_effect, 6))}</p><p>尚未解释差额 ${escapeHTML(money(check.unexplained_model_difference, 6))}</p>` : "<p>本日无独立券商整日验算记录</p>";
      const parts = (r.t0_daily_parts || []).map((p) => `<p>${escapeHTML(p.cycle_id)} · ${escapeHTML(money(p.net))}</p>`).join("");
      const flags = r.original_quality_flags || [];
      return `<tr data-attribution-day="${escapeHTML(r.trade_date)}"><td>${escapeHTML(displayDate(r.trade_date))}</td><td>${escapeHTML(money(r.published_pnl))}</td><td>${escapeHTML(money(s.stock_cross_section ?? "0"))}</td><td>${escapeHTML(money(s.etf_cross_section ?? "0"))}</td><td>${escapeHTML(money(s.etf_redemption_t0 ?? "0"))}</td><td>${escapeHTML(money(s.cash_management ?? "0"))}</td><td>${escapeHTML(money(r.corrected_net))}</td><td>${escapeHTML(money(r.remaining_residual, 6))}</td><td><details><summary>${escapeHTML(label)}</summary>${details}${statement}${parts}<p>原质量标记 ${flags.length} 项：${escapeHTML(flags.join(" · ") || "无")}</p><p>原模型与账户净值保留 · 不确认资产包含范围或最终清算</p></details></td></tr>`;
    }).join("") : `<tr><td colspan="9" class="empty-state">${escapeHTML(empty)}</td></tr>`;
  }

  function renderCycleDailyReview() {
    if (!els.cycleDailyRows) return;
    const data = state.performanceCycleReview?.account_id === state.activeAccount ? state.performanceCycleReview : null;
    const daily = data?.daily_review;
    const rows = daily?.days || [];
    const money = (value) => Number.isFinite(value) ? formatNumber(value / 100) : "--";
    const exposed = (t) => t.open_receivable_cents || t.open_payable_cents || t.close_receivable_cents || t.close_payable_cents;
    const inferred = rows.filter((r) => exposed(r.cash_timing.inferred_source)).length;
    const clear = rows.filter((r) => r.account_basis.no_observed_timing_or_component_exposure).length;
    const empty = state.performanceCycleLoading ? "读取中" : state.performanceCycleError ? "读取失败，未清除原质量标记" : daily ? "所选日期超出逐日核对范围" : "尚无逐日核对版本";
    els.cycleDailyStatus.textContent = rows.length ? rows.length + " 日 · " + inferred + " 日有推定时序暴露" : empty;
    els.cycleDailyMeta.textContent = daily ? displayDate(data.daily_coverage_from) + " 至 " + displayDate(data.observed_through) + " · 所选区间 " + clear + " 日无已观察时序及分项暴露" + (data.attribution_review ? " · 另有条件性策略核对" : " · 策略归因未核验") : "未发布不代表无异常";
    const pages = Math.ceil(rows.length / 10);
    state.performanceCycleDailyPage = Math.max(0, Math.min(state.performanceCycleDailyPage, pages - 1));
    els.cycleDailyPage.textContent = (pages ? state.performanceCycleDailyPage + 1 : 0) + " / " + pages;
    els.cycleDailyPrev.disabled = state.performanceCycleDailyPage === 0;
    els.cycleDailyNext.disabled = !pages || state.performanceCycleDailyPage + 1 >= pages;
    const legs = new Map((daily?.inferred_cash_legs || []).map((l) => [l.flow_id, l]));
    els.cycleDailyRows.innerHTML = rows.length ? rows.slice(state.performanceCycleDailyPage * 10, (state.performanceCycleDailyPage + 1) * 10).map((r) => {
      const a = r.account_basis, t = r.cash_timing, k = t.known_source, i = t.inferred_source;
      const scopes = [];
      if (exposed(k)) scopes.push("已知源日现金时序");
      if (exposed(i)) scopes.push("推定源日现金时序");
      if (a.unclassified_open_component_cents || a.unclassified_close_component_cents) scopes.push("资产分项未核验");
      const details = (r.inferred_exposed_flow_ids || []).map((id) => {
        const l = legs.get(id);
        return l ? `<p>流水 ${escapeHTML(id)} · ${escapeHTML(l.security_id)}<br>推定源日 ${escapeHTML(displayDate(l.source_date))} · 实际记账日 ${escapeHTML(displayDate(l.posted_date))} · ${escapeHTML(money(l.amount_cents))} 元</p>` : "";
      }).join("");
      return `<tr data-cash-day="${escapeHTML(t.trade_date)}"><td>${escapeHTML(displayDate(t.trade_date))}</td><td>${escapeHTML(money(a.broker_basis_pnl_cents))}</td><td>${escapeHTML(money(k.net_carry_adjustment_cents))}</td><td>${escapeHTML(money(i.net_carry_adjustment_cents))}</td><td>${escapeHTML(money(a.published_pnl_cents))}</td><td>${escapeHTML(money(a.unclassified_open_component_cents))} / ${escapeHTML(money(a.unclassified_close_component_cents))}</td><td><details><summary>${escapeHTML(scopes.join(" · ") || "该范围无已观察暴露")}</summary>
        <p>推定应收：期初 ${escapeHTML(money(i.open_receivable_cents))} / 期末 ${escapeHTML(money(i.close_receivable_cents))}</p><p>推定应付：期初 ${escapeHTML(money(i.open_payable_cents))} / 期末 ${escapeHTML(money(i.close_payable_cents))}</p><p>推定集合实际收付 ${escapeHTML(money(i.posted_cash_cents))} · 按源日归属 ${escapeHTML(money(i.source_cash_cents))}</p>
        ${details}<p>原发布质量标记保留 ${escapeHTML(String((a.published_quality_flags_preserved || []).length))} 项 · 不代表全部清算已确认</p></details></td></tr>`;
    }).join("") : `<tr><td colspan="7" class="empty-state">${escapeHTML(empty)}</td></tr>`;
  }

  function renderCycleReview() {
    renderAttributionReview();
    renderCycleDailyReview();
    if (!els.cycleReviewRows) return;
    const data = state.performanceCycleReview?.account_id === state.activeAccount ? state.performanceCycleReview : null;
    const rows = data && Array.isArray(data.cycles) ? data.cycles : [];
    const nav = state.performanceEconomicNAV?.nav || state.performanceDaily;
    const scopedNav = nav && (!nav.account_id || nav.account_id === state.activeAccount) && state.performanceLoaded;
    els.cycleAccountState.textContent = !scopedNav ? "未读取" : nav.status === "blocked" ? "待核对" : nav.status === "provisional" ? "连续暂定净值" : "按已发布版本";
    els.cycleDailyState.textContent = state.performanceDetailsLoading ? "读取中" : data?.attribution_review?.days?.length ? "条件性逐日核对 · 非最终清算" : scopedNav && nav.formula_version === "broker_reconstructed_provisional_nav.v1" ? "账户收益已发布 · 策略归因未核验" : state.performanceContribution ? "见每日证券贡献" : "尚无每日归因";
    const feeCount = rows.filter((r) => r.profit?.trading?.fee_basis === "broker_cash_reconciled").length;
    els.cycleFeeState.textContent = rows.length ? feeCount + " / " + rows.length + " 组已核对" : "--";
    els.cycleReviewStatus.textContent = state.performanceCycleLoading ? "读取中" : state.performanceCycleError ? "读取失败" : rows.length ? rows.length + " 组 · 清算未确认" : data?.available ? "区间内无核对记录" : "尚无核对版本";
    els.cycleReviewMeta.textContent = data?.available ? data.version_id + " · 观察截至 " + displayDate(data.observed_through) : state.performanceCycleError || "独立核对记录";
    els.cycleReviewScope.textContent = "按赎回源日筛选 · 周期收益不等于当日账户盈亏 · 非最终清算";
    const pages = Math.ceil(rows.length / 20);
    state.performanceCyclePage = Math.max(0, Math.min(state.performanceCyclePage, pages - 1));
    els.cycleReviewPage.textContent = (pages ? state.performanceCyclePage + 1 : 0) + " / " + pages;
    els.cycleReviewPrev.disabled = state.performanceCyclePage === 0;
    els.cycleReviewNext.disabled = !pages || state.performanceCyclePage + 1 >= pages;
    const labels = {
      historical_t0_order_group_inferred: "历史篮子归属为推定",
      component_transfer_sell_quantity_mismatch: "成分划转与卖出关联待核验",
      per_redemption_buy_allocation_unasserted: "日内成本池，未拆分逐次赎回",
      cash_source_date_inferred: "部分现金来源日为推定",
      private_settlement_coverage_unverified: "私有清算覆盖未确认",
      execution_fee_finality_unverified: "普通交易费用待核验"
    };
    els.cycleReviewRows.innerHTML = rows.length ? rows.slice(state.performanceCyclePage * 20, (state.performanceCyclePage + 1) * 20).map((row) => {
      const p = row.profit, t = p.trading;
      const money = (value) => Number.isFinite(value) ? formatNumber(value / 100) : "--";
      const flags = (p.quality_flags || []).filter((x) => x !== "observed_cycle_profit_not_account_daily_pnl");
      const gaps = row.component_review?.same_day_gaps;
      const componentLabel = Array.isArray(gaps) && gaps.length && gaps.every((g) => g.later_sale_date || g.cash_explanation) ? "源日差额已解释，保留原始数量标记" : "成分划转与卖出关联待核验";
      const componentDetail = Array.isArray(gaps) ? gaps.length ? gaps.map((g) => `<p class="cycle-component-gap"><strong>${escapeHTML(g.security_id)} · 源日未关联卖出 ${escapeHTML(formatInt(g.unlinked_quantity))}</strong>
        <small>划转 ${escapeHTML(formatInt(g.transfer_quantity))} · 当日已关联卖出 ${escapeHTML(formatInt(g.linked_sale_quantity))} · 账户收盘 ${escapeHTML(formatInt(g.account_close_quantity))}</small>
        <small>${g.cash_explanation ? "已匹配券商替代现金 · " + escapeHTML(money(g.cash_explanation.amount_cents)) + " 元（已计入周期，不重复增加）" : g.later_sale_date ? escapeHTML(displayDate(g.later_sale_date)) + " 后续卖出已核对 · " + escapeHTML(formatInt(g.later_sale_quantity)) + " · " + escapeHTML(money(g.later_sale_cents)) + " 元（已计入周期）" : "划转性质或去向待核验，未补造卖出/清算款"}</small>
        ${g.cash_explanation ? `<small>实际入账 ${escapeHTML(g.cash_explanation.posted_at.replace("T", " "))} · 流水 ${escapeHTML(g.cash_explanation.broker_flow_id)}</small>` : ""}
        <small>赎回委托 ${escapeHTML(g.redemption_order_id)}</small></p>`).join("") : "<p>已观察的成分划转与当日关联卖出数量匹配</p>" : "";
      return `<tr data-cycle-id="${escapeHTML(p.cycle_id)}"><td><strong>${escapeHTML(displayDate(row.source_date))}</strong><small>${escapeHTML(row.security_id)}</small></td>
        <td>${escapeHTML(formatInt(t.redemption_quantity))}</td><td>${escapeHTML(money(t.acquisition_gross_cents))}</td>
        <td>${escapeHTML(money(t.component_sale_cents + t.later_component_sale_cents))}</td><td>${escapeHTML(money(p.observed_net_cash_cents))}</td>
        <td>${escapeHTML(money(t.ordinary_execution_fee_cents))}</td><td class="${p.net_cycle_pnl_cents > 0 ? "up" : p.net_cycle_pnl_cents < 0 ? "down" : ""}">${escapeHTML(money(p.net_cycle_pnl_cents))}</td>
        <td><details><summary>${p.status === "observed_cash_reconciled" ? "已观察现金核对" : "条件估算"} · ${flags.length}项标记</summary>
          <p>买入日 ${escapeHTML(displayDate(t.acquisition_date))} · 最近收付 ${escapeHTML(displayDate(row.last_observed_posting))}</p>
          <p>${t.fee_basis === "broker_cash_reconciled" ? "普通费用已核对" : "普通费用待核验"} · 父单扣费已在收付款中计入</p>
          <p>现金来源日：${escapeHTML(formatInt(row.known_source_legs))} 笔已知 · ${escapeHTML(formatInt(row.inferred_source_legs))} 笔推定</p>
          ${flags.map((flag) => `<p>${escapeHTML(flag === "component_transfer_sell_quantity_mismatch" ? componentLabel : labels[flag] || performanceQualityFlagLabel(flag))}</p>`).join("")}${componentDetail}</details></td></tr>`;
    }).join("") : '<tr><td colspan="8" class="empty-state">' + escapeHTML(state.performanceCycleLoading ? "正在读取核对记录..." : state.performanceCycleError ? "核对记录暂不可用，账户净值保持独立显示" : data?.available ? "该版本在所选源日范围内没有核对记录" : "该账户尚无已发布的申赎周期核对记录") + '</td></tr>';
  }

  function renderPerformanceQuality() {
    renderCycleReview();
    if (!els.performanceQualityPanel || !els.performanceQualityList) {
      return;
    }
    const series = state.performanceSeries || [];
    const daily = state.performanceDaily || series[series.length - 1] || {};
    if (!state.performanceLoaded || state.performanceDetailsLoading) {
      els.performanceQualityPanel.dataset.status = "waiting";
      els.performanceQualityStatus.textContent = state.performanceDetailsLoading ? "计算中" : "待检查";
      els.performanceQualityDate.textContent = state.performanceDetailsLoading ? "曲线已加载，正在计算明细" : "等待结算数据";
      els.performanceQualityPassed.textContent = "--";
      els.performanceQualityWarnings.textContent = "--";
      els.performanceQualityBlocked.textContent = "--";
      els.performanceQualityList.innerHTML = '<div class="empty-state">' + (state.performanceDetailsLoading ? "正在读取归因、成本、对账与任务状态..." : "查询绩效后显示快照、行情、归因、对账与任务检查") + '</div>';
      return;
    }
    const checks = performanceQualityChecks();
    const passed = checks.filter((item) => item.status === "passed").length;
    const warnings = checks.filter((item) => item.status === "warning").length;
    const blocked = checks.filter((item) => item.status === "blocked").length;
    const overall = blocked > 0 ? "blocked" : (warnings > 0 ? "warning" : "passed");
    const labels = { passed: "全部通过", warning: "需要关注", blocked: "存在阻断" };
    const statusLabels = { passed: "通过", warning: "提示", blocked: "阻断" };
    const statusSymbols = { passed: "✓", warning: "!", blocked: "×" };
    els.performanceQualityPanel.dataset.status = overall;
    els.performanceQualityStatus.textContent = labels[overall];
    els.performanceQualityDate.textContent = daily.trade_date ? displayDate(daily.trade_date) + " · " + checks.length + " 项检查" : "所选区间";
    els.performanceQualityPassed.textContent = formatInt(passed);
    els.performanceQualityWarnings.textContent = formatInt(warnings);
    els.performanceQualityBlocked.textContent = formatInt(blocked);
    els.performanceQualityList.innerHTML = checks.map((item) => `
      <div class="performance-quality-item" data-status="${escapeHTML(item.status)}" title="${escapeHTML(item.detail)}">
        <i>${escapeHTML(statusSymbols[item.status])}</i>
        <div>
          <strong>${escapeHTML(item.label)}</strong>
          <span>${escapeHTML(item.detail)}</span>
        </div>
        <b>${escapeHTML(statusLabels[item.status])}</b>
      </div>
    `).join("");
  }

  function ensurePerformanceChart() {
    if (!els.performanceChart || !window.echarts) {
      return null;
    }
    if (!state.performanceChart) {
      state.performanceChart = window.echarts.init(els.performanceChart, null, { renderer: "canvas" });
    }
    return state.performanceChart;
  }

  function capitalPositionSource(reference) {
    if (reference.position_value_source === "open_position_value") return "日初市值 · 固定持仓试算";
    if (reference.position_value_source === "previous_published_close_position_value") {
      return displayDate(reference.position_value_date) + " 收盘市值 · 固定持仓试算";
    }
    return "缺少日初持仓市值";
  }

  function optionalCapitalPercent(value) {
    return value === null || value === undefined ? "--" : formatPercent(value);
  }

  function optionalCapitalPosition(value) {
    return optionalCapitalPercent(value).replace(/^\+/, "");
  }

  function performanceCapitalReferenceTooltip(item) {
    const ref = item.capital_reference;
    if (!ref) return "";
    return [
      '<div style="margin-top:6px;border-top:1px solid #363a45;padding-top:6px">资本参考 · 非正式净值</div>',
      "出金前资本参考收益　" + optionalCapitalPercent(ref.retained_capital_return),
      "参考收益分母　" + formatNumber(ref.retained_capital),
      "日初资本　" + formatNumber(ref.capital),
      "正式收益分母　" + (ref.formal_return_denominator > 0 ? formatNumber(ref.formal_return_denominator) : "--"),
      "股票/ETF仓位参考　" + optionalCapitalPosition(ref.position_ratio_before) + " → " + optionalCapitalPosition(ref.position_ratio_after),
      escapeHTML(capitalPositionSource(ref))
    ].join("<br>");
  }

  function renderPerformanceCashImpact() {
    if (!els.performanceCashImpactBody) return;
    const rows = (state.performanceSeries || []).filter((item) => (item.cash_flow_events || []).length > 0);
    if (!rows.length) {
      els.performanceCashImpactBody.innerHTML = '<tr><td colspan="7"><div class="empty-state">所选区间无已记录的资本变动</div></td></tr>';
      return;
    }
    els.performanceCashImpactBody.innerHTML = rows.map((item) => {
      const ref = item.capital_reference || {};
      const flows = (item.cash_flow_events || []).map((flow) => {
        const label = flow.kind === "strategy_capital" ? "策略资本"
          : flow.purpose === "performance_fee_withdrawal" ? "外部出金 · 业绩报酬提取" : "外部资金";
        const time = flow.time_precision === "second" ? formatTime(flow.effective_at) : "时刻未记录";
        const scope = flow.granularity === "daily_net" ? " · 日净额" : "";
        return escapeHTML(label + " " + formatSigned(flow.amount) + " · " + time + scope);
      }).join("<br>");
      return `<tr data-cash-impact-date="${escapeHTML(item.trade_date)}">
        <td>${escapeHTML(displayDate(item.trade_date))}</td>
        <td>${flows}</td>
        <td class="num">${ref.formal_return_denominator > 0 ? formatNumber(ref.formal_return_denominator) : "--"}<br>${formatNumber(ref.retained_capital)}</td>
        <td class="num ${classForNumber(item.return_rate)}">${item.performance_status === "blocked" ? "--" : formatPercent(item.return_rate)}</td>
        <td class="num ${classForNumber(ref.retained_capital_return)}">${optionalCapitalPercent(ref.retained_capital_return)}</td>
        <td class="num">${optionalCapitalPosition(ref.position_ratio_before)} → ${optionalCapitalPosition(ref.position_ratio_after)}</td>
        <td>${formatNumber(ref.position_value)}<br>${escapeHTML(capitalPositionSource(ref))}</td>
      </tr>`;
    }).join("");
  }

  function performanceCashFlowTooltip(item) {
    const events = Array.isArray(item.cash_flow_events) ? item.cash_flow_events : [];
    if (!events.length) return "";
    const lines = events.map((event) => {
      const amount = Number(event.amount);
      const strategy = event.kind === "strategy_capital";
      const direction = strategy ? (amount > 0 ? "策略资本转入" : "策略资本转出")
        : event.purpose === "performance_fee_withdrawal" ? "资金流出 · 业绩报酬提取" : (amount > 0 ? "资金流入" : "资金流出");
      const time = event.time_precision === "second" && event.effective_at
        ? formatShortDateTime(event.effective_at) : "时刻未记录";
      const scope = event.granularity === "daily_net" ? " · 日净额" : "";
      const color = strategy ? "#b79be8" : (amount > 0 ? "#35b995" : "#f07c82");
      return '<div style="color:' + color + '">' + direction + "　" + formatSigned(amount) + " 元</div>" +
        '<div style="color:#959aa6">' + escapeHTML(time + scope) + "</div>";
    });
    return '<div style="margin-top:8px;border-top:1px solid #363a45;padding-top:6px">资金变动 · 东八区</div>' +
      '<div style="max-height:140px;overflow-y:auto">' + lines.join("") + "</div>" +
      '<div style="margin-top:4px">当日净流入　' + formatSigned(item.external_net_flow) + " 元</div>" +
      performanceCapitalReferenceTooltip(item);
  }

  function performanceCashMarkerSeries(rows, labels, accountNAV) {
    const amountLabel = (amount) => {
      const absolute = Math.abs(amount);
      const unit = absolute >= 100000000 ? 100000000 : (absolute >= 10000 ? 10000 : 1);
      return (amount > 0 ? "+" : "-") + formatNumber(absolute / unit, unit === 1 ? 0 : 2) +
        (unit === 100000000 ? "亿" : (unit === 10000 ? "万" : "元"));
    };
    return [
      { name: "资金流入", color: "#35b995", direction: 1, symbol: "triangle", rotate: 0, offset: [0, -12], position: "top" },
      { name: "资金流出", color: "#f07c82", direction: -1, symbol: "triangle", rotate: 180, offset: [0, 12], position: "bottom" },
      { name: "策略资本转移", color: "#b79be8", direction: 0, symbol: "diamond", rotate: 0, offset: [12, 0], position: "right" }
    ].map((definition) => ({
      name: definition.name,
      type: "scatter",
      z: 6,
      symbol: definition.symbol,
      symbolRotate: definition.rotate,
      symbolOffset: definition.offset,
      symbolSize: 10,
      itemStyle: { color: definition.color, opacity: 1 },
      label: {
        show: true, position: definition.position, color: definition.color, fontSize: 10,
        formatter: (params) => amountLabel(params.data.amount)
      },
      labelLayout: { hideOverlap: true },
      data: rows.flatMap((item, index) => {
        if (accountNAV[index] === null) return [];
        const events = (item.cash_flow_events || []).filter((event) => definition.direction === 0
          ? event.kind === "strategy_capital"
          : event.kind === "external" && Number(event.amount) * definition.direction > 0);
        if (!events.length) return [];
        return [{ value: [labels[index], accountNAV[index]], row_index: index,
          amount: events.reduce((sum, event) => sum + Number(event.amount), 0) }];
      })
    }));
  }

  function renderPerformanceChart() {
    if (!els.performanceChart || !els.performanceChartRange) {
      return;
    }
    if (els.performanceCapitalReferenceToggle) {
      els.performanceCapitalReferenceToggle.checked = state.performanceShowCapitalReference;
    }
    if (state.activeView !== "performance" && state.activeView !== "snapshots") {
      return;
    }
    const chart = ensurePerformanceChart();
    if (!chart) {
      els.performanceChartRange.textContent = "ECharts 未加载";
      return;
    }
    const rows = (state.performanceSeries || []).slice().sort((a, b) => String(a.trade_date).localeCompare(String(b.trade_date)));
    if (rows.length === 0) {
      chart.clear();
      els.performanceChartRange.textContent = state.performanceError ? "绩效序列读取失败" : "暂无净值序列";
      return;
    }
    const labels = rows.map((item) => displayDate(item.trade_date));
    const accountNAV = rows.map((item) => {
      if (item.performance_status === "blocked") return null;
      const value = numericOrNull(item.cumulative_return);
      return value === null ? null : 1 + value;
    });
    const showReference = state.performanceShowCapitalReference;
    const referenceIndex = rows.map((item) => item.capital_reference?.series_status === "available"
      ? numericOrNull(item.capital_reference.index) : null);
    const referenceDrawdown = rows.map((item) => {
      const value = item.capital_reference?.series_status === "available"
        ? numericOrNull(item.capital_reference.drawdown) : null;
      return value === null ? null : value * 100;
    });
    const benchmarkNAV = rows.map((item) => {
      const value = numericOrNull(item.benchmark_cumulative_return);
      return value === null ? null : 1 + value;
    });
    const excessReturns = rows.map((item) => {
      if (item.performance_status === "blocked") return null;
      const value = numericOrNull(item.excess_cumulative_return);
      return value === null ? null : value * 100;
    });
    const accountDrawdowns = rows.map((item) => {
      if (item.performance_status === "blocked") return null;
      const value = numericOrNull(item.drawdown);
      return value === null ? null : value * 100;
    });
    const benchmarkDrawdowns = rows.map((item) => {
      const value = numericOrNull(item.benchmark_drawdown);
      return value === null ? null : value * 100;
    });
    const summary = state.performanceSummary || {};
    const cashRepoHistory = rows.some((item) => item.formula_version === "broker_cash_repo_carveout.v1");
    els.performanceChartRange.textContent = [
      state.performanceSeriesFallback ? "最近正式序列" : "所选区间",
      formatInt(rows.length) + " 个交易日",
      displayDate(rows[0].trade_date) + " 至 " + displayDate(rows[rows.length - 1].trade_date),
      summary.benchmark_security_id || "未设置基准"
    ].join(" · ");
    chart.setOption({
      animationDuration: 260,
      backgroundColor: "transparent",
      color: ["#4ea1ff", "#f0b90b", "#d1d4dc", "#f23645", "#787b86"],
      axisPointer: { link: [{ xAxisIndex: [0, 1] }] },
      tooltip: {
        trigger: "axis",
        enterable: true,
        confine: true,
        extraCssText: "max-height:280px;max-width:460px;overflow-y:auto;white-space:normal",
        backgroundColor: "rgba(17,21,30,0.96)",
        borderColor: "#363a45",
        borderWidth: 1,
        padding: [8, 10],
        textStyle: { color: "#d1d4dc", fontSize: 11 },
        formatter(params) {
          const point = Array.isArray(params) ? params[0] : params;
          const axisIndex = point ? labels.indexOf(String(point.axisValue)) : -1;
          const index = axisIndex >= 0 ? axisIndex : (point?.data?.row_index ?? point?.dataIndex ?? 0);
          const item = rows[index] || {};
          const comparison = showReference ? [
            "出金前资本参考指数（非正式）　" + formatNumber(referenceIndex[index], cashRepoHistory ? 6 : 4),
            "参考当日收益　" + optionalCapitalPercent(item.capital_reference?.retained_capital_return) +
              "　参考回撤 " + optionalCapitalPercent(item.capital_reference?.drawdown)
          ] : [];
          return [
            "<strong>" + escapeHTML(displayDate(item.trade_date)) + "</strong>",
            "账户净值　" + formatNumber(accountNAV[index], cashRepoHistory ? 6 : 4) + "　净资产 " + formatNumber(item.net_asset),
            "当日盈亏　" + (item.performance_status === "blocked" ? "--" : formatSigned(item.daily_pnl)) + "　收益率 " + (item.performance_status === "blocked" ? "--" : formatPercent(item.return_rate)),
            "上证基准　" + formatNumber(benchmarkNAV[index], 4) + "　收盘 " + formatNumber(item.benchmark_close, 2),
            "超额收益　" + formatPercent(item.excess_cumulative_return),
            "账户回撤　" + formatPercent(item.drawdown) + "　基准 " + formatPercent(item.benchmark_drawdown),
            ...comparison
          ].join("<br>") + performanceCashFlowTooltip(item);
        }
      },
      legend: { show: false },
      grid: [
        { left: 58, right: 58, top: 24, height: "53%" },
        { left: 58, right: 58, top: "72%", bottom: 24 }
      ],
      xAxis: [
        {
          type: "category",
          data: labels,
          boundaryGap: false,
          axisLabel: { show: false },
          axisLine: { lineStyle: { color: "#3a3f4a" } },
          axisTick: { show: false },
          splitLine: { show: false }
        },
        {
          type: "category",
          gridIndex: 1,
          data: labels,
          boundaryGap: false,
          axisLabel: { color: "#6f7480", fontSize: 10, hideOverlap: true },
          axisLine: { lineStyle: { color: "#3a3f4a" } },
          axisTick: { show: false },
          splitLine: { show: false }
        }
      ],
      yAxis: [
        {
          type: "value",
          scale: true,
          name: showReference ? "净值 / 参考指数" : "净值",
          nameTextStyle: { color: "#6f7480", fontSize: 10 },
          axisLabel: { color: "#6f7480", fontSize: 10, formatter: (value) => Number(value).toFixed(cashRepoHistory ? 6 : 2) },
          axisLine: { show: false },
          axisTick: { show: false },
          splitNumber: 4,
          splitLine: { lineStyle: { color: "#2b303b", opacity: 0.8 } }
        },
        {
          type: "value",
          scale: true,
          position: "right",
          name: "超额",
          nameTextStyle: { color: "#6f7480", fontSize: 10 },
          axisLabel: { color: "#6f7480", fontSize: 10, formatter: (value) => formatNumber(value, 1) + "%" },
          axisLine: { show: false },
          axisTick: { show: false },
          splitLine: { show: false }
        },
        {
          type: "value",
          gridIndex: 1,
          scale: true,
          max: 0,
          name: "回撤",
          nameTextStyle: { color: "#6f7480", fontSize: 10 },
          axisLabel: { color: "#6f7480", fontSize: 10, formatter: (value) => formatNumber(value, 0) + "%" },
          axisLine: { show: false },
          axisTick: { show: false },
          splitNumber: 2,
          splitLine: { lineStyle: { color: "#2b303b", opacity: 0.8 } }
        }
      ],
      dataZoom: [{ type: "inside", xAxisIndex: [0, 1], throttle: 60 }],
      series: [
        {
          name: "账户净值",
          type: "line",
          data: accountNAV,
          showSymbol: false,
          connectNulls: false,
          lineStyle: { width: 2, color: "#4ea1ff" },
          itemStyle: { color: "#4ea1ff" },
          emphasis: { focus: "series" },
          markLine: {
            silent: true,
            symbol: "none",
            label: { show: false },
            lineStyle: { color: "#3a3f4a", type: "dashed", width: 1 },
            data: [{ yAxis: 1 }]
          }
        },
        {
          name: "上证基准",
          type: "line",
          data: benchmarkNAV,
          showSymbol: false,
          connectNulls: false,
          lineStyle: { width: 1.5, color: "#f0b90b" },
          itemStyle: { color: "#f0b90b" },
          emphasis: { focus: "series" }
        },
        {
          name: "超额收益",
          type: "line",
          yAxisIndex: 1,
          data: excessReturns,
          showSymbol: false,
          connectNulls: false,
          lineStyle: { width: 1.5, color: "#d1d4dc", type: "dashed" },
          itemStyle: { color: "#d1d4dc" },
          emphasis: { focus: "series" }
        },
        {
          name: "账户回撤",
          type: "line",
          xAxisIndex: 1,
          yAxisIndex: 2,
          data: accountDrawdowns,
          showSymbol: false,
          connectNulls: false,
          lineStyle: { width: 1.5, color: "#f23645" },
          areaStyle: { color: "rgba(242,54,69,0.10)" },
          itemStyle: { color: "#f23645" },
          emphasis: { focus: "series" }
        },
        {
          name: "基准回撤",
          type: "line",
          xAxisIndex: 1,
          yAxisIndex: 2,
          data: benchmarkDrawdowns,
          showSymbol: false,
          connectNulls: false,
          lineStyle: { width: 1, color: "#787b86", type: "dashed" },
          itemStyle: { color: "#787b86" },
          emphasis: { focus: "series" }
        },
        ...performanceCashMarkerSeries(rows, labels, accountNAV),
        {
          name: "出金前资本参考指数（非正式）",
          type: "line",
          data: showReference ? referenceIndex : [],
          showSymbol: false,
          connectNulls: false,
          lineStyle: { width: 2, color: "#43c6cf", type: "dashed" },
          itemStyle: { color: "#43c6cf" },
          emphasis: { focus: "series" }
        },
        {
          name: "出金前资本参考回撤（非正式）",
          type: "line",
          xAxisIndex: 1,
          yAxisIndex: 2,
          data: showReference ? referenceDrawdown : [],
          showSymbol: false,
          connectNulls: false,
          lineStyle: { width: 1.5, color: "#43c6cf", type: "dashed" },
          itemStyle: { color: "#43c6cf" },
          emphasis: { focus: "series" }
        }
      ]
    }, true);
  }

  function resizePerformanceChart() {
    if (state.performanceChart) {
      state.performanceChart.resize();
    }
  }

  function resizeTerminalCharts() {
    resizeMinuteChart();
    resizePerformanceChart();
  }

  function performanceLifecycleRows(events) {
    const labels = { account_disabled: "停用账户", account_enabled: "启用账户", trading_paused: "暂停交易", trading_resumed: "恢复交易" };
    return events.map((event) => {
      const when = event.effective_date + (event.effective_time ? " " + event.effective_time : "（具体时刻未留存）");
      return "<tr><td>" + escapeHTML(when) + "</td><td>" + escapeHTML(labels[event.action] || event.action) +
        "</td><td>" + escapeHTML(event.reason) + "</td><td>" + escapeHTML(event.evidence_ref) + "</td></tr>";
    }).join("");
  }

  function renderPerformance() {
    if (!els.performanceSeriesBody) {
      return;
    }
    const summary = state.performanceSummary || {};
    const series = state.performanceSeries || [];
    const latest = series[series.length - 1] || state.performanceDaily || {};
    const daily = state.performanceDaily || latest || {};
    const economic = state.performanceEconomicNAV || {};
    const nav = economic.nav || {};
    const reconciliation = state.performanceNAVReconciliation || economic.reconciliation || {};
    const cashFlows = economic.cash_flows || {};
    const etfSettlement = economic.etf_settlement || {};
    const navFlags = Array.isArray(economic.quality_flags) ? economic.quality_flags : (Array.isArray(nav.quality_flags) ? nav.quality_flags : []);
    const valuation = economic.valuation || {};
    const pnlComponents = nav.pnl_components || {};
    const securityPnL = pnlComponents.securities_and_strategy || {};
    const tradingObservation = pnlComponents.trading_observation || {};
    const unattributed = pnlComponents.unattributed || {};
    const costLedger = state.performanceCostLedger || {};
    const costSummary = costLedger.summary || {};
    const noAuthoritativeDefault = state.performanceDefaultRange && state.performanceDefaultRange.available === false;
    const selectedDate = noAuthoritativeDefault
      ? ""
      : (state.performanceSelectedDate || compactDate(daily.trade_date) || compactDate(els.perfDateTo.value));
    const officialSeriesItem = series.find((item) => compactDate(item.trade_date) === selectedDate) || {};
    const cashRepoCarveout = officialSeriesItem.formula_version === "broker_cash_repo_carveout.v1";
    const reconstructedHistory = officialSeriesItem.formula_version === "broker_reconstructed_economic_nav.v1";
    const provisionalReconstruction = officialSeriesItem.formula_version === "broker_reconstructed_provisional_nav.v1";
    const statementFees = pnlComponents.broker_statement_fees || {};
    const statementFee = statementFees.date_basis === "broker_statement_display_date" ? numericOrNull(statementFees.total) : null;
    const officialPublished = (String(officialSeriesItem.formula_version || "").startsWith("performance_economic_nav.v2")
      || officialSeriesItem.formula_version === "broker_statement_nav.v1" || cashRepoCarveout || reconstructedHistory || provisionalReconstruction)
      && officialSeriesItem.performance_status !== "blocked";
    const notApplicable = performanceAccountNotApplicable(
      daily,
      economic,
      nav,
      costLedger,
      state.performanceTradeQuality || {}
    );
    const calculationState = performanceCalculationState(nav, costLedger, securityPnL, officialPublished, notApplicable);
    const actualFee = cashRepoCarveout ? null : (numericOrNull(securityPnL.actual_fee) ?? numericOrNull(securityPnL.effective_fee) ?? numericOrNull(daily.fee_total));
    const turnover = cashRepoCarveout ? null : (numericOrNull(tradingObservation.turnover) ?? numericOrNull(daily.turnover));
    const feeRequired = Number(securityPnL.fee_required_orders) || 0;
    const feeCovered = Number(securityPnL.fee_covered_orders) || 0;
    els.performanceRangeHint.textContent = [
      activeAccountLabel() || "未选择账户",
      noAuthoritativeDefault ? "截至 " + displayDate(state.performanceDefaultRange.reference_date) + " 暂无权威绩效" : "",
      selectedDate ? displayDate(selectedDate) + (officialPublished ? " 已发布" : (notApplicable ? " 当日不适用" : " 当日试算")) : "等待交易日",
      state.performanceSeriesFallback && latest.trade_date ? "正式曲线截至 " + displayDate(latest.trade_date) : "",
      summary.benchmark_security_id ? "基准 " + summary.benchmark_security_id : "",
      cashRepoCarveout ? "剔除债券 · 现金及逆回购 · 结息按实收" : "",
      reconstructedHistory ? "历史经济资产双账复原 · 债券策略已剔除" : "",
      provisionalReconstruction ? "连续暂定净值 · 未核验项保留 · 非最终清算" : "",
      "Asia/Shanghai"
    ].filter(Boolean).join(" · ");
    els.performanceFocus.dataset.status = calculationState.status;
    els.perfFocusDate.textContent = [activeAccountLabel(), selectedDate ? displayDate(selectedDate) : ""].filter(Boolean).join(" · ") || "等待选择交易日";
    els.perfCalculationStatus.textContent = calculationState.label;
    els.perfCalculationMeta.textContent = [
      notApplicable ? "只读检查" : (economic.persisted || officialPublished ? "已落库" : (numericOrNull(nav.close_economic_nav) !== null ? "只读 preview" : "尚未计算")),
      notApplicable ? "not_applicable" : (nav.status || ""),
      notApplicable ? "零资金、零持仓、零交易" : (navFlags.length ? navFlags.length + " 项质量标记" : "")
    ].filter(Boolean).join(" · ");
    els.perfOpenEconomicNav.textContent = formatNumber(nav.open_economic_nav);
    const openETFSettlementAsset = numericOrNull(valuation.open_etf_settlement_asset) || 0;
    els.perfOpenEconomicBreakdown.textContent = [
      "可见资金 " + formatNumber(valuation.open_visible_cash),
      "持仓 " + formatNumber(valuation.open_position_value),
      Math.abs(openETFSettlementAsset) > 0.000001 ? "ETF 待结算应收 " + formatSigned(openETFSettlementAsset) : ""
    ].filter(Boolean).join(" · ");
    if (cashRepoCarveout) els.perfOpenEconomicBreakdown.textContent = "现金及实际逆回购本金 · 独立历史口径";
    if (reconstructedHistory) els.perfOpenEconomicBreakdown.textContent = "承接上日经济资产 · 真实资本流单列";
    if (provisionalReconstruction) els.perfOpenEconomicBreakdown.textContent = "承接上日暂定经济资产 · 保留跨日未核验项";
    els.perfCloseEconomicNav.textContent = formatNumber(nav.close_economic_nav);
    const etfSettlementEstimate = numericOrNull(valuation.etf_settlement_estimate) || 0;
    els.perfCloseEconomicBreakdown.textContent = [
      "可见资金 " + formatNumber(valuation.close_visible_cash),
      "持仓 " + formatNumber(valuation.close_position_value),
      Math.abs(etfSettlementEstimate) > 0.000001 ? "ETF 待结算 " + formatSigned(etfSettlementEstimate) : ""
    ].filter(Boolean).join(" · ");
    if (cashRepoCarveout) els.perfCloseEconomicBreakdown.textContent = "现金及实际逆回购本金 · 不含债券策略";
    if (reconstructedHistory) els.perfCloseEconomicBreakdown.textContent = [
      "现金 " + formatNumber(valuation.close_visible_cash),
      "持仓 " + formatNumber(valuation.close_position_value),
      "逆回购 " + formatNumber(valuation.reverse_repo_principal),
      "券商其他 " + formatNumber(valuation.broker_reported_other_asset),
      "清算净权益 " + formatSigned(valuation.etf_settlement_actual_net_receivable)
    ].join(" · ");
    if (provisionalReconstruction) {
      const rebuilt = (nav.pnl_components || {}).reconstruction || {};
      els.perfCloseEconomicBreakdown.textContent = "原始资产 " + formatNumber(rebuilt.reported_close_preserved) + " · 待结收付按源日衔接";
    }
    els.perfCloseEconomicBreakdown.title = els.perfCloseEconomicBreakdown.textContent;
    els.perfAccountDayPnl.textContent = formatSigned(nav.account_day_pnl);
    els.perfAccountDayPnl.className = classForNumber(nav.account_day_pnl);
    const etfSettlementVariance = numericOrNull(etfSettlement.settlement_variance) || 0;
    els.perfPnlBreakdown.textContent = [
      "证券 " + formatSigned(securityPnL.pnl),
      Number(etfSettlement.receipt_count) > 0 ? "公募返款 " + formatSigned(etfSettlement.receipt_amount) : "",
      Math.abs(etfSettlementVariance) > 0.000001 ? "清算差额 " + formatSigned(etfSettlementVariance) : "",
      "未归因 " + formatSigned(unattributed.pnl)
    ].filter(Boolean).join(" · ");
    if (cashRepoCarveout) els.perfPnlBreakdown.textContent = "收付口径 · 债券资本转移不计收益";
    if (reconstructedHistory) els.perfPnlBreakdown.textContent = "经济资产变动扣除真实资本流 · 含跨日实收实付归属调整";
    if (provisionalReconstruction) els.perfPnlBreakdown.textContent = "连续暂定资产差额 · 逐证券收益归因未重建";
    els.perfAccountDailyReturn.textContent = formatPercent(nav.daily_return, cashRepoCarveout ? 4 : 2);
    els.perfAccountDailyReturn.className = classForNumber(nav.daily_return);
    els.perfReturnDenominator.textContent = "收益分母 " + formatNumber(nav.return_denominator);
    els.perfExternalFlow.textContent = formatSigned(cashFlows.external_net_flow);
    els.perfExternalFlow.className = classForNumber(cashFlows.external_net_flow);
    els.perfOperatingTurnover.textContent = formatNumber(turnover);
    els.perfActualFee.textContent = provisionalReconstruction ? (statementFee === null ? "未拆分" : formatNumber(statementFee)) : formatNumber(actualFee);
    if (els.perfActualFeeLabel) els.perfActualFeeLabel.textContent = provisionalReconstruction && statementFee !== null ? "交割单列示费用" : "实际交易费用";
    els.perfActualFee.title = provisionalReconstruction && statementFee !== null ? "按交割单列示日期汇总；已含在资产中，不重复扣费，不代表逐委托最终费用已关联" : "";
    els.perfQuantityBridge.textContent = costLedger.status
      ? formatInt(costSummary.securities) + " 证券 · " + formatInt(costSummary.quantity_breaks) + " 差异"
      : "--";
    els.perfFormulaVersion.textContent = nav.formula_version || economic.formula_version || "--";
    els.perfValuationSource.textContent = performanceValuationSourceLabel(valuation.price_source);
    els.perfCostSource.textContent = performanceCostSourceLabel(costLedger.opening_source);
    els.perfFeeCoverage.textContent = feeRequired > 0
      ? formatInt(feeCovered) + " / " + formatInt(feeRequired) + " 笔" + (securityPnL.fee_coverage_complete ? " · 完整" : " · 待补")
      : (securityPnL.fee_coverage_complete === true ? "无需费用 · 完整" : "--");
    if (provisionalReconstruction && statementFee !== null) els.perfFeeCoverage.textContent = "交割单汇总 · 逐委托关联待核";
    els.perfTotalReturn.textContent = formatPercent(summary.total_return);
    els.perfTotalReturn.className = classForNumber(summary.total_return);
    els.perfMaxDrawdown.textContent = formatPercent(summary.max_drawdown, cashRepoCarveout ? 4 : 2);
    els.perfMaxDrawdown.className = classForNumber(summary.max_drawdown);
    els.perfBenchmarkReturn.textContent = formatPercent(summary.benchmark_total_return);
    els.perfBenchmarkReturn.className = classForNumber(summary.benchmark_total_return);
    els.perfExcessReturn.textContent = formatPercent(summary.excess_total_return);
    els.perfExcessReturn.className = classForNumber(summary.excess_total_return);
    els.perfDailyDate.textContent = selectedDate ? displayDate(selectedDate) : "--";
    els.perfPositions.textContent = formatInt(daily.positions_count);
    els.perfPositionValue.textContent = formatNumber(valuation.close_position_value ?? daily.position_market_value);
    els.perfUnrealizedPnl.textContent = numericOrNull(costSummary.unrealized_pnl) !== null ? formatSigned(costSummary.unrealized_pnl) : "--";
    els.perfUnrealizedPnl.className = numericOrNull(costSummary.unrealized_pnl) !== null ? classForNumber(costSummary.unrealized_pnl) : "";
    els.perfFills.textContent = formatInt(tradingObservation.fills_count ?? daily.fills_count);
    els.perfTurnover.textContent = formatNumber(turnover);
    els.perfFee.textContent = els.perfActualFee.textContent;
    els.perfCapturedAt.textContent = "captured_at " + (daily.captured_at || "--");
    renderNAVReconciliation(reconciliation, nav);
    renderPerformanceContributions();
    renderPerformanceTradeQuality();
    renderPerformanceChart();
    renderPerformanceCashImpact();
    renderPerformanceQuality();
    setPerformanceTableView(state.performanceTableView);
    els.performanceStatus.title = state.performanceError || "";
    els.performanceStatus.textContent = state.performanceError
      ? "查询失败：" + state.performanceError
      : (noAuthoritativeDefault
        ? "已加载 · 暂无权威绩效数据"
        : (state.performanceLoaded
          ? (state.performanceDetailsLoading
            ? "曲线已加载 · 明细计算中..."
            : (state.performanceSeriesFallback ? "已加载 " + formatInt(series.length) + " 条 · 已回退最近权威日" : "已加载 " + formatInt(series.length) + " 条"))
          : "等待查询"));
    if (series.length === 0) {
      els.performanceSeriesBody.innerHTML = '<tr><td colspan="15"><div class="empty-state">' +
        (noAuthoritativeDefault ? "当前账户暂无可用的权威绩效序列" : "暂无 close 快照绩效序列") +
        '</div></td></tr>';
      return;
    }
    els.performanceSeriesBody.innerHTML = series.map((item) => `
      <tr>
        <td>${escapeHTML(displayDate(item.trade_date))}</td>
        <td class="num">${formatNumber(item.net_asset)}</td>
        <td class="num">${formatNumber(item.open_net_asset)}</td>
        <td class="num ${classForNumber(item.overnight_adjustment)}">${formatSigned(item.overnight_adjustment)}</td>
        <td class="num ${classForNumber(item.intraday_pnl)}">${formatSigned(item.intraday_pnl)}</td>
        <td class="num ${classForNumber(item.intraday_return)}">${formatPercent(item.intraday_return)}</td>
        <td class="num ${classForNumber(item.asset_change)}">${formatSigned(item.asset_change)}</td>
        <td class="num ${classForNumber(item.return_rate)}">${formatPercent(item.return_rate)}</td>
        <td class="num ${classForNumber(item.cumulative_return)}">${formatPercent(item.cumulative_return)}</td>
        <td class="num ${classForNumber(item.benchmark_cumulative_return)}">${formatPercent(item.benchmark_cumulative_return)}</td>
        <td class="num ${classForNumber(item.excess_cumulative_return)}">${formatPercent(item.excess_cumulative_return)}</td>
        <td class="num ${classForNumber(item.drawdown)}">${formatPercent(item.drawdown)}</td>
        <td class="num">${formatNumber(item.turnover)}</td>
        <td class="num">${formatNumber(item.fee_total)}</td>
        <td>${escapeHTML(shortDateTime(item.captured_at))}</td>
      </tr>
    `).join("");
  }

  async function reviewNAVReconciliation(action) {
    const item = state.performanceNAVReconciliation || {};
    const writeEnabled = Boolean(state.performanceSettings && state.performanceSettings.settings_write_enabled);
    if (!writeEnabled) {
      throw new Error("服务端未开启绩效复核写权限");
    }
    if (!state.activeAccount || !item.reconciliation_id) {
      throw new Error("当前交易日暂无可复核的 NAV 对账记录");
    }
    const operator = els.navReviewOperator.value.trim();
    const note = els.navReviewNote.value.trim();
    const force = els.navReviewForce.checked;
    if (!operator) {
      throw new Error("请输入复核人");
    }
    if (action === "block" && !note) {
      throw new Error("阻断操作需要填写复核说明");
    }
    const residual = Math.abs(Number(item.residual));
    const warningThreshold = Number(item.warning_threshold);
    const forceRequired = action === "confirm" && (
      item.status === "blocked" ||
      (Number.isFinite(residual) && Number.isFinite(warningThreshold) && warningThreshold > 0 && residual > warningThreshold)
    );
    if (forceRequired && !force) {
      throw new Error("残差超过警告阈值或记录已阻断，请完成复核后勾选强制确认");
    }
    const tradeDate = compactDate(item.trade_date);
    if (!tradeDate) {
      throw new Error("对账记录缺少有效交易日");
    }
    const confirmationText = action === "block"
      ? "确认阻断 " + displayDate(tradeDate) + " 的经济净值？"
      : (force
        ? "确认强制定稿 " + displayDate(tradeDate) + " 的经济净值？"
        : "确认定稿 " + displayDate(tradeDate) + " 的经济净值？");
    if (!window.confirm(confirmationText)) {
      return;
    }

    state.performanceReviewBusy = true;
    renderNAVReconciliation(item, (state.performanceEconomicNAV && state.performanceEconomicNAV.nav) || {});
    try {
      const accountID = encodeURIComponent(state.activeAccount);
      const data = await request(
        "/v1/accounts/" + accountID + "/performance/nav-reconciliations/" + action,
        {
          method: "POST",
          body: {
            trade_date: tradeDate,
            reconciliation_id: item.reconciliation_id,
            operator,
            note,
            force
          }
        }
      );
      const result = data.nav_reconciliation_review || {};
      state.performanceNAVReconciliation = result.reconciliation || item;
      state.performanceEconomicNAV = Object.assign({}, state.performanceEconomicNAV || {}, {
        nav: result.nav || ((state.performanceEconomicNAV && state.performanceEconomicNAV.nav) || {}),
        reconciliation: result.reconciliation || item,
        persisted: true
      });
      els.navReviewNote.value = "";
      els.navReviewForce.checked = false;
      pushLog("info", action === "confirm" ? "NAV 对账已确认" : "NAV 对账已阻断", tradeDate + " · " + operator);
      showToast(action === "confirm" ? "NAV 对账已确认并定稿" : "NAV 对账已阻断");
    } catch (err) {
      pushLog("error", "NAV 对账复核失败", err.message);
      throw err;
    } finally {
      state.performanceReviewBusy = false;
      renderPerformance();
    }
  }

  function ensurePerformanceSettingsDefaults() {
    const day = defaultQueryDate();
    for (const input of [
      els.repoTradeDateInput,
      els.feeRuleEffectiveFrom,
      els.cashTradeDateInput,
      els.navBaselineDateInput
    ]) {
      if (input && !input.value) {
        input.value = day;
      }
    }
    if (els.feeRuleName && !els.feeRuleName.value) {
      els.feeRuleName.value = "账户默认费率";
    }
  }

  async function loadPerformanceSettings() {
    ensurePerformanceSettingsDefaults();
    if (!state.activeAccount) {
      renderPerformanceSettings();
      return;
    }
    const accountID = encodeURIComponent(state.activeAccount);
    const repoTradeDate = compactDate(els.repoTradeDateInput.value || defaultQueryDate());
    els.performanceSettingsStatus.textContent = "查询中...";
    els.loadPerformanceSettingsButton.disabled = true;
    try {
      const settings = await request("/v1/performance/settings");
      state.performanceSettings = settings || {};
      setPerformanceWriteInputs();
      const queries = await Promise.allSettled([
        request("/v1/performance/fee-rules?account_id=" + accountID + "&limit=200"),
        request("/v1/accounts/" + accountID + "/cash-ledger?limit=200"),
        request("/v1/accounts/" + accountID + "/performance/baselines"),
        request("/v1/accounts/" + accountID + "/performance/reverse-repo/accruals?trade_date=" + encodeURIComponent(repoTradeDate))
      ]);
      const errors = [];
      if (queries[0].status === "fulfilled") {
        state.feeRules = Array.isArray(queries[0].value.rules) ? queries[0].value.rules : [];
      } else {
        state.feeRules = [];
        errors.push("费率 " + queries[0].reason.message);
      }
      if (queries[1].status === "fulfilled") {
        state.cashLedgerEntries = Array.isArray(queries[1].value.entries) ? queries[1].value.entries : [];
      } else {
        state.cashLedgerEntries = [];
        errors.push("流水 " + queries[1].reason.message);
      }
      if (queries[2].status === "fulfilled") {
        state.navBaselines = Array.isArray(queries[2].value.baselines) ? queries[2].value.baselines : [];
      } else {
        state.navBaselines = [];
        errors.push("日初 " + queries[2].reason.message);
      }
      if (queries[3].status === "fulfilled") {
        state.reverseRepo = {
          trade_date: displayDate(repoTradeDate),
          accruals: Array.isArray(queries[3].value.accruals) ? queries[3].value.accruals : []
        };
      } else {
        state.reverseRepo = { trade_date: displayDate(repoTradeDate), accruals: [] };
        errors.push("逆回购 " + queries[3].reason.message);
      }
      state.performanceSettingsLoaded = true;
      state.performanceSettingsError = errors.join("；");
      renderPerformanceSettings();
      if (errors.length === 0) {
        showToast("绩效设置已更新");
      }
    } catch (err) {
      state.performanceSettingsLoaded = false;
      state.performanceSettingsError = err.message;
      pushLog("error", "绩效设置查询失败", err.message);
      showToast("绩效设置查询失败：" + err.message, "error");
      renderPerformanceSettings();
    } finally {
      els.loadPerformanceSettingsButton.disabled = false;
      setPerformanceWriteInputs();
    }
  }

  function setPerformanceWriteInputs() {
    const enabled = Boolean(state.performanceSettings && state.performanceSettings.settings_write_enabled);
    for (const input of document.querySelectorAll("[data-write-input]")) {
      input.disabled = !enabled;
    }
  }

  function renderPerformanceSettings() {
    if (!els.performanceSettingsStatus) {
      return;
    }
    const settings = state.performanceSettings || {};
    const writeEnabled = Boolean(settings.settings_write_enabled);
    const repo = state.reverseRepo || {};
    const accruals = Array.isArray(repo.accruals) ? repo.accruals : [];
    els.performanceSettingsStatus.textContent = state.performanceSettingsError
      ? "部分失败：" + state.performanceSettingsError
      : (state.performanceSettingsLoaded ? "已加载 " + activeAccountLabel() : "等待读取设置");
    els.settingsFormulaVersion.textContent = settings.formula_version || "--";
    els.settingsWriteState.textContent = writeEnabled ? "已开放" : "只读";
    els.settingsWriteState.className = writeEnabled ? "up" : "down";
    els.settingsAutoTolerance.textContent = formatNumber(settings.auto_tolerance_cny, 2) + " / " + formatNumber(settings.auto_tolerance_bp, 2) + "bp";
    els.settingsWarningTolerance.textContent = formatNumber(settings.warning_tolerance_cny, 2) + " / " + formatNumber(settings.warning_tolerance_bp, 2) + "bp";
    els.repoPrincipal.textContent = formatNumber(repo.principal || sumBy(accruals, "principal"));
    els.repoNetInterest.textContent = formatNumber(repo.net_interest || sumBy(accruals, "net_interest"));
    els.repoNetInterest.className = classForNumber(repo.net_interest || sumBy(accruals, "net_interest"));
    setPerformanceWriteInputs();
    renderFeeRules();
    renderCashLedgerEntries();
    renderNavBaselines();
    renderReverseRepoAccruals();
  }

  function renderFeeRules() {
    els.feeRuleStatus.textContent = formatInt(state.feeRules.length) + " 条";
    if (state.feeRules.length === 0) {
      els.feeRulesBody.innerHTML = '<tr><td colspan="5"><div class="empty-state">暂无费率规则</div></td></tr>';
      return;
    }
    els.feeRulesBody.innerHTML = state.feeRules.map((rule) => `
      <tr>
        <td><span class="row-title"><strong>${escapeHTML(rule.name || rule.rule_id || "--")}</strong><span>${escapeHTML(rule.rule_id || "--")}</span></span></td>
        <td><span class="status-badge ${escapeHTML(rule.status || "draft")}">${escapeHTML(rule.status || "--")}</span></td>
        <td>${escapeHTML(rule.business_type || "*")} / ${escapeHTML(rule.trade_side || "*")}</td>
        <td class="num">${formatRate(rule.commission_rate)}<br><span class="muted">${formatRate(rule.repo_fee_rate)}</span></td>
        <td>${escapeHTML(displayDate(rule.effective_from))}<br><span class="muted">${escapeHTML(rule.effective_to ? displayDate(rule.effective_to) : "open")}</span></td>
      </tr>
    `).join("");
  }

  function renderCashLedgerEntries() {
    els.cashLedgerStatus.textContent = formatInt(state.cashLedgerEntries.length) + " 条";
    if (state.cashLedgerEntries.length === 0) {
      els.cashLedgerBody.innerHTML = '<tr><td colspan="6"><div class="empty-state">暂无手工资金流水</div></td></tr>';
      return;
    }
    const writeEnabled = Boolean(state.performanceSettings && state.performanceSettings.settings_write_enabled);
    els.cashLedgerBody.innerHTML = state.cashLedgerEntries.map((entry) => {
      const canConfirm = writeEnabled && entry.status === "draft";
      const canVoid = writeEnabled && entry.status !== "voided";
      const actions = [
        canConfirm ? '<button type="button" class="row-action" data-cash-confirm="' + escapeHTML(entry.entry_id) + '">确认</button>' : "",
        canVoid ? '<button type="button" class="row-action" data-cash-void="' + escapeHTML(entry.entry_id) + '">作废</button>' : ""
      ].filter(Boolean).join(" ");
      return `
        <tr>
          <td><span class="row-title"><strong>${escapeHTML(entry.entry_id || "--")}</strong><span>${escapeHTML(entry.cash_bucket || "--")}</span></span></td>
          <td>${escapeHTML(displayDate(entry.trade_date))}</td>
          <td>${escapeHTML(entry.ledger_type || "--")}<br><span class="muted">${escapeHTML(entry.flow_class || "--")}</span></td>
          <td class="num ${classForNumber(entry.amount)}">${formatSigned(entry.amount)}</td>
          <td><span class="status-badge ${escapeHTML(entry.status || "draft")}">${escapeHTML(entry.status || "--")}</span><br>${actions}</td>
          <td>${escapeHTML(entry.description || "--")}</td>
        </tr>`;
    }).join("");
  }

  function renderNavBaselines() {
    els.navBaselineStatus.textContent = formatInt(state.navBaselines.length) + " 条";
    if (state.navBaselines.length === 0) {
      els.navBaselinesBody.innerHTML = '<tr><td colspan="5"><div class="empty-state">暂无日初经济净值</div></td></tr>';
      return;
    }
    els.navBaselinesBody.innerHTML = state.navBaselines.map((baseline) => `
      <tr>
        <td>${escapeHTML(displayDate(baseline.effective_date))}</td>
        <td class="num">${formatNumber(baseline.initial_economic_nav)}</td>
        <td><span class="status-badge ${escapeHTML(baseline.status || "confirmed")}">${escapeHTML(baseline.status || "--")}</span></td>
        <td>${escapeHTML(baseline.source || "--")}</td>
        <td>${escapeHTML(baseline.description || "--")}</td>
      </tr>
    `).join("");
  }

  function renderReverseRepoAccruals() {
    const repo = state.reverseRepo || {};
    const accruals = Array.isArray(repo.accruals) ? repo.accruals : [];
    els.repoStatus.textContent = [
      repo.trade_date ? displayDate(repo.trade_date) : displayDate(els.repoTradeDateInput.value),
      repo.actual_occupation_days ? "占款 " + repo.actual_occupation_days + " 天" : "",
      repo.persisted ? "已落库" : ""
    ].filter(Boolean).join(" · ") || "--";
    if (accruals.length === 0) {
      els.reverseRepoBody.innerHTML = '<tr><td colspan="8"><div class="empty-state">暂无逆回购估算</div></td></tr>';
      return;
    }
    els.reverseRepoBody.innerHTML = accruals.map((item) => `
      <tr>
        <td><span class="row-title"><strong>${escapeHTML(item.gateway_order_id || "--")}</strong><span>${escapeHTML(item.security_id || "204001.SH")}</span></span></td>
        <td class="num">${formatNumber(item.principal)}</td>
        <td class="num">${formatNumber(item.weighted_rate_pct, 4)}%</td>
        <td>${escapeHTML(item.first_settlement_date || "--")}<br><span class="muted">${escapeHTML(item.maturity_settlement_date || "--")} · ${formatInt(item.actual_occupation_days)}天</span></td>
        <td class="num">${formatNumber(item.gross_interest)}</td>
        <td class="num">${formatNumber(item.effective_fee)}<br><span class="muted">${escapeHTML(item.fee_source || "--")}</span></td>
        <td class="num ${classForNumber(item.net_interest)}">${formatSigned(item.net_interest)}</td>
        <td>${escapeHTML((item.quality_flags || []).join(", ") || "ok")}</td>
      </tr>
    `).join("");
  }

  async function createFeeRule(event) {
    event.preventDefault();
    if (!state.activeAccount) {
      return;
    }
    const body = {
      account_id: state.activeAccount,
      name: valueOf(els.feeRuleName),
      status: valueOf(els.feeRuleStatusInput) || "active",
      market: "*",
      instrument_type: "*",
      business_type: valueOf(els.feeRuleBusinessType) || "*",
      trade_side: valueOf(els.feeRuleTradeSide) || "*",
      commission_rate: numericValue(els.feeRuleCommissionRate),
      minimum_commission: numericValue(els.feeRuleMinimumCommission),
      stamp_duty_rate: numericValue(els.feeRuleStampDutyRate),
      transfer_fee_rate: numericValue(els.feeRuleTransferFeeRate),
      repo_fee_rate: numericValue(els.feeRuleRepoFeeRate),
      estimated_friction_rate: numericValue(els.feeRuleFrictionRate),
      effective_from: compactDate(valueOf(els.feeRuleEffectiveFrom)) || defaultQueryDate(),
      created_by: "web-terminal"
    };
    await request("/v1/performance/fee-rules", { method: "POST", body });
    showToast("费率规则已新增");
    await loadPerformanceSettings();
  }

  async function createCashLedgerEntry(event) {
    event.preventDefault();
    if (!state.activeAccount) {
      return;
    }
    const accountID = encodeURIComponent(state.activeAccount);
    const body = {
      trade_date: compactDate(valueOf(els.cashTradeDateInput)) || defaultQueryDate(),
      ledger_type: valueOf(els.cashLedgerTypeInput) || "adjustment",
      flow_class: valueOf(els.cashFlowClassInput) || "external",
      currency: "CNY",
      amount: numericValue(els.cashAmountInput),
      cash_bucket: valueOf(els.cashBucketInput) || "unknown",
      status: "draft",
      description: valueOf(els.cashDescriptionInput),
      source: "manual",
      created_by: "web-terminal"
    };
    await request("/v1/accounts/" + accountID + "/cash-ledger", { method: "POST", body });
    showToast("资金流水已新增");
    await loadPerformanceSettings();
  }

  async function createNavBaseline(event) {
    event.preventDefault();
    if (!state.activeAccount) {
      return;
    }
    const accountID = encodeURIComponent(state.activeAccount);
    const body = {
      effective_date: compactDate(valueOf(els.navBaselineDateInput)) || defaultQueryDate(),
      initial_economic_nav: numericValue(els.navBaselineValueInput),
      status: "confirmed",
      source: "manual",
      description: valueOf(els.navBaselineDescriptionInput),
      created_by: "web-terminal"
    };
    await request("/v1/accounts/" + accountID + "/performance/baselines", { method: "POST", body });
    showToast("日初经济净值已新增");
    await loadPerformanceSettings();
  }

  async function calculateReverseRepo(persist) {
    if (!state.activeAccount) {
      return;
    }
    const accountID = encodeURIComponent(state.activeAccount);
    const tradeDate = compactDate(valueOf(els.repoTradeDateInput)) || defaultQueryDate();
    const path = "/v1/accounts/" + accountID + "/performance/reverse-repo" + (persist ? "/rebuild" : "") + "?trade_date=" + encodeURIComponent(tradeDate);
    els.repoStatus.textContent = persist ? "落库中..." : "估算中...";
    const data = await request(path, { method: persist ? "POST" : "GET" });
    state.reverseRepo = data.reverse_repo || null;
    renderPerformanceSettings();
    showToast(persist ? "逆回购估算已落库" : "逆回购估算已更新");
  }

  async function transitionCashLedger(entryID, action) {
    if (!state.activeAccount || !entryID) {
      return;
    }
    const accountID = encodeURIComponent(state.activeAccount);
    await request("/v1/accounts/" + accountID + "/cash-ledger/" + encodeURIComponent(entryID) + "/" + action, {
      method: "POST",
      body: { operator: "web-terminal" }
    });
    showToast(action === "confirm" ? "流水已确认" : "流水已作废");
    await loadPerformanceSettings();
  }

  function valueOf(input) {
    return input ? String(input.value || "").trim() : "";
  }

  function numericValue(input) {
    const number = Number(valueOf(input));
    return Number.isFinite(number) ? number : 0;
  }

  function formatRate(value) {
    const number = Number(value);
    if (!Number.isFinite(number)) {
      return "--";
    }
    return formatPercent(number, 4);
  }

  function sumBy(rows, key) {
    return (rows || []).reduce((total, row) => total + (Number(row && row[key]) || 0), 0);
  }

  async function loadBars() {
    ensurePerformanceDefaults();
    const securityID = normalizeSecurityID(els.barSecurityInput.value || currentSecurityID());
    const tradeDate = compactDate(els.barTradeDateInput.value || els.perfDateTo.value);
    if (!securityID || !tradeDate) {
      throw new Error("请输入 bars 标的和交易日");
    }
    return loadBarsFor({
      securityID,
      tradeDate,
      frequency: els.barFrequencyInput.value || "1m",
      adjustment: els.barAdjustmentInput.value || "none",
      startTime: String(els.barStartTimeInput.value || "").trim(),
      endTime: String(els.barEndTimeInput.value || "").trim(),
      source: "performance",
      silent: false
    });
  }

  async function loadTradeChartBars(options = {}) {
    ensureChartDefaults();
    const securityID = normalizeSecurityID(options.securityID || currentSecurityID());
    const tradeDate = compactDate(options.tradeDate || currentChartTradeDate());
    if (!securityID || !tradeDate) {
      throw new Error("请输入 K 线标的和交易日");
    }
    return loadBarsFor({
      securityID,
      tradeDate,
      frequency: "1m",
      adjustment: "none",
      startTime: "09:30:00",
      endTime: "15:00:00",
      source: "trade",
      silent: options.silent !== false,
      auto: Boolean(options.auto)
    });
  }

  async function loadBarsFor(options) {
    const seq = ++state.barsSeq;
    const securityID = normalizeSecurityID(options.securityID || currentSecurityID());
    const tradeDate = compactDate(options.tradeDate || defaultQueryDate());
    if (!securityID || !tradeDate) {
      throw new Error("请输入 bars 标的和交易日");
    }
    const futures = isFuturesSecurityID(securityID);
    const query = new URLSearchParams({
      security_id: securityID,
      trade_date: tradeDate,
      frequency: options.frequency || "1m",
      adjustment: options.adjustment || "none",
      limit: "300"
    });
    if (futures) {
      query.set("series_type", "contract");
      query.set("data_scope", syncFuturesBarsScope(securityID));
      query.set("format", "json");
      query.set("limit", "1000");
    }
    if (!futures && options.startTime) {
      query.set("start_time", options.startTime);
    }
    if (!futures && options.endTime) {
      query.set("end_time", options.endTime);
    }
    if (options.source === "performance") {
      els.barsStatus.textContent = "查询中...";
      els.loadBarsButton.disabled = true;
    } else if (els.minuteChartStatus && !options.auto) {
      els.minuteChartStatus.textContent = securityID + " · K线查询中...";
    }
    try {
      const path = futures ? "/v1/meridian/futures/bars?" : "/v1/meridian/market/bars?";
      const data = await request(path + query.toString());
      if (seq !== state.barsSeq || (options.source === "trade" && securityID !== currentSecurityID())) return;
      if (data.error) {
        throw new Error(data.error.message || data.error.code || "Meridian bars error");
      }
      const rows = Array.isArray(data.data) ? data.data.slice() : [];
      let cursor = futures && data.meta && data.meta.next_cursor;
      const cursors = new Set();
      while (cursor) {
        if (cursors.size >= 20 || cursors.has(cursor)) throw new Error("期货分钟线分页异常，未显示部分结果");
        cursors.add(cursor);
        query.set("cursor", cursor);
        const page = await request(path + query.toString());
        if (seq !== state.barsSeq || (options.source === "trade" && securityID !== currentSecurityID())) return;
        if (page.error) throw new Error(page.error.message || "Meridian bars error");
        rows.push(...(page.data || []));
        cursor = page.meta && page.meta.next_cursor;
      }
      state.barsError = "";
      state.barsErrorDetail = "";
      state.barsRows = rows;
      state.barsMeta = data.meta || null;
      state.barsLoaded = true;
      const effectiveTradeDate = effectiveBarsTradeDate(tradeDate);
      state.barsSecurityID = securityID;
      state.barsTradeDate = effectiveTradeDate;
      const adopted = futures ? {} : maybeAdoptMarketDefaultDate(effectiveTradeDate, "bars", tradeDate);
      syncBarsInputs(securityID, effectiveTradeDate);
      if (adopted.ledgerChanged && state.initialized && state.activeAccount) {
        resetLedgerPages();
        resetPositionStats();
        loadAccountData().catch((err) => pushLog("warn", "交易日默认值刷新失败", err.message));
      }
      try {
        if (futures) {
          state.chartOrders = [];
          state.chartFills = [];
        } else {
          await loadChartMarkers(securityID, effectiveTradeDate);
        }
      } catch (markerErr) {
        state.chartOrders = [];
        state.chartFills = [];
        pushLog("warn", "图表买卖点读取失败", markerErr.message);
      }
      if (seq !== state.barsSeq || (options.source === "trade" && securityID !== currentSecurityID())) return;
      renderBars();
      if (!options.silent) {
        showToast("Bars 数据已更新");
      }
    } catch (err) {
      if (seq !== state.barsSeq || (options.source === "trade" && securityID !== currentSecurityID())) return;
      state.barsLoaded = false;
      state.barsRows = [];
      state.chartOrders = [];
      state.chartFills = [];
      state.barsError = futures ? futuresBarsErrorMessage(err, securityID) : marketErrorMessage(err);
      state.barsErrorDetail = marketErrorMessage(err);
      state.barsSecurityID = securityID;
      state.barsTradeDate = tradeDate;
      pushLog("warn", "Bars 查询失败", securityID + " " + err.message);
      if (!options.silent) {
        showToast("Bars 查询失败：" + err.message, "error");
      }
      renderBars();
    } finally {
      if (options.source === "performance") {
        els.loadBarsButton.disabled = false;
      }
    }
  }

  function renderBars() {
    if (!els.barsBody) {
      return;
    }
    const rows = state.barsRows || [];
    const meta = state.barsMeta || {};
    const latest = rows[rows.length - 1] || {};
    els.barsStatus.textContent = state.barsError ? "查询失败：" + state.barsError : (meta.schema_version || latest.schema_version || "market_bar.v1");
    els.barClose.textContent = formatPrice(latest.close, latest);
    els.barVolume.textContent = formatInt(latest.volume);
    els.barCount.textContent = formatInt(meta.count ?? rows.length);
    els.barTime.textContent = latest.datetime ? shortDateTime(latest.datetime) : "--";
    if (rows.length === 0) {
      els.barsBody.innerHTML = '<tr><td colspan="6"><div class="empty-state">暂无 Meridian bars 数据</div></td></tr>';
      renderMinuteChart();
      return;
    }
    els.barsBody.innerHTML = rows.map((row) => `
      <tr>
        <td>${escapeHTML(shortDateTime(row.datetime || row.trade_date))}</td>
        <td class="num">${formatPrice(row.open, row)}</td>
        <td class="num">${formatPrice(row.high, row)}</td>
        <td class="num">${formatPrice(row.low, row)}</td>
        <td class="num">${formatPrice(row.close, row)}</td>
        <td class="num">${formatInt(row.volume)}</td>
      </tr>
    `).join("");
    renderMinuteChart();
  }

  function effectiveBarsTradeDate(fallback) {
    const rows = state.barsRows || [];
    const meta = state.barsMeta || {};
    const rowDate = rows.length > 0 ? compactDateLoose(rows[0].trade_date || rows[0].datetime) : "";
    return rowDate || compactDateLoose(meta.trade_date) || compactDateLoose(fallback);
  }

  async function loadChartMarkers(securityID, tradeDate) {
    if (!state.activeAccount || !securityID || !tradeDate || isFuturesSecurityID(securityID)) {
      state.chartOrders = [];
      state.chartFills = [];
      return;
    }
    const parsed = splitSecurityID(securityID);
    const [orders, fills] = await Promise.all([
      fetchChartLedger("/v1/history/orders", "orders", parsed, tradeDate),
      fetchChartLedger("/v1/history/fills", "fills", parsed, tradeDate)
    ]);
    state.chartOrders = orders;
    state.chartFills = fills;
  }

  async function fetchChartLedger(path, key, parsed, tradeDate) {
    const rows = [];
    let cursor = "";
    for (let page = 0; page < 6; page += 1) {
      const params = new URLSearchParams({
        account_id: state.activeAccount,
        trade_date: tradeDate,
        symbol: parsed.symbol,
        exchange: parsed.exchange,
        limit: "500"
      });
      if (cursor) {
        params.set("cursor", cursor);
      }
      const data = await request(path + "?" + params.toString());
      rows.push(...(Array.isArray(data[key]) ? data[key] : []));
      cursor = data.next_cursor || "";
      if (!cursor) {
        break;
      }
    }
    return rows;
  }

  function renderMinuteChart() {
    if (!els.minuteChart || !els.minuteChartStatus) {
      return;
    }
    if (state.activeView !== "trade") {
      return;
    }
    const rows = state.barsRows || [];
    els.minuteChartEmpty.hidden = rows.length > 0;
    els.minuteChartEmpty.textContent = state.barsError || "暂无分钟线";
    const chart = ensureMinuteChart();
    if (!chart) {
      return;
    }
    if (rows.length === 0) {
      chart.clear();
      els.minuteChartStatus.textContent = state.barsError ? "分钟线：" + state.barsError : "暂无分钟线";
      els.minuteChartStatus.title = state.barsErrorDetail || els.minuteChartStatus.textContent;
      return;
    }
    const chartRows = rows.slice().sort(compareBarRows);
    const labels = chartRows.map(barChartLabel);
    const candles = chartRows.map(candleValues);
    const volumes = chartRows.map((row) => ({
      value: row.volume == null ? null : numericOrNull(row.volume),
      itemStyle: { color: isUpBar(row) ? "rgba(242,54,69,0.48)" : "rgba(8,153,129,0.48)" }
    }));
    const markers = chartMarkers(labels, chartRows);
    const latest = chartRows[chartRows.length - 1] || {};
    const tradeDate = effectiveBarsTradeDate(state.barsTradeDate || currentChartTradeDate());
    const securityID = normalizeSecurityID(state.barsSecurityID || currentSecurityID());
    els.minuteChartStatus.textContent = [
      securityID,
      displayDate(tradeDate),
      rows.length + " 条",
      isFuturesSecurityID(securityID) ? futuresBarsReadLabel(state.barsMeta || {}) : "",
      "买 " + markers.buy.length,
      "卖 " + markers.sell.length
    ].filter(Boolean).join(" · ");
    els.minuteChartStatus.title = els.minuteChartStatus.textContent;
    chart.setOption({
      animation: false,
      color: ["#f23645", "#089981", "#787b86"],
      textStyle: { color: "#9ca0aa" },
      grid: [
        { left: 58, right: 18, top: 28, height: "58%" },
        { left: 58, right: 18, bottom: 36, height: "18%" }
      ],
      tooltip: {
        trigger: "axis",
        backgroundColor: "rgba(17,21,30,0.96)",
        borderColor: "#363a45",
        borderWidth: 1,
        textStyle: { color: "#d1d4dc", fontSize: 11 },
        axisPointer: {
          type: "cross",
          lineStyle: { color: "#596170", width: 1, opacity: 0.72 },
          crossStyle: { color: "#596170", width: 1, opacity: 0.72 },
          label: {
            backgroundColor: "#2a2e39",
            borderColor: "#4b5160",
            color: "#c5c8d0"
          }
        },
        formatter: (params) => minuteTooltip(params, chartRows)
      },
      legend: {
        top: 0,
        right: 8,
        itemWidth: 12,
        itemHeight: 8,
        textStyle: { color: "#787b86", fontSize: 11 },
        data: ["K线", "成交量", "买点", "卖点"]
      },
      axisPointer: {
        link: [{ xAxisIndex: [0, 1] }],
        lineStyle: { color: "#596170", opacity: 0.72 },
        label: {
          backgroundColor: "#2a2e39",
          borderColor: "#4b5160",
          color: "#c5c8d0"
        }
      },
      xAxis: [
        {
          type: "category",
          data: labels,
          boundaryGap: true,
          axisLabel: { color: "#6f7480", fontSize: 11 },
          axisTick: { lineStyle: { color: "#3a3f4a" } },
          axisLine: { lineStyle: { color: "#3a3f4a" } }
        },
        {
          type: "category",
          gridIndex: 1,
          data: labels,
          boundaryGap: true,
          axisLabel: { show: false },
          axisTick: { show: false },
          axisLine: { lineStyle: { color: "#3a3f4a" } }
        }
      ],
      yAxis: [
        {
          type: "value",
          scale: true,
          axisLabel: { color: "#6f7480", fontSize: 11, formatter: (value) => formatPrice(value, latest) },
          axisLine: { show: false },
          axisTick: { show: false },
          splitLine: { lineStyle: { color: "#2b303b", width: 1, opacity: 0.82 } }
        },
        {
          type: "value",
          gridIndex: 1,
          scale: true,
          axisLabel: { color: "#666b76", fontSize: 10, formatter: formatCompactVolume },
          axisLine: { show: false },
          axisTick: { show: false },
          splitNumber: 2,
          splitLine: { lineStyle: { color: "#282d37", width: 1, opacity: 0.72 } }
        }
      ],
      dataZoom: [
        { type: "inside", xAxisIndex: [0, 1], throttle: 60 },
        {
          type: "slider",
          xAxisIndex: [0, 1],
          height: 18,
          bottom: 8,
          borderColor: "#363a45",
          backgroundColor: "#181c26",
          fillerColor: "rgba(41,98,255,0.12)",
          handleStyle: { color: "#4b5160", borderColor: "#667085" },
          moveHandleStyle: { color: "#4b5160", opacity: 0.8 },
          dataBackground: {
            lineStyle: { color: "#414754", opacity: 0.65 },
            areaStyle: { color: "#242832", opacity: 0.5 }
          },
          selectedDataBackground: {
            lineStyle: { color: "#65718a", opacity: 0.75 },
            areaStyle: { color: "#33415f", opacity: 0.38 }
          },
          textStyle: { color: "#666b76" }
        }
      ],
      series: [
        {
          name: "K线",
          type: "candlestick",
          data: candles,
          itemStyle: {
            color: "#f23645",
            color0: "#089981",
            borderColor: "#f23645",
            borderColor0: "#089981"
          }
        },
        {
          name: "成交量",
          type: "bar",
          xAxisIndex: 1,
          yAxisIndex: 1,
          data: volumes,
          barMaxWidth: 8
        },
        {
          name: "买点",
          type: "scatter",
          xAxisIndex: 0,
          yAxisIndex: 0,
          data: markers.buy,
          symbol: "triangle",
          symbolSize: 12,
          itemStyle: { color: "#f23645", borderColor: "#151923", borderWidth: 1 }
        },
        {
          name: "卖点",
          type: "scatter",
          xAxisIndex: 0,
          yAxisIndex: 0,
          data: markers.sell,
          symbol: "triangle",
          symbolRotate: 180,
          symbolSize: 12,
          itemStyle: { color: "#089981", borderColor: "#151923", borderWidth: 1 }
        }
      ]
    }, true);
  }

  function ensureMinuteChart() {
    if (!window.echarts) {
      els.minuteChartStatus.textContent = "ECharts 未加载";
      return null;
    }
    if (!state.minuteChart) {
      state.minuteChart = window.echarts.init(els.minuteChart, null, { renderer: "canvas" });
    }
    return state.minuteChart;
  }

  function resizeMinuteChart() {
    if (state.minuteChart) {
      state.minuteChart.resize();
    }
  }

  function chartMarkers(labels, chartRows) {
    const fillOrderIDs = new Set();
    const buy = [];
    const sell = [];
    const rowsByLabel = new Map((chartRows || []).map((row) => [minuteLabel(row.datetime || row.trade_date), row]));
    const appendMarker = (item, label, price, meta) => {
      if (!label) {
        return;
      }
      const snapped = nearestChartLabel(label, labels);
      if (!snapped) {
        return;
      }
      const markerRow = rowsByLabel.get(snapped) || {};
      const markerPrice = markerPlotPrice(item, price, markerRow);
      if (!Number.isFinite(markerPrice) || markerPrice <= 0) {
        return;
      }
      const marker = {
        value: [snapped, markerPrice],
        meta: {
          ...meta,
          price: markerPrice,
          price_note: isCreateRedeemSide(item) ? "K线收盘" : ""
        }
      };
      const kind = sideKind(item);
      if (kind === "sell" || kind === "redeem") {
        sell.push(marker);
      } else {
        buy.push(marker);
      }
    };

    for (const fill of state.chartFills || []) {
      const id = fill.gateway_order_id || "";
      if (id) {
        fillOrderIDs.add(id);
      }
      appendMarker(fill, minuteLabel(fill.matched_at), Number(fill.price), {
        kind: sideText(fill) + "成交",
        id: fill.fill_id || id,
        qty: fill.qty,
        price: fill.price,
        status: "filled"
      });
    }
    for (const order of state.chartOrders || []) {
      const id = order.gateway_order_id || order.client_order_id || "";
      if (id && fillOrderIDs.has(id)) {
        continue;
      }
      appendMarker(order, minuteLabel(order.created_at || order.inserted_at || order.accepted_at || order.last_updated_at), Number(order.limit_price), {
        kind: sideText(order) + "委托",
        id,
        qty: order.order_qty,
        price: order.limit_price,
        status: orderStatusText(order)
      });
    }
    return { buy, sell };
  }

  function markerPlotPrice(item, fallbackPrice, row) {
    if (isCreateRedeemSide(item)) {
      return numericOrNull(row && row.close);
    }
    return Number(fallbackPrice);
  }

  function isCreateRedeemSide(item) {
    const side = sideCode(item);
    return side === "P" || side === "R";
  }

  function minuteTooltip(params, rows) {
    const items = Array.isArray(params) ? params : [params];
    const label = items[0] && items[0].axisValueLabel ? items[0].axisValueLabel : "";
    const rowIndex = rows.findIndex((row) => barChartLabel(row) === label);
    const row = rowIndex >= 0 ? rows[rowIndex] : {};
    const priceItem = row && row.instrument_type ? row : (rows[0] || {});
    const lines = [
      escapeHTML(label),
      "开 " + escapeHTML(formatPrice(row.open, row)) + " / 收 " + escapeHTML(formatPrice(row.close, row)),
      "高 " + escapeHTML(formatPrice(row.high, row)) + " / 低 " + escapeHTML(formatPrice(row.low, row)),
      "量 " + escapeHTML(formatInt(row.volume))
    ];
    for (const item of items) {
      const meta = item && item.data && item.data.meta;
      if (!meta) {
        continue;
      }
      lines.push([
        escapeHTML(meta.kind || item.seriesName),
        escapeHTML(meta.id || ""),
        escapeHTML(meta.status || ""),
        "价 " + escapeHTML(formatPrice(meta.price, priceItem)) + (meta.price_note ? " (" + escapeHTML(meta.price_note) + ")" : ""),
        "量 " + escapeHTML(formatInt(meta.qty))
      ].filter(Boolean).join(" · "));
    }
    return lines.join("<br>");
  }

  function numericOrNull(value) {
    const number = Number(value);
    return Number.isFinite(number) ? number : null;
  }

  function numericOrFallback(value, fallback) {
    const number = Number(value);
    return Number.isFinite(number) ? number : fallback;
  }

  function candleValues(row) {
    const close = numericOrNull(row.close);
    return [
      numericOrFallback(row.open, close),
      close,
      numericOrFallback(row.low, close),
      numericOrFallback(row.high, close)
    ];
  }

  function isUpBar(row) {
    const open = Number(row.open);
    const close = Number(row.close);
    if (!Number.isFinite(open) || !Number.isFinite(close)) {
      return true;
    }
    return close >= open;
  }

  function formatCompactVolume(value) {
    const number = Number(value);
    if (!Number.isFinite(number)) {
      return "--";
    }
    if (Math.abs(number) >= 100000000) {
      return (number / 100000000).toFixed(1) + "亿";
    }
    if (Math.abs(number) >= 10000) {
      return (number / 10000).toFixed(1) + "万";
    }
    return String(Math.round(number));
  }

  function compareBarRows(left, right) {
    return barRowTimeValue(left) - barRowTimeValue(right);
  }

  function barChartLabel(row) {
    const value = row.datetime || row.trade_date;
    return isFuturesSecurityID(row.security_id || state.barsSecurityID)
      ? shortDateTime(value).slice(5, 16) : minuteLabel(value);
  }

  function barRowTimeValue(row) {
    const raw = row && (row.datetime || row.trade_date);
    const parsed = raw ? Date.parse(raw) : NaN;
    if (Number.isFinite(parsed)) {
      return parsed;
    }
    const minutes = minutesOfDay(minuteLabel(raw));
    return Number.isFinite(minutes) ? minutes : 0;
  }

  function minuteLabel(value) {
    if (!value) {
      return "";
    }
    if (typeof value === "number") {
      const timestamp = value > 1000000000000 ? value : value * 1000;
      return new Date(timestamp).toLocaleTimeString("zh-CN", {
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
        timeZone: "Asia/Shanghai"
      });
    }
    const text = String(value);
    const match = text.match(/(\d{2}):(\d{2})(?::\d{2})?/);
    if (match) {
      return match[1] + ":" + match[2];
    }
    return "";
  }

  function nearestChartLabel(label, labels) {
    if (labels.includes(label)) {
      return label;
    }
    const target = minutesOfDay(label);
    if (!Number.isFinite(target)) {
      return "";
    }
    let best = "";
    let bestDistance = Infinity;
    for (const candidate of labels) {
      const value = minutesOfDay(candidate);
      const distance = Math.abs(value - target);
      if (distance < bestDistance) {
        best = candidate;
        bestDistance = distance;
      }
    }
    return bestDistance <= 8 ? best : "";
  }

  function minutesOfDay(label) {
    const match = String(label || "").match(/^(\d{2}):(\d{2})$/);
    if (!match) {
      return NaN;
    }
    return Number(match[1]) * 60 + Number(match[2]);
  }

  function compactDateLoose(value) {
    const compact = compactDate(value);
    if (compact) {
      return compact;
    }
    const text = String(value || "");
    const isoMatch = text.match(/(\d{4})[-/]?(\d{2})[-/]?(\d{2})/);
    if (isoMatch) {
      return isoMatch[1] + isoMatch[2] + isoMatch[3];
    }
    return "";
  }

  function shortDateTime(value) {
    if (!value) {
      return "--";
    }
    const text = String(value);
    if (/^\d{8}$/.test(text)) {
      return displayDate(text);
    }
    return text.replace("T", " ").replace(/\.\d+/, "").replace(/([+-]\d{2}:\d{2}|Z)$/, "");
  }

  function renderQuote() {
    const snapshot = state.marketSnapshot || {};
    const securityID = snapshot.security_id || currentSecurityID() || "--";
    const last = snapshot.last == null ? NaN : Number(snapshot.last);
    const reference = isFuturesSecurityID(securityID) ? snapshot.pre_settlement : snapshot.pre_close;
    const preClose = reference == null ? NaN : Number(reference);
    const change = Number.isFinite(last) && Number.isFinite(preClose) ? last - preClose : NaN;
    const pct = Number.isFinite(change) && preClose !== 0 ? change / preClose * 100 : NaN;
    els.quoteSymbol.textContent = securityID;
    const instrument = instrumentForSecurityID(securityID);
    els.quoteName.textContent = instrument && instrument.name || (isFuturesSecurityID(securityID) ? futuresDisplayName(snapshot) : snapshot.instrument_type || "--");
    els.quoteSource.textContent = [
      snapshot.product_id || snapshot.market_level,
      snapshot.data_scope,
      snapshot.trading_day || snapshot.trade_date,
      snapshot.source_dataset || snapshot.source
    ].filter(Boolean).join(" · ") || "Meridian";
    if (isFuturesSecurityID(securityID)) {
      const stale = state.marketMeta && state.marketMeta.stale_data;
      els.quoteSource.textContent = ["Meridian CTP", snapshot.trading_day, state.marketError || (stale ? "陈旧快照 · 非实时" : "")].filter(Boolean).join(" · ");
    }
    if (els.footerMarket) {
      els.footerMarket.textContent = isFuturesSecurityID(securityID) ? splitSecurityID(securityID).exchange + " 期货 · 行情观察" : futuresOnly ? "期货 TEST" : "上海 / 深圳 A 股";
    }
    const priceItem = { ...snapshot, security_id: securityID };
    applyPriceInputPrecision(priceItem);
    els.quoteLast.textContent = formatPrice(snapshot.last, priceItem);
    els.quoteChange.textContent = Number.isFinite(change) && Number.isFinite(pct)
      ? formatSignedPrice(change, snapshot) + " / " + formatSigned(pct) + "%"
      : "-- / --";
    els.quotePrice.classList.toggle("down", change < 0);
    els.quotePrice.classList.toggle("flat", !Number.isFinite(change) || change === 0);
    renderFuturesContext();
    syncFuturesOrderPreview();
  }

  function renderDepthBook() {
    const snapshot = state.marketSnapshot || {};
    const asks = Array.isArray(snapshot.asks) ? snapshot.asks.slice(0, 5).filter((row) => row.available !== false).reverse() : [];
    const bids = Array.isArray(snapshot.bids) ? snapshot.bids.slice(0, 5).filter((row) => row.available !== false) : [];
    if (asks.length === 0 && bids.length === 0) {
      let message = state.marketError || "等待 Meridian 快照...";
      if (futuresMarketSelected()) {
        const securityID = currentSecurityID();
        const quality = futuresQuoteQuality(state.marketSnapshot, state.marketMeta || {}, state.marketError);
        message = !securityID ? "请选择期货合约" : state.marketError || (snapshot.security_id ? "当前快照无有效盘口" : quality.text === "等待行情" ? "正在读取 Meridian 快照" : `${securityID} · ${quality.text}`);
        if (securityID && window.RelayFuturesExecution?.manualTradeDate?.(securityID)) message += " · TEST 人工限价模式";
      }
      els.depthBook.innerHTML = '<div class="empty-state">' + escapeHTML(message) + '</div>';
      return;
    }
    els.depthBook.innerHTML = asks.map((row, idx) => depthRow(row, "sell", idx === asks.length - 1 ? "best-ask" : "")).join("") +
      bids.map((row, idx) => depthRow(row, "buy", idx === 0 ? "best-bid" : "")).join("");
  }

  function depthRow(row, side, extra) {
    const label = (side === "sell" ? "卖 " : "买 ") + (row.level || "");
    return `<div class="depth-row ${side} ${extra}"><span>${escapeHTML(label)}</span><strong>${formatPrice(row.price, state.marketSnapshot)}</strong><span class="qty">${formatInt(row.volume)}</span></div>`;
  }

  function renderSymbolSuggestions() {
    if (state.symbolSuggestions.length === 0) {
      els.symbolSuggest.classList.remove("open");
      els.symbolInput.setAttribute("aria-expanded", "false");
      els.symbolSuggest.innerHTML = "";
      return;
    }
    els.symbolInput.setAttribute("aria-expanded", "true");
    els.symbolSuggest.classList.add("open");
    els.symbolSuggest.innerHTML = state.symbolSuggestions.map((item, index) => `
      <button type="button" class="symbol-option ${index === state.activeSuggestion ? "active" : ""}" role="option" data-index="${index}">
        <strong>${escapeHTML(item.security_id)}</strong>
        <span>${escapeHTML(item.name || item.instrument_type || "")}</span>
        <em>${escapeHTML(item.status || item.trade_date || "")}</em>
      </button>
    `).join("");
  }

  function selectSuggestion(index) {
    const item = state.symbolSuggestions[index];
    if (!item) {
      return;
    }
    window.clearTimeout(state.quoteInputTimer);
    setSymbolFromSecurityID(item.security_id);
    state.futuresChartManualDate = false;
    clearSelectedMarketData();
    hideSuggestions();
    state.priceEdited = false;
    applyPriceInputPrecision(item);
    loadQuoteForInput({ securityID: item.security_id }).catch((err) => pushLog("warn", "行情刷新失败", err.message));
    scheduleTradeChartLoad(120);
  }

  function hideSuggestions() {
    window.clearTimeout(state.symbolSuggestionTimer);
    state.suggestionSeq += 1;
    state.symbolSuggestions = [];
    state.activeSuggestion = -1;
    renderSymbolSuggestions();
  }

  function renderAll() {
    renderAccounts();
    renderQuote();
    renderDepthBook();
    renderMetrics();
    renderPositions();
    renderMonitorSummary();
    renderBlotter();
    renderDetail();
    renderPerformance();
    renderPerformanceSettings();
    renderBars();
    updateRisk();
  }

  function syncClock(serverTime) {
    const date = serverTime ? new Date(serverTime) : new Date();
    const day = displayDate(businessDateCompact(date));
    const time = date.toLocaleTimeString("zh-CN", { hour12: false, timeZone: "Asia/Shanghai" });
    els.tradeDate.textContent = controls?.paper
      ? (counterLedgerDate ? "柜台 " + displayDate(counterLedgerDate) : "柜台日待确认")
      : day;
    els.serverClock.textContent = time;
    els.footerClock.textContent = time;
  }

  function updateClock() {
    syncClock();
    if (futuresMarketSelected()) renderFuturesQuoteStatus();
  }

  function updateSide(side) {
    state.side = side;
    for (const button of document.querySelectorAll(".side-switch button")) {
      button.classList.toggle("active", button.dataset.side === side);
    }
    els.submitOrderButton.textContent = side === "S" ? "卖出下单" : "买入下单";
    els.submitOrderButton.classList.toggle("sell", side === "S");
    els.submitOrderButton.classList.toggle("buy", side !== "S");
    applyQuotePrice();
    updateRisk();
  }

  function applyQuotePrice() {
    if (state.priceEdited) {
      return;
    }
    const price = quoteOrderPrice();
    if (Number.isFinite(price) && price > 0) {
      els.priceInput.value = price.toFixed(priceDigitsForItem(state.marketSnapshot));
    }
    syncFuturesOrderPreview();
  }

  function quoteOrderPrice() {
    const snapshot = state.marketSnapshot || {};
    const bids = Array.isArray(snapshot.bids) ? snapshot.bids : [];
    const asks = Array.isArray(snapshot.asks) ? snapshot.asks : [];
    const best = state.side === "S" ? bids[0] : asks[0];
    const bestPrice = Number(best && best.price);
    if (Number.isFinite(bestPrice) && bestPrice > 0) {
      return bestPrice;
    }
    const last = Number(snapshot.last);
    return Number.isFinite(last) ? last : NaN;
  }

  function newBatchToken(prefix) {
    state.batchSequence = (state.batchSequence || 0) + 1;
    const random = window.crypto && window.crypto.getRandomValues
      ? Array.from(window.crypto.getRandomValues(new Uint8Array(4)), (value) => value.toString(16).padStart(2, "0")).join("")
      : Math.random().toString(16).slice(2, 10);
    return prefix + "-" + Date.now() + "-" + state.batchSequence + "-" + random;
  }

  function createBatchRow(values = {}) {
    const security = splitSecurityID(values.security_id || values.symbol || "");
    const side = String(values.trade_side || values.side || "B").trim().toUpperCase();
    const etfFlow = side === "P" || side === "R";
    return {
      rowID: newBatchToken("row"),
      symbol: security.symbol,
      exchange: String(values.exchange || security.exchange || "SH").trim().toUpperCase(),
      tradeSide: side,
      businessType: String(values.business_type || (etfFlow ? "E" : "S")).trim().toUpperCase(),
      offsetType: String(values.offset_type || (side === "S" || side === "R" ? "C" : "O")).trim().toUpperCase(),
      price: values.price === undefined ? "" : String(values.price),
      qty: values.qty === undefined ? "" : String(values.qty),
      clientOrderID: String(values.client_order_id || newBatchToken("manual-client")),
      gatewayOrderID: String(values.gateway_order_id || newBatchToken("manual-gateway"))
    };
  }

  function newBatchIdempotencyKey() {
    const accountID = (els.batchAccount && els.batchAccount.value) || state.activeAccount || "account";
    return "manual-batch-" + accountID + "-" + newBatchToken("request");
  }

  function initializeBatchEditor() {
    if (!els.batchIdempotencyKey.value) {
      els.batchIdempotencyKey.value = newBatchIdempotencyKey();
    }
    if (state.batchRows.length === 0) {
      state.batchRows = [createBatchRow()];
    }
    renderBatchEditor();
  }

  function batchAccountCanTrade() {
    const accountID = els.batchAccount.value || state.activeAccount;
    return state.environment === "test" && accountTradingEnabled(accountID);
  }

  function batchRowPayload(row) {
    return {
      client_order_id: String(row.clientOrderID || "").trim(),
      gateway_order_id: String(row.gatewayOrderID || "").trim(),
      symbol: normalizeSymbol(row.symbol).replace(/\..*$/, ""),
      exchange: String(row.exchange || "").trim().toUpperCase(),
      trade_side: String(row.tradeSide || "").trim().toUpperCase(),
      business_type: String(row.businessType || "").trim().toUpperCase(),
      offset_type: String(row.offsetType || "").trim().toUpperCase(),
      price: Number(row.price),
      qty: Number.parseInt(row.qty, 10)
    };
  }

  function batchRequestPayload() {
    return {
      account_id: els.batchAccount.value || state.activeAccount,
      orders: state.batchRows.map(batchRowPayload),
      idempotency_key: els.batchIdempotencyKey.value.trim()
    };
  }

  function batchSignature() {
    return JSON.stringify(batchRequestPayload());
  }

  function invalidateBatchValidation(message = "批次内容已变化，请重新校验。") {
    state.batchValidatedSignature = "";
    state.batchValidationErrors = new Map();
    els.batchValidationTitle.textContent = "待重新校验";
    els.batchValidationMessage.textContent = message;
    els.batchValidationCount.textContent = "待校验";
    for (const row of els.batchOrdersBody.querySelectorAll("tr.invalid")) {
      row.classList.remove("invalid");
    }
    for (const status of els.batchOrdersBody.querySelectorAll(".batch-row-status:not(.accepted)")) {
      status.classList.remove("error");
      const title = status.querySelector("strong");
      const detail = status.querySelector("span");
      if (title) {
        title.textContent = "待校验";
      }
      if (detail) {
        detail.textContent = "";
      }
    }
    updateBatchGuard();
  }

  function validateBatchRows() {
    const errors = new Map();
    const gatewayIDs = new Set();
    const clientIDs = new Set();
    for (const row of state.batchRows) {
      const order = batchRowPayload(row);
      const rowErrors = [];
      if (!/^\d{6}$/.test(order.symbol)) {
        rowErrors.push("代码需为 6 位数字");
      }
      if (!["SH", "SZ", "BJ"].includes(order.exchange)) {
        rowErrors.push("市场无效");
      }
      if (!["B", "S", "P", "R"].includes(order.trade_side)) {
        rowErrors.push("方向无效");
      }
      if (!["S", "E"].includes(order.business_type)) {
        rowErrors.push("业务类型无效");
      }
      if (!["O", "C", ""].includes(order.offset_type)) {
        rowErrors.push("开平标志无效");
      }
      if (!Number.isFinite(order.price) || order.price <= 0) {
        rowErrors.push("价格需大于 0");
      }
      if (!Number.isInteger(order.qty) || order.qty <= 0) {
        rowErrors.push("数量需为正整数");
      }
      if (!order.client_order_id) {
        rowErrors.push("客户端编号为空");
      } else if (clientIDs.has(order.client_order_id)) {
        rowErrors.push("客户端编号重复");
      }
      if (!order.gateway_order_id) {
        rowErrors.push("Relay 订单号为空");
      } else if (gatewayIDs.has(order.gateway_order_id)) {
        rowErrors.push("Relay 订单号重复");
      }
      clientIDs.add(order.client_order_id);
      gatewayIDs.add(order.gateway_order_id);
      if (rowErrors.length > 0) {
        errors.set(row.rowID, rowErrors.join("；"));
      }
    }
    if (state.batchRows.length === 0) {
      errors.set("batch", "至少需要一笔委托");
    }
    if (!els.batchIdempotencyKey.value.trim()) {
      errors.set("batch-key", "批次幂等键不能为空");
    }
    state.batchValidationErrors = errors;
    return errors;
  }

  function batchOption(value, label, selected) {
    return '<option value="' + value + '"' + (value === selected ? " selected" : "") + ">" + label + "</option>";
  }

  function batchRowResult(row) {
    const orders = state.batchResult && Array.isArray(state.batchResult.orders) ? state.batchResult.orders : [];
    return orders.find((order) => order.gateway_order_id === row.gatewayOrderID) || null;
  }

  function renderBatchRows() {
    if (state.batchRows.length === 0) {
      els.batchOrdersBody.innerHTML = '<tr><td colspan="12"><div class="empty-state">批次为空，请新增或导入委托</div></td></tr>';
      return;
    }
    const writable = batchAccountCanTrade() && !state.batchSubmitting;
    const validated = state.batchValidatedSignature && state.batchValidatedSignature === batchSignature();
    els.batchOrdersBody.innerHTML = state.batchRows.map((row, index) => {
      const error = state.batchValidationErrors.get(row.rowID) || "";
      const result = batchRowResult(row);
      const status = result ? orderStatusText(result) : validated ? "校验通过" : error ? "校验失败" : "待校验";
      const statusDetail = result ? (result.gateway_order_id || "") : error;
      const statusClass = error ? "error" : result ? "accepted" : "";
      const disabled = writable ? "" : " disabled";
      return `
        <tr data-batch-row-id="${escapeHTML(row.rowID)}" class="${error ? "invalid" : ""}">
          <td>${index + 1}</td>
          <td><input value="${escapeHTML(row.symbol)}" data-batch-field="symbol" data-batch-write inputmode="numeric"${disabled}></td>
          <td><select data-batch-field="exchange" data-batch-write${disabled}>${batchOption("SH", "SH", row.exchange)}${batchOption("SZ", "SZ", row.exchange)}${batchOption("BJ", "BJ", row.exchange)}</select></td>
          <td><select data-batch-field="tradeSide" data-batch-write${disabled}>${batchOption("B", "买入", row.tradeSide)}${batchOption("S", "卖出", row.tradeSide)}${batchOption("P", "申购", row.tradeSide)}${batchOption("R", "赎回", row.tradeSide)}</select></td>
          <td><select data-batch-field="businessType" data-batch-write${disabled}>${batchOption("S", "证券", row.businessType)}${batchOption("E", "ETF", row.businessType)}</select></td>
          <td><select data-batch-field="offsetType" data-batch-write${disabled}>${batchOption("O", "开仓", row.offsetType)}${batchOption("C", "平仓", row.offsetType)}${batchOption("", "空", row.offsetType)}</select></td>
          <td><input type="number" min="0" step="0.001" value="${escapeHTML(row.price)}" data-batch-field="price" data-batch-write${disabled}></td>
          <td><input type="number" min="1" step="1" value="${escapeHTML(row.qty)}" data-batch-field="qty" data-batch-write${disabled}></td>
          <td><input value="${escapeHTML(row.clientOrderID)}" data-batch-field="clientOrderID" data-batch-write spellcheck="false"${disabled}></td>
          <td><input value="${escapeHTML(row.gatewayOrderID)}" data-batch-field="gatewayOrderID" data-batch-write spellcheck="false"${disabled}></td>
          <td><span class="batch-row-status ${statusClass}" title="${escapeHTML(statusDetail)}"><strong>${escapeHTML(status)}</strong><span>${escapeHTML(statusDetail)}</span></span></td>
          <td><button type="button" class="batch-remove-button" data-remove-batch-row="${escapeHTML(row.rowID)}" data-batch-write title="删除本行" aria-label="删除第 ${index + 1} 行"${disabled}>×</button></td>
        </tr>`;
    }).join("");
  }

  function renderBatchSummary() {
    let buyAmount = 0;
    let sellAmount = 0;
    let purchaseCount = 0;
    let redemptionCount = 0;
    for (const row of state.batchRows) {
      const order = batchRowPayload(row);
      const amount = Number.isFinite(order.price) && Number.isFinite(order.qty) ? order.price * order.qty : 0;
      if (order.trade_side === "B" || order.trade_side === "P") {
        buyAmount += amount;
      } else {
        sellAmount += amount;
      }
      purchaseCount += order.trade_side === "P" ? 1 : 0;
      redemptionCount += order.trade_side === "R" ? 1 : 0;
    }
    els.batchOrderCount.textContent = formatInt(state.batchRows.length);
    els.batchBuyAmount.textContent = formatNumber(buyAmount, 2);
    els.batchSellAmount.textContent = formatNumber(sellAmount, 2);
    els.batchETFCount.textContent = purchaseCount + " / " + redemptionCount;
  }

  function renderBatchResult() {
    const result = state.batchResult;
    if (!result) {
      els.batchResultStatus.textContent = "尚未提交";
      els.batchMessageID.textContent = "--";
      els.batchStreamID.textContent = "--";
      els.batchRequestID.textContent = "--";
      els.batchPublishStatus.textContent = "--";
      els.batchResultJSON.textContent = "{}";
      return;
    }
    const isError = Boolean(result.error);
    const orderCount = Array.isArray(result.orders) ? result.orders.length : 0;
    els.batchResultStatus.textContent = isError ? "提交失败" : result.replayed ? "幂等重放" : "已发布 " + orderCount + " 笔";
    els.batchMessageID.textContent = result.message_id || "--";
    els.batchStreamID.textContent = result.stream_id || (result.published && result.published.stream_id) || "--";
    els.batchRequestID.textContent = result.request_id || "--";
    const commandState = result.command_status && result.command_status.state;
    els.batchPublishStatus.textContent = isError ? "失败" : result.replayed ? "replayed" : commandState || "published";
    els.batchResultJSON.textContent = JSON.stringify(result, null, 2);
  }

  async function followBatchOrderReports(result) {
    const messageID = result && result.message_id;
    const accountID = result && (result.account_id || (result.orders && result.orders[0] && result.orders[0].account_id)) ||
      (els.batchAccount && els.batchAccount.value) || state.activeAccount;
    const expectedIDs = new Set((result && result.orders || []).map((order) => order.gateway_order_id).filter(Boolean));
    if (!messageID || !accountID) {
      return;
    }
    let lastError = null;
    for (let attempt = 0; attempt < 20; attempt += 1) {
      if (!state.batchResult || state.batchResult.message_id !== messageID) {
        return;
      }
      try {
        const params = new URLSearchParams({
          account_id: accountID,
          origin_message_id: messageID,
          limit: "500"
        });
        const [ordersResult, commandStatus] = await Promise.all([
          request("/v1/history/orders?" + params.toString()),
          request("/v1/command-status/" + encodeURIComponent(messageID) + "?account_id=" + encodeURIComponent(accountID))
        ]);
        const reports = Array.isArray(ordersResult.orders) ? ordersResult.orders : [];
        state.batchResult = Object.assign({}, state.batchResult, {
          orders: reports.length > 0 ? reports : state.batchResult.orders,
          command_status: commandStatus
        });
        renderBatchEditor();
        const reportedIDs = new Set(reports.filter((order) => order.status && order.status !== "created").map((order) => order.gateway_order_id));
        if (expectedIDs.size > 0 && Array.from(expectedIDs).every((id) => reportedIDs.has(id))) {
          pushLog("info", "批量订单回报已更新", messageID);
          return;
        }
      } catch (err) {
        lastError = err;
      }
      await new Promise((resolve) => window.setTimeout(resolve, 250));
    }
    if (lastError) {
      pushLog("warn", "批量订单回报查询失败", lastError.message);
    } else {
      pushLog("warn", "批量订单回报等待超时", messageID);
    }
  }

  function renderBatchEditor() {
    renderBatchRows();
    renderBatchSummary();
    renderBatchResult();
    updateBatchGuard();
  }

  function updateBatchGuard() {
    if (!els.batchGuard) {
      return;
    }
    const accountID = els.batchAccount.value || state.activeAccount;
    let status = "blocked";
    let title = "批量交易已锁定";
    let message = "当前账户未开启交易权限。";
    if (state.environment === "unknown") {
      status = "checking";
      title = "权限检查中";
      message = "尚未确认服务环境，终端不会发送批量交易请求。";
    } else if (state.environment === "production") {
      title = "生产环境只读保护";
      message = "批量下单测试仅在券商测试环境开放，生产环境不会发送此类请求。";
    } else if (!accountID) {
      title = "未选择账户";
      message = "选择已开启交易权限的测试账户后才能编辑批次。";
    } else if (!accountTradingEnabled(accountID)) {
      title = "测试账户只读";
      message = "账户 " + accountID + " 未开启交易权限，批量写入已锁定。";
    } else {
      status = "ready";
      title = "券商测试环境可写";
      message = "账户 " + accountID + " 已开启交易权限；提交前仍需校验批次并输入账户后四位确认。";
    }
    const writable = status === "ready" && !state.batchSubmitting;
    els.batchGuard.dataset.status = status;
    els.batchGuardTitle.textContent = title;
    els.batchGuardMessage.textContent = message;
    els.batchWorkspaceStatus.textContent = state.batchSubmitting ? "批次提交中" : message;
    for (const control of document.querySelectorAll("[data-batch-write]")) {
      control.disabled = !writable;
    }
    els.validateBatchButton.disabled = !writable || state.batchRows.length === 0;
    const validationCurrent = Boolean(state.batchValidatedSignature) && state.batchValidatedSignature === batchSignature();
    els.submitBatchButton.disabled = !writable || !validationCurrent;
    els.submitBatchButton.textContent = validationCurrent ? "确认提交 " + state.batchRows.length + " 笔" : "确认提交";
  }

  function handleBatchFieldChange(target) {
    const rowElement = target.closest("tr[data-batch-row-id]");
    const row = rowElement && state.batchRows.find((item) => item.rowID === rowElement.dataset.batchRowId);
    const field = target.dataset.batchField;
    if (!row || !field) {
      return;
    }
    if (field === "symbol") {
      const security = splitSecurityID(target.value);
      row.symbol = security.symbol;
      if (normalizeSymbol(target.value).includes(".")) {
        row.exchange = security.exchange;
      }
      target.value = row.symbol;
    } else {
      row[field] = target.value;
    }
    if (field === "tradeSide") {
      const etfFlow = row.tradeSide === "P" || row.tradeSide === "R";
      row.businessType = etfFlow ? "E" : "S";
      row.offsetType = row.tradeSide === "S" || row.tradeSide === "R" ? "C" : "O";
      invalidateBatchValidation();
      renderBatchEditor();
      return;
    }
    invalidateBatchValidation();
    renderBatchSummary();
  }

  function importBatchRows() {
    if (!batchAccountCanTrade()) {
      updateBatchGuard();
      showToast("当前环境或账户不可进行批量下单测试", "error");
      return;
    }
    const lines = els.batchPasteInput.value.split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
    const imported = [];
    for (const line of lines) {
      if (/^(代码|symbol|security_id)[,\t ]/i.test(line)) {
        continue;
      }
      let fields = line.includes("\t") ? line.split("\t") : line.split(",");
      if (fields.length < 4) {
        fields = line.split(/\s+/);
      }
      const sideMap = { "买": "B", "买入": "B", "卖": "S", "卖出": "S", "申购": "P", "赎回": "R" };
      const sideRaw = String(fields[1] || "").trim();
      imported.push(createBatchRow({
        security_id: String(fields[0] || "").trim(),
        trade_side: sideMap[sideRaw] || sideRaw.toUpperCase(),
        price: String(fields[2] || "").trim(),
        qty: String(fields[3] || "").trim(),
        business_type: String(fields[4] || "").trim(),
        offset_type: String(fields[5] || "").trim()
      }));
    }
    if (imported.length === 0) {
      showToast("没有识别到可导入的委托行", "error");
      return;
    }
    const onlyBlankRow = state.batchRows.length === 1 && !state.batchRows[0].symbol && !state.batchRows[0].price && !state.batchRows[0].qty;
    state.batchRows = onlyBlankRow ? imported : state.batchRows.concat(imported);
    els.batchPasteInput.value = "";
    invalidateBatchValidation("已导入 " + imported.length + " 笔委托，请校验批次。");
    renderBatchEditor();
    showToast("已导入 " + imported.length + " 笔委托");
  }

  function validateBatch() {
    if (!batchAccountCanTrade()) {
      updateBatchGuard();
      showToast("当前环境或账户不可进行批量下单测试", "error");
      return false;
    }
    const errors = validateBatchRows();
    if (errors.size > 0) {
      state.batchValidatedSignature = "";
      els.batchValidationTitle.textContent = "校验未通过";
      els.batchValidationMessage.textContent = "发现 " + errors.size + " 处问题，请修正红色行后重新校验。";
      els.batchValidationCount.textContent = "失败 " + errors.size;
      renderBatchEditor();
      showToast("批次校验未通过", "error");
      return false;
    }
    state.batchValidatedSignature = batchSignature();
    els.batchValidationTitle.textContent = "校验通过";
    els.batchValidationMessage.textContent = "批次已锁定到当前内容；继续点击确认提交。";
    els.batchValidationCount.textContent = "通过 " + state.batchRows.length;
    renderBatchEditor();
    showToast("批次校验通过");
    return true;
  }

  function openBatchConfirmation() {
    if (!batchAccountCanTrade() || !state.batchValidatedSignature || state.batchValidatedSignature !== batchSignature()) {
      invalidateBatchValidation();
      showToast("请重新校验批次", "error");
      return;
    }
    const accountID = els.batchAccount.value || state.activeAccount;
    const account = state.accounts.find((item) => item.account_id === accountID);
    els.batchConfirmHeadline.textContent = "即将向 " + accountLabel(account || { account_id: accountID }) + " 发送 " + state.batchRows.length + " 笔委托";
    els.batchConfirmDetail.textContent = "批次幂等键 " + els.batchIdempotencyKey.value.trim();
    els.batchConfirmInput.value = "";
    els.confirmBatchSubmitButton.disabled = true;
    els.batchConfirmDialog.showModal();
    els.batchConfirmInput.focus();
  }

  async function submitBatch() {
    if (state.batchSubmitting) {
      return;
    }
    if (!batchAccountCanTrade() || !state.batchValidatedSignature || state.batchValidatedSignature !== batchSignature()) {
      if (els.batchConfirmDialog.open) {
        els.batchConfirmDialog.close();
      }
      invalidateBatchValidation();
      showToast("批次权限或内容已变化，未发送请求", "error");
      return;
    }
    const payload = batchRequestPayload();
    const suffix = payload.account_id.slice(-4);
    if (els.batchConfirmInput.value.trim() !== suffix) {
      showToast("账户后四位不匹配，未发送请求", "error");
      return;
    }
    els.batchConfirmDialog.close();
    state.batchSubmitting = true;
    updateBatchGuard();
    try {
      const result = await request("/v1/orders/batch", { method: "POST", body: payload });
      const submittedTradeDate = compactDate((result.orders && result.orders[0] && result.orders[0].trade_date) || currentBusinessDate());
      state.batchResult = result;
      state.batchValidatedSignature = "";
      els.batchValidationTitle.textContent = "批次已提交";
      els.batchValidationMessage.textContent = result.traffic_warning || "再次发送前需要重新校验，避免连续重复提交。";
      els.batchValidationCount.textContent = result.replayed ? "已重放" : "已提交";
      pushLog("info", "批量下单已提交", result.message_id || result.idempotency_key || "");
      showToast("批量下单已提交 " + state.batchRows.length + " 笔");
      renderBatchEditor();
      refreshNow().then(async () => {
        if (submittedTradeDate) {
          els.ordersTradeDate.value = submittedTradeDate;
          await queryOrdersForDate();
        }
      }).catch((err) => pushLog("warn", "批量下单后账本刷新失败", err.message));
      followBatchOrderReports(result).catch((err) => pushLog("warn", "批量订单回报查询失败", err.message));
    } catch (err) {
      state.batchResult = {
        error: err.message,
        details: err.payload || null,
        request: payload
      };
      pushLog("error", "批量下单失败", err.message);
      showToast("批量下单失败：" + err.message, "error");
      renderBatchEditor();
    } finally {
      state.batchSubmitting = false;
      updateBatchGuard();
    }
  }

  function updateRisk() {
    updateBatchGuard();
    if (controls?.paper) {
      els.submitOrderButton.disabled = switchingAccount || !controls.ready();
      els.submitOrderButton.textContent = state.side === "S" ? "仿真卖出" : "仿真买入";
      els.riskAlert.textContent = controls.message();
      return;
    }
    if (testLedger) {
      els.submitOrderButton.disabled = true;
      els.submitOrderButton.textContent = testQueryButton ? "仿真 · 未开放交易" : "仿真账本 · 只读";
      els.riskAlert.textContent = testQueryButton ? "仅可查询资金与持仓" : "仅展示已入账的仿真数据";
      return;
    }
    renderFuturesContext();
    syncFuturesOrderPreview();
    const priceViolation = syncFuturesPriceValidation();
    if (futuresMarketSelected()) {
      const eligibility = window.RelayFuturesExecution?.sync(futuresPreviewIntent());
      els.submitOrderButton.disabled = !eligibility?.enabled;
      els.submitOrderButton.textContent = eligibility?.label || (eligibility?.enabled ? "TEST 报单" : "期货报单不可用");
      els.submitOrderButton.title = priceViolation?.message || eligibility?.reason || "期货交易未开放";
      els.riskAlert.textContent = priceViolation ? "价位校验未通过 · 不会发送柜台" : eligibility?.reason || "只读行情 · 期货报撤单未开放";
      const repeatAlert=byID("futuresCloseRepeatHint");
      if(repeatAlert){repeatAlert.textContent=eligibility?.repetitionWarning||"";repeatAlert.hidden=!eligibility?.repetitionWarning;}
      return;
    }
    els.submitOrderButton.textContent = state.side === "S" ? "卖出下单" : "买入下单";
    const canTrade = selectedOrderAccountCanTrade();
    els.submitOrderButton.disabled = !canTrade;
    els.submitOrderButton.title = canTrade ? "" : "当前账户未开启交易权限";
    if (!canTrade) {
      els.riskAlert.textContent = "只读保护：当前账户未开启交易权限，终端不会发送下单或撤单请求。";
      return;
    }
    const qty = Number(els.qtyInput.value);
    const price = Number(els.priceInput.value);
    const cash = Number((state.asset && state.asset.cash_available) || 0);
    const amount = qty * price;
    if (!Number.isFinite(qty) || qty <= 0 || qty % 100 !== 0) {
      els.riskAlert.textContent = "风控提示：A 股测试下单数量应为 100 股整数倍。";
      return;
    }
    if (state.side === "B" && amount > cash) {
      els.riskAlert.textContent = "风控警报：委托金额超过当前可用资金。";
      return;
    }
    els.riskAlert.textContent = state.environment === "production" ? "实盘账户 · 委托将提交至真实柜台" : "仿真账户 · 委托将提交至测试柜台";
  }

  function futuresPreviewIntent() {
    const securityID = currentSecurityID();
    const snapshot = state.marketSnapshot;
    return {
      account_id: byID("futuresAccount").value,
      security_id: securityID,
      trade_date: window.RelayFuturesExecution?.manualTradeDate?.(securityID) || (snapshot && snapshot.security_id === securityID ? String(snapshot.trading_day || "") : ""),
      trade_side: state.side,
      offset_type: els.futuresOffset.value,
      hedge_type: "speculation",
      qty: Number(els.qtyInput.value),
      price: els.priceInput.value.trim()
    };
  }

  function exactPriceUnits(value) {
    // Match the server's nine-decimal price syntax without float rounding.
    const text = String(value);
    if (text.length > 64 || !/^(0|[1-9][0-9]*)(\.[0-9]{1,9})?$/.test(text)) return null;
    const [whole, fraction = ""] = text.split(".");
    return BigInt(whole + fraction.padEnd(9, "0"));
  }

  function futuresPriceViolation() {
    if (!futuresMarketSelected()) return null;
    const intent = futuresPreviewIntent();
    if (!isFuturesSecurityID(intent.security_id)) return null;
    const metadata = priceMetadataCandidates({security_id:intent.security_id}).find(item => item.price_tick != null && item.price_tick !== "");
    let tick = metadata?.price_tick;
    if (typeof tick === "number" && Number.isFinite(tick)) {
      const text = tick.toFixed(9);
      tick = Number(text) === tick ? text.replace(/\.?0+$/, "") : "";
    }
    const priceUnits = exactPriceUnits(intent.price), tickUnits = exactPriceUnits(tick);
    if (priceUnits === null || priceUnits <= 0n || tickUnits === null || tickUnits <= 0n || priceUnits % tickUnits === 0n) return null;
    return {intent, tick:String(tick), message:`价格 ${intent.price} 不符合最小变动价位 ${tick}，须为其整数倍。`};
  }

  function syncFuturesPriceValidation() {
    const violation = futuresPriceViolation(), alert = byID("futuresPriceError"), result = byID("futuresPriceRejection");
    els.priceInput.setCustomValidity(violation?.message || "");
    els.priceInput.setAttribute("aria-invalid", String(Boolean(violation)));
    if (alert) { alert.hidden = !violation; alert.textContent = violation?.message || ""; }
    if (state.futuresRejectedPriceSignature && state.futuresRejectedPriceSignature !== JSON.stringify(violation)) {
      state.futuresRejectedPriceSignature = "";
      if (result) { result.hidden = true; result.textContent = ""; }
    }
    const title = byID("futuresPriceNoticeTitle");
    if (title) title.textContent = state.futuresRejectedPriceSignature ? "报单失败 · 价位不符" : "价格不符合最小变动价位";
    window.RelayFuturesNotices?.update("futuresPriceNotice", JSON.stringify(violation), Boolean(violation));
    return violation;
  }

  function rejectFuturesPrice() {
    const violation = syncFuturesPriceValidation();
    if (!violation) return false;
    state.futuresRejectedPriceSignature = JSON.stringify(violation);
    const title = byID("futuresPriceNoticeTitle");
    if (title) title.textContent = "报单失败 · 价位不符";
    window.RelayFuturesNotices?.update("futuresPriceNotice", JSON.stringify(violation), true, true);
    const {intent} = violation, result = byID("futuresPriceRejection");
    if (result) {
      result.hidden = false;
      result.textContent = `报单失败 · Relay 校验拒绝\n${intent.account_id} · ${intent.security_id}\n${intent.trade_side === "B" ? "买入" : "卖出"}${{O:"开仓",C:"平仓",CT:"平今",CY:"平昨"}[intent.offset_type] || ""} · ${intent.qty} 手 × ${intent.price}\n${violation.message}\n未发送柜台 · 未产生柜台委托`;
    }
    return true;
  }

  function syncFuturesOrderPreview() {
    if (!els.futuresOrderPreviewButton) return;
    const intent = futuresPreviewIntent();
    const signature = JSON.stringify(intent);
    if (state.futuresPreviewSignature && (signature !== state.futuresPreviewSignature || !futuresMarketSelected())) {
      state.futuresPreviewSeq = (state.futuresPreviewSeq || 0) + 1;
      state.futuresPreviewSignature = "";
      state.futuresPreviewPending = false;
      window.clearTimeout(state.futuresPreviewTimer);
      els.futuresOrderPreviewResult.textContent = "委托已变更 · 待核对";
    }
    els.futuresOrderPreviewButton.disabled = Boolean(state.futuresPreviewPending) || !futuresMarketSelected() || !/^\d{8}$/.test(intent.trade_date) || !/^\d+$/.test(intent.account_id) || !isFuturesSecurityID(intent.security_id) || !Number.isInteger(intent.qty) || intent.qty <= 0 || !intent.price;
  }

  async function previewFuturesOrder() {
    syncFuturesOrderPreview();
    if (els.futuresOrderPreviewButton.disabled) return;
    state.priceEdited = true;
    const intent = futuresPreviewIntent();
    const signature = JSON.stringify(intent);
    const seq = state.futuresPreviewSeq = (state.futuresPreviewSeq || 0) + 1;
    state.futuresPreviewSignature = signature;
    state.futuresPreviewPending = true;
    window.clearTimeout(state.futuresPreviewTimer);
    els.futuresOrderPreviewResult.textContent = "正在核对…";
    syncFuturesOrderPreview();
    const current = () => seq === state.futuresPreviewSeq && signature === JSON.stringify(futuresPreviewIntent()) && futuresMarketSelected();
    try {
      const result = await request("/v1/futures/orders/preview", {method: "POST", body: intent});
      if (!current()) return;
      if (result.mode !== "order_preview_only" || result.command_published !== false || result.can_submit !== false || !result.intent || !Object.keys(intent).every(key => result.intent[key] === intent[key]) || !Array.isArray(result.blockers)) throw new Error("预检响应不匹配");
      const validUntil = Date.parse(result.quote?.preparation?.valid_until || "");
      if (!Number.isFinite(validUntil) || validUntil <= Date.now()) throw new Error("行情证据已过期");
      const reasons = {publication_not_connected:"网页期货发送未启用",relay_account_read_only:"Relay账户只读",broker_not_ready:"OC未就绪或心跳过期",price_off_tick:"价格不符合最小价位",outside_account_market_policy:"超出账户市场配置或开平能力"};
      const manual = result.quote.preparation.market.price_source === "manual_test_limit.v1";
      const summary = [
        `${intent.security_id} · ${intent.price} × ${intent.qty}手`,
        `${result.quote.preparation.market.price_source === "manual_test_limit.v1" ? "人工限价" : "Meridian"} · 最小价位 ${result.quote.preparation.market.price_tick} · ${result.price_valid ? "价格档位通过" : "价格档位未通过"}`,
        `核对时Relay权限：${result.account_permission_enabled ? "已配置" : "未开放"} · OC接单：${result.broker_accepting_submit ? "就绪" : "未就绪"}`,
        result.blockers.map(code => reasons[code] || code).join("；"),
        "未发送订单"
      ].join("\n");
      els.futuresOrderPreviewResult.textContent = summary;
      state.futuresPreviewTimer = window.setTimeout(() => {
        if (current()) els.futuresOrderPreviewResult.textContent = manual ? summary + "\n核对时状态已过期 · 发送时重新校验" : "行情证据已过期 · 未发送订单";
      }, validUntil - Date.now());
    } catch (err) {
      if (current()) els.futuresOrderPreviewResult.textContent = "核对失败：" + err.message + " · 未发送订单";
    } finally {
      if (seq === state.futuresPreviewSeq) {
        state.futuresPreviewPending = false;
        syncFuturesOrderPreview();
      }
    }
  }

  // All single securities orders use the same API and explicit identities.
  async function sendSecurityOrder(accountID, {action, id, day, order, target}) {
    const cancel = action === "cancel";
    const command = "hx-" + id;
    const gateway = cancel ? target : command;
    let path = "/v1/orders";
    const body = {account_id: accountID, gateway_order_id: gateway};
    if (cancel) {
      path += "/" + encodeURIComponent(gateway) + "/cancel";
      body.cancel_id = command;
      body.idempotency_key = "cancel:" + accountID + ":" + command;
    } else {
      if (action !== "submit" || order.method !== "limit") throw new Error("委托方式错误：仅支持限价委托");
      if (!/^\d{6}\.(SH|SZ|BJ)$/.test(order.security)) throw new Error("证券代码错误，请核对代码和市场");
      if (!/^(0|[1-9]\d{0,6})(?:\.[0-9]{1,8})?$/.test(order.price) || !(Number(order.price) > 0)) throw new Error("委托价格错误");
      if (!/^[1-9]\d*$/.test(order.qty) || !Number.isSafeInteger(Number(order.qty))) throw new Error("委托数量错误");
      const [symbol, exchange] = order.security.split(".");
      Object.assign(body, {client_order_id: command, idempotency_key: "order:" + accountID + ":" + command,
        trade_date: day, symbol, exchange, trade_side: order.side, business_type: "S", offset_type: "O",
        price: Number(order.price), qty: Number(order.qty)});
    }
    const data = await request(path, {method: "POST", body, requestID: command, signal: AbortSignal.timeout(70000)});
    if (data?.account_id !== accountID || data.action !== "order." + action || data.order?.gateway_order_id !== gateway ||
        !data.message_id || !data.stream_id || data.idempotency_key !== body.idempotency_key || (cancel && data.cancel_id !== command)) {
      throw new Error("报撤结果待核对，请勿重发：" + command);
    }
    return data;
  }

  function newOrderID() {
    return Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, "0")).join("");
  }

  async function submitOrder(event) {
    event.preventDefault();
    const ticket = () => ({security: currentSecurityID(), side: state.side, method: byID("priceTypeInput").value,
      price: els.priceInput.value, qty: els.qtyInput.value});
    if (testLedger && !switchingAccount && controls?.ready() && state.activeAccount === selectedID && els.orderAccount.value === selectedID) {
      return controls.submit(ticket());
    }
    if (testLedger || switchingAccount) return;
    const accountID = els.orderAccount.value || state.activeAccount;
    if (futuresMarketSelected()) {
      if (rejectFuturesPrice()) return;
      if (window.RelayFuturesExecution) await window.RelayFuturesExecution.submit(futuresPreviewIntent());
      updateRisk();
      return;
    }
    if (!accountTradingEnabled(accountID)) {
      updateRisk();
      showToast("当前账户为只读，未发送下单请求", "error");
      return;
    }
    try {
      els.submitOrderButton.disabled = true;
      const data = await sendSecurityOrder(accountID, {action: "submit", id: newOrderID(), order: ticket()});
      pushLog("info", "下单已提交", data.order && data.order.gateway_order_id);
      showToast(data.traffic_warning || "下单已提交 " + formatTime(new Date()));
      if (data.order && data.order.gateway_order_id) {
        state.selectedOrderID = data.order.gateway_order_id;
      }
      await refreshNow();
    } catch (err) {
      pushLog("error", "下单失败", err.message);
      showToast("下单失败：" + err.message, "error");
    } finally {
      updateRisk();
    }
  }

  async function cancelOrder(gatewayOrderID) {
    if (testLedger && controls?.paper) {
      const order = state.orders.find(row => row.gateway_order_id === gatewayOrderID);
      if (!order || order.is_terminal || switchingAccount) return;
      return controls.cancel(order);
    }
    if (!gatewayOrderID) {
      return;
    }
    if (!accountTradingEnabled(state.activeAccount)) {
      showToast("当前账户为只读，未发送撤单请求", "error");
      return;
    }
    try {
      const accountID = state.activeAccount;
      const data = await sendSecurityOrder(accountID, {action: "cancel", id: newOrderID(), target: gatewayOrderID});
      pushLog("info", "撤单已提交", data.cancel_id || gatewayOrderID);
      showToast(data.traffic_warning || "撤单已提交 " + formatTime(new Date()));
      await refreshNow();
    } catch (err) {
      pushLog("error", "撤单失败", err.message);
      showToast("撤单失败：" + err.message, "error");
    }
  }

  // The regular TEST ledger transport stays GET-only. Only this explicit
  // gesture can send the fixed pair; notifications never invoke it.
  function bindTestQuery() {
    if (!testQueryButton || selectedID !== state.activeAccount ||
        testQueryButton.dataset.origin !== location.origin || !window.isSecureContext) return;
    const status = byID("testQueryStatus");
    const key = "relay.huaxin.test.refresh:" + selectedID;
    let busy = false;
    let batch = "";
    function report(message, warn = false, detail = "") {
      status.textContent = message;
      status.dataset.warn = String(warn);
      status.title = [batch, detail].filter(Boolean).join(" · ");
      pushLog(warn ? "warn" : "info", message, status.title);
    }
    function sync() {
      const historical = !isCurrentPositionLedgerDate(els.assetTradeDate.value);
      testQueryButton.disabled = busy || (!batch && historical);
      testQueryButton.textContent = busy ? "核对中…" : batch ? "核对结果" : "查询柜台";
      testQueryButton.title = batch ? "只核对原批次 " + batch :
        historical ? "历史日期不发柜台查询" : "查询仿真柜台当前资金与持仓";
    }
    try {
      batch = sessionStorage.getItem(key) || "";
      if (batch && !/^web-[0-9a-f]{32}$/.test(batch)) throw new Error();
    } catch {
      report("查询批次不可读", true);
      return;
    }
    if (batch) report("上次柜台查询待核对", true);
    els.assetTradeDate.addEventListener("input", sync);
    sync();
    testQueryButton.addEventListener("click", async () => {
      if (busy || switchingAccount || state.activeAccount !== selectedID ||
          (!batch && !isCurrentPositionLedgerDate(els.assetTradeDate.value))) return;
      const inspect = Boolean(batch);
      if (!inspect) {
        const bytes = crypto.getRandomValues(new Uint8Array(16));
        const id = "web-" + Array.from(bytes, b => b.toString(16).padStart(2, "0")).join("");
        try {
          sessionStorage.setItem(key, id);
        } catch {
          report("无法保存批次，未发查询", true);
          return;
        }
        batch = id;
      }
      busy = true;
      sync();
      report(inspect ? "核对原批次…" : "查询资金和持仓…");
      const controller = new AbortController();
      const timeout = setTimeout(() => controller.abort(), 45000);
      try {
        const url = "/terminal-query/v1/accounts/" + encodeURIComponent(selectedID) + "/refresh/" + batch;
        const response = await fetch(url, {
          method: inspect ? "GET" : "POST", mode: "same-origin", redirect: "error",
          cache: "no-store", signal: controller.signal,
          headers: inspect ? {} : { "X-Relay-Intent": "refresh-test-asset-positions" }
        });
        if (switchingAccount || state.activeAccount !== selectedID) return;
        if (response.status === 409) {
          report("已有查询进行中", true);
          if (!inspect) {
            sessionStorage.removeItem(key);
            batch = "";
          }
          return;
        }
        if (!response.ok) throw new Error();
        const result = await response.json();
        if (switchingAccount || state.activeAccount !== selectedID) return;
        if (result.account_id !== selectedID || result.batch !== batch) throw new Error();
        const step = result.positions || result.asset;
        const prefix = result.positions ? "持仓" : "资金";
        if (result.state === "completed" && result.asset?.state === "completed" && result.asset.rows === 1 &&
            result.positions?.state === "completed" && Number.isSafeInteger(result.positions.rows) && result.positions.rows >= 0) {
          report("柜台已回 · 资金 1 条 · 持仓 " + result.positions.rows + " 条");
        } else if (result.state === "pending" || result.state === "unknown") {
          report(prefix + (result.state === "pending" ? "回执待核对" : "查询结果未知"), true, step.problem);
          return;
        } else if (result.state === "incomplete" || (result.state === "blocked" &&
                   result.asset?.state === "completed" && result.positions?.problem === "batch_asset_superseded_or_stale")) {
          // The archive and query stream were reconciled without a positions command.
          report("仅资金完成 · 持仓未发", true, step.problem);
        } else if (result.state === "blocked") {
          report(prefix + "查询受阻", true, step.problem);
          if (inspect || step.published || result.asset.published) return;
        } else if (result.state === "failed") {
          report(prefix + "查询失败", true, step.problem);
        } else if (inspect && result.state === "ready") {
          report("未查到原批次，未补发", true);
        } else {
          throw new Error();
        }
        sessionStorage.removeItem(key);
        batch = "";
        if (result.asset?.state === "completed" && isCurrentPositionLedgerDate(els.assetTradeDate.value)) {
          resetPage(state.positionsPage);
          resetPositionStats();
          await loadAccountData().catch(() => report("回执已到 · 账本读取失败", true));
        }
      } catch {
        report("查询结果待核对", true);
      } finally {
        clearTimeout(timeout);
        busy = false;
        sync();
      }
    });
  }

  async function refreshAccountResource(kind) {
    if (testLedger) {
      resetPositionStats();
      return loadAccountData();
    }
    if (!state.activeAccount) {
      return;
    }
    let path = "/v1/accounts/" + encodeURIComponent(state.activeAccount) + "/" + kind + "/refresh";
    if (kind === "orders" || kind === "fills") {
      path += "?trade_date=" + encodeURIComponent(selectedOrdersTradeDateSafe());
    }
    const labels = {
      asset: "资金",
      positions: "持仓",
      orders: "委托",
      fills: "成交"
    };
    const label = labels[kind] || kind;
    try {
      const data = await request(path, { method: "POST" });
      pushLog("info", label + "刷新指令已发送", data.stream_id || "");
      showToast(label + "刷新指令已发送");
    } catch (err) {
      pushLog("error", "刷新指令失败", err.message);
      showToast("刷新失败：" + err.message, "error");
    }
  }

  async function refreshNow() {
    await loadStatus();
    await loadAccountData();
  }

  async function queryOrdersForDate() {
    try {
      selectedOrdersTradeDate();
      resetPage(state.ordersPage);
      resetPage(state.fillsPage);
      resetPage(state.transfersPage);
      const [ordersResult, fillsResult, transfersResult] = await Promise.allSettled([
        fetchOrdersPage(),
        fetchFillsPage(),
        fetchComponentTransfersPage()
      ]);
      if (ordersResult.status === "fulfilled") {
        state.ordersPage.next = ordersResult.value.next_cursor || "";
        updateOrders(ordersResult.value);
      } else {
        throw ordersResult.reason;
      }
      if (fillsResult.status === "fulfilled") {
        state.fillsPage.next = fillsResult.value.next_cursor || "";
        state.fills = fillsResult.value.fills || [];
      } else {
        pushLog("warn", "成交读取失败", fillsResult.reason.message);
      }
      if (transfersResult.status === "fulfilled") {
        state.transfersPage.next = transfersResult.value.next_cursor || "";
        state.transfers = transfersResult.value.transfers || [];
      } else {
        pushLog("warn", "ETF 划转读取失败", transfersResult.reason.message);
      }
      await enrichVisibleLedgerInstruments();
      renderMonitorSummary();
      renderBlotter();
      renderDetail();
      showToast("订单监控已更新");
    } catch (err) {
      showToast(err.message, "error");
    }
  }

  async function queryPositionsForDate() {
    try {
      selectedAssetTradeDate();
      resetPage(state.positionsPage);
      resetPositionStats();
      await loadPositionsOnly();
      showToast("资金持仓已更新");
    } catch (err) {
      showToast(err.message, "error");
    }
  }

  async function gotoPage(page, direction, loader) {
    const previousState = {
      cursor: page.cursor,
      previous: page.previous.slice(),
      next: page.next,
      page: page.page
    };
    if (direction === "next") {
      if (!page.next) {
        return;
      }
      page.previous.push(page.cursor || "");
      page.cursor = page.next;
      page.next = "";
      page.page += 1;
    } else {
      if (page.previous.length === 0) {
        return;
      }
      page.cursor = page.previous.pop() || "";
      page.next = "";
      page.page = Math.max(1, page.page - 1);
    }
    try {
      await loader();
    } catch (err) {
      page.cursor = previousState.cursor;
      page.previous = previousState.previous;
      page.next = previousState.next;
      page.page = previousState.page;
      if (page === state.positionsPage) {
        renderPositionsPager();
      } else {
        renderBlotterPager();
      }
      pushLog("error", "分页查询失败", err.message);
      showToast("分页查询失败：" + err.message, "error");
    }
  }

  function gotoPositionsPage(direction) {
    if (!clientPositionPagingEnabled()) {
      gotoPage(state.positionsPage, direction, loadPositionsOnly);
      return;
    }
    const totalPages = Math.max(1, Math.ceil(state.allPositions.length / state.positionsPage.pageSize));
    if (direction === "next") {
      state.positionsPage.page = Math.min(totalPages, state.positionsPage.page + 1);
    } else {
      state.positionsPage.page = Math.max(1, state.positionsPage.page - 1);
    }
    renderPositions();
  }

  async function loadOrdersOnly() {
    const data = await fetchOrdersPage();
    state.ordersPage.next = data.next_cursor || "";
    updateOrders(data);
    await enrichVisibleLedgerInstruments();
    renderMonitorSummary();
    renderBlotter();
    renderDetail();
  }

  async function loadFillsOnly() {
    const data = await fetchFillsPage();
    state.fillsPage.next = data.next_cursor || "";
    state.fills = data.fills || [];
    await enrichVisibleLedgerInstruments();
    renderMonitorSummary();
    renderBlotter();
    renderDetail();
  }

  async function loadComponentTransfersOnly() {
    const data = await fetchComponentTransfersPage();
    state.transfersPage.next = data.next_cursor || "";
    state.transfers = data.transfers || [];
    await enrichVisibleLedgerInstruments();
    renderMonitorSummary();
    renderBlotter();
    renderDetail();
  }

  async function loadPositionsOnly() {
    if (testLedger) {
      await loadAccountData();
      if (state.ledgerPositionsFailed || !state.asset) throw new Error("资金持仓账本不完整");
      return;
    }
    const [assetResult, positionsResult] = await Promise.allSettled([
      fetchAssetForSelectedDate(),
      fetchPositionsPage()
    ]);
    if (assetResult.status === "fulfilled") {
      state.asset = assetResult.value;
    } else {
      state.asset = null;
      pushLog("warn", "资金读取失败", assetResult.reason.message);
    }
    if (positionsResult.status === "fulfilled") {
      state.positions = positionsResult.value.positions || [];
      state.positionsPage.next = positionsResult.value.next_cursor || "";
    } else {
      throw positionsResult.reason;
    }
    try {
      await refreshPositionStatsSource();
    } catch (err) {
      state.positionStatsDirty = true;
      pushLog("warn", "全量持仓统计读取失败", err.message);
    }
    try {
      await refreshMetricFillsSource();
    } catch (err) {
      state.metricFillsDirty = true;
      pushLog("warn", "成交费用统计读取失败", err.message);
    }
    await enrichVisibleLedgerInstruments();
    renderMetrics();
    renderPositions();
    updateRisk();
  }

  function bindEvents() {
    for (const link of els.viewLinks) {
      link.addEventListener("click", (event) => {
        event.preventDefault();
        navigateView(link.dataset.viewLink || "trade");
      });
    }
    window.addEventListener("hashchange", () => setActiveView(viewFromLocation()));
    window.addEventListener("popstate", () => setActiveView(viewFromLocation()));
    window.addEventListener("resize", resizeTerminalCharts);
    document.addEventListener("visibilitychange", () => {
      if (document.hidden) {
        stopChartAutoRefresh();
      } else {
        scheduleChartAutoRefresh(1000);
      }
    });
    document.addEventListener("click", (event) => {
      const target = event.target && event.target.closest ? event.target : event.target && event.target.parentElement;
      const header = target && target.closest ? target.closest("th.sortable[data-sort-table][data-sort-key]") : null;
      if (!header) {
        return;
      }
      setTableSort(header.dataset.sortTable, header.dataset.sortKey);
    });
    els.orderAccount.addEventListener("change", async () => {
      if (scopedTerminal) return openAccount(els.orderAccount.value);
      state.activeAccount = els.orderAccount.value;
      state.performanceLoaded = false;
      state.performanceContribution = null;
      state.performanceSettingsLoaded = false;
      state.selectedOrderID = "";
      resetLedgerPages();
      resetPositionStats();
      connectEventStream();
      if (viewUsesLiveAccountData()) {
        await refreshNow();
      }
      if (state.activeView === "trade") {
        await loadTradeChartBars({ silent: true });
        scheduleChartAutoRefresh();
      }
      if (state.activeView === "performance" || state.activeView === "snapshots") {
        await loadPerformance();
      }
      if (state.activeView === "performance-settings") {
        await loadPerformanceSettings();
      }
    });
    els.batchAccount.addEventListener("change", async () => {
      if (scopedTerminal) return openAccount(els.batchAccount.value);
      state.activeAccount = els.batchAccount.value;
      state.performanceLoaded = false;
      state.performanceContribution = null;
      state.performanceSettingsLoaded = false;
      state.selectedOrderID = "";
      resetLedgerPages();
      resetPositionStats();
      renderAccounts();
      els.batchIdempotencyKey.value = newBatchIdempotencyKey();
      invalidateBatchValidation("账户已切换，请重新校验批次。");
      renderBatchEditor();
      connectEventStream();
      await refreshNow();
    });
    els.batchIdempotencyKey.addEventListener("input", () => invalidateBatchValidation());
    els.regenerateBatchKeyButton.addEventListener("click", () => {
      els.batchIdempotencyKey.value = newBatchIdempotencyKey();
      invalidateBatchValidation("已生成新的批次幂等键，请重新校验。");
    });
    els.addBatchRowButton.addEventListener("click", () => {
      state.batchRows.push(createBatchRow());
      invalidateBatchValidation("已新增委托，请完成填写并重新校验。");
      renderBatchEditor();
    });
    els.resetBatchButton.addEventListener("click", () => {
      state.batchRows = [createBatchRow()];
      state.batchResult = null;
      els.batchPasteInput.value = "";
      els.batchIdempotencyKey.value = newBatchIdempotencyKey();
      invalidateBatchValidation("批次已清空。");
      renderBatchEditor();
    });
    els.importBatchButton.addEventListener("click", importBatchRows);
    els.batchOrdersBody.addEventListener("input", (event) => {
      if (event.target.matches("input[data-batch-field]")) {
        handleBatchFieldChange(event.target);
      }
    });
    els.batchOrdersBody.addEventListener("change", (event) => {
      if (event.target.matches("select[data-batch-field]")) {
        handleBatchFieldChange(event.target);
      }
    });
    els.batchOrdersBody.addEventListener("click", (event) => {
      const button = event.target.closest("button[data-remove-batch-row]");
      if (!button) {
        return;
      }
      state.batchRows = state.batchRows.filter((row) => row.rowID !== button.dataset.removeBatchRow);
      invalidateBatchValidation("已删除委托，请重新校验批次。");
      renderBatchEditor();
    });
    els.validateBatchButton.addEventListener("click", validateBatch);
    els.submitBatchButton.addEventListener("click", openBatchConfirmation);
    els.batchConfirmInput.addEventListener("input", () => {
      const accountID = els.batchAccount.value || state.activeAccount;
      els.confirmBatchSubmitButton.disabled = els.batchConfirmInput.value.trim() !== accountID.slice(-4);
    });
    els.batchConfirmInput.addEventListener("keydown", (event) => {
      if (event.key === "Enter" && !els.confirmBatchSubmitButton.disabled) {
        event.preventDefault();
        submitBatch();
      }
    });
    els.confirmBatchSubmitButton.addEventListener("click", submitBatch);
    els.copyBatchResultButton.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(els.batchResultJSON.textContent || "{}");
        showToast("请求结果已复制");
      } catch (err) {
        showToast("复制失败：" + err.message, "error");
      }
    });
    for (const button of document.querySelectorAll(".side-switch button")) {
      button.addEventListener("click", () => updateSide(button.dataset.side));
    }
    els.priceInput.addEventListener("input", () => {
      state.priceEdited = true;
      updateRisk();
    });
    els.priceInput.addEventListener("invalid", event => {
      if (rejectFuturesPrice()) event.preventDefault();
    });
    els.qtyInput.addEventListener("input", updateRisk);
    els.marketSelector.addEventListener("change", () => {
      selectMarket(els.marketSelector.value).catch((err) => showToast(err.message, "error"));
    });
    els.refreshFuturesMarketButton.addEventListener("click", refreshFuturesMarket);
    els.symbolInput.addEventListener("focus", () => {
      if (futuresMarketSelected()) loadSymbolSuggestions();
    });
    els.symbolInput.addEventListener("input", (event) => {
      if (event.isComposing) return;
      const typed = String(els.symbolInput.value || "").trim();
      if (/^[A-Za-z0-9.]+$/.test(typed)) {
        els.symbolInput.value = typed.toUpperCase();
        const {exchange} = splitSecurityID(typed);
        if (Array.from(els.exchangeInput.options).some(option => option.value === exchange)) {
          els.exchangeInput.value = exchange;
        }
      }
      hideSuggestions();
      state.futuresChartManualDate = false;
      clearSelectedMarketData();
      window.clearTimeout(state.quoteInputTimer);
      state.symbolSuggestionTimer = window.setTimeout(loadSymbolSuggestions, 220);
      const securityID = currentSecurityID();
      if (/^\d{6}\.(SH|SZ|BJ)$/.test(securityID) || isFuturesSecurityID(securityID)) {
        state.priceEdited = false;
        state.quoteInputTimer = window.setTimeout(() => {
          loadQuoteForInput().catch((err) => pushLog("warn", "行情刷新失败", err.message));
          scheduleTradeChartLoad(120);
        }, 320);
      }
    });
    els.symbolInput.addEventListener("compositionend", () => els.symbolInput.dispatchEvent(new Event("input")));
    els.symbolInput.addEventListener("keydown", (event) => {
      if (event.isComposing) return;
      if (event.key === "Enter") event.preventDefault();
      if (!els.symbolSuggest.classList.contains("open")) {
        return;
      }
      if (event.key === "ArrowDown") {
        event.preventDefault();
        state.activeSuggestion = Math.min(state.activeSuggestion + 1, state.symbolSuggestions.length - 1);
        renderSymbolSuggestions();
      } else if (event.key === "ArrowUp") {
        event.preventDefault();
        state.activeSuggestion = Math.max(state.activeSuggestion - 1, 0);
        renderSymbolSuggestions();
      } else if (event.key === "Enter") {
        if (state.activeSuggestion >= 0) {
          selectSuggestion(state.activeSuggestion);
        }
      } else if (event.key === "Escape") {
        hideSuggestions();
      }
    });
    els.symbolInput.addEventListener("blur", () => {
      window.setTimeout(hideSuggestions, 120);
    });
    els.symbolSuggest.addEventListener("mousedown", (event) => {
      event.preventDefault();
      const button = event.target.closest("button[data-index]");
      if (button) {
        selectSuggestion(Number(button.dataset.index));
      }
    });
    els.exchangeInput.addEventListener("change", () => {
      const raw = els.symbolInput.value.trim();
      if (/^[A-Z0-9]+\.[A-Z0-9]*$/i.test(raw)) {
        els.symbolInput.value = raw.split(".")[0] + "." + els.exchangeInput.value;
      }
      state.priceEdited = false;
      state.futuresChartManualDate = false;
      clearSelectedMarketData();
      loadSymbolSuggestions();
      loadQuoteForInput().catch((err) => pushLog("warn", "行情刷新失败", err.message));
      scheduleTradeChartLoad(120);
    });
    els.orderForm.addEventListener("submit", submitOrder);
    els.futuresOrderPreviewButton.addEventListener("click", previewFuturesOrder);
    els.orderForm.addEventListener("input", updateRisk);
    els.orderForm.addEventListener("change", updateRisk);
    window.addEventListener("relay-futures-execution-change", () => { if (futuresMarketSelected()) updateRisk(); });
    els.resetOrderButton.addEventListener("click", () => {
      setSymbolFromSecurityID("600000.SH");
      els.qtyInput.value = "100";
      state.priceEdited = false;
      updateSide("B");
      loadQuoteForInput().catch((err) => pushLog("warn", "行情刷新失败", err.message));
      scheduleTradeChartLoad(120);
    });
    if (!testLedger) {
      els.refreshAssetButton.addEventListener("click", () => refreshAccountResource("asset"));
      els.refreshFillsButton.addEventListener("click", () => refreshAccountResource("fills"));
    }
    els.refreshPositionsButton.addEventListener("click", () => refreshAccountResource("positions"));
    els.refreshOrdersButton.addEventListener("click", () => refreshAccountResource("orders"));
    els.queryAssetButton.addEventListener("click", queryPositionsForDate);
    els.queryOrdersButton.addEventListener("click", queryOrdersForDate);
    els.exportAssetButton.addEventListener("click", () => exportAssetPositionsCSV());
    els.assetTradeDate.addEventListener("keydown", (event) => {
      if (event.key === "Enter") {
        queryPositionsForDate();
      }
    });
    els.ordersTradeDate.addEventListener("input", () => {
      if (controls?.paper) renderBlotter();
    });
    els.ordersTradeDate.addEventListener("keydown", (event) => {
      if (event.key === "Enter") {
        queryOrdersForDate();
      }
    });
    els.positionsPrevPage.addEventListener("click", () => gotoPositionsPage("prev"));
    els.positionsNextPage.addEventListener("click", () => gotoPositionsPage("next"));
    els.ordersPrevPage.addEventListener("click", () => {
      const page = state.selectedTab === "fills"
        ? state.fillsPage
        : state.selectedTab === "transfers" ? state.transfersPage : state.ordersPage;
      const loader = state.selectedTab === "fills"
        ? loadFillsOnly
        : state.selectedTab === "transfers" ? loadComponentTransfersOnly : loadOrdersOnly;
      gotoPage(page, "prev", loader);
    });
    els.ordersNextPage.addEventListener("click", () => {
      const page = state.selectedTab === "fills"
        ? state.fillsPage
        : state.selectedTab === "transfers" ? state.transfersPage : state.ordersPage;
      const loader = state.selectedTab === "fills"
        ? loadFillsOnly
        : state.selectedTab === "transfers" ? loadComponentTransfersOnly : loadOrdersOnly;
      gotoPage(page, "next", loader);
    });
    els.loadPerformanceButton.addEventListener("click", () => {
      state.performanceRangeMode = "custom";
      loadPerformance({ defaultRange: false }).catch((err) => showToast(err.message, "error"));
    });
    for (const input of [els.perfDateFrom, els.perfDateTo]) {
      input.addEventListener("input", () => {
        state.performanceRangeMode = "custom";
      });
    }
    els.downloadPerformanceButton.addEventListener("click", downloadPerformanceCSV);
    els.cycleReviewPrev?.addEventListener("click", () => { state.performanceCyclePage--; renderCycleReview(); });
    els.cycleReviewNext?.addEventListener("click", () => { state.performanceCyclePage++; renderCycleReview(); });
    els.cycleDailyPrev?.addEventListener("click", () => { state.performanceCycleDailyPage--; renderCycleDailyReview(); });
    els.cycleDailyNext?.addEventListener("click", () => { state.performanceCycleDailyPage++; renderCycleDailyReview(); });
    els.attributionReviewPrev?.addEventListener("click", () => { state.attributionReviewPage--; renderAttributionReview(); });
    els.attributionReviewNext?.addEventListener("click", () => { state.attributionReviewPage++; renderAttributionReview(); });
    if (els.performanceCapitalReferenceToggle) {
      els.performanceCapitalReferenceToggle.addEventListener("change", () => {
        const zoom = state.performanceChart?.getOption().dataZoom?.[0];
        state.performanceShowCapitalReference = els.performanceCapitalReferenceToggle.checked;
        renderPerformanceChart();
        if (zoom && state.performanceChart) {
          state.performanceChart.dispatchAction({ type: "dataZoom", dataZoomIndex: 0, start: zoom.start, end: zoom.end });
        }
      });
    }
    for (const button of els.performanceTableViewButtons) {
      button.addEventListener("click", () => setPerformanceTableView(button.dataset.performanceTableView));
    }
    els.loadBarsButton.addEventListener("click", () => loadBars().catch((err) => showToast(err.message, "error")));
    els.confirmNAVReconciliationButton.addEventListener("click", () => reviewNAVReconciliation("confirm").catch((err) => showToast(err.message, "error")));
    els.blockNAVReconciliationButton.addEventListener("click", () => reviewNAVReconciliation("block").catch((err) => showToast(err.message, "error")));
    els.loadPerformanceSettingsButton.addEventListener("click", () => loadPerformanceSettings().catch((err) => showToast(err.message, "error")));
    els.previewRepoButton.addEventListener("click", () => calculateReverseRepo(false).catch((err) => showToast(err.message, "error")));
    els.persistRepoButton.addEventListener("click", () => calculateReverseRepo(true).catch((err) => showToast(err.message, "error")));
    els.feeRuleForm.addEventListener("submit", (event) => createFeeRule(event).catch((err) => showToast(err.message, "error")));
    els.cashLedgerForm.addEventListener("submit", (event) => createCashLedgerEntry(event).catch((err) => showToast(err.message, "error")));
    els.navBaselineForm.addEventListener("submit", (event) => createNavBaseline(event).catch((err) => showToast(err.message, "error")));
    els.cashLedgerBody.addEventListener("click", (event) => {
      const confirmButton = event.target.closest("button[data-cash-confirm]");
      if (confirmButton) {
        transitionCashLedger(confirmButton.dataset.cashConfirm, "confirm").catch((err) => showToast(err.message, "error"));
        return;
      }
      const voidButton = event.target.closest("button[data-cash-void]");
      if (voidButton) {
        transitionCashLedger(voidButton.dataset.cashVoid, "void").catch((err) => showToast(err.message, "error"));
      }
    });
    els.reloadChartButton.addEventListener("click", () => {
      loadTradeChartBars({ silent: false })
        .catch((err) => showToast(err.message, "error"))
        .finally(() => scheduleChartAutoRefresh());
    });
    els.chartTradeDateInput.addEventListener("keydown", (event) => {
      if (event.key === "Enter") {
        loadTradeChartBars({ silent: false })
          .catch((err) => showToast(err.message, "error"))
          .finally(() => scheduleChartAutoRefresh());
      }
    });
    els.chartTradeDateInput.addEventListener("input", () => {
      if (futuresMarketSelected()) {
        state.futuresChartManualDate = true;
        state.barsSeq += 1;
      }
    });
    els.futuresBarsScope.addEventListener("change", () => {
      scheduleTradeChartLoad(0);
    });
    els.chartTradeDateInput.addEventListener("blur", () => {
      const tradeDate = compactDate(els.chartTradeDateInput.value);
      if (tradeDate) {
        els.chartTradeDateInput.value = tradeDate;
      }
      scheduleChartAutoRefresh();
    });
    els.barSecurityInput.addEventListener("blur", () => {
      const securityID = normalizeSecurityID(els.barSecurityInput.value);
      if (securityID) {
        els.barSecurityInput.value = securityID;
      }
    });
    els.blotterTabs.addEventListener("click", (event) => {
      const button = event.target.closest("button[data-tab]");
      if (!button) {
        return;
      }
      state.selectedTab = button.dataset.tab;
      renderBlotter();
    });
    els.blotterContent.addEventListener("click", (event) => {
      const row = event.target.closest("tr[data-order-id]");
      if (row) {
        state.selectedOrderID = row.dataset.orderId;
        renderBlotter();
        renderDetail();
      }
      const cancelButton = event.target.closest("button[data-cancel-id]");
      if (cancelButton) {
        event.stopPropagation();
        cancelOrder(cancelButton.dataset.cancelId);
      }
    });
    els.positionsBody.addEventListener("click", (event) => {
      const button = event.target.closest("button[data-sell-security-id]");
      if (button) {
        focusTradeSymbol(button.dataset.sellSecurityId || "", { side: "S" });
        return;
      }
      const row = event.target.closest("tr[data-position-security-id]");
      if (row) {
        focusTradeSymbol(row.dataset.positionSecurityId || "");
      }
    });
    els.closeDetailButton.addEventListener("click", () => {
      state.selectedOrderID = "";
      renderDetail();
      renderBlotter();
    });
  }

  let counterLedgerDate = "";
  function syncCounterDate() {
    if (!testLedger || !controls?.paper) return;
    const day = compactDate(controls.day());
    if (day === counterLedgerDate) return;
    const previous = counterLedgerDate;
    counterLedgerDate = day;
    syncClock();
    // Clear automatic dates on disconnect, but keep manual history filters.
    for (const input of [els.ordersTradeDate, els.assetTradeDate]) {
      if (!input.value || compactDate(input.value) === previous) input.value = day;
    }
    resetLedgerPages();
    if (state.initialized) loadAccountData().catch(err=>showToast(err.message,"error"));
  }

  async function boot() {
    controls = window.createTradeControls?.({
      sendSecurityOrder, newOrderID,
      scope: futuresOnly ? "futures" : testLedger ? "test" : "production",
      account: () => futuresOnly ? byID("futuresAccount").value : state.activeAccount,
      ordersDay: () => {
        const filter = els.ordersTradeDate.value.trim();
        if (!/^(\d{8}|\d{4}-\d{2}-\d{2})$/.test(filter) || compactDate(filter) !== state.loadedOrdersDay) return "";
        return displayDate(filter);
      },
      changed: () => {
        if (!controls?.paper || switchingAccount) return;
        syncCounterDate();
        updateEnvironmentBadge("test");
        updateRisk();
        if (state.selectedTab === "orders") renderBlotter();
      },
      refresh: refreshNow, log: pushLog, toast: showToast
    });
    if (controls?.paper) els.orderForm.noValidate = true;
    if (futuresOnly && controls) byID("futuresAccount").addEventListener("change",controls.reset);
    if (scopedTerminal) {
      window.addEventListener("pageshow", event => { if (event.persisted) window.location.reload(); });
      for (const link of els.viewLinks) link.search = window.location.search;
      for (const input of [els.orderForm, els.batchPasteInput, els.priceInput, els.qtyInput]) input.autocomplete = "off";
    }
    if (testLedger) {
      for (const link of els.viewLinks) if (!ledgerViews.includes(link.dataset.viewLink)) link.hidden = true;
      els.marketSelector.disabled = true;
    }
    if (futuresOnly || testLedger) {
      els.redisStatus.hidden = true;
      els.dbStatus.hidden = true;
    }
    window.addEventListener("relay-futures-account-open", () => {
      setActiveView("trade");
      selectMarket(futuresOnly ? els.marketSelector.value || "DCE" : "SHFE").catch((err) => showToast(err.message, "error"));
    });
    updateEnvironmentBadge(els.environmentBadge && els.environmentBadge.dataset.environment);
    initializeBatchEditor();
    setActiveView(viewFromLocation());
    renderQuote();
    renderDepthBook();
    bindEvents();
    updateClock();
    setInterval(updateClock, 1000);
    try {
      await loadStatus();
      if (futuresOnly) {
        els.marketSelector.querySelector('option[value="stock"]').disabled = true;
        renderAccounts();
        await selectMarket("DCE");
      } else {
        await loadAccounts();
        // Apply the simulator's login date before the initial ledger request.
        if (controls?.paper) await controls.connect();
      }
      connectEventStream();
      if (state.activeView === "trade") {
        await loadQuoteForInput();
      }
      ensurePerformanceDefaults();
      if (state.activeView !== "research") await loadAccountData();
      bindTestQuery();
      state.initialized = true;
      if (state.activeView === "performance" || state.activeView === "snapshots") {
        await loadPerformance();
      } else if (state.activeView === "performance-settings") {
        await loadPerformanceSettings();
      } else if (state.activeView === "trade") {
        if (currentSecurityID()) await loadTradeChartBars({ silent: true });
        scheduleChartAutoRefresh();
      }
      pushLog("info", "交易终端初始化完成");
    } catch (err) {
      state.initialized = true;
      pushLog("error", "初始化失败", err.message);
      showToast("初始化失败：" + err.message, "error");
      renderAll();
    }
    window.setInterval(() => {
      if (testLedger || state.performanceDetailsLoading || !viewUsesLiveAccountData() || state.streamConnected) {
        return;
      }
      loadAccountData().catch((err) => pushLog("error", "轮询刷新失败", err.message));
    }, 3000);
    window.setInterval(() => {
      if (state.performanceDetailsLoading) {
        return;
      }
      loadStatus().catch((err) => pushLog("warn", "状态轮询失败", err.message));
    }, 10000);
    window.setInterval(() => {
      if (state.activeView !== "trade" || state.performanceDetailsLoading || document.hidden) {
        return;
      }
      loadQuoteForInput().catch((err) => pushLog("warn", "行情轮询失败", err.message));
    }, futuresOnly ? 15000 : 5000);
    window.addEventListener("beforeunload", closeTerminalStreams);
  }

  boot();
})();
