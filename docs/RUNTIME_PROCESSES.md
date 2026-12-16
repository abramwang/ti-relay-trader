# Relay 常驻进程

当前拓扑核对：`2026-12-16`；下方生产双进程机制最初记录于 `2026-08-02`。

## 当前部署边界

- 主站仍为生产 API 和生产 worker；`/futures-test/` 代理至独立 TEST API，期货 TEST 另有持续收件器和数据库，不需要停生产或全局切换环境。
- 12月9日只读状态为生产 6 配置、3 启用、2 可交易；API/worker 进程健康，但业务摘要 degraded。不能把本页早期“生产只读”发布方案当作当前权限。
- 最新源码、生产 API/worker、TEST API/收件器和 SDK 不一定同版。下列启停/回滚命令是运维说明，不是本次文档阅读的执行步骤；操作前核对目标进程、发布基线、配置、迁移和授权。
- 最新任务与验收缺口见[路线图](ROADMAP.md)，TEST 入口见[终端说明](TRADING_TERMINAL.md)。PID、session 和 run_id 读取实际运行状态，不在本页维护易过期副本。
- 12月11日生产API仅在12月9日已部署源码快照上加入账户启停API/页面；不是整个HEAD发布。实际API摘要为 `7328d6c019329d20f33e46d8cdc256851d8896bf92d87ae36aa5f04305a46130`，源码快照/旧程序留存于私有 `.runtime/performance-lifecycle-release-20261211/`。worker未重启，配置及6/3/2账户权限不变；仅迁移69及六条历史补录，见[部署与修复记录](PERFORMANCE_BLOCK_REVIEW_20261211.md)。

