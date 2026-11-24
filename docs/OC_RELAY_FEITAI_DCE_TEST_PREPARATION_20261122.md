# 飞泰 DCE 程序化测试接线与分工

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
