# Relay 架构与当前实现

核对基线：2026-12-14，Git `998a198`。下文描述源码和设计边界，不证明各进程已同版上线。部署事实见[运行记录](RUNTIME_PROCESSES.md)，优先级见[路线图](ROADMAP.md)。旧版设计可用 `git show 998a198:docs/ARCHITECTURE.md` 追溯。

## 从入口看系统

```text
证券命令   策略 / 终端 / SDK -> API -> orderflow -> Redis -> OC -> 柜台
证券回报   OC -> Redis -> relay-worker -> PostgreSQL
页面更新   PostgreSQL NOTIFY -> API LISTEN -> SSE -> 客户端重读账本
盘后任务   cron -> Shell / Python jobs -> API / relayctl -> 绩效与核对记录
行情日历   Meridian -> internal/market -> API / 绩效计算

期货测试   /futures-test/ -> TEST API -> 期货命令登记 -> TEST Redis -> CTP OC
期货回报   CTP OC -> TEST Redis -> relay-ctp-worker -> TEST PostgreSQL
```

生产 API 和证券 worker 是两个进程。期货 TEST 是独立的数据、命令和权限域，不是给证券 API 增加一个环境参数。SDK 封装 HTTP 和 SSE，不直连 Redis 或柜台。业务时间统一为 `Asia/Shanghai`。

| 需要定位的问题 | 首先查看 | 不在这里做什么 |
| --- | --- | --- |
| 进程、路由、配置、页面 | [服务装配](../cmd/relay-docs/main.go)、[配置](../internal/config/)、[页面](../cmd/relay-docs/web/) | 不从当前工作区推断线上能力 |
| HTTP、权限、返回口径 | [api](../internal/api/)、[httpx](../internal/httpx/)、[credentials](../internal/credentials/) | 只读账户 GET 不发柜台查询；凭据与账本分开 |
| 证券订单和回报 | [trading](../internal/trading/)、[orderflow](../internal/orderflow/)、[redisstream](../internal/redisstream/) | 不把命令接受、委托终态和逐笔成交合成一个状态 |
| 持久化与通知 | [ledger](../internal/ledger/)、[worker](../internal/worker/)、[events](../internal/events/)、[迁移](MIGRATIONS.md) | 通知不替代持久账表，不靠重复通知重建历史 |
| CTP 事实、执行、收件 | [futures](../internal/futures/)、[常驻收件](../cmd/relay-ctp-worker/) | 不复用证券资金、可卖或成交身份规则 |
| 交易日任务和净值 | [Python jobs](../src/relay/jobs/)、[relayctl](../cmd/relayctl/)、[performance](../internal/performance/)、[market](../internal/market/) | Python 负责编排和质量报告，不另算一套正式净值 |
| 策略侧读取 | [历史持仓](../internal/ledger/position_baseline.go)、[当前账户基线](../internal/accountbaseline/)、[SDK](../sdk/python/relay_sdk/) | 独立查询、历史数量基线均不代替当前可执行资源证明 |

## 主站证券统一读取