- 12月14日09:52（北京时间）在上述 API 发布源码副本上仅应用 `53f3f99` 的 `internal/api` 和 `internal/performance` 变更。仅重启 API，校验运行文件 SHA256 为 `446f80c32252b2d6b21297580b6d32cafbd6189a50cc56d6f8e9faf52f5631c5`。盘后 `.runtime/bin/relayctl` 单独由干净的 `53f3f99` 构建，SHA256 为 `f9d29be1f763d141ac8750e9d432b97c6dd959d44147ab73b5ffeac8a479f76a`。两者原程序均已备份，发布源码副本、测试及核对材料在本机私有 `.runtime/debt5-release-20261214/`。未重启 worker、操作 TEST、改配置或迁移数据库。
- 重启前后 API 为 production，账号字段逐项一致，数据库、Redis、行情、事件桥和外置 worker 正常。业务摘要仍为 `degraded`：涌盈未完成柜台登录，五条流的原错误标识、计数未变。债享、富盈在线，核验时命令 pending 和总 lag 为 0。历史复算及新日验收边界见[绩效核验记录](PERFORMANCE_BLOCK_REVIEW_20261211.md#债享12月14日补发布)。

### 12月14日盘后 CLI 版本复核

上午的发布摘要是时点记录。当天盘后日志在 12-14 结算成功之后出现 `building relayctl`。复核时默认 `.runtime/bin/relayctl` 的构建信息为 `cb021a5`、`vcs.modified=false`，文件 SHA256 为 `54497fb4f03e692dca7ff58b040f5439d68b0cdf715b26ecba8405d7b34857de`。这不证明 API 或 worker 同步更新，也不是每次任务使用的程序摘要。

后续 `998a198` 的现金调整代码比此程序新。12月15日只读复核，默认路径的磁盘文件已是 `57553cf`，早于单户净值与对账原子发布；这不证明任一次任务实际执行版本，也不是批准摘要。旧两套盘后任务均有按时间戳重建逻辑，指定路径不等于固定版本。以下仅检查指定或默认程序，不代表当前计划使用的版本：

```bash
go version -m "${RELAYCTL_BIN:-.runtime/bin/relayctl}"
sha256sum "${RELAYCTL_BIN:-.runtime/bin/relayctl}"
curl -fsS http://127.0.0.1:9092/healthz
```

### 12月15日 E1 发布

北京时间 21:19 至 21:20 经授权发布。仅调整生产门户公开范围和盘后 CLI 固定版本。未迁移、切换环境、接管分组、复算历史、修改交易权限或重启 worker。不能把整个 Git HEAD 当作线上 API。

- 生产 API：先在原目录复建，摘要与原在运行程序一致。以 12月14日发布源码副本为基础，仅移植 `9f592a3`、`2914d52` 的门户文件与访问限制；保留原交易、任务及运维页面资源和后端。新运行文件 SHA256 为 `03bf92ce439ed0b6a9c8e770bd99b60284e4b462b2ba709e8fff2f7d7aa2d6b8`。本机和公网 HTTP 各 20 项检查通过，公开目录四项，内部文档与目录浏览拒绝。公网 SDK 0.1.43 下载及摘要与核准文件一致。不代表 HTTPS 已验证。
- 盘后脚本：`871ce26`。常规发布和权威复算指向 `.runtime/releases/relayctl-f0e4105-8187dccf`，构建提交 `f0e4105`，SHA256 为 `8187dccfa327e477812a7570d2718a6499b0b585b60ba191d719af021713fe4f`。该 CLI 在原默认版本上补齐单户 NAV、对账原子发布及回执。默认 `.runtime/bin/relayctl` 未替换。计划安装前后校验通过，移除四行中的固定路径与摘要参数后，整个 crontab 与原文逐字节相同。定时脚本和 Python 源仍直接读工作区，不能未经授权替换。
- 复核：六账户字段与生产配置逐项不变（启用 3，可交易 2），生产 API、数据库、Redis、事件桥和外置 worker 正常。下一次正常日任务核对实际发布摘要、回执、账本、权威复算结果和任务告警；本次没有手动触发日任务。
- 回滚材料：本机受限 `.runtime/e1-release-20261215-MMTuVVhj/` 保存发布源码、程序、先前脚本及计划、对照证据，发布文件和备份 9 项摘要复核通过。旧 API 与 `.runtime/bin/relay-api.previous` 相同。执行回滚前先检查摘要和新写入责任，按[固定盘后发布程序](OPERATIONS.md#固定盘后发布程序)处理，未现场回切。

### 12月15日 日任务回执按账户核对

北京时间 21:54:29，经授权在盘前、盘后、权威复算三个计划锁下将主工作区从 `b0022b1` 快进至 `415b588`。生产计划从工作区配套导入 `src/relay/jobs/common.py` 和 `sdk/python/relay_sdk/client.py`，下次启动任务即使用新逻辑。版本号仍为本地 0.1.44，点版本不能用来判断是否包含本次变更。

- 只读复验：取当日盘前和盘后采集报告中两户正常账户的 8 + 10 条原命令，在本机生产 API 上仅 GET 原归档状态。旧版、候选、合并后按计划路径运行的核对函数均得到 18 条成功、各一条终态，结果摘要一致。后两次逐请求检查了账户参数。未触发任务、向柜台查询、修改旧回执或发布绩效。下一次计划执行仍需检查当日实际回执和快照。
- 生产 API 和 worker 未重启，二进制、固定 CLI、crontab 和六户目录前后摘要一致。未启用分组入口。公开 HTTP 安装包仍为 0.1.43，0.1.44 下载地址返回 404；[其他项目无需立即升级](SDK_ACCOUNT_MIGRATION_20261215.md)。
- 回退点：本机受限 `.runtime/sdk-scope-release-20261215-Wzklvye4/before-b0022b1.tar.gz`，SHA256 `6df65e6243dc2967e53511bfc69a28aac8c4a9b41fe23fb6c88149680c07908f`，11 个文件原字节与合并前一致。回退须另行授权，先核对后续修改及任务状态，在相同三锁下配套回退 SDK 和任务代码，重验原归档；不要解压覆盖后续工作或重发查询。

## 交易暂停与监控

涌盈暂停期间不例行检查柜台登录，也不将其列为待恢复登录的账户。12月14日的监控调整仅针对生产证券账户：交易配置关闭且最新已生效的账户启停记录为 `trading_paused` 时，运维页单列“交易已暂停”，跳过登录心跳与登录异常查询，不计入在线率分母。普通只读账户照常监控；恢复交易或记录查询失败时不静默。

该规则不修改权限、只读采集或实际回执。仅当 reply 流无积压且错误明确为单笔只读查询的 `BROKER_NOT_READY` 时，按暂停展示，不清除检查点。积压、交易错误、其他消费错误与死信仍独立监控。09:52 发布的 API 不含此调整。

## 生产拓扑

Relay 生产运行拆为两个独立 Go 进程：

| 进程 | 外部监听 | 职责 | 日志 |
| --- | --- | --- | --- |
| `relay-api` | `0.0.0.0:9092` | 文档门户、交易终端、HTTP API、Meridian 薄代理和 SSE | `/var/log/relay/relay-api.log` |
| `relay-worker` | 仅 `127.0.0.1:19092` 健康端口 | Redis output stream 消费、PostgreSQL 落账、checkpoint、事件驱动自动刷新 | `/var/log/relay/relay-worker.log` |

生产配置使用：

```yaml
worker:
  embedded_ledger_sync: false
  health_addr: "127.0.0.1:19092"
  health_url: "http://127.0.0.1:19092/readyz"
```

兼容配置不声明 `embedded_ledger_sync` 时仍默认由 docs/API 进程运行内嵌同步，便于开发和单进程测试。生产必须显式设为 `false`，避免 API 和 worker 同时消费并推进同一组 checkpoint。

## 事件桥

进程拆分后，worker 在账本批次成功合并后通过 PostgreSQL channel `relay_ledger_events_v1` 发送 `relay.ledger_event.v1` 轻量通知。API 使用独立连接执行 `LISTEN`，收到通知后继续向原有 `/v1/events/stream` 发布：

- `order.changed`
- `order.cancel.rejected`
- `fill.changed`
- `asset.changed`
- `positions.changed`

通知只携带账户、stream 位点、变更计数和必要的撤单拒绝字段，不包含原始报文；PostgreSQL 账表仍是权威数据源。API 进程内保留最近 2,048 个通知，支持 `Last-Event-ID` 有限回放；该缓存不跨 API 重启。API 重启、缓存过期、慢消费者和 LISTEN 重连通过 `relay.gap` 明确要求 SDK 全量读取当前资金、持仓、订单和成交。解码端接受旧的无 envelope 事件以支持 API/worker 独立滚动发布，未知 schema 会拒绝并记录日志。

`GET /v1/status` 增加两个依赖：

- `worker`：9092 对本机 worker `/readyz` 的短超时探测。
- `event_bridge`：API 的 PostgreSQL LISTEN 连接是否 ready。

## 服务命令

统一入口：

```bash
scripts/relay-runtime-service.sh status
scripts/relay-runtime-service.sh start
scripts/relay-runtime-service.sh stop
scripts/relay-runtime-service.sh restart
```

独立操作：

```bash
scripts/relay-docs-service.sh restart
scripts/relay-worker-service.sh restart
scripts/relay-runtime-service.sh logs-api
scripts/relay-runtime-service.sh logs-worker
```

运行二进制、PID 和上一版本位于未跟踪目录 `.runtime/`。每次成功构建新二进制时，现有版本保存为对应的 `.previous`。独立回滚命令：

```bash
scripts/relay-runtime-service.sh rollback-api
scripts/relay-runtime-service.sh rollback-worker
```

回滚只交换目标进程二进制，不停止另一个进程。配置 schema 或 Redis wire schema 不兼容的发布仍须按发布记录同时回滚配套配置或 OC，不能只做二进制交换。

## 容器自启动

安装统一 watchdog：

```bash
scripts/relay-runtime-service.sh install-cron
```

该命令删除旧 `RELAY_DOCS_AUTOSTART` 块并安装 `RELAY_RUNTIME_AUTOSTART`：容器启动时及每分钟分别检查两个进程。生产配置出现任何 `trading_enabled: true` 时，自动启动默认拒绝，除非显式设置受控放行变量。

## U4a 证券仿真账本

2026-12-16 北京时间 07:30 经授权上线，仅重启门户，不是分组服务接管。生产 `docs` 进程可单独设置
`RELAY_TERMINAL_TEST_LEDGER_CONFIG`（绝对路径，指向已核准、只含拟展示证券账户的 TEST 配置）。
默认不启用；不向共享 YAML 增加字段。部署时必须保留原门户和凭据环境文件的可回退副本及权限，
只在该进程受限环境文件中启用，避免命令行泄密；不修改 worker、计划任务或 Redis。
该入口与主站沿用相同访问边界，启用前核对允许展示的账户范围。

- 总览展示两组账户，`/trade` 按账户标实盘/仿真，切户重新加载并放弃旧草稿和订阅。
  保存的账户与组别必须匹配；重号、无效绑定或已撤下的仿真链接不跳转实盘。
- `/terminal-ledger/v1/` 只允许明确账户的资金、持仓、委托、成交和划转 GET（含历史），不挂完整 API。
  TEST 数据库连接检查实际库名和只读模式；不创建发布器、消费进程或柜台刷新。后续的[单户账本通知](#u4b-仿真门户推送)独立启用。
  数据只代表账本已有记录，不作为实时资产和可执行证明。仿真入口失效时核查
  `terminal_test_ledger_disabled` 或对应读取错误，不切全局环境。
- 生产 `/v1/accounts`、策略接口、任务及运维仍是原生产范围，飞泰页面独立；使用方无需为此升级 SDK。
  实时仿真交易仍须按 U2/U3 交接，不得依赖该前端路径下单。
- 发布前可显式将 `RELAY_PREFLIGHT_PORTAL`、`RELAY_PREFLIGHT_TEST_LEDGER` 设为两个配置绝对路径，
  执行 `go test -count=1 ./cmd/relay-docs -run '^TestTerminalLedgerReadPreflight$' -v`。
  只用生产配置校验目录，仅读取 TEST 账本每类首行、检查归属，不打印正文。
  浏览器用例设置 `RELAY_TERMINAL_BROWSER_PYTHON` 指向安装 Playwright 的解释器后执行
  `go test -count=1 ./cmd/relay-docs -run '^TestTerminalAccountBrowser$'`，全部账户为合成数据。
- 发布后核验本机和外部入口、只读账本和原生产目录、飞泰入口、权限及 worker 未变；不靠真实报单验收。
  回退先核实原发布物和环境文件，按授权恢复二者，仅重启门户；不更改账本、权限或位点。

本次记录：

- 以 E1 生产 API 发布源码为底，仅移植 `373adb5` 的门户与只读接收所需改动，拆分原 API 构造函数以复用原处理器。
  未部署 `54af2d6` 的分组 API、交易发布器或其他 HEAD 功能。复建程序和运行中可执行文件的 SHA256 均为
  `21c97f109b7c84d91c37cb0e29e060e4015863e400ff3d25f4076c40a591d338`。
- 受限门户环境文件只新增配置路径。生产、仿真 YAML、原凭据内容、生产账户字段（配置 6、启用 3、可交易 2）、
  worker 进程及程序、固定盘后 CLI、crontab 均与重启前一致。主站仍为 production，依赖正常。
- 本机 HTTP 23 项通过；公网首轮 17 项通过，6 次未取得 HTTP 状态，复用连接后 23 项通过。
  本机及公网 Chromium 从实盘切换华鑫仿真、读取资产和持仓通过；拦截写请求，未观察到写入尝试。
  浏览器检查隔离了实盘业务数据和 SSE，不能作为实盘推送或仿真柜台验收。无迁移、发单、刷新柜台或权限调整。
- 本机私有 `.runtime/terminal-release-20261215-LUApCRKF/` 保存候选源码和程序；
  `.runtime/terminal-deployment-20261216-c6CfZ7bj/` 保留原程序与原受限环境文件。
  原程序摘要同 E1，发布后亦与 `.runtime/bin/relay-api.previous` 一致。回退需核对后续变更，禁止从主工作区自动重建替换已核准的二进制。

## U4b 华鑫仿真交接预检

2026-12-16 北京时间 09:06，授权范围为 TEST 只读核对。旧配置虽允许内嵌同步，生产门户仅读取仿真账本。
未观察到该组的账本写者锁、发布锁或专用收件登记，不能排除不遵循锁的旧进程。最新采样 24 条心跳
同会话且柜台就绪；最后一笔归档资金回报仍是 11 月 19 日。97 条已完成资金末页中的账户标识均与逻辑账户一致。

- Redis 为主节点，前后实例一致，缺少分组来源标识。两命令组各自 pending/lag 为零。
  对现存查询命令 135、交易命令 35、回执 2,296、事件 2,315 条逐条比较 ID 与原文字节摘要，全部匹配。
  账本另有早于各流首条的 1,818 条记录。心跳流有历史但无账本位点，DLQ 当时不存在；不从流尾造位点。
- 回执和事件的位点、末条归档和 Redis 尾部相符，均未绑定。回执仍有批量报单 `BROKER_NOT_READY` 错误。
  11 月 19 日的三个 `created` 与该拒绝回执的原命令一致，未观察到对应订单事件。另有 32 条 9 月的
  `working`，与[历史处置](CHRONOS_CHECKPOINT_RECOVERY_ONLINE_REVIEW_20261005.md)快照相符，但处置不适用于新会话。
- 归档的 11 条撤单初始受理时均需核对，逐条查到撤单成功事件和目标订单撤成终态。另有 9 月 16 日的三条
  历史待核对撤单尝试，未关联到这批命令，不能合并销账。未发现已登记未发布的命令。

09:06 预检时未写来源、位点或账本，未启动收件、发命令、切环境或调整交易权限。后续授权见下节。

## U4b 华鑫仿真独立收件

2026-12-16 北京时间 09:24，经授权仅部署华鑫 TEST 收件。生产门户、生产 worker、期货、OC、全局环境、交易权限和计划任务不变。没有向柜台发查询、报单或撤单。此时门户仅读隔离账本；即使 OC 心跳新鲜，资产仍以最近真实回执为准。

- 本机受限发布目录含固定程序、`routes.yaml`、交接前的 TEST 账本备份 `ledger-before.dump`、PID 和日志，不进 Git。备份已核对目录，未做还原。收件程序 SHA256 为 `bd66122b4ae97216b3de7c79ae34baea8f19fa926d1596d330d23922747d20dc`，配套 relayctl 为 `e4419e6048fc8043fbb887781e19559716aef75e40c0b5bd333ba36b19ba67b3`。
- 核对两环境隔离、TEST 实例和原流后，仅新增无过期时间的证券来源标识。按[仅收件交接](ARCHITECTURE.md#华鑫-test-仅收件交接)锁内重验，给回执和事件两条历史位点追加绑定；只读复核摘要一致。已保留 35 条非终态委托及旧批单错误，不借收件完成销账。心跳从真实流头读取，DLQ 尚无记录。
- 进程只读 Redis 四条输出流，向 TEST 账本写入原文、投影和位点。健康检查仅表示进程已取得流锁并开始收件，不代表追平、柜台可用或有交易权限。检查 `hb` 的 Redis 尾部和账本位点、原文、计数及后续推进；无新业务回执时不移动 `reply/event`。
- 09:28 实测心跳 99,748 条，归档数、处理数与流长相同，首条和末 25 条原文字节逐条相同，位点与尾部一致；随后两条新心跳继续同步。命令流仍为查询 135、交易 35，组均无 pending 或 lag。生产门户、生产 worker 健康，PID 未变。未以历史回执替代新资金、持仓和门户通知验收。

```bash
release="$PWD/.runtime/huaxin-receive-20261216-RgOOFgBT"
scripts/relay-test-receipts.sh status "$release" hx-paper-receipts 127.0.0.1:19193
```

从仓库根目录执行。经授权的单独启停用同一脚本，将 `status` 改为 `start` 或 `stop`。脚本仅管理该目录固定程序和匹配参数的 PID，停止使用 SIGTERM。未加入系统自启或生产 watchdog。运行异常先检查私有日志与来源、上次位点原文；需要停用时只停本进程，保留绑定、位点和原文。不要用旧配置起第二个写者，也不要用部署前备份覆盖新账本。

## U4b 华鑫仿真历史责任核对

2026-12-16 经授权于北京时间 12:43、12:46 在门户发布前后各核对一次。单独运行以下子命令，未替换查询工具或定时任务。程序 SHA256：`ccea822352ff77ef1d5a2563e599df41fdc2a18c320d1c66ad356adcd5cc87c5`。

- 两次回执、事件位点相同，累计错误数分别为 3、0。登记未发布为 0，未见未解决的已归档命令。仿真账本交易开关为关，未绑定生产发布者，采样时未见发布锁。
- 35 条非终态中，9 月的 32 条 `working` 有旧处置记录，11 月 19 日的 3 条 `created` 精确匹配被拒批单；均未查到对应订单事件。9 月 16 日另有 3 条待核对撤单（`accepted` 2、`rejected` 1）未匹配原命令。未核验柜台当前状态，未据旧记录销账。

```bash
.runtime/terminal-access-20261216-J4BTyPdK/relayctl.review-candidate test-receipts-review \
  -config "$ROUTES" -profile "$PROFILE" -account "$ACCOUNT"
```

- 只接受华鑫仿真单户、禁交易、仅收件清单。核对 TEST 数据库、收件绑定、回执与事件位点及末条归档摘要。事件流无位点且无归档时省略 `event_cursor`。校验失败或超时非零退出，不作零笔处理。
- 在同一只读事务中按交易日和状态统计非终态委托。原批单拒绝、订单事件和历史处置分别标记，均不据此销账。另列需要核对、超时或结果未知的撤单，按是否匹配原命令分组。发布锁仅反映采样时刻。
- 仅输出汇总和位点，不连接 Redis、不查柜台、不改账本。`execution_authorized=false`；账本开关、历史拒绝或无未决统计都不证明当前会话可以报撤。09:06 的[交接预检](#u4b-华鑫仿真交接预检)仅为历史参照，不代表本次实测。

## U4b 仿真门户推送

2026-12-16 北京时间 09:42 经单独授权发布。仅重启生产门户，沿用 U4a 的 TEST 只读配置路径，受限环境文件仅新增 `RELAY_TERMINAL_TEST_LEDGER_EVENTS=true`。从 TEST 库独立只读 LISTEN，按账户和物理流校验后发送通知；浏览器只读补取数据。生产主站、华鑫仿真独立收件、飞泰及 SDK 的账户范围不变。

- 在本机私有 `.runtime/terminal-events-20261216-FIOTSYeI/` 用 U4a 的源码副本和 `go build -trimpath -buildvcs=false` 重建原版，摘要与运行文件一致。仅移植 `fd322a3` 的仿真通知和所需单户监听代码，未引入分组 API、发布器、日任务或其他工作区变化。实际源码在 `source/`，发布程序及运行中程序 SHA256 均为 `723de5f8b7ab4c21acff87631b7a8a6c76c9a61640c9bf035c1127d2d0a926d2`。
- `before/` 留存原程序、上一回退版本、PID 和原受限环境文件。若需回退，核对后续变更并另行授权，恢复对应程序和原受限环境文件且保持权限，禁止从主工作区自动构建。仅停启门户；不回滚收件绑定、账本或 Redis，不恢复旧 PID 文件。
- 发布前后生产账户目录和权限、两份 YAML、生产及 TEST 收件程序与 PID、crontab 一致。生产 API 和 worker 健康检查通过。生产综合状态发布前后均为 `degraded`，有 1 个网关及 5 条流提示关注；发布后短时观察总 lag 12、4，随后回到 0。未修改告警、历史记录或交易权限。
- 候选版的 API、事件、门户测试，隔离 PostgreSQL 的回滚、跨户、断线恢复和重放测试及浏览器用例通过。线上本机与公网各 8 项 HTTP 检查通过，Chromium 都收到单户连接和心跳，五类账本均补读、报单禁用。首次验收脚本误计行情事件、随后拦截同户历史委托及成交，按连接和请求路径区分后通过。复跑方法见[浏览器验收](../tests/README.md#仿真门户在线验收)。
- 本次门户发布未向 OC 发送查询、报撤或测试消息。新业务回报的独立验证见下节。

## U4b 华鑫仿真显式查询

**2026-12-16 已部署，单户现场验证通过。** 经授权仅升级华鑫 TEST 独立收件和配套 `relayctl` 至 `a052a97`，沿用上述收件目录、配置、来源与位点。新的运行证明用于识别能保留账户设置、推送空持仓末页的收件版，不改变持久绑定。未切换环境、重启生产服务、修改权限或发布交易命令。

- 收件程序 SHA256 为 `d50605d5aac2e0da6d2df7ab0b49a30635ccf58dafafaf436c49a2efb06ac827`，工具为 `75c3687e5f03f1d32ff4fd1c1832373342a031d28de07bccbb0b304a84059b31`。私有 `.runtime/huaxin-query-20261216-FlXiAoGG/before/` 保留旧程序、配置和 TEST 数据库备份；备份目录和数据流可读，未做还原。仅停启独立收件进程，四条流锁和回环就绪检查通过。
- 北京时间 10:23:28 资金查询 `1797387808544-0` 收到一页一条 `1797387808553-0`。资金完成并在公网终端更新后，10:23:46 持仓查询 `1797387826927-0` 收到 30 个单行页和一个空成功末页 `1797387826975-0`。32 条回包逐条与 TEST 账本原文字节相同。公网浏览器收到资金通知和两次合并后的持仓通知，末次对应空末页，表格保留 30 条。
- 本机及公网按证券和交易所逐项核对数量和可卖量，无旧行混入。资金使用 `enrich=false` 核对原始现金、市值和净资产；本次柜台市值为零，默认接口按持仓补估，净资产按现金、市值及逆回购应收合计，不能把展示估值当原始柜台数值。
- 仅查询流新增两条，两命令组 pending、lag 均为零，交易及事件流尾未动。保留原 35 条非终态委托和 3 条历史错误，未作销账。生产门户及 worker 的 PID、程序摘要与配置未变，健康和就绪检查通过。此次未演练 Redis 重启。

`test-receipts-query` 不带 `-execute` 只做预检或查原批次结果。`BATCH` 是本次唯一批次（1 至 48 位字母、数字、下划线、连字符，首位字母或数字），两步必须使用同一值。以下示例仅预检：

```bash
relayctl test-receipts-query -config "$ROUTES" -profile "$PROFILE" -account "$ACCOUNT" -batch "$BATCH" -kind asset
```

1. 打开门户的华鑫仿真账户，核对通知已连接、报单禁用。只在已获本次柜台查询授权且资金预检 `state=ready` 后，给同一命令追加一次 `-execute`。本次首次只读预检遇到 `hb_not_caught_up`，未发布；核对收件已追平后按原批次重新只读预检通过。`published` 仅代表发送并归档；去掉开关查原结果。`pending` 等待，不发下一笔。
2. 资金 `completed` 且 `completed_rows=1` 后核对门户资金更新。五分钟内，将 `-kind` 改为 `positions`，先预检再单独执行一次。要求上条资金命令仍为查询流尾、OC 已确认、收件追平。核对各页和唯一成功末页、累计行数与终端持仓；空末页不清零前页行数。核对两次的 `command_entry_id`、`last_reply_entry_id` 和单户事件；服务通知可合并同批更新。
3. `blocked`、`failed` 或 `unknown` 停止追加。保留原批次和位点，不清历史；发布或归档结果不明先核查两端，不能换批次绕过。不要把预检、HTTP 200、心跳或旧回执当作本次成功。收尾核验命令组、交易流未变、原拒单及非终态订单仍在。回退只在核对在途查询后按授权恢复原收件程序，不能倒退账本、Redis 或位点。

## U4b 华鑫仿真成对刷新

**2026-12-16 已上线，单户成对刷新验证通过。** 经授权用 `2103f1f` 重建并仅替换上述 TEST 收件目录的 `relayctl`。程序 SHA256 为 `2baa156d2ec1a3edb25fc09b7da9d56d8daba771861e0e9a62154add97be38ea`，与候选版一致。旧工具留在私有 `.runtime/huaxin-pair-20261216-yg2WHT8p/relayctl.before`。生产门户、生产 worker、仿真收件进程及配置未变，未操作 OC、权限或交易。

- 北京时间 10:45:19 资金命令 `1797389119794-0`，一页一条，回执 `1797389119802-0`。10:45:22 持仓命令 `1797389122041-0`，30 个单行页加空成功末页 `1797389122080-1`。同一批次只读回查均为 `completed`、`published_this_call=false`。
- 两条命令和 32 条回包的 Redis 原文逐条与 TEST 账本相同。公网浏览器收到一条资金和三条持仓通知，末次对应空末页，最终显示 30 条。通知数量由收件分批决定，不代表页数。本机与公网核对资金原值、补估口径及逐条持仓数量、可卖量和更新时间通过。
- 两命令组 pending、lag 均为零，交易和事件流尾不变，原非终态委托及历史错误仍保留。未做线上故障注入。若需回退，先核对新批次责任并另行授权，仅恢复旧工具；旧版不含发布前版本行保护，勿用其重发或回滚账本。

以下命令仅预检新批次的资金查询，或回查原批次两步结果：

```bash
"$release/relayctl" test-receipts-query -config "$release/routes.yaml" -profile hx-paper-receipts -account "$ACCOUNT" -batch "$BATCH" -kind refresh
```

- 仅在确认是新批次、预检 `ready` 且已获两笔查询授权后，追加一次 `-execute`。资金回执完整且只有一条、查询组已确认、来源及当前 OC 会话仍匹配，才发持仓。总等待预算 30 秒；等待期间只重读，不重试发布。
- 任一步 `pending`、`blocked`、`failed` 或 `unknown`，先按原批次去掉执行参数核查。若只完成资金，且持仓可发但未发，显示 `incomplete`。重复调用成对刷新不会补发已有批次的第二步；需要后续处理先核对原记录，再另行授权。`completed` 表示两份完整回包已核实，不是原子快照，也不证明当前登录状态。
- `command_archive_busy` 表示发布前无法锁定该户账本版本，本步未发出。若收到 `command_archive_unverified` 或 `command_archive_serialization_failure`，应核对 Redis 和账本，不换批次重发。工具更新不向门户提供发布能力。

### 华鑫仿真委托与成交核对

**本机命令行候选，未上线。** 仅接受禁交易的华鑫 TEST 单账户收件配置。独立使用本次核验的 `relayctl`，不替换门户绑定的工具、不切换环境或重启收件进程。网页、SDK 和定时任务均未接入此操作。

```bash
"$candidate/relayctl" test-receipts-query -config "$ROUTES" -profile "$PROFILE" -account "$ACCOUNT" -batch "$BATCH" -kind activity
```

1. 先用 `test-receipts-review` 核对旧责任、位点、权限和拒单，保留命令流边界。用新批次做上面的预检，不发命令。`ready` 只说明当前可查委托。
2. 仅在单独授权后，给同一预检命令加一次 `-execute`，最多发一笔 `order.list.query` 和一笔 `fill.list.query`。复用原账户查询参数，不指定历史日期。前一笔完整成功、命令组已排空、仍为五分钟内的查询流尾、收件追平且心跳会话未变才发第二笔。共用 30 秒等待预算，不是柜台命令过期时间。
3. 只用不带 `-execute` 的原命令查进度。未完成、缺页、重复身份、会话变化或结果未知时停止，查原文、命令组和位点；已有委托查询不会因再执行原批次而补发成交。不要换批次重试。若委托日与成交日错配，收件可能因关联失败停在前一位点，不跳过记录。
4. 核对两条命令与各页原文、唯一成功末页、收件位点及终端显示。`orders.completed_rows` 和 `orders.nonterminal_order_rows` 是本次返回的委托行及其中的非终态行；`fills.completed_rows` 只计回包成交明细，成分划转另列 `component_transfer_rows`。收件按既有规则更新 TEST 账本，不能把委托派生的汇总成交再算一次。
5. 再核对历史责任和交易流。两个查询不是同一时点的快照；未返回旧订单不证明已撤、已成交或未执行。即使完整返回两张空表，也不自动销账或开放交易。

## U4b 仿真账本重读

2026-12-16 10:59 经授权只替换并重启门户。以 09:42 门户源码复建，摘要与原程序 `723de5f8…` 一致。仅叠加 `33a92fd` 的交易页面模板、CSS、JS 及隔离浏览器测试，不含主分支其他绩效文案差异。发布物、安装文件和新进程可执行文件 SHA256 均为 `3c1390b3efd1f514b6145766549fddc0c94cb718103fc74d3fd2d95ae2e900c7`。

- 私有 `.runtime/terminal-ledger-time-20261216-hHM8V4RA/` 留存 `source/` 与 `before/` 备份。此次 `.runtime/bin/relay-api.previous` 为原门户。回退需另行授权并核对版本，仅恢复对应门户程序并重启门户，不覆盖配置、PID 或账本。
- 发布前原入口、API 和桌面、手机浏览器测试通过。发布后本机与公网核对实盘原四个按钮、静态资源摘要、仿真通知心跳与“重读账本”。五类数据均重新 GET，资金时间、本页 30 条持仓及最新时间符合账本，报单禁用。未发柜台命令，TEST 查询流和交易流的末条 ID 未变。
- 生产和 TEST 收件进程、账户配置与权限、通知开关、定时任务未变。生产综合状态仍为 `degraded`，与发布前相同：1 个网关、5 条流提示关注，总 lag 和待处理死信均为 0。TEST 原有 3 条回包错误和 35 条非终态记录仍保留。

## 飞泰入口归入仿真

2026-12-16 北京时间 11:38:48 经授权仅重启生产门户。基于 10:59 发布源码，叠加 `699c4b3` 的门户增量和 `f38781d` 的飞泰导航调整，未发布整个主分支。华鑫仿真柜台查询配置未启用。

- 私有目录 `.runtime/terminal-sim-entry-20261216-zml0Zquv/` 留存 `source/`、`relay-docs.candidate` 和 `before/`。发布物、安装文件与运行程序 SHA256 均为 `182b30d163b043a5419a6f121ccb11d18d1a37221e642d358cbb7486d85ae0f7`。`before/relay-api` 和 `.runtime/bin/relay-api.previous` 为 10:59 版本（`3c1390b3…`）。回退须另获授权并核对版本，仅恢复门户，不覆盖环境文件或账本。
- 本机与公网确认默认页、实盘书签无飞泰入口，仿真才有。公网桌面和手机实际点击进入独立 TEST，再返回仿真并切回实盘，全程只用 GET。华鑫仿真五类账本、通知心跳、手动重读及禁报单验证通过。飞泰独立地址与交易开关未变。
- 生产 6 配置、3 启用、2 可交易，账户目录、服务配置、定时任务及其余运行进程未变。综合状态发布前后均为 `degraded`；发布后 1 个网关、5 条流提示关注，累计 lag 和待处理死信为 0。未执行柜台查询、报撤、迁移或环境切换。

## U4b 仿真终端柜台查询候选

**2026-12-16 北京时间 12:45:04 仅门户更新，12:57:47 另行授权启用[仅本机验证](#仅本机验收)。** 12:45 发布时未设置 `RELAY_TERMINAL_TEST_QUERY_CONFIG`，实际柜台查询保持关闭。

- 本机及公网 HTTP 的默认页、仿真页无授权标记和柜台查询按钮，单户 `/access` 均返回 404。飞泰入口只在仿真页显示。两端浏览器通过五类账本读取、推送心跳、手动重读、资金时间、单页持仓和禁报单核验；不代表已验证真实登录代理。
- 生产 6 配置、3 启用、2 可交易。原 `degraded` 未变，1 个网关、5 条流提示关注，累计 lag 和待处理死信均为 0。其余进程、配置及计划任务未变。[历史责任核对](#u4b-华鑫仿真历史责任核对)前后一致。

- 运行程序、安装文件和 `.runtime/terminal-access-20261216-J4BTyPdK/relay-docs.candidate` 的 SHA256 均为 `74b64b945f75dc3f284693f1cc83f01a8af300b183dee58ec6855525f4102219`。在[11:38 门户](#飞泰入口归入仿真)源码副本仅叠加 `80e380b` 门户改动。回环代理、桌面/手机、配置离线核对通过；`offline-only.json` 不得发布。`before/relay-api` 和 `.runtime/bin/relay-api.previous` 是上一版（`182b30d1…`），回滚需核对后续版本并另获授权。
- 专用程序 `.runtime/terminal-query-candidate-20261216-DheYiHXV/relayctl` SHA256 `20568152dded6e87853005b6d2a8020c0dc44a2073d8f8697807ef9d6b8aca5e`。不覆盖现有查询 CLI 或定时任务程序。

**启用条件**：默认不挂载。保留原仿真只读账本和通知开关。另需经授权设置 `RELAY_TERMINAL_TEST_QUERY_CONFIG` 指向 0600 或 0400 的绝对路径，文件是仅含下列字段的 JSON。配置或工具核验失败时，原账本及生产 API 仍按原配置提供服务。

| 字段 | 要求 |
| --- | --- |
| `access_mode` | 必填。首轮仅 `verify_only`；`query` 须另行批准。旧配置缺模式、新配置遇旧程序或字段重复均拒绝挂载。不得为兼容旧程序删除此字段 |
| `account_id`、`routes` | 唯一授权的华鑫仿真逻辑号和 TEST 独立收件清单绝对路径。清单中对应组必须只有该账户、`test_receive_only: true`、禁交易。账户、网关、前缀、数据库名及完整连接配置须与门户挂载的 TEST 来源一致 |
| `relayctl`、`relayctl_sha256` | 专用程序绝对路径和小写摘要。Linux 通过已校验的文件描述符执行，不调用 shell、不继承门户环境、不给浏览器通用发布器 |
| `origin`、`proxy_token_sha256` | 受保护的精确 HTTPS 来源（不含路径），或仅本机使用的回环 IP HTTP 来源。摘要对应独立随机代理令牌，令牌至少 32 字符，与生产及凭据管理密钥分开，不存入网页、URL 或 Git |

1. 只允许来自同机回环的可信代理。代理须先鉴权并核实该操作人有此账户查询权，覆盖客户端传入的 `X-Relay-Test-Query-Access`，仅给授权的 `/trade` 页面及该户 `/terminal-query/` 请求注入专用令牌，保留 Host 和原始 Origin，关闭缓存、自动重试及敏感头日志。代理超时须长于 40 秒。没有这个入口时保持关闭，不在普通 HTTP 站点公开授权，也不把令牌交给浏览器。
2. [离线核对](../tests/README.md#仿真门户在线验收)后经授权备份并部署支持 `verify_only` 的门户与受限配置。仅重启门户，不改收件进程、生产任务、权限、OC 或数据库。此模式只在启动时运行工具 `check`，无批次执行函数。经授权的对应仿真页和单户 `GET /terminal-query/v1/accounts/{account_id}/access` 返回 `X-Relay-Test-Query-Mode: verify_only`，后者为空正文 204；未授权、错户及实盘页不返回此标记。此时仍无柜台按钮，所有批次 GET/POST 均拒绝。用[代理验收](../tests/README.md#仿真门户在线验收)核验后另获授权才切换 `query` 并重启；不得以模式标记推断 OC 就绪或账户可交易。
3. 真实查询需另获本次两笔授权。点击一次“查询柜台”，只允许同源、指定意图头、无参数无正文的 POST，按 `web-` 加 32 位小写十六进制批次号调用既有成对流程。并发拒绝，断页不杀正在归档的工具。原批次 GET 只核对；超时、结果不明不新发。核对本次资金、持仓分页、账本和通知，两组 pending/lag 与交易流尾；旧未决不作销账。
4. 停用时先关代理入口、核对在途批次，再按授权撤销该配置并仅恢复对应门户版本。保留原批次、位点、Redis 和账本；用[成对刷新工具](#u4b-华鑫仿真成对刷新)按同一批次不带 `-execute` 回查。独立收件和生产服务不因停用而切换环境。

### 仅本机验收

2026-12-16 北京时间 12:57:47 经授权只重启门户，完成[一次性回环验证](../tests/README.md#本机单户权限验证)。现用 `verify_only` 不挂载批次执行能力。这是本机文件所有者的验证，不能识别共用系统账号的不同操作人；不提供持续登录、网页柜台刷新或交易权限。

- 原拟端口 19194 已被预览进程占用，未停止该进程，原 `local-verify/` 从未挂载。改用受限目录 `.runtime/terminal-access-20261216-J4BTyPdK/verify-19196/` 和独立密钥。离线绑定、端口预检及现场验证均通过。仅在 0600 环境文件追加 `RELAY_TERMINAL_TEST_QUERY_CONFIG` 指向 `verify.json`，运行程序仍为 `74b64b94…`、专用工具仍为 `20568152…`。
- 临时入口只监听 `127.0.0.1:19196`，本机授权访问仿真页返回 200、`/access` 返回 204，均有验证标记且禁缓存。验收后监听关闭。本机与公网 HTTP 未授权请求均无标记、无查询按钮，`/access` 均为 404。公网浏览器复核五类账本、推送心跳、手动重读、禁报单及单页持仓通过。未发柜台查询或报撤。
- 生产配置、启用、可交易数仍为 6/3/2。生产 worker、仿真收件及其他运行进程未重启，计划任务未变。原 1 网关、5 流关注提示不变，总 lag、待处理死信为 0。回退参考同级 `before-verify/relay.credentials.env`，先核对后续变更，按授权仅撤销该配置路径并重启门户，不回退程序或账本。不得复用验收密钥开启 `query`。

### 本机单批查询验收

**2026-12-16 经授权临时启用查询，13:13:00 已恢复 `verify_only`。** 仅华鑫仿真一批，门户使用固定程序 `74b64b94…`、工具 `20568152…`。仅切换配置路径并重启门户，`.runtime/terminal-access-20261216-J4BTyPdK/` 下 `before-query-once/` 保存原环境文件，`query-once/` 保存独立配置、已使用的批次标记和只读核验程序。该目录不再用于执行，密钥不复用。

- 北京时间 13:12:46 资金查询 `1797397966158-0`，一页一条，回执 `1797397966164-0`；13:12:48 持仓查询 `1797397968208-0`，30 个单行页加一个空成功末页 `1797397969097-1`。本机 Chromium 仅点击一次，页面与同批 GET 回查均显示资金 1、持仓 30。恢复后独立 CLI 回查两项均 `completed`、`published_this_call=false`。
- Redis 查询流 139 → 141，回执流 2360 → 2392，新增 2 条命令和 32 条回执逐条匹配仿真账本原字节、归属与关联。两组 pending/lag 均 0，交易流 35、事件流 2315，末条 ID 均未变。原 35 条非终态、3 条待核对撤单、历史批单拒绝继续保留，本次不据此判断柜台活动委托。
- 本机和公网 HTTP 对照资金原值、页面估值关系及每条持仓的数量、可卖量、更新时间通过。普通页面在临时启用和恢复后均不显示查询按钮，无权限标记，`/access` 均为 404；恢复后本机授权检查通过，临时监听已关闭，公网浏览器账本重读与通知正常。
- 恢复后环境文件与备份逐字节相同。生产账户 6/3/2、其他进程及定时任务不变；原 `degraded` 未变，1 个网关、5 条流提示关注，累计 lag、待处理死信为零。未报撤、未变更账户交易权限。

后续新批次须重新授权，并另备独立目录：

1. 经另行授权后，先备份当前环境文件并核对运行版本、配置权限、TEST 账户范围和收件健康；只替换 `RELAY_TERMINAL_TEST_QUERY_CONFIG` 的路径并用固定程序重启门户。普通本机和公网请求必须无授权标记、无查询按钮、`/access` 为 404。授权不涉及交易开关。
2. [本机操作工具](../tests/README.md#本机单批仿真查询)以目录所有者身份运行隔离 Chromium，进程内代理只对本机指定仿真页和该户查询 API 加密钥，不向浏览器注入密钥，不另开监听端口。先做默认 GET 检查。需再获资金和持仓查询授权才能执行一批；只在本次授权的本机进程中点击，不给常规网页开放。
3. 同目录 `refresh.batch` 为本工具的单批执行标记，不是服务器全局额度或发送凭证。已存在或执行不明，只按原批次检查，不能删标记、换目录或换 ID 补发。确认结果以原命令、回执、账户、位点及终端读数为准；已有历史处置不变。验收后按授权恢复验收前配置路径并仅重启门户，保留全部批次证据。

## 环境切换

下列脚本切换整个旧服务，不用于查看或管理华鑫仿真。华鑫仿真已独立收件，禁止再并行启动指向同一账本的旧 TEST 内嵌同步。

```bash
scripts/switch-relay-env.sh test
scripts/switch-relay-env.sh production
```

脚本先停止当前运行时，再把所选未跟踪配置记录为 `.runtime/active-config.yaml`，并通过统一入口启动。cron watchdog 会沿用该选择，不会在下一分钟悄悄切回另一环境。配置为 `worker.embedded_ledger_sync=true` 时只启动带内嵌同步的 API；配置为 `false` 时启动独立 API 和 worker，避免双消费者。

## 发布验收

1. `scripts/relay-runtime-service.sh status` 的两个进程都必须 healthy。
2. `/v1/status.dependencies.worker=ok` 且 `event_bridge=ok`。
3. `/v1/operations/status` 的 24 条 output stream lag 符合当前时段，不能因拆分出现双消费者或位点倒退。
4. 执行 `RELAY_EVENT_BRIDGE_TEST_CONFIG=config/relay.prod.yaml go test ./tests/integration -run TestLivePostgresEventBridge -v`，只发送专用虚拟账户的临时通知，不写交易账表。
5. 再运行 `scripts/check-readonly-release.py`；生产 `trading_enabled` 必须保持 0。
