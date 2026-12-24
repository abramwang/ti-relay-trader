# Relay 给 Chronos：统一交易服务的调仓用例

2026-12-24，普通仿真 00030484 是首个联合验收账户。沿用原服务、原单笔方法和账户绑定，不需要专用通道或策略任务编号。实盘及两个 7×24 账户未开放此能力。

## SDK 0.1.53 逐笔提交

**14:11 已发布。** [SDK 包](/sdk/relay-sdk-0.1.53.tar.gz) SHA256 `9249e92cbf5df734b82b1b8e53a096e51ab8f6f75712f30cb4aff07d06879740`。已有 0.1.52 单笔调度可继续使用；只在需要按序发送一组已确定、互不依赖的委托时使用下面的方法。不要同时从两条路径发送同一任务。

```python
# scope 同下。事先持久保存每笔独立委托号、幂等键、账户、交易日和完整意图。
def save_child(index, receipt):
    save_receipt(intents[index]["idempotency_key"], receipt)

receipts = client.submit_orders(intents, **scope, on_receipt=save_child)
```

整组先验身份、基本形状和单户能力，每笔仍走标准单笔报单、当前准入和独立登记。序号从 0 开始，回调同步执行，逐笔返回不等成交。无组命令、无组幂等键、无自动重试，不调用旧批量接口。回调落地失败、接口报错、重现原单、发布未明或已知拒绝都停止。前序委托可能仍有效；仅按每笔原幂等键和原委托核对，不能整组重跑。异步柜台拒绝不保证能阻止后续发布，依赖前笔结果的调度请继续使用单笔方法。

Relay 重启时可从新版本首笔登记恢复同日初始额度，下一笔必须重新核对实际会话、代次、收件、账户账本及占用。恢复不查询柜台、不重发委托，也不将起始值发布为最新余额。换代、证据缺失、未决冲突按户核对。验收仍需真实 A 工作态、B 独立发布及撤 A 证据，见文末。

### 多标的发布性能底线

**2026-12-24 隔离基准，统一单户发布能力目标至少 20 笔/秒。** 原始对照数据保留如下；[统一优化方案](SECURITIES_HOT_PATH_PLAN_20261224.md)增加滚动最慢分组及持续负载，不代表 OC 成交速率。 SDK 仍是 0.1.53，无需改接口。正常订单流量与撤单共享现有滚动一秒上限；若账户设置 20 笔/秒，不能按下面的极限吞吐无限连发。应按同户可用余量分段调度，给撤单留量。未发布、已发布、执行未知必须按各自原键处理。52 笔按 20 笔/秒均匀调度预算约 2.6 秒，200 笔约 10 秒；5 秒不能保证覆盖任意长度的序列。

复现：使用 PostgreSQL 17 工具、Python 3 和本地 redis-server，脚本新建临时库和私有套接字，**不使用线上账户或服务**。

```bash
RELAY_TEST_ORDER_SERIES=1 RELAY_BASELINE_LOCAL_REDIS_SERVER="$(command -v redis-server)" \
  bash scripts/test-position-baseline-postgres.sh
```

622 行持仓及对应盘前快照、5,000 条历史心跳，52 个构造 ETF 代码循环四轮，单次 SDK 调用串行提交 208 个独立意图。计时含 SDK 预检、HTTP、PG 登记、Redis 发布、回执及每次 HTTP 返回前同步写入的模拟 working 状态。逐笔验证 208 个不同消息和流 ID、无重放、无中间查询。整轮低于 20 笔/秒测试失败。隔离户限额 100 笔/秒以测处理能力，不改实际配置。非 race 构建，三次独立启动：

| 轮次 | 208 笔总秒数 | 笔/秒 | P50 / P95 / P99 毫秒 | 最慢连续 52 笔分组（笔/秒） |
| --- | ---: | ---: | --- | ---: |
| 1 | 8.229 | 25.28 | 34.4 / 72.6 / 85.7 | 23.30 |
| 2 | 8.698 | 23.91 | 35.2 / 75.9 / 81.1 | 19.84 |
| 3 | 7.833 | 26.55 | 33.0 / 66.3 / 84.0 | 22.69 |

中间版本曾连续三轮超过 20，随后复跑仅 18.50；仅复用 Redis 连接后仍有 18.46（SQL 采样开启时 19.60）。保留硬门槛，同户发布锁内改用一次流量统计同时检查申报限制和撤单预算后得到上表。整轮达标不等于任意 52 笔或每个滚动秒都达标，仍需跟踪短时抖动。

这是环回 HTTP、构造证券目录、直接更新工作态的隔离结果。不含真实 Meridian、OC 报文传输与投影、策略落盘、成交或撤余；发生经济变化时仍须重新核算。不可与下方不同口径的 race 样本直接算提升倍数。部署后仍要按实际限额、混合成交及撤单、回报并发、网络延迟分段验收。

### 历史大持仓隔离复测

