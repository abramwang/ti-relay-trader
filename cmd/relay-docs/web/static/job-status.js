(function () {
  const els = {
    serviceStatus: document.getElementById("jobsServiceStatus"),
    tradingPhase: document.getElementById("jobsTradingPhase"),
    dependencies: document.getElementById("jobsDependencies"),
    refreshTime: document.getElementById("jobsRefreshTime"),
    planHint: document.getElementById("jobPlanHint"),
    cards: document.getElementById("jobCards"),
    count: document.getElementById("jobCount"),
    body: document.getElementById("jobRunsBody"),
    reportTitle: document.getElementById("jobReportTitle"),
    report: document.getElementById("jobReport"),
    refresh: document.getElementById("refreshJobs"),
    filter: document.getElementById("jobNameFilter"),
    tradeDate: document.getElementById("reviewTradeDate"),
    exportReview: document.getElementById("exportReview"),
    reviewStatus: document.getElementById("reviewStatus"),
    reviewSummary: document.getElementById("reviewSummary"),
    reviewBody: document.getElementById("reviewAccountsBody"),
  };

  let currentReview = null;

  const knownJobs = [
    { name: "pre_open_init", title: "盘前初始化", expectedTime: "09:01", purpose: "刷新账户并写入日初资产" },
    { name: "post_close_capture", title: "券商收盘捕获", expectedTime: "15:01", purpose: "采集券商资金、持仓、交易和费用快照" },
    { name: "post_close_settlement", title: "盘后结算", expectedTime: "", purpose: "基于券商收盘快照补行情并生成正式对账输入" },
    { name: "performance_daily", title: "每日绩效计算", expectedTime: "", purpose: "盘后结算成功后计算成本账和经济净值质量" },
    { name: "performance_canonical", title: "权威行情复算", expectedTime: "17:10", purpose: "Meridian 日线校准与质量水位到达后重算绩效并审计 Level1 差异" },
  ];
  const expectedRunGraceMinutes = 5;

  function escapeHTML(value) {
    return String(value == null ? "" : value).replace(/[&<>"']/g, (char) => ({
      "&": "&amp;",
      "<": "&lt;",
      ">": "&gt;",
      '"': "&quot;",
      "'": "&#39;",
    }[char]));
  }

  function unwrap(payload) {
    if (payload && payload.ok === true && Object.prototype.hasOwnProperty.call(payload, "data")) {
      return payload.data;
    }
    return payload;
  }

  async function getJSON(path) {
    const response = await fetch(path, { headers: { Accept: "application/json" } });
    const text = await response.text();
    let payload = null;
    try {
      payload = text ? JSON.parse(text) : null;
    } catch (error) {
      throw new Error(`JSON 解析失败: ${error.message}`);
    }
    if (!response.ok || (payload && payload.ok === false)) {
      const message = payload && payload.error ? payload.error.message : response.statusText;
      throw new Error(`${response.status} ${message}`);
    }
    return unwrap(payload);
  }

  function statusLabel(status, skipped) {
    if (skipped) return "skipped";
    return status || "unknown";
  }

  function statusClass(status, skipped) {
    const normalized = statusLabel(status, skipped);
    if (normalized === "succeeded" || normalized === "completed" || normalized === "ok") return "succeeded";
    if (normalized === "running") return "running";
    if (normalized === "failed" || normalized === "error") return "failed";
    if (normalized === "skipped") return "skipped";
    return "";
  }

  function formatTime(value) {
    if (!value) return "--";
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return String(value);
    return date.toLocaleString("zh-CN", {
      timeZone: "Asia/Shanghai",
      hour12: false,
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
    });
  }

  function formatDuration(ms) {
    const value = Number(ms || 0);
    if (!value) return "--";
    if (value < 1000) return `${value} ms`;
    const seconds = value / 1000;
    if (seconds < 60) return `${seconds.toFixed(2)} s`;
    const minutes = Math.floor(seconds / 60);
    return `${minutes}m ${(seconds % 60).toFixed(0)}s`;
  }

  function formatNumber(value, digits) {
    if (value == null || value === "") return "--";
    const number = Number(value);
    if (!Number.isFinite(number)) return "--";
    return number.toLocaleString("zh-CN", {
      minimumFractionDigits: digits,
      maximumFractionDigits: digits,
    });
  }

  function reviewStatusLabel(status) {
    return {
      passed: "通过",
      attention: "待复核",
      blocked: "已阻断",
      pending: "等待结算",
      non_trading: "非交易日",
    }[status] || status || "--";
  }

  function reviewStatusClass(status) {
    if (status === "passed") return "succeeded";
    if (status === "attention" || status === "pending") return "running";
    if (status === "blocked") return "failed";
    if (status === "non_trading") return "skipped";
    return "";
  }

  function dependencySummary(dependencies) {
    if (!dependencies || typeof dependencies !== "object") return "--";
    const entries = Object.entries(dependencies).filter(([name]) => name !== "auto_refresh");
    if (!entries.length) return "--";
    const bad = entries.filter(([, item]) => item && item.status && item.status !== "ok");
    const autoRefresh = dependencies.auto_refresh && dependencies.auto_refresh.status;
    const suffix = autoRefresh === "disabled" ? " · 自动刷新关闭" : "";
    return bad.length ? `${bad.length}/${entries.length} 异常${suffix}` : `${entries.length}/${entries.length} ok${suffix}`;
  }

  function jobTitle(name) {
    const found = knownJobs.find((item) => item.name === name);
    return found ? found.title : name;
  }

  function knownJob(name) {
    return knownJobs.find((item) => item.name === name) || { name, title: name, expectedTime: "", purpose: "" };
  }

  function jobSchedule(status, name) {
    const configured = status && status.jobs && status.jobs[name] ? status.jobs[name] : {};
    const known = knownJob(name);
    const enabled = configured.enabled !== undefined ? configured.enabled : true;
    return {
      name,
      enabled,
      schedule: configured.schedule || "",
      expectedTime: configured.expected_time || known.expectedTime || "",
      trigger: configured.trigger || "",
      dependsOn: configured.depends_on || "",
      upstreamSchedule: configured.upstream_schedule || "",
      upstreamExpectedTime: configured.upstream_expected_time || "",
      readyDeadline: configured.ready_deadline || "",
      retryUntil: configured.retry_until || "",
      timezone: configured.timezone || (status && status.timezone) || "Asia/Shanghai",
      purpose: known.purpose || "",
    };
  }

  function expectedLabel(schedule) {
    if (!schedule.enabled) return "未启用";
    if (schedule.trigger === "job_success" && schedule.dependsOn) {
      return `交易日 ${jobTitle(schedule.dependsOn)}成功后`;
    }
    const time = schedule.expectedTime || "";
    if (time) return `交易日 ${time} ${schedule.timezone || ""}`.trim();
    return schedule.schedule ? `${schedule.schedule} ${schedule.timezone || ""}`.trim() : "--";
  }

  function normalizeDate(value) {
    const digits = String(value || "").replace(/\D/g, "");
    if (digits.length !== 8) return String(value || "");
    return `${digits.slice(0, 4)}-${digits.slice(4, 6)}-${digits.slice(6, 8)}`;
  }

  function isNonTradingDay(status) {
    return status && status.trading_day && status.trading_day.is_trading_day === false;
  }

  function tradingDayLabel(status) {
    const tradingDay = status && status.trading_day || {};
    const parts = [tradingDay.date, tradingDay.phase].filter(Boolean);
    if (tradingDay.is_trading_day === true) {
      parts.push("交易日");
    } else if (tradingDay.is_trading_day === false) {
      parts.push("非交易日");
    }
    const previous = normalizeDate(tradingDay.previous_or_current_trading_date);
    const current = normalizeDate(tradingDay.date);
    if (previous && previous !== current) {
      parts.push(`最近交易日 ${previous}`);
    }
    return parts.join(" / ") || "--";
  }

  function minutesOfDay(value) {
    const match = String(value || "").match(/^(\d{1,2}):(\d{2})$/);
    if (!match) return null;
    const hour = Number(match[1]);
    const minute = Number(match[2]);
    if (!Number.isFinite(hour) || !Number.isFinite(minute)) return null;
    return hour * 60 + minute;
  }

  function currentMinutes(timezone) {
    try {
      const parts = new Intl.DateTimeFormat("en-GB", {
        timeZone: timezone || "Asia/Shanghai",
        hour: "2-digit",
        minute: "2-digit",
        hourCycle: "h23",
      }).formatToParts(new Date());
      const hour = Number(parts.find((part) => part.type === "hour")?.value);
      const minute = Number(parts.find((part) => part.type === "minute")?.value);
      if (Number.isFinite(hour) && Number.isFinite(minute)) return hour * 60 + minute;
    } catch (_error) {
      return null;
    }
    return null;
  }

  function runMatchesTradeDate(run, tradeDate) {
    if (!run || !tradeDate) return false;
    return normalizeDate(run.target_trade_date) === normalizeDate(tradeDate);
  }

  function collapseWatermarkPollRuns(runs) {
    const seen = new Set();
    let collapsedCount = 0;
    const visibleRuns = runs.filter((run) => {
      if (run.job_name !== "performance_canonical" || run.trigger !== "meridian_watermark_poll") return true;
      const key = `${run.job_name}:${normalizeDate(run.target_trade_date)}:${run.trigger}`;
      if (seen.has(key)) {
        collapsedCount += 1;
        return false;
      }
      seen.add(key);
      return true;
    });
    return { runs: visibleRuns, collapsedCount };
  }

  function performanceNeedsReview(run) {
    if (!["performance_daily", "performance_canonical"].includes(run.job_name)) return false;
    const report = run.report || {};
    const quality = report.performance_summary || {};
    return Boolean(report.completed_with_account_issues || quality.blocked > 0 || quality.preview_only > 0 ||
      report.performance_publication_issue_accounts?.length || report.canonical_unverified_accounts?.length ||
      (run.job_name === "performance_canonical" && report.poll_finished && !report.canonical_completed && !report.skipped));
  }

  function dailyState(run, schedule, status, runsByName) {
    if (!schedule.enabled) return { label: "未启用", className: "skipped" };
    const tradeDate = status && status.trading_day && status.trading_day.date;
    if (runMatchesTradeDate(run, tradeDate)) {
      if (run.job_name === "performance_canonical" && run.report && run.report.waiting_for_meridian) {
        return { label: "等待 Meridian 日线", className: "running" };
      }
      const label = statusLabel(run.status, run.skipped);
      if (run.skipped) return { label: "已跳过", className: "skipped" };
      if (["succeeded", "completed", "ok"].includes(label)) {
        return performanceNeedsReview(run)
          ? { label: "已执行 · 待核对", className: "review" }
          : { label: "已完成", className: "succeeded" };
      }
      if (label === "running") return { label: "运行中", className: "running" };
      if (label === "failed" || label === "error") return { label: "失败", className: "failed" };
      return { label, className: statusClass(run.status, run.skipped) };
    }
    if (isNonTradingDay(status)) {
      return { label: "非交易日跳过", className: "skipped" };
    }
    if (schedule.trigger === "job_success" && schedule.dependsOn) {
      const dependency = runsByName && runsByName.get(schedule.dependsOn);
      if (!runMatchesTradeDate(dependency, tradeDate)) {
        return { label: `等待${jobTitle(schedule.dependsOn)}`, className: "running" };
      }
      const dependencyStatus = statusLabel(dependency.status, dependency.skipped);
      if (dependency.skipped) return { label: "依赖已跳过", className: "skipped" };
      if (!["succeeded", "completed", "ok"].includes(dependencyStatus)) {
        return dependencyStatus === "running"
          ? { label: `等待${jobTitle(schedule.dependsOn)}`, className: "running" }
          : { label: "依赖失败", className: "failed" };
      }
      const finishedAt = Date.parse(dependency.finished_at || "");
      if (Number.isFinite(finishedAt) && Date.now() - finishedAt > expectedRunGraceMinutes * 60 * 1000) {
        return { label: "今日未完成", className: "failed" };
      }
      return { label: "等待运行", className: "running" };
    }
    const expected = minutesOfDay(schedule.expectedTime);
    const now = currentMinutes(schedule.timezone);
    if (expected != null && now != null && now < expected) {
      return { label: "等待运行", className: "running" };
    }
    if (expected != null && now != null && now < expected + expectedRunGraceMinutes) {
      return { label: "等待回写", className: "running" };
    }
    return { label: "今日未完成", className: "failed" };
  }

  function currentTradeDate(status) {
    return status && status.trading_day && normalizeDate(status.trading_day.date) || "";
  }

  function sameTradeDate(run, status) {
    return runMatchesTradeDate(run, currentTradeDate(status));
  }

  function compactRunSummary(run) {
    if (!run) return "--";
    const status = statusLabel(run.status, run.skipped);
    const date = run.target_trade_date || "--";
    const start = formatTime(run.started_at);
    return `${date} / ${status} / ${start}`;
  }

  function latestRunsByName(runs) {
    const latest = new Map();
    runs.forEach((run) => {
      const current = latest.get(run.job_name);
      const runTime = Date.parse(run.finished_at || run.started_at || "") || 0;
      const currentTime = Date.parse(current && (current.finished_at || current.started_at) || "") || 0;
      if (!current || runTime > currentTime) latest.set(run.job_name, run);
    });
    return latest;
  }

  function snapshotResult(run) {
    const report = run && run.report;
    if (!report || typeof report !== "object") return null;
    const wrapper = report.settlement_snapshot || report.broker_close_snapshot || report.open_snapshot;
    return wrapper && wrapper.result ? wrapper.result : null;
  }

  function sumAccountSnapshot(accounts, field, scopeField, scope) {
    let sum = 0;
    for (const account of accounts) {
      const snapshot = account?.snapshot || {};
      const value = snapshot[field];
      if (snapshot[scopeField] !== scope || !Number.isSafeInteger(value) || value < 0) return null;
      if (field === "complete_fees_count" && value > snapshot.fees_count) return null;
      if (field === "non_terminal_orders" && value > snapshot.orders_count) return null;
      sum += value;
      if (!Number.isSafeInteger(sum)) return null;
    }
    return sum;
  }

  function reviewCount(snapshot, field) {
    const value = snapshot[field];
    if (!Number.isSafeInteger(value) || value < 0) return "--";
    const source = snapshot.count_sources?.[field];
    if (source === "snapshot") return formatNumber(value, 0);
    if (source === "sample") return `样本 ${formatNumber(value, 0)}`;
    if (source === "ledger_pages_complete") return `账本 ${formatNumber(value, 0)}`;
    return "--";
  }

  function accountErrorCountFromList(accounts) {
    if (!Array.isArray(accounts)) return 0;
    return accounts.reduce((total, account) => total + (Array.isArray(account.errors) && account.errors.length ? 1 : 0), 0);
  }

  function accountErrorCount(run) {
    if (!run || !run.report) return 0;
    const report = run.report;
    const snapshot = snapshotResult(run);
    const snapshotCount = snapshot && Number(snapshot.account_error_count || 0);
    if (snapshotCount) return snapshotCount;
    const reportCount = Number(report.account_error_count || 0);
    if (reportCount) return reportCount;
    return accountErrorCountFromList(report.accounts) || accountErrorCountFromList(snapshot && snapshot.accounts);
  }

  function accountErrorSummary(run) {
    const count = accountErrorCount(run);
    if (!count) return "";
    const reportErrors = run && run.report && Array.isArray(run.report.account_errors) ? run.report.account_errors : [];
    const first = reportErrors.find((item) => item && item.account_id && Array.isArray(item.errors) && item.errors.length);
    if (first) return `账户异常 ${count}: ${first.account_id} ${first.errors[0]}`;
    const snapshot = snapshotResult(run);
    const accounts = snapshot && Array.isArray(snapshot.accounts) ? snapshot.accounts : [];
    const item = accounts.find((account) => account && account.account_id && Array.isArray(account.errors) && account.errors.length);
    if (item) return `账户异常 ${count}: ${item.account_id} ${item.errors[0]}`;
    return `账户异常 ${count}`;
  }

  function alertDelivery(run) {
    const value = run && run.report && run.report.alert_delivery;
    return value && typeof value === "object" ? value : null;
  }

  function alertDeliveryView(run) {
    const delivery = alertDelivery(run);
    if (!delivery) return { label: "--", className: "" };
    const status = delivery.status || "unknown";
    if (status === "delivered") return { label: `已通知${delivery.attempts > 1 ? ` (${delivery.attempts}次)` : ""}`, className: "succeeded" };
    if (status === "not_required") {
      return { label: "未检测到告警", className: "skipped" };
    }
    if (status === "suppressed") return { label: "演练已抑制", className: "skipped" };
    if (status === "disabled") {
      return {
        label: "检测到告警 · 未配置外部通知",
        className: delivery.severity === "critical" ? "failed" : "running",
      };
    }
    if (status === "misconfigured") return { label: "告警配置不完整", className: "failed" };
    if (status === "failed") return { label: "通知失败", className: "failed" };
    return { label: status, className: "" };
  }

  function finalResult(run, schedule = {}) {
    if (!run) return "--";
    const report = run.report || {};
    if (run.job_name === "performance_canonical" && report.blocked_by_meridian) {
      const poll = report.watermark_poll || {};
      return `Meridian 权威日线未就绪 · 已超过 ${poll.retry_until || schedule.retryUntil || "重试截止时间"}`;
    }
    if (run.job_name === "performance_canonical" && report.waiting_for_meridian) {
      const watermark = report.meridian_watermark || {};
      const published = Array.isArray(watermark.required_datasets)
        ? watermark.required_datasets.map((item) => Number(item.published_watermark || 0)).filter(Boolean)
        : [];
      const latest = published.length ? Math.min(...published) : 0;
      const window = [];
      if (schedule.readyDeadline) window.push(`上游 SLA ${schedule.readyDeadline}`);
      if (schedule.retryUntil) window.push(`Relay 重试至 ${schedule.retryUntil}`);
      const suffix = window.length ? ` · 正常等待（${window.join("，")}）` : "";
      return `等待 Meridian 权威日线 · 目标 ${watermark.requested_trade_date || "--"} · 当前 ${latest || "--"}${suffix}`;
    }
    if (report.skipped) return report.skip_reason || "skipped";
    const snapshot = snapshotResult(run);
    const parts = [];
    if (run.job_name === "performance_canonical" && report.comparison_summary) {
      const comparison = report.comparison_summary;
      if (Array.isArray(report.canonical_verified_accounts)) {
        parts.push(`权威核验 ${report.canonical_verified_accounts.length}`);
        if (report.canonical_unverified_accounts?.length) parts.push(`未通过 ${report.canonical_unverified_accounts.length}`);
      } else {
        parts.push(report.canonical_completed && !performanceNeedsReview(run) ? "权威复算完成" : "权威复算未完成");
      }
      if (comparison.compared_accounts > 0) {
        parts.push(`对比 ${Number(comparison.compared_accounts)}`);
        parts.push(`变化 ${Number(comparison.changed_accounts || 0)}`);
        parts.push(`最大差额 ${formatNumber(comparison.max_abs_close_economic_nav_delta, 2)}`);
      }
      if (Array.isArray(comparison.warning_accounts) && comparison.warning_accounts.length) {
        parts.push(`超阈值 ${comparison.warning_accounts.length}`);
      }
      if (!report.performance_summary) return parts.join(" · ");
    }
    const performance = report.performance_summary;
    if (performance && typeof performance === "object") {
      parts.push(`试算正常 ${Number(performance.ready || 0)}`);
      if (Number(performance.attention || 0)) parts.push(`关注 ${Number(performance.attention)}`);
      const blocked = report.publication_summary?.business_blocked ?? performance.blocked;
      if (Number(blocked || 0)) parts.push(`阻断 ${Number(blocked)}`);
      if (Number(performance.not_applicable || 0)) parts.push(`不适用 ${Number(performance.not_applicable)}`);
      const publication = report.publication_summary;
      if (publication) {
        if (publication.review_errors) parts.push(`复核异常 ${Number(publication.review_errors)}`);
        parts.push(`已确认发布 ${Number(publication.published)}`);
        if (publication.created) parts.push(`新建 ${Number(publication.created)}`);
        if (publication.reused) parts.push(`复用 ${Number(publication.reused)}`);
        if (publication.existing) parts.push(`已有 ${Number(publication.existing)}`);
        if (publication.missing) parts.push(`无净值 ${Number(publication.missing)}`);
        if (publication.unknown) parts.push(`读取未知 ${Number(publication.unknown)}`);
        if (publication.unverified) parts.push(`回执不符 ${Number(publication.unverified)}`);
        if (publication.write_unknown) parts.push(`写入未知 ${Number(publication.write_unknown)}`);
      } else if (performance.published !== undefined) {
        parts.push(`已发布 ${Number(performance.published)}`);
      }
      if (Number(performance.preview_only || 0)) parts.push(`仅试算 ${Number(performance.preview_only)}`);
      return parts.join(" · ");
    }
    const accounts = Array.isArray(report.accounts) ? report.accounts : [];
    const selected = report.selected_account_ids;
    const ids = new Set(accounts.map(row => row?.account_id));
    const missingScope = selected !== undefined && (!Array.isArray(selected)
      || selected.length !== accounts.length || ids.size !== accounts.length
      || new Set(selected).size !== selected.length || selected.some(id => !id || !ids.has(id)));
    const accountErrors = accountErrorCount(run);
    const captureOnly = snapshot && (snapshot.snapshot_only || snapshot.snapshot_type === "broker_close"
      || run.job_name === "post_close_capture");
    if (snapshot) {
      if (Array.isArray(snapshot.accounts)) parts.push(`账户 ${snapshot.accounts.length}`);
      if (snapshot.asset_snapshots !== undefined) parts.push(`资产快照 ${snapshot.asset_snapshots}`);
      if (snapshot.position_snapshots !== undefined) parts.push(`持仓快照 ${snapshot.position_snapshots}`);
      if (!captureOnly && !missingScope && !accountErrors && snapshot.status !== "failed" && !snapshot.dry_run) {
        if (snapshot.orders_count != null) parts.push(`订单 ${snapshot.orders_count}`);
        if (snapshot.fills_count != null) parts.push(`成交 ${snapshot.fills_count}`);
        if (snapshot.non_terminal_orders != null) parts.push(`未终态 ${snapshot.non_terminal_orders}`);
        if (snapshot.reconciliation_breaks != null) parts.push(`差异 ${snapshot.reconciliation_breaks}`);
      }
    } else if (accounts.length) {
      parts.push(`账户 ${accounts.length}`);
    }
    if (missingScope) {
      parts.push("账户范围未核实");
    } else if ((!snapshot || captureOnly) && accounts.length) {
      if (!snapshot) {
        const positions = sumAccountSnapshot(accounts, "positions_count", "positions_scope", "ledger_pages_complete");
        parts.push(`账本持仓 ${formatNumber(positions, 0)}`);
      }
      // Old jobs sampled activity. Never add those rows to a paged ledger total.
      for (const [kind, label] of [["orders", "订单"], ["fills", "成交"]]) {
        const field = kind + "_scope";
        const sample = accounts.some(a => a?.snapshot?.[field] === "sample");
        const scope = sample ? "sample" : "ledger_pages_complete";
        const total = sumAccountSnapshot(accounts, kind + "_count", field, scope);
        parts.push(`${sample ? label + "样本" : "账本" + label} ${formatNumber(total, 0)}`);
        if (kind === "orders" && total != null) {
          const active = sumAccountSnapshot(accounts, "non_terminal_orders", field, scope);
          if (active || !sample) parts.push(`${sample ? "样本" : "账本"}未终态 ${formatNumber(active, 0)}`);
        }
      }
      if (run.job_name === "post_close_capture") {
        const total = sumAccountSnapshot(accounts, "fees_count", "fees_scope", "ledger_pages_complete");
        const complete = sumAccountSnapshot(accounts, "complete_fees_count", "fees_scope", "ledger_pages_complete");
        parts.push(complete != null && total != null && complete <= total
          ? `费用完整 ${formatNumber(complete, 0)}/${formatNumber(total, 0)}` : "费用未核实");
      }
    }
    if (accountErrors) parts.push(`账户异常 ${accountErrors}`);
    return parts.join(" · ") || snapshot?.status || "--";
  }

  function renderOverview(status) {
    els.serviceStatus.textContent = status.status || "--";
    els.tradingPhase.textContent = tradingDayLabel(status);
    els.dependencies.textContent = dependencySummary(status.dependencies);
    els.refreshTime.textContent = formatTime(new Date().toISOString());
    if (els.planHint) {
      const tradingDay = status && status.trading_day || {};
      const current = currentTradeDate(status) || "--";
      const previous = normalizeDate(tradingDay.previous_or_current_trading_date);
      if (isNonTradingDay(status)) {
        els.planHint.textContent = `当前日期 ${current} 非交易日 · 交易日任务跳过 · 最近交易日 ${previous || "--"}`;
      } else {
        els.planHint.textContent = `当前交易日 ${current} · ${status.timezone || "Asia/Shanghai"}`;
      }
    }
  }

  function renderCards(statusView, runs) {
    const byName = latestRunsByName(runs);
    const names = [...knownJobs.map((item) => item.name), ...runs.map((run) => run.job_name)]
      .filter((name, index, array) => name && array.indexOf(name) === index);
    els.cards.innerHTML = names.map((name) => {
      const latestRun = byName.get(name);
      const todayRun = sameTradeDate(latestRun, statusView) ? latestRun : null;
      const schedule = jobSchedule(statusView, name);
      const state = dailyState(todayRun, schedule, statusView, byName);
      const status = todayRun ? statusLabel(todayRun.status, todayRun.skipped) : "";
      const upstreamWindow = schedule.upstreamExpectedTime || schedule.readyDeadline
        ? `Meridian ${schedule.upstreamExpectedTime || "--"} 启动${schedule.readyDeadline ? ` · SLA ${schedule.readyDeadline}` : ""}`
        : "";
      return `
        <article class="job-card">
          <div class="job-card-top">
            <h2>${escapeHTML(jobTitle(name))}</h2>
            <span class="status-badge ${escapeHTML(state.className || statusClass(todayRun && todayRun.status, todayRun && todayRun.skipped))}">${escapeHTML(state.label || status)}</span>
          </div>
          <p class="job-purpose">${escapeHTML(schedule.purpose || "--")}</p>
          <dl>
            <div><dt>计划时间</dt><dd>${escapeHTML(expectedLabel(schedule))}</dd></div>
            <div><dt>触发方式</dt><dd>${escapeHTML(schedule.trigger === "job_success" ? "上游任务成功" : (schedule.schedule || "--"))}</dd></div>
            ${upstreamWindow ? `<div><dt>上游窗口</dt><dd>${escapeHTML(upstreamWindow)}</dd></div>` : ""}
            ${schedule.retryUntil ? `<div><dt>重试截止</dt><dd>${escapeHTML(`${schedule.retryUntil} ${schedule.timezone || ""}`.trim())}</dd></div>` : ""}
            <div><dt>所选日期</dt><dd>${escapeHTML(currentTradeDate(statusView) || "--")}</dd></div>
            <div><dt>本次运行</dt><dd>${escapeHTML(todayRun ? compactRunSummary(todayRun) : "--")}</dd></div>
            <div class="wide"><dt>上次运行记录</dt><dd>${escapeHTML(compactRunSummary(latestRun))}</dd></div>
            <div class="wide"><dt>运行结果</dt><dd>${escapeHTML(todayRun ? finalResult(todayRun, schedule) : "--")}</dd></div>
            <div class="wide"><dt>告警通知</dt><dd>${escapeHTML(todayRun ? alertDeliveryView(todayRun).label : "--")}</dd></div>
          </dl>
        </article>`;
    }).join("");
  }

  function renderTable(statusView, runs, collapsedCount = 0) {
    els.count.textContent = collapsedCount > 0
      ? `${runs.length} 条 · 已合并 ${collapsedCount} 次重复水位轮询`
      : `${runs.length} 条`;
    if (!runs.length) {
      els.body.innerHTML = '<tr><td colspan="10">暂无任务运行记录</td></tr>';
      return;
    }
    els.body.innerHTML = runs.map((run, index) => {
      const schedule = jobSchedule(statusView, run.job_name);
      const waitingForMeridian = run.job_name === "performance_canonical" && run.report && run.report.waiting_for_meridian;
      const label = statusLabel(run.status, run.skipped);
      const review = ["succeeded", "completed", "ok"].includes(label) && performanceNeedsReview(run);
      const status = waitingForMeridian ? "waiting" : review ? "已执行 · 待核对" : label;
      const runStatusClass = waitingForMeridian ? "running" : review ? "review" : statusClass(run.status, run.skipped);
      const alert = alertDeliveryView(run);
      const error = run.error_summary || accountErrorSummary(run) || (Array.isArray(run.report && run.report.errors) ? run.report.errors.join("; ") : "");
      return `
        <tr data-index="${index}">
          <td>${escapeHTML(jobTitle(run.job_name))}<br><code>${escapeHTML(run.run_id || "")}</code></td>
          <td><span class="status-badge ${runStatusClass}">${escapeHTML(status)}</span></td>
          <td>${escapeHTML(run.target_trade_date || "--")}</td>
          <td>${escapeHTML(run.trigger || "--")}</td>
          <td>${escapeHTML(formatTime(run.started_at))}</td>
          <td>${escapeHTML(formatTime(run.finished_at))}</td>
          <td>${escapeHTML(formatDuration(run.duration_ms))}</td>
          <td class="job-result-cell">${escapeHTML(finalResult(run, schedule))}</td>
          <td><span class="status-badge ${escapeHTML(alert.className)}">${escapeHTML(alert.label)}</span></td>
          <td class="job-error-cell">${escapeHTML(error || "--")}</td>
        </tr>`;
    }).join("");
    els.body.querySelectorAll("tr[data-index]").forEach((row) => {
      row.addEventListener("click", () => {
        const run = runs[Number(row.getAttribute("data-index"))];
        renderReport(run);
      });
    });
    renderReport(runs[0]);
  }

  function reviewOrderSamples(coverage) {
    const samples = coverage?.order_samples;
    if (!Array.isArray(samples) || !samples.length) return "";
    const total = coverage.timing_or_fee_orders;
    const shown = total > samples.length ? `最近 ${samples.length} / ${total} 笔` : `${samples.length} 笔`;
    const rows = samples.map((order) => {
      // Each cutoff selects a suffix of the same order's executions.
      const cutoffs = new Map();
      for (const [label, count] of [
        ["资金观测", order.fills_after_cash],
        ["成交末页", coverage.fill_reply && order.fills_after_fill_reply],
        ["费用观测", coverage.fees && order.fills_after_fees],
      ]) {
        if (count > 0) cutoffs.set(count, [...(cutoffs.get(count) || []), label]);
      }
      const gaps = Array.from(cutoffs, ([count, labels]) => `${count} 笔成交晚于${labels.join("、")}`);
      if (coverage.fees && order.fee_gap === "no_complete_fee") gaps.push("无完整费用记录");
      if (coverage.fees && order.fee_gap === "before_last_fill") gaps.push("费用早于最后成交");
      const clock = formatTime(order.last_matched_at).split(" ").pop();
      return `<div class="review-order">
        <code>${escapeHTML(order.check_code)}</code><span>末笔 ${escapeHTML(clock)}</span>
        <div>${escapeHTML(gaps.join(" · "))}</div>
      </div>`;
    }).join("");
    return `<div class="review-orders"><strong>委托核对码 · ${escapeHTML(shown)}</strong>${rows}</div>`;
  }

  function reviewReplyOnly(reply) {
    const samples = reply?.reply_only_samples;
    if (!(reply?.reply_only > 0) || !Array.isArray(samples) || !samples.length) return "";
    const shown = reply.reply_only_orders > samples.length
      ? `前 ${samples.length} / ${reply.reply_only_orders} 笔委托` : `${samples.length} 笔委托`;
    const rows = samples.map(order => {
      const facts = [];
      if (order.etf_purchases > 0) facts.push(`ETF 申购 ${order.etf_purchases} 行`);
      if (order.etf_redemptions > 0) facts.push(`ETF 赎回 ${order.etf_redemptions} 行`);
      if (order.missing_symbol > 0) facts.push(`缺证券代码 ${order.missing_symbol} 行`);
      return `<div class="review-order">
        <code>${escapeHTML(order.check_code)}</code><span>${escapeHTML(order.rows)} 行</span>
        ${facts.length ? `<div>${escapeHTML(facts.join(" · "))}</div>` : ""}
      </div>`;
    }).join("");
    return `<div class="review-orders"><strong>仅成交查询有记录 · ${escapeHTML(shown)}</strong>${rows}</div>`;
  }

  function reviewIssues(account, day, expanded) {
    const issues = Array.isArray(account.issues) ? account.issues : [];
    const messages = issues.map((item) => item.message || item.code).filter(Boolean);
    const coverage = account.close_coverage;
    const gap = issues.find((item) => item.source === "close_coverage");
    if (!gap) {
      return `<td title="${escapeHTML(messages.join("; "))}">${escapeHTML(messages.slice(0, 2).join("; ") || "--")}</td>`;
    }
    const critical = account.status === "blocked" && issues.find((item) => item.severity === "critical");
    const gapLabel = coverage?.cash?.later_fills > 0
      ? `资金观测后 ${coverage.cash.later_fills} 笔成交`
      : gap.message || gap.code;
    const brief = critical ? critical.message || critical.code : gapLabel;
    const clocks = coverage ? [
      ["资金", coverage.cash?.observed_at],
      ["成交末页", coverage.fill_reply?.observed_at],
      ["费用", coverage.fees?.observed_at],
      ["最后成交", coverage.last_matched_at],
    ].map(([label, value]) => {
      const clock = value ? formatTime(value).split(" ").pop() : "未核实";
      return `<span>${label} ${escapeHTML(clock)}</span>`;
    }).join("") : "";
    const key = JSON.stringify([day, account.account_id, coverage?.capture_run_id]);
    return `<td class="review-gaps"><details data-review-key="${escapeHTML(key)}"${expanded.has(key) ? " open" : ""}>
      <summary>${escapeHTML(brief)} · ${messages.length} 项</summary>
      ${clocks ? `<div class="review-clocks">${clocks}</div>` : ""}
      ${reviewReplyOnly(coverage?.fill_reply)}
      ${reviewOrderSamples(coverage)}
      <ul>${messages.map((message) => `<li>${escapeHTML(message)}</li>`).join("")}</ul>
    </details></td>`;
  }

  function renderReview(report) {
    currentReview = report || null;
    const summary = report && report.summary || {};
    els.reviewStatus.innerHTML = report
      ? `<span class="status-badge ${escapeHTML(reviewStatusClass(report.status))}">${escapeHTML(reviewStatusLabel(report.status))}</span> · ${escapeHTML(report.trade_date || "--")}`
      : "--";
    const metrics = [
      ["账户", summary.reviewed_accounts, summary.configured_accounts],
      ["通过", summary.passed_accounts],
      ["待复核", summary.attention_accounts],
      ["阻断", summary.blocked_accounts],
      ["未完成", summary.pending_accounts],
      ["开放差异", summary.open_breaks],
    ];
    els.reviewSummary.innerHTML = metrics.map(([label, value, total]) => `
      <div><span>${escapeHTML(label)}</span><strong>${escapeHTML(value == null ? "0" : value)}${total == null ? "" : ` / ${escapeHTML(total)}`}</strong></div>
    `).join("");
    const accounts = report && Array.isArray(report.accounts) ? report.accounts : [];
    if (!accounts.length) {
      els.reviewBody.innerHTML = '<tr><td colspan="10">暂无账户复核记录</td></tr>';
      return;
    }
    const expanded = new Set(Array.from(els.reviewBody.querySelectorAll("details[open]"), (el) => el.dataset.reviewKey));
    els.reviewBody.innerHTML = accounts.map((account, index) => {
      const openAsset = account.open && account.open.asset || {};
      const closeAsset = account.close && account.close.asset || {};
      const close = account.close || {};
      const openBreaks = (Array.isArray(account.breaks) ? account.breaks : []).filter((item) => item.status === "open").length;
      return `
        <tr data-review-index="${index}">
          <td><strong>${escapeHTML(account.alias || account.account_id)}</strong><br><code>${escapeHTML(account.account_id)}</code></td>
          <td><span class="status-badge ${escapeHTML(reviewStatusClass(account.status))}">${escapeHTML(reviewStatusLabel(account.status))}</span></td>
          <td data-label="日初总资产">${escapeHTML(formatNumber(openAsset.net_asset, 2))}</td>
          <td data-label="日终总资产">${escapeHTML(formatNumber(closeAsset.net_asset, 2))}</td>
          <td data-label="日终持仓">${escapeHTML(reviewCount(close, "positions_count"))}</td>
          <td data-label="订单">${escapeHTML(reviewCount(close, "orders_count"))}</td>
          <td data-label="成交">${escapeHTML(reviewCount(close, "fills_count"))}</td>
          <td data-label="采集时未终态">${escapeHTML(reviewCount(close, "non_terminal_orders"))}</td>
          <td data-label="待处理差异">${escapeHTML(formatNumber(openBreaks, 0))}</td>
          ${reviewIssues(account, report.trade_date, expanded)}
        </tr>`;
    }).join("");
    els.reviewBody.querySelectorAll("tr[data-review-index]").forEach((row) => {
      row.addEventListener("click", () => {
        const account = accounts[Number(row.getAttribute("data-review-index"))];
        els.reportTitle.textContent = `账户复核 / ${account.account_id}`;
        els.report.textContent = JSON.stringify(account, null, 2);
      });
    });
  }

  function renderReport(run) {
    if (!run) {
      els.reportTitle.textContent = "选择一条记录查看 report_json";
      els.report.textContent = "暂无报告";
      return;
    }
    els.reportTitle.textContent = `${jobTitle(run.job_name)} / ${run.run_id}`;
    els.report.textContent = JSON.stringify(run.report || run, null, 2);
  }

  function renderError(error) {
    els.cards.innerHTML = `<article class="job-card"><div class="job-card-top"><h2>加载失败</h2><span class="status-badge failed">failed</span></div><p>${escapeHTML(error.message)}</p></article>`;
    els.body.innerHTML = `<tr><td colspan="10">${escapeHTML(error.message)}</td></tr>`;
    els.reviewBody.innerHTML = `<tr><td colspan="10">${escapeHTML(error.message)}</td></tr>`;
  }

  function simulationJobCells(data, account, name, day, status) {
    const scope = data.scope;
    if (scope?.environment !== "test" || scope.asset_class !== "securities" || scope.job_name !== name ||
        scope.account_ids?.length !== 1 || scope.account_ids[0] !== account || !Array.isArray(data.runs) ||
        data.runs.length !== data.count || data.runs.length > 1) throw new Error("任务范围不匹配");
    const run = data.runs[0];
    const valuation = name === "post_close_settlement";
    const schedule = jobSchedule({}, name);
    if (run && (!runMatchesTradeDate(run, day) || run.job_name !== name)) throw new Error("任务日期不匹配");
    const view = {...status, trading_day: {date: day}};
    if (currentTradeDate(status) === day) view.trading_day = status.trading_day;
    let state = dailyState(run, schedule, view);
    if (valuation && !run && !isNonTradingDay(view)) {
      state = {className:"skipped", label:"暂无估值记录"};
    } else if (!run && (currentTradeDate(status) !== day || typeof status.trading_day?.is_trading_day !== "boolean")) {
      state = {className:"skipped", label:"暂无记录"};
    } else if (!run && state.label === "今日未完成") {
      state = {className:"review", label:"未见回写"};
    }
    const snapshot = valuation ? run?.report?.settlement_snapshot?.result : snapshotResult(run);
    const collection = !valuation && !run && data.collection;
    const capture = valuation && run?.report?.capture_run_id;
    if (valuation && state.className === "succeeded" &&
        (snapshot?.snapshot_type !== "close" || snapshot.input_snapshot_type !== "broker_close" ||
         snapshot.status !== "completed" || !capture || snapshot.run_id !== run.run_id)) {
      state = {className:"review", label:"估值待核对"};
    }
    if (collection) {
      if (collection.state === "unavailable") throw new Error("采集状态不可用");
      if (collection.trade_date !== day || !["collected", "incomplete"].includes(collection.state)) throw new Error("采集记录不匹配");
      state = {className: "review", label: collection.state === "collected" ? "快照未确认" : "回包未齐"};
    }
    let summary = run?.error_summary || "--";
    const count = n => Number.isSafeInteger(n) && n >= 0 ? n : "--";
    if (snapshot && !run.error_summary) {
      summary = `资金 ${count(snapshot.asset_snapshots)} 条 · 持仓 ${count(snapshot.position_snapshots)} 行`;
    } else if (collection?.state === "collected") {
      summary = `回包：资金 ${count(collection.asset_rows)} 条 · 持仓 ${count(collection.position_rows)} 行`;
    }
    const clock = t => !t || t.startsWith("0001-") ? "--" : formatTime(t).split(" ").pop();
    return `<td><span class="status-badge ${escapeHTML(state.className)}">${escapeHTML(state.label)}</span></td>
      <td>${escapeHTML(clock(run?.started_at || collection?.started_at))}</td><td>${escapeHTML(clock(run?.finished_at))}</td>
      <td>${escapeHTML(summary)}</td><td><code>${escapeHTML(run?.run_id || collection?.batch || "--")}</code>
      ${capture ? `<br>来源 <code>${escapeHTML(capture)}</code>` : ""}</td>`;
  }

  async function loadSimulationJobs(status, day, filter, request) {
    const body = document.getElementById("simulationJobBody");
    if (!body || !day) return;
    document.getElementById("simulationJobDate").textContent = day;
    const names = filter.split(",").map(s => s.trim());
    await Promise.all(Array.from(body.querySelectorAll("tr[data-job]"), async row => {
      const {account, job} = row.dataset;
      row.hidden = !!filter && !names.includes(job);
      if (row.hidden) return;
      const update = html => {
        if (request !== jobsRequest || els.tradeDate.value !== day) return;
        while (row.cells.length > 3) row.deleteCell(3);
        row.insertAdjacentHTML("beforeend", html);
        row.dataset.day = day;
      };
      if (row.dataset.day !== day) update('<td colspan="5">读取中...</td>');
      const params = new URLSearchParams({account_ids: account, trade_date: day, limit:"1"});
      try {
        const data = await getJSON(`/v1/jobs/${encodeURIComponent(job)}/runs?${params}`);
        update(simulationJobCells(data, account, job, day, status));
      } catch {
        update('<td colspan="5"><span class="status-badge failed">读取失败</span></td>');
      }
    }));
  }

  let jobsRequest = 0;
  async function loadJobs() {
    const request = ++jobsRequest;
    els.refresh.disabled = true;
    try {
      const status = await getJSON("/v1/status").catch(() => null);
      if (request !== jobsRequest) return;
      const tradingDay = status && status.trading_day || {};
      if (!els.tradeDate.value) {
        const fallback = tradingDay.is_trading_day === false
          ? normalizeDate(tradingDay.previous_or_current_trading_date)
          : normalizeDate(tradingDay.date);
        els.tradeDate.value = fallback || new Intl.DateTimeFormat("sv-SE", {timeZone: "Asia/Shanghai"}).format(new Date());
      }
      const filter = els.filter.value.trim();
      loadSimulationJobs(status || {}, els.tradeDate.value, filter, request);
      if (!status) throw new Error("服务状态不可用");
      const params = new URLSearchParams();
      if (filter) params.set("job_name", filter);
      if (els.tradeDate.value) params.set("trade_date", els.tradeDate.value);
      params.set("limit", "100");
      const reviewParams = new URLSearchParams();
      if (els.tradeDate.value) reviewParams.set("trade_date", els.tradeDate.value);
      const [jobs, review] = await Promise.all([
        getJSON(`/v1/jobs/runs?${params.toString()}`),
        getJSON(`/v1/reconciliations/review-report?${reviewParams.toString()}`),
      ]);
      if (request !== jobsRequest) return;
      const rawRuns = Array.isArray(jobs.runs) ? jobs.runs : [];
      const collapsed = collapseWatermarkPollRuns(rawRuns);
      const runs = collapsed.runs;
      const scopedStatus = {
        ...status,
        trading_day: { ...(status.trading_day || {}), date: els.tradeDate.value || (status.trading_day || {}).date, is_trading_day: true },
      };
      renderOverview(status);
      renderCards(scopedStatus, runs);
      renderTable(status, runs, collapsed.collapsedCount);
      renderReview(review);
    } catch (error) {
      if (request === jobsRequest) renderError(error);
    } finally {
      if (request === jobsRequest) els.refresh.disabled = false;
    }
  }

  els.refresh.addEventListener("click", loadJobs);
  els.filter.addEventListener("keydown", (event) => {
    if (event.key === "Enter") {
      event.preventDefault();
      loadJobs();
    }
  });
  els.tradeDate.addEventListener("change", loadJobs);
  els.exportReview.addEventListener("click", () => {
    if (!currentReview) return;
    const blob = new Blob([`${JSON.stringify(currentReview, null, 2)}\n`], { type: "application/json;charset=utf-8" });
    const link = document.createElement("a");
    link.href = URL.createObjectURL(blob);
    link.download = `relay-daily-review-${currentReview.trade_date || "report"}.json`;
    link.click();
    URL.revokeObjectURL(link.href);
  });
  loadJobs();
  window.setInterval(loadJobs, 30000);
}());