P0-1 第一步，[已发布](RUNTIME_PROCESSES.md#12月21日统一证券读取发布)。原 `/trade`、SDK 和 Chronos 使用[相同读取合同](TRADING_API_SCHEMA.md#主站按户读取)。终端过渡地址、分组服务和主站共用账本读取清单，前者仍仅开放原有子集。每个账户只有一个数据源：查询失败不切地址，通知缺口只补读同户。终端页面根据服务器确认的选户结果生成读取地址，URL 参数不能替换绑定。

- [主站装配](../cmd/relay-docs/securities_reads.go)：生产 docs 模式可用 `RELAY_SECURITIES_READ_ACCOUNTS` 显式选择华鑫仿真账户，逗号分隔，保留前导零，不能有空项或重复项。默认空，首批仅启用普通日盘户。无需新进程、建表、迁移位点或改 worker。
- 复用已核对的终端 TEST 只读库、通知监听和本户收件器连接。现阶段依赖现有 `RELAY_TERMINAL_TEST_LEDGER_CONFIG`、`RELAY_TERMINAL_TEST_LEDGER_EVENTS=true` 及 `RELAY_TERMINAL_CONTROLS_CONFIG` 中的收件绑定；核验组、账户、网关、前缀及账本来源。只读服务不装配通用命令发布器。仅 `unified_orders` 显式启用且依赖核验通过时绑定[本户单笔报撤](TRADING_API_SCHEMA.md#统一证券单笔报撤)。暂停报单不停止账本读取。
- [标准路由](../internal/api/securities_portal.go)：配置冲突、缺收件或监听时整批不开启，记录 `securities_read_accounts_disabled`，原服务保留。启用后，依赖故障只影响该户状态和相应操作。收件来源无法核实时 readiness 返回 503；历史账本可读不能证明当日新鲜。现有生产无参请求仍只访问生产。
- 发布后先验无参目录和显式 TEST 目录、单户状态、同户分页/命令和 SSE，再交 Chronos 做只读复验。退回时移除选户配置、重启门户并刷新页面，核验原入口，保留账本、位点及未决。不调整调度、结算或策略授权。下一阶段将依赖绑定与终端操作授权分开装配，避免只读用户依赖人工发送配置。

### 普通仿真查询授权

[已部署](RUNTIME_PROCESSES.md#12月21日普通仿真主动查询发布)。主站仅在 `RELAY_SECURITIES_REFRESH_ACCOUNTS` 明确列出账户时绑定[单项查询](TRADING_API_SCHEMA.md#普通仿真显式查询)。默认空。首批只设 `00030484`，必须是读取名单子集，且有独立华鑫收件绑定、普通日盘快照来源和匹配的内网来源配置。空项、重复、未知、7×24 或绑定不一致会停用整批刷新，记录 `securities_refresh_accounts_disabled` 并单独装配原读取名单。

- 与原终端使用相同的内网来源边界，服务端客户端无需浏览器头；有浏览器来源时校验同源。查询、报单、撤单和设置按动作授权，不按调用方区分报撤。主站内同户单项与人工成对查询互斥，不锁暂停操作；跨进程依靠同一账户的 PostgreSQL 发布锁、命令历史比对及 Redis WATCH，仍由原 worker 续收。
- 只更换主站和显式选户配置，不改生产日任务包、收件器、OC 或数据库。先验目录、选户状态与其他账户隔离；获准后才在新鲜会话下验证单笔查询、终态和账本。回退先移除刷新名单并重启主站，保留原查询归档及未决项，不能改走终端补发。

## 账户路由预检

**12 月 21 日决策：[证券统一接入优先](ROADMAP.md#p0-1-证券实盘与仿真统一接入)。** 对外以实盘证券的标准 `/v1` 为唯一策略合同，实盘与仿真使用同一主站和 SDK。服务端根据明确的逻辑账户选择唯一配置、账本与收发通道；环境筛选只用于目录发现，不能覆盖路由。按户鉴权与风控不能由选户代替。旧实盘服务和分组处理器并存期间每户只有一个写入方，不因其中一个不可用就换入口。先对照读取与通知，再按授权交接写入；不得直接把仍禁发实盘命令的分组服务替换成现有主站。

终端的 `/terminal-ledger` 与 `/terminal-controls` 是过渡实现，不新增策略依赖。盘前盘后任务复用证据、估值及基线逻辑；内部按来源分组、分别保存原采集批次，策略只提交目标户身份，不负责拼装分组。仿真采集不自动加入生产绩效。以下仍按当前实现记录。

[统一账户路线图](ROADMAP.md#u-统一账户路由)的第一步是离线检查配置。当前服务仍使用单环境配置，期货 TEST 仍从自己的清单读取。以下命令只解析[合成示例](../config/account-routes.example.yaml)，不加载默认配置，不连接 Redis、PostgreSQL 或柜台：

```bash
go run ./cmd/relayctl account-routes-check -config config/account-routes.example.yaml
```

- 以唯一 `account_id` 查找账户。显式指定 `environment`（`production` 或 `test`）、`asset_class`（`securities` 或 `futures`）和 `redis_profile`。重名、作用域不符、未知字段、额外 YAML 文档均拒绝，不选默认账户。
- 每个连接配置指定 Redis URL 与独立的 PostgreSQL URL、`expected_name`。仅仿真库名以 `_test` 结尾。实盘和仿真不能共享同一 Redis 主机及端口，改变密码或 DB 编号不算隔离。离线检查不能证明 DNS 别名、代理后端、实际来源或可达性，运行时还要核验。
- Stream 前缀由环境、券商、网关生成，显式填写必须一致。实盘前缀用 `prod`，仿真用 `test`。解析到路由不代表有交易权限；停用户仍保留身份。绩效必须显式选择，当前仅允许启用的非模拟实盘证券账户。
- 输出只列账户路由及配置开关，不列连接地址和凭据。`offline_only=true` 不代表运行中账户状态。私有清单不入库，不能用它替换现行 `RELAY_CONFIG_PATH`。收发、凭据、账本和故障隔离通过 U2 验收后，才接入混合账户服务。

尚无分组清单时，可先离线比对两份旧证券配置，不必复制凭据。必须同时指定两个文件，不能混用 `-config`：

```bash
go run ./cmd/relayctl account-routes-check -production-config /path/to/live.yaml -test-config /path/to/paper.yaml
```

要求文件明确声明 `production/prod` 与 `test/test`。复用分组清单校验，包含停用账户重号、物理前缀、Redis 端点与数据库隔离。仅输出分组数量和旧开关，不打印账户、地址或凭据，不生成可启动清单。`legacy_embedded_sync` 和 `legacy_receipt_manifest` 不证明已有进程或收件位点；`legacy_trading_enabled` 仅统计原配置，不能继承为交易授权。成功时仍为 `cutover_authorized=false`。实际来源、资金账号映射与收件交接另行核对。

### 按账户组收件

U2a 复用 `relay-worker`。旧服务仍使用 `-config` 或 `RELAY_CONFIG_PATH`。新入口显式指定 `-account-routes FILE -profile NAME -health-addr 127.0.0.1:PORT`，不得同时指定 `-config`。每个证券组独立进程、回环端口、Redis 和数据库连接池；不读取旧服务默认账户，不创建命令发布器，不自动刷新查询。停用账户仍可收迟到回报。期货组不能交给证券 worker。

- 按组监听 `reply/event/hb/dlq`，沿用原账本写入锁及持久位点。已登记专用收件模式的流仍拒绝普通 worker 接管。读取位点出错不退回零；位点和历史归档都不存在才从现存流头开始。
- 校验物理键、类型、环境、券商、网关、账户及业务行归属。每条流每批回报的原文、业务投影及位点同事务提交，提交后通知。错投或写入失败时该组停止，保留上次提交的位点，不跳过异常消息。
- `/readyz` 返回 `environment` 和 `account_profile`。验证实际库名、取得流锁、读取位点并完成首轮 Redis 读取后才就绪。运行中读失败返回 503，仅重试本组连接；健康检查不能跨组替代。此状态不是柜台登录或交易授权。

目前仅[华鑫仿真独立收件](RUNTIME_PROCESSES.md#u4b-华鑫仿真独立收件)上线。其他组接入前须只读比对来源、位点与原生资金账号映射，确认原收件器交接，不并行接管旧流。此入口不替代 Chronos 专用收件证明。

### 按账户组发送

U2b 在 `relay-docs` 增加显式的 `-account-routes FILE -addr 127.0.0.1:PORT` 入口，不得同时传 `-config`。仅提供[证券目录、指定账户及任务报告 API](TRADING_API_SCHEMA.md#证券分组入口)，不加载全站配置、UI、定时任务、期货或业务聚合端点。只允许回环 IP 监听；这不是对外鉴权服务，不能直接反代开放。**开发版仅保留按户查询和受控管理，不发布报撤。** 此分组服务未上线，不能替代[主站单笔接口](TRADING_API_SCHEMA.md#统一证券单笔报撤)。

- 在同一清单内为各证券组指定独立的 `worker_health_addr`，与相应 worker 的 `-health-addr` 一致。分组创建账本连接池、命令发布器和凭据管理器；数据库每次连接核对实际库名。一个账户只能找到一个组，故障不换组；已归档数据读取不依赖 Redis 在线。
- 查询刷新前要求账户启用，且对应 worker 的环境和组名一致、数据库和 Redis 可用。即使输入清单带交易开关，分组 HTTP 服务也不继承；查询刷新与接口目录均按禁交易装配。合法选户的单笔、批量及撤单均返回 403。不通过另一入口补发结果未知的命令。
- 仅在证券组配置 `credential_admin_token_env: RELAY_<GROUP>_CREDENTIAL_ADMIN_TOKEN` 时启用该组凭据管理。各组令牌变量和值均须独立，不能退回全局令牌。加密材料沿用原有 prod/test 分环境配置。缺密钥或令牌不合格时该组管理不可用；实盘写入仍要求显式确认账户。密钥、令牌和真实清单不入库。

### 证券选户与任务

U3a 只改变账户发现和任务选户。分组目录无筛选只读实盘组，仿真需显式筛选。单户接口按唯一逻辑 ID 选路，目录筛选不改变路由或授权。

盘前、盘后采集及快照、日绩效和权威行情复算共用[选户检查](../src/relay/jobs/common.py)。只取启用的非模拟实盘证券账户，无须具备报单权限；分组绩效另需显式 `performance_enabled=true`。旧单环境列表没有绩效开关，沿用原启用范围。老 SDK 优先检查原始行；整份旧响应都无身份字段时，仅接受同服务 `/v1/status` 明确为 production。混用缺字段记录、重复逻辑号、没有合格账户或指定范围无法全部满足时，报错停止，不对部分账户先发查询。任务报告列出选户范围和实际 ID。

普通日盘仿真可单独启用[归档转快照及基线读取](TRADING_DAY_WORKFLOW.md#普通仿真按户快照)（[普通户已部署](RUNTIME_PROCESSES.md#12月21日普通仿真基线发布)）。同一任务选择器从专属收件配置取来源，摘要使用独立的 `securities.job.v1/test` 域，含收件配置名、Redis 库号及来源标识、预期账本库名、任务、账户及路由映射。门户只引入读取所需的身份，不接管收件，不向客户端开放分组任务写入。生产摘要不变。

U3c 的[任务预检与报告](TRADING_DAY_WORKFLOW.md#分组任务预检)限定一个生产证券组。服务端从组名、库名、Redis 来源标识、任务名及排序后的逻辑账户、券商、网关和原生映射计算摘要。内部标记 `job_runs.report_json.relay_job_scope` 不由请求指定。查询先按摘要过滤再排序限量，更新在 PostgreSQL 冲突分支核对摘要、任务名和日期。旧版无标记记录与分组记录分别读取，旧持仓基线不使用分组报告证明发布。沿用现有表，无迁移；旧程序不认识标记，不要与旧发布物共用真实账本试写。

[分组收盘原始采集](TRADING_DAY_WORKFLOW.md#分组收盘原始采集)按服务端账户映射读取同库原始回包，复用持仓基线的分页和资金证据检查。每笔快照保留任务范围、编号和两份查询来源，资金、持仓及各户结果统一提交；未使用后来更新的当前持仓填补缺页。旧基线拒绝带分组标记的快照，不能通过复用同名任务编号取得发布证明。

[分组收盘估值](TRADING_DAY_WORKFLOW.md#分组收盘估值与持仓基线)在事务外取指定交易日日线，事务内重新核对采集和写入收盘快照。采集和估值的任务摘要不同，但必须来自同一批账户映射。持仓基线按两份摘要、采集编号及原收件流核验，不回退旧报告或补录证明。

[分组盘前快照](TRADING_DAY_WORKFLOW.md#分组盘前快照)与收盘采集共用原回包及选户核验，分开限定业务时间。先按归档正持仓取上一交易日未复权收盘价，再在发布事务中重读同一批次证据，保留原资金与持仓观察值。旧日任务仍走原入口。

[分组绩效读取](TRADING_DAY_WORKFLOW.md#分组绩效读取)复用绩效选户和 worker 的持久绑定。API 与 CLI 各自在只读、可重复读事务中检查实际库名、账本标识、共享网关 reply 位点的组绑定和该条归档原文字节摘要。API 从同一事务读收盘快照、NAV 和对账。单户指纹包含库名、schema 和账本 epoch 的摘要，来源绑定（含该前缀下所有逻辑号与原生资金号映射）及所选账户、券商和网关；不含当前游标或 Redis run_id。它标识逻辑账本，不能区分完整克隆的同标识库，也不证明实时连续性、当日发布或写权限。

[成本与净值预演](TRADING_DAY_WORKFLOW.md#分组绩效预演)在同一只读事务中核对当日开盘报告与归档、完整收盘基线、估值列与原文，复用绩效引擎。经核验的空仓不再从相邻日补行。请求内按日期和证券共用已校验的 Meridian 未复权日线；外部行情与数据库不是原子快照，历史成本、出入金、人工核对等仍取当前账本，预演不锁定未来发布输入。

[分组绩效首次发布](TRADING_DAY_WORKFLOW.md#分组绩效发布)有独立写开关。每次 POST 在新的可重复读事务重验账本及归档，重算并核对预演摘要。在行情调用后核对已读快照、起算记录和所引用的三条任务，提交前核对 reply 位点；并发变化可能导致冲突。只写当日首版，不覆盖旧成本或不同结果。同日对账记录包含 `details.grouped_inputs`、预演摘要和实际落库成本行摘要，重交须同时匹配。分组入口尚无全站状态，没有迁移定时任务，不能直接将生产 cron 指向该入口。

### 证券单户运维与通知

U3b 只开放指定账户的[只读视图](TRADING_API_SCHEMA.md#证券分组入口)。启停历史按环境和逻辑 ID 从本组账本读取。账户停用，或已关闭交易的实盘账户最近生效记录为暂停时，不探测登录。记录本身不改变权限。

- 运维和就绪使用同一探针。读取心跳的 Redis 连接必须通过本组 worker 绑定验证。共享网关向前最多查 128 条，跳过已确认归属其他账户的记录。没有本户证据不判就绪；身份不符或时间无效时拒绝，不回退旧心跳。使用原产生时间判断陈旧，不以补投时间刷新。这里不调用全组运维快照、不修复位点、不返回全组积压。
- 每组单独 LISTEN，每次连接复核库名。只接收对应物理流、单一账户的账本通知，拒绝全局广播及跨户撤单明细。每户有独立 SSE 游标和回放缓冲。断开和恢复只通知该组客户端重新核对；游标跨账户、过期或服务器重启时要求重新读取账本。推送只是变动提示，不替代账本查询、柜台就绪或执行授权。

### 证券来源与续读

U2c 仅适用于新分组入口。离线解析不能证明运行绑定。启用前，运维须为每个证券 Redis 数据库独立分配稳定 `source_id`，并在该 DB 预置无过期时间的字符串 `relay:securities:source:v1`，值为 `prod:<source_id>` 或 `test:<source_id>`。这是部署标识，不是口令；应限制其写权限。服务不会创建、覆盖或修复此键。不要给现有服务直接添加或改写线上标识。

- 收件使用实际读取连接检查标识、主节点角色和 Redis `run_id`。验证通过的 `/readyz` 只附 `profile_proof` 摘要，不暴露地址和口令。发布连接须匹配该摘要，其中还绑定组名、环境、Redis DB、账本名、账户和物理流。凭据操作前及凭据存储新建连接时也核对。其他实例即使复制来源标识也不能冒用运行中的 worker。此检查不是对整库克隆或运维误配置的独立认证。
- 按物理流在原位点元数据中保存稳定绑定和最后一条 `body` 的 SHA256，随原文和投影一起提交。启动核对 PostgreSQL 归档；启动、读失败恢复及 Redis 实例变更时，核对 Redis 同一 ID 的原文。匹配则自动续读，无需人工传递新 `run_id`。旧位点无摘要、有归档无位点、原文缺失或不符时拒绝续读；不自动推断或重置。末条匹配不能证明中间从未删行。
- 华鑫证券可在账户上显式配置 `broker_account_id`（带引号的原生资金号）。路由及 API 只接受逻辑 `account_id`；业务行只允许该逻辑号或其精确映射，不按前缀猜测。同环境同券商下不能与另一个账户的逻辑号或原生号冲突。保留原文，账本和提交后的 PostgreSQL 通知使用逻辑账户。停用账户的迟到回报单独通知，不恢复其权限。

### 证券交接核对

U2d 的 `account-handoff-check` **会连接**指定组的新旧 Redis 与 PostgreSQL，只读核对，不启动收发服务。仅校验清单请用离线的 `account-routes-check`。

```bash
relayctl account-handoff-check -config /private/account-routes.yaml \
  -profile securities-paper -legacy-config /private/current-service.yaml
```

三项均须显式指定。先比对环境、逻辑账户和物理路由。共享网关不能遗漏停用账户；重新启用、扩大交易开关、在保留交易时更改旧报单时段均需单独处理。核对 Redis 主节点、DB、运行实例及持久来源标识；以只读可重复读事务核对 PostgreSQL 主库、schema、基线 epoch 和登记表保护。按账户核对归档中最近一笔已完成资金回报的末页及原生号；按 `reply/event/hb/dlq` 比对位点、末条归档、流尾 ID 和同 ID 唯一 `body` 的原字节摘要。

| JSON decision | 含义 |
| --- | --- |
| `blocked` | 非零退出。看全局、账户和流的 `problems`。包括仍有写者、专用收件器、登记后发布未决、来源或原文无法核实等。输入无效时仅返回错误，不生成报告 |
| `binding_required` | 退出 0。至少一条旧位点缺绑定摘要，其余检查通过；新 worker 仍拒绝直接续读，工具不会补写 |
| `binding_verified` | 退出 0。已有位点绑定匹配，未使用的流单列 `unused` |

报告的 `cutover_authorized` 始终为 false。不占写锁、不创建来源标识、不补发或改写命令。跨库和 Redis 的观察并非原子快照，末条吻合不能证明历史无缺口。登记后未发布数不涵盖旧未登记命令、柜台结果或消费组积压。真实交接须另行授权，在停写后重新核对。

在上述命令末尾加 `-verify-history` 可做更严格的**只读**核对（总时限 30 秒）。先停旧发送及收件入口，并让上游暂停追加。逐条比对两个命令流和四个输出流与 PG 归档的 ID、路由及原文字节摘要。要求 Redis 可提供完整历史计数、两个命令流各有消费组、所有组无 pending 和 lag 且已读至流尾。缺组、删行、裁剪、查询缺成功末页又无明确失败、未决发布、活动订单、执行未知或已受理批单缺少任一子单终态等均阻断。不会代 OC 消费或 ACK。历史过长导致超时也不能推定通过。

撤单首条受理回执可能带 `reconciliation_required=true`。严格核对只在两条证据同时满足时解除该项待核对：原撤单的成功事件明确不再要求核对，且同账户、同交易日目标委托已有撤成终态与对应原始订单事件。比对原命令关联、网关委托号、原生订单号和流水号。单有受理、仅有一侧事件、执行未知或身份不符仍阻断；不改写原回执、撤单尝试或订单。

通过时的 `review_sha256` 固定本次账本、来源、目标账户、消费组名称及历史观察，不能证明整库替换前的事实。只在[隔离演练](../cmd/relay-docs/profile_binding_test.go)调用绑定函数：先取得账户及整组网关四流的互斥锁，重做核对，按同一摘要给已有位点补绑定及末条摘要，复核来源与边界后一次提交。空流不造位点；重复操作不改计数或游标。提交结果未知应先重查，不删除记录。Redis 与 PG 之间不存在跨库锁，旧二进制或其他外部写入端仍须停用。

本版非分组入口在网关任一位点已有绑定时，拒绝该网关的旧收件、手工同步、专用收件注册及旧查询和报撤发布。分组 worker 仍核验同 ID 原文后才从原位点续收。普通组没有自动接管或写入绑定的 CLI 入口，绑定收件位点也不会启用交易。

### 华鑫 TEST 仅收件交接

独立清单的证券组设置 `test_receive_only: true`，仅允许 TEST 华鑫、不可交易账户、明确的来源标识和独立回环健康地址。不能生成分组 API、凭据管理、命令登记或发送配置。位点摘要与普通组分域，不能靠关闭开关沿用这些位点开始交易。

旧入口停写、备份账本、确认来源后，使用 `relayctl test-receipts-prepare -config FILE -profile NAME -legacy-config FILE` 只读预检。与普通交接的差异：

- 对齐 Redis 现存命令、回执和事件原文及末条位点，PG 早于各流首条的归档单独计数并纳入摘要，不宣称已经过 Redis 验证。中间缺行、发布未决、执行未知、命令组有积压等仍阻断。
- 原非终态委托可原样保留。仅允许携带能由原始批单和拒绝回执证明的 `BROKER_NOT_READY` 活跃错误，保留错误计数和内容，不把拒单解释为子单已终态。
- 无归档且无位点的完整心跳流允许继续追加。核验未裁剪、无删除及首条原文，报告 `read_from_head=true`；worker 从零逐条校验入库，绝不从尾部伪造位点。空 DLQ 不造记录。

仅在 `receipt_binding_required` 且获授权后，给同一命令追加 `-bind-digest <review_sha256>`。锁内重验后同事务追加已有位点的绑定、末条摘要和 `receive_only` 标识，不移动游标。启动前应只读复核 `receipt_binding_verified`；结果未知先核查，禁止改摘要盲重试。收件启动需要已绑定的回执位点；`cutover_authorized` 始终为 false。本命令不是运行时健康检查，也不接管旧发送器。

### 华鑫 TEST 查询边界

[独立工具](RUNTIME_PROCESSES.md#u4b-华鑫仿真显式查询)只支持已交接的单账户 TEST 收件组，不能从旧 YAML 或生产组获得发送资格。工具固定构造资金或持仓命令，既不复用会写入账户配置的常规刷新入口，也不向门户提供命令发布器。worker 仍仅收件，核对既有账户归属，不用回报默认值改写账户设置。持仓完整空页要求显式 `items: []`、`completed` 和 `chunk.is_last=true`，末页可独立触发原有 `positions.changed` 通知。

执行前核对来源和新版 worker 的运行证明、收件锁、回执和心跳原文、查询历史与唯一消费组。发送持有该户发布互斥锁，固定 Redis 连接，以 `WATCH` 复核来源、查询、回执和心跳，`EXEC` 只向既有 `cmd.query` 追加一条，不建流或重试。PG 只插入已返回 entry ID 的原命令。两端不是分布式事务：命令超时或归档失败需人工核对，Redis 有记录而 PG 缺失时后续预检拒绝继续。重复批次只读已归档结果，不触发新命令，也不证明当前会话可用。

[成对刷新](RUNTIME_PROCESSES.md#u4b-华鑫仿真成对刷新)只使用上述两个动作。只有本次调用发布且收齐资金回执，才允许同一 OC 会话继续持仓；发现已有命令时只核对。每次发布前，在原事务内取得与原文归档触发器相同的账户版本锁，并以 `FOR UPDATE NOWAIT` 复核版本行。若可重复读快照建立后账户已变化，冲突会在 `XADD` 前暴露；锁保留到命令归档提交或回滚，不持锁等待回包。这个保护仅解决同户版本竞争，不消除网络故障或提交失败的未知窗口。

### 证券发布交接

[迁移 000070](../migrations/postgres/000070_securities_publication_binding.up.sql) 仅增加数据库约束，不写入任何账户绑定。实盘登记实现目前只在隔离演练中启用；旧 YAML 不能借 `securities_command_registration` 开启实盘登记，分组入口仍不开放实盘报撤。来源核对通过、数据库存在绑定、交易授权是不同条件。

- **先停写再交接。** 本版旧入口在同一个 PG 事务中持有账户共享锁，复查接管记录、发送并归档。插入或撤回发布绑定须取得该账户排他锁，冲突直接失败。只读检查会报告 `publisher_busy`、`publisher_already_assigned` 或 `publisher_binding_mismatch`。旧二进制不遵循新锁，必须另行停用。锁不能证明 Redis 没有在途命令，也不保护跨库写入或数据库断连后的网络结果。
- **登记后单次发送。** 仅按逻辑账户、`prod` 物理命令流及该网关的稳定来源摘要精确匹配。实盘登记要求明确幂等键、报单及批量子单的网关单号或撤单号。先记录原文、再持久领取唯一发送资格；Redis 响应丢失或发布凭证与原文未共同提交时保留未知，不自动再发。已确认的同一请求返回原凭证，冲突意图拒绝。未登记的历史命令仍须独立核对。
- **回滚边界。** 尚无登记时可在停写核对后撤回未使用的绑定；有绑定时禁止数据库降级。首次登记后外键禁止删除绑定，即使从未发出或已经收到回包也不能退回旧入口。故障时应停止新发布、留存原账本并用兼容版本核对，不能删记录、换键重发或用旧程序绕过保护。

## 交易与收件

### 编号与幂等边界

以环境、broker、gateway 和账户确定归属。物理前缀为 `relay:{env}:v1:{broker_id}:{gateway_id}`，entry 使用单一 `body`，协议为 `relay.stream.v1`。不能仅凭流名对账，仍要核对账户、会话和消息归属。

| 身份 | 用途 |
| --- | --- |
| `client_order_id` / `idempotency_key` | 调用方跟踪 / 防重复执行。同键不同意图拒绝，同键同意图核对原结果；批量不能混用新单与部分重放 |
| `message_id` / `origin_message_id` | 关联命令与回包。撤单尝试还有自己的身份，拒撤不改变原单为已撤 |
| `gateway_order_id` | 在账户和交易日内定位订单；不与原生 `order_id`、交易所流号或 CTP OrderSysID 混用 |
| `fill_id` / `matched_at` | 识别逐笔成交及真实成交时刻。汇总行不替代逐笔；CTP v2 区分原生订单与方向，不按 TradeID 单独去重 |
| Stream entry ID | 物理收件位点，不是成交号。原文重复投递可能产生不同位点 |

1. **发出。** 证券 [SubmitOrder](../internal/orderflow/service.go) 校验路由和意图，先做幂等预检和订单草稿占位。常规交易路径发布后归档命令；[发送前登记](../internal/orderflow/command_registration.go) 目前仅对 TEST 提供配置入口。普通查询走 `publishAccountQuery`。草稿、发送登记、Redis 发布及回包不是一个事务。
2. **执行。** Relay 决定权限、时段、价格、数量、风险和结算。OC 做协议转换、原生身份保护、调用和结果投递。执行未知不换 ID 重报。OC 收到目标 Stream 的 XADD 成功响应和 entry ID 并持久保存后结束该条投递，不等待 Relay 确认。命令 ACK 由 OC 负责。
3. **续收。** 证券独立 worker 对 `reply/event/hb/dlq` 使用 XREAD、原文归档、业务合并与位点。常规路径见[同步循环](../internal/redisstream/ledger_sync_loop.go)；[持久收件模式](../internal/redisstream/ledger_receipt_loop.go) 仅供配置清单约束下的独立 TEST worker。不得让两个写入方同时管理同一路由。
4. **读结果。** accepted 不是成交或撤成。用订单和成交事件、匹配的查询事实核对；查询要查命令关联、结果类型、分页完整性和唯一成功末页。字段未知与查询不完整分别保留。DLQ 原文不是业务事件。
5. **通知。** 独立 worker 通过 PostgreSQL NOTIFY 通知 API，API 广播 SSE。Hub 回放有界，遇到 `relay.gap` 从账本重读；不要因通知缺失重发命令。见[事件桥](RUNTIME_PROCESSES.md#事件桥)。

### 期货不是另一套证券账户

[期货终端读模型](../internal/futures/terminal.go)与[报单](../internal/futures/order_execution.go)、[撤单](../internal/futures/cancel_execution.go)分开。命令登记、原文收件、查询组装、订单成交投影也分开。收件器处理历史输出不代表新会话就绪；重启要核验来源、epoch、原位点、新 session、连接代次、TradingDay 和分项能力。正常连续性通过后自动续接，不清状态，不让用户每日抄参数。

飞泰固定 TEST 路由支持人工限价；暂停新报单不等于禁撤或禁查。测评已通过，不再重复采样。正式 CTP 等账户与环境；首期 CFFEX 日盘，OC 每日按计划启停，固定状态续用。通用编码不硬编码交易所白名单，TEST 豁免不进入生产。详见[职责边界](OC_RELAY_RESPONSIBILITY_SIMPLIFICATION_20261118.md)、[每日启停](OC_RELAY_DAILY_LIFECYCLE_COORDINATION_20261121.md)及[飞泰记录](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md)。

## 日任务、净值和策略基线

| 阶段 | 事实来源与交付物 | 不能推断的结果 |
| --- | --- | --- |
| 盘前 | `pre_open_init` 依据交易日及账户配置刷新，生成 open | 进程存活不证明具备交易权限 |
| 盘后捕获 | `post_close_capture` 对照每笔查询的原命令、回包、末页和账本，生成 `broker_close` | 不把只更新了时间戳的旧行当完整查询 |
| 收盘结算 | `post_close_settlement` 使用 `broker_close` 及行情生成派生 close 和核对结果 | 不回写券商原始快照，不等同于 CTP 柜台结算确认 |
| 绩效发布 | [盘后脚本](../scripts/run-post-close-pipeline.sh) 选取配置、捕获、结算均满足的账户；`relayctl performance-rebuild` 计算成本和经济净值；`performance_daily` 对照试算和已发布版本 | 任务结束不证明每户已发布；provisional 不是最终清算 |
| 权威复算 | [performance_canonical](../src/relay/jobs/performance_canonical.py) 检查 Meridian 日线水位、按需重建并比对版本 | 行情就绪不解决成本、现金或清算证据缺失 |
| 策略读取 | [历史 close](CHRONOS_POSITION_BASELINE_RESPONSE_20261013.md) 证明指定日持仓；[当前账户基线](CHRONOS_CURRENT_ACCOUNT_BASELINE_RESPONSE_20261119.md) 还要求当下资源覆盖、分页身份和有效期 | 当前基线仍未完整发布；缺行不是零持仓，只读验证不等于执行授权 |

**资产与收益分开。** 账户经济资产、外部现金流、收益率分母、累计单位净值是四个量。例如收盘采集后确认的同日出金减少期末资产，日内分母不追溯扣减；次日按实际期初资产计算。以已含出金的券商基数计量时不再叠加。规则由 [performance](../internal/performance/service.go) 管理，API 负责展示发布版本，前端不得另算正式净值。

公式和质量条件见[绩效设计](PERFORMANCE_ANALYSIS_DESIGN.md)及[接口口径](TRADING_API_SCHEMA.md)。[交易日流程](TRADING_DAY_WORKFLOW.md)管理日程，[数据模型](DATA_MODEL.md)管理表定义，[SDK 文档](PYTHON_SDK.md)管理消费方式。数据缺口和补发布结论只记入专项记录，不改原任务历史。

## 架构评审与优化顺序

方法：核对 Git 跟踪文件、Go 包依赖、生产与 TEST 启动分支、任务脚本、SDK 和页面消费逻辑。以下是源码级判断和建议，不是线上故障判定，也不表示已完成整改。优先修正影响权限、数据一致性和操作判断的边界，再拆大文件。维持现有 API、独立 worker、独立 TEST 和 PostgreSQL，不先引入新服务或消息总线。

### 先修边界与业务结果

**1. 文档发布范围。** [公开文件](../cmd/relay-docs/public_files.go)仅在启动时从受控根目录读取登记文档和已固定摘要的 SDK。页面、原文和下载使用同一只读副本；静态资源按编译期清单内嵌。不浏览项目或测试目录，`/tests` 仅显示已登记的测试说明。文件和父目录链接、单文件超过 8 MiB、摘要不符或资源缺失均不提供，未登记路径不落到磁盘读取。更新内容后须重新发布。

- 生产门户仅使用程序内嵌的使用指南、交易接口、Python SDK 和只读检查四份公开版；对应 Raw URL 提供同一公开版，不回退到同名仓库文件。仓库交接与审计文档仅供内部查阅，不纳入生产目录。清单不代替用户鉴权，仍需核验代理实际发布范围。

**2. 运行时不应自行决定发布版本。** [盘后 Shell](../scripts/run-post-close-pipeline.sh) 与 [Python 权威任务](../src/relay/jobs/performance_canonical.py) 共用[单日发布程序校验](../src/relay/jobs/relayctl_release.py)。定时任务不编译或替换程序，执行前验证发布路径和 SHA256，通过 Linux 的已打开文件描述符启动同一份程序。要求发布目录不可被任务改写，禁止原地编辑运行文件。

- 已在隔离目录验证程序过旧时间戳、缺失、错摘要、链接、校验后改名、切回旧版本和发布失败不重试。部署要求见[固定盘后发布程序](OPERATIONS.md#固定盘后发布程序)。
- [12月15日已发布](RUNTIME_PROCESSES.md#12月15日-e1-发布)。核验 CLI 不等于 API、worker、Python 任务、SDK 和迁移版本相容；发布仍需分别记录和核对。日任务实际结果仍要按账户核验。
- [日任务包](OPERATIONS.md#固定日任务包)把盘前、盘后、权威轮询用的 Shell、Python 和 SDK 固定在同一提交，五条命令一起切换。任务锁内校验包，配置和输出仍在包外。信任边界是受保护的安装目录与计划，摘要检查不代替目录访问控制。

**3. 净值与对账按单户单日发布。** [常规 CLI](../cmd/relayctl/main.go) 独立处理成本，经济净值只计算一次。[绩效服务](../internal/performance/service.go) 在计算前读取当前版本和对应对账，取得行情后再调用 [CommitNAV](../internal/ledger/nav_publication.go)。常规入口开短事务；已有事务的调用方使用保存点，仍由外层决定最终提交。

- 同一账户和交易日用事务级 advisory lock 串行化首次发布及后续变更，加行锁复核当前版本和对账的身份、更新时间。内容相同的发布复用已有记录，否则拒绝基于旧版本或过期对账的修改。版本切换、同日对账一起提交；人工确认或阻断也同时更新两表。
- [隔离验证](../cmd/relay-docs/nav_publication_test.go)覆盖第二步失败回滚、并发首发、重复触发、T+1 观测与人工审核冲突。此事务不冻结上游采集数据或行情。分组发布仍需复核选户、账本及开闭盘输入，单户成功不代表整批完成。

**4. 区分任务执行、试算质量与每户发布。** [日常报告](../src/relay/jobs/common.py)和[权威任务](../src/relay/jobs/performance_canonical.py)共用[回执及账本核验](../src/relay/jobs/performance_evidence.py)。试算超时不抹去已确认的当前净值，查询异常不等于没有发布；停止轮询与权威复算通过分开记录。详见[绩效任务核验](TRADING_DAY_WORKFLOW.md#绩效任务核验)。

- [任务页](../cmd/relay-docs/web/static/job-status.js)和[告警](../src/relay/jobs/alerts.py)共用逐户结果。默认绩效截止日按账户匹配权威核验，不能借用其他账户的成功记录。常规任务仍未绑定分组账本指纹，分组执行必须另外核对采集范围。
- 验收：用[12月14日两户差异](PERFORMANCE_BLOCK_REVIEW_20261211.md#12月14日盘后报告差异)做脱敏夹具，预期“任务完成、暂定发布一户且复核超时、另一户未发布”。另测全部阻断、读取失败、仅试算、等待行情和未启用。

### 哪些重叠应当收敛

| 位置 | 判断 | 最小改法与验收 |
| --- | --- | --- |
| [独立 worker](../internal/worker/worker.go) 与 [内嵌同步](../cmd/relay-docs/main.go) | 同步循环已共享，但自动刷新、批次、流角色和回调装配重复。独立模式含 hb，内嵌模式不含；独立入口开启 PG 通知，兼容 worker 模式默认未开启 | 共用选项构造，显式传入角色、事件出口和就绪检查。对照三种入口的流列表、位点、刷新和通知；禁止双写 |
| 证券普通发布、TEST 登记与期货登记 | 都有命令身份、发布与不确定结果，但保证不同。证券常规路径存在“已发布、归档失败”窗口；仅有草稿不能覆盖撤单、查询和所有发送证据 | 先统一发布结果与故障测试，不直接共用表或打开 TEST 开关。补断点：发布前、响应丢失、归档失败、重复同键与异意图。未闭合前不作为 Chronos 完整性证明 |
| [任务调度](../scripts/trading-jobs-cron.sh)、配置、[任务页](../cmd/relay-docs/web/static/job-status.js) | cron、配置和前端兜底各存部分时刻；配置状态不证明实际安装 | 从同一任务定义生成计划和展示元数据，保留依赖触发关系；先加只读比对，验证假日、禁用和时区，不自动改 cron |
| API 和 CLI 初始化绩效服务 | 共用计算核心，但在多个入口拼装公式版本、容差、费率与数据依赖。CLI 还混有大量一次性历史修复 | 日常 API/CLI 共用配置映射，保留可注入时钟和只读存储。历史命令单独分组，冻结原口径与证据；用同一输入比较金额、质量标记、版本与写入范围 |
| 终端、SDK、Go 契约 | 前端提示、SDK 输入检查与后端最终校验必需；状态和字段解释不应分别演变 | 复用 [testdata](../testdata/) 的脱敏输入做跨端契约测试，覆盖终态、拒撤、分页、空结果和未知。分别验证 SDK 源码、发布包与 API 能力 |
| 同包小工具 | [feeQueryOffset](../internal/ledger/fees.go) 与 [queryCursorOffset](../internal/ledger/repository.go) 函数体相同；[ledger_sync.go](../internal/redisstream/ledger_sync.go) 有相同的 firstTime / firstNonZeroTime | 下次触及对应包时合并并保留边界用例。不为几行代码引入跨层公共包 |

**不建议合并：** OC 的 SDK 执行与 Relay 的交易决策；证券与 CTP 的订单、成交身份和冻结规则；原始收件与业务投影；券商快照与派生估值；历史 close 与当前账户有效性；发布净值与研究重演。它们分别回答不同问题，不能用减少文件数替代证据边界。

### 按职责拆分的顺序

以下是基线源文件行数，表示改动集中度，不是运行性能结论。先补行为测试，按功能移动，保持原包、路由和对外格式；不做一次性全库重写。

| 位置 | 先拆什么 | 保护条件 |
| --- | --- | --- |
| `internal/api/server.go` 6,401 行 | 绩效查询、序列组装及 CSV，其次账户和任务 handler | HTTP 状态、分页、空值与 CSV 对照；GET 不触发刷新 |
| `internal/ledger/repository.go` 4,527 行；`internal/redisstream/ledger_sync.go` 2,680 行 | 分开命令、订单成交、归档与查询投影；保持一个事务入口 | 重复、乱序、缺页、原文冲突及位点恢复测试 |
| `trade-terminal.js` 8,428 行 | 参考已分出的期货脚本，先拆绩效表、图表及请求生命周期，保留一个当前账户状态 | 切账户、取消过期请求、手填价格、通知缺口和成交刷新 |
| `sdk/python/relay_sdk/client.py` 2,977 行；`src/relay/jobs/common.py` 1,564 行 | 保留 SDK 公共入口，分离资源请求；任务按查询收口、快照、质量报告分组 | 调用签名、幂等键、超时和历史报告兼容 |
| `cmd/relayctl` 56 个非测试 Go 文件，其中 22 个文件名带八位日期 | 先区分日常命令、研究回放、历史修复，不删除旧命令 | 历史审批范围和源码指纹测试不变；未确认的写操作默认关闭 |

验证入口：[测试索引](../tests/README.md)、[数据依赖约定](PYTHON_DATAFRAME_POLICY.md)、[备份恢复](DATABASE_BACKUP_RESTORE.md)。拆分前后分别跑受影响模块回归；线上演练、迁移、切换和交易必须单独授权。
