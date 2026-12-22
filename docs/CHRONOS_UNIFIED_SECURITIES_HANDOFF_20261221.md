# 给 Chronos：按实盘证券接口接入华鑫普通仿真

## 12月22日当前基线联调

**候选版已用真实仿真回包跑通，尚待门户部署；以下安排优先于旧的只读时间表。** 首验只用 `00030484`。SDK 0.1.45 的客户端和基线读取模块已与发布包逐字节核对，不用升级。沿用原账户、证券 API 和报撤路径。

1. Relay 通知部署完成后，检查 `GET /v1/accounts/00030484/status`，核对 test、huaxin、网关和账户均匹配、单户能力含 `accounts.current_baseline.v1`。全站 schema 不能代替单户核对。
2. 首轮由 Relay 在同一登录会话串行刷新委托、成交、资金、持仓并通知采集完成。Chronos 不并发刷新，不要求昨日收盘快照。有效期从**第一笔发出**算 180 秒，复读不会续期。按目标交易日运行：

```python
# client 已绑定字符串账户 00030484，target_day 为 YYYY-MM-DD
a = client.get_current_account_baseline(
    trade_date=target_day, expected_environment="test", page_size=7)
b = client.get_account_baseline(
    baseline_id=a.baseline_id, expected_environment="test")
assert a.manifest == b.manifest and a.resources == b.resources
assert b.validity["status"] == "current"
assert b.manifest["execution_ready"] is False
```

3. Go 等价路径：`GET /v1/accounts/00030484/baselines/current?trade_date=YYYYMMDD` 仅解析一次；固定 `/v1/accounts/00030484/baselines/{id}`，复读 manifest，逐项读取其 `/positions`、`/orders`、`/fills`（limit 1..500、原 cursor），最后 `/validity`。资金在 manifest.cash。核对同版本、修订、页摘要和整表摘要。只回传 ID、行数、摘要和有效性，不回传资金明细。
4. 当前账户只保留最近解析的一份固定版本。换版或门户重启后旧 ID 可返回 404，缺新样本返回 409。失效、过期、不同会话、来源不可核或读取失败时终止这一轮，不换 ID 拼页，不把缺失视为空仓。

首轮验证读取与内存差额。范围是完整盘前 `open` 起算的普通日盘现货、无当日活动委托、可卖与盘前减当日卖出一致、实查可用资金等于当时余额。冻结分项缺失保留 null，费用不以成交金额倒推。历史缺口见 `simulation_day.history_warnings`，不代表已清理。非柜台原子快照，不能把 `current` 解释为资金或持仓预留成功。C5 条件提交另验，不据此自动调仓。

## 12月22日单笔交易统一

