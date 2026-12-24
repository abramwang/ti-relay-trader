# relay Python SDK 当前实现

账户接入：`2026-12-24`。本轮安装包为 `0.1.53`，已启用普通仿真单户读取，见[调用方兼容性与切换条件](SDK_ACCOUNT_MIGRATION_20261215.md)。[Chronos 统一接入](CHRONOS_UNIFIED_SECURITIES_HANDOFF_20261221.md)沿用实盘证券客户端与方法，不新增仿真 SDK。文中示例账号不代表当前主站已接管该户。

## 目标

relay 交易接口已封装 Python SDK，供策略开发和研究联调使用。

SDK 的定位：

1. 面向策略的所有对外功能必须由 SDK 公开方法完整覆盖，含必需参数、回执、错误与核验路径。接口说明用于核对协议，不要求调用方另写 HTTP 过渡实现。
2. 只调用 relay 9092 标准 API，不绕过 relay 账表、风控、状态机或审计链路。
3. 统一处理 `gateway_order_id`、`client_order_id`、`idempotency_key`、请求追踪和错误码。
4. 明确区分“命令已接受”和“订单最终完成”，不隐藏实盘交易异步语义。
5. 同时支持实盘账户和券商测试环境账户，使用同一套方法；历史行情模拟撮合由回测引擎负责，不放在 SDK 交易接口中。

## 当前状态

0.1.49 条件提交和原键查询共用 `account_id`、`expected_environment`（`test` 或 `production`）。来自调用方配置并随原单保存，恢复时不得从当前选择或返回路由推断。省略环境仍只认仿真；这不是实盘授权。普通委托不传该参数。