在下方压力复现命令上再设 `RELAY_TEST_LARGE_BOOK=1`，增加 622 行构造持仓和对应盘前快照。52 笔在途，0 次中间柜台查询。竞态检测开启，HTTP 受理至发布回执，不含柜台、网络或成交。单次对照仅供回归定位：

| 版本 | 总秒数 | 笔/秒 | P50 / P95 / P99 毫秒 |
| --- | ---: | ---: | --- |
| 已缓存占用，仍逐笔完整比较账户 | 10.94 | 4.76 | 204 / 257 / 284 |
| 修订一致时只另查未覆盖项 | 7.31 | 7.12 | 132 / 209 / 277 |

## SDK 0.1.52 联调

**[13:57 已部署](RUNTIME_PROCESSES.md#12月24日统一账户预留发布)**，服务版本 `7effd6b`。本机和内网域名单户能力核对通过，未代策略发送订单。请更新 SDK 与依赖锁，使用原客户端验证普通仿真，实测前保留旧串行配置。

核验 [SDK 包](/sdk/relay-sdk-0.1.52.tar.gz) SHA256 `0a509d4af349faf32992d857575caa243a0a3f82577b634fb3488610a0404a44`。门户与指定账户均需提供下列三项能力；能力声明不是当前柜台就绪或账户授权。

```python
caps = ("orders.account_submit.v1", "orders.intent_lookup.v1", "orders.cancel_intent_lookup.v1")
scope = dict(account_id=binding.account_id, expected_environment=binding.environment)
client.require_capabilities(*caps)
account = client.get_account_status(**scope, required_capabilities=caps)
# 准备一次；若已有同一组完整证据，可读 get_current_account_baseline。
snapshot = client.refresh_account_baseline(**scope, trade_date=iso_day,
    request_prefix=unique_run_key, on_receipt=save_query_receipt)
# 每笔先持久保存身份和意图；intent 包括 gateway_order_id、idempotency_key、
# YYYY-MM-DD 的 trade_date 和交易参数，不含 scope 与 condition。
receipt = client.submit_order(**scope, **intent)
original = client.get_order_intent(**scope, idempotency_key=intent["idempotency_key"])
# 仅在业务要求且原单确实可撤时执行，先单独保存撤单尝试身份。
cancel = client.cancel_order(intent["gateway_order_id"], **scope,
    cancel_id=attempt_id, idempotency_key=cancel_key)
```

- 账户统一预留回执的 `raw["account_managed"]` 为 true。不要把服务端回执中的条件传给下一单。仍传显式 `condition` 即原串行契约。不要降级成无环境断言的请求或批量命令。
- 首笔在原查询组首发后 3 分钟内且账本未变时登记。后续不要求每笔刷新四项，重新校验当前会话、代次、柜台日、收件、发布、现金、可卖、费用及额度。新查询、外部变动或重启可能要求按户恢复。不要把旧快照当作最新可用余额。
- 隔离 PG + Redis 实测：构造 A 工作态后手工通道发布 B，再抢同一份现金只通过一笔；SDK 能查原键、撤 A 及取回撤单凭证。另验 400 股两单占满、超卖拒绝、未明占用、撤单途中迟到成交。未做真实柜台撮合、跨进程联验或实盘交易。
- 压力复现：隔离测试环境设 `RELAY_TEST_ACCOUNT_LOAD=1`、`RELAY_TEST_BASELINE_PATTERN='^TestHuaxinTrialIsolatedFirstQuery$/^account_orders$'` 运行 `scripts/test-position-baseline-postgres.sh`，需本机隔离 PG 和 Redis 工具。一次竞态检查下的串行 HTTP 样本：同户两个 ETF 交替、52 笔同时在途、0 中间查询、10.41 秒、4.99 笔/秒；P50/P95/P99 192/265/269 毫秒。含本机受理至发布回执，不含 SDK 预检、真实网络、OC、撮合或收件；不是生产性能承诺。
- 请用新 SDK 先在普通仿真按文末场景核对，再切换正常调仓。准备/异常/收尾四查分别统计，恢复依旧用原键和原委托。生产仅凭仿真通过不能自动放行。

## 0.1.51 历史边界

- Chronos 可先验原键恢复、事件去重、位点提交、目标余量和分段计时。现有三项条件单及原键能力不证明可并发；SDK 0.1.51 不是切换信号。待 Relay 同批交付通用 SDK、按账户可核验的服务能力及实测结果，再移除正常执行中的逐单四查。
- B 发布未明时，按原单保留全量占用；能算出占用不等于允许发 C。只有确认同户资金、可卖量、申报流控及 C 所需其他证据仍可信才可继续。未确认的报单不能扩大撤单比例分母，也不能当成未发生、让出流量额度。当前 v1 继续串行。
- Relay 隔离库已验报撤发布未确认到已确认只占一次，及撤单途中迟到成交与重复明细。隔离 PG 与 Redis 已验证两笔在途委托可分别发撤单，无须互等撤成；在途状态由测试构造，不是实际并发报单。尚未完成多来源并发发布或跨进程恢复联验，未改线上交易行为。

### 原串行调用

- SDK 0.1.51 的 `submit_order` 只在带 `condition` 时接受 `expected_environment`。现有条件单验证整户修订，活跃预留会挡住其他标的，续片要求前单终态及释放。普通单、`submit_orders` 不提供同等环境、会话及资源保证。不能删条件、改用批量、拆换篮子或并发调用绕过。
- [当前串行调用及恢复](CHRONOS_UNIFIED_SECURITIES_HANDOFF_20261221.md#条件单笔与原命令取回)仍有效。据 Chronos 上午统计，准备与人工触发合计 11 组，9 组首次通过、2 组未确认关闭，成功组耗时中位数 14.875 秒。3 次本地登记、0 次发送尝试，不能据此宣称已消除中间四查；51 × 15.093 秒仅是估算。

## 统一服务目标

以[交易服务架构](ARCHITECTURE.md#统一证券交易服务)为准。终端、策略、SDK 的订单都按账户核算，不以是否属于同一任务决定能否同时在途。调用方无需指定资源核算起点或管理账户修订链；普通报单不要求有篮子。原 v1 条件单的显式检查继续保留。

Chronos 自行保存任务与各子单的映射，按每笔原键和委托身份追踪回报。不同标的无须互等终态；同标的是否分片、等待、补单由策略决定。未明不换键重报，不将已发布当作柜台受理。

## 资源与回报

- Chronos 按任务、账户、证券及方向维护目标，在途和未决余量不能再下。按账户、交易日、原单和成交身份去重，同身份异文停核。委托累计量不叠加到成交明细。例：目标 300 股，报 300 成 100 后撤单，未确认时可补 0 股；又成交 50 股，撤余确认且逐笔明细核平后目标差额为 150 股。差额不等于可直接报出的合法数量，仍须校验手数和实时资源。`reservation.remaining_qty` 不是任务剩余量。
- Relay 要在同一账户发布锁和事务内核对所有来源，包括手工、策略、SDK 和已观察的外部变动。现金共享，可卖量按交易所和代码占用。活动买单按限价全额含费用，活动卖单按原量占用并留费用；终态核平后仅保留已成部分的保守预算。未确认卖款不回补现金，当日买入不补可卖量，实费异步归集。新实测余额和已有扣减不能重复计算。
- 若现有新报、撤单数为 N、C，在途还需预留 R 次撤单，新报前要求 N+C+R+2 不超日限、(C+R+1)×10000 不超 (N+1)×撤单比例基点；滚动一秒只计实际申报。撤单另核时点流控，只消耗原单对应额度，不因同户 B 在途挡住撤 A。撤单未决不重撤，拒撤后原单继续占用，额度不足暂停新增。

## Chronos 现在可接的恢复路径

沿用已保存的条件单原键。以下查询只读 Relay，不启动新一组柜台查询；客户端须先绑定正确账户与环境。

```python
receipt = client.get_order_intent(account_id=account, expected_environment=env,
                                  idempotency_key=submit_key)
orders = client.list_orders_page(account_id=account, trade_date=day, gateway_order_id=oid)
fills = list(client.iter_fills(account_id=account, trade_date=day, gateway_order_id=oid))
# 仅在确已请求撤单时，以独立撤单键取回发布凭证
cancel = client.get_cancel_intent(account_id=account, expected_environment=env,
                                  idempotency_key=cancel_key, cancel_id=cancel_id,
                                  gateway_order_id=oid, trade_date=day,
                                  submit_command_id=submit_command_id)
```

1. 持久化意图与请求键后再调用。按原命令和原单核对回报，不靠到达顺序。丢响应先查原键；单笔缺事件先查原单及成交全部页，不直接触发全户四查。撤单仍用原 `cancel_order`，独立撤单键，凭证只证明发布。
2. `stream_events_resilient(account_id=account, last_event_id=cursor, on_reconcile_required=reconcile)` 从最后已提交的事件位点续收。事件入账、去重与位点一起提交；不能用时间戳替代。缺口回调核对 SDK 提供的账户快照，无法核平返回 False 并暂停调度；不装回调时缺口会抛错。SSE 重连不等于柜台换代。
3. **仅新能力启用后**才将 `BeforeReconcile / AfterTerminal` 从逐单四查改为局部收口。柜台重连、无法修补的断流、外部操作影响目标或资源不明时，暂停受影响范围，按户合并刷新，核对未决后再推进。停止任务即停止新报，跟完旧单；结束统一对账，未决单列。

## 调仓验收用例

服务端与 SDK 支持统一并发发送后，须由 A 的工作态、B 的发布凭证及 A 尚未终结的证据共同证明重叠，并验 B 在途时仍能撤 A。验 B 部成撤余、跨来源资源竞争、发布未明、重复乱序、断流恢复和最终对账。只有实际出现重叠，正常中间四查组数为 0 才计通过。

同批记录准备开始/完成、第一笔与最后一笔确认发布时间、最后终态和对账完成时间；按准备、异常恢复、收尾分别统计实际柜台查询组数和命令数。另列发出、拒绝、未明、成交笔数与数量、撤余，不把轮询、SSE 重连或发布算作成交。
