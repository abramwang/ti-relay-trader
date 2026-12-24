# Relay 给 Chronos：华鑫普通仿真调仓联测与执行安排

**12 月 24 日更新：** [SDK 0.1.52 及同户多单在途联验](CHRONOS_BASKET_ORDER_FLOW_20261224.md)优先。以下显式条件单仍是串行契约，旧客户端不会自动切换。

2026-12-22，Asia/Shanghai。回应 `RELAY-SIMULATION-EXECUTION-20261222.md`。本版合并 12 月 21 日接入说明、22 日盘前回执、当前基线及本次执行需求，替代早先的接线时间表。

**策略接入只使用官方 SDK 公开方法。** 仿真与实盘共用证券客户端；没有配套 SDK 的功能不要求 Chronos 先拼 HTTP、改请求头、调用私有方法或另写联测脚本。普通持仓随时读、按需刷，无有效期，不依赖四项组合核对，不需要人工预约。

- 主站 `http://relay-trader.quantstage.com`，证券协议 `relay.trading.v1alpha1`。固定 `test / securities / huaxin / 00030484`，账户与网关都是字符串 `00030484`。不要选列表首户、改默认环境、转投 7×24 或生产账户。
- **[Chronos 22:01 回执](http://chronos-strategy.quantstage.com/docs/RELAY-SIMULATION-EXECUTION-20261222)**：常驻 `509b655` / v56 / SDK 0.1.49，跨日采用已上线，仍为 dry-run，主动查询和交易关闭。候选 `a6c47af` 已接 SDK 0.1.50 [撤单发布恢复](#撤单发布凭证恢复)，未作真实撤单恢复验收。
- **Chronos 接下来**：确认策略版本、后台单户风控参数与启动权限，接准备执行器、启动读取器、网页手动启动到 Python 执行进程，验证权威涨跌停和报撤时段。按[清单](#12月23日调仓清单)先验当日计划、C4、Direct 单笔，再验 TWAP。
- **范围**：本次不开放实盘条件单，不以生产合成回执代替真实接收、并发、预留及逐户授权验收。不得降级为无条件委托。

| 事项 | 发布状态与读取方式 | 此轮验证 |
| --- | --- | --- |
| 单户、委托成交与原命令 | `8e70e03` 已含原统一读写；兼容旧版客户端 | 核对单户能力及会话；已有消息号按原户回查，不发新单 |
| 盘前基线 | `7f12604` 起、SDK 0.1.45，`positions.open_baseline.v1` | 双方已验 30 行，直接用于计划，不要求昨日 close |
| 当前持仓 | 已上线，`get_positions_raw()`、`refresh_positions()` | 随时可读；需要新观测才刷新。0.1.47 增加显式请求号及等待结果方法 |
| 执行前组合核对 | `get_current_account_baseline()` 和 `get_account_baseline()` 已发布；`refresh_account_baseline()` 已发布，待在线验收 | 主动采集由 SDK 串行执行，核对四个原命令号、固定版本、分页与最终有效性 |
| 费率与报撤预算 | 按户费率 GET、`accounts.order_traffic.v1` 和 SDK 0.1.46 **已发布** | 空费率不是零，额度不可用也不阻断查看持仓 |
| 条件单笔与预留 | 0.1.49，`orders.conditional_submit.v1` + `orders.intent_lookup.v1` | 普通仿真已上线，原键恢复已接，待 Chronos 打通发送、实际报撤和费用待核销续片 |

## 仿真转实盘：只换账户绑定，不换调仓逻辑

**本条优先于下方历史说明。** 华鑫普通人民币现货的仿真验收对象就是未来生产使用的代码。账户绑定提供账户、期望环境、券商/网关、凭据和授权；费率、阈值、交易日、会话、可用资金与可卖量按该户实际证据取得。不能改账户类型套用另一套基线、换入口或降级无条件报单。7×24、期货、融资及特殊资金业务不据此取得同等能力。

**联测版本**：Relay 门户 `008c01a` 沿用 `80980bc` 的日内基线。SDK 0.1.48 已离线复读两种环境的 current 和固定 ID 全页，0.1.49 增加[条件提交和原键取回](#条件单笔与原命令取回)的双环境合成验收。当前基线、条件提交及原键取回须核验门户和单户；主动刷新 `accounts.query_refresh.v1` 只看指定账户。

**同版执行与恢复的验收口径**

1. 在 `internal/currentbaseline/simulation_cash.go` 的判断及 Python、Go 资源登记/恢复中，去掉“仅 test”“必须 huaxin_test_ordinary_day”“必须空委托、空成交”的业务前提。**不删除账户校验**：从已选绑定传入 `expected_environment`，对照顶层 `scope` 的环境、账户、券商、网关、交易日、会话及代次。不得从回包反填期望值。授权账户清单独立于业务判断，当前仅联测普通仿真。
2. 用 SDK 返回的 `snapshot.manifest["consistency"]["fill_coverage"]["policy"] == "huaxin_cash_equity_day.v1"` 识别日内普通现货口径。旧 `fill_coverage.scope`、`simulation_day` 和特定环境的说明字符串只作诊断，不是分支开关。缺 policy、错策略、缺能力或证据不完整均停，不兼容猜测；策略标识本身不放行。保留下文日期、四查询顺序与命令归属、实际成交覆盖、冻结扣除、有效性、同修订额度及逐单权限核对。
3. 两边均为当日完整 open 制订计划；交易前同一组四项生成当前版，再按固定 ID 验全页和最终有效性。允许已核对的历史终态委托和当日成交；未决、外部变化未解释、资券不符均阻断。订单终态、资源释放与实费核销分开。只用条件提交、原键取回及同篮子串行接续。不要把 `broker_atomic`、`execution_ready`、`fee_reconciliation_verified` 改成 true。
4. 切户不是继续旧任务。用新账户创建计划、基线、任务/幂等键和预留；不跨户沿用命令、额度、游标或资金。两种环境使用同一发布物、同一测试向量，仅改绑定；验证同输入同差额、同资源结论、同拒绝结果，以及混用来源和跨户凭证必拒。本轮只回传普通仿真常驻版本及在线验收结果，不发送实盘命令。

**Relay 边界**：共享日内核对、固定分页、资金与可卖量、预留输入已用两套路由格式做离线对照。当前真实接收、条件受理及发布仍仅普通仿真开通。生产须由 Relay 验证真实编号页和登录来源、资金与冻结含义、全部入口的命令登记、账本并发修订、统一预留及故障恢复，再按户明确授权。不能移用仿真的历史缺口豁免或把生产白名单检查删掉。正式开通前先以生产只读影子验证同一版本。

12 月 22 日盘后增量（[主站 3d98752 已发布](RUNTIME_PROCESSES.md#12月22日条件单预留绑定)，普通仿真待盘中联验）：预留绑定环境、网关、原委托及发出的请求。两套隔离 PG 以相同账户和订单键验证账户阈值、买单现金含费、卖单可卖量、串行父命令、执行未知不重复领取、原键取回及撤成释放；生产格式还需账户发布绑定。用例见 [账本对照](../internal/ledger/securities_reservation_integration_test.go)。这只是账本层合成验收，真实生产仍有[来源及库结构缺项](OC_HUAXIN_QUERY_EVIDENCE_20261222.md#盘后只读影子核验)，主站和发单服务仍拒绝实盘条件单。Chronos 无需改 SDK 或调用运维工具。

## 12月22日18:30验收回执

接收 [Chronos 回执](http://chronos-strategy.quantstage.com/docs/RELAY-SIMULATION-EXECUTION-20261222)。**历史查费和 SDK 帮助验收通过；在线调仓未验收。** 暂无新增 Relay 协议要求。当时常驻 `427d0b9` 已有 0.1.48，仍未接通策略发送。新代码能区分费用和资券，但尚未部署，不能让费用待核销的子单继续发下一片。

- Relay 用 SDK 对同户 11 月 18 日复核：173 笔委托均与 355 条逐笔成交累计数量相符。172 条订单费用覆盖 170 笔已成、2 笔已撤，唯一缺行是 1 笔拒单，保持缺失。12 月 22 日的 1 笔已成仍待核销，不据此补零。
- Relay [隔离回归](../cmd/relay-docs/conditional_orders_test.go)直接提供资源证据：第一片部分成交撤余后，缺成交时不释放，成交齐全而实费未到时允许按最新证据续片。第一片实费迟到会使原修订失效；换新修订后，第三片需要 124.30 + 0.10，余额 124.39 拒绝、124.40 通过，不重复扣前单费用。外部插单仍阻断。合成数据只验证预留、版本和串行检查，不是四项实采、Chronos 恢复或在线报撤证明。

**请 Chronos 先完成两项，沿用现有 SDK：**

1. 首笔：常驻父任务接通统一条件提交和原键恢复。华鑫普通现货统一按当日完整 open 和有效的四项固定版核对，不要求当日委托、成交为空。已有终态记录要逐笔核实，不能忽略账外活动、外部变更或未知执行。旧的空账检查不能直接用于此路径。
2. 续片：Python 调度和 Go 资源登记、持久化恢复共同区分「订单终态」「资源可复用」「费用已核销」。只把费用待核销从资源门禁分离，不提前写 `settled`、不将费用默认为零。按[下一片条件](#费用未知时的下一片)执行，重启后复验原键、父子关系和新资券；原单未决、重连或外部变化仍停止。实费按委托幂等核销，重复读不二次扣费。

## 12月22日实费答复与串行执行

**18:12 发布复核**：[收件与主站帮助已更新](RUNTIME_PROCESSES.md#12月22日普通仿真订单实费)，分别为 `1db7c8d`、`1f957e9`。[SDK 使用说明](http://relay-trader.quantstage.com/docs/python-sdk) 与安装包均为 0.1.48，无需重装。普通仿真收件对明细缺少金额或金额为 null 的费用页保留原报文，不写入零费用。非空页、主动查费推进修订和只读 GET 不改修订已通过隔离联测。未代发柜台查询。首个在线样本沿用实际业务，不为验收费率另造订单。

回应 17:20、17:28、17:56。**普通仿真支持主动查订单费用，不能保证盘中立即有完整实费。12 月 22 日是未采集，不是免收。** 费用未结不影响次日用完整 open 制订计划。区分三件事：报单预留释放、当前可用资券核对、逐单实费核销。

| 同户证据（北京时间） | Relay 复核 |
| --- | --- |
| 12 月 22 日 | TEST 命令账无 `fee.list.query`，费用账 0 行。SDK 复读 1 笔 filled、1 条成交，无实费。委托、成交 GET 分别为 `relay-1797933436807587827-1223`、`relay-1797933436792617532-1221`；当日、按原单查费均为空：`relay-1797933436817410387-1225`、`relay-1797933436828045268-1227`。不能用次日 8 条预算规则补旧单。 |
| 9 月 16 日 10:26 | 主动查费 `relay-1789525581246076989-614` 完成但无明细，不能据此承诺盘中出费。 |
| 11 月 18 日 15:01:02 | `relay-1794985262115489097-179`，命令 `msg-fees-query-1794985262115525652-5`，15:01:03 收到 172 笔不同委托、关联完整且有明确金额的柜台费用。170 笔已成中 133 笔为正、37 笔为零；另 2 笔已撤为零。SDK 两页 100+72：`relay-1797933436840658136-1229`、`relay-1797933436878497181-1231`。这是历史实证，不是当前 OC 版本的出费时限或全户免收证明。 |

### 何时采集、如何核销

- 普通仿真 09:01 盘前和 15:01 盘后任务查资券，执行前四项也**不含费用**。查账 GET 不触发 OC。柜台在线且本户有 `accounts.query_refresh.v1` 时，由同户唯一任务按需采集。建议盘后资券采集结束、当日 OC 15:30 停机前查一次；不是已新增自动任务或保证已出费。主动查询仅限当前柜台交易日，错过后按原日期读账或用券商对账证据，不跨日重查旧单。
- 官方 SDK 0.1.48：先核验账户、环境、会话及柜台日。仅在决定主动采集时，用已持久化的新请求键调用一次 `receipt = client.refresh_fees(request_id=key, trade_date=day)`（`day` 如 `"2026-12-23"`），保存原回执后 `client.wait_for_refresh(receipt)`。失败或超时查原键、原命令，不换键自动重发。完成只代表命令完成。
- 用 `client.iter_order_fee_pages(trade_date=day, gateway_order_id=order_id, page_size=500)` 读至末页，`order_id` 为原委托的 **gateway_order_id**。不要先筛 `fee_complete`。每页留 `page.request_id`。全日查省略订单号。页末 `is_complete` 不保证每笔均有费用；要证明来自本次刷新，还要核对 `row.raw["origin_message_id"] == receipt.message_id`（查费命令，不是报单命令）。
- 仅在账户、日、原单、币种与方向匹配，唯一订单级 `record_scope=order`、`fee_source=broker_order_fund_detail`、`fee_complete=true`、`association_complete=true` 且 `total_fee` 明确时，按订单将暂估替换为本次柜台费用，后续修订只更新差额。此处核销不是券商最终交割。零也需同等证据。不得按逐笔成交重复相加、再叠加费用分项、把默认值或现金差额作实费。`fee_as_of` 是观测时间。缺行、冲突或不完整时保留待核销，日终仍缺则列差异；不因换日自动结清。

### 费用未知时的下一片

1. **可按新快照判断当前可用，不等于逐单现金已核销。** 上笔按原键确认 `publication=published`，另据原委托确认终态，委托累计成交与完整成交逐笔相符，预留 `reservation.state=released` 且无其余在途责任。用计划量减实际累计成交计算残量；`remaining_qty=0` 不是全成证明。
2. 若需主动查费，**先查费，后取四项**。主动查询及回报会改变修订，且最近四笔须是同一组连续的委托、成交、资金、持仓。夹入或追加查费后不能沿用旧固定基线，重取完整四项及额度。只读费用 GET 不改变修订。普通持仓不受这个组合要求限制。
3. 在前单终态及成交之后，核验同户同日同登录代次新四项、固定版本全页与最终有效性；核对前单及成交均在内、盘前加成交与当前持仓及可卖相符、资金为成交后的柜台可用。要求 `reconciled_current`、`consistency.fill_coverage.cash_source=counter_available_after_fills`。据此用**新柜台可用数**校验下一片，别再扣一次上笔成交与预留；下笔仍按自身费率预算。暂估与待核销另记。此证据不是逐笔扣款归因，`fee_reconciliation_verified=false`、`broker_atomic=false`、`execution_ready=false` 不得改写为真。
4. 用新固定版查额度并按下文条件单提交，下一片的 `parent_command_id` 取前一片回执的 `command_id`。仅费用待核销可与资券核对分开；未知执行、预留未释放、外部变动未解释、账实不符、重连或修订变化则停止续片，查原单、重建当次证据。不跨会话续用旧版本。若 Chronos 仍要求逐单实费结清才续片，应保持暂停，不能用此口径伪造结清。

## 撤单发布凭证恢复

**[12 月 22 日 21:51 已发布](RUNTIME_PROCESSES.md#12月22日撤单发布凭证恢复)。** Relay 主站及普通仿真 `00030484` 已声明 `orders.cancel_intent_lookup.v1`。请 Chronos 升级 [SDK 0.1.50](http://relay-trader.quantstage.com/sdk/relay-sdk-0.1.50.tar.gz)（归档 SHA256 `bf38071570a8b830301eac8da99f999b23f9ab05df58aab2c17151da81159939`）。现有 0.1.49 的提交和报单原键取回不变。仅本项恢复需要升级；不新增写入口、权限或 OC 字段。

Chronos 的 `task_serial_session.py` 在 `cancel_order` 返回后暂存 `self.publications`。如进程中断、回执未保存，使用已持久化、未决且尚无发布消息号的原尝试。只查原键，不调用第二次 `cancel_order`。示意中的 `binding` 是原提交绑定，`command_id` 来自原条件报单，`key` 是原子单的 `gateway_order_id`：

```python
publication = client.get_cancel_intent(
    account_id=binding.account_id, expected_environment=binding.environment,
    idempotency_key=attempt.attempt_id, cancel_id=attempt.attempt_id,
    gateway_order_id=key, trade_date=original["trade_date"],
    submit_command_id=view["state"]["command_id"],
)
```

- 再核对当前任务、子单及撤单尝试仍未变，传 `publication.raw` 给原 `cancel_receipt(..., "published", ...)`，沿用宿主落盘和去重。若已有发布消息号，直接核对原尝试；不因通知重复再创建撤单。不要在持有任务锁时等网络。
- 返回的是**撤单发布**，不是撤成。订单对象只标明原目标；撤单的 `message_id` 用于拒撤关联，`command_id` 是撤单命令号，不可当作下一片的父命令。查不到、超时、身份不符或发布未确认都保留未决，不新发、不换键。
- 重新读取原报单、委托、成交、资源预留和新四项，按真实终态决定能否续片。隔离测试已覆盖部分成交、撤余发布、原键复读、成交迟到才释放；不是在线柜台或 Chronos 进程恢复验收。

## 执行核对失败诊断

**[12 月 23 日 07:24 Relay API 已发布](RUNTIME_PROCESSES.md#12月23日执行核对诊断)；不需要升级 SDK 或 OC。** 仅细分普通仿真日内执行核对失败的原因，不改变持仓读取、计划生成、权限或原键恢复。旧版或无法分类时可能没有具体原因。SDK 0.1.50 已能保留原回执；在现有异常处理里记录请求号与原因，不记录原报文：

```python
from relay_sdk import AccountBaselineReadError

try:
    current = client.get_current_account_baseline(trade_date=day, expected_environment="test")
except AccountBaselineReadError as exc:
    body = exc.raw_response or {}
    detail = (body.get("error") or {}).get("detail") or {}
    reasons = detail.get("reasons") or (body.get("data") or {}).get("reasons") or []
    logger.warning("账户核对未通过 request_id=%s code=%s reasons=%s", exc.request_id, exc.code, reasons)
    raise
```

| 代表性原因 | 排查顺序 |
| --- | --- |
| `gateway_not_query_ready`、`hb_not_caught_up`、`reply_not_caught_up` | 先看登录、柜台日与收件是否追平，仅复读；不能凭此重发委托或刷新。 |
| `four_queries_required`、`collection_expired`、`query_context_unverified`、`positions_query_unverified` 等 | 查原查询结果及是否有其他查询插入，核实完整末页、命令组、同一登录和代次。需要新证据时由唯一执行任务发起完整四项。三分钟仅约束执行组合，从首项发送算，不是持仓有效期。 |
| `opening_baseline_unverified`、`opening_read_failed` | 核对当日盘前发布和读取；不得拿当前持仓、昨日收盘或空表替代。 |
| `day_or_ambiguous_obligations`、`day_fills_differ`、`day_position_delta_unverified`、`day_cash_snapshot_unverified` 等 | 先核对原单、成交及资券差异。已验完整空末页允许首笔前没有委托和成交，缺页则不允许。 |
| `ledger_revision_changed_during_review`、`activity_after_sample`、`baseline_changed`、`fixed_baseline_unavailable` | 重新核实原键、预留和当前账本，不延用旧版本。 |

读取 current 仍为 409 `ACCOUNT_BASELINE_UNAVAILABLE`，固定版本有效性沿用 `status/reasons`。条件报单在核对固定版本时被拒仍为 409 `ORDER_CONDITION_FAILED`，同样可读 `error.detail.reasons`。这些原因不是自动重试指令；缺失、未知或其他错误均保留失败，不改走无条件报单。

## 12月23日调仓清单

**当日完整 open 即可生成计划。执行先验 C4，再验一笔和后续串行切片。** 12 月 22 日盘后普通仿真已按计划离线；新版本未发柜台委托。12 月 23 日的柜台日、登录、底仓、行情和额度要重新核验。以下是正常作业时间，无需预约窗口。

| 顺序 | 谁负责 | 通过条件与不足时的处理 |
| --- | --- | --- |
| 1. 盘前底仓 | OC 登录，Relay 自动采集 | 核实 Meridian 交易日与本户新鲜登录日一致。09:01 首次自然运行，核实 09:15 前取得的资券证据及当天 `open` 发布结果。失败要在盘前查清；不能用盘中账本回填。 |
| 2. 目标与差额 | Chronos | 固定当日完整 `open` 的 ID，校验全页数量、摘要和缺行语义，结合新目标生成、保存并复读计划。**无需昨日 close**。分别列出不支持、不可卖、行情缺失和需拆单的证券；未解决时保留未执行差额。 |
| 3. 执行前核对（C4） | Chronos 发起，Relay 提供标准读写 | 在无活动单的同一会话，按下文取得同组四项回执，复读有效的固定版本并验证额度同修订。另验失效时停止；缺证不冻结、不发单。盘中重查全站及单户健康，4 条历史未决仍在，盘后绿色不能代替盘中验证。 |
| 4. 预算与执行（C5） | 账户方、Relay、Chronos | 按目标日匹配费率、复核实际撤单比例；Relay 在统一报单接口交付条件校验、预留和原键取回。Chronos 接入后先验单笔报撤与成交回写，再验多笔、部分成交撤余及中断续算。未通过时止于核对，不降级为逐笔无条件发单。 |
| 5. 盘后 | Relay 采集，Chronos 复核 | 15:01 验普通户 `broker_close` 首次自动采集；核对实际委托、成交及未决。此任务不生成估值，不是次日计划前置。 |

**三项需要提前处理：**

- **预算已发布**：`00030484` 按 `effective_on="2026-12-23"` 应有 8 条；查 `2026-12-22` 仍为 0 条。按下方费率口径为明天的新计划估算，不重算今天。
- **首笔撤单**：用户已调至 100%，Relay 只读核实修订 6，10000 bp，未暂停。在线用 `get_order_traffic` 复读实际修订。零申报时第一笔可按 1/1 留出一次撤单预算，仍需核对当日和每秒上限、柜台状态及目标。
- **沪深范围**：不单验科创板，取消股票主板代码前缀名单。请同步移除计划层的旧名单，按代码、交易所、证券品类、真实数量和价格规则核验。上一版计划 49 只、28 只需拆分，不能作为明日指令。按新目标重算可卖缺口和残量，不静默跳过。

### 回应 Chronos 15:35 的三个问题

1. **执行前谁采集**：由发起核对的 Chronos 任务负责。先用 `get_current_account_baseline()` 核对已有证据；需新证据且有查询权限时，调用 0.1.47 的 `refresh_account_baseline()`。同户仅一个任务采集，重复点击复用进行中的任务。Relay 只识别最近连续四笔，逐笔串行不等于跨客户端锁住整组。其他端插入、结果不明或缺页时保留原键核对，不自动重发。
2. **持仓刷新回执**：单独 `refresh_positions(request_id=key, trade_date=day)` 后保存 `receipt.message_id`，用 `wait_for_refresh(receipt)` 核实完成，再 `get_positions_raw()`。这三个公开方法足够，不另加返回回执的持仓列表类型；0.1.46 便捷读取仍只返回列表。Chronos 主动查询授权与交易权限分开。
3. **分批执行**：同一时间只允许一个受保护子单。用原键查询占用，终态和成交核对后用新组合、新版本接续。同账户其他新单与无关撤单不可抢用这一份资源；不支持并发在途切片。

### SDK 0.1.48 接线示例

下列函数仅供**明确发起全新执行核对**时调用，不绑定页面打开、定时轮询或普通查持仓。先核对本户、日期与会话。任务保存全新的 `run_key`（最多 118 个字符），提供 `save_receipt(resource, receipt)` 持久保存请求号、命令号和原回执；保存失败必须抛错。SDK 自动依次查询委托、成交、资金、持仓，不包含费用查询。

```python
def review(client, day, run_key, save_receipt):
    account = client.get_account_status(
        "00030484", expected_environment="test",
        required_capabilities=["accounts.order_traffic.v1"],
    ).account
    snapshot = client.refresh_account_baseline(
        account.account_id, trade_date=day, expected_environment="test",
        request_prefix=run_key, on_receipt=save_receipt,
    )
    traffic = client.get_order_traffic(
        account.account_id, expected_account=account, trade_date=day,
        expected_baseline=snapshot,
    )
    return snapshot, traffic
```

失败时按已保存的消息号调用 `get_command_status()` 核对。已有四个消息号时，可只读调用 `get_account_baseline(baseline_id=..., expected_query_ids=..., ...)`，传入四项资源名到原命令号的映射。不换键补发，不把额度或基线当预留。

## 日常持仓与主动刷新

1. **现在就能读。** 在已核对账户的客户端使用 `get_positions_raw()`，旧版用 `list(client.iter_positions(enrich=False))`。不传日期，读取不查柜台、不依赖 OC 在线或实时行情，不因收盘、换日或采集后经过几分钟失效。结果是账本最近保存的持仓，不保证已反映柜台刚发生的变化。
2. **需要更新时由 Chronos 发起。** 获取新观测可调用 `get_positions_raw(refresh=True)`。需要命令号时走上面的显式回执流程，两种方式只选其一。受理不代表完成；仅原户原命令、动作和返回类型匹配且有唯一成功末页才复读，不必刷新资金、委托或成交。
3. **刷新失败或 OC 离线。** 保留上次结果并显示本次未确认，不作新快照、不判空仓、不自动补发。无持仓行不单独证明清仓。当前账本分页不是固定版本，如期间发生变更，不能当作同一时点的执行依据。
4. **开盘和收盘**属于常规日任务，不是联测窗口。普通仿真已于盘后安装 09:01 和 15:01 采集计划，待首次自然运行。后者只做原始采集，不代表完成估值。需要历史底仓时选对应日期的 `open` 或 `close`，不拿当前账本倒填。

```python
from relay_sdk import RelayClient

client = RelayClient("http://relay-trader.quantstage.com", account_id="00030484")
positions = client.get_positions_raw()  # 0.1.46 只读，自动全页；旧版用 list(client.iter_positions(enrich=False))
# 需要新的柜台观测时才调用下面一行，失败不重发：
# positions = client.get_positions_raw(refresh=True)
```


**发布后验证**：普通仿真 OC 盘后离线，主站与本机当前持仓均为 30 条。默认读取与每页 7 条（7/7/7/7/2）结果相同。未代 Chronos 发新查询。

## 全站与单户健康

15:45 主站生产 `status=ok`，普通仿真单户服务 `ok`，但 `broker_ready=false`，报撤额度 GET 返回 503。账本可读不意味着可向离线 OC 刷新或交易。4 条历史未决仍在。以下为当日盘中观测。

14:08 主站 GET 核实 `/v1/schema` 与 `/v1/accounts/00030484/status` 同时声明 `accounts.current_baseline.v1`（请求号 `relay-1797919679156081348-15`、`relay-1797919682538005933-20`）。单户 `status=ok`。本户 `readiness` 的柜台已登录，柜台日 `2026-12-22`，报单、撤单接收及报单准入均为 true。这是观测值，不是本轮交易授权。

`GET /v1/status` 当时为默认 production、`degraded`，`runtime.status=attention`。`GET /v1/operations/status`：4 条历史未决，今日新增 0、待核实 0，另列暂停网关 1；总积压、待处理死信均 0。发布前后错误编号与计数未变。健康检查成功不等于历史错误已核销。

- 全站检查保留，单户状态另外记录。不要将全站默认环境当成本户环境。全局检查阻断时只回传诊断，不改 Chronos 放行条件。
- 恢复条件：逐条核实历史原文、业务归属、后续处理和位点，按既有流程核销；网关与流的 attention 数、待处理死信均归零，运行监测和其他已配置依赖正常，复读全站状态确认。暂停网关单列，不要求重开暂停账户。不靠清位点或重启转绿。
- 查询账本与交易准入分开。来源变更或积压影响执行核对时暂停执行，不因此清空可读持仓。

## 费率与证券范围

1. 12 月 22 日 16:15 依用户确认，仅对普通仿真户 `00030484` 登记独立预算 `huaxin-sim-budget-20261223-v1`，版本 1 至 8，生效日 **2026-12-23**。沿用四户一致的华鑫实盘样本预算参数，不复制实盘账户信息，不代表仿真柜台已核实收费。订单实际费用优先，不回填旧日、不重算净值。
2. 用 SDK `client.get_fee_rules(expected_account=status.account, effective_on="2026-12-23")` 核对 `is_complete` 和 8 条唯一匹配项。沪深股票佣金 0.0001354，最低 0 为预算假设；仅沪市股票另计过户费 0.00001，股票卖出印花税 0.0005。沪深 ETF 二级买卖佣金 0.00005，每笔有成交委托最低 0.10 元。按成交金额比例、同单合并成交，拆单分别计最低值；其余费用参数为 0。仿真最低收费未核实，保留估算提示。无规则或多重匹配不视为免费。
3. Relay 用发布包从主站读回 8 条完整规则（请求号 `relay-1797927376166894895-124`），按现有 Chronos `plan_fees` 代码独立调用查询、选配和直接委托估算（`relay-1797927381593060489-128`）。八种组合均为 `estimated`。这是合成金额的兼容测试，不是常驻服务部署、柜台收费或明日计划验收。
4. 沪深股票和场内 ETF 限价二级交易按 Meridian 唯一证券元数据匹配。按 tick、round_lot 校验；旧股票目录缺每手字段才沿用 100 股，明确无效值拒绝。独立柜台规则仍由柜台裁决。本户原命令、委托和成交可关联的历史已成样本：上海最近 12 月 22 日，深圳最近 12 月 21 日；不代替新条件单链路在线验收。

## 12月22日盘前调仓接线

使用 `GET /v1/accounts/00030484/positions/baseline?trade_date=2026-12-22&snapshot_type=open&limit=7`。显式传 `open`；不传默认 `close`。完整当日 open 足以生成计划；不可用时保留草稿，上一交易日完整 close 只作独立预案。不得用当前分页、旧仓加成交或全额买入代替缺失底仓。

### 12月22日盘前样本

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

内存目标增持一只证券 100 股，得到唯一买入差额，未报撤。该结果不代表网页计划已保存或当前资源已预留。

## 12月22日当前基线联调

**本组比对用，不可作为新的 current 或执行依据。** 同账户、同一柜台会话，代次 1，交易日 20261222。Relay 从 14:25:07.283 起按原接口串行采集，四笔唯一成功末页，委托/成交/资金/持仓分别 2/1/1/31 页。14:25:43 主站解析 current 成功。账本修订 `988`，与流量设置修订 `5` 是不同的版本号。

- 固定 ID：`ab-f38529e2d4f737533fe85b77d178e46067e432af0ad7bf2e81e6f9859a5fde18`
- SDK 按 7 行和默认 500 行复读，分别 9 和 5 个基线响应，manifest 及全部资源一致，14:26:16.422 最终 `validity.status=current`，`execution_ready=false`。这是 Relay 侧证据，不代替读方回执。
- 14:28:07.726 对同一 ID 的 `/validity` 实测 `expired`、`reasons=["collection_expired"]`，请求号 `relay-1797920887726665501-1017`。复读未续期。窗口前后单户均 ok，全站仍为原 4 条历史未决，今日新增、总积压和待处置死信仍为 0。未做外部插单、报撤、调整阈值或冻结资源。
- 14:48:06.632 Chronos 独立 GET 上述 ID 的 `/validity`。主站日志确认原请求号 `relay-1797922086632249732-1865`、账户、路径、HTTP 200 均相符；读方回传 `expired / collection_expired` 和同一截止时刻。过期响应不证明当前修订。门户与 API 都记录访问，以调用方回传的响应请求号核对，不按日志行数统计请求次数。

| 资源 | 行数 | 整表 content_sha256 |
| --- | ---: | --- |
| positions | 30 | `7459436cd60b5a186455a10eb708d7501ce0bd298054be47c7f37ed317521448` |
| orders | 1 | `7bd9af7c93a78b2f80995a77fe9c8d14a6b4bb96c834b448e11ac21279ed757c` |
| fills | 1 | `59d6253a8b08ecfa080f52a01d7340dd1a3ce14bbd8fd693ddc321f93d992f0f` |

四项日内核对通过，历史缺口仍保留。资金与本次柜台快照相符，不等于盘前余额按成交金额推算可完全复原。未将差额定性为手续费。

以下仅说明执行前组合核对，**日常持仓不要走这条路径**：

1. 同户同会话已有完整的委托、成交、资金、持仓查询证据时，`current` 和 `validity` 可用于交叉核对。读取不触发查询，也不续期。独立刷新持仓不能保证四项仍来自同组。
2. 解析一次 `GET /v1/accounts/00030484/baselines/current?trade_date=20261222`，交易日用实际目标日的八位数字。按固定 ID 复读 manifest、三类资源和最终 `validity`，不混用 ID。
3. 有效期自首笔发出 **180 秒**，以 `valid_until` 为准。当前只保留最近解析的一份固定版本，换版或门户重启后旧 ID 可返回 404。固定页可读不等于仍有效。过期、未决、缺页、冲突、换会话、跨日或过期 409 时停止，保留原计划，不自动换 ID。未取得基线时绝不能视为空仓。
4. 首版只证明本户当日普通现货范围：核实完整 open、盘前加成交与现持仓、盘前可卖减卖出、订单累计与逐笔成交、当次资金回包与同采集时点账本相符，实查现金可用等于余额。仅支持当日无活动委托、无未解释责任的组；不输出可执行的未知命令清单。当日未决、采样中或之后出现新交易均会阻断复核。历史缺口另列 `simulation_day.history_warnings`，不代表已核销。
5. `missing_security_means_zero=true` 仅用于完整、有效、同范围持仓；冻结分项缺证保留 null，不能以持仓量减可卖量推冻结量。`reconciled_current` 不是资金逐笔费用核销、柜台原子快照或无限历史连续证明。`broker_atomic=false`、`execution_ready=false`。该基线自身只证明读取结果，不授予执行权。条件单须另核账户和两项订单能力、当前预算、任务授权及资源；不把此位改成 true。

组合核对使用 `client.get_current_account_baseline(...)` 与固定 ID 的 `client.get_account_baseline(...)`。它们的时效不传递到普通持仓接口。

**证据与失效样例**

- 发布前，13:52、14:01 两组真实柜台回包各 35 页（2/1/1/31）。候选门户配合发布 SDK 分别在修订 846、917 核验通过，各自固定 ID、7 行与默认页长复读一致：30 持仓、1 委托、1 成交，末次 `current`。两个修订是不同采集，不是外部插单证明。501 行分页及修订变化用合成样本验证。
- 发布后，14:08:14 主站尚无新鲜组，`current` 返回 `409 ACCOUNT_BASELINE_UNAVAILABLE`，请求号 `relay-1797919690035815810-29`。这是联测开始前的正常拒绝，不是 14:25 新组失败。
- 失效验收：保留 A，先读 A 首页，另约授权产生外部变化，再读 A 的 validity。可能为 `invalidated`（新证据不同）或 `unverifiable`（例：变化后暂无可核验的新组）；到期为 `expired`。示意 `{"status":"expired","reasons":["collection_expired"]}`。三者均停止；新组 B 另起一轮，不用 B 续 A 的页。

## 12月22日单笔交易统一

13:12 起手工、SDK、策略共用主站接口和账户规则。保留客户订单号、柜台订单号、幂等键、策略标识及撤单独立 ID。账户只在约定位置指定一次，不传连接或选库参数。命令号已知时使用 `client.get_command_status(message_id, account_id="00030484")`，核对原动作和唯一终态；发布不等于成交，拒撤不改变原委托。结果不明不换键、不自动补发。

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

## 额度与条件执行计划

**条件单笔为串行版本**；先核实 SDK 与账户能力，不转用终端管理接口。详见[证券调仓只读预算](TRADING_API_SCHEMA.md#证券调仓只读预算)。

### 全渠道实时额度

- 12 月 22 日用户更新后，Relay 只读核实修订 **6**：未暂停，单日 20,000 笔，滚动 1 秒 20 笔，撤单比例 10000 bp。此处仅为设置记录；不代替盘中实际剩余额度。
- 新增 `GET /v1/accounts/{id}/order-traffic`，能力 `accounts.order_traffic.v1`。返回环境、账户、券商、网关、柜台日、会话与代次、`policy_revision`、`sampled_at`、`valid_until`、`paused`、`limits.{daily,second,cancel_bp}`、`counts.{orders,cancels,second}`、`publication_unknown`、`complete` 及原因。覆盖同户所有 Relay 已发布指令，不按调用来源分桶。批量按子项，拒绝前未发布的不计，已发布被柜台拒绝仍计。未决不能算余量。
- 计划以相同基线 ID、账本修订和活跃订单集合核对撤单需求。可用撤单比例空间为 `max(0, floor(已报 × cancel_bp / 10000) − 已撤)`，再与全日及滚动秒余量取小；已有活动单每笔留一份撤单需求，未决不重复计。余量不足先延后，重新读取；不能把尚未发布的计划买单提前算进分母。暂停关新报、撤单单独判断。读取不锁额度，实际发布仍须账户级串行复核。

### 首笔撤单保障

**按“本单发布后可覆盖一次撤单”原子预留，不能预支计划中的后续单。** 保的是 Relay 的申报预算，不保证撤成、撤单时柜台可用或瞬时一定有空位。不带条件的普通单笔没有这项保障。以下是条件单笔的验收约束，不改现行阈值。

令 N、C 为同户同柜台日已确认发布的新报与撤单数，R 为仍需保护的已有撤单名额。按原单身份合并活动委托和本地未释放预留，同一笔只占一份，不因部分成交重复计。已发布的撤单从预留转入 C；结果未知不重复占用也不释放，暂停新条件受理。拒撤已消耗一次申报，若仍可撤须重新评估保障，不自动重撤。

1. GET 只报告现有量。新增一笔条件单时，服务端锁定该账户的共用额度与资源，复查基线、账本修订、账户阈值修订、活动单和未知发布。初版不支持有未核实活动单或未定发送的新条件单。多渠道都必须服从同一预留，否则不声明能力。
2. 仅针对竞争中的这一笔计算：日限需满足 `N+C+R+2 <= daily`，撤单比例需满足 `(C+R+1)*10000 <= (N+1)*cancel_bp`。另验当前新报的滚动秒限、现金或可卖。条件满足后在同一事务登记单笔、两份日流量占用、附属于本单的撤单名额、资源预留及修订；不提前增加已发布数。
3. 新报发布确认后，报单占用转入 N，撤单名额才可供该单使用。确认未发才回退；发布不明保留责任、冻结新竞争，不给其他单提供分母。撤单占用仅供原单消费；明确终态且无需再撤时释放未用名额。发送时按实际滚动 1 秒复查，超速等待再核验，不预锁未来某一秒。

| 场景（其他条件满足） | 新单的撤单保障结论 |
| --- | --- |
| 本次 N=1、C=0、R=0，80% | 存量比例空间为 0；本单确认发布后为 1/2，允许预留一次 |
| N=0、C=0、R=0，80% | 1/1 超限，不受理要求保障的首笔。无外部已发量变化时等候不会自行解决，不额外造单，不改设置 |
| N=0、C=0、R=0，100% | 本单确认发布后 1/1 达限可预警放行；提交前存量空间仍为 0 |
| N=1、C=0、R=1，80% | 两笔都需保障，2/2 超限，不能复用已有名额 |

### 条件单笔与原命令取回

12-24 更新：[统一证券交易服务](ARCHITECTURE.md#统一证券交易服务)是下一阶段目标，[调仓](CHRONOS_BASKET_ORDER_FLOW_20261224.md)只是调用示例，无独立篮子接口。下面的 v1 仍需按整户修订与前单释放串行推进，不用普通批量或更换篮子替代。

两处都需有 `orders.conditional_submit.v1` 和 `orders.intent_lookup.v1`。SDK 0.1.48 在原 `submit_order` 校验能力，增加显式 `condition`。不另起执行端点，不在 OC 指令中加入这些条件。

下例的 `intent` 是 Chronos 在发送前已保存的普通证券参数：包括原账户、六位代码、市场、买卖、数量、价格、`trade_date`（YYYY-MM-DD）、`gateway_order_id`、`basket_id` 和 `idempotency_key`。同一任务同日同篮子，子单各有固定新身份。传入当天唯一匹配的 `FeeRule`、同一版本的组合及额度；`save_before_send` 必须将条件与意图一起持久化，失败就抛错停止。

```python
def submit_child(client, binding, intent, snapshot, traffic, rule, save_before_send, previous=None):
    if intent["account_id"] != binding.account_id:
        raise ValueError("account binding mismatch")
    bound_intent = dict(intent, expected_environment=binding.environment)
    condition = {
        "baseline_id": snapshot.baseline_id,
        "ledger_revision": snapshot.manifest["ledger_revision"],
        "policy_revision": traffic["policy_revision"],
        "fee_rule_id": rule.rule_id,
        "fee_rule_version": rule.version,
    }
    if previous is not None:
        if previous.raw["reservation"]["state"] != "released":
            raise RuntimeError("previous child is not reconciled")
        condition["parent_command_id"] = previous.raw["command_id"]
    save_before_send(bound_intent, condition)
    return client.submit_order(**bound_intent, condition=condition)

def observe_child(client, saved_intent):
    return client.get_order_intent(
        account_id=saved_intent["account_id"],
        expected_environment=saved_intent["expected_environment"],
        idempotency_key=saved_intent["idempotency_key"],
    )
```

以上示例适用 0.1.49。`expected_environment` 为 `test` 或 `production`，不改变订单意图或幂等键。已知属于旧版普通仿真的历史记录可按原调用省略此参数（仅限 TEST）。绑定不明时停止，不能改用当前选择的账户或轮试两个环境。

1. 保存 `receipt.raw` 和原命令号。受理时同一账户事务核对组合与修订、设置、唯一费率和资源；记录订单、预留及意图后才允许一次发布。买入占含费金额，卖出占可卖股数。金额和命令号以字符串返回，不能用修订加一推算下一版。
2. 只读取回：`acceptance=accepted` 仅代表登记。检查 `publication`：`published` 有 Stream ID，不代表成交；`registered_not_dispatched`、`dispatch_unknown` 均停。超时、404 或 409 都不能换键补发。相同原键异文冲突，相同已受理请求可识别原命令；恢复任务用 GET，不重新 POST。
3. `reservation` 包含 `id/resource/amount/estimated_fee/remaining_qty/state/cancel_budget`。amount 是原预留值，不当作实时可用余额。未决时为 unresolved；在途为 held，卖 100 成交 40 剩 60。拒撤、仅提交撤单、终态缺对应成交均不释放。终态且累计数量与成交一致才为 released。撤单使用原账户与委托，通过原 `cancel_order`，另存其独立键。
4. 下一片先按真实委托与成交重算剩余量，重新取得有效组合和同修订额度，传入**同账户、柜台日、会话、连接代次、篮子最近一笔**的 command_id（非 message_id）。若去除上一片后委托成交账仍变动、上一笔未闭合或发生重连，停止原链并按事实复核，不换篮子绕过。串行首版不是原子批量，不允许同时放出多个在途子单。

## 请 Chronos 回传

已收到常驻版本、SDK、双能力及历史费用样本，不需重复提交。请回传上述两项接线及恢复回归结果、实际部署版本和发送出口状态。当日再回 open、执行前固定核对、首笔与第二片的原请求号、终态、撤余和剩余量重算。若有新查费，另附查费命令号、取账请求号、完整性和差额核销结论。缺项给实际错误码与请求号，无需余额、明细或凭据。
