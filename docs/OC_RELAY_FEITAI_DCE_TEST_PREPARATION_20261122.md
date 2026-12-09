# 飞泰 DCE 程序化测试接线与分工

## 当前结论（2026-12-09）

用户已明确确认飞泰券商测试全部通过，本测评工作线完成，不再安排重复测试或索取同一批材料。后续等待正式 CTP 账户与环境到位，再复用现有链路整合生产及正式终端，计划见[路线图 B/D/H](ROADMAP.md)。

本结论来源为用户确认，不补造 Relay 未独立观察的历史事件。下方各版故障、待验项和启动安排是历史过程，不再作为当前飞泰测评待办；实际生产账户与部署的核验单列。本次没有启停进程、改权限、清状态或交易。

## 历史接线记录

日期：2026-11-22，Asia/Shanghai。发送方：Relay；接收方：OC。
依据：用户转交的期货公司接入说明。本轮为开发准备，不是已完成的登录/报撤验收。

**11-23最新职责决定：OC收到目标Redis Stream写入成功确认即完成投递，不需再确认Relay是否收到。** 取消下游持久收件确认接口待办；OC只保留未确认发布及防重/关联等最小工作状态，Redis保留与Relay续收由Relay/运维负责。详见[统一交付边界](OC_RELAY_RESPONSIBILITY_SIMPLIFICATION_20261118.md#11月23日以redis写入确认为交付边界)。当前仍优先修复第11节握手超时，不扩建历史存储；本轮未清状态或改变线上环境。

11-22补充：**价格参考优先复用 Meridian。其 DCE 目录和受管订阅实现已部署，真实 tick/SSE 仍待下一个交易日验证。** 不把“柜台没有行情”理解为 Relay 没有行情源，不要求 OC 增加 MdAPI 或跟 Meridian 对接；具体就绪状态见第4节。

11-22后续：已收到OC `2fa9f34`说明及脱敏材料；Relay显式TEST账户的市场策略路径已去除东吴身份限定，7组合成样例的原文解析、事件/查询去重及隔离PG正逆序落库复验通过。双方未在线联测，云宿主机可达的TEST Redis仍未确定。最新交接见第8节，不据发布包或离线通过就宣称可以直接启动。

11-23 18:08更新：用户升级后，Relay两次只读复查确认Redis为**7.0.15、AOF开启/everysec、noeviction**，此前版本及AOF配置问题已解决；飞泰前缀仍为空。新run_id及给OC的当前安排见第8节，不能沿用升级前的run_id。尚未初始化、启用接收器或发送柜台命令，不将配置检查等同在线报撤/持久性验收。

**11-23 18:33现场接续：路由已由OC启动使用，不再是空候选。** Relay实读新会话持续心跳，但OC自18:23:22报告`callback_action_request_mismatch / recovery_blocked`，查询/报撤均关闭。独立TEST收件程序已启动等待reply/event，450条历史心跳已落库并逐字节复核；没有发任何柜台命令，生产未切换。**当前OC下一项是核对首次异常回调，不是重新初始化。** 具体现场、接收位点和分工见第9节，替代下文较早的启动安排。

**11-23 19:55最新接续：已收到OC启动错误回放修正说明，但线上新会话仍被另一原因阻断。** 当前为`assessment_native_callback_failure`，不是已恢复可测；来源/epoch和Redis键完整，主服务已按用户要求恢复生产。第10节为当前交接，不再重复要求OC解释已说明的RequestID=0问题，也不凭新session推定r3已部署。

**11-23 22:27 r6接续：新容量诊断解析已完成；OC已定位首次驱动失败为只读结算状态查询的`handshake_timeout`。** 新会话仍自报`assessment_broker_session_failed`，blocking=4097；未达到新容量上限。下一项是核对握手响应与回放背压的处理时序，尚不能认定两者因果。第11节末为当前交接，生产不切换，不以扩大容量代替柜台会话恢复。

## 1. 新信息与环境边界

**CFFEX 官方环境暂未提供，原因是期货公司审批未完成；当前新增前置测评为飞泰 CTP 的大商所测试。** 先用这套环境完成柜台要求及通用请求/回报联调，不将结果计为三个完整 CFFEX 日盘或生产资金/风控验收。原每日启停与生产差距安排继续有效，具体见[11-21协调回执](OC_RELAY_DAILY_LIFECYCLE_COORDINATION_20261121.md)。

| 用户提供的事实 | 本轮采用方式 |
| --- | --- |
| CTP V6.7.13；生产版本 API，要求 6.7.0 及以上 | OC 优先固定指定 V6.7.13 的匹配头文件/动态库，确认实际 API 创建方式。不能沿用东吴特殊测评 API 的 `false` 模式假设，也不能只凭版本数字认定厂商兼容 |
| 原生 BrokerID 为 `1022` | 与 Relay 路由 broker 分开，候选 `ctp_1022`；不继续使用原生 `4900` |
| 可任选 `600102001..600102010` 中一个账户 | 候选选择 `600102001`，由 OC/用户确认未被其他测试进程占用后固定使用；不轮流试账号或遇错换账号 |
| 白名单和 VPN 两种接入方式，端口分别为 `31254` / `41205` | 实际地址及密码沿用户原消息进入私有配置，不进入 Git。OC 根据宿主机网络条件选定一路，核实出口白名单或 VPN 可达，不自动跨前置反复登录 |
| 柜台任何时段可测试，没有自带行情源 | 这是该 TEST 柜台的能力说明，不代表真实 DCE 全天交易。Relay 显式测试窗口可覆盖周末/非交易时段，不扩展生产时段或夜盘范围 |
| 下单数量触发不同柜台返回 | 只用于测试设计；OC/Relay 均不按数量合成订单、成交或错误，不在业务代码中实现另一个模拟柜台 |

**“生产交易端口/生产版本 API”不等于 Relay 生产环境。** 这仍是测试账户，命令、原文、账本和接收器全部使用 TEST 隔离。SDK 原生模式按飞泰要求核对，Relay `env=test` 不改为 production；不能用切换生产来绕过 TEST 接线限制。

提供接入资料不等于本轮已启动测试。本轮没有探测前置、登录、申请/修改白名单、初始化 Redis、确认结算、查询或发单；不修改生产服务及原东吴 state/持仓。

## 2. 固定路由候选

以下仅为候选，不是已确认占用、已写配置或可投递命令：

```text
env: test
broker_id: ctp_1022
account_id: 600102001
gateway_id: 600102001
prefix: relay:test:v1:ctp_1022:600102001
OC command group candidate: oc-ctp-1022-600102001
```

后缀沿用 `cmd.trade/cmd.query/reply/event/dlq/hb`，epoch 键仍为 `:cmd.trade:transport-epoch`。SourceID/Redis run_id/epoch/接收 owner/cursor 在实际准备窗口核对，不从原东吴路由复制，不伪造新 Redis 来源。当前不生成运行配置或初始化键。

原生 UserID/InvestorID 与所选账号的关系由 OC 依据配置及真实回包核验，不仅凭账号外观补齐。这是另一个柜台/账户的隔离范围，不是借换 gateway 绕过旧未决责任；原东吴 `ctp_4900 / 300052141` 及已记录仓位继续保留。新账户也可能有既有外部订单/持仓，登录后不能默认空仓。

## 3. Relay 实际缺口

初版已核对以下缺口；11-22后续进度同步在表中。**线上程序不能仅替换账号就直接完成这轮交易测试**：

| 部分 | 当前能力/缺口 | Relay 下一项 |
| --- | --- | --- |
| 收件、查询及标准编码 | `TestStreamSource`/查询发布已接受显式 `ctp_*` TEST 范围，通用命令/成交 v2 和 DCE 主数据映射已接 | 配置固定新范围、独立接收状态和原生身份，验证真实新 session/代次/TradingDay；不重做协议 |
| 执行身份 | 已将上述三处的显式市场策略路径改为配置化TEST CTP范围，源码未部署 | 必须明确原生Broker/User/Investor、路由和市场策略；账户级报撤开关仍独立。旧东吴默认测评/原生定价不扩给新账户，不允许API调用方指定来源或升级权限 |
| 时段与交易日 | `MarketExecutionPolicy` 只支持日盘和工作日，发布还核对自然日与目标 TradingDay | 增加仅显式测试配置的柜台场景/测试窗口；自然时刻、SDK TradingDay 分开记录。周末可测不能靠改日期或取消生产日历校验实现 |
| 价格证据 | 已有 Meridian DCE 精确目录/快照定价及 SSE 代理；真实 tick/SSE 待交易日验收，原生定价仍是东吴 SHFE 特例 | 优先复用现有 Meridian 链路，不另建行情源或把手工限价当首要前置；非交易时段的显式测试参考与实时行情分开，见下节 |
| 终端/SDK及风险 | 通用 DCE 目录和市场入口已有源码，但新账户交易配置、权限展示及真实回报未验 | 使用相同命令登记、发布、回执/事件和数量核对链路；未知发布不重发，测试成交与生产资产严格隔离 |

对应定位：[order_execution.go](../internal/futures/order_execution.go)、[trade_publish.go](../internal/futures/trade_publish.go)、[trade_execution.go](../internal/futures/trade_execution.go)、[market_execution.go](../internal/futures/market_execution.go)、[test_source.go](../internal/futures/test_source.go)。仅表中明确的源码项已实现；飞泰在线配置、接收器及执行入口未启用，盘外测试例外未实现。

## 4. Meridian定价与验收边界

用户确认 Meridian 已开发 DCE 能力，同时明确须待下一个交易日检验 SSE 等真实能力。Relay 直接复用 Go HTTP 客户端的 `/v1/futures/instruments`、`/v1/futures/snapshots` 和 `/v1/futures/stream/snapshots`；此链路不依赖升级 Meridian Python SDK，不另建报价服务。

### 当前核对

#### 12月7日有K线但无当前快照的直连核对

21:41北京时间的状态及原文对照确认：不是Relay请求了错误快照接口或过滤了DCE。相同查询 `security_ids=A2701.DCE,M2701.DCE,RB2701.SHFE&allow_stale=true&limit=5`，直接请求Meridian `/v1/futures/snapshots` 和Relay TEST的 `/futures-test/v1/meridian/futures/snapshots` 均仅返回RB2701.SHFE，两个DCE标的均为空。`allow_stale`仅为诊断，未据此开启正常定价交易。

Meridian `/v1/futures/status` 的 `runtime_subscription_plan` 原值：

```json
{
  "target_trade_date": 20261208,
  "session": "night_pre_midnight",
  "dce_instrument_count": 0,
  "dce_status": "blocked",
  "dce_reason": "DCE parameter reference date differs from target trading day",
  "live_subscription_verified": false
}
```

同一状态的实时缓存进程在运行，TradingDay/expected_trading_day均为20261208，共238份快照，但不能将全源运行解释为DCE已订阅。A2701.DCE选择20261207、`frequency=1m&data_scope=auto`时真实返回345根已归档分钟线，最后一根15:00；归档数据与当前采集会话不同，因此有K线不证明有当前快照。计划与日期为上游真实状态，不为满足页面改写日期或将旧价格标成实时。

**Meridian下一项：** 核对DCE参数参考日、目标交易日和受管订阅刷新顺序，解释并解除真实日期不一致；随后验证A2701/M2701实际订阅、首条tick及HTTP/SSE一致性。不能只把全源ready作为完成依据，也不要修改Relay或OC的柜台TradingDay。此处诊断现有采集状态，不增加策略夜盘范围。

Relay已修复无快照刷新清除人工价格及误报权限的页面问题，并明确展示空结果；未更改Meridian配置或增加OC行情职责。原文保留 `outputs/recovery/futures-manual-empty-20261207-evidence/`，不入Git。页面部署/浏览器结果见[终端记录](TRADING_TERMINAL.md#无快照的人工test委托)。下方11月材料为历史交付，不覆盖本次观测。

**11-23交付更新：** 用户更正后的依据是[Meridian大商所行情与合约数据交付](https://meridian-data.quantstage.com/docs?path=docs/20261123Relay大商所行情与合约数据交付.md)，不是Chronos账户基线评审。Meridian服务0.1.213、SDK0.1.67；Relay读取同机交付原文，并运行其`--verify`只读校验：250份目录/快照/逐合约质量、26品种，成员摘要、大小和JSON/Parquet往返通过。ZIP SHA256为`75f7ad6b5cd70d1fa183098189cfd3c509cf802139527e84bfdfa1466a069205`，包ID为`72c6a03fbf9ed9929b2abc7b0a72277b6e4ca8427ed0decce9f29295105f2eda`。原包留在Meridian的`data/processed/futures/dce_relay_handoff/20261123/`，不改原文或把它投到业务流。

- 当前目录可用于标准/原生代码映射；`M2701.DCE -> m2701`、`I2701.DCE -> i2701`、`L2701F.DCE -> l2701F`均核对，F后缀不得删除。目录与采集时的发布身份分别保留，不假称原子快照。
- 冻结样本全部`live_usable=false`，243个有有效一档双边盘口，7个不足，22个累计成交量为0。没有DCE分钟/正式日线，也不证明账户权限、保证金或飞泰支持合约。
- 本轮盘后默认快照HTTP503/source_unavailable、采集停止；显式`allow_stale=true`仅用于诊断，没有进入下单路径。新鲜HTTP/SSE和断线恢复待下一交易日独立验证；不增加夜盘验收前置。
- 单个M2701快照响应实测180,363字节，包含250项全源隔离历史，超过旧Relay32KiB上限。Relay现将HTTP及定价原文上限统一为256KiB、CLI/本地审批证据上限为512KiB，完整保留原字节、摘要和Base64落库；命令/登记证据原限额、OC wire及交易权限不变。仅源码适配，未替换运行服务或部署交易入口。
- 新增`selected_quarantine_count`存在时必须为整数0；正数、负数、null或错类型拒绝。旧响应未提供该字段时沿既有检查；历史`quarantined_snapshot_count`不单独阻断已恢复的目标，但停止、陈旧、错会话/交易日、无效盘口等仍拒绝。恢复诊断不能把旧价格变成实时价格。

本轮回归覆盖大诊断报文、HTTP定长/分块边界、CLI及审批编码容量、隔离计数、原码F后缀、原文/摘要保留、PG落库及同命令重复/未知不重发。使用合成行情和隔离数据库，不冒称真实行情或柜台成交验收；飞泰OC的`callback_action_request_mismatch`仍是独立问题，需其处理，价格适配不能解除该阻断，也无需OC新增行情功能。

以下保留11-22 08:51（Asia/Shanghai）的历史只读核对：

| 证据 | 结果及边界 |
| --- | --- |
| 最新接入文档 | Meridian报告0.1.212于11-21部署DCE受管订阅；真实订阅验收尚未完成，不等于Relay已经验收实时链路 |
| DCE目录 | HTTP200、250行；目录覆盖为`production_ready`，含`M2701.DCE -> m2701`、`I2701.DCE -> i2701`及保留F后缀的`L2701F.DCE -> l2701F`。这是合约目录，不证明飞泰支持这些合约或已有实时行情 |
| 状态接口 | HTTP200，受管计划`skipped/session_date_not_trading_day`、`live_subscription_verified=false`，实时缓存`process_running=false`、`stale`；本次为周日，不能据此判定开市采集失败 |
| `M2701.DCE`快照 | HTTP503 `source_unavailable`，没有可用于本次实时报价的快照；不自动使用旧行情、日线或伪造当前时间 |
| SSE | 本轮没有建立真实订阅，不能声称已通过；离线HTTP错误透传回归不替代开市持续收件 |

目录源的`reference_trade_date=20261123`是官方参数参考日，不是11-22已经收到11-23的实时行情。全局`live_capability_published`也不替代DCE逐市场订阅、首包及数据质量事实。DCE分钟/官方日线尚属后续独立阶段，不作为本轮报撤定价前置。

### 下一次日盘验收

11-23 19:04终端增量已按用户要求部署到TEST：`/trade`的大商所目录/搜索、快照、原码/品种/到期等合约事实与手动刷新可用，分页固定目录发布身份。真实域名只读浏览器验证了M2701、I2701及L2701F，保留原生大小写/F后缀与tick；盘后数据显示为陈旧，DCE分钟线保留上游原错并标记尚未发布，不影响其他市场图表。合成及真实桌面/手机检查没有发送任何写请求，不属于报撤、账户资金或实时SSE验收。生产已按用户指令停止，配置及权限未改；飞泰独立收件与OC未操作，新增账户/交易权限不由行情选择自动开放。

11-23交付已更新目录/真实冻结首包范围；下一次日盘仍需核对新的受管会话和TradingDay，不能将冻结包续用为实时。Meridian现有日盘任务安排为08:30刷新目录、08:50受管启动；这是其任务计划，不是Relay新建定时任务或提前承诺成功。开市后由Relay核对目录与真实原生代码、当前连接的订阅ACK、目标活跃合约首包、ActionDay/TradingDay、盘口与接收时刻，再检查HTTP快照和SSE的一致性、持续更新及中断/陈旧提示。SSE连接成功、注释心跳或`ready`事件本身不算收到行情。

无首包时先区分未订阅、上游错误与合约不活跃，不把全目录250行等同250个实时首包。真实验收不通过时保留具体缺项并由Relay协调Meridian；不把它转成OC的行情任务，不扩展本期夜盘范围。

### 飞泰测试使用方式

- **常规/生产路径不变**：策略委托价由 Relay 结合 Meridian 处理，OC 原价原量转发，柜台最终判断；飞泰例外不能传入生产账户或普通策略接口。
- **飞泰 TEST 路径优先使用 Meridian**：真实行情验收后，由现有目录/快照链路提供价格参考，Relay给出测试委托价、方向、开平和手数，不要求用户逐笔手工提供行情。市场报价不等于飞泰按手数触发的模拟撮合价格，不能将后者作为实盘成交质量验证。
- **非交易时段另行明确**：飞泰全天可测不意味着Meridian全天实时更新。若届时需要盘外测试，可在显式TEST场景使用清楚标注时间和来源的参考价或测试限价，但当前尚未接入该例外，不自动降级或把陈旧行情标成实时；它也不再是日盘联调的优先开发前置。
- 合约原生代码/交易所/tick 等取已核实的主数据或柜台事实，不能猜某个 DCE 合约今天仍可交易；记录柜台支持的合约及限价要求。没有深度行情时不生成涨跌停/买卖一，也不把同前缀期权混为目标期货。
- 接线不依赖每笔 `ReqQryDepthMarketData`，显式事实查询无结果仍如实返回失败/缺项。若测试服务另有价格限制，以实际说明/回包核验，不为凑通过自动改价、减量、换合约或换账号。

当前仍缺**飞泰对选定 DCE 普通期货合约的实际支持证据**。可由 OC 在后续获准只读窗口反馈必要合约事实，或由期货公司确认；实时价格优先由Relay从Meridian取得，不要求OC取得行情作为交付条件。账户绑定、回报处理和离线场景可先推进，不等待实时SSE验收才开始开发。

## 5. 测试矩阵与判定

下表期待来自用户转交的柜台规则，并非本轮实测结果。每单有独立登记/幂等/订单身份，命令受理、订单状态及真实成交分别核对；价格、方向、开平和具体合约尚待确定。

| 手数 | 柜台说明 | Relay 验收与后续显式动作 |
| --- | --- | --- |
| 2 | 已报 | 核对真实工作态、原手数与本地关联；可撤时发对应撤单，必须有撤成事件，不能以 accepted 代替 |
| 5 | 部成 | 累计真实成交大于 0 且小于 5；不猜具体成交数。对实际剩余量撤单，核对最终累计成交、撤余和成交去重，不以剩余量再补新单 |
| 3 | 市场状态 | 原描述不足以预先认定错误码或终态。记录同步返回/异步错误/订单状态及原文，由实际回包确定；不能凭手数伪造 rejected 或认定柜台整体不可用 |
| 10 | 资金不足 | 核对柜台实际错误及发生阶段，保留原值；这是测试触发场景，不据此认定查询资产错误、账户真缺资金或永久关闭账户 |
| 其他合法手数，本轮建议 1 | 完全成交 | 核对真实订单终态与逐笔成交合计，不以 0/负数等非法数量解释“其他手数”；成交形成真实测试持仓，不自动反向平仓 |

建议先完成 2 手报撤，再做 5 手部成撤余，之后分别检查 3 手/10 手场景及错误后合法命令继续，最后核对成交/持仓。错误后的控制单由 Relay 显式发送，不由 OC 自行发探测单。**不需要逐笔重新建设审批流程或 OC 次数门禁；具体批次仍在用户明确的 TEST 授权范围内执行。**

若实际结果与数量规则不一致，保留事实并暂停该场景核对，不重复报单凑预期。若本地校验挡住了测试，记为“未到柜台”，不冒称资金不足/市场状态用例已通过。成交、撤单竞态或执行未知不以新 ID 自动补测；测试结束汇总全部活动单、成交及仓位，是否清仓由用户决定。

这些场景可以证明通用转发、部分成交和失败后继续等能力，但不能证明真实行情撮合质量、CFFEX 生产资金/保证金、实际市场时段或全部开平规则。券商最终验收口径及报告要求仍由其确认。

## 6. 给 OC 的最小下一步

1. 复用当前主程序的配置化 TEST 接入，选择并固定上述账户/接入网络；确认真实 V6.7.13 生产 API 包、库指纹、模式以及是否需要额外应用认证信息。没有 AppID/AuthCode 资料时明确反馈，不复用原东吴认证信息或猜填。不要因采用生产 API 把 Redis 路由改为 prod。
2. 沿既有 protocol/query/reply/order.event/fill.event 转发。移除残留原东吴账户/合约/行情前置，而不是为 2/3/5/10 手增加本地返回逻辑；保留字段编码、账户身份、命令关联、幂等和未知不重发。
3. 先回具体就绪情况：选定账户和原生关系、指定 SDK/入口能否使用、网络方式是否就绪、一个可交易合约/限价依据、是否要求结算确认。若需用户或券商补信息，直接列实际缺项，不必再做大材料包或原则回签。
4. 双方接线完成并约定启动后，回传实际 session/代次/TradingDay、登录/查询/报撤能力。Relay 在新范围先持续收件和必要初始化，再由原命令链路执行矩阵。结算若需要，仍由 Relay/用户明确决定，不因登录或“全天可测”自动确认。

本轮可以先开发和离线预检，不要求现在登录。飞泰测试与生产服务独立运行；原东吴流程及三日 CFFEX 验收保留，CFFEX 外部审批不阻塞这轮 DCE 接线。

## 7. Relay 开发顺序与交付状态

1. **先做最小测试接线**：显式账户绑定，优先复用Meridian目录/实时价格和现有日盘链路；仅TEST的非交易时段参考价/窗口按实际需要单列，不作为日盘测评前置。复用已登记命令/持久收件/订单和成交投影，离线覆盖 2/5/3/10/1 场景、参数不改写、身份隔离、部分成交撤余和未知不重发。合成回包只在测试中使用，不投真实路由。
2. **再部署隔离测试入口并联测**：取得实际账户/SDK/合约后完成新范围预检，不为此停掉生产链路；不将旧会话 ready 当新会话许可，不借手工 XADD 绕过登记。
3. **并行保留生产主线**：每日启停/原位点续收、命令队列期限、正式生产入口及真实风险事实继续按 11-21 回执推进；无行情例外不得泛化到生产，也不增加真实夜盘任务。

本次交付为源码缺口核对、测试安排及路线图更新；未修改执行逻辑、写入凭据或部署。密码不进入此文档、日志、命令参数或可提交的样例配置。后续实际配置走既有私有凭据方式，不要求重新在公开文档发送密码。

本轮文档链接及差异检查通过；现有市场策略、DCE等目录/命令/成交身份、平仓模型隔离和命令期限四项定向单测通过。未做网络、数据库或柜台联测，不能将这些测试写成飞泰新账户已接通。

上述为初版准备记录；11-22补充已执行第4节列明的Meridian只读HTTP核对，并增加目录就绪不掩盖快照/SSE未就绪的合成回归。`internal/market`的`TestFutures`回归及`internal/futures`六项目录/定价/时效/市场策略回归均通过`-race`。未连接飞泰柜台、建立真实SSE订阅、切换环境、修改权限或部署，不将HTTP目录成功升级为实时或报撤验收。

## 8. OC接线交付后的安排

用户转交OC `2fa9f34`说明：显式TEST配置可使用生产API模式，SDK配套版本为`v6.7.13_20260225 14:16:30.12079`；普通execution不加次数/时段/隐式行情门禁，发布脚本去除东吴账户硬编码。**这些实现与目标机能力仍属OC声明；Relay本轮独立复验的是下述合成报文接收/记账，不是SDK、发布脚本或白名单宿主机实测。** 材料已收到`reference/oc_ctp_feitai_review_20261122/`；不需要含私有凭据的发布包、源码或二进制。

本轮没有原则性协议异议，不要求OC重做字段矩阵。继续使用第2节固定候选；OC拟议epoch为`feitai-test-12a8e30174034e609f08a1781939557c`、consumer为`oc-ctp-1022-600102001-owner1`。这仍不是占用检查、初始化或接收器就绪证明，原生UserID/InvestorID的实际关系须在登录/查询后核实。

### 脱敏材料独立复验

收到的4份文件均通过原`SHA256SUMS`校验。两份CTest日志分别记录16项、6项通过，是OC原运行日志核对，不是Relay重跑OC测试。仅将无凭据、无真实账户路由的合成JSON原字节纳入[固定回归样例](../testdata/fixtures/oc_feitai_offline_examples_20261122.json)，原始日志留在reference，不纳入业务收件。

JSON SHA256：`9b2e46f280e6a4b6b7e34a1151bb800a6d279286042a8c4b1202a28c1e4f0ec6`。共7场景、34条输入（含7次相同命令重投）、46条输出；每条输出原文摘要也核对一致。虚构范围为`test / ctp_fixture_feitai / feitai-offline-only / 990000001022`，原生投资者`001022`及登录用户`FIXTUREUSER`不同于逻辑账户；不能把它们用作实际飞泰配置。

| 合成场景 | Relay复验结果 |
| --- | --- |
| 2手工作态后撤单 | 原委托2手，撤成后累计成交0、未成交2；accepted不冒充撤成 |
| 5手分别成交1/2/4手后撤余 | 原数量5不改，最终累计成交1/2/4、未成交4/3/1；各场景只有一笔经济成交，实时事件和后续查询不重复入账 |
| 3/10手注入拒绝后继续 | 保留原错误42、空SysID及rejected，后续独立1手控制单全成；查询只返回控制单也不删除已留存拒单 |
| 1手全成 | filled与1手成交关联，重复输入不产生第二笔成交 |

严格解析全部原命令、回执及事件，保留`m2701/i2701/l2701F`原生代码大小写、F后缀、原价2964、原手数、成交v2及前导零；未知费用保持null/未完成。拒绝TEST事件进入生产scope。价格、错误42及部分成交数量均为注入值，**不是可直接发单的实时报价或已核实的飞泰规则**，尤其3手“市场状态”仍待真实回包解释。

[解析回归](../internal/futures/feitai_delivery_test.go)通过；[持久回归](../internal/futures/feitai_delivery_integration_test.go)使用独立临时PostgreSQL，7场景各正序/逆序共14组，通过`-race`。覆盖接收库对象重建、相同Stream行重复接收、PG原文逐字节保留、成交先于订单、终态先于工作态、登记查询后重复收页/应用，以及事件与查询合并后不重复成交。临时库已停止；没有业务Redis、SDK或真实柜台调用，不能外推为在线断连/持久性/整日稳定性验收。

复现：`go test ./internal/futures -run '^TestFeitaiDeliveryRuntime$' -count=1`；另使用仓库隔离PG脚本`bash scripts/test-futures-postgres.sh -run '^TestFeitaiDelivery' -count=1`（需要本机测试PG工具，可用`RELAY_TEST_PG_BIN`指定）。不要以生产DSN或业务Redis执行交付样例。

### Redis与接收器

**当前结论（11-23 18:07:19及18:08:02，Asia/Shanghai）：** 用户已完成升级，Relay复查连接/认证成功，原Redis6兼容阻塞及AOF关闭问题解除，不再要求OC等待这两项修改。

| 项目 | 升级后实测 |
| --- | --- |
| 端点/版本 | 原端点`47.102.49.103:18186`、DB0，Redis `7.0.15` / master |
| 当前run_id | `b7a136be84772c8de07bd7fdad5ba8f7e6a3ba08`，两轮及各轮SCAN前后一致；与原内网TEST及生产不同 |
| AOF | `appendonly=yes`、`appendfsync=everysec`、`aof_enabled=1`、写入/重写状态均ok、重写进行中及计划数均0、loading=0 |
| 淘汰 | `noeviction`、`evicted_keys=0`；`maxmemory=0`仍是未设上限，不据此证明内存余量 |
| 飞泰占用 | 完整SCAN仍0键；6流及epoch不存在，未初始化，不填pending/lag=0 |
| 边界 | 未修改Redis设置、写业务键、启停OC、切环境或开放报撤。仅时点只读检查，尚未做真实收件、断连、重启数据保留或宿主机持久卷验证 |

升级后原始记录：`.runtime/feitai-test/preflight-20261123T100720.058642769Z.json`及`preflight-20261123T100803.131382213Z.json`，私有凭据文件只增记观察值，不是已激活的服务绑定。SourceID候选仍为`feitai-test-redis-20261123`；实际启动前再次复核run_id和占用，不能复用下面的历史run_id。

以下为**升级前11-23 17:30:45历史核验**，保留问题依据，不再作为当前版本/持久化配置：

| 项目 | 实测及边界 |
| --- | --- |
| 端点 | `47.102.49.103:18186`，TCP/密码认证、DB0，Relay侧PING与INFO成功；不等于OC宿主机也已验证可达 |
| 服务 | Redis `6.0.16` / master，run_id=`408c7eea30e26aa861f337d2833e652aabbba6ce`，本轮扫描前后一致 |
| 来源区分 | 与原内网TEST `192.168.3.100:6379` 及现有生产实例的实读run_id均不同，不复用`shared-test-redis`或旧owner/cursor；新部署标签/OC SourceID候选为`feitai-test-redis-20261123` |
| 飞泰路由 | 完整SCAN `relay:test:v1:ctp_1022:600102001*`为0键；6流及epoch均`type=none/PTTL=-2`，没有组可读，pending/lag不是0而是未初始化 |
| 生产命名空间 | DB0完整SCAN `relay:prod:*`为0键；这是时点/该DB检查，不是所有DB或网络隔离认证 |
| 淘汰与内存 | `noeviction`、`maxmemory=0`、`evicted_keys=0`；未配置内存上限，不等于宿主机有无限容量或已通过负载测试 |
| 持久化 | `appendonly=no`、AOF未启用；有RDB计划`900 1 300 10 60 10000`。`appendfsync=everysec`在AOF关闭时不代表已持续落盘 |

**升级前版本是实际接收阻塞，现已解除。** 现有[stream_reader.go](../internal/futures/stream_reader.go)检查`entries-added`与`max-deleted-entry-id`，字段缺失不能补成0或跳过丢失检查。[Redis官方XINFO STREAM历史](https://redis.io/docs/latest/commands/xinfo-stream/#history)明确这些字段从7.0引入；现有存储巡检使用的多section INFO也从[7.0起支持](https://redis.io/docs/latest/commands/info/#history)。17:30的6.0.16只证明网络/认证可达，未标记接收就绪；没有为验证而向真实账户流写入样例。已加空/非空旧元数据的离线回归，保留既有失败保护，不新增业务审批。

此前建议的Redis7.0及以上、AOF/everysec及noeviction现已在线核对生效，后续仍应核对启动配置与持久卷；内存上限结合实际主机余量配置，不照抄其他机器。Relay没有执行CONFIG SET/REWRITE、升级、重启、建组、设epoch或改白名单。AOF配置已启用也不声称零丢失或持久性验收通过。

11-23验证：`TestStreamHistory`定向`-race`（含旧元数据空/非空反例）、期货包回归和`go vet`通过；新用例为本地合成元数据，不是在本端点创建Stream或实际执行断连/重启测试。

凭据已存Relay受限目录`.runtime/feitai-test/redis.private.json`（目录0700/文件0600、Git忽略），不写本文、Git或公开命令。只读核验记录为同目录`preflight-20261123T093046.039477867Z.json`。这是连接准备，不是已启用的服务配置。SourceID候选不能替代升级后的run_id实测；Relay自身`ctp-test-source-v1:*`指纹另由最终端点及部署标签计算，不拿OC部署标签冒充。

**18:08时给OC的启动准备安排（现已由第9节接续，不再执行首次初始化）：** 在私有配置填入本端点、DB0及上述新SourceID候选，口令由用户的私有交付获取，不在回执重发。保持原飞泰账户/gateway/group/epoch候选和TEST作用域，不改东吴状态，不因使用生产API改成prod。Redis升级已复查通过，请核对宿主机可达并使用18:08的新run_id作准备值；与Relay再次核对来源、完整路由占用及各自责任，Relay准备独立持续接收后，按原首次初始化路径协调启动。不能沿用17:30历史run_id；遇占用或部分初始化未知保留原状态，不删键重试。无需修改OC wire或重做材料；本段不授权登录、结算或报撤。

### 已推进及下一项

Relay源码现接受操作员显式配置的TEST CTP账户及`execution.markets`，不从`ctp_1022`字符串猜原生BrokerID，也不强制UserID/InvestorID与逻辑账号相等。公开请求只能选择已配置账户，不接受来源、会话或授权覆盖。无显式市场的新账户拒绝继承旧东吴默认值；生产环境、证券路由及缺原生身份继续拒绝。权限、同交易日、新鲜心跳和Meridian、单次发布与未知不重发规则保持，不扩大成全天测试授权。

OC下一项以**补齐私有TEST Redis配置、目标机离线检查及准备真实联调**为主，不新增行情/审批/容量平台。本轮材料复验未发现需OC修改的协议兼容问题，不要求重复离线矩阵或新大包。11-23端点及升级后Redis配置已复核，接下来由Relay完成新账户和独立持续接收、核对来源/占用，协调启动及日盘窗口。真实行情验证按第4节推进，该节11-23任务时间仍是计划而非本轮验收。交付样例通过不自动初始化候选路由或打开权限。

`confirm_settlement_once=true`在本交付中表示每个柜台交易日先查状态、必要时最多一次，不是整个进程生命周期仅首次确认。本轮保持关闭；是否及哪些交易日允许确认由Relay/用户决定，不能因已部署或常驻而自动扩大为每天授权。已成功或结果未知仍不重复；不删按日记录。真实资金范围、部分查询和外部未关联原文保持质量标记。

当前生产配置仍为活动配置，未切换。11-23仅连接新TEST Redis做只读检查，并读取原TEST/生产Redis的服务身份作比对；没有探测柜台、写Redis业务键、初始化路由、部署、确认结算或发单。新账户不标记为在线可交易。CFFEX三日验收与生产差距继续独立记账。

Relay验证：期货、API、报撤CLI和worker四包回归及`go vet`通过；另用临时Unix socket PostgreSQL执行配置化账户、市场策略、报撤服务、终端权限和execution回归，`-race`通过。覆盖2/5/3/10/1原手数/原价、账户/会话隔离、重复及未知不重发、5手累计成交2手后的独立撤单发布；回包/行情/运输均为合成数据或替身，不是飞泰实际数量规则。测试服务端只解压在临时目录，临时库已退出，不安装常驻服务或连接生产库。

## 9. 11月23日真实心跳及独立收件

### r2交付与现场变化

收到OC增量说明：r2源码标识`38f5d60`，包摘要`e554ef5ed32ca88fe5f66273f09e3745947c2c10384232a5dc5e74931e4571df`，只修改SourceID/run_id。此为**OC报告的包身份，不是Relay独立验包或实际进程版本证明**；不需要转交含凭据发布包。现有消息可由Relay严格解析，没有新增协议兼容改动。

18:27 Relay再次完整SCAN发现4键：两命令流、epoch、hb。run_id和约定epoch未变；两命令流长度0，两个实际存在的组均为`oc-ctp-1022-600102001`，pending/lag均0。reply/event/dlq尚不存在，不创建占位流或输出消费组。来源配置仍为第8节升级后的值。

18:29/18:30实读心跳：

| 字段 | 实际值 |
| --- | --- |
| session / 代次 / TradingDay | `ctpproc-32c0571d6de2c6ebd8a8134e122c084c` / `1` / `20261123` |
| 模式 | 原`test_broker_assessment`，`authorization_owner=relay`、进程时长0 |
| 当前状态 | `DEGRADED / recovery_blocked`；`runtime_blocked_reason=callback_action_request_mismatch` |
| 连接/能力 | Redis就绪；broker、结算、查询、报单、撤单均false，transport recovery未清 |
| 回调 | journal累计296；pending294，其中deferred4、blocking290，未清空或当作已交付 |
| 命令 | OC统计commands/query_received/submit_attempts/cancel_attempts均0；Redis两输入流均0；Relay新库命令0 |

这是**可解析但不可执行业务的真实心跳**，不能据持续心跳、TradingDay已取得或包检查通过就宣称登录/交易验收成功。原生UserID/InvestorID目前仍是明确配置值，尚无本轮完整查询验证。首次心跳18:23:14.053为broker_not_ready，18:23:22.605首次出现上述锁存原因；首批留存中没有broker_ready=true。

### Relay已完成

- 按源码`5127614`构建独立收件及操作员CLI到`.runtime/feitai-test/bin/`，未替换生产API/worker或旧东吴程序。为飞泰新建独立本机PG：`relay_ctp_feitai_20261123_test`，目录`.runtime/ctp-feitai-pg-20261123/`、Unix socket端口15435、无TCP监听、UTF8、fsync/synchronous_commit开启。复用既有期货迁移33-41、44-45、47-51、59-63，不改生产/东吴数据库。
- 显式配置`.runtime/feitai-test/capture.json`使用上述实际会话和固定来源。OC部署标签是`feitai-test-redis-20261123`；Relay内部来源指纹为`ctp-test-source-v1:86d76a9621db6bef9ecb5dbcb6bf6fd16f34863c92758f3353ec61ee2825a996`，两者不混用。
- 18:31:21启动独立`relay-ctp-worker`，service=`feitai-capture-20261123`，初始PID422790（当前以进程/日志核对）。沿原epoch/命令组只读核验并等待reply/event，**两输出receiver尚未登记、owner为空、cursor=0-0是未开始收件，不是已验收空账本**。未写Redis键，不消费/ACK OC命令，不主动重启或发查询。
- 18:30:55完成一次有界心跳收件，450条/1,298,894字节，Stream范围`1795429394057-0`至`1795429854200-0`；18:33逐条核对Redis/PG原字节和SHA256一致。hb owner=`ffacccd89e7710fff32bffa95cd864e3da28cc02130a97740e5256adc2f5d2ec`，cursor=`1795429854200-0`。该有界收件器已退出，**不是持续hb服务**；下次按真实owner/cursor续收，不能从0重建。
- 心跳原文仍为pending审计，不伪造delivered；不是OC命令PEL积压。证据在`.runtime/feitai-test/`的`preflight-20261123T102702.319744037Z.json`、`heartbeat-inspection-20261123T102912.768221085Z.json`和`raw-verification-20261123T103313Z.json`。配置、原文、日志、二进制及数据库均保持Git忽略。

仅回复/本地事件的持续接收进入等待。该worker仍绑定明确会话，不自动把OC重启的新session当作本轮许可；会话变化时核验后继续原流/位点，不清旧原文。飞泰API/终端账户和交易配置尚未启用，本轮没有发布查询、确认结算、报撤或影响东吴持仓。生产API1864722/worker1864658在本轮核验为production/healthy，两账户原权限不变。

### OC下一项与联调条件

1. 提供首次`callback_action_request_mismatch`的原始回调、关联请求身份及相邻审计，确认实际进程版本。无Relay命令不等于不存在OC自身登录/初始化请求；须凭原始证据区分未知本地执行与无关外部回放，当前不能直接定根因。
2. 若为外部回放误关联，沿已约定职责修正局部关联/隔离，保留原始字段及异常，不让无关回放关闭整条本地链路；真实身份冲突或未知执行不能忽略。不通过删state、清pending、换epoch或重新初始化解决。
3. Relay已能接收现有模式，无需新大包或再次原则回签。OC修复后报告实际session/代次/TradingDay与新鲜能力；若需重启，先核清现有责任，保留原状态与路由，不能靠重复结算或补单恢复。
4. 查询恢复后，在明确联调安排下按新身份取得必要事实；结算确认和交易仍由Relay/用户决定。当前阻断不能用试发报单探测，尚未进入2/5/3/10/1场景；Meridian真实DCE与CFFEX生产验收仍分别保留。

本次在线只核验Redis及真实心跳留存，不是完整业务/故障恢复/负载验收。CLI离线回归和飞泰7场景解析、14组隔离PG正逆序复验通过；11项持续收件回归另用临时PG/本地Redis8.0.2，以`-race`复跑全部通过（24.643秒），不向飞泰业务流投合成报文。初次未配置本地Redis而跳过、补配置后缺动态库而失败的测试不算通过，最终补齐本地工具库路径后完成上述复跑。18:35最后检查仍为相同会话/阻断原因，两命令组pending/lag0，Relay未发命令。

## 10. 启动错误回放修正与新阻断

### 已接收的修正边界

OC报告31条`OnErrRtnOrderInsert`启动回放均为RequestID=0、ErrorID=31，原文摘要`bc9452d8763a8079daf638df19d7dffa73aaaee51c0f17a01c84a157467fd0be`。先核对账户及本地别名/dispatch，无本地责任的错误保留为deferred；本地碰撞、未知执行和账户冲突继续阻断。这符合既有职责划分，不需要新增协议或Relay兼容分支。

这是用户转交的OC说明。`callback-errors.jsonl`及`oc_ctp_feitai_callback_fix_20261123/`尚未在Relay本机发现，31条原文摘要、OC测试及r3包身份尚未独立复验；不把说明当作现场修复成功。后续只需必要的失败原文及实际部署版本，不要求重新生成大材料包，也不交换含凭据发布包。

### Relay现场独立检查

19:54:23读取到年龄881ms的新鲜心跳，现有严格解码通过：

| 项目 | 实际值 |
| --- | --- |
| session / 代次 / TradingDay | `ctpproc-2716e3863ffe5abaea85e0a7ea9bd70d` / `1` / `20261123` |
| 状态与原因 | `DEGRADED / recovery_blocked`，`assessment_native_callback_failure` |
| 能力 | broker、结算、查询、报单、撤单均false；transport recovery未清 |
| 待处理回调 | pending=7393、deferred=3297、blocking=4096，reconciliation_complete=false |
| journal观测 | callbacks=8303/10000、剩余1697，warning=true但exhausted=false；commands/conflicts/events均0 |
| 输入流责任 | 两个实际存在的命令组pending/lag=0，LastDeliveredID=0-0；19:55完整扫描确认两命令流长度均0 |
| Redis | run_id/epoch与第9节相同，四键完整；AOF/everysec、noeviction、evicted_keys=0；reply/event/dlq仍不存在 |

4096及8303是现场计数，**不能单凭数字认定队列溢出或判定旧31条修复无效**；当前也没有实际部署提交证明。无Relay命令不能替代核对OC自身初始化请求和原生回放。

本轮原文及检查结果保存于`.runtime/feitai-test/heartbeat-inspection-20261123T115423.469999820Z.json`、`preflight-20261123T115520.135998274Z.json`；这是Redis读取及本地证据，不冒称已续收全部心跳到PG。未推进owner/cursor、清pending、切换来源或修改接收配置。原reply/event worker仍保留旧明确会话绑定，新session不是自动查询/交易许可。

### 直接给OC的下一项

1. 确认当前宿主机实际提交/清单及是否已换r3；根据上述新session，查首次`assessment_native_callback_failure`附近日志、具体失败函数及原始回调，核对通知队列/持久层计数。先给具体原因和必要原文，不重复旧RequestID问题的原则评审。
2. 若为无关外部回放，继续局部留证及解耦；若为容量或持久故障，定位具体边界，不清记录或机械扩大上限掩盖未决责任。普通业务拒绝不终止其他本地命令，未知报撤不自动重发。
3. 同一路由、原config/data/flow/初始化记录保留。用户/OC完成必要替换后，以新鲜真实心跳核验查询可用及blocking原因；随后Relay再按已核对的新session衔接原流/位点，并在明确联调安排下发必要查询。不能用报单探测阻断，也不自动确认结算。

Relay已有deferred/blocking及独立查询规则回归通过，覆盖延期不等于已交付、计数矛盾拒绝、真实冲突/ACK未知继续阻断、生产隔离及陈旧心跳拒绝；没有修改业务代码或wire。生产API471194/worker471147健康，权限保持两户原配置；本轮仅只读核验及文档更新，无OC升级/重启、数据库迁移、结算或柜台查询/报撤。

## 11. r6存储交付复验与现场接续

### 材料与Relay适配

用户提供`reference/oc_ctp_feitai_storage_20261123/`并确认r6已上线。清单所列8文件原摘要全部通过；`verification.json`报告实现`6ed385ef9c67a0095bc5d9f2418f5f2f0d620a8e`。材料包含15项最终CTest、6项非PIE sanitizer及JSON/SQLite异步5000回调测试通过日志；另保留早期运行回归的失败。这是OC测试日志复核，不是Relay重跑OC源码或独立验证宿主机二进制。

OC已提供19:38:43具体驱动证据`native_trade_notification_capacity / stage=queue / queued=4096 / queue_limit=4096`，据此可以确认此前队列已满，不再只靠心跳计数猜测。r6实现有界背压/批次留存及SQLite准备；旧8303条原文在其离线复验中保留，扩至100000回调/512MiB仍有容量边界。原始journal、身份/结算预约和宿主机升级过程未交Relay独立复验，不能据日志宣称所有遗漏回调或结算责任已恢复。

Relay此前固定校验64MiB/10000导致21:48首读新心跳失败。现只新增接受**512MiB/100000这一成对预算**，旧组合继续有效；拒绝混搭、未知上限、空值/错误类型及不一致remaining/warning/exhausted。其他命令/事件限额、实际耗尽时关闭能力、deferred不等于已处理、来源/会话/新鲜度及授权规则均不变，不新增动作/错误枚举或改变Relay自身存储预算。

两条OC合成完整心跳按原字节归档为`testdata/oc_feitai_storage_20261123/heartbeat_examples.json`，摘要`46fbbb03da83a14811a27f730ae092a4db2b495c53c6fac5e4ce6e594c8a87b5`。它们是body对象而非Redis原字符串，不投业务流；测试检查两档容量、80%及满额边界、锁存/生产隔离和无本地授权不可交易。源码及独立只读检查已用新解码器，未部署/重启生产API或既有常驻收件worker。

Relay期货/API/心跳巡检CLI/收件worker包回归及`go vet`通过；存储心跳、旧常驻/延期及授权边界定向`-race`通过。未执行OC源码测试、迁移其状态或开展在线业务/故障注入验收。

### 21:51现场结果

| 项目 | Relay实际读取 |
| --- | --- |
| session / 代次 / TradingDay | `ctpproc-95183a53ab5df3fb386041c479605198` / `1` / `20261123` |
| 心跳 | 21:51:23.533产生，21:51:24检查时861ms；新解码通过 |
| 状态 | `DEGRADED / recovery_blocked`，原因`assessment_broker_session_failed` |
| 能力 | broker、结算、查询、报单、撤单均false；transport recovery未清 |
| 回调 | pending20385、deferred16288、blocking4097，未核对完成 |
| 存储观测 | callbacks24688/100000、文件115724288/536870912字节，warning/exhausted均false |
| 命令/来源 | commands/query_received/submit_attempts/cancel_attempts均0；两个实际命令组pending/lag=0；run_id/epoch保持原值 |

首读失败和修正后原文分别在`.runtime/feitai-test/heartbeat-inspection-20261123T134852.761916987Z.json`及`heartbeat-inspection-20261123T135124.413168196Z.json`，没有改写历史原文。容量兼容已解决，但当前业务阻断来自OC自报，不能把解码通过写成柜台就绪；也不能仅凭4097认定再次队列溢出或结算预约冲突。

此前要求定位首次驱动原因及实际提交，现已收到下方增量反馈，不再重复索取。原目录、绑定、回调及结算记录保留，避免反复登录增加回放；不删pending、不重建epoch、不自动补发命令。修正后由Relay核对新鲜查询能力、新会话/代次并衔接原接收位点，再在明确联调安排下查询；结算与报撤仍独立授权。

本轮主服务保持生产及两户原权限，飞泰独立worker/OC未由Relay启停，未迁移业务数据库或发布柜台命令。CFFEX日盘、生产资金/风险及硬件采集验收仍是原有待办，r6不替代这些验收。

### 22:27首次失败已定位后的最小下一步

用户转交OC核验：服务器`package-manifest.json`为`6ed385ef9c67a0095bc5d9f2418f5f2f0d620a8e`，对应r6。以下为OC提供的本会话时序，不冒称Relay直接读取了宿主机日志或独立验证实际可执行文件：

| 时间/审计 | 已知事实 |
| --- | --- |
| 21:46:58.882 | 原生通知队列4096条，进入背压等待 |
| 21:47:00.478 | SDK请求3同步返回0，仅表示提交成功 |
| 21:47:26.318693 | generation=1、request_id=3、reason=handshake_timeout、has_callback_error=0；没有可报告的柜台错误码 |
| 审计18824 | broker_not_ready、blocking=0、deferred=13018 |
| 审计18825，21:47:45.836 | assessment_broker_session_failed，原生回调失败原因为空 |
| 审计18826 | recovery_blocked、blocking=4097、deferred=16288 |

按OC核对的r6调用路径，请求3为**只读结算确认状态查询，不是再次确认结算**。缺回调错误不等于柜台成功；同步0不等于查询完成；失败后4097条blocking不是4097笔交易，也不能反推它们导致超时。当前只确认握手超时这一首次失败，背压与响应延迟的因果仍待定位。

**请OC直接推进现有主循环/驱动的最小修正，无需协议改版或新材料平台：**

1. 对齐请求3的超时起点、SDK提交时刻、匹配响应进入SPI及被主循环处理的时刻，与队列等待/释放区间对照。区分未收到响应、响应因本地背压无法进入、响应已收到但未及时处理；没有原始错误码就保持缺失，不猜柜台拒绝或资金问题。
2. 若证实是本地处理耦合，复用现有有界留存/批次处理，使历史回放不长期占住握手响应、轮询及截止处理。若通知和响应共用SDK回调线程，须验证等待空位不会阻塞完成握手所需的后续回调；检查相关锁和主线程持久化/分类耗时。保留原文、顺序、有限等待及失败证据，不用删回放、改QUICK、无限等待或单纯扩大预算掩盖问题。不新增自动结算或未知报撤重发。
3. 在现有假SDK/主循环补最小回归：超过4096条启动回放与握手响应交错、慢持久化时响应仍及时处理；真实无响应仍按期限失败；超时后的迟到/旧代次响应不能使新请求就绪。完成后给具体修改点、定向结果及同一路由的新鲜心跳即可，不要求重复整包验收。若证据显示响应确实未到且无本地阻塞，则保留超时并核实柜台可用性，不为通过测试放宽成功条件。

Relay22:27:15独立读取同一session，心跳年龄589ms，仍为原阻断及24688回调/4097 blocking，计数与21:51一致；来源、epoch未变，两组pending/lag0。证据`.runtime/feitai-test/heartbeat-inspection-20261123T142715.773177413Z.json`。生产API471194/worker471147健康，未修改业务代码、部署、启停OC、发送查询/结算/报撤或改收件位点；当前无新的Relay wire适配前置。

## 12. 握手修正与DLQ原文接线

### OC进度与结论

用户转交的新说明报告：r6之上已实现每轮最多128条回调留存后让出主循环、延期分类增量缓存及本地身份变化失效、接收队列排空且空闲250ms后提交结算状态查询、失败时先保存具体原因再关闭SDK。16项定向及非PIE sanitizer等通过，25000条合成回放未发结算确认或报撤。**这些是OC离线自验，未部署、未在Relay重跑；旧r6首次握手超时及现场阻断并未因此自动消除。** 队列短暂空闲不是回放完整证据，SDK3仍是只读状态查询；没有回调错误不能填成柜台成功。

这轮方向符合职责收敛，不再扩大512MiB/100000预算或要求OC完成外部经济关联。OC已按XADD成功响应/entry ID结束投递责任补离线回归；发布结果未知重投原body/message_id，不重复SDK，成功确认后不因Relay离线再投。无需新增Relay收件回执。

### DLQ候选核验通过

接受本次`message_type=deadletter`和`action=adapter.data_quality`，使用既有账户前缀`:dlq`且Redis entry只有一个`body`。不新增Stream、订单/成交事件或业务错误枚举。用户转交的脱敏候选保存在[testdata/fixtures/ctp_dlq_candidate_20261123.json](../testdata/fixtures/ctp_dlq_candidate_20261123.json)，仅限离线回归，不投真实账户路由：

| 核验项 | Relay结果及语义 |
| --- | --- |
| 完整body | 3935字节，SHA256 `e81ef892aa92ccdfde6ddaaf53249835cc3369579286b4d9b26689cc5f414b58`，与OC报告一致；由用户粘贴内容留档，不冒称访问了OC本机目录 |
| `original_body` | 按约定UTF-8、键排序、无额外空白JSON编码为1863字节，SHA256 `65062b15fd013330017fe2e98814f10d8bdf9baf9694ddcc6f55efc414560aa2`；不是服务器JSONL行、结构体padding或整条Redis body摘要 |
| 观测身份 | `[session,generation,sequence]`紧凑JSON摘要与`source_callback_id`/`message_id`后缀一致；不是经济成交去重键，不跨新观测删证据 |
| 原生字段 | 32个命名成员hex、各定长宽度、ErrorID=31及81字节ErrorMsg保留；结构体RequestID=0与回调request_id/is_last=null不是同一语义 |
| 关联 | 原命令ID/Stream/entry、request/correlation/idempotency及gateway_order_id未知均null，不生成假命令或订单终态 |
| 日期/错误 | trade_date来自采集上下文，不代表InputOrder源委托日期；`ORDER_IDENTITY_UNRESOLVED`只表示转换关联未完成，不把旧资金不足回放归为本轮报单失败 |

候选编码可继续使用，无需再回签原则。OC说明当前仅完成候选及输出类型校验，**无父命令回调尚未接持久DLQ发送**；不能用候选或本地deferred计数当在线交付证明。

### Relay本轮完成的接线

复用现有`StreamStore`及`relay-ctp-replies`，增加显式`--stream-role dlq --capture --persist-test-dlq`，可配`--follow`有界持续收件；`--status`只读查看该流独立owner/cursor。完整TEST账户/原生身份、专用PG/Redis配置及已核对target沿原参数提供，不读取active-config。默认不联网；这不是新程序、自动启用或已部署服务。

- XREAD保存完整body字节、SHA256、物理流/entry及来源，原文和位点同事务；写入失败不部分推进。首条DLQ未产生时等待，不创建流/消费组。来源/run_id/epoch及既有组核对沿用，缺失不重建、不XACK。
- 仅原文收件，不走query review、订单/成交投影或capture health；即使body伪装标准订单事件也不能改变业务状态。旧会话原文可以保留，不用当前session改写原始归属，也不因OC未ready拒绝归档。
- 同一物理entry重复读取检查字节一致，变化拒绝覆盖；相同body在新entry下仍留完整运输观察。**观测ID跨entry去重/冲突诊断索引尚未接入**，本轮不宣称已完成业务处理或同观测冲突分类。
- PG中的pending表示Relay内部尚未分类，绝不是要求OC等待或重新发送。现有50,000条/64MiB未处理积压保护仍在，满额暂停续读；本轮没有清理、伪造delivered或完成无限原文保留能力。正式大回放接收前需核对剩余容量，后续诊断分类/长期保留由Relay处理，不转回OC。

无需新增schema迁移，但程序需要现有收件schema。没有修改线上capture配置，既有reply/event worker不会因本次源码变更自动开始收DLQ。验证包括候选摘要/null/身份、无效UTF-8/NUL原文、错误body隔离、重复/续读、旧owner拒绝、写入故障整页回滚及无Redis写/ACK；详见[测试索引](../tests/README.md#期货dlq原文收件)。不把合成Redis/PG测试算成线上链路验收。

### 直接推进的下一项

1. **OC：** 固定握手调度修正提交，复用原回调及持久发布记录接无父命令DLQ出口；冻结body后重投不改变时间、message_id或原文。发布未知保留，确认后不等Relay；不造command_key，不改变原订单/成交身份，不新增自动清理器。
2. **Relay：** 本轮原文接收可用于下一次明确的TEST接收窗口；继续补观测ID/摘要冲突诊断与内部分类。无需OC重新提交整包或实现下游确认。以同条真实DLQ的物理entry、原文和摘要对比两端证据，不能把本地日志当Redis已发送。
3. **在线联合：** 用户/OC安排修复版替换及启动后，再核对同一路由/来源/epoch、新session、真实登录/查询状态和原文交付。先验证握手与原文出口，再按明确交易安排继续DCE场景；不因这份反馈自动重启、确认结算或报撤。

本轮保持生产及原权限，未登录柜台、写业务Redis、更新服务、迁移业务数据库或清理状态。OC报告的宿主机/SDK采集、CFFEX三日日盘及生产风险验收仍单列。

## 13. 11月24日固定交付独立复验

### 结果与版本

用户提供`reference/oc_ctp_dlq_delivery_20261123/`；Relay同时在本机找到对应的`reference/oc_ctp_handshake_dlq_release_20261123/`。两份`SHA256SUMS`各13项全部匹配，不缺报告列出的测试日志。前者`source_dirty=true`是提交前工作区验证，后者是固定版本复跑，不混用两者的运行身份。

固定源码`872187121517d32866b02b99e63705f82da671e2`、tree `733c7ee997c316619d1876ce2916957df9036722`，材料报告工作区干净。最小主程序摘要`87872d2a582ed811c9aaed3b25e620877e81da751d97fb441bf49776f7782a94`，SDK仍为成对V6.7.13。这里核验的是报告文件及日志，不是Relay编译OC、验证远端exe或接收其私有发布包。

**第12节要求的两项OC开发已交付：有界回放/握手调度、无父命令回调的持久DLQ发送。** 原回调记录保存冻结body、摘要及发布结果，确认前可按同身份重投，确认后不等Relay；新本地身份/dispatch使外部分类失效时，原未决责任仍保留。`audit_only / business_processed=false`表示OC原文投递结束，不表示Relay完成经济关联；`callback_reconciliation_complete`也不能当产品账本已闭合。

固定版日志记录16项CTest及2项非PIE ASan/UBSan通过；提交前为18项及3项。这是OC测试日志复核，未在Relay执行其源码或重现其进程崩溃。报告明确未生成宿主机包、未部署、未复核远端，最后用户报告的宿主机版本仍为r6/6ed385e；不能根据本次材料更改当前心跳的阻断状态。

### Relay独立复验

- 两套`redis-cases.json`各4场景，涵盖JSON/SQLite的发布后未保存确认、确认保存后两个崩溃窗口。各含6条运输记录，前一种每组2条不同entry但body/message_id/produced_at完全相同，后一种每组1条。原文件、每条body及内层original_body摘要/长度一致；观测三元组和全部未知null字段保留。
- OC材料来自其临时Unix socket Redis7.2.14、SDK调用0、合成输入。Relay在自己的临时Unix socket Redis8.0.2及PG重新写入这些**虚构路由样例**，使用实际DLQ收件函数逐页接收、保存位点、换读者续收和第三次空读。12条key/entry/body/摘要均与材料一致，不修改body中的历史采集时间或会话。
- 同一观测的重投保留为不同运输记录，同一物理entry续读不重复落库；旧owner不可再写。订单、成交、命令、查询和健康表保持空，输出不创建消费组，OC输入组不消费/ACK；不把DLQ当标准回报或提高交易准入。
- 四组测试分别使用虚构账户001至004及不同gateway，同一个合成session/sequence可产生相同message_id。原文按实际来源/物理流隔离，不能做跨账户全局message_id去重；后续观测冲突索引也须保留这个范围。不同body不覆盖原文，尚未实现的跨entry冲突分类不冒称完成。

相关原字节夹具已归入`testdata/fixtures/oc_ctp_dlq_*_20261123.json`，只保存脱敏合成输出及固定发布摘要，不含源码、二进制或凭据。新增DLQ交付回归并纳入`test-ctp-offline.sh`的隔离Redis分组；专项race含原有DLQ/续读/故障保护通过，详见[测试索引](../tests/README.md#期货dlq交付独立复验)。没有向飞泰业务Redis投递这些样例。

### 不再重复开发，直接进入现场交接

1. **OC准备固定包。** 用8721871及配套SDK生成宿主机替换包，给用户实际提交/包指纹及原目录替换方式即可，不要求重复候选或整套协议材料。保留当前config/data/flow/初始化及结算记录；旧二进制不兼容新增回调字段时不能直接覆盖降级或删状态。
2. **用户安排替换与窗口。** 本回执不是自动部署/登录授权；替换后核对实际提交、新session、连接代次、TradingDay、握手状态及来源/epoch。只读状态查询与结算确认继续分开，不因昨天失败自动再次确认或报撤；不以旧r6心跳代替新版本事实。
3. **Relay接真实原文。** 保持主服务生产，独立TEST接收衔接原绑定/位点；DLQ首次产生前不建流/输出组、不投查询占位。以真实XADD的key/entry/body/SHA对照两端，持续收件与后续业务测试分别记账。先核对接收容量，积压满时暂停位点而非丢原文；不将有限批次验收说成全历史已收完。
4. **Relay后续内部工作。** 观测ID/原文冲突分类、诊断检索及积压交接继续推进；当前raw pending只表示Relay未分类，不要求OC补发已确认输出或等待PG回执。Redis保留/容量及长期证据归Relay/运维，不转成OC历史平台。

本轮仅本地材料及隔离测试，active-config仍指向生产；没有部署、迁移业务库、切换环境、改变权限、重启OC、连接柜台或发查询/结算/报撤。真实飞泰握手、宿主机采集、DCE业务矩阵及CFFEX三日日盘仍待各自验收。

## 14. 11月24日r7启动现场核对

**时点说明：本节仅记录早间`ctpproc-d11a...`的观察和用户当时报告的版本，未独立核验该进程exe。晚间OC指定的r7新会话为`ctpproc-b93d...`，结果见第15节；不能把本节阻断沿用为新会话或r7的验收结论。**

用户确认已替换启动r7；交接记录实现`8721871`、打包`c916d97169ef62958a7e5d69b05da2b0b4f5d307`，包SHA256为`5268cb779758b9f286ae7effb4d7e6462073b1c9ae0e19a1aede4ab37c12aeec`，剥离程序SHA256为`7763b220b7532296f3913039befc488ba57feacbecc58a87ed2957c75bc181d6`。这些是用户转交的发布身份，不是Relay独立读取宿主机exe；该版本的SDK、TEST作用域、路由和交付边界不变。交接正文中的“未部署”是打包时状态，本节以用户后续部署确认和以下真实Redis观察接续。

### 实际结果：新会话仍未就绪

北京时间07:37至07:41，Relay只读核验原飞泰来源、完整前缀及组，run_id=`b7a136be84772c8de07bd7fdad5ba8f7e6a3ba08`、epoch=`feitai-test-12a8e30174034e609f08a1781939557c`均未变。Redis为7.0.15/master，AOF/everysec、noeviction，累计evicted_keys/expired_keys均0。两条命令流长度0，既有组pending/lag均0；未初始化、改配置或写Redis。

| 观察 | 实际事实 |
| --- | --- |
| 新会话 | `ctpproc-d11a37205b4ace3d9d24760d724b864b`；首次心跳07:37:31.582，随后连接代次1、柜台TradingDay=`20261123`，不改成自然日11月24日 |
| 初始状态 | `broker_not_ready`、blocking=0；不因进程运行或取得TradingDay宣称完整握手成功 |
| 首条阻断心跳 | produced_at=`2026-11-24T07:38:31.465+08:00`，entry=`1795477117114-0`；`recovery_blocked / assessment_broker_session_failed` |
| 07:40:50最新读取 | 心跳年龄466ms；broker/结算/查询/报单/撤单均false，pending30146/deferred26049/blocking4097；新鲜诊断心跳不等于执行就绪 |
| 本地容量观测 | callbacks36977/100000、SQLite主文件173387776/536870912字节，未满额；4097条blocking不等于4097笔交易，也不能单凭计数认定队列溢出或握手超时 |
| 心跳间隔 | 已落库的新会话37条连续hb-1至hb-37，produced_at最大间隔27409ms，另有11189/21285/5754ms间隔；这是原消息时刻差，不是Redis传输延迟测量或SDK根因证明 |
| 输出 | 07:39:03至07:40:33独立DLQ接收窗口一直waiting_stream，新增0条、没有登记owner/cursor；07:41:11复查reply/event/dlq均不存在，不能宣称原文已交付 |

### Relay接收与证据

已按当前源码构建独立`relay-ctp-replies`，仅用于飞泰TEST的DLQ原文接收。90秒窗口正常到期，没有创建输出流/消费组、发布查询占位或向OC发收件回执。既有reply/event常驻接收器继续等待，仍是原登记目标；没有把新会话观测自动变成业务发送许可，也没有替换生产API/worker。

心跳按原owner/cursor显式续收14009条，独立PG累计14459条、41912696字节；终点`1795477150141-0`，owner=`8ec0e83ba2718a7b3b809ca9c75a3d924a9b0820cb2f0627c3ad977c7c16f934`。本次接收是有界运行，已停止；不声称终点之后的新心跳也已续收。全部保持raw pending，不伪造delivered；PG命令、订单、成交、查询批次均0。

其中新会话的37条/107208字节已逐条核对Redis物理entry、PG原文及SHA256完全一致，范围`1795477051690-0`至`1795477150141-0`。其余历史本轮通过既有原文接收路径保存，没有宣称对14009条都另行逐条回读Redis。原始材料仅留Git忽略目录：

- `.runtime/feitai-test/heartbeat-inspection-20261123T234050.156814620Z.json`：最新心跳及输入组原文。
- `.runtime/feitai-test/preflight-20261123T234111.420828966Z.json`：07:41:11来源、完整SCAN及Redis设置。
- `.runtime/feitai-test/relay-ctp-capture-20261123T233854.830198786Z.log`：实际续收及停止位点。
- `.runtime/feitai-test/raw-verification-20261123T234020Z.json`：37条原文/SHA复核、状态变化及心跳间隔。
- `.runtime/feitai-test/relay-ctp-replies-20261123T233903.479884043Z.log`：90秒DLQ等待及正常到期，未实际收到DLQ。

文件名使用UTC，正文和上述现场时间均为Asia/Shanghai。接收器构建、`go test ./internal/futures ./cmd/relay-ctp-replies -run 'TestDLQ|TestResidentCaptureBounds' -count=1`通过；不把本轮定向测试写成全量回归。

### 当前唯一现场下一项

请OC先给同一会话**首次失败的驱动原因、阶段/SDK请求号、同步返回及可空回调错误**，并核对运行中程序SHA256是否匹配上述r7。无需源码、二进制或新的大材料包；保留现有状态，不反复登录叠加回放，不清pending或再次确认结算。

若实际r7仍被启动回放/状态查询调度阻塞，针对该执行路径定位；原文发送是否尚未获得调度也需用实际发布记录判断。不能把本次失败直接追认为旧r6的handshake_timeout，更不以扩容、等待Relay确认或先完成外部业务关联替代修复。DLQ缺失时Relay没有可回执的原文，不请求OC重投已确认的其他消息。

待真实握手及原文出口恢复后，沿当前绑定和独立接收位点继续实际DLQ比对，再开展已约定的业务测试。本轮生产配置及权限不变，没有登录/结算/查询/报撤操作；用户的部署确认不等于本轮柜台验收通过。

## 15. 11月24日晚间新会话与真实DLQ只读核验

用户转交OC通知：r7已启动，仅核对新会话、心跳及DLQ，不重启、不确认结算。Relay于`2026-11-24 11:55-11:57 UTC`（业务时间19:55-19:57）重新读取原固定账户路由，未沿用r6或早间d11a会话的失败。run_id/epoch与第14节一致，AOF/everysec、noeviction、evicted_keys/expired_keys=0；两命令流均0条，现有输入组pending/lag=0。

### 本会话事实

| 项目 | 本次实读 |
| --- | --- |
| session | `ctpproc-b93d55577d42f3375d0bda89650d1aa7`，不同于早间d11a及r6旧会话 |
| 连接代次 / TradingDay | `1 / 20261124`，沿真实心跳原值 |
| 心跳范围 | 123条连续hb-1至hb-123，11:33:13.734至11:36:35.900 UTC；首尾entry为`1795519993738-0`、`1795520195906-0` |
| 登录/握手观察 | 11:33:16.083 UTC起121条心跳报告`broker_ready=true`、查询可接收；全会话未见`recovery_blocked`，末条runtime_blocked_reason为空、blocking=0 |
| 结算/交易 | `settlement_not_confirmed`，settlement_confirmed=false、报单/撤单false，订单快照未就绪；不因版本或原文投递确认而放开 |
| 当前时效 | 11:57:30 UTC再次读到相同hb-123，陈旧1254955ms，约20分55秒；这是历史ready报告，不是当前在线/可查询证明。心跳已留存区间内最大间隔2003ms，不包含最后停更后的时间 |
| 最后容量诊断 | callbacks67562/100000；SQLite主文件536199168/536870912字节，剩671744字节，warning=true、exhausted=false。不能把配置预算当宿主机磁盘余量，也不能直接认定心跳停更由容量导致 |

### DLQ已真实出现，原文验证通过

本轮按读取起点固定的尾entry完整读取3856条，正文合计20303264字节，读取前后长度及尾entry不变；这是有界读取，不是与心跳/本地journal的跨文件原子快照。物理流为`relay:test:v1:ctp_1022:600102001:dlq`，无输出消费组。

- 首entry `1795519992925-0`，3998字节，body SHA256=`bc5c36632a3ddc67dbe9baaa28e45eaeff0bec79846ed4edd1da1df41a98d7af`；末entry `1795520195809-0`，5711字节，SHA256=`b1cbe9c1a1eae75baa9f2c78fb4df904e4c7d81292bb3fc1cea6fc0336e5d4e2`，可供OC直接对照已有发布记录，不要求重投。
- 所有entry仅含body，均为deadletter/adapter.data_quality；账户/原生owner、内层original_body规范编码摘要/长度、观测ID、原采样会话/代次/交易日及未知父关联null验证通过，business_processed=false。未发现同观测ID异正文或相同ID重投，仅指本批3856条。
- 类型为OnRtnOrder 2849条、OnRtnTrade 998条、OnErrRtnOrderInsert 9条。这是原始回调观察，不是本轮新增委托/成交数量；采样来自六个会话，包含20261123的2085条及20261124的1771条，旧采样身份未替换成当前会话。
- Redis中存在原文证明真实出口已发送；不因此推定OC全部pending均已发布，或OC逐条发布确认已持久保存。已确认输出仍不需要Relay收件回执，不要求OC等PG落库或关联外部业务。

123条心跳及3856条DLQ共3979条本地原文保存在`.runtime/feitai-test/r7-readonly-20261124T115722.263767812Z/originals.jsonl`，完整文件SHA256=`cc9ce02d15f45f6026a5851d8fb97802b7f0fb5e83d6b3ce959bf5ddee5dbfa6`，同目录summary.json保存逐项校验及会话统计。原文不入Git；本轮没有写PG或推进收件位点，不能称为3856条已落业务库。独立PG仍为心跳14459条、终点`1795477150141-0`，与第14节结束一致。

### 下一步只查停更，不重复启动验收

已请OC仅核对这个b93d会话的进程存活状态，以及11:36:35.900 UTC之后首条本地错误/发布记录。保留原目录、journal、once和未交付原文；不为核对重启、清pending、再次结算或换路由，也不把该问题重新称为已复现r6握手失败。若实际是预算/写盘问题，以新证据定位发布确认及正文保留路径，不增加Relay确认依赖或继续用提高上限替代判断。

本轮只有Redis/PG只读检查、本地取证和文档更新。生产及388恢复状态不变，未发柜台查询/结算/报撤，未启动收件进程或改接收配置；未独立读取宿主机二进制，版本仍来自用户/OC部署说明。真实查询/报撤矩阵、全部历史交付及长期稳定性继续单列。

## 16. r8原文复验与联合执行安排

**本节为当前可转给OC的执行安排，替代前面的待材料/待固定版本事项；不是已开始交易或已部署声明。** 11-24收到用户附件及`reference/RELAY_HANDOFF.md`，OC固定修复为`48ab0e68fcefbb074136c5bf396bce2564da9bdc`，r8代码包已生成、尚未部署。无需再改协议、换路由、扩容或交换二进制。

### 已就绪与实际缺项

- Relay逐条核对两组JSON/SQLite测试的六条原始`published_blocked_heartbeats[].body`，每条1515字节，长度/SHA及流名一致；另两条正常启动观察也通过解析。附件原字节SHA256为`fe973c0030366fe9725d555f529487eb1dda594a5505070f8d4c7242ecfb24f2`，保存在`testdata/fixtures/ctp_blocked_heartbeat_review_20261124.json`。它们均为合成SDK/IO、旧东吴fixture路由及20261117时刻，不能投真实飞泰流或作为当前会话。
- 真实输出比上一轮文字说明更精简：故障时仅保留5项admission字段。Relay已接该精确关闭态诊断，缺失的准备状态、快照、计数不要求补假值；既有scope/session/代次/交易日与镜像校验保留，所有执行必须关闭，不能用于交易或恢复许可。未新增wire字段或OC回执。
- 六条原文的隔离PG落库、换owner续读及摘要通过；相关DLQ临时Redis/PG回归也通过（专项race 7.143秒）。首次测试夹具误选旧asset-retest路由，修正测试目标为材料实际PM路由；随后复现旧解析器拒绝精简body，完成适配后通过。未改OC原文，不把这些测试称作宿主机或实际柜台验收。
- `2026-11-24 13:06 UTC`实读仍为旧b93d会话、代次1、TradingDay20261124，尾心跳11:36:35.900 UTC已陈旧约89分钟。13:10 UTC来源/epoch未变、命令流均0、DLQ3856条；主服务仍生产。独立PG仅hb14459条/41912696字节、位点1795477150141-0；DLQ尚未落PG，reply/event仍未产生。旧worker PID422790仍绑定11-23会话，不能称作新会话接收已就绪。

### 时间与分工

以下为候选安排，不安装定时任务、不以到点自动启动或下单，也不恢复300秒进程倒计时。

| 阶段 | 负责人和动作 | 通过条件 |
| --- | --- | --- |
| A：用户安排升级后立即，预留15分钟 | 用户/OC暂停新命令，正常停旧、完整备份，在原r2目录按r8包README安装/start；Relay使用独立TEST工具核对来源，按原owner/cursor安排接收。生产API/worker不切换、不停止 | 实际r8指纹、新session/代次/TradingDay，登录结果及连续心跳；既有未确认责任保留。不是仅看PID存活 |
| A续：同一窗口原文与只读查询 | Relay核对hb和真实DLQ的key/entry/body/SHA；查询ready后依次登记并发当前会话订单、成交、持仓、资金查询，各一次记录完整/空/失败。reply/event沿原位点收件；历史DLQ按容量分批，满额暂停该通道，不伪标delivered或要求OC等待PG | 新心跳持续更新、真实DLQ及查询结果留存；明确已收范围，旧回放不变成本次新交易。不要求全量外部关联成功才结束A，不确认结算或报撤 |
| B：建议11月25日01:00 UTC起（北京时间09:00），预留30至45分钟 | Meridian目标DCE合约有真实新鲜盘口后进入交易。若经过日切/重新登录，只重取当前会话必要账户快照，不重跑协议或材料验收。结算是否确认由Relay按本次授权决定，成功/未知记录不重复 | 本地命令责任明确、必要账户事实及原始查询已留存，当前执行能力可用；外部订单标准关联失败走原文，不伪造完整标准页、不作为无关报撤的额外门禁 |
| B续：同一进程连续测试 | Relay按下表执行整批，不逐笔找OC审批、不临时重启。OC原价原量转发、普通拒绝后继续服务 | 真实回报逐单闭合，错误与成交不靠预期补造；收到明确未执行结果才安排新的显式控制单 |
| 收尾：预留5分钟 | Relay查询并汇总本轮订单、成交、持仓变化和未决项；OC保持约定的运行状态，不自行撤单/平仓 | 逐笔结果、活动订单、真实测试仓位及未决责任有清单；不以进程退出算撤成，不自动清仓 |

飞泰全天可连接来自柜台通知，**不等于Meridian盘外行情新鲜**。A可在盘外完成，不新增夜盘策略要求；B以实际首包/价格质量为准。当前未接盘外参考价例外，不为赶进度把旧报价冒充实时。若A就绪较晚，B从随后双方可用的日盘时点开始，不要求重新做协议回签。

### B阶段批次

沿用`test / ctp_1022 / 600102001`、原SourceID/epoch/state。合约由Relay核对Meridian标准/原生映射与飞泰支持情况后一次选定；材料中的c2703仅是历史回放，不能单凭它认定当前可交易。价格取本次新鲜Meridian参考，由Relay明确给价，OC不调整。方向/开平与既有持仓核对后确定，不隐式反向平仓。

1. 2手：真实working后撤同一单，确认cancelled与累计成交。
2. 5手：按实际部成数量撤余，原委托量不改成剩余量，逐笔成交与累计量一致。
3. 3手“市场状态”：以真实返回确定语义；结果明确后发一笔1手控制单，证明普通错误后继续。
4. 10手“资金不足”：核对真实错误阶段/原码；结果明确后再发一笔1手控制单。
5. 按柜台预期最多6笔新报单、通常2次撤单；这是本轮测试范围，不是OC新增计数门禁。任何意外成交、结果不明或与数量规则不符先核对，不自动重报、换ID补测或平仓。控制单全成会增加测试持仓，收尾如实保留。

### 给OC的最小回传

用户安排原目录升级后，只需回：实际源码/运行程序摘要、session、generation、TradingDay、broker/query/settlement状态及本轮运行起点；不得填旧会话就绪。r8期望运行程序SHA256为`ed080f08058c30315f38af3a4b0901e78b18a3b5ae7214ba387c6ddff8703fe4`，包SHA256为`7824680765c22203f73b2772752d45edc5a1f8df263940e6c99f011e25dbec6c`，来自OC交接，不是Relay已读取宿主机exe。

保留原config/data/flow/epoch/结算记录；`delivery_receipt`写入后不单独覆盖旧r7降级，不恢复旧状态重放。当前结算关闭不因升级自动打开，未确认过当日结算时另按已授权决定执行。若升级/启动/投递失败，只回该会话首错及必要相邻记录，不再生成大材料包、反复登录或换新路由。

Relay六个独立CLI已构建到`.runtime/feitai-test/prepared-20261124/`，未覆盖运行中的二进制、替换worker或改业务接收位点。A开始前由Relay完成旧worker的准确PID停止/位点核对及新会话绑定，保留旧事实；这项不转给OC。不建立输出消费组或ACK OC。DCE此次不抵扣CFFEX三日日盘、生产资金范围或最终券商硬件采集验收。本轮只做代码、离线/隔离验证和在线只读准备，没有部署、结算、查询或交易。

## 17. r8现场登录后SQLite FULL与真实DLQ收件

**11-24 13:24 UTC现场结果：r8新会话曾登录/查询就绪，随后明确SQLite FULL；四查询和报撤尚未开始。** 用户已通知r8启动，版本归属依据用户及OC交接，Relay未直接读取宿主机运行exe。不将此前r6握手失败或r7停更作为本次结果，不以当前进程/心跳存活宣称柜台可执行。

### 新会话与首个关闭态

路由仍为`test / ctp_1022 / 600102001`，session=`ctpproc-174440f8b003426c08d9ce9497f5d5bf`，generation=1、TradingDay=20261124。来源run_id、epoch及两命令组未改变。

| UTC时间（北京时间加8小时） | Redis原文事实 |
| --- | --- |
| 13:17:05.052 | hb-1，`broker_not_ready`；SQLite488394752字节、callbacks67690 |
| 13:17:06.917 | 登录及查询可用；结算未确认，报单/撤单关闭 |
| 13:18:14.320 | 最后正常心跳：file_bytes=536498176/536870912，剩372736字节；callbacks=80618/100000，pending/deferred58547，blocking0，commands0 |
| 13:18:14.458 | 首条`recovery_blocked`，原因`journal_sqlite_full`；entry=`1795526294462-0`，broker/query/submit/cancel关闭 |
| 13:22:06.718 | hb-285仍在发布故障诊断；本次保留285条心跳，52条报告broker_ready，最大produced_at间隔1.512秒，不冒称端到端延迟验收 |

精简故障原文省略resource_usage和回调计数，Relay按未知处理，不能用内部结构体零值声称pending=0、责任解除或存储释放。心跳报告的是SQLite FULL，不证明物理磁盘耗尽；需结合OC第一条原生主/扩展码及失败语句。实际限制并非100000回调条数已用尽。Relay首读13:17后尚在核对接收，未发送任何柜台查询；故障后没有抢发或重试。

### 已完成的Relay接收

- 保持生产API PID1104025、worker PID1103954及388权限不变。仅对旧独立TEST worker PID422790发送SIGTERM、确认退出并保留旧PID/log/config，然后用已验证CLI和新会话配置启动PID1228297。沿用原service_id、source/epoch与独立PG，不迁移或清除原接收责任。
- reply/event接收器已运行，但两流尚不存在，仍为`waiting_stream`；不虚构owner/成功查询或业务投影。实际配置`.runtime/feitai-test/capture-r8.json`、日志`worker-r8.log`、PID记录`worker-r8.pid`。这不是生产服务部署或OC重启。
- 13:22:30至13:22:43 UTC，既有DLQ通过XREAD全部收至独立PG：**5520条/29096733原文UTF-8字节**，范围`1795519992925-0`至`1795526294236-0`。此前3856条之后新增1664条仍保留旧采集会话/原produced_at，不重写成r8采集，不把回放当新成交。
- 5520条的单body、路由/原生身份、内层摘要/长度、观测ID及null关联全部通过；4097条订单通知、1412条成交通知、11条报单错误，来自六个旧采集会话。无同观测ID异正文冲突或相同ID重复；这不是柜台经济成交去重或全历史交付证明。
- Redis取证文件与PG全部entry/body/长度/SHA逐条一致。PG仍pending5520、delivered0，业务事件/成交/命令登记均0，表示Relay后续原文处理责任，不是OC命令PEL或OC等待收件确认。没有向OC发送回执，没有创建输出消费组、XACK、裁剪或删除Redis消息。
- 有界DLQ接收正常结束后，显式携原owner/cursor续读，新增0条，位点保持；没有靠清空收件记录“重验”。当前DLQ owner=`91d1dd41a103a1ba2c42b943844b84e166bcb720ff50af6664f7f6a4a568f676`、cursor=`1795526294236-0`。本次DLQ采集已退出，持续reply/event接收保留，不能将其描述为已有DLQ常驻服务。

独立数据库仍为`relay_ctp_feitai_20261123_test`，Unix socket端口15435。原hb PG位点`1795477150141-0`、14459条/41912696字节未跳转；本次285条新心跳保留在本地原文证据，不冒称已补齐整段hb PG积压。

13:24:52 UTC复查：原run_id/epoch不变，Redis7.0.15/master、AOF/everysec、noeviction、evicted_keys=0，两命令流长度0，两组pending/lag实读0。reply/event不存在、DLQ5520条。Redis设置正常不替代存储持久性认证，也不是OC本地SQLite可写证明。

本地证据仅保留受限路径，不提交账户原始回报：

- `.runtime/feitai-test/r8-readonly-20261124T132207.514013461Z/`：285条hb及5520条DLQ原文、统计、PG逐条验证；`originals.jsonl` SHA256=`103fbb4305abaeaaa50320445a12aaa360b2403609806cee506ce9d6ce9a18a8`。
- `.runtime/feitai-test/relay-ctp-replies-20261124T132229.996391138Z.log`及`...132416.554366367Z.log`：首次落库和0新增续读；保留首次owner及最终owner，不伪造delivered。
- `.runtime/feitai-test/preflight-20261124T132453.026862143Z.json`及`heartbeat-inspection-*.json`：源/epoch/命令流和心跳只读检查。单个预检工具的`capture_started=false`仅指该工具自身无启动副作用，不覆盖本节已完成的接收操作。

### 直接下一项

已请求OC仅提供本会话首次FULL、启动prepare真实回收结果、已确认delivery_receipt数量、未确认DLQ正文数量/字节及失败语句。重点核对**已确认正文的运行中缩减是否实际生效、旧积压是否在交付前占满可写空间**；这些是待核实的问题，不把推测写成既定根因。修复当前交付后保留/调度缺陷，不再提高预算、不等待Relay落库确认、不清未确认责任或换路由重跑。

Stage A只完成登录观察、独立故障诊断及现有DLQ收件，四查询和交易均未执行。待真实查询ready恢复后按当前会话继续四查询，不重新做材料/协议回签；第16节B仍是日盘候选，先解决这一实际阻断，不以赶时间放开发送。生产未切换、OC未被Relay启停，未确认结算或发布报撤。

## 18. r9现场只读查询与回调阻断

**截至11-24 14:29 UTC：r9实际登录，订单查询超时、成交查询未决；新材料明确首次原生回调故障是队列背压等待超时，不能宣布四查询或交易测试通过。** 已收到`reference/oc_ctp_feitai_r8_full_20261124/RELAY_RESPONSE.md`，本目录14项摘要通过。固定源码`a5b81646c45ac0b06b8c7b4ce5638c1d3fb8dc61`、发布exe SHA256=`352ea8b98c4c5da99e0efd6ca3c65ce298a96461e84c7376c06b5ff174fd205f`，部署归属来自用户，未直接读取宿主机运行文件。

### r8核对已闭合的部分

OC提供的宿主机原文明确首次SQLite `operation=step code=13 primary_code=13`在21:18:14；其后才出现journal不可用及队列4096。prepare已经缩减3856条、回收48402432字节，运行中又缩减1648条；不能继续写成未升级或未回收。全journal含delivery_receipt5504、已确认仍带正文16、无本地确认的已编码DLQ25328、未编码延期33203。未确认不等于Redis必无原文，其他16567条非pending记录也不据数量判定可删除。

r9将80%容量预警时的顺序改为先投递/保存确认/缩减，再摄取至多16条新回调；未改512MiB/100000、wire、授权或下游确认。OC慢速对照及10项CTest为其离线验证，Relay只核验材料摘要/语义，没有重跑OC源码或将临时目录安装演练当宿主机验收。

### 当前会话及两笔只读命令

同一固定路由/来源/epoch；session=`ctpproc-cceb83429d44d83ee830423b6cf21099`、generation=1、TradingDay20261124。14:09:33.337 UTC首条新心跳，14:09:35.373登录/查询ready。结算始终false、报单/撤单始终false。14:08首次读取仍是陈旧r8，未将其FULL归于r9。

| 动作 | 实际登记/发布及回执 | 本轮结论 |
| --- | --- | --- |
| `order.list.query` | PG command1；message=`relay-feitai-r9-20261124-1795529486038791755`；14:11:26.150 UTC发布entry=`1795529486150-0`；reply=`1795529514315-0` | failed/QUERY_FAILED，message=`query_not_complete_success`；ticket1、SDK3、同步0、raw_completed=false、snapshot_applied=false、callback_error_id=null。失败回执已落库并关联，不是完整空订单或柜台成功 |
| `fill.list.query` | PG command2；message=`relay-feitai-r9-20261124-1795529570179078587`；14:12:50.277 UTC发布entry=`1795529570277-0` | 首笔失败后等到同会话新鲜query ready才发布；目前没有reply，OC命令PEL pending1。不能据无回执猜SDK未调用、失败或空成交，也不补发 |
| 持仓/资金 | 未登记、未发布 | 后续阻断后停止，不能写成四查询已执行 |

两笔均经现有CLI先登记PG再发`cmd.query`，新消息/幂等身份；未手工XADD业务命令。首次本地准备误用了UTC `Z`时间格式，被既有`+08:00`命令校验在登记/发送前拒绝，PG/Stream仍0；保留原失败文件后修正本地生成器，未放宽协议。上表是随后实际发出的两笔，不隐去准备失败，也不将其当第三笔柜台查询。

### 新阻断和心跳停顿

- 订单查询同期心跳从14:11:26.788至14:12:24.064间隔**57.276秒**，随后同进程恢复query ready；不是Relay重启或再次登录。
- 成交查询同期心跳从14:12:49.954至14:13:36.695间隔**46.741秒**；后一条首次报告`assessment_native_callback_failure/recovery_blocked`，entry=`1795529617362-0`。查询/报撤关闭，后续故障心跳持续。
- 当前主文件529657856/536870912字节，callbacks87787/100000，均未报exhausted；pending58855、deferred54758、blocking4097。这是心跳观测，不据4097推定队列先满、经济冲突或4097笔交易；本轮没有SQLite FULL心跳。
- 初次核对请求中的首个原生回调reason/stage/sequence及订单查询已由下节新材料补齐，不再重复索取；成交命令的原始关联和result/outbox/ACK仍缺。主循环历史重扫是OC已定位的源码风险路径，没有远端函数计时，不将全部心跳停顿归因于单个函数。

### 相邻审计独立复验与直接故障

已收到`reference/oc_ctp_feitai_r9_query_20261124/`，6项清单摘要通过。`host-evidence.original.txt.gz`摘要=`91b026b7adfc4aba7a52642be486f6c00029c5a767e78f2e4be5160f3cb05e15`；七条相邻审计均逐字节存在于该压缩包解压正文，审计文件摘要=`2d6315b6dfeb3efa1d7cda2e6a80e93d9041ae2daacbfa71af56c1c73d7d3f0f`。

- sequence226555至226561的逐条record摘要、内部previous衔接和账户/会话范围独立核验通过；其中3条心跳、1条原命令及1条reply，与Relay此前保存的真实Redis原文、entry ID、长度和SHA一致。原命令和reply再与独立PG逐字节核对通过，未以OC的汇总JSON替代独立验证。
- 单独粘贴的runtime_failed序号226581摘要也通过，但226562至226580未提供；首个日志片段也是另外提供。只确认相邻片段及单条完整性，**不声称完整审计链或独立宿主机采集**。
- 订单查询SDK3从14:11:26.839至14:11:54.276 UTC，实际记录间隔27.437秒；`state=timeout / rows=[] / last_seen=false / submit_return_code=0 / callback_error=null / callback_info=null`。空数组不是完整空查询，0仅为同步提交返回。OC说明原15秒超时在回调/poll中判定，27.437秒是迟到的超时观察，不是新期限，也不能证明网络上从未返回数据。
- 14:11:54.333发布的失败reply摘要=`9f0a40889fbb7fe971279ef0e11bc36dab741fb66e047f2769a9adaaf038b5ab`，14:11:54.335本地ACK审计为true；与已落PG的失败结果一致。这是已知第一条查询的本地发布/ACK证据，不是新的恢复测试，也不关闭第二条责任。
- **首个原生回调故障为14:13:20.315653 UTC（北京时间22:13:20.315653）的`native_trade_notification_backpressure_timeout`**，stage=backpressure、kind=0、queued/limit=4096、cached_orders=1493、sequence=7152。按OC实现这是等待队列空位超过30秒；后续14:13:36.693的runtime_failed记录同一原因。不是登录失败或SQLite FULL，4096队列长度也不是已持久化回调数或交易笔数。
- runtime_failed的`driver_callback_error=0`属于驱动诊断，不能覆盖查询的null；最后SDK4同步0没有原生API/命令关联，仍不能据请求号推定为成交查询。14:29 PG复查仍只有两条已发布查询、第一条失败结果，第二条无结果；不自动改终态或重发。

14:25:11 UTC只读复查仍为同一r9会话、代次1和交易日20261124，新鲜故障心跳持续，查询/报撤关闭，命令组pending1；源码版本/进程存活不等于柜台已恢复。来源/epoch未变，证据`heartbeat-inspection-20261124T142511.028822033Z.json`保留在`.runtime/feitai-test/`。

### 收件与保留范围

只替换独立TEST receiver：准确停止PID1228297，保留旧配置/日志/位点，启动PID1245579，使用`capture-r9.json`及原service_id；未启停OC或生产API/worker。reply receiver owner=`26d2c35cbdd1295773612b08e55fe44dad863993b58dbebce43aa336af3d08d9`、cursor=`1795529514315-0`。失败reply已交给命令结果处理，`delivered`不代表订单查询成功；event流仍不存在。

DLQ从原5520条位点分两段再收3072和3120条，现有**11712条/61656828字节**均与Redis原文、内层摘要、观测ID/null关联核验一致；无同ID异正文冲突。两条实际命令及一条失败reply也逐字节/SHA与PG一致。DLQ终点=`1795529612659-0`，owner=`9996c586519d19c18958a5bb16e4e22ea3aa0a07e9ebc664b202ba617b2d4282`。包含六个旧采集会话，新增6192条发布不改原采集身份，也不当成r9新订单/成交。

DLQ的11712条仍pending、业务事件/成交投影0；此为Relay后续分类责任，与OC命令PEL pending1分别记录，无OC收件回执或业务清零。两段有界采集均已退出，reply/event worker继续等待。DLQ原文积压已占约58.8MiB/64MiB，后续须按Relay自己的处理/保留能力续收，不能伪标delivered或将该工作反推OC。本轮没有因该预算拒收数据，也不将当前尾部核验写成OC全部历史已交付。

证据在`.runtime/feitai-test/r9-readonly-20261124T141517.215705555Z/`：198条本会话心跳、11712条DLQ、两条命令和一条reply及PG验证；原文文件SHA256=`5c28bd6f34415c27b7ae6bd9d8a7ad059a86f1ab70efbd530550884e5bc78deb`。收件日志为`relay-ctp-replies-20261124T141200.482044256Z.log`、`...141617.127341690Z.log`。14:12的前一份只读取证摘要中`broker_commands=0`仅指该取证程序没有发送命令，不覆盖独立query CLI实际发布；最终证据明确区分观察计数与工具副作用。原始材料、配置、命令原文和证据均不提交Git。

### 当前推进边界

OC已在源码定位`refreshDeferred`以`journal.recordRevision`失效分类缓存：无关只读查询的命令记录变化也触发全部pending重扫，查询前有55508条pending。Relay未取得远端函数计时，此项是明确的实现风险和修复目标，不宣称已独立证明57秒全部耗在这里。当前直接推进：

1. **缩小分类失效范围并分片处理。** 无关只读命令变化不重扫全部历史；确有本地dispatch、OrderRef/SysID别名或身份冲突变化时仍须重新检查，不能长期复用旧“外部”结论。重检查按有界片段执行，持续给回调摄取、SDK查询poll和心跳留处理机会；不增加预算、不延长超时、不要求先关联完全部外部历史。
2. **补齐未决成交查询原始责任。** 对第二条message/entry给已存在的命令到SDK关联、结果/outbox/ACK，缺失如实报告。不得仅凭SDK4推定已调用/未调用，不重新发查询或用新ID绕过。只需有关审计，不要求大包或新协议。
3. **复用已有离线测试入口回归。** 覆盖本次量级的历史pending下连续查询与回调流入、心跳和超时调度；同时保留本地身份变化后失效复查、同命令防重、原body恢复和XADD确认后的交付终点。使用既有SDK/IO测试替身，不建设模拟柜台；给固定提交和实际日志后安排原状态升级验证，不以离线通过冒充宿主机通过。

Relay持续接收reply/event、保留两条查询状态，独立处理DLQ的分类/积压；不把自己的收件进度作为OC交付门禁。明确结果和新鲜真实查询能力恢复后再发剩余持仓/资金，不重发前两笔。本轮仅材料及只读核对，未改OC、未启动新窗口或升级/重启服务；下一次正常停旧和升级仍保全原状态及未决消息。

Relay相关定向futures及query/worker/replies CLI测试通过；这不是四查询、稳定性或交易验收。生产API PID1104025、worker PID1103954及388权限未变，未切环境、确认结算、发布报撤或修改Redis保留配置；本轮无新增wire/核心业务代码。

## 19. r10新会话与启动恢复阻断

**11月25日盘前接续，实读截至11-24 22:54 UTC（北京时间11-25 06:54）：已见新会话，尚未登录；当前是启动恢复阻断，不把r9背压超时或r8 FULL套到本版。** 用户确认r10已部署，材料注明固定业务提交`b9d88d1530a27c7ada74759cb3f6058894d27468`、程序SHA256=`a4ba5e00414488035d0ae3077409107c8875fcea8fb630a9b899a607a04f5851`。版本归属来自交付/用户，Relay未读取宿主机运行exe。

### 离线材料与实际接收

`reference/oc_ctp_feitai_r10_followup_20261124/`的5项摘要通过，连续查询JSON摘要=`72f0d0fc8ea7bf036a8dbeb82ac99bee8e4dc7937540082aebdc5cbbe7ab44df`。原`oc_ctp_feitai_r10_review_20261124`目录未在Relay本机找到，不能把OC报告的11项旧清单复核写成Relay独立完成；不为此阻塞现有报文兼容核验。

- Relay用现有解析器独立复验8条心跳、订单/成交各一完整空页，原文保留、重复输入防重、另一查询不能完成当前请求均通过，无需改wire或放宽解析。
- 这是`synthetic_only=true / real_sdk_calls=false / real_redis=false`的东吴旧范围离线样例，不是飞泰当前数据。OC报告55508历史加512新增、两查询SDK3/5、零结算确认/报撤；其测试ACK和完整空末页不核销现场查询。
- 八条心跳的业务时刻均固定为2026-11-17T13:30:00+08:00；报告4870ms来自OC测试内部计时，不能从这些body独立复算，也不是现场延迟保证。两项CTest复跑属于OC提供日志，Relay未执行OC源码。

22:50:02 UTC首次检查仍是旧r9于22:45:57.895发出的stopping，未沿用其ready。随后新session=`ctpproc-eab6a71ff0df2416ec0073816285401c`自22:50:31.935发布心跳；截至22:52:32.369共121条，最大间隔1020ms、全部recovery_blocked、broker_ready记录0。实际`runtime_blocked_reason=execution_startup_recovery_blocked`，TradingDay及连接代次为null，结算/查询/报撤关闭。pending/deferred均58011、callback blocking=0，主文件494718976/536870912、callbacks87787/100000，未报exhausted。这是启动恢复事实，不证明柜台连接/恢复/持续查询已通过，也不能仅凭旧命令pending1断言唯一阻因。

### 原命令及DLQ责任

旧成交命令仍为`relay-feitai-r9-20261124-1795529570179078587`、entry=`1795529570277-0`。本轮XPENDING精确读到同一entry/consumer，投递计数2；该计数不是SDK执行次数。PG仍仅两笔查询/一笔失败结果，交易命令0；本轮没有重新发布任何柜台命令。既有reply/event worker PID1245579持续等待，保留原owner/cursor和旧查询关联，未将新会话null交易日补成配置日期。

本轮发现DLQ较原11712条新增16条，均为旧采集会话原文。按原owner/cursor经既有有界CLI续收16条，现11728条/61739669字节，与Redis原文/内层摘要及PG逐条相同；仍为原文pending，不产生订单/成交、查询结果或OC收件回执。最终owner=`ec01d94f822e690c7329494d494468063a3ddfe48b32ace5b070233d25d2cca0`，cursor=`1795560630546-0`，单次接收器已退出，reply/event服务未动。未改变64MiB本地待处理预算，DLQ分类/积压继续归Relay。

证据`.runtime/feitai-test/r10-readonly-20261124T225233.000696084Z/`含121条新心跳、11728条DLQ、两原命令/一reply及PG逐条复验，原文SHA256=`b6c999e17b48feef9e9ba8ac188aa8b0e970e2bded3130645ce8f50b23361b40`。续收日志`relay-ctp-replies-20261124T225358.143672605Z.log`保留；新心跳本轮仅本地原文留存，未冒称推进PG心跳位点。生产API/worker、388权限、来源/run_id/epoch及OC状态未被Relay修改；无新登录、结算或报撤。

### OC直接下一项

请直接给新session的startup recovery具体reason及上述旧成交命令的持久记录，不再重复提交已通过的第一笔订单查询或整套材料。**若核对后唯一阻因是未完成的只读查询，应沿既有QUERY_FAILED和原命令关联如实收口中断/未完成，原结果发布确认后再处理ACK；不自动重新查询、不伪造空成功/SDK未调用，不把只读结果未知长期等同交易执行未知而封锁全账户。** 有可恢复的原结果则补投相同原文，不另造结果；实际身份/来源冲突、报撤执行未知及持久化故障仍单列处理，不能借上述原则清掉。

r10调度修复已交付，下一步不再要求重复实现或扩容。当前仍缺具体恢复原因/原命令证据，不能由Relay强制ACK或代改OC journal；不为取证反复重启。明确旧责任及新鲜实际登录/查询能力后继续剩余持仓/资金采集，再推进原DCE测试批次。相关Relay解析/CLI定向测试通过，现场四查询和报撤仍未通过。此为当时状态，新增证据和下一项见第20节。

## 20. 旧查询恢复失败接收已接通

2026-11-25 09:32 UTC（北京时间17:32）：Relay完成接收兼容并更新独立TEST worker；OC恢复修正仍为未发布工作树，现场尚未解除阻断。无需新协议、扩容、下游确认或再次原则回签。

### 原因和独立核验

`reference/oc_ctp_feitai_r10_startup_20261125/`的13项清单通过。Relay独立验证所交6条原audit的record摘要、两处连续序号previous链接，以及2条SQLite原始document字节摘要；原命令、pending观察与Relay PG命令2/publication的原body、entry及旧session/交易日一致。完整41MB源文件未在本机提供，58017条/58014处全量核验仅是OC报告，不冒称Relay重跑。

持久dispatch明确`fill.list.query / sdk_request_id=4 / return_code=0`，原session为cceb、代次1、交易日20261124；原message/entry见第19节。没有ticket、query_result、行/末页或callback_error证明，record.blocked=false、result=null、outbox=false、published空、delivery.acked=false。**SDK4归属缺口已解除，ticket不能猜2。** r10恢复记录的outcome_unknown/local_delivery_unresolved/pending_unresolved均指向该笔查询；运行失败时driver=stopped、last_submit_request_id=0，不是新的柜台拒绝或握手超时。

### Relay兼容和验证

- 只允许四查询的`failed / QUERY_FAILED / failure_stage=startup_recovery`表达这类恢复失败。ticket可为null；SDK请求号/连接代次为正，原命令/session/交易日严格匹配，同步码可空且不补0；callback_error_id与standard_validation.raw_completed必须明确null。
- snapshot_applied=false、无chunk/items；不生成完整空、快照、经济成交、独立审计已确认或retry_safe。成功页、before_enqueue和交易回执规则不放宽；同ID异正文仍冲突。没有扩展instrument.constraints.query恢复或允许未知交易重发。
- OC候选1136字节/SHA256=`212c1bec00aad2483abf9508d9666b5c0aa49030d6718bfafb6aacfd9981822d`，两份schema及Go组装器均通过，仅离线验证，未写Redis或PG收件表。
- 共享`testdata/ctp/query-page.schema.json` SHA256=`45ebbb6d1c4b4d10db89752f28db552b6417ebfbeb710502dceabe38766c453c`；`query-page-fill-v2.schema.json` SHA256=`4d29a116467e8735431a5724660804bd57a646e3e1d5b2144f56cc74465bf2ef`。历史OC交付原文不修改。
- Go futures/worker/replies/query包通过；116项Python通过；隔离临时PG的9个定向测试入口及子用例带race通过，覆盖四查询失败落库、原文保留、重启续读/陈旧owner拒绝、重复不建快照和同ID冲突。系统Python缺jsonschema、默认PG路径无initdb的首次工具检查失败；改用已有专用venv和本地PG工具链完成，不安装或修改生产依赖。

离线对照报告保存在`.runtime/feitai-test/startup-recovery-verification-20261125T093134Z.json`，只读PG，不修改OC原材料。代码与合成测试提交Git，真实材料/配置/构建和运行证据继续留在忽略目录。

### 接收就绪与OC直接下一项

09:29:49 UTC实读仍为r10 eab6会话，心跳年龄843ms、TradingDay/代次null、broker_ready=false、callback blocking=0，查询PEL仍为原entry pending1；来源run_id/epoch未变。09:32:06仅向独立TEST worker PID1245579发送SIGTERM，正常停止后用更新二进制启动PID1682063；没有操作OC或生产API/worker。

沿原service/source绑定接管，reply cursor仍`1795529514315-0`、1条/1090字节，新owner=`cdb8e32c96ec15bcb5965d48e30873eddc7d9453d6b906ddecfae1a3b7ad0ad7`；配置保留旧查询target以归属历史结果，不借新会话改写旧publication。event仍无流。DLQ owner/cursor及11728条原文未动；新心跳本轮仅本地留证。日志`worker-recovery-20261125.log`及新二进制在`.runtime/feitai-test/prepared-20261125/`。PG仍2笔查询/1笔失败结果/0交易；未收到恢复失败回执，不能提前清掉未决查询。

**请OC直接固定现有恢复修正，采用更新schema完成本地回归，交正常升级版本。** 不再索取同一SDK4材料，不新增审批/额度/恢复平台；用户安排原目录停旧、保全state/epoch/once并升级。恢复时优先原结果；确无结果的已dispatch只读查询按原身份持久保存真实失败body，再XADD确认和原命令ACK。未知发布复用原body，ACK不明/真实交易未知/来源身份冲突仍保留，不重新查询补造旧结果。

随后Relay核对真实reply原文、历史失败归属、旧PEL和新会话实际登录/查询能力；再以新身份继续尚未发出的持仓/资金查询。此文不是新的登录、结算或报撤授权。生产主服务及388权限不变；DCE报撤、CFFEX日盘和生产资金验收仍未完成。

## 21. r11真实恢复与新会话查询

2026-11-25 18:00:53北京时间（10:00:53 UTC）现场收口。用户确认r11部署，OC补报版本`9ca0d5acb93753ad37c0958ad891aadeeb8aa470`、PID2020344及运行程序SHA与发布值一致；Relay未直接读取远端exe。生产API PID1104025、worker PID1103954及active-config生产链接未变，仅独立TEST接收继续。

### 材料与旧查询收口

`reference/oc_ctp_feitai_r11_release_20261125/`的14项摘要通过。120组合成恢复场景中的72条实际输出body逐条摘要及两份共享query schema通过，各组SDK调用前后计数相同；这些是OC离线材料，不是重新执行OC SDK/Redis测试。现有解析器无需再改。Go futures/worker/replies回归通过；本轮未重新运行上一轮隔离PG测试，现场PG对照仅使用只读事务。

旧成交查询`relay-feitai-r9-20261124-1795529570179078587`于17:54:47.877真实返回`failed / QUERY_FAILED / startup_recovery`：reply entry=`1795600487893-0`、1136字节、SHA256=`2d992ca49020e265827de65966c7b3f6a18776ee8144ed73bae4cc1fe37b550e`。原cceb会话/20261124/代次1/SDK4/同步0保留，ticket、callback_error、raw_completed为null，snapshot_applied=false，无items/chunk。与先前候选只在message_id、produced_at不同；本次保存的是实际Redis原文，不是将候选投流。

Relay收件并投影为原命令失败，Redis查询组pending=0/lag=0。OC随后补报原命令entry=`1795529570277-0`的失败结果/outbox/发布entry已持久保存，local acked=true，两条记录摘要通过；这是OC核验，不能仅凭PEL=0推导。**旧查询结果未知造成的启动阻断已解除，但该查询仍为失败，不升级成历史成交已完整取得。**

### 实际新会话与两笔查询

新session=`ctpproc-8c516a438e3d8984f97f5e1136d88ecf`，连接代次1、TradingDay20261125。Relay保留17:57:04.204至18:00:52.347的157条原心跳，其中156条broker_ready=true，最大produced_at间隔1879ms；这是消息时刻间隔，不是端到端延迟保证。末条query ready、transport_recovery_clear=true、blocking=0、runtime_blocked_reason空；settlement_confirmed及报撤均false，状态settlement_not_confirmed。没有代OC确认结算或强制ready。

17:58正常停止原独立TEST worker PID1682063，沿原service/source/epoch/PG位点启动同一接线版本PID1695069，绑定实测新session。旧publication保留原session，不作为新查询结果。通过既有可信登记/发送CLI依次发布两条新身份只读命令，没有手工XADD或重发旧查询：

| 项目 | 持仓查询 | 资金查询 |
| --- | --- | --- |
| message_id | `relay-feitai-r11-20261125-1795600717789982823` | `relay-feitai-r11-20261125-1795600746318608244` |
| command entry | `1795600717923-0` | `1795600746469-0` |
| ticket / SDK / 同步码 | 1 / 3 / 0 | 2 / 4 / -2 |
| reply produced_at，北京时间 | 17:58:53.694 | 17:59:07.150 |
| reply entry | `1795600733710-0` | `1795600747165-0` |
| reply SHA256 | `3690533da430eded49ba0962a1c2dc91f689ecf7aab81123249418a59fa1c7ec` | `7a3dd69068683e2a55f86496645fecf660fbd380bfc7b7fd32e83a21cd9917a5` |

两条均`failed / QUERY_FAILED / query_not_complete_success`，failure_stage=query、raw_completed=false、callback_error=null、snapshot_applied=false，没有items/chunk。持仓发布至失败约15.8秒，尚无本轮OC原始state/末页或迟到回调，不能只凭时长证明超时原因。资金同步-2也不能套用东吴BizType问题。失败后进程仍可查询，PEL=0/lag=0；Relay不再发下一笔、不自动重试，也不建立空仓/零资金基线。

### 接收证据及剩余工作

固定来源/run_id/epoch均未变。只读逐字节核对4条累计命令与4条失败reply及PG，全部一致；业务交易命令0，无新订单/成交投影。reply共4428字节，owner=`2e158f4d6681a5c0b8139c001120de09dbaab650ed270eeb792567bde965e754`、cursor=`1795600747165-0`。独立reply/event worker继续运行，不等于生产API已开放飞泰交易。

DLQ此前11728条/61739669字节与Redis/PG原文及摘要一致，owner=`ec01d94f822e690c7329494d494468063a3ddfe48b32ace5b070233d25d2cca0`、cursor=`1795560630546-0`不变。18:00:53 Redis已21728条、尾位点`1795600853823-0`，**另10000条未入PG，不能宣称全量收件完成**。Relay后续负责续收和内部处理，现有64MiB待处理预算/分类限制未在本轮改动；不为清零伪造delivered，不增加OC收件确认或正文保留责任。

本轮本地原文及只读PG对照在`.runtime/feitai-test/r11-live-20261125T100053Z/`，originals SHA256=`9fa5a10d17f4afffe02302841e8f70432c85840e10c8ad645cc77458689fa70b`；旧全量DLQ对照在`r11-readonly-20261125T095606.380387808Z/`。新心跳仅本地留证，未声称推进PG心跳位点；受限配置/日志/真实材料不提交Git。

**OC直接下一项是上述两新查询的已有请求/结果及迟到回调证据。** 最新回复已解决版本/新心跳/旧ACK问题，但尚未回答这两笔的实际原因；无需重复旧材料、大包、重启、登录、结算或重新查询。Relay并行继续DLQ收件/积压处理。四查询完整快照和飞泰报撤仍未验收，不能将本次失败收件通过包装成业务查询通过。

## 22. r11两查询审计复核与后续回调限额阻断

2026-11-25 10:24 UTC（北京时间18:24）接续。新增材料`reference/oc_ctp_feitai_r11_queries_20261125/`的5项SHA256清单通过；本轮只读核验材料、固定TEST Redis与独立PG，没有新柜台命令、结算、报撤或进程启停，生产链接保持原样。

### 已确认的请求结果

Relay独立复算13条audit record摘要及10处相邻previous链接，原文SHA256=`e4d3f2c2b9228daa6b6f8fefd695082cbb640c4349a3adf7ee97f346afed5a74`。序号412408至412418、412421至412430之间是摘录缺口，不是完整链，也不能当作停更。4条心跳、2条命令和2条reply共8条body与Relay上一轮独立保存的Redis原文逐字节相同；两条命令/reply的body、SHA、entry、关联与当前PG一致，结果仍failed，不改快照/业务状态。

| 项目 | 持仓SDK3 / ticket1 | 资金SDK4 / ticket2 |
| --- | --- | --- |
| 原始state | timeout | submit_failed |
| 原始started_at，北京时间 | 17:58:38.509 | 17:59:07.123 |
| 原始completed_at，北京时间 | 17:58:53.680 | 17:59:07.136 |
| 耗时 | 15171ms | 13ms |
| submit_return_code | 0 | -2 |
| 行 / last_seen / callback_error | 0 / false / null | 0 / false / null |
| 原生请求结构体审计 | 本批没有 | ReqQryTradingAccount，BizType=31，BrokerID=1022、InvestorID=600102001；AccountID/CurrencyID为空 |
| 本地ACK审计 | sequence412421，17:58:53.731 | sequence412435，17:59:07.186 |

两条command_received < query_result < command_output_published < command_ack_state的顺序与原command_key/entry/group一一对应，各自acked=true。旧失败reply的entry/摘要见第21节，本次无新reply或重新发查询。两条原文再次通过共享v1/v2 schema及语义校验；没有为此次失败放宽解析规则。

本批已证明的是**OC记录持仓超时及资金SDK同步失败**，并非柜台无持仓/资金、市场拒单或BizType响应异常。资金有调用前BizType=31证据，但没有资金响应；不能沿用东吴响应00的结论。两次SDK started_at相隔28.614秒，不支持把这两次本身说成每秒密集查询；所有其他内部请求/SDK在途状态仍需OC代码与审计核对。

材料的`verify_evidence.py`会从OC机上的gzip源重新生成并覆盖交付文件，因此Relay没有直接运行它或修改材料。源gzip未在本机提供；原stdout同步提交时刻只见于汇总，不冒称独立验证原日志。持仓请求结构体、逐条被过滤/迟到的原回调也未包含。核验报告`.runtime/feitai-test/r11-query-evidence-20261125T102226Z.json`保留上述边界；PG的native_audit_verified=false不因一份有缺口摘录而被直接改true。

### 新发生的容量阻断

18:22:53只读检查发现新`journal_callback_limit`；沿保留Stream向前核对同一session `ctpproc-8c516a438e3d8984f97f5e1136d88ecf`全部hb-1至hb-1394，17:57:04.204至18:23:55.920，最大消息时刻间隔1879ms。首次报告锁存的是hb-385，18:06:56.575；前一hb-384在18:06:56.061仍query ready、broker_ready=true。两条原文均为callbacks99995/100000、remaining5、file_bytes493961216/536870912、exhausted=false；新原因明确后broker_ready与全部accepting变false，transport_recovery_clear=false。后续诊断心跳持续，不是进程已恢复执行。

这是查询失败后约8分钟的新观察，不拿它替代前述查询根因。剩5条却不能接受下一批可能符合批次限额，但材料没有失败批次条数；不猜128条、不补剩余0、不误称SQLite FULL或物理磁盘已满。OC应核对是否仍按累计历史回调计数限制未交付额度，以及已XADD确认凭证的计数归属；不再扩容，不清未确认责任。

新心跳原文及只读PG复核在`.runtime/feitai-test/r11-live-20261125T102356Z/`，originals SHA256=`0ae62756f3f1c2251c52fe10de1ce3e17e4cc314761c016c8583675829308214`；来源run_id/epoch不变，仍4查询/4失败/0交易、查询PEL=0。DLQ Redis36208条、尾位点`1795601216293-0`，PG仍11728条，差额24480条尚未收齐，owner/cursor没有变动，不声称已全部落库。新心跳仅本地留证，未推进PG心跳位点。

### 双方下一项

OC并行检查查询SPI/请求关联与本地超时后SDK在途状态，以及上述累计回调限额；现有记录不足的位置只补最小诊断，不扩协议或新建恢复/存储系统，不自动重查或反复重启。无法从现有记录恢复的历史回调，不要求补造过去审计。Relay继续本地DLQ续收/分类能力，接收积压不反向变成OC等待PG确认。保持失败结果、无新命令，待代码定位后再安排固定修正和必要的真实复测，不直接用旧命令获取新采样。

## 23. r11额度修正与查询诊断离线复核

2026-11-25，Asia/Shanghai。接收`reference/oc_ctp_r11_callback_query_fix_20261125/`，7项SHA256全部通过；`summary.json`摘要为`4b85a92368caa097f1d89fca08b89595a66811eed8f54b5ba3398411d6adda72`。本轮未访问业务Redis/PG或柜台，不把第22节的运行观测写成新鲜状态。

### 材料证明范围

OC基线为`9ca0d5acb93753ad37c0958ad891aadeeb8aa470`，修正仍是未提交工作树；主程序编译通过来自OC汇总。所交6份日志覆盖25个不同CTest：组件9、满额/保留2、原生驱动6、运行层8，另重复验证2项完整回放和1项额度详情。不把重复次数计成新测试；本批没有全项目、sanitizer或线上结果。Relay核验清单与日志，没有独立运行OC的C++测试，也没有取得本次修正源码或完整编码心跳。

| 变化 | 本轮结论与限制 |
| --- | --- |
| 回调计数 | OC代码定位旧`callbackCount`按全部行计数，缩减凭证仍占额度；新启动/提交/观测统一排除严格有效凭证。不删除凭证，不提高100000/512MiB，不等待Relay落库 |
| 计数语义 | `callbacks.used`为计费行数，可能下降；未缩减正文及audit_only仍占额度，因此不是精确未交付条数。凭证仍占数据库空间，不能据此承诺无限容量 |
| 摄取顺序 | OC确认旧正常路径先移出队列再retain，保存失败后不能声称原批次仍在队列；新正常/关联/收尾路径均先保存后移除。未落盘内存仍不抵御强杀，不证明过去哪条已丢或历史回放完整 |
| 越界取证 | 合成日志明确99995未确认行加6或16均整批拒绝，另加5到上限；100005条有效凭证不占回调额度。不是现场失败批次，旧现场剩5不能推断实际输入为16或128 |
| 查询诊断 | 新持仓命名字段审计、SPI入口/锁后/等待、请求匹配/身份失败/迟到原因，以及最多32项QueryBook观察。观察代次来自当前驱动，不冒充原生回调携带；局部超时不代表SDK已取消请求 |
| 查询根因 | 未确认现场timeout/-2原因。诊断不能倒填旧日志，不补错误0，不重查、不延长15秒、不新增业务准入 |

### Relay兼容与下一轮

现有协议与解析无需改动，仅补计数语义注释和合成兼容回归：128降至16时保留原字节、文件预警和待关联事实；剩5、降至16/0都不能解除`journal_callback_limit`锁存；低回调占用不解除独立文件耗尽；矛盾ready及陈旧心跳仍拒绝。测试是Relay自建输入，不冒称OC新运行输出或其存储算法已由Relay验收。

Relay本轮`go test ./internal/futures ./cmd/relay-ctp-inspect ./cmd/relay-ctp-worker ./cmd/relay-ctp-replies ./cmd/relay-ctp-query -count=1`通过；StorageReview、常驻阻断及延期回调的定向`-race`回归通过。未运行新的PG集成或真实Redis/柜台验收，也未部署Relay运行程序。

给OC的下一项为固定提交及正常升级包，不再重复原则讨论、索取同批旧审计或新建恢复工具。原目录升级保留身份、来源/epoch、journal、未交付正文及结算记录；旧r11可能因累计行数超限拒绝新状态，不能仅凭格式相同许诺二进制回滚。部署/启动由用户安排，本轮不执行。

新版本实际运行后，Relay先核对新会话与查询就绪，只发一笔新持仓查询；完整成功后再单独发资金查询。首笔失败则停止追加命令，按新请求/SPI/匹配/末页及reply/ACK证据定位，不沿用旧命令、不自动补发。结算及报撤不随这轮复测开放，不等DLQ全量经济关联才查询。具体执行单在[职责清单顶部](OC_RELAY_RESPONSIBILITY_SIMPLIFICATION_20261118.md#11月25日r11修正复核固定版本后直接复测)。

第22节的24480条DLQ收件差额仍属Relay后续工作，本轮没有推进位点或修改处理状态，不以此要求OC保留已交付正文或增加收件确认。保留旧失败与历史完整性未知；修正说明不能替代真实柜台查询成功或飞泰报撤验收。

## 24. r12固定发布与新会话原生回调故障

2026-11-26 11:20:32 UTC（北京时间19:20:32）现场核对。主服务保持生产，API PID1104025、worker PID1103954及3户交易配置未变；独立TEST reply/event接收器PID1695069仍使用原绑定。没有新柜台命令、结算、报撤或进程启停。

### 发布材料与实际版本边界

`reference/oc_ctp_feitai_r12_release_20261125/`全部9项摘要通过，固定提交`84dadbd115f3859b47544debf4fc6ea42b6d015e`。包摘要`bd23d31ba567f7197b86390eaf2ec13e199ec9a56143e677cb355f27c6e493a9`，安装后预期程序摘要`505b862fdeb5a17dce6d404c86a29cb377aad233fe608ef5892bc5c74076f1c1`。两者来自OC发布记录，Relay没有接收二进制或读取宿主机exe；不冒称已独立验证运行版本。

OC本次日志记录固定版本9项关键CTest通过（16.83秒）、43项安装单测通过，以及解包摘要、动态库与help检查。上一轮25项实现回归未全部重跑，没有全项目/sanitizer/现场成功声明。代码包保留原配置/SDK/state/结算记录，无新wire，Relay既有解析兼容；不再把这份交付列为未提交工作树或要求重复打包。文件中的未部署指OC打包当时未远程操作，不能据此否认已出现的新会话，也不能凭其断言当前exe就是r12。

### 新会话真实时序

固定路由`test / ctp_1022 / 600102001`的run_id、epoch与之前一致。新session=`ctpproc-5d8c23148cb572b00b1200e8af75c0a9`，从hb-1到hb-799的原文连续编号已逐条核验；下列时间均北京时间。

| 观察 | 心跳原值 |
| --- | --- |
| 会话首条 | 11-25 22:52:55.438，hb-1，尚未登录，代次/交易日未知；callbacks63787、file_bytes317534208 |
| 首次故障前一条 | 11-25 23:16:12.421，hb-798，broker_ready/query=true，settlement=false，blocking=0，callbacks63451 |
| 首次报告故障 | 11-25 23:16:19.513，hb-799，entry1795619779705-0；assessment_native_callback_failure/recovery_blocked，broker/query/trade/cancel全false，transport_recovery_clear=false |
| 故障容量与责任 | callbacks67532/100000，file_bytes429821952/536870912，均exhausted=false；pending37842、deferred33745、blocking4097；query_commands_received=0 |
| 本轮最新 | 11-26 19:20:30.720，hb-72328，同一故障及计数，代次1、TradingDay仍20261125；不是11月26日新登录证明 |

首799条最大消息时刻间隔7092ms，正是hb-798到799；近期尾部256条覆盖11-26 19:16:13.173至19:20:30.720，最大间隔1014ms。中间全部心跳未在本轮逐条采集，不将两段样本说成整日时延验收。诊断持续不等于恢复成功。

这是该新会话的原生回调故障，**没有证据将其定性为r11 journal_callback_limit、SQLite FULL或旧查询超时**。4097是分类计数，不能仅凭它猜4096队列溢出/背压超时，更不是4097笔交易。实际部署指纹、底层native failure reason/stage及调度耗时已请OC核对现有审计，不要求重启、重新结算或重查取证。

### 接收责任与下一项

Redis累计旧4查询/4失败reply与PG原文和摘要逐条一致，命令交易流0条、event不存在，两命令组pending=0、lag=0；不存在本轮新查询。reply仍4428字节、owner=`2e158f4d6681a5c0b8139c001120de09dbaab650ed270eeb792567bde965e754`、cursor=`1795600747165-0`。本轮以只读事务核对，不改快照、结果或owner。

DLQ现82496条，尾entry=`1795619773120-0`，最后采样3条原文保留；其中混有旧会话采集记录，不能全当新会话新交易。PG仍11728条/61739669字节，owner=`ec01d94f822e690c7329494d494468063a3ddfe48b32ace5b070233d25d2cca0`、cursor=`1795560630546-0`。**差70768条尚未收齐**，不称全量落库或把pending伪造为delivered；续收/分类是Relay后续工作，不是OC等待下游确认的理由。hb/reply/dlq三个现有PG位点的body和SHA均与Redis对应entry一致；新心跳仅本地取证，不宣称推进PG心跳位点。

完整成功报告在`.runtime/feitai-test/r12-readonly-20261126T112029Z/`，originals SHA256=`209bb899b6b8b17b0c36613c9eac23063de0e3124d81cfccef65da7e7d4045f6`。此前只读工具首次因结果集未关闭时嵌套PG读取报conn busy，事务回滚；已改关联读取，失败留存不作为柜台或验收结果。原始材料、取证和受限配置不入Git。

Relay补“容量未满但原生回调故障”的合成回归，保持原原因/分类、不误标耗尽或恢复查询；不改运行协议。`go test ./internal/futures ./cmd/relay-ctp-inspect ./cmd/relay-ctp-worker ./cmd/relay-ctp-replies -count=1`及StorageReview/常驻阻断定向`-race`通过，未部署程序或重新执行隔离PG集成。OC当前直接下一项见[职责清单顶部](OC_RELAY_RESPONSIBILITY_SIMPLIFICATION_20261118.md#11月26日r12交接先定位新会话原生回调首错)。取得首错并恢复实际查询能力后，再接一笔新持仓查询；当前不发查询，更不绕过关闭态报撤。

## 25. r13新会话与单笔持仓复测

2026-11-26，Asia/Shanghai。`reference/oc_ctp_r12_first_error_20261126/`全部15项SHA256通过；目录名包含r12，因为它同时交付旧首错和r13修正。以下明确区分OC报告、离线输出和Relay真实Redis/PG核验，不接收二进制。

### 旧首错与固定修正

OC基于宿主机导出报告：r12于11-25 23:16:12.822554出现`native_trade_order_capacity`，stage=order_cache、cached_orders=10000、queued4081/4096、sequence50001；23:16:19.510审计记录同原因，与Relay第24节首个故障心跳23:16:19.513相邻吻合。该原宿主机导出未在Relay本机提供，不能冒称独立验证完整审计链；所交`before-fix.log`是离线复现而非现场原日志。既有r11 timeout/-2原因仍未证明，不用这个后发缓存故障倒推。

r13固定提交`c62af70926b1a89b385edefb4e280152e136d409`，程序SHA256=`75dd9a4ab8fddacdb20b7318bf8f7358b89c2d15e46522db05302f49cc3ca0b2`，包SHA256=`109c7f97c419182c76a9a9ef726808df684a342d6453c15f35e035cc1747bf2e`。用户/OC本轮确认宿主机PID2025265、运行程序摘要一致；Relay未读取宿主机exe，不能以Redis心跳代替二进制证明。材料中“未部署”是打包当时状态，已被本次用户反馈更新。

OC将全历史累计的撤单查找副本改为10000项近期原生更新缓存，不删除原回调、扩大接收队列或预算。缓存未命中不能借已知过时working快照绕过终态；明确未dispatch的缺失/终态目标沿现有command_admission失败，不能冒充柜台拒撤或cancelled。保留执行未知及身份冲突保护，XADD确认即交付终点。20项定向CTest/2项非PIE sanitizer通过来自OC实际日志，43项安装测试已含在20项中；Relay没有独立执行OC测试、全量测试或线上恢复验收。

离线`cancel-rejection-example.json`原字节复制到`testdata/fixtures/oc_ctp_cancel_cache_miss_20261126.json`，SHA256=`5d5cbb6c51f3e96e8c672c3ac1b91a2eec7fc57f40afc052d4984ae1303ed5e7`。使用虚构账户/路由，不投业务Stream；匹配的父命令由Relay测试构造，不冒称OC交付。回归验证失败/重复原文、空SDK请求/返回、sdk_calls=0，以及错会话/代次/交易日/订单/撤单/请求关联、矛盾SDK证据和同ID异正文拒绝；结果不会生成订单终态或自动重试。现有解析兼容，无新增schema/运行协议。

### 本次在线结果

固定`test / ctp_1022 / 600102001`来源、run_id=`b7a136be84772c8de07bd7fdad5ba8f7e6a3ba08`、epoch=`feitai-test-12a8e30174034e609f08a1781939557c`未变。新session=`ctpproc-702f710ebb53c39bf378db95234eacc7`，连接代次1、柜台TradingDay20261126；从20:21:48.792首条至20:27:57.404第223条，编号连续、消息时刻最大间隔2044ms，全部无runtime_blocked_reason。最新登录/查询ready、transport_recovery_clear=true、blocking0；pending/deferred38872是未关联原文责任，不能当作38872笔新交易。callbacks72869/100000、文件429662208/536870912预警但未满。结算及报撤关闭，未将“settlement_not_confirmed”解释为不能只读查询。

Relay按约定只发一笔新持仓查询，未重用旧message/幂等身份：

| 项目 | 真实值 |
| --- | --- |
| message_id / PG command_id | `relay-feitai-r13-20261126-1795695878276624986` / 5 |
| command entry / body SHA | `1795695878951-0` / `3ed7de48b74dd605bc9b66b0a58d496797a70d02617905b429204ecc601f61aa` |
| reply entry / 采集时刻 | `1795695894406-0` / 20:24:54.389 |
| ticket / SDK请求 / 同步返回 | 1 / 3 / 0 |
| reply | failed / QUERY_FAILED / query_not_complete_success |
| 证据 | raw_completed=false、snapshot_applied=false、callback_error_id=null，未提供成功末页/items |

发布至失败约15.4秒是Relay可见运输时间，不冒充原SDK精确超时或柜台未响应证明。查询PEL=0、lag=0，失败后同进程仍登录/查询ready；没有自动重查、继续发资金、确认结算或报撤。累计5命令/5失败原文及SHA与PG逐条一致，交易流0、event不存在。PG结果response_validated=true、native_audit_verified=false、retry_safe=false、无快照；本次原始SDK诊断及持久ACK尚待OC核对。

独立TEST worker原PID1695069先沿原位点收下失败原文，但旧session结果投影报告foreign_publication_target，未误应用。20:26:10正常停止该接收器，使用同一版本程序、新会话目标及原持久服务绑定重启为PID2414842；20:26:11完成已收原文的失败解析，无查询重发。reply owner正常接管为`4aa376fea74e8fdbc1ef47609bf1b2f4d791574803efa645d3c8e0d556f6ec36`，cursor不回退，仍`1795695894406-0`，5532字节/5条、delivered5。这里delivered表示失败报文已交结果处理，不是柜台查询成功。生产API1104025/worker1103954、3户权限均未动，OC未由Relay启停。

20:27:58只读观察DLQ94641条、PG11728条，差82913条未收齐，原PG cursor=`1795560630546-0`/owner未变。取证保存新会话全223条心跳、5条命令/5条reply及DLQ尾3条；新心跳未推进PG历史hb位点，不宣称所有输出均落库。报告位于`.runtime/feitai-test/r13-readonly-20261126T122758.468557129Z/`，originals SHA256=`3a9a960336d31a0305285a1cbc091d208688dd84ae0c5026d8fe28548cba8b14`。本地原文、配置及查询命令不入Git。

### 当前下一项

OC只查本次message/ticket/SDK3的请求字段、SPI入口/锁后/匹配或迟到原因、真实行/末页及发布/ACK，不重启、重查或补旧审计。资料已能证明r13本轮未重现旧缓存阻断，但**不能证明持仓查询成功、历史回放完整或飞泰交易验收通过**。Relay继续独立DLQ续收/分类，不把接收积压变为OC等待PG确认。给OC的简短执行单见[职责清单顶部](OC_RELAY_RESPONSIBILITY_SIMPLIFICATION_20261118.md#11月26日r13现场只定位本次持仓查询)。

Relay本轮五包`go test ./internal/futures ./cmd/relay-ctp-inspect ./cmd/relay-ctp-worker ./cmd/relay-ctp-replies ./cmd/relay-ctp-query -count=1`通过；新拒撤原body及既有交易回执/StorageReview定向`-race`通过。没有改运行代码、生产部署或迁移；仅TEST接收目标重载与上述一笔只读发布。

## 26. r13查询结果与诊断盲区复核

2026-11-26 20:36，北京时间。`reference/oc_ctp_r13_query_20261126/`本次只有交接和`review.json`，两项SHA256通过；review摘要为`c31e2264cf5a2e497f9980db888acd6884fc0a5f9737d34fb7879041e0eadf2f`。源`r13-query-evidence-GdUm9D.txt.gz`未附，不能把汇总中的verified字段当作Relay已经取得原始audit/SQLite进行独立链校验。OC报告源摘要`7191bed1560a8cad24b367d638d46d94f6340bff86a7566d9f553372718679cd`，4条审计摘要、2处相邻链接、2条SQLite摘要核对通过；无需为重复本轮结论再索取旧整包。

### 已确认与未确认

| 项目 | 本轮结论 / 验证方 |
| --- | --- |
| 命令身份 | 沿第25节唯一持仓查询message、command entry及session，未新增命令；Relay原文核对 |
| 请求字段 | ReqQryInvestorPosition，BrokerID1022/InvestorID600102001；InstrumentID/ExchangeID/InvestUnitID全零，未设置筛选；OC源导出报告 |
| 调用及结果 | 调用前20:24:39.064、返回0为20:24:39.069；原结果20:24:39.059至20:24:54.374、timeout15315ms、无行/末页/回调错误；OC报告，时间差已复算 |
| 失败reply | entry1795695894406-0，1104字节，SHA256=`c409dc5df7e2456a7770cdd62e5bd9ac5a3193ad5223439929b95ab473abf958`；与Relay原始收件及只读PG逐字节一致 |
| 发布与ACK | OC报告一个dispatch、outbox=true、发布entry及delivery.acked=true，审计与SQLite相符；与Relay此前命令PEL=0/原reply对应，不是Relay读取了宿主机SQLite |
| 根因 | 仍未知。诊断筛选截至20:28:10只有submit/request/return，不能证明SPI未进入或柜台未响应；SDK请求超时后是否仍在途未知 |

Reply中的action、origin、session/代次/交易日、ticket、SDK请求/同步返回、失败码、raw_completed和snapshot_applied与新review逐项一致；此前私有取证原文与PG也一致。PG command5继续failed/query_not_complete_success、response_validated=true、native_audit_verified=false、retry_safe=false，无持仓快照或订单状态变化。本轮仅只读查询PG，不更改这些标记；失败/发布/ACK交接已收口，不能据此恢复成成功。

OC源码核对发现：`OnRspQryInvestorPosition`虽在函数入口取entered_at，实际`[CTP query callback]`日志却在取得`m_session_mutex`并执行`QueryBook::row`之后。因此“没有callback日志”与“没有进入SPI”并不等价；也没有证据直接判定锁竞争就是根因。现有错请求/错代次/late分支是否走过不能猜填，不能倒填历史日志。

### 下一项与现场边界

OC仅补锁前轻量入口与锁后等待/匹配的可关联诊断，避免诊断依赖原锁或同步外部I/O；复用现有测试证明锁竞争、正常末页和超时后迟到分离。保留实际身份与空值、不延时、不扩容、不自动重发。可并行用上述已有账户/接口/请求号/时间向飞泰核查服务端接收和响应，不新增查询来取证；本轮并未联系券商。具体清单见[职责清单顶部](OC_RELAY_RESPONSIBILITY_SIMPLIFICATION_20261118.md#11月26日r13查询复核补锁前诊断不重查旧请求)，无需再次原则回签。

20:35:24.243只读核验：同702f会话最新hb-518，produced_at20:35:23.961，代次1/TradingDay20261126，broker/query=true、recovery_clear=true、runtime_blocked_reason为空、blocking0、结算/报撤false；callbacks63429/100000，文件429662208/536870912，未满。两组pending/lag=0，累计5查询/0交易，未再发送资金或持仓。该次完整心跳与组信息留在`.runtime/feitai-test/heartbeat-inspection-20261126T123524.263225291Z.json`；没有推进PG hb/DLQ位点，也没有重新测量第25节DLQ总数/差额，不把旧数称为本轮现值。

生产API1104025、worker1103954及3户权限保持；独立TEST接收器未重载。仅文档协调更新，没有新运行代码/协议、部署、迁移或柜台操作。既有查询审查Python测试13项通过、1项历史私有材料测试因未指定输入而跳过；Go查询失败/页矛盾/终端显示定向回归通过。材料原文继续忽略、不入Git。

## 27. 9ab77a0诊断版交付与单笔持仓复测

2026-11-26，Asia/Shanghai。本节接续第26节；收到用户明确授权后只发一笔新持仓查询，失败停止追加。主服务保持生产，未重启OC、确认结算、报撤、清状态或切环境。

### 交付核验

`reference/oc_ctp_9ab77a0_release_20261126/`外层9项SHA256通过，`implementation_review/`内层5项也通过，两份清单包含重叠文件，不称14份独立材料。源码`9ab77a0369fa400ab2474aaac7297d7e726ead0f`；包SHA256=`db7d524ccc2ff82abaf7990032a1b648791192c1416675dffc4fc8622315b8ad`，预期运行程序SHA256=`a7083e76dc899363481877443f7db57b2e7067d987c3eeb36d9baa52d15dc84c`。SDK不变。用户/OC确认运行摘要一致；Relay核验发布记录及真实Redis，不冒称已读取宿主机exe。

交付记录包括构建/help/动态依赖检查、解包5项摘要、43项安装单测、14项定向CTest（3.31秒）和2项非PIE sanitizer（0.48秒）。这是OC提供的实际离线日志，Relay未重跑C++或验收物理故障。离线配对样例是锁前代次null、锁后代次1、同ingress_sequence=1、lock_wait_us=30206，不是飞泰真实SPI回包。

此前待明确的计时口径已收口：lock_wait_us从锁前glog调用返回之后开始，到取得会话锁为止，**不包含锁前日志I/O耗时**。同步glog仍可能阻塞/丢诊断；固定六槽采样不改变业务行处理，诊断序号不是业务ID。版本增加观测不等于已修复timeout；无入口记录不能单独证明SDK未回调。发布记录中的未部署是打包时状态，后被用户运行反馈更新。

### 新会话与实际发送

来源`feitai-test-redis-20261123`、run_id=`b7a136be84772c8de07bd7fdad5ba8f7e6a3ba08`、epoch=`feitai-test-12a8e30174034e609f08a1781939557c`及固定账户路由未变。新session=`ctpproc-2f6b2f19a65cfe5a69fbd047d266843c`，真实代次1、TradingDay20261126。新会话首条21:02:21.378尚未登录、日期/代次未知；至21:11:02.486第415条连续，最大消息时刻间隔1810ms，全部无运行锁存。最新broker/query/recovery_clear=true、blocking0；pending/deferred13不是13笔新交易。callbacks56737/100000、file_bytes430047232/536870912，预警但未满；结算和报撤始终关闭。

21:06:13正常停止独立TEST旧接收器PID2414842，沿原持久服务/来源/位点、使用既有程序重载新会话解析目标，21:06:14接收器PID2468210接管；不是OC重启或生产部署。原5笔查询归属及结果保留。

21:06:21新持仓命令6已登记，但发布前检查失败。独立PG核对无`futures_test_query_publications`记录，Redis仍5查询/0交易且该message未出现；源码先持久attempt、后XADD，未进入append。初次检查没有细分失败记录，不猜测网络或柜台原因。21:10只读来源/组/心跳检查通过后，显式发布**同一已登记但未发送的命令**，保持原message/幂等/body；登记返回replayed仅表示已有登记，publication.replayed=false，实际首次发布。没有删除登记、换ID、放宽检查或重试执行未知。

| 项目 | 实际值 |
| --- | --- |
| message_id / PG command_id | `relay-feitai-9ab77a0-20261126-1795698381955009558` / 6 |
| 命令 entry / body SHA | `1795698616802-0` / `3f0a909fffc53c15dd22b99b6de90731356e59c9089292153b9ce9bcf2363937` |
| reply entry / produced_at | `1795698632081-0` / 21:10:32.066 |
| ticket / SDK request_id / 同步返回 | 1 / 3 / 0 |
| 结果 | failed / QUERY_FAILED / query_not_complete_success |
| 完成证据 | raw_completed=false、snapshot_applied=false、callback_error_id=null，无成功items/末页 |
| reply原文 | 1120字节，SHA256=`2fec7540818d400bd42887f784b9a9b5ebfb932f84c01d10d240b56db16af9fd` |

发布至reply约15.3秒是Relay可见运输间隔，不冒充SDK精确timeout或“柜台未响应”的证明。失败已落PG，response_validated=true、native_audit_verified=false、retry_safe=false，无快照/订单状态变化；查询PEL=0、lag=0，OC同进程继续查询ready。按用户授权停止，**没有继续资金查询、结算或报撤**。本次锁前/锁后及持久ACK已请OC按现有SDK3核对，不重启或重新采样；不能用同步0或PEL=0替代成功回包与本地持久ACK。

### 原文与收件边界

累计6查询/6失败reply的原字节及SHA与PG逐条一致，交易流0、event不存在。reply新owner=`107a50c3226b611a95e0750563a0246158211b70eb2f3e3e497460da83e2d4a5`，cursor=`1795698632081-0`，6条/6652字节、delivered6；delivered指失败结果已交处理，不是查询成功。

本次只读取证目录`.runtime/feitai-test/diagnostic-readonly-20261126T131103.225733066Z/`保留415条新心跳、6命令/6回复及DLQ尾3条；originals SHA256=`3c27ba08b41f2fbdad6db63fed3e1e244b6e5654875b0d225d14e189aec0bdf0`。Redis与PG并非跨系统原子快照，计数是采集时观测。新心跳仅本地证据，没有假称推进历史PG hb位点。

此时DLQ Redis224424条，PG仍11728条/61739669字节、cursor1795560630546-0，差212696条尚未收齐；已有PG pending不伪造为delivered。此项为Relay续收/隔离分类及容量处理待办，不是OC等待下游确认的理由；不能因本次查询reply已落库就宣称所有输出已收齐，也不通过提高预算、删原文或清pending掩盖积压。

生产API1104025、worker1103954及3户交易配置经status复核正常、未动。本轮无运行协议/源码修改或业务迁移；`go test ./internal/futures ./cmd/relay-ctp-worker ./cmd/relay-ctp-query ./cmd/relay-ctp-replies -count=1`通过。临时只读门禁诊断只使用现有检查、无XADD，结束后已移除，不把私有测试/证据/配置加入Git。当前可转OC的最小下一项见[职责清单顶部](OC_RELAY_RESPONSIBILITY_SIMPLIFICATION_20261118.md#11月26日诊断版已复测只核对本次sdk3)。