源码包位于 `sdk/python/relay_sdk`，源码版本 `0.1.53`。使用[账户统一预留](TRADING_API_SCHEMA.md#账户统一预留)时，单笔最低 0.1.52，逐笔提交序列最低 0.1.53。旧批量单合同不变。

已发布 0.1.50 新增[条件单撤单发布凭证只读取回](CHRONOS_UNIFIED_SECURITIES_HANDOFF_20261221.md#撤单发布凭证恢复)，仅在门户与单户均声明 `orders.cancel_intent_lookup.v1` 后启用；不改 0.1.49 提交或恢复行为。以下为已上线能力。新增[当日盘前基线](CHRONOS_UNIFIED_SECURITIES_HANDOFF_20261221.md#12月22日盘前调仓接线)，不要求昨日收盘持仓。0.1.48 新增 `submit_order(condition=...)` 和 `get_order_intent(idempotency_key=...)`。仅在门户和账户均声明条件报单及原键取回能力时使用，见[串行接入示例](CHRONOS_UNIFIED_SECURITIES_HANDOFF_20261221.md#条件单笔与原命令取回)。不带条件的存量调用不变。当前实现不依赖第三方 Python 包，使用标准库 HTTP 客户端，便于策略机在内网环境直接 editable 安装或通过 tar.gz 包安装。

0.1.44 `client.list_accounts()` 返回的 `Account` 包含 `environment`、`asset_class` 和可选 `performance_enabled`。旧服务未提供时分别为空字符串、空字符串和 None。账户目录不是下单授权，筛选不会更改后续请求的账户。

```python
accounts = client.list_accounts()  # 分组服务默认实盘；旧单环境服务仍返回自身环境
paper = client.list_accounts(environment="test", asset_class="securities")
catalog = client.list_accounts(environment="all")  # 显式列出所有证券账户，含停用户
```

显式筛选需要支持[目录范围回显](TRADING_API_SCHEMA.md#证券分组入口)的服务。旧服务忽略参数、回传范围不符或存在重复账户时抛出 `RelayError(code="ACCOUNT_SCOPE_MISMATCH")`，不会改用无筛选重试。期货账户仍使用独立入口。

0.1.44 可传 `list_accounts(environment="test", asset_class="securities", require_profiled=True)`，要求服务器明确回显分组；旧服务、未开启的目录或混合范围均不能充当已验仿真目录。单户服务检查示例见[Chronos 接入示例](CHRONOS_UNIFIED_SECURITIES_HANDOFF_20261221.md#python-只读示例)：

- `get_account_status(account_id, expected_environment=..., required_capabilities=...)` 返回 `AccountStatus`，包含 `account`、`status`、`dependencies`、`schema`。身份错配、版本不符或缺必需能力抛错；服务降级返回 `degraded` 供调用方显式处理，不回退到全站状态。
- `get_account_readiness(account_id, force=True, expected_account=status.account)` 检查同户、环境、券商和网关。缺失交易日保留空串，未知撤单能力为 None。此调用与服务检查均不发布指令；OC 接收标记不能代替授权。

已实现能力：

1. `RelayClient`：统一 base URL、默认账户、超时、Bearer API key 和代理开关。
2. 服务状态、账户、资金、持仓、订单、成交查询。
3. 资金、持仓、订单、成交前置刷新指令。
4. 单笔下单、批量下单、撤单。
5. `wait_order_terminal()` 轮询等待订单终态。
6. `stream_events()` 单连接 SSE 事件迭代器，以及带有限重连、退避、空闲超时和强制对账的 `stream_events_resilient()`。
7. `on_order_status()`、`on_fill()`、`on_cancel_rejected()` 后台回调订阅，以及对应的 `watch_*` 阻塞式回调循环。
8. dataclass 模型和 `raw` 原始响应保留。
9. relay envelope 错误到 SDK 异常的映射。
10. `CommandReceipt.replayed`，用于识别幂等重放而非新命令发布。
11. mock 9092 API 单元测试。
12. 真实 9092 只读 live smoke：`tests/integration/sdk_live_smoke.py`。
13. `scripts/build-python-sdk.py` 打包脚本。
14. SDK 发布检查脚本：`scripts/check-python-sdk-release.py`。
15. `record_settlement_snapshot()`，用于收盘任务固化 close 资产/持仓快照和 reconciliation run。
16. 9092 `/sdk/relay-sdk-0.1.53.tar.gz` 和 `.sha256` 下载入口。
17. `AccountReadiness` 暴露 OC 托管凭据的非敏感状态、版本、Key ID、来源和账户身份；SDK 不提供凭据写入能力。
17. `record_job_run()` 支持显式 `target_trade_date`、`timezone`、`duration_ms` 参数，并兼容 `status="completed"` 到 `succeeded`。
18. `get_performance_daily()`、`get_performance_series()`、`get_performance_series_csv()`、`get_performance_contributions()`、`get_trade_quality()`、`preview_cost_ledger()`、`rebuild_cost_ledger()`、`preview_economic_nav()`、`rebuild_economic_nav()`、`preview_economic_nav_reconciliation()`、`rebuild_economic_nav_reconciliation()`、`confirm_nav_reconciliation()`、`block_nav_reconciliation()`、`list_economic_nav()`、`list_nav_reconciliations()`、`list_reconciliation_breaks()` 和 `get_meridian_bars()`，覆盖 P8 新增 HTTP 能力；绩效序列支持 `benchmark_security_id` 基准对照，贡献接口按证券和策略返回只读归因结果，交易质量接口按日或区间返回成交率、撤单率、拒单率、拒单原因覆盖和真正的账本异常。`trade_quality.v5` 不把有完整原因的业务拒单或 ETF 申赎独立执行记录计为普通成交异常。
19. `submit_order()` 支持 `trade_date`、`strategy_type`、`strategy_id`、`basket_id`、`parent_order_id`、`t0_order_group_id` 可选策略归因字段；`Order` 和 `Fill` dataclass 会解析同名字段。
20. `list_transfers()` 和 `ComponentTransfer` 独立读取 ETF 申赎成分股划转，不把划转混入普通成交。
21. `get_meridian_etf_components()`、`get_meridian_etf_cash_components()` 和 `get_meridian_etf_pcf_status()`，透明读取 Meridian ETF PCF 数据；字段和日期约束完全沿用 Meridian。
22. `get_command_status(origin_message_id)` 查询 OC 查询或交易命令的归档状态；`Position` 增加 `total_cost`、`avg_cost_source` 和 `cost_complete` 成本质量字段。
23. `get_meridian_instruments()` 和 `get_meridian_metadata_status()` 透明读取 Meridian `metadata_instrument.v2` 价位字段及 `metadata_status.v2` 质量状态。
24. `OrderPage`、`FillPage`、`PositionPage` 保留服务端游标、规范化查询和 envelope 审计字段；`iter_orders()`、`iter_fills()`、`iter_positions()` 提供全量业务对象读取，`iter_order_pages()`、`iter_fill_pages()`、`iter_position_pages()` 提供逐页全量读取和完整审计留证，统一具备重复游标、查询漂移、计数和页数保护。委托和成交的单页与迭代读取新增可选 `enrich=False`（源码，未发包），在支持该选项的服务上逐页跳过证券名称补全，不改变交易状态。
25. `RelayEvent.event_id`、`Last-Event-ID`、API 进程内 2,048 事件有限回放和显式 `relay.gap`；`reconcile_current_state()` 以全分页方式读取当前资金、持仓、订单和成交，并保留构成快照的全部页审计集合。
26. `get_schema()` / `require_capabilities()` 读取 `relay.trading.v1alpha1` 和机器可读能力，缺能力时失败关闭。
27. `submit_orders()` 返回 `BatchCommandReceipt` 逐单保留调用方 ID 与 Relay 接受/重放结果；`get_batch_order_outcomes()` / `wait_batch_order_outcomes()` 结合 `origin_message_id`、订单账本和命令回报返回异步子单结果。
28. 构造参数 `opener=` 是公开 HTTP 故障注入点；`retry_decision()` 给出按 read/query/write/cancel/stream 区分的自动重试和对账要求。
29. 三类写回执稳定返回动作身份：单笔 `order.submit`、批量 `order.batch.submit`、撤单 `order.cancel`；首次发布与相同命令重放保持一致，撤单重放不产生第二次 Redis 副作用。
30. `list_cancel_attempts_page()`、`iter_cancel_attempt_pages()` 和 `iter_cancel_attempts()` 提供持久化撤单尝试证据，断线后无需依赖 SSE 重建；`ORDER_NOT_FOUND` 不改变原订单状态。
31. `get_meridian_futures_status()`、`get_meridian_futures_snapshots()`、`get_meridian_futures_bars()`、`stream_meridian_futures_snapshots()` 和 `stream_meridian_futures_bars()` 透明读取 Meridian CTP 股指期货契约；行情支持不代表 Relay/OC 已开放期货交易。
32. `get_position_baseline_page()` / `get_position_baseline()` GET-only 读取全账户数量基线，默认 `close`，0.1.45 可传 `snapshot_type="open"`。类型化对象保留代际、来源、完成证明和全部 HTTP 页，验证总数/摘要/排序/分页连续性，不自动回退。详见 [持仓基线](CHRONOS_POSITION_BASELINE_RESPONSE_20261013.md)。

Chronos 已独立确认 `relay-sdk 0.1.33` 的 P0 数据与事件能力、P1 接口契约准入通过；逐页审计与 SSE 对账页留证均完成独立复验，Relay SDK 消费端验收项已经关闭。低频实盘写场景仍等待测试环境或自然交易机会验收，不以生产造单。双方证据边界见 `docs/CHRONOS_RELAY_SDK_ACCEPTANCE_20260902.md`。

## 包形态

包名：

```text
relay-sdk
```

Python import：

```python
from relay_sdk import RelayClient
```

当前目录：

```text
sdk/python/
├── CHANGELOG.md
├── pyproject.toml
├── README.md
└── relay_sdk/
    ├── __init__.py
    ├── client.py
    ├── models.py
    ├── errors.py
    └── streaming.py
```

## 内网安装方式

参考 Meridian SDK 的发布方式，relay SDK 通过内网 HTTP 地址提供安装包，策略机可直接 pip 安装。

Meridian 当前参考命令：

```bash
python -m pip install "http://meridian-data.quantstage.com/sdk/meridian-data-sdk-0.1.28.tar.gz"
```

relay SDK 当前命令：

```bash
python -m pip install "http://relay-trader.quantstage.com/sdk/relay-sdk-0.1.53.tar.gz"
```

校验文件：

```bash
curl -O http://relay-trader.quantstage.com/sdk/relay-sdk-0.1.53.tar.gz
curl -O http://relay-trader.quantstage.com/sdk/relay-sdk-0.1.53.tar.gz.sha256
sha256sum -c relay-sdk-0.1.53.tar.gz.sha256
```

本机工作区 editable 安装：

```bash
cd /home/ti-relay-trader
python -m pip install -e sdk/python
```

如果策略运行环境设置了 `HTTP_PROXY` 或 `HTTPS_PROXY`，需要确保 `NO_PROXY` 包含内网域名：

```bash
export NO_PROXY=relay-trader.quantstage.com,meridian-data.quantstage.com,$NO_PROXY
```

SDK 默认不读取系统代理环境变量，避免内网请求被外部代理劫持；如确实需要代理，应显式传入 `trust_env=True`。

策略启动时可显式验证服务端契约：

```python
catalog = client.require_capabilities(
    "ledger.cursor_pagination.v1",
    "events.cursor_resume.v1",
    "orders.batch_child_outcomes.v1",
    "orders.explicit_command_ids.v1",
    "cancel_attempts.cursor_pagination.v1",
    "accounts.order_entry_readiness.v1",
)

# 每次写入前强制刷新账户级准入状态；未就绪时抛出
# RelayBrokerNotReadyError，不发送交易命令。
readiness = client.verify_ready()
```

确定性测试可向构造函数传入实现 `open(request, timeout=...)` 的 urllib 兼容 `opener`。这是公开注入点，调用方不需要覆盖 `_request()` 或 `_open()`。

## 最小使用示例

```python
from relay_sdk import RelayClient

client = RelayClient(
    base_url="http://relay-trader.quantstage.com",
    account_id="00030484",
    trust_env=False,
)

order = client.submit_order(
    symbol="600000",
    exchange="SH",
    side="B",
    price=9.54,
    qty=100,
    client_order_id="strategy-a-0001",
    idempotency_key="strategy-a-0001-submit",
    strategy_type="stock_cross_section",
    strategy_id="alpha-basket-v1",
    basket_id="basket-20260724-001",
)

print(order.gateway_order_id, order.status)

terminal = client.wait_order_terminal(
    gateway_order_id=order.gateway_order_id,
    timeout=30,
)

print(terminal.status, terminal.filled_qty)
```

如果 `submit_order()` 命中完全相同的 `gateway_order_id + idempotency_key + payload`，relay 会返回已有订单且 `receipt.replayed == True`，不会再次发布 Redis 下单命令。相同幂等键但 payload 不一致会抛出 `RelayIdempotencyError`。

ETF 二级市场买卖和股票一样使用 `business_type="S"`。`business_type="E"` 预留给 ETF 申购/赎回专项，当前 relay API 尚未实现；策略端不要把 `E` 当成普通 ETF 买卖参数。

## 订单、成交和撤单失败回调

策略程序可以用后台回调订阅订单状态和成交回报，避免自己解析 SSE 原始事件：

```python
from relay_sdk import RelayClient

client = RelayClient(
    base_url="http://relay-trader.quantstage.com",
    account_id="00030484",
)

def on_order_status(order, event):
    print("order", order.gateway_order_id, order.status, order.filled_qty)

def on_fill(fill, event):
    print("fill", fill.gateway_order_id, fill.fill_id, fill.qty, fill.price)

def on_cancel_rejected(event):
    attempt = event.data["cancel_attempt"]
    print("cancel rejected", attempt["gateway_order_id"], attempt["code"], attempt["message"])

order_sub = client.on_order_status(on_order_status)
fill_sub = client.on_fill(on_fill)
cancel_sub = client.on_cancel_rejected(on_cancel_rejected)

# 策略退出前停止后台订阅。
order_sub.stop()
fill_sub.stop()
cancel_sub.stop()
```

三个 `on_*` 方法都会在后台 daemon thread 中运行，并返回 `CallbackSubscription`，可调用 `stop()`、`close()`、`join()`，也可读取 `error` 查看后台异常。若策略希望自己控制主循环，可直接使用对应的 `watch_*` 方法。

当前后端 SSE 的 `order.changed/fill.changed` 只说明账本发生变化，不直接携带完整订单/成交对象。SDK 会自动按 cursor 全分页查询账本并去重触发回调，不再受单页 100 条限制。连接恢复、API 重启、回放过期、订阅积压或 PostgreSQL 事件桥重连时，内置 watcher 会先完整读取当前资金、持仓、订单和成交，再继续事件回调。`order.cancel.rejected` 携带 `cancel_attempt` 审计摘要；它只表示本次撤单动作失败，不会把原订单改成 `rejected`，策略也不应在 `retry_safe=false` 时自动重撤。

## 写入和变更类方法

SDK 中所有会改变 relay 状态、发布 Redis 指令或写入 PostgreSQL 的方法都集中在下表。策略端需要特别区分“命令发布成功”和“账本最终状态完成”。

| 方法 | 写入目标 | 语义 | 典型调用方 |
| --- | --- | --- | --- |
| `submit_order(...)` | Redis `cmd.trade` + relay 订单账本草稿 | 发布单笔下单命令；返回成功只代表 relay 接受命令，不代表柜台或交易所最终接单 | 策略、人工测试 |
| `submit_orders(...)` | Redis `cmd.trade` + relay 订单账本草稿 | 传 expected_environment 和 on_receipt 时走逐笔预留；否则为旧批量命令。每笔有独立 `gateway_order_id`/`idempotency_key` | 策略批量调仓 |
| `cancel_order(...)` | Redis `cmd.trade` | 发布撤单命令；最终撤单、已成或拒撤仍以订单账本/SSE 为准 | 策略、人工测试 |
| `refresh_asset()` | Redis `cmd.query` | 触发前置查询资金；不会直接写账本，等 OC reply 被 relay 同步后更新资产 | 日流程任务、调试 |
| `refresh_positions()` | Redis `cmd.query` | 触发前置查询持仓；完整持仓页完成后会清理本批次缺失的旧持仓 | 日流程任务、调试 |
| `refresh_orders()` | Redis `cmd.query` | 触发前置查询订单；用于追平外部订单和终态 | 日流程任务、调试 |
| `refresh_fills()` | Redis `cmd.query` | 触发前置查询成交；用于追平成交账本 | 日流程任务、调试 |
| `record_job_run(report, ...)` | PostgreSQL `job_runs` | 写入盘前/盘后任务 report JSON 和摘要状态 | Python 日流程任务 |
| `record_settlement_snapshot(...)` | PostgreSQL `asset_snapshots`、`position_snapshots`、`reconciliation_runs` 等 | 固化 open/close 资产和持仓快照；该接口不向前置发查询，调用前必须先 refresh 并等待本地账本回写 | Python 日流程任务 |

### 下单和撤单

```python
receipt = client.submit_order(
    symbol="600000",
    exchange="SH",
    side="B",
    price=9.67,
    qty=100,
    client_order_id="strategy-a-0001",
    gateway_order_id="strategy-a-0001",
    idempotency_key="strategy-a-0001-submit",
    strategy_type="stock_cross_section",
    strategy_id="alpha-basket-v1",
    basket_id="basket-20260724-001",
)

if receipt.replayed:
    print("same command replayed, no new Redis order command was published")

final_order = client.wait_order_terminal(receipt.gateway_order_id, timeout=30)
print(final_order.status, final_order.filled_qty)

cancel = client.cancel_order(
    receipt.gateway_order_id,
    cancel_id="strategy-a-0001-cancel",
    idempotency_key="strategy-a-0001-cancel",
)
```

`submit_order()` 的 `side` 是 `trade_side` 的兼容别名；二者同时传入时优先使用 `trade_side`。SDK 会在未传入时自动生成 `gateway_order_id`、`client_order_id` 和 `idempotency_key`，但生产策略建议由策略侧持久化生成，便于重启后防重复下单。

批量下单示例：

```python
receipt = client.submit_orders(
    [
        {"symbol": "600000", "exchange": "SH", "trade_side": "B", "price": 9.67, "qty": 100},
        {"symbol": "000001", "exchange": "SZ", "trade_side": "S", "price": 11.20, "qty": 100},
    ],
    idempotency_key="rebalance-20260625-001",
)
```

### 查询刷新

**0.1.47 已发布**：`refresh_asset`、`refresh_positions`、`refresh_orders`、`refresh_fills`、`refresh_fees` 保持原调用方式，新增仅关键字参数 `request_id` 和 `trade_date`。请求号 1..128 位 ASCII 字符，首位字母或数字，后续可加 `_.:-`，禁用保留前缀 `hx-`。日期为柜台当日 `YYYYMMDD` 或 `YYYY-MM-DD`。显式请求号必须由回执原样返回；同键同文恢复语义以本户服务能力为准，不因 SDK 支持而假定所有柜台可重发。

```python
def read_new_positions(client, day, key, save):
    receipt = client.refresh_positions(request_id=key, trade_date=day)
    save(receipt)
    client.wait_for_refresh(receipt)
    return client.get_positions_raw()
```

需要[执行前同组四项核对](CHRONOS_UNIFIED_SECURITIES_HANDOFF_20261221.md#sdk-0147-接线示例)时，调用 `refresh_account_baseline(trade_date=day, expected_environment=env, request_prefix=run_key, on_receipt=save)`，账户来自已绑定客户端或显式传入。按户核实能力后顺序发起委托、成交、资金、持仓，每步先执行 `save(resource, receipt)`，再等待完成。每组用唯一前缀（同请求号字符集，最多 118 位，不能为 `hx` 或以 `hx-` 开头）。未决、重放、冲突或保存失败均停止。四项成功也必须由服务端核对最近连续组；不会锁住全部客户端。

`get_current_account_baseline()` 和 `get_account_baseline()` 保持只读；新参数 `expected_query_ids` 接受 `orders/fills/asset/positions` 到四个原命令 `message_id` 的映射，不是请求号或回复号。组不匹配抛出 `ACCOUNT_BASELINE_QUERY_MISMATCH`，不自动选另一版。集合核对既不刷新持仓有效期也不授予交易许可。所有主动刷新只允许重复读状态；发生超时、连接错误或回执缺失时，先以已保存的身份核对，不能自动重发。

**常规持仓（仿真和实盘相同）**：无需预约，不按年龄失效。旧版 0.1.45 用 `list(client.iter_positions(enrich=False))`；0.1.46 起 `client.get_positions_raw()` 和 `get_positions()` 自动遍历全部页。需要新观测时传 `refresh=True`，只发一次持仓查询。等待原命令的默认预算 60 秒，另加在途耗时；失败不回退旧值。历史筛选与主动刷新互斥。

0.1.46 起支持 `get_fee_rules(expected_account=status.account, effective_on=day)` 与 `get_order_traffic(expected_account=status.account, trade_date=day)`；先确认本户[预算能力](TRADING_API_SCHEMA.md#证券调仓只读预算)。读取不预留任何资源。

单独的 `refresh_*()` 方法只负责发布查询命令，返回 `CommandReceipt`。真正的账本更新发生在 OC 将 `reply` 写回 Redis 后，由 relay 同步层合并入库。可将回执的 `message_id` 传给 `get_command_status()`，确认命令只有一个 `completed` final reply；`failed`、缺 final 或矛盾终态均不能视为成功。`refresh_fees()` 发布 `fee.list.query`，`list_order_fees()` 读取订单级费用；OC 当前只支持柜台当前交易日。盘前和盘后任务会同时检查资产/持仓账本时间戳与查询终态，任一条件不满足都会阻断对应账户快照。

**普通华鑫仿真查费**：`list_order_fees()` 只读第一页。用 `iter_order_fee_pages(trade_date=day, gateway_order_id=order_id)` 读至末页，核对订单范围、`fee_complete`、`association_complete` 和明确的 `total_fee`，每单只计一次。若要求本次主动采集的费用，另核对 `row.raw["origin_message_id"] == receipt.message_id`。空结果、命令已完成或末页都不证明免收。主动查费不在四项内，须在连续四项之前完成；只读查账不改变修订。参见[盘中接续与日终核销](CHRONOS_UNIFIED_SECURITIES_HANDOFF_20261221.md#12月22日实费答复与串行执行)。

0.1.44 分组查询使用显式 `account_id` 或客户端默认账户，拒绝错命令、跨户回复和跨户撤单记录，不降级重查。尚无回包的空 `pending` 不证明执行或归属。日任务与0.1.44 SDK 必须配套更新，不能只替换任务文件。

### 任务报告和结算快照落库

```python
report = {
    "run_id": "post_close_settlement-20260625",
    "started_at": "2026-06-25T15:01:01+08:00",
    "finished_at": "2026-06-25T15:06:20+08:00",
    "ok": True,
}

client.record_job_run(
    report,
    job_name="post_close_settlement",
    trigger="cron",
    status="succeeded",
    target_trade_date="20260625",
    timezone="Asia/Shanghai",
    duration_ms=79000,
)

client.record_settlement_snapshot(
    trade_date="20260625",
    account_ids=["501000114077", "314000046830"],
    run_id="post_close_settlement-20260625",
    snapshot_type="close",
    source="post_close_settlement",
    captured_at=None,
    snapshot_only=False,
    dry_run=False,
)
```

`record_settlement_snapshot(snapshot_type="open")` 会写日初资产快照和日初持仓快照；`snapshot_type="close"` 会写收盘资产、日终持仓快照和 reconciliation run。`dry_run=True` 可用于检查输入和返回摘要，不写库。`captured_at` 仅用于故障恢复，必须传入与 `trade_date` 同日、带东八区偏移的 RFC3339 时间；普通流程应留空，由 Relay 使用当前业务时间。`snapshot_only=True` 必须同时提供 `captured_at`，只写源资金/持仓，不读取当前订单成交、不重估行情、不写 reconciliation。

## 接口清单

### 客户端

```python
client = RelayClient(
    base_url="http://relay-trader.quantstage.com",
    account_id="<account_id>",
    timeout=10,
    api_key=None,
    trust_env=False,
)
```

### 账户和查询

| SDK 方法 | HTTP API | 说明 |
| --- | --- | --- |
| `status()` | `GET /v1/status` | 查询 relay 服务和依赖健康 |
| `list_accounts(*, environment=None, asset_class=None)` | `GET /v1/accounts` | 证券账户目录，可按 production、test、all 筛选 |
| `get_asset(account_id=None)` | `GET /v1/accounts/{account_id}/asset` | 查询资金资产，默认包含本地持仓汇总补全 |
| `get_asset_raw(account_id=None)` | `GET /v1/accounts/{account_id}/asset?enrich=false` | 读取柜台原始资金账本，不触发持仓、行情或 Meridian 补全 |
| `get_positions(account_id=None)` | `GET /v1/accounts/{account_id}/positions` | 查询当前持仓，默认补全名称、行情和盈亏 |
| `get_positions_page(..., limit=500, cursor=...)` | `GET /v1/accounts/{account_id}/positions[/history]` | 返回类型化 `PositionPage`，保留服务端游标和审计字段 |
| `iter_positions(..., page_size=500, max_pages=1000)` | 同上，多页 | 遍历至服务端返回空游标；可用 `max_items` 显式限制样本数 |
| `iter_position_pages(..., page_size=500, max_pages=1000)` | 同上，多页 | 全量遍历类型化页，并保留每页审计 envelope |
| `get_positions_raw(account_id=None)` | `GET /v1/accounts/{account_id}/positions?enrich=false` | 读取柜台原始持仓账本，不触发 Meridian 补全 |
| `get_positions(history=True, trade_date=..., snapshot_type="close")` | `GET /v1/accounts/{account_id}/positions/history` | 查询历史持仓快照；默认 close，可传 open 读取盘前持仓 |
| `list_orders(...)` | `GET /v1/orders` | 默认查询当日订单 |
| `list_orders_page(..., limit=500, cursor=...)` | `GET /v1/orders` 或 `/v1/history/orders` | 返回类型化 `OrderPage` 和 envelope 审计字段 |
| `iter_orders(..., page_size=500, max_pages=1000)` | 同上，多页 | 全量遍历订单，带重复游标、查询漂移和页数保护 |
| `iter_order_pages(..., page_size=500, max_pages=1000)` | 同上，多页 | 全量遍历类型化页，并保留每页审计 envelope |
| `list_orders(history=True, ...)` | `GET /v1/history/orders` | 查询历史订单 |
| `list_fills(...)` | `GET /v1/fills` | 默认查询当日成交 |
| `list_fills_page(..., limit=500, cursor=...)` | `GET /v1/fills` 或 `/v1/history/fills` | 返回类型化 `FillPage` 和 envelope 审计字段 |
| `iter_fills(..., page_size=500, max_pages=1000)` | 同上，多页 | 全量遍历成交，带重复游标、查询漂移和页数保护 |
| `iter_fill_pages(..., page_size=500, max_pages=1000)` | 同上，多页 | 全量遍历类型化页，并保留每页审计 envelope |
| `list_order_fees(...)` | `GET /v1/accounts/{account_id}/fees` | 仅读第一页，服务端单页上限 500；调大 limit 不等于全量 |
| `list_order_fees_page(..., limit=500, cursor=...)` | 同上，0.1.44 | `OrderFeePage` 提供 `fees/items`、请求号、时间、查询条件、条数、后继游标和原响应 |
| `iter_order_fee_pages(..., page_size=500, max_pages=1000)` | 同上，多页，0.1.44 | 每页核对账户、日期及筛选范围；空游标才结束，满 500 行可能追加空页。中断后不可使用部分结果冒充完整费用或未发生费用 |
| `list_fills(history=True, ...)` | `GET /v1/history/fills` | 查询历史成交 |
| `list_transfers(...)` | `GET /v1/transfers` | 默认查询当日 ETF 成分股划转 |
| `list_transfers(history=True, ...)` | `GET /v1/history/transfers` | 查询历史 ETF 成分股划转 |
| `refresh_asset(account_id=None)` | `POST /v1/accounts/{account_id}/asset/refresh` | 触发资金前置查询 |
| `refresh_positions(account_id=None)` | `POST /v1/accounts/{account_id}/positions/refresh` | 触发持仓前置查询 |
| `refresh_orders(account_id=None)` | `POST /v1/accounts/{account_id}/orders/refresh` | 触发订单前置查询 |
| `refresh_fills(account_id=None)` | `POST /v1/accounts/{account_id}/fills/refresh` | 触发成交前置查询 |
| `get_command_status(origin_message_id, *, account_id=None)` | `GET /v1/command-status/{origin_message_id}` | 0.1.44 按账户核对归档状态，公开 0.1.43 不支持该关键字 |
| `get_schema()` | `GET /v1/schema` | 返回 `SchemaCatalog` 版本、能力、路由和 Redis action |
| `require_capabilities(...)` | `GET /v1/schema` | 对 schema 版本和必需能力做失败关闭校验 |
| `get_account_readiness(account_id=None, force=False)` | `GET /v1/accounts/{account_id}/readiness` | 返回类型化 OC 心跳、柜台会话和订单准入状态 |
| `verify_ready(account_id=None, force=True)` | 同上 | 强制读取最新状态；`order_entry_ready=false` 时失败关闭且不发送交易命令 |
| `get_performance_daily(trade_date=...)` | `GET /v1/accounts/{account_id}/performance/daily` | 查询日终权益、日初资产、隔夜调整和日内 PnL |
| `get_performance_series(date_from=..., date_to=..., benchmark_security_id=...)` | `GET /v1/accounts/{account_id}/performance/series` | 查询账户绩效序列，可选 Meridian bars 基准对照，包含 open-to-close 日内字段 |
| `get_performance_series_csv(date_from=..., date_to=..., benchmark_security_id=...)` | `GET /v1/accounts/{account_id}/performance/series.csv` | 下载绩效 CSV 文本，可包含日初/日内字段、基准收益和超额收益字段 |
| `preview_cost_ledger(trade_date=...)` | `GET /v1/accounts/{account_id}/performance/cost-ledger/preview` | 只读试算移动加权成本账和数量桥质量 |
| `rebuild_cost_ledger(trade_date=...)` | `POST /v1/accounts/{account_id}/performance/cost-ledger/rebuild` | 重建并落库可信成本状态；需要服务器开启绩效写入 |
| `preview_economic_nav(trade_date=...)` | `GET /v1/accounts/{account_id}/performance/economic-nav/preview` | 只读试算 economic NAV、现金桥、逆回购和质量标记 |
| `rebuild_economic_nav(trade_date=..., status=...)` | `POST /v1/accounts/{account_id}/performance/economic-nav/rebuild` | 重建并落库 current economic NAV 版本和对账记录；需要服务器开启绩效写入 |
| `preview_economic_nav_reconciliation(trade_date=..., observed_trade_date=...)` | `GET /v1/accounts/{account_id}/performance/economic-nav/reconcile` | 只读预览 T+1 observed open assets 净值对账 |
| `rebuild_economic_nav_reconciliation(trade_date=..., observed_trade_date=...)` | `POST /v1/accounts/{account_id}/performance/economic-nav/reconcile` | 落库 T+1 净值对账结果；需要服务器开启绩效写入 |
| `confirm_nav_reconciliation(trade_date=..., operator=..., force=False)` | `POST /v1/accounts/{account_id}/performance/nav-reconciliations/confirm` | 人工确认 T+1 对账并将 current economic NAV 推进为 finalized；需要服务器开启绩效写入 |
| `block_nav_reconciliation(trade_date=..., operator=...)` | `POST /v1/accounts/{account_id}/performance/nav-reconciliations/block` | 阻断 T+1 对账并将 current economic NAV 标记为 blocked；需要服务器开启绩效写入 |
| `list_economic_nav(...)` | `GET /v1/accounts/{account_id}/performance/economic-nav` | 查询已落库 current economic NAV 版本 |
| `list_nav_reconciliations(...)` | `GET /v1/accounts/{account_id}/performance/nav-reconciliations` | 查询 economic NAV 对账记录 |
| `list_reconciliation_breaks(...)` | `GET /v1/reconciliations/breaks` | 查询盘后差异 |
| `get_meridian_bars(security_id=..., trade_date=...)` | `GET /v1/meridian/market/bars` | 查询 Meridian bars 薄代理，参数口径以 Meridian 为准，常用 `trade_date` 分钟线 |
| `get_meridian_instruments(security_ids=..., instrument_type=...)` | `GET /v1/meridian/metadata/instruments` | 查询 `metadata_instrument.v2`，透明保留权威价位字段和分页游标 |
| `get_meridian_metadata_status()` | `GET /v1/meridian/metadata/status` | 查询 `metadata_status.v2.price_tick_quality` 覆盖质量 |
| `get_meridian_adjust_factors(security_id=..., start_date=..., end_date=...)` | `GET /v1/meridian/metadata/adjust-factors` | 查询 Meridian 复权因子薄代理，响应字段以 Meridian 为准 |
| `get_meridian_etf_components(security_id=..., trade_date=...)` | `GET /v1/meridian/market/etf-components` | 查询 ETF PCF 成分清单；数量和现金替代字段保持 Meridian 原始类型 |
| `get_meridian_etf_cash_components(security_ids=..., trade_date=...)` | `GET /v1/meridian/market/etf-cash-components` | 查询 ETF PCF 现金清单和 `unit_subscribe_redeem` 最小申赎单位 |
| `get_meridian_etf_pcf_status()` | `GET /v1/meridian/market/etf-pcf-status` | 查询 PCF 最近同步交易日和任务状态 |

旧 `list_orders()`、`list_fills()` 和 `get_positions()` 为兼容既有策略，仍只返回一个 `list` 单页，不能用于证明全量账本覆盖。只需要业务对象时使用 `iter_orders()`、`iter_fills()`、`iter_positions()` 并保持 `max_items=None`；需要保存每页外部证据时使用对应的 `iter_*_pages()`。两组接口共用分页校验。页对象的 `is_complete` 只由服务端空 `next_cursor` 决定，不根据“本页不足 page_size”猜测末页；`count`、`query`、`request_id` 和东八区 `time` 均原样保留用于审计。

```python
page = client.list_orders_page(
    account_id="<account_id>",
    history=True,
    date_from="20260801",
    date_to="20260902",
    limit=500,
)
print(page.count, page.next_cursor, page.request_id, page.time)

for page in client.iter_order_pages(
    account_id="<account_id>",
    history=True,
    date_from="20260801",
    date_to="20260902",
    page_size=500,
):
    save_audit(page.request_id, page.time, page.query, page.count, page.next_cursor)

orders = list(client.iter_orders(
    account_id="<account_id>",
    history=True,
    date_from="20260801",
    date_to="20260902",
    page_size=500,
    max_pages=1000,
))
```

Relay SDK 与 Meridian SDK 是两套独立客户端。Relay 服务端通过 Go HTTP 薄客户端读取交易页和账表所需数据，因此运行时不安装 Meridian Python SDK；策略研究若需要 Meridian `0.1.28` 的市场回放、全市场任务、游标消费、行业分类或 DataFrame 能力，应直接使用 Meridian SDK，并把这类行情处理放在 Prism/回测侧。`metadata_instrument.v2` 当前覆盖沪深股票、ETF 和可转债，北交所未纳入 Relay 当前实盘能力。两类 Python 客户端都应禁用内网请求的环境代理或正确设置 `NO_PROXY`。

### 交易

| SDK 方法 | HTTP API | 说明 |
| --- | --- | --- |
| `submit_order(...)` | `POST /v1/orders` | 单笔下单 |
| `submit_orders(...)` | `POST /v1/orders/batch` | 返回逐单 Relay 接受/重放状态和完整调用方 ID |
| `get_batch_order_outcomes(...)` | `GET /v1/history/orders` + `/v1/command-status/{message_id}` | 只读解析各子单 accepted/rejected/pending/broker_not_ready/outcome_unknown |
| `wait_batch_order_outcomes(...)` | 同上 | 等待每个子单获得明确柜台结果，不发送交易命令 |
| `cancel_order(...)` | `POST /v1/orders/{gateway_order_id}/cancel` | 撤单 |
| `wait_order_terminal(...)` | `GET /v1/orders` + event stream | 等待终态 |
| `stream_events(last_event_id=..., idle_timeout=...)` | `GET /v1/events/stream` | 单连接订阅；保留 SSE ID，可显式携带恢复游标 |
| `stream_events_resilient(on_reconcile_required=...)` | `GET /v1/events/stream` + 当前账本 GET | 有限指数退避重连；重连或 gap 必须先完成全量对账回调 |
| `reconcile_current_state(...)` | 资金、持仓、订单和成交 GET | 返回类型化 `StreamReconciliation` 当前账本快照及全部分页审计集合，全程只读 |
| `on_order_status(...)` | `GET /v1/events/stream` + `GET /v1/orders` | 后台订单状态回调 |
| `on_fill(...)` | `GET /v1/events/stream` + `GET /v1/fills` | 后台成交回调 |
| `on_cancel_rejected(...)` | `GET /v1/events/stream` | 后台撤单失败/结果不确定回调 |
| `watch_order_status(...)` | `GET /v1/events/stream` + `GET /v1/orders` | 阻塞式订单状态回调 |
| `watch_fills(...)` | `GET /v1/events/stream` + `GET /v1/fills` | 阻塞式成交回调 |
| `watch_cancel_rejections(...)` | `GET /v1/events/stream` | 阻塞式撤单失败/结果不确定回调 |

### 任务和账表写入

| SDK 方法 | HTTP API | 说明 |
| --- | --- | --- |
| `record_job_run(report, ...)` | `POST /v1/jobs/runs` | 日流程任务报告落盘 |
| `record_settlement_snapshot(...)` | `POST /v1/settlements/snapshots` | 盘前 open 资产/持仓快照、收盘 close 资产/持仓快照和 reconciliation run 落盘 |

`record_job_run()` 的标准状态枚举是 `running`、`succeeded`、`skipped`、`failed`；SDK 接受 `completed` 作为 `succeeded` 的兼容别名。

## 模型清单

`0.1.42` 新增公开只读 `get_fee_rules(account_id=None, effective_on=None, status="active", limit=500, require_complete=True)`，返回 `FeeRulePage`，其中 `rules` 为 `FeeRule`。保留 `count/is_complete/query/request_id/time/raw` 和规则 `raw_payload`；缺参数为 `None` 而不是 0。完整性未知/截断默认抛 `RelayPaginationError`，完整空列表不代表免手续费。该 SDK 不选规则、不推导费率、不写入规则，当前参数发布状态及剩余门禁见 `docs/CHRONOS_FEE_RULE_PUBLICATION_RESPONSE_20261011.md`。

SDK 模型和 9092 API schema 一一对应：

| SDK 模型 | 说明 |
| --- | --- |
| `Account` | 账户配置和状态 |
| `Asset` | 资金资产 |
| `Position` | 持仓、可卖数量、总成本及来源完整性、总持仓浮盈和当日持仓浮盈 |
| `OrderPage` / `FillPage` / `PositionPage` | 类型化分页项、服务端 count/cursor/query、request_id、东八区响应时间和末页状态 |
| `RelayEvent` | SSE `event_id`、事件类型、服务端时间、账户、来源 stream 和数据 |
| `StreamReconciliation` | SSE 恢复时的完整当前资金、持仓、订单、成交、触发原因及 `position_pages/order_pages/fill_pages` 审计集合 |
| `CommandStatus` | 查询或交易命令状态、查询预期结果类型和归档 reply 明细 |
| `BatchCommandReceipt` | 批次回执及每个子单的 Relay 接受/重放身份 |
| `BatchOrderOutcome` / `BatchOrderOutcomes` | 子单柜台结果、订单状态、错误码和完整性 |
| `SchemaCatalog` | 交易 schema 版本、机器可读能力、路由和 Redis action |
| `RetryDecision` | 是否允许自动重试、是否必须先对账及建议动作 |
| `OrderRequest` | 下单请求 |
| `OrderReceipt` | 下单命令回执 |
| `Order` | 订单状态 |
| `Fill` | 成交 |
| `ComponentTransfer` | ETF 申赎成分证券划转、现金替代或 0 价划转 |
| `OrderEvent` | 订单事件 |
| `FillEvent` | 成交事件 |
| `RelayError` | 标准错误 |

## 关键语义

SDK 必须保留 relay 的实盘语义：

1. `submit_order()` 返回成功只表示 relay 或前置服务接受命令，不表示交易所已接单或成交。
2. 订单最终状态必须通过 `OrderEvent` 或 `wait_order_terminal()` 判断。
3. 撤单返回成功只表示撤单命令已提交，撤单最终结果仍以订单事件为准。
4. 成交事实以 `FillEvent` 和 `Fill` 为准。
5. SDK 自动生成 `gateway_order_id` 和 `idempotency_key` 时必须可复现、可追踪。
6. SDK 日志不能打印账号密码、Token、数据库连接串或 Redis 连接串。
7. 超涨跌停等柜台规则可能以异步 `rejected` 回流，不保证在 `submit_order()` 同步返回中抛错。

## 配置来源

SDK 支持三种配置方式：

1. 显式参数，例如 `RelayClient(base_url=..., account_id=...)`。
2. 环境变量，例如 `RELAY_BASE_URL`、`RELAY_ACCOUNT_ID`、`RELAY_API_KEY`。
3. 本地配置文件，例如 `~/.relay/client.yaml`。

策略代码中不建议硬编码真实凭据。

## 错误处理

SDK 将 HTTP 错误和 relay 标准错误统一封装为异常：

| 异常 | 说明 |
| --- | --- |
| `RelayConnectionError` | 网络连接失败 |
| `RelayTimeoutError` | 请求或等待事件超时 |
| `RelayBrokerNotReadyError` | OC 已启动但券商柜台未登录完成或重连中，可稍后重试 |
| `RelayCancelRejectedError` | 柜台明确拒绝撤单或撤单响应超时；原订单状态不因此改变 |
| `RelayCommandOutcomeUnknownError` | OC 重启时交易命令结果未知，必须先查询对账 |
| `RelayQueryInterruptedError` | OC 重启中断查询，可用新 `message_id` 重试 |
| `RelayRejectedError` | relay 或前置服务拒绝命令 |
| `RelayIdempotencyError` | 幂等键冲突 |
| `RelayOrderStateError` | 订单状态不满足操作条件 |
| `RelayPaginationError` | 全量分页出现重复 cursor、查询漂移、count 不一致或超出 `max_pages`，结果不得视为完整 |
| `RelayStreamGapError` | 服务端报告 gap 或游标异常，但调用方没有提供全量对账回调 |
| `RelayStreamDisconnectedError` | SSE 有限重连次数耗尽，调用方必须进入故障状态 |
| `RelayCapabilityError` | schema 版本不匹配或缺少启动所需能力 |

异常中保留：

- `code`
- `message`
- `request_id`
- `correlation_id`
- `gateway_order_id`
- `raw_response`

`retry_decision(error, operation=...)` 的稳定矩阵：

| 错误类别 | read/query | write/cancel | 必须先对账 |
| --- | --- | --- | --- |
| 连接失败、超时、HTTP 429/502/503/504 | 有限退避重试 | 不自动重试 | write/cancel 是 |
| `QUERY_INTERRUPTED` | query 使用新请求重试 | 不适用 | 否 |
| `BROKER_NOT_READY` | query 等待 ready 后重试 | 不自动重试 | 已发布交易命令时是 |
| `COMMAND_OUTCOME_UNKNOWN` | 不自动重试 | 不自动重试 | 是 |
| 幂等冲突、业务拒绝、订单状态冲突 | 不自动重试 | 不自动重试 | 否，修正请求或停止 |
| 撤单拒绝/超时 | 不自动重试 | 不自动重试 | 是，核对原订单和撤单审计 |
| SSE gap/重连耗尽 | 不自动重试 | 不适用 | 是，全量读取四类账本 |

价格继续使用最多 6 位小数的 JSON number。需要确定性风控、费用或幂等比较的调用方，必须先用 `Decimal(str(value))` 和 half-up 规则归一为整数微元，再按 Meridian `metadata_instrument.v2.price_tick/price_decimals` 校验最小价位；仅在调用 SDK 时转回 float，并验证再次归一后的整数完全一致。发布测试覆盖股票、ETF、可转债和 `11.19999999` 传输噪声。Relay 不维护独立证券代码前缀价位规则。

## 当前测试

本地 mock API 单元测试：

```bash
cd /home/ti-relay-trader
PYTHONPATH=sdk/python python3 -m unittest discover -s sdk/python/tests -v
```

当前覆盖：

1. 账户、资金、持仓、订单和成交查询模型转换。
2. 下单时自动生成可追踪 `gateway_order_id` 和 `idempotency_key`。
3. 资金、持仓、订单和成交刷新。
4. 撤单回执。
5. `wait_order_terminal()` 轮询终态。
6. `IDEMPOTENCY_CONFLICT` 到 `RelayIdempotencyError` 的异常映射。
7. SSE `order.changed` 事件解析。
8. `on_order_status()` 收到事件后查询订单并按状态去重触发回调。
9. `watch_fills()` 收到事件后查询成交并按 `account_id + trade_date + gateway_order_id + fill_id` 唯一键去重触发回调。
10. `CommandReceipt.replayed` 模型解析。
11. `status()` 服务状态查询。
12. 0、1、500、501、1001 条边界，空末页、历史路由、重复 cursor、查询漂移、计数不一致、`max_pages/max_items` 和中途连接失败。
13. 生产只读多页验收：`501000114077` 在 `20260601..20260902` 完整读取 9,830 笔订单、13,129 笔成交和 206 条 close 持仓，业务唯一键无重复，写请求为 0。
14. SSE 正常断开、半包尾部、无心跳超时、重复/乱序/未知事件、可恢复游标、API 重启游标和不可恢复 gap；内置 watcher 覆盖超过一页的 501 笔订单。
15. 生产只读 SSE 验收：fresh、同进程 resumed 和旧进程 `server_restart` gap 均符合契约；恢复前完整读取当日 214 笔订单、517 笔成交和 0 条持仓，写请求为 0。
16. 能力发现、公开 opener 故障注入、错误重试矩阵，以及批量子单 accepted/rejected/replayed/outcome_unknown 的类型化结果。

打包验证：

```bash
cd /home/ti-relay-trader
python3 scripts/build-python-sdk.py
python3 scripts/check-python-sdk-release.py
python3 scripts/check-python-sdk-release.py --live-smoke --base-url http://127.0.0.1:9092 --account-id 00030484
python3 scripts/check-python-sdk-release.py --pagination-live-smoke \
  --base-url http://relay-trader.quantstage.com \
  --account-id 501000114077 --date-from 20260601 --date-to 20260902
python3 scripts/check-python-sdk-release.py --sse-live-smoke \
  --base-url http://relay-trader.quantstage.com --account-id 501000114077
python3 scripts/check-python-sdk-release.py --p1-live-smoke \
  --base-url http://relay-trader.quantstage.com --account-id 501000114077 \
  --date-from 20260801 --date-to 20260902
```

## 待增强项

SDK 后续需要：

1. 覆盖下单 accepted 但最终 rejected 的场景。
2. 覆盖撤单 accepted 但最终 filled 的竞态场景。
3. 后续可补充 wheel 包或内部 PyPI 发布方式。

每次 SDK 版本更新必须同步更新：

- `sdk/python/pyproject.toml`
- `sdk/python/relay_sdk/__init__.py`
- `docs/PYTHON_SDK.md` 的版本记录和安装命令
- 9092 文档门户首页或 `/docs/python-sdk`
- `sdk/python/CHANGELOG.md` 变更与升级说明
- `public/sdk/relay-sdk-<version>.tar.gz` 安装包

## 与 9092 API 的关系

Python SDK 是 9092 标准 API 的客户端封装，不是单独的交易后门。

所有策略交易请求仍然必须经过：

```text
策略 Python SDK
    -> relay 9092 API
    -> relay 多账户路由和账表
    -> Redis Stream
    -> 托管机房前置服务
    -> A 股柜台
```