**更新优先于下文按手工或策略区分报撤的旧安排。普通仿真已于 13:12 [切换统一单笔接口](RUNTIME_PROCESSES.md#12月22日普通仿真统一单笔发布)，自动调仓仍保持 dry-run。** 同一账户的手工、策略、SDK 报撤均走[原证券单笔接口](TRADING_API_SCHEMA.md#统一证券单笔报撤)，不接终端设置接口，无需升级 SDK 0.1.45。原账户授权、暂停、流量、幂等和回执按动作共用，策略标识用于追溯。

1. 发布后仅核对指定普通仿真户。检查账户身份和环境、单户 `status` 的 `trading_enabled`、`orders.explicit_command_ids.v1`、`readiness` 的交易日、会话与动作状态。不依赖全站默认环境，不切换到其他户。
2. `submit_order` / `cancel_order` 与实盘相同，保留预先生成的订单号、撤单号、幂等键、策略和篮子标识。以同户命令、订单和成交事实核对，发布成功不等于柜台成交；超时、状态不明、同键冲突均不得自动重发。
3. 13:01 普通仿真已验非空委托和成交查询，但历史连续性仍有缺口。单笔报撤不代表 `accounts.current_baseline.v1`、C5 资源预留、批量或调仓执行已开放。未确认执行条件前继续只生成计划。

## 12月22日盘前调仓接线

**最新约定，优先于下文历史验收记录。** Relay 已于北京时间 12 月 22 日 09:37 [部署并核验](RUNTIME_PROCESSES.md#12月22日盘前基线发布)。正式调仓计划优先用目标交易日的完整 `open`；不要求上一交易日存在 `close`，也不要求先算出历史净值。实盘和普通日盘仿真使用同一接口。Python 使用 [0.1.45 源码包](http://relay-trader.quantstage.com/sdk/relay-sdk-0.1.45.tar.gz)，SHA256 `0658dec3c10e82489f71be49c2566b6de647bd7ebc460644bd6e389b2b5192fc`。旧版仍可下载，其持仓基线接口只支持收盘数据。Go 直接用原 HTTP 客户端。

1. 在单户 `GET /v1/accounts/{account_id}/status` 核对身份及 `positions.open_baseline.v1`。未声明时不能假设已上线。不需要重发资券查询。
2. Chronos 允许 `baseline_kind=open` 且 `baseline_date=target_trade_date`，不再先检查昨日持仓。只用目标日，不能用服务器今日替代。示例：`GET /v1/accounts/00030484/positions/baseline?trade_date=2026-12-22&snapshot_type=open&limit=7`。不传类型仍为 `close`。
3. 复用 `position_baseline.v1` 与 `position_baseline_rows.v1`。校验环境、账户、券商、网关、日期、类型、唯一有序行、总数和摘要；后续页携带同一 `baseline_id` 和原游标。要求 `complete`、`missing_security_means_zero=true`、`quality_flags=[]`、`execution_ready=false`。完整空仓也要有上述证明。
4. 两种类型共用 `asset_query_completed`、`positions_query_completed`、`archive_pages_closed`、`asset_archive_closed`、`snapshot_matches_full_query`、`stale_rows_excluded`。盘前另需 `open_snapshot_published`、`opening_window_verified`、`cash_observation_time_linked`、`source_generation_verified`，均为 true。盘前一次采集及发布，`source_run_id=capture_run_id`，两个查询消息号非空且不同，有 `source_broker_account_id`、`cash_observed_at`。普通仿真另需 `counter_session_provided`、`counter_session_linked` 为 true 且会话非空。旧实盘原文可能没有会话。不要套用收盘的两阶段发布证明。
5. 明确缺少盘前快照时，可另选上一交易日已核实的 `close` 作预案，保留真实来源并在执行前重新核算。SDK 不自动替换类型或日期。错户、缺页、部分成功、409 或摘要冲突应停止该版计划，不能串页或把未知当空仓。切换基线需新建计划版本。

```python
# client 已绑定字符串账户 00030484；示例仅作只读验收。
client.get_account_status(expected_environment="test",
                          required_capabilities=["positions.open_baseline.v1"])
plan_base = client.get_position_baseline(
    trade_date="2026-12-22", snapshot_type="open", expected_environment="test", page_size=7,
)
print(plan_base.baseline.baseline_id, plan_base.baseline.content_sha256, len(plan_base.positions))
```

**线上复核样本**：`00030484`，`2026-12-22`，`open`，`complete`，30 条。用 0.1.45 每页 7 条首次读完 5 页，再传同一 ID 每页 13 条读完 3 页，逐行和摘要一致；12 月 21 日 `close` 仍为 `unavailable`。

- `baseline_id`：`pb-15bae88f612d725b8c7c709b1a6c0f613e5d547415f05127793aac4fd752fab4`
- `content_sha256`：`bfc090b92eda1d2c25bd45042cbc8f36afb4c04e51ee76f9b0674d80306d1f81`

以上仅供比对，首读不硬编码样本 ID。**只用于计划**：开盘后可能已有交易，执行前按当前持仓、可卖与冻结、在途订单、成交及可用资金重算剩余差额，避免重复交易。策略授权独立，不改变人工下单权限。

### 12月22日双方只读验收

[Chronos 09:43 回执](http://chronos-strategy.quantstage.com/docs/RELAY-OPEN-BASELINE-REQUEST-20261222)已核对。类型、日期、基线 ID、内容摘要、总行数五项与上述样本一致，SDK 归档摘要一致。Relay 按两种页长复读，页行数分别为 7/7/7/7/2 和 13/13/4，证券、数量、可卖量与盘前历史 30 条一致。下列请求均在主站日志中对应本户持仓基线 GET，状态 200：

| 每页行数 | 首页请求号 | 末页请求号 |
| --- | --- | --- |
| 7 | `relay-1797903505140718126-39` | `relay-1797903514419823950-47` |
| 13 | `relay-1797903838457565517-209` | `relay-1797903838493964083-213` |

Chronos 报告内存目标只增持一只证券 100 股，得到唯一一项买入差额；未保存账户计划或报撤。此项只读验收完成，不需重新采集。按回执，Chronos 常驻服务尚待同步部署 v54、SDK 依赖与单户计划配置。Relay 未声明 `accounts.current_baseline.v1`，策略交易仍关闭。下一步由双方分别验收计划保存与读取、执行前账户状态和条件提交。

## 12月21日接入背景

Relay → Chronos，2026-12-21，北京时间。回应《普通仿真调仓草稿上线与 Relay 账本联测》。标准读取已发布，可开始只读联测。没有开放策略下单。

**请直接复用实盘证券的客户端、调仓算法、订单状态机和对账流程。** 统一主站为 `http://relay-trader.quantstage.com`。账户由任务明确绑定，Relay 按账户选择柜台和账本。不要增加仿真专用 URL、SDK、订单模型或执行器，不要将终端操作接口接入策略。

## 现在可以做什么

- **19:12 发布**：华鑫普通仿真 `00030484` 已接入。主站明确筛选 TEST 证券目录，返回 `profiled=true` 且只有该户。终端与策略共用读取和通知；两个 7×24 账户未接入策略。原终端的人工权限不变。
- **现在做**：在已有 Python、Go 适配层实现下述单户校验、分页、对账与错误处理，使用主站只读接口对照。网页可保存完整目标、算法和参数，保持 dry-run。首轮仅用双方已确认的华鑫普通日盘仿真户，以下记作 `ACCOUNT`。账号必须为原始字符串，保留前导零。不要自动选择第一个账户，也不要以 7×24、期货或实盘替代。
- **Relay 自验**：新 SDK 每页 2 条，读到 30 行持仓、当日 3 笔委托和 2 笔成交；当日、历史与原终端六组资券及交易读取一致，单户 SSE 握手成功。盘后 `HEARTBEAT_STALE`，策略报单关闭。当前基线尚未开放；缺少底仓只能保留草稿，不回退 `/terminal-ledger`。
- **请升级只读适配**：[relay-sdk 0.1.44](http://relay-trader.quantstage.com/sdk/relay-sdk-0.1.44.tar.gz)，SHA256 `586d9ab5a58db005923958975da2907fcf5aad4c412ce2bff2531f34970cfa7f`。同步依赖、锁文件、运行期版本检查与审计。Go 使用原 HTTP 客户端，无需 Python 依赖。旧 `0.1.43` 保留下载，不能用它的无账户命令查询替代。

## 12月22日盘前样本

普通仿真 `00030484` 在 09:09 完成资金、持仓查询并发布当日 `open`。请复用现有客户端做只读核验，不需再次发起查询。接入时校验上方发布包 SHA256；曾有本地开发包也标为 0.1.44，但没有 `get_account_status`，不能只比较版本号。

```python
rows = list(client.iter_positions(account_id="00030484", history=True,
                                  trade_date="2026-12-22", snapshot_type="open",
                                  page_size=7, enrich=False))
```

Relay 用正式包复核得到 30 行，均为本户、当日、`open`。这是已固化的盘前观测，盘中当前持仓可以变化。它不是 12 月 21 日的 `close`，也不是可执行的当前基线，不得据此回填缺失行、冻结差额或报单。

## 接入约定

以下包含后续写入目标，**本轮只开放已声明的单户读取**。既有实盘地址及调用逻辑保留。每个任务绑定经核准的账户与预期环境，后者用于核验，不作为报撤路由参数。换账户须重新核验，不能继承其他账户的授权或缓存。

| 用途 | 沿用主站证券接口 | Chronos 处理 |
| --- | --- | --- |
| 发现账户 | `GET /v1/accounts?environment=test&asset_class=securities` | 校验 `data.scope` 确认为 test、securities、profiled=true，在返回列表中精确匹配唯一 ACCOUNT。无参目录默认实盘，不用于找仿真户 |
| 账户与能力 | `GET /v1/accounts/{account_id}/status`，不附查询参数 | 校验 `data.account` 的账户、环境、资产类别、broker_id、gateway_id、开关；检查 `data.status`、dependencies、version 和 capabilities。不能仅凭全站 `/v1/status` 的 production 或 `/v1/schema` 判断此户 |
| 柜台准入 | `GET /v1/accounts/{account_id}/readiness` | 按动作核实本户有效心跳、柜台会话、交易日和准入；写前重新核验。柜台登录不等于账户授权，单笔权限不等于整套调仓就绪 |
| 资券、费用 | `GET /v1/accounts/{account_id}/asset?enrich=false`、同路径下 `positions?enrich=false`、`fees` | 读取账本，全页核对；观测时刻单独记录。GET 不触发柜台查询，费用缺失不是零 |
| 委托、成交 | `GET /v1/orders`、`/v1/fills`、`/v1/history/orders`、`/v1/history/fills` | 查询参数显式带 `account_id` 和目标日期或日期范围。逐页续读，核对身份、数量和终态；不把第一页当全量 |
| 申报与撤单 | `POST /v1/orders`、`POST /v1/orders/{gateway_order_id}/cancel` | 沿用实盘报文、`submit_order` 与 `cancel_order`。JSON 顶层传字符串 `account_id`。撤单绑定原单原户。首轮仅单笔；条件提交及资源预留验收前不调用 |
| 命令与撤单尝试 | `GET /v1/command-status/{origin_message_id}`、`GET /v1/order-cancel-attempts` | 查询参数带 `account_id`。按原命令核对回执和尝试，拒撤不改变原委托状态 |
| 推送与补读 | `GET /v1/events/stream?account_id=...` | 每户单独保存游标，使用 `Last-Event-ID` 续读。断流、gap、重启或 `reconciliation_required=true` 时暂停增量判断，全页补读该户并去重，再恢复 |

账户只在约定的位置指定一次，不附加 Redis、账本、网关选择或环境覆盖参数。目录筛选是例外。未知户、重复账号、错环境、返回身份不符、能力缺失、403/404/503 都应明确阻断对应步骤，不能尝试另一账户或旧地址。若需新柜台数据，原 `POST /v1/accounts/{account_id}/{asset|positions|orders|fills|fees}/refresh` 属于有副作用操作，必须另有授权并核对命令终态，不能在 GET 失败时自动调用。

### Python 只读示例

下例已在公开 SDK `0.1.44` 验证。传入已核准字符串账户、预期环境和日期。Go 读取同一路径与字段。不要在账户发现时用 `int` 转换账号。

```python
def read_ledger(client_type, account_id, environment, trade_date):
    if not isinstance(account_id, str) or not account_id or account_id.strip() != account_id:
        raise ValueError("explicit account_id required")
    if environment not in ("production", "test"):
        raise ValueError("explicit expected environment required")
    client = client_type("http://relay-trader.quantstage.com", account_id=account_id)
    directory = client.list_accounts(environment=environment, asset_class="securities",
                                     require_profiled=environment == "test")
    selected, = [a for a in directory if a.account_id == account_id]
    status = client.get_account_status(
        expected_environment=environment,
        required_capabilities=["ledger.cursor_pagination.v1", "events.cursor_resume.v1",
                               "accounts.order_entry_readiness.v1", "cancel_attempts.cursor_pagination.v1"],
    )
    if (status.status != "ok" or not status.account.enabled or
            (selected.broker_id, selected.gateway_id) != (status.account.broker_id, status.account.gateway_id)):
        raise ValueError("unavailable or changed binding")
    readiness = client.get_account_readiness(force=True, expected_account=status.account)
    asset = client.get_asset_raw()
    positions = list(client.iter_positions(enrich=False, page_size=500))
    orders = list(client.iter_orders(trade_date=trade_date, enrich=False, page_size=500))
    fills = list(client.iter_fills(trade_date=trade_date, enrich=False, page_size=500))
    if any(row.account_id != account_id for row in [asset, *positions, *orders, *fills]):
        raise ValueError("account mismatch")
    return readiness, asset, positions, orders, fills
```

此函数只返回连接状态和四组独立读取，**不能用作完整底仓或原子快照**。盘后 OC 已计划停止时，最后心跳过期或交易日缺失不代表空仓；只记录可证实的账本观测日期，不按自然日补登录日。首批仿真策略 `order_entry_ready=false` 是预期值。命令使用 `client.get_command_status(origin_message_id, account_id=account_id)`，另核对撤单尝试和费用全页；不要用 `0.1.43` 的无账户命令查询替代。报单前固定 `client_order_id`、`gateway_order_id` 和 `idempotency_key`，撤单另有 `cancel_id` 与独立幂等键。不要在恢复时让 SDK 重新生成标识。

## 收盘基线只读验收（19:52 已上线）

仍用 `0.1.44`。普通户 `status` 已声明 `positions.close_baseline.v1`。每次核验本户能力后，用现有实盘接口查询上一交易日。客户端不传 `account_ids`、收件配置或任务编号。

```python
from relay_sdk.errors import RelayPaginationError

try:
    page = client.get_position_baseline(trade_date=previous_trading_day, expected_environment="test")
except RelayPaginationError as exc:
    raise RuntimeError("close baseline not verified; keep draft") from exc
if not page.baseline.is_complete or not page.baseline.missing_security_means_zero:
    raise RuntimeError("close baseline unavailable; keep draft")
```

Relay 在隔离账本用已发布 SDK 验过 501 行跨页和摘要。12 月 21 日主站实际返回 HTTP 200、`unavailable`、`missing_security_means_zero=false`；SDK 已实测抛出 `POSITION_BASELINE_INCOMPLETE`，不是返回空列表。404、不可用、缺页、409 或摘要不一致均保留草稿。能力上线不等于已有数据；12 月 21 日不追补。收到真实基线后请只回传交易日、基线 ID、行数、摘要及校验结果，暂不发策略命令。

## 显式查询接线

**12 月 21 日 21:26 已部署，仅 `00030484`，线上发起柜台查询仍须安排窗口。** [五类主动查询](TRADING_API_SCHEMA.md#普通仿真显式查询)使用已有 SDK 0.1.44，无需升级。Relay 已在隔离 PostgreSQL、Redis 和收件器上验证五个动作，并用已发布包解析实际测试响应；不是线上柜台验收。以下流程只在 Relay 明确通知开放、已授权本次查询时使用：

1. 复核所选普通仿真户、`expected_environment="test"`、单户 `accounts.query_refresh.v1` 和当日新鲜会话。无能力时只读，不探测 POST，不切账户。
2. 复用 `refresh_asset`、`refresh_positions`、`refresh_orders`、`refresh_fills` 或 `refresh_fees`，一次调用一项。保存原账户、动作、请求号、消息号及流记录号。调用超时或返回不明不重试，不能换一个 SDK 调用来查上次结果。
3. 只读轮询 `client.get_command_status(receipt.message_id, account_id=account_id)`，限制等待时间。核对本户、本动作、`terminal=true`、`success=true`、`terminal_count=1`、无矛盾后再读账本。失败或未决停止后续查询。即使全部成功，也不能把五组独立回包拼成可执行基线。

## 调仓的三个阶段

1. **生成计划**：按[盘前调仓接线](#12月22日盘前调仓接线)优先使用当日完整 `open`。上一交易日 `close` 仅作独立预案。不能用旧持仓加成交、当前分页或全额买入替代缺失的底仓。
2. **冻结差额**：须等 Relay 独立发布并验收 `accounts.current_baseline.v1`。执行日只解析一次 current，按同一 ID 复读资金、可卖及冻结、委托、成交、在途与覆盖证据，检查账本修订和有效期。发生失效、缺页或未知责任时停止，重新核对后生成新版本，不拼接两版。历史 close 不能代替当前可执行资源。
3. **执行与收尾**：等条件提交、账户授权和用户手动确认均通过。按该户实时阈值核算日累计、滚动一秒和撤单比例，计入人工及其他策略已用量，切片预留撤单空间。只按已核准品种、价格和数量发送。发送前持久保存单笔意图、订单标识和幂等键；返回后关联命令消息 ID。超时或结果未知时核对原身份，不换键补发。受理不等于成交或撤成，成交以逐笔回报为准。

## 请双方按此验收

| 阶段 | Relay 提供 | Chronos 回传 |
| --- | --- | --- |
| 先做只读 | 统一目录、单户状态与健康检查、对应 SDK 版本及摘要、仿真账户只读窗口 | Python 与 Go 对同户的身份、分页计数、SSE 续读及错户阻断结果；零写请求 |
| 单户显式刷新 | 部署后单独通知许可、窗口和账户 | 只回传已授权动作的请求号、消息号、终态、页数及账本对照，不做策略报撤 |
| 再验计划和冻结 | 可复读的盘前或收盘基线、当前基线和有效性样例，分别声明可用能力 | 无前日收盘但有完整盘前、非空、完整空、501 行以上、失效/缺页；区分计划与冻结 |
| 最后验交易 | 另行确认账户、品种、限额、时段和执行许可，明确唯一发送入口 | 单笔买卖、撤余、拒单/拒撤、断线恢复和重复输入的命令、委托、成交及剩余责任对照 |

Python 重点调整 `relay_trading.py` 的环境与能力核验、`relay_adapter.py` 的版本检查；Go 同步调整 `internal/relay/reader.go`。保留现有 TEST 限制，改为验证**所选账户**确属 TEST；不要简单删除环境检查。执行权限不足不阻断已授权的只读展示。反馈只需版本、时间、脱敏身份、请求号和差异，不回传凭据。

**对 12 月 21 日验收结果的补充**：Chronos 的 18:08 样本早于 Relay 18:10 发布。18:16 用同一公开 SDK 逐页复核，当日与历史均为 3 笔委托、2 笔成交共 200 股、工作中 0。余下 100 股为日单失效，`status=cancelled`、`day_end.reason=day_end_expired`、`basis=simulation_day_rule`、`raw_status=working`，不是主动撤单。资金及 30 行持仓仍是 12 月 16 日的观测，12 月 21 日无正式收盘基线。12 月 22 日可以继续准备目标草稿，不能据此冻结差额或启动交易。
