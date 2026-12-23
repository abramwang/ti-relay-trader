# relay 交易日流程

更新时间：`2026-12-15`

## 分组任务预检

仅用于显式启动的[回环分组 API](TRADING_API_SCHEMA.md#证券分组任务)。例如，在隔离测试环境核对收盘采集选户及依赖：

```bash
PYTHONPATH=sdk/python:src .venv/bin/python -m relay.jobs.post_close_capture \
  --base-url http://127.0.0.1:19092 --account-id live-001 --check-job-scope
```

下列五类日任务均支持此只读选项。可重复传不同的 `--account-id`，未指定时沿用 `RELAY_ACCOUNT_ID` 或从目录选择全部合格账户；跨实盘组需拆开核对。预检只读目录和分组状态，不调用行情日历、柜台查询、快照、绩效重建或外部告警，不可与 `--persist` 或 `--snapshot-only` 合用。未找到合格账户、依赖异常或旧服务没有分组端点时非零退出。

预检成功说明该批账户的服务依赖检查通过，不证明柜台已登录、行情已齐备或可以执行任务。当前 `execution_enabled=false`，不带预检参数的命令及线上 cron 仍使用旧流程，不能改指分组入口。

## 分组盘前快照

仅在隔离环境验证。分组 SDK 的 `publish_securities_open(report, run_id=..., account_ids=...)` 是单独的写操作，消费已完成刷新、尚未发布快照的 `pre_open_init` 报告和同组归档。它不触发柜台查询，不执行整套盘前任务，预检也不调用它。

1. 核验完整选户、逻辑及原生身份、实际收件流、资金和持仓原查询、刷新时间、分页和末页。刷新开始、回包生成和接收均须在目标交易日北京时间 **09:15 前**。这是分组日初证据的截止点，区别于下文旧任务的运行窗口。缺证据户不写，完整空仓可写，不能用盘中持仓或资金补缺。
2. Meridian 必须明确目标日期是交易日。对前一自然日查询 `previous_or_current_trading_date`，跨周末或节假日取实际上一交易日。按正持仓取该日未复权收盘价，禁止回退前台快照或柜台参考价。日历不可靠或任一所需价格缺失时，整批不写。完整空仓仍须核验日历。
3. 同一事务写入 `open` 资金、持仓和任务结果。日初资产为明确的 `cash_total + market_value`，不重复加回昨日逆回购本金。检查逐户结果，不将 HTTP 202 当成全批成功。已有同日 open 不覆盖，响应不明先查原范围和原编号。

## 分组收盘原始采集

**[P0-1 目标，未接管线上日任务](ROADMAP.md#p0-1-证券实盘与仿真统一接入)。** 复用实盘盘前初始化、收盘采集与估值顺序，先接华鑫普通仿真。服务端按账户任务授权、柜台日与来源拆分执行；不把 TEST 加到实盘任务配置或绩效名单。普通户 15:00 后至 15:30 计划停机前优先取得完整柜台回包；日线晚到可待原始采集落库后再估值，不依赖 OC 持续在线。7×24 不套用这一时间表。无当日完整回包保留缺口，不能用次日查询倒填。

仅在隔离账本验证。新入口消费**已完成刷新、尚未写快照**的分组报告及同账本归档，不接受旧任务已经生成的快照结果。SDK 的 `publish_broker_close(report, run_id=..., account_ids=...)` 是独立写操作，`--check-job-scope` 不调用它。请求和逐户结果见[分组任务](TRADING_API_SCHEMA.md#证券分组任务)。

1. 使用完整选户和新任务编号。按每户两笔原查询 ID 核对实际收件流、逻辑/原生身份、交易日北京时间 15:00 后的采集区间、页数、唯一末页及会话一致性。资金使用原回包观测时刻，批次完成时间不代替资金时刻。
2. 仅有完整资金和持仓证据的账户写入 `broker_close`。缺页、缺字段、正持仓市值与空持仓矛盾等均留错误，不按清仓处理。一户证据不完整不抹掉成功户，但整体任务失败。
3. 所有可发布行与任务报告在同一数据库事务提交。已有快照不覆盖，不删旧行。此步骤没有估值。

## 分组收盘估值与持仓基线

分组 API 和 SDK 已在隔离环境验证。当前仅限同一实盘证券组和原采集的完整选户集合，不接管定时任务。下述 `account_ids` 是当前分组校验条件。统一后由 Relay 按目标户、日期、固定版本定位原始采集集合并在内部验证；不能定位或不唯一则拒绝读取，不向 Chronos 泄露其他账户或要求它补填同组账号。

1. 使用新编号、原采集编号及交易日单独发布 `close`。服务端按持仓证券去重，获取指定日期、不复权的 Meridian 日线。完整空仓不用取价；缺价、重复、串标的或错日均不发布，不借用实时或前日价格。
2. 写入前在同一事务内复核任务、原回包和 `broker_close`，以原资金观测时刻核算在途逆回购本金。原采集失败户不估值，其他已证实账户可发布，整批状态仍为失败。没有可发布户、来源不一致、已有同日收盘快照或写入异常则不提交。响应未知时按日期和编号查该范围的任务报告，不换编号补发。
3. 读取某户历史基线时，每页带原 `account_ids`；核验两份发布报告、同源快照、归档资金和完整持仓。只有 `completeness=complete` 且 `missing_security_means_zero=true` 才能将缺失证券解释为零。历史基线不提供执行许可，不代表绩效、对账或净值已发布。

## 普通仿真按户快照

**跨主机时间校验（12 月 23 日修复已部署）。** 华鑫带连续页号并核实登录身份的查询，按 Relay 本机发送、归档和收件时间核对先后。OC 的原始 `produced_at` 可比发令最多早 1 秒，或比收件最多晚 1 秒；同代次心跳的生成时间也允许最多领先收件 1 秒。保留源时间，不延长盘前、盘后窗口，不放松页序、会话、交易日或心跳间隔检查。旧版无页号快照维持原时间限制。

**[12 月 21 日普通户已上线](RUNTIME_PROCESSES.md#12月21日普通仿真基线发布)，[12 月 22 日盘前采集及发布通过](RUNTIME_PROCESSES.md#12月22日普通仿真盘前采集)，12 月 23 日首次自动收盘采集通过。** 复用上述采集、估值和完整性校验。仅在华鑫普通户的专属 `test_receive_only: true` 收件目录中，对该账户显式设置 `daily_snapshots_enabled: true`。默认关闭。要求账户已启用、网关同号、账本独立；柜台模拟日的 7×24 户、实盘和期货不能设置。保持原来源、库、原生账户及收件位点。主站另须已开启该户[标准读取](ARCHITECTURE.md#主站证券统一读取)。

1. 使用已经完成的「查询资券」操作 ID 或同户原 `refresh` 批次，不能把两次操作的资金和持仓拼接。核对原始指令、回报末页、收件位点及覆盖两查询的登录心跳。心跳顶层和载荷的柜台日必须相符；会话变化、缺证或间隔超过 30 秒拒绝。北京时间 `open` 须在 09:15 前，`broker_close` 须在 15:00（含）至 15:30（不含）内完成。缺少当时的证据不补历史。
2. 本机 `relayctl securities-snapshot` 默认只校验，不写快照、不发 Redis 命令。以下三条是不同阶段的检查示例，均需提供真实的既有来源。前两项检查原始归档，不取估值；最后一项仅核对已发布的采集范围与标的，不证明收盘价就绪。预检不占用编号或预留快照。

```bash
relayctl securities-snapshot -config "$CATALOG" -profile "$PROFILE" -account "$ACCOUNT" -trade-date "$DAY" -run-id "$OPEN" -kind open -batch "$AM_BATCH"
relayctl securities-snapshot -config "$CATALOG" -profile "$PROFILE" -account "$ACCOUNT" -trade-date "$DAY" -run-id "$CAPTURE" -kind broker_close -batch "$PM_BATCH"
relayctl securities-snapshot -config "$CATALOG" -profile "$PROFILE" -account "$ACCOUNT" -trade-date "$DAY" -run-id "$CLOSE" -kind close -capture-run-id "$CAPTURE"
```

3. 仅在另获数据发布授权后，在对应单条命令加 `-publish`。沿用上一交易日盘前估值、柜台原始采集、当日收盘估值的规则；收盘估值可等日线就绪后再做。发布时事务内复核，编号和同户同日同类快照均不覆盖。结果不明先查原编号。不会启用定时任务、策略交易、绩效或改写原始回包。
4. 由主站在内部定位该户批次，客户端只用标准 `positions/baseline` 接口，不传 `account_ids`。缺证时不可将缺行视为零，历史基线不能用于直接下单。见[给 Chronos 的验收口径](CHRONOS_UNIFIED_SECURITIES_HANDOFF_20261221.md)。

### 窗口内采集

**普通仿真日常调度[12 月 22 日已安装](RUNTIME_PROCESSES.md#12月22日普通仿真持仓与采集计划)，[首次盘前采集](RUNTIME_PROCESSES.md#12月23日仿真监控)在修复跨主机时间校验后已用原批次补发布。** 复用 `scripts/trading-jobs-cron.sh` 的固定任务包和校验过的 relayctl，启用时同时指定 `RELAY_SNAPSHOT_CATALOG`（绝对路径）、`RELAY_SNAPSHOT_PROFILE`、`RELAY_SNAPSHOT_ACCOUNT`（保留前导零）。默认不新增任务。启用时需明确批准计划变更，不能用 `pin-release` 偷换时刻、配置路径或账户。只适用于已开快照的普通仿真单户，不加入实盘绩效选户。

另须独立指定支持 `securities-snapshot` 的 `RELAY_SNAPSHOT_CTL_BIN` 和 `RELAY_SNAPSHOT_CTL_SHA256`，安装和执行时均验证。生产绩效的 `RELAYCTL_BIN` 及其摘要保持独立，不向仿真任务回退。

北京时间工作日 09:01、15:01 分别调用下述 `open`、`broker_close` 的 `-collect -publish`，按户共用独立运行锁；实际交易日须经 Meridian 和柜台核实。收盘查询不等于收盘估值，不自动补缺。采集时段仅约束历史快照的来源，**不限制当前持仓读取，也不是 Chronos 联调预约时间**。需要最新持仓时，由调用方直接[主动刷新](TRADING_API_SCHEMA.md#读取与刷新持仓)，不用等候采集或通过任务入口。

**[12 月 21 日工具已部署](RUNTIME_PROCESSES.md#12月21日采集工具发布)，12 月 22 日手动完成一次普通户盘前采集，15:44 已安装后续采集计划。** 在上述同一工具中增加 `-collect`，与 `-batch`、`-capture-run-id` 互斥。仅用于已获快照权限的普通日盘仿真账户。生产作业、7×24、手工入口和策略权限不变。

| 参数 | 柜台查询 | 快照写入 |
| --- | --- | --- |
| `-collect` | 不发。窗口内只读检查占用、Meridian 交易日、收件来源、柜台日和可查询状态 | 不写，`ready=true` 不是预约 |
| `-collect -publish` | 另获授权后，依次查资金、持仓；两次发送前分别核验同户、柜台日和同一登录会话 | 只有本次两条均实际发布、收到完整结果且归档复核通过，才进入对应快照发布 |
| `-batch KEY -publish` | 不发，明确复核已完成的原批次 | 按上述归档流程发布，不覆盖同日同类已发布结果 |
| `-kind close -capture-run-id ID -publish` | 不发 | 使用原 `broker_close` 及当日日线另行估值 |
| `-kind close -capture-run-id ID -verify-prices`（新版） | 不发 | 只读核对原采集范围及 Meridian 当日价格，与 `-publish` 互斥 |

北京时间窗口为 `open` 08:55（含）至 09:15（不含），`broker_close` 15:00（含）至 15:30（不含）。例如按现有日任务节奏在 09:01、15:01 分别预检，不使用 7×24 的模拟日替代普通交易日：

```bash
relayctl securities-snapshot -config "$CATALOG" -profile "$PROFILE" -account "$ACCOUNT" -trade-date "$DAY" -run-id "$OPEN" -kind open -collect
relayctl securities-snapshot -config "$CATALOG" -profile "$PROFILE" -account "$ACCOUNT" -trade-date "$DAY" -run-id "$CAPTURE" -kind broker_close -collect
```

每户固定批次 `daily-YYYYMMDD-open` 或 `daily-YYYYMMDD-broker_close`，不由运行编号决定。复用终端资券查询链路；只在资金查询完整、原组已处理且同会话仍可用时发持仓。收件等待最长 30 秒，受窗口截止限制。已存在的批次只核对，不自动续发第二条、不重复采集；已占用的快照或运行编号在采集前阻断，最终仍在发布事务内复核。

先核对 `collection.asset` 和 `collection.positions` 的状态、消息与 entry ID，再看 `job_status`。顶层 `command_published=true` 只表示本次至少一条确定发出，`null` 表示不能确定，均不代表基线可用。出现 `unknown`、第二条缺失或 `job_status=unconfirmed` 时先核对原批次及运行编号；不要改批次或改用其他入口重试。没有完整来源保留缺口。

### 普通仿真收盘估值

**[12 月 23 日 21:53 已启用普通仿真 00030484](RUNTIME_PROCESSES.md#12月23日普通仿真收盘估值发布)，待首次自然运行。** [调度开关](OPERATIONS.md#固定日任务包)默认关闭。明确启用后，北京时间工作日 17:15 仅执行一次，沿用仿真采集的独立程序、配置、账户和运行锁。任务包以当天上海日期定位原采集，不用当前柜台会话。没有当日同户同来源的已发布采集就失败，不借前日数据，不发柜台查询，不自动重跑。

- 运行编号为 `daily-YYYYMMDD-<账户>-close`，引用 `daily-YYYYMMDD-<账户>-broker_close`。使用 `-kind close -capture-run-id ... -publish`，不传 `-collect`。新固定包向仿真 CLI 子进程标记 `RELAY_SNAPSHOT_TRIGGER=cron`，新版 CLI 据此记触发来源；仅作标注，不参与授权。
- 发布前若要核对行情，用新 CLI 把 `-publish` 替换为 `-verify-prices`。要求当日、不复权、逐标的唯一有效收盘价；空仓无需取价。通过只表示该批次选出的证券通过验价，不保证事务可写。写入仍重新核对原始归档、快照、价格和占用；已有结果不覆盖。若没有任务回写，检查该账户的 `snapshot-<账户>-close.log`，不以空结果推断空仓。
- 任务页区分盘前初始化、盘后采集、收盘估值，估值按真实报告列出来源批次。SDK 0.1.51 使用 [list_job_runs](TRADING_API_SCHEMA.md#证券分组任务) 只读核对；最终持仓仍用 `close` 基线检查完整性。此项不计算绩效、不触发实际清算、不影响次日使用完整的 `open` 调仓。

### 执行前来源核对

**[12 月 22 日已部署到普通仿真收件目录](RUNTIME_PROCESSES.md#12月22日普通仿真来源核对工具)，并非通用工具。** 使用原收件目录、配置与位点。默认的 `test-receipts-review` 仍只查账本；显式加以下参数才只读访问 Redis、校验运行中的收件器。不能混用人工预览参数，不接受 `-execute`，不发柜台查询、报撤或 ACK，不改位点、基线或调度。

```bash
"$release/relayctl" test-receipts-review -config "$release/routes.yaml" -profile hx-paper-receipts -account 00030484 -baseline-sources
```

- 只接受已启用按户快照、网关同号的华鑫日盘仿真收件配置，不接受生产、7×24 或期货。需要已绑定的真实 reply 位点。来源、权限或基础证据无法确认时非零退出，不把失败解释为空账本。
- 查看 `baseline_sources.commands` 的登记、已发未确认、发布及逐笔匹配数；`ledger` 给出未决命令、订单及撤单。旧报撤缺少发送前登记单列，不能推断重复执行或自动补发。
- 候选增量（未部署）：`ledger.unresolved_command_rows` 和 `unresolved_command_groups` 将原未决判定按命令归档日（上海）、流角色、动作和是否见到关联回执分组。按归档行计数，不是委托笔数。关联回执可为部分页、已受理或执行未知，不能作为完结依据；归档日不替代柜台交易日。普通只读账本核对也提供这两个字段。
- `history` 按流列出两条命令流、reply/event/dlq 原文比对结果。历史被移除、PG 归档与 Redis 不同、位点不符、命令组未排空、存在过期时间等列入 `problems`，打印报告后非零退出。没有可对照记录的可选输出列入 `unobserved_outputs`，不能解释为历史从无订单或异常。
- 心跳按最新原文、柜台日及查询就绪规则单独检查。15:30 后普通 OC 计划停止，旧心跳可出现 `gateway_not_query_ready`；保留历史比对结果，等下一窗口复核，不据此重启或更换来源。无差异也不等于全历史连续、所有写入路径已覆盖或获得执行授权。

**跨心跳复核（12 月 22 日已在[普通仿真收件目录部署](RUNTIME_PROCESSES.md#12月22日普通仿真来源核对工具)）：** 逐条比对期间，Redis 可能出现已入账、但首次 PG 只读快照还看不见的新心跳。仅在原检查返回 `hb_not_caught_up` 时复用修订复查的只读视图核对原先看到的 Redis 尾条，报告 `heartbeat_rechecked=true` 表示尝试过复核，不表示成功。须匹配原账本、来源绑定、同户、会话、柜台日、回执位点、心跳 ID 及摘要；真实落后、核对时再次推进或身份变化仍保留问题。报撤、查询和回报历史仍用首次快照，不重发指令。

**候选增量，未部署：** 复用每次核对过的心跳原文，避免重复扫描归档。`heartbeat_recheck_attempts` 只在复核时输出。首次复核仍落后、账本修订未变且 Redis 目标不动时，关闭复核视图，等 250 毫秒后最多再核一次。两次仍未提交报 `hb_not_caught_up`；尾条推进或摘要变化报 `query_boundary_changed` 或更具体的身份、位点错误。不能用后来的新心跳通过本次检查。四笔样本匹配不消除全历史缺口，仍须查看 `problems` 和退出码。

#### 固定查询采样核对

**普通仿真收件目录的 `relayctl`（`cb49317`）已支持，仍为同一只读命令。** 不指定查询时也列出 `trade_archive_day`（首次 PG 视图对应的上海归档日，不是委托交易日）。按单笔、批量和撤单分别列出精确匹配、无登记和发布冲突；批次算一条命令，异常身份另计。全历史 `commands` 和 `ledger` 不截断。复查视图比较同一账本的 `revision_before/after`，变化报 `ledger_revision_changed_during_review`。普通心跳可向前推进，但仅登记未发往 Redis 的新意图也会使本次检查失效。

可用盘前基线中已保存的 `asset_query_message_id`、`position_query_message_id` 或标准查询回执的 `message_id`。仅核对当日资金和持仓时省略最后一行参数；核对四项时额外指定同一户委托、成交查询。**不用 request_id、reply ID 或 Stream entry ID**。不能只给一项、重复 ID 或混用人工预览。

```bash
"$release/relayctl" test-receipts-review -config "$release/routes.yaml" \
  -profile hx-paper-receipts -account 00030484 -baseline-sources \
  -asset-id "$asset_msg" -positions-id "$positions_msg" \
  -orders-id "$orders_msg" -fills-id "$fills_msg"
```

- `sample.queries`：按原请求、动作、账户、物理页数、回执顺序、唯一成功末页和位点核对。缺证不换最新成功批次。`completed_rows=null` 不等于 0；`pages_sha256` 是按原页顺序将每条 `entry_id:原body的小写SHA256` 加换行拼接后取 SHA256。原文保留区间匹配只适用于所选记录，不抵扣较早缺口。
- `sample.window`：所选查询的最早发送时间至最晚本地收件时间（含两端）。请求或末页无法核实时为 null。分别列出窗口内、窗口结束后在首次快照可见的登记、派发、发布、报撤归档、交易回执、事件及 DLQ。各阶段不得相加为委托笔数；有活动要重新核对，不自动重查。
- 时间窗口可用于排查，即使原页没有会话、连接代次或柜台日。对照新鲜心跳，字段缺失或冲突、原文未保留或出现活动会报告问题并非零退出。历史位点错误不抹去已核对的字节匹配，也不能因字节匹配而清除。心跳不补回执身份，Stream ID 不跨流比较。
- `page_indices` 为 `absent`、`contiguous` 或 `conflict`（无法解析时可缺省）。仅在每个成功页都有从零连续的整数 `chunk.index` 时记为连续；混用或跳号拒绝组窗。原始行、采样水位与冻结包含关系仍待证明，`page_coverage_verified`、`economic_inclusion_verified` 仍为 false。见[给 OC 的最小字段清单](OC_HUAXIN_QUERY_EVIDENCE_20261222.md)。

**华鑫 TEST 带编号回报（[普通户部署记录](RUNTIME_PROCESSES.md#12月22日普通仿真编号页收件)，[四笔新查询已通过](OC_HUAXIN_QUERY_EVIDENCE_20261222.md)）。** 接收器保留每条原文，带编号的中间页不单独修改账本。首个有效末页到达时，按原命令归档和登录身份核对整组后在同一事务投影，持仓清理以原命令 `sent_at` 为准。每个原命令下，同回复 ID 同原字节补投不重复投影；`archive_pages` 是物理记录数，`replayed_pages` 单列重复数，页摘要只按首次有效投递计算。跨代次、漏页、同页异文均不可判为完整。旧版不带页号的回报不追认，断开时不继承旧代次。

## 分组绩效读取

仅用于隔离核验，按逻辑账户逐户操作。在分组接口调用 `client.get_performance_scope(account_id=account_id)` 取得 `scope_sha256`。使用待核对的分组清单在本机比对同一户：

```bash
relayctl performance-scope-check -config "$ACCOUNT_ROUTES" -account "$ACCOUNT_ID" -expect-scope "$SCOPE_SHA256"
```

命令只读指定账户所在的 PostgreSQL，不访问 Redis、Meridian 或柜台。退出成功且 `matched=true` 才表示两端[账本归属](ARCHITECTURE.md#证券选户与任务)一致；失败不换配置重试。读[单户绩效](TRADING_API_SCHEMA.md#证券分组绩效)时向 SDK 传同一 `expected_scope_sha256`，即使空结果也须匹配。

这不是复算命令，不给旧 `performance-rebuild` 增加写权限或自动切换账本。分组日任务尚未接管 cron。

## 分组绩效核对

在隔离的分组服务上，先按上节独立核对每个绩效账户的指纹。下例两户参与原始采集，只有一户参与绩效。重复 `--snapshot-account-id` 列出三批快照共用的**全部**逻辑账户，重复 `--scope` 列出实际绩效目标。三项批次号取原发布记录，不按最新一条猜测。

```bash
PYTHONPATH=src:sdk/python python3 -m relay.jobs.performance_plan \
  --base-url http://127.0.0.1:19092 --trade-date "$TRADE_DATE" \
  --snapshot-account-id "$ACCOUNT_ID" --snapshot-account-id "$CAPTURE_ONLY_ID" \
  --scope "$ACCOUNT_ID=$SCOPE_SHA256" --open-run-id "$OPEN_RUN" \
  --capture-run-id "$CAPTURE_RUN" --close-run-id "$CLOSE_RUN"
```

仅一次[只读请求](TRADING_API_SCHEMA.md#分组绩效核对)。同一数据库快照核验账本绑定、盘前发布、盘后采集和收盘估值，逐户对照归档、成本、净值版本和对账记录。不取行情、不接触柜台，不写账或任务报告。

| `plan.accounts[].status` | 解释与后续 |
| --- | --- |
| `preview_candidate` | 原始证据完整，当日没有净值、对账或成本。可用返回的 `inputs.baseline_id` 进入单户预演，不表示计算会成功。 |
| `existing_grouped` | 已有分组暂定首版，存档输入、成本摘要和对账关联匹配。保留原版；记录的预演摘要未重新计算，不代替权威核验。 |
| `review_required` | 查看 `reason`，例如未成功采集、快照证据不符、孤立成本或版本需核对。不补零、不覆盖。 |

退出 0 表示本次核对没有需复核户；2 且有 JSON 结果表示存在需复核户，其他账户的判断保留。参数错误或请求失败时不产生计划，不能按空组继续。结果只代表读取时点；后续预演仍须复核同一组、批次和输入。

## 分组绩效预演

上面的核对命令追加 `--preview` 可按同一份计划逐户试算。只处理 `preview_candidate`，另返回 `previews` 和 `preview_counts`。每户比对完整账本范围、三个批次、收盘基线、开盘估值日及快照摘要。已发布和待复核户不取价；单户 `blocked`（业务阻断）或 `preview_error`（取数失败、证据变化等）保留原因，继续其余户并退出 2。只有 `preview` 提供可供后续复核的 `preview_sha256`，不触发写入。

在上述比对通过后，用[SDK 示例](../sdk/python/README.md#grouped-performance-preview)获取该日完整收盘基线，再对同一户调用 `preview_securities_performance`。传盘前、盘后采集和收盘估值共用的原始账户集合，即便其中部分账户不参与绩效。三次选户不一致时暂不支持预演。接口只算目标户，允许其他户失败，但目标户的开闭盘发布及查询证据必须完整。

预演需访问 Meridian，不向柜台查询。先看 `status`，再分别看 `cost_ledger` 和 `economic_nav` 的状态与质量标记。任一阻断则整体为 `blocked`，不能视为成功；`preview` 也不构成发布凭证。不要把暂定净值、估算成本或空仓解释为已完成权威复算。

## 分组绩效发布

仅供受控的回环证券 API。路由清单的生产证券组 `performance_publish_enabled` 默认关闭，只投影到该组 API；不能给 TEST 或期货组开启。目标账户还须启用且明确参与绩效。不继承旧站点的设置写权限，不启用交易、柜台查询或定时任务。

先核对上节预演，再用[单独的发布请求](../sdk/python/README.md#grouped-performance-publication)传回同一组参数和 `expected_preview_sha256`。服务端重新验证账本、开闭盘归档与采集集合，重取行情并计算。摘要核对来源和拟写入的经济结果，忽略本次计算时钟及新版本编号；摘要本身不授权。行情请求结束后才锁定已读快照等记录。外部行情与数据库并非同一原子快照。

每次仅处理目标户当日的首次发布。成本、暂定 NAV、同日对账在同一事务提交；同内容重交仅复用，已有孤立成本、不同版本或对账已变化时不自动覆盖。响应不明确时按同账户、日期和账本重新读取净值及对账，对照主键、版本、对账 ID 和同日 `details.grouped_preview_sha256`，不能据超时自动补发。未接入旧版修订或权威复算。

### 分组首发与结果核对

单独授权后才可使用 `python3 -m relay.jobs.performance_publish`。沿用[核对命令](#分组绩效核对)的地址、日期、三批编号、完整快照组及逐户指纹，去掉 `--preview`，为每个目标显式提供 `--approve-preview "$ACCOUNT_ID=$PREVIEW_SHA256"` 并指定 `--execute`。未提供目标不能自动加入，指纹与审批的账户集合必须一致。只授权部分户时缩小 `--scope`，不缩小快照组。

- 重新核对和试算，跳过已有版、阻断户和摘要变化户。按户独立提交，不保证多户原子性。回执未知或失配时停止后续发布，只读复查全组，不补发。
- 结果 `report.performance_publications` 分列 `publication_status`（当前账本匹配情况）及 `write_status`（本次操作）。复核原输入、摘要、主键、版本、公式、成本行数和对账 ID；即使已观察到发布，也不将丢失回执算为本次写入成功。已有同版只记 `existing`。
- 默认仅输出报告；另加 `--record-report` 才将报告写入分组任务历史，按绩效子集回读核对。保存与净值不是同一事务，记录不明先查 `report.run_id`，不重新执行发布。仅在各户已核实、请求写入的报告也已核实后退出 0。未切换 cron。

## 净值原子发布

**[线上固定 CLI `b4a0965`](RUNTIME_PROCESSES.md#12月20日历史净值保护发布)** 沿用[12 月 17 日原子发布](RUNTIME_PROCESSES.md#12月17日成本与净值同事务发布)的常规 `relayctl performance-rebuild -persist`，每户每日使用一个可重复读事务。先计算成本、不写行，再计算净值；只有成本为 `calculated/estimated` 且净值为 `provisional/finalized` 时才在同一事务内发布成本、净值和同日对账。阻断不留新增成本，任何一项写入失败整体回滚。仅在提交成功后返回持久化回执。

多日执行时遇到阻断或错误，停止该户后续日期，其他户独立处理。外部行情不是数据库快照的一部分。这不改变独立成本工具、分组发布或 HTTP 接口。旧版 `f0e4105` 的成本独立提交，核验旧任务不能套用新版本的回滚保证。

- 重用净值时按成本桶、证券和交易所核对每一行，忽略计算与写入时间；一致时保留原行及时间。净值内容相同但成本不符、旧成本孤立、已有成本集合或来源改变时，停止本户并核对，不补行、不删除。
- 新净值版本需要改变成本时，如同户已有后续日期成本或净值，停止并评估后续日期的影响。新逻辑不修复旧版已产生的缺口。遇到提交失败或响应丢失不能推定未写，按原回执与读回机制核对，禁止自动重试。

经济净值回执中 `publication=created` 表示新建版本，`reused` 表示内容一致、复用当前版本。只读试算或跳过发布没有该字段。遇到版本冲突，先核对当前净值、T+1 对账及人工审核结果；提交结果不明时先查账，不要仅凭已写入的成本或任务退出码判定净值发布成功。分组预演不走此写入路径。

### 历史版本只读对照

**跨日保护已上线。** 常规 `-persist` 在同一事务快照中先检查同户后续成本或净值。已有后续日期时，拒绝插入原本没有净值的中间日期，或单独修改该日公式、状态、开闭盘经济资产、外部流量、结算调整、日损益、收益基数、日收益率和累计净值。即使成本相同或没有持仓行也检查。失败回滚该日成本、净值及对账，不返回已发布回执；同内容重用和只变来源仍须通过原有成本、版本和审核保护。

对照时 `later_days_require_nav_review` 和 `later_days_require_cost_review` 可同时出现。只看到账本快照中已有的后续记录，不解决跨进程并发写入；人工补算仍须与定时任务互斥，单独核准后续日期的处理范围。该保护不改变 HTTP、分组入口或专项恢复工具。

在已核准的只读检查范围内使用已核验路径及摘要的固定 CLI：

```bash
"$RELAYCTL_BIN" performance-rebuild -config "$RELAY_CONFIG_PATH" \
  -accounts "$ACCOUNT_ID" -date-from "$START_DAY" -date-to "$END_DAY" \
  -preview-chain -compare-current
```

`-compare-current` 必须与 `-preview-chain` 同用，拒绝持久化和重复账户。预演使用只读、可重复读事务，在内存中逐日承接合格的成本与净值。每个 `current_comparison` 直接查同一事务下未被候选覆盖的原账本。外部行情不在该事务内，需保留本次结果，不能把日后重算视为同一份证据。

- `current_nav` 与 `current_reconciliation` 按当前版本主键匹配，不取同日其他版本的对账。`changed_nav_fields` 比较金额、收益、质量及嵌套明细，忽略生成的版本、主键、当前标识、技术时间和预演来源名；没有当前净值时为 null，不解释为零差异。
- `cost_changes` 依据成本桶、证券及交易所列出只在一端存在的行和变化字段，排除计算、写入时间。`has_later_performance` 检查同户所有后续日期，不局限于预演范围。`review_flags` 标记缺失配对、人工审核、非同日观察和后续成本复核等，不是发布许可。
- 比较差异不阻止后续候选的影响分析；试算阻断或查询错误仍停止该户日期链。检查每条 `error`、试算状态、质量标记和后续日期，不能只看退出码或变化行数。

## 时间口径

relay 的业务时间统一使用 `Asia/Shanghai`，即东八区 UTC+8。A 股没有夏令时，后续文档、配置、页面、API 业务字段、报表和 cron 调度都应使用这个时区，不使用容易歧义的三字母时区缩写。

数据库建议继续使用 PostgreSQL `timestamptz` 保存绝对时刻，API 和报表展示时再转换为 `Asia/Shanghai`。Redis 原始消息、前置原始时间戳和 Meridian 原始响应仍保留在 raw 字段，便于审计和回放。

`trade_date` 按 `Asia/Shanghai` 下的 A 股交易日确定。交易日判断和最近交易日回退以 Meridian 的交易日接口为准；如果当天不是交易日，行情查询使用最近一个交易日，交易任务默认跳过写入型流程，只允许显式指定 `target_trade_date` 的只读检查或补数任务。

## 每日主流程

relay 每个交易日需要两个稳定流程：

| 流程 | 建议任务名 | 建议窗口 | 目标 |
| --- | --- | --- | --- |
| 盘前初始化 | `pre_open_init` | 09:01-09:20 `Asia/Shanghai` | 确认交易日、依赖、账户、昨夜位点、初始资金持仓和风险基线 |
| 收盘预结算观察 | 常驻账本同步 | 14:56 起 `Asia/Shanghai` | 策略停止新增交易，继续接收尾单回报并观察 stream lag |
| 券商收盘捕获 | `post_close_capture` | 生产默认 15:01 `Asia/Shanghai` | 不依赖 Meridian，追平订单/成交/费用并固化 OC 最终资金持仓 |
| 收盘后结算 | `post_close_settlement` | `post_close_capture` 成功后 | 从 `broker_close` 补行情并生成正式日终快照、对账和盈亏输入 |
| 每日绩效计算 | `performance_daily` | `post_close_settlement` 成功后 | close 快照成功后，由本机 `relayctl` 发布非阻断成本账/NAV，再记录逐账户质量与发布状态 |
| 权威行情复算 | `performance_canonical` | 17:10-19:10 每 10 分钟检查 | Meridian 16:30 启动、16:40/16:50 校准复验、17:05 状态机截止；三类未复权日线水位到达当日后重算 NAV，保留前后版本并审计差异 |

生产环境默认在交易日 15:01 执行，OC 由部署计划在 15:30 关停。14:56 只是策略侧停止新增交易和预结算观察起点，不直接固化日终快照；15:00 前仍可能出现尾单回报，因此资金、持仓、订单和成交的权威刷新仍在 15:01 统一发起。测试环境可按联调需要手工触发或调整 cron，但配置和日志都必须明确是 `Asia/Shanghai`。

## 绩效任务核验

以下为常规任务的新报告口径。[12月15日晚固定盘后发布程序](RUNTIME_PROCESSES.md#12月15日-e1-发布)，12月16日两户的发布回执和账本已只读核对。尚未切换分组执行，旧报告不回填新证据。

- 12月20日上线：盘后及权威任务中成本、净值两项只读预览各自使用 `RELAY_PERFORMANCE_PREVIEW_TIMEOUT_SECONDS`，未指定时沿用显式 `RELAY_PERFORMANCE_HTTP_TIMEOUT_SECONDS`，两者皆无时为 60 秒。其他请求默认仍为 30 秒；直接运行模块不传 `--preview-timeout-seconds` 时沿用 `--timeout`。发布前先检查复核参数。`accounts[].performance.preview_timing` 记录 HTTP 超时设置及各次调用耗时，非整批时限。预览失败仍独立回读账本，不重试发布。

- [固定盘后发布程序](OPERATIONS.md#固定盘后发布程序)后，两条任务不按源码时间重建。执行前校验失败保留采集和结算，任务失败并报告 `publisher_not_started=true`；盘后逐户 `write_status=not_started`，不把旧发布回执用于本次核对。权威任务在需要写入且未通过校验时停止轮询并要求核对。发布程序成功返回时带回校验过的 `relayctl_sha256`，不据此认定账户已发布。
- 盘后只发布配置名单中本轮 `broker_close` 和 `close` 均成功的账户。流水线持同一绩效锁调用本机 `relayctl performance-rebuild`，随后把同日回执传给 `performance_daily --publication-report`。发布程序异常退出时转入 `--publication-failed`，查看账本、标记写入未知并保留任务失败，不重试。成本与净值的提交范围以[固定 CLI 版本](#净值原子发布)为准。
- `ok` 是任务执行结果。`performance_summary` 保留兼容的试算分类，`blocked` 包含复核异常；`publication_summary.business_blocked/review_errors` 分列业务阻断和复核异常，二者不重复计数。已证实没有资金或交易活动的干净起点才算 `not_applicable`。
- `performance_publications[]` 按所选账户列出当前账本状态 `published/blocked/missing/unknown`。试算超时仍核对账本；只有试算可用且账本明确为空才算 `preview_only`。读取失败、日期错、重复行不是空结果。当前存在不代表本轮写入。
- `write_status` 仅在回执覆盖同日同批、成本已提交、净值主键、版本、状态、公式及行情来源匹配时计 `created/reused`。未要求发布时观察到已有行记 `existing`；其余区分未请求、明确未写、未核验和结果未知。先看账户明细，再看汇总，不能将重叠维度相加。
- 当日缺权威日线时可暂用 Level1 并保留降级标记；历史日期不能降级。Meridian [水位契约](MERIDIAN_POSTCLOSE_READINESS_COORDINATION_20260826.md)要求 `/v1/quality/postclose-reference` 的 schema、目标日、状态及股票、ETF、指数三个未复权日线水位均通过。17:10 首查，之后每 10 分钟至 19:10。未就绪不写净值，超时报告上游阻塞。
- 权威任务独立校验入选资格。仅未发布或明确带 Level1 来源和降级标志的暂定行可进入常规重建；已终审、阻断、来源不明的已有版本不自动改写。记录变更前后主键、版本、净值、盈亏、收益率和差额，默认差额阈值取 50 元和原净值 0.1 bp 中较高者。
- `poll_finished` 表示停止自动轮询，`canonical_completed` 还要求任务成功且所有适用户均已核验，不能与账户问题同时为真。`canonical_verified_accounts` 与 `canonical_unverified_accounts` 分列。绩效默认截止日引用权威任务时，按该账户及当前版本取证；旧报告至少要证明入选、已发布且未阻断。独立的券商账单、授权重建和已终审规则不变。

### 定时复算选户

**[12 月 16 日已部署](RUNTIME_PROCESSES.md#12月16日定时复算选户发布)，待下一次日任务验证。** 12 月 15、16 日 Meridian 水位都已就绪，但权威任务把计划的四户全部传给了严格资格检查，因包含已停用的账户而整批失败。12 月 16 日的普通盘后任务已按采集与结算成功的交集选出两户；一户发布暂定版，一户明确未写。新逻辑只收窄定时任务，不放宽资格或修改手动指定账户的行为。

1. 保持原交易日、水位和固定发布程序校验。定时入口持有与盘后发布共用的绩效锁；锁忙不启动、不写标记。非交易日无需当日盘后报告。水位就绪后，脚本用 `--post-close-report` 指定本机 `performance_daily.json`，与同日唯一 `trigger=post_close_success` 的成功记录核对批次号、生产证券范围、发布程序摘要、户集及逐户回执；不能借用权威复算自身的质量报告。历史窗口已满、来源不明、试跑或结果未知时停止并转人工复核。
2. `post_close_scope` 记录 `run_id`、原报告 `report_sha256` 及 `configured_account_ids / selected_account_ids / deferred_account_ids`。计划名单是上限；盘后实选须是其非空子集，任何越界或重复均拒绝。未入选账户仅列为推迟，不记成发布或核验成功。重新检查实选账户当前资格；不因停用、缺快照等改变原批次或恢复权限。
3. 仅对确认未写且仍为空、或原暂定版主键和版本未变化且符合 Level1 降级条件的行考虑重算。费用、成本和估值阻断照常保留。写前任一候选版本不符则整批停止，已核验的权威版本不重写。
4. 定时脚本只读本次新报告。`performance-canonical-YYYYMMDD.done` 表示实选账户核验通过，`.review` 表示需核对，`.skipped` 表示不适用。标记绑定日期、排序去重后的计划集合及盘后报告摘要。摘要或名单变化、旧标记范围不明、数据库已有终态但无法证明同批完成时停止，不按成功跳过或自动重跑。发布未知时核对回执、账本及任务记录，不删除标记换取重发。

## 盘前初始化

`pre_open_init` 的建议步骤：

1. 从 Meridian 交易日接口解析 `target_trade_date`；非交易日默认跳过写入型初始化。
2. 检查 `/v1/status`，确认 PostgreSQL、Redis、事件流、行情代理、订单服务和自动刷新处于可用状态。
3. 检查 `stream_checkpoints`，追赶前一晚遗留的 `reply/event/hb/dlq`，避免开盘后先处理历史积压。
4. 加载账户路由，确认 `enabled`、`trading_enabled`、`broker_id`、`gateway_id`、`stream_prefix` 与当日运行计划一致。
5. 对每个启用账户执行资金、持仓、订单、成交查询刷新，将柜台当前状态合并到 PostgreSQL 账本。
6. 写入 `asset_snapshots(open)` 日初资产快照：现金沿用 OC 盘前查询，正持仓按 Meridian 上一交易日未复权日线收盘价估值，汇总为 `net_asset = cash_total + market_value`，作为当日绩效的 open-to-close 分母，并用于识别逆回购回款、隔夜清算、占款释放和资金划转等隔夜调整。任一正持仓缺少前收盘估值时，该账户 open 快照失败关闭，不得把现金余额误写为总资产。
7. 校验前一交易日仍未终态的订单；如仍有 working 状态，标记为盘前异常，交由人工确认或前置补充查询。
8. 建立当日风险基线：可用资金、可卖持仓、昨仓、冻结资金、冻结持仓、标的价格精度和涨跌停参考数据。
9. 写入任务运行记录，记录交易日、账户数、依赖状态、刷新命令回执、日初资产快照、异常摘要和完成时间。

盘前初始化不应主动发送交易委托。它只做依赖检查、账本追平、账户基线和风险输入准备。

## 12月20日只读复核

12 月 17、18 日的盘后采集、结算和定时权威任务均有成功执行记录。两次权威任务均关联同日 `post_close_success` 的批次号，选户集合一致（不依赖顺序），两阶段使用[已固定的同一 CLI](RUNTIME_PROCESSES.md#12月17日成本与净值同事务发布)。两天都停止自动轮询，`canonical_completed=false`，不代表两户全部通过。

| 交易日 | 债享 | 富盈 | 预览异常账户数（盘后 / 权威） |
| --- | --- | --- | --- |
| 12-17 | 暂定 v1 → 权威日线暂定 v2，692 行成本 | 成本前序缺口，未写 NAV | 1 / 2 |
| 12-18 | 暂定 v1 → 权威日线暂定 v2，578 行成本 | 前序成本和 NAV 缺口，ETF 资产包含及私有清算覆盖未验证，未写 NAV | 1 / 0 |

债享两日的 v1、v2 回执与账本主键、版本和当日对账一致。预览有触及 30 秒 HTTP 超时的记录，不推断发布失败或断言慢点在某个下游。本次发布只分离预览等待时间并记录耗时，未修改公式、补算历史或写回报告。

原采集报告中两户每日费用均只统计首 500 条。上线后按交易日只读遍历 14 页，计数与独立账本聚合一致：12-17 债享 868/869、富盈 2922/2926；12-18 债享 698/699、富盈 1582/1590（费用及关联均完整 / 全部费用记录）。计数不表示费用金额、净值可用性或柜台数据完整性。

### 持仓摘要分页

日任务的当前持仓摘要和刷新等待采用同一账本分页读取，固定每页 500 条、`enrich=false`。检查账户、查询范围、回显偏移、条数和跨页证券身份，完整结束才记录 `positions_scope=ledger_pages_complete`、行数、最新更新时间及每页请求号/条数。读取失败或分页冲突记 `unavailable`、行数为 null，不能以已读部分或零行满足刷新等待。完整空页仍需按原规则核对资金与查询终态。

当前账本遍历不保证跨页原子性，最新更新时间也不证明全部持仓来自同一柜台查询。服务端保存快照时已有独立遍历，正式收盘估值仍使用 `broker_close`。12月20日只读比对两户，分别 500+77、500+100 条，与各自一次大页读取一致，不回填旧报告。

### 委托成交摘要分页

[12月21日已发布](RUNTIME_PROCESSES.md#12月21日任务分页与成交差异发布)。日任务从同户同日历史账本依次读取委托和成交，`--query-limit` 改为单页大小（最多 500），不再限制总计。每页传 `enrich=false` 跳过行情名称补全。`queries.orders.pages` 和 `queries.fills.pages` 仅记录已校验页的请求号、行数。达到接口上限的满页必须继续，整倍数要读到末尾空页。范围漂移、重复身份、缺页、终态证据冲突或读取失败时，对应范围为 `unavailable`、数量为 null，不显示已读小计。

只有完整遍历才记 `orders_scope/fills_scope=ledger_pages_complete`。委托按账本有效终态统计；有同批采集与委托、成交查询依据的 `day_end_expired` 才计入当日失效，`pending_review` 仍列未终态，两类各保留最多 20 个示例编号。旧报告的 `sample` 仍为样本。账本完整分页不保证跨页原子性或柜台所有原文已入账，不能替代下方采集覆盖核对、结算快照或交易基线。

12月21日自然任务只读复核：盘前、盘后均使用固定任务包 `4778eb1`，盘后发布器为 `b4a0965`。两户持仓盘前分别 500+77、500+100 行，盘后捕获和结算分别 2、70 行。费用完整/总计为债享 581/582、富盈 1023/1023。采集摘要每户委托、成交均只取 500 行，正式结算分别为债享 582/1201、富盈 1040/2590，未终态共 0，当日失效 1。差异是摘要上限，不回填原报告。上线后核对新任务各页及结算来源，后续回报变化须独立核实。

成本/NAV 预览耗时分别为债享 16584/26901 ms、富盈 26/17114 ms，均未触及 60 秒上限。盘后仅债享发布暂定净值，富盈前序成本和净值仍缺，ETF 资产包含与私有清算覆盖未验证。此处不是权威行情轮询结论。

### 空账户排除条件

仅当成本和 NAV 试算分别通过账户与日期核对、有干净起点及无正净值标记，且各项事实明确为零，才可列为 `not_applicable`。核对资金原字段、完整持仓、当日委托与成交的无续页空结果、成本数量、开闭盘经济 NAV、现金流、逆回购和 ETF 清算。缺项、复核出错、非零活动或费用不完整时保留 `blocked`，双标记不足以证明空账户时记 `empty_account_unproven`。发布与账本回读仍独立判断，不能因此跳过失败户或重试写入。

## 收盘后结算

盘后流水线的建议步骤：

1. 14:56 起停止策略侧新增交易，或将账户切换为只读/人工确认状态；常驻账本同步继续接收尾单回报。
2. 等待 Redis `reply/event` 流短时间稳定，并持续消费到最新 checkpoint。
3. `post_close_capture` 对每个启用账户重新查询资金、持仓、订单、成交和费用；这一阶段只依赖 OC、Redis、Relay 和 PostgreSQL，不依赖 Meridian。委托和成交参见[摘要分页](#委托成交摘要分页)。`fees_scope=ledger_pages_complete` 表示已读完同户同日账本费用分页，`queries.fees.pages` 保留每页请求号和行数。`fees_count` 是独立费用记录数，`complete_fees_count` 要求费用及关联均完整。分页异常、重复身份或完成标识不明为 `unavailable`，未请求为 `not_requested`，两者计数均为 null；只有完整空页才报 0。该统计不证明跨页事务一致、柜台费用已结清或绩效可发布。
4. 将订单状态更新到终态；仍未终态的订单写入异常列表，供人工复核。
5. 先写入 `asset_snapshots(broker_close)` 和 `position_snapshots(broker_close)`，记录实际券商捕获时间；行情故障时到此即可安全结束并等待补跑。
6. `post_close_settlement` 从 `broker_close` 读取资金持仓，补充 Meridian 行情后写入正式 `close`，并将持仓市值与当日逆回购本金应收聚合回资产快照；不再查询 OC，也不读取可能已被次日覆盖的 current positions。逆回购只补成交时间不晚于 `broker_close.captured_at` 的本金，晚于资金快照的成交不能叠加到尚未扣款的旧现金；利息不使用预估值提前入账。`broker_close` 始终保留 OC 原始资金/持仓字段，派生快照的 `raw_payload` 同时保存原始值、估值值、估值来源和估值交易日。
7. 生成对账输入：柜台查询摘要、Redis 原始消息窗口摘要、relay 标准账本摘要和 PnL 输入摘要。
8. 运行盘后对账，记录 `reconciliation_runs`、`reconciliation_inputs` 和 `reconciliation_breaks`；差异可通过 `/v1/reconciliations/breaks` 查询。
9. 为盈亏统计准备输入并输出结算报告；正式结算成功后再触发 `performance_daily`。
10. Meridian 权威日线水位到达后运行 `performance_canonical`，生成可审计的新 NAV 版本并记录与 Level1 provisional 的差异。

任务完成状态不等于所有账户都已通过。`GET /v1/reconciliations/review-report?trade_date=YYYYMMDD` 会把同日盘前、盘后 `job_runs.report_json` 与 `reconciliation_breaks` 聚合为账户级复核报告：展示日初/日终资产、持仓、订单、成交、未终态订单、开放差异和快照阻断原因，并给出 `passed`、`attention`、`blocked` 或 `pending` 结论。未传日期时，非交易日自动读取 Meridian 返回的最近交易日；`/jobs` 支持按交易日查看并导出该 JSON 报告。

A 股普通二级市场委托为当日有效。尾盘集合竞价期间无法主动撤单时，OC 的最终查询可能仍如实返回 `business_type=S + gateway_status=working + adapter_status_name=queued`；收盘后柜台自动失效且不再补发撤单回报。Relay 保留订单原始 `working/queued` 字段，不伪造柜台事件；在 15:00 后的 close 对账和绩效质量层将其归为 `day_end_expired`、等效 `cancelled`，记录 `terminal_time_basis=A_share_trading_day_close`，并把对应 `non_terminal_order` 差异保存为 resolved，而不是要求 OC 补终态。

收盘后结算可以拆分为多个 Python job，但外部状态上应能看到一个完整的 `post_close_settlement` 批次。

### 盘后采集覆盖核对

12 月 16 日[已发布生产 API](RUNTIME_PROCESSES.md#12月16日盘后采集覆盖核对发布)。`GET /v1/reconciliations/review-report` 和 `/jobs` 的“账户级人工复核”共用 `accounts[].close_coverage`。仅检查现行华鑫实盘普通路由；仿真、期货和分组任务不接管。GET 不触发柜台查询。核对结果随账本变化重算，导出 JSON 时保留报告日期和批次。

1. 按账户与交易日绑定已发布的 `broker_close`、对应任务、原全户查询及回包，在单户 PG 只读一致性事务中核对。`capture_run_id` 是原始采集批次，不取最近一次手工刷新。资金来源不明时不输出覆盖计数，以 `issues[].source=close_coverage` 单列原因。
2. `cash.observed_at` 取与资金回包匹配的柜台时钟，不用快照写入时间；`fill_reply.observed_at` 取成交查询末页生成时间；`fees.observed_at` 是原费用页和明细中最新的 `fee_as_of`，不代表每笔费用均已齐备。成交或费用页无法核验，则对应对象为 `null`，不影响其他可核验项。
3. 比较账本逐笔 `matched_at`，严格晚于各自时点的笔数为 `later_fills`，按委托去重为 `later_orders`。同一笔成交可能晚于多个时点，不能把三组数相加。汇总、缺少身份或时间无法证明的记录单列 `unverified_rows`，不按到达时间推算成交。没有可用毫秒时间戳时，核对原事件或原成交页的业务时间。
4. `fill_reply.ledger_only/reply_only` 按同户同日的委托号及成交号双向比对，不是量价或现金核销。`fees.orders_without_complete_fee` 统计本批没有完整、已关联且不早于该委托最后成交的订单级费用的委托数，不把缺费当零；不能代替绩效侧对其他费用来源的核验。
5. 发现缺口时，结算后原本可通过的账户变为 `attention`，`pending` 和 `blocked` 优先。任务状态、原快照、持仓基线、净值、交易权限及检查点均不修改。不自动补查、补算或改写账本；没有发现缺口也不证明具备实时交易基线或已完成最终清算。

**[委托核对码](RUNTIME_PROCESSES.md#12月17日盘后委托核对码发布)**：在同户同日按完整 `gateway_order_id` 汇总有可信成交时刻的记录。`timing_or_fee_orders` 是任一时点晚到或费用不全的去重委托总数，单纯身份差异和时钟不明不加入此项。`order_samples` 按末笔成交时间降序、同刻按原委托号升序返回前 10 笔，无样本省略。`check_code` 沿用 Chronos 口径：对原委托号 UTF-8 字节取 SHA-256 小写十六进制前 12 位。仅用于定位，不保证唯一，不能据此关联、去重或下达指令。

- `last_matched_at` 是该委托最后可信成交时刻。`fills_after_cash`、`fills_after_fill_reply`、`fills_after_fees` 仅列正数，三组可能重叠，不能相加。没有可信成交页或费用页时对应统计不可用，以父级 `fill_reply`、`fees` 是否为 `null` 为准。
- `fee_gap=no_complete_fee` 表示本批无完整关联的费用记录，`before_last_fill` 表示本批最新的完整费用仍早于末笔成交。费用页不可核验时不推测缺费。任务页展开异常摘要可查看样本；导出与接口共用同一份报告。

隔离验证：`RELAY_TEST_BASELINE_PATTERN='TestDayOrdersPostgres|TestCoverage' bash scripts/test-position-baseline-postgres.sh`、`go test ./internal/api -run TestDailyReview`、`node --test tests/unit/job_status.test.cjs`。上线后按 [Chronos 对照样本](CHRONOS_READONLY_RESPONSE_20261216.md#回购与费用)只读核验同日两户的资金、成交和费用时点以及不同的成交/委托笔数。

### 成交查询独有行

[12月21日已发布](RUNTIME_PROCESSES.md#12月21日任务分页与成交差异发布)。仅对已核验的原成交查询按完整委托号和成交号排除匹配行，匹配不要求成交时刻可用。`fill_reply.reply_only` 是剩余行数，非零时附 `reply_only_orders`（去重委托数）和 `reply_only_samples`（按行数降序、完整委托号升序，最多 10 笔）。每笔只显示 `check_code` 和 `rows`，正数时另列 `etf_purchases`（E/P）、`etf_redemptions`（E/R）、`missing_symbol`（证券代码为空或缺失）。字段可以重叠，不相加；不推断成交金额、交收或柜台错误原因。旧版本无明细时仍看原计数。

**12 月 21 日只读对照**：富盈当日两条流的异常分别指向 13:31 的成交事件、15:01 的成交回包。两个采集账户各五项查询终态均成功，检查点零积压不代表每行都能入账。富盈完整回包 2592 行，2590 行普通买卖与账本按双编号、量和价匹配。另 2 行为不同委托的 E/P，证券代码空，事件与其中一行的双编号、量价及原时刻一致，不作为第 3 行。债享 1201 行的双向身份差异均为 0。

部署后只读核对两个核对码与原始归档一致。12 月 23 日[券商五表专项核对](OPERATIONS.md#历史检查点专项复核)已确认两行均为申购替代现金划出。成交与交割中两行均为零份额，实际申购份额已在另外的划转记录中；95 条划转与两条现金行分别核对。不补证券代码或重复扣款。后续仍需 OC 区分原生申赎明细类型；当日划出不证明最终退补或全部历史成本已闭合。

### 盘后委托自动完结

委托查询、交易终端和新撤单校验复用 `day_end_expired` 口径，增加逐笔证据核对。实盘只读现行华鑫普通账户的 `post_close_capture`，不接管分组任务。实盘仅覆盖收盘前创建的普通股票当日排队单，代码范围见 `internal/orderflow/day_orders.go` 的 `ordinaryDayStock`。不用于期货、回购、基金、跨日或无法确认适用范围的委托。普通仿真适用范围另见下文。

- **触发**：按上海时间，交易日 15:00 后从该户已发布的 `broker_close` 反查同批报告、全账户委托与成交查询命令、原始回复及成交账本。读时计算，不依赖行情估值，不写回订单或触发 OC 查询。终端从已有状态轮询发现采集结束后重读账本。仅到达固定时刻、列表中缺单或进程离线都不能证明完结。
- **身份**：交易明细使用柜台资金账号时，只认同批资金查询与 `broker_close` 观测时刻一致的原生账号，不能按前后缀猜测。仅柜台资金时钟沿用日任务最多提前 2 秒的容差，仍须在 15:00 之后；本地命令和收件时间不放宽。
- **结果**：柜台明确终态优先。除 `working/queued` 外，华鑫 `partially_filled/dealt`（状态码 `-8`）须核对真实成交逐笔一致且有剩余。核对一致且当日失效的委托，Relay 将有效状态记为 `cancelled`：零成交显示“已撤”，部分成交显示“部成部撤”，只将未成交余量计入撤余。退出活动和可撤列表，服务端拒绝再撤。
- **成交依据**：没有成交回报，不得因收盘、委托消失或剩余量变化推断成交。例：委托 1000 股，核实成交 300 股，收盘撤余 700 股，成交量仍为 300 股。保留柜台原始状态和数量，单列 `day_end_expired` 原因、时间和批次；不发送撤单、不伪造柜台回报、不计入主动撤单次数。
- **例外**：查询不完整、执行未知、撤单待确认、身份或数量冲突时保留原状态，终端标记“待核对”。不据此释放冻结或消除未决责任。原始委托、回报和采集报告保留，迟到回报在下次读取时重新判定，不另写一条虚拟终态或修正流水。盘后报告的异常汇总仍沿用既有规则。
- **验证**：隔离库回归 `RELAY_TEST_BASELINE_PATTERN=TestDayOrdersPostgres bash scripts/test-position-baseline-postgres.sh`。上线后只读核对真实批次、原始查询、当日与历史列表的有效状态和终端撤余；检查同号跨日隔离、原始订单不变、无新增主动撤单记录。真实样本不足时保留待验收，不为验收补单。

#### 华鑫普通仿真

普通日盘使用相同的北京时间 15:00、撤余算法、有效状态筛选与分页。仅限固定 TEST 华鑫单户路由，`counter_trade_date=true` 的 7×24 账户不按自然日收盘。除普通股票外，普通仿真纳入证券二级市场 `S` 类的沪市 5 与深市 15 开头的场内基金代码，包括 ETF 买卖；不含申赎和划转。

- 仿真未运行实盘收盘采集。以同账户、同交易日、同委托最新真实订单事件及对应的 Stream 归档、逐笔成交、撤单和执行未知记录核对，标识 `basis=simulation_day_rule`。不能仅凭日期、受理回执或委托消失推断已撤。无事件、最新事件冲突、非当日有效或撤单待核对时不转终态。
- 不改柜台原始状态、资金可卖或命令责任，不制造撤单、成交、SSE 事件或收盘基线。交接工具 `test-receipts-review` 继续核对**原始**非终态和命令，不将日单失效认作柜台撤成或收件已结清。交易终端在收盘状态变化时重读账本；单笔、一键撤单都排除失效委托。
- 隔离验证沿用上面的 `TestDayOrdersPostgres` 模式，同时运行 `TestDayOrdersPostgresPaper`。覆盖零成交、部成撤余、盘中、分页、迟到成交、撤单未决、事件冲突、非当日有效和 7×24 排除。[12 月 21 日上线后](RUNTIME_PROCESSES.md#12月21日华鑫仿真盘后收尾发布)已核对当日、历史、已撤和工作中筛选。

## 配置建议

当前已实现五个交易日 Python 任务入口：

```bash
PYTHONPATH=src:sdk/python python3 -m relay.jobs.pre_open_init --base-url http://relay-trader.quantstage.com
PYTHONPATH=src:sdk/python python3 -m relay.jobs.post_close_capture --base-url http://relay-trader.quantstage.com
PYTHONPATH=src:sdk/python python3 -m relay.jobs.post_close_settlement --base-url http://relay-trader.quantstage.com
PYTHONPATH=src:sdk/python python3 -m relay.jobs.performance_daily --base-url http://relay-trader.quantstage.com
PYTHONPATH=src:sdk/python python3 -m relay.jobs.performance_canonical --base-url http://relay-trader.quantstage.com
```

需要把任务状态写入 9092、`/v1/status` 和 `/jobs` 时，增加 `--persist`：

```bash
PYTHONPATH=src:sdk/python python3 -m relay.jobs.pre_open_init --base-url http://relay-trader.quantstage.com --persist --trigger cron
PYTHONPATH=src:sdk/python python3 -m relay.jobs.post_close_capture --base-url http://relay-trader.quantstage.com --persist --trigger cron
PYTHONPATH=src:sdk/python python3 -m relay.jobs.post_close_settlement --base-url http://relay-trader.quantstage.com --target-date YYYYMMDD --persist --trigger post_close_capture_success
RELAY_TARGET_DATE=YYYYMMDD RELAY_PERFORMANCE_ACCOUNT_IDS=APPROVED_ACCOUNT_LIST scripts/run-canonical-performance.sh
```

`pre_open_init/post_close_capture/post_close_settlement` 共享以下日流程和快照约束；其中账户刷新只由盘前初始化和券商收盘捕获执行，正式结算复用已固化的 `broker_close`：

1. 检查 `/v1/status`。
2. 盘前和正式结算通过 Meridian 交易日接口解析目标交易日；`post_close_capture` 直接使用东八区目标日期，Meridian 不可用不会阻断 OC 查询。若 `/v1/status` 已明确返回非交易日，可正常跳过。
3. 非交易日默认跳过账户刷新，返回 `ok=true, skipped=true`。
4. 先向所有启用账户发布资金、持仓、订单、成交刷新命令，再进入等待阶段；单账户异常不会阻塞其它账户发出查询。
5. 所有账户共享一个最多 60 秒的新鲜度等待窗口，生产 cron 当前放宽为 180 秒；轮询 Relay 本地账本，直到资产和持仓的 `updated_at/captured_at` 晚于本轮刷新开始时间。OC 明确返回 `BROKER_NOT_READY` 时，每 5 秒只重发失败的查询步骤；业务拒绝、协议错误和其他失败仍立即阻断，不按账户分别累计等待时间。
6. 读取本地账本快照摘要，统计资金、持仓数、订单数、成交数和未终态订单。
7. 输出 JSON 报告，可通过 `--output` 写入文件。
8. 若某账户资金/持仓刷新未确认，则该账户进入 `snapshot_blocked_accounts`，不参与本次 open/close 快照落盘，避免把早盘或旧持仓固化为日终持仓。
9. `pre_open_init` 会调用 `/v1/settlements/snapshots`，按目标交易日写入 `asset_snapshots(open)` 和 `position_snapshots(snapshot_type=open)`。
10. `post_close_capture` 写入 `broker_close`；`post_close_settlement` 使用 `input_snapshot_type=broker_close` 写入 `close` 和 `reconciliation_runs`。前者负责查询 OC，后者不再查询 OC。
    - 多账户快照最多并行处理 3 个账户，open/close 调用使用默认 60 秒独立超时。
    - 故障恢复可在确认资金/持仓账本仍是原任务数据后使用 `--skip-refresh --snapshot-only --snapshot-captured-at '<RFC3339 +08:00>'`，按原始业务时间幂等补写；恢复模式不读取当前订单成交、不做当前行情重估，也不写 reconciliation。
    - 若盘中账本已被后续查询覆盖，只能从 PostgreSQL raw archive 按原 `origin_message_id` 恢复。持仓与资金证据必须分别验收；仅有盘前持仓时允许恢复 `position_snapshots(open)`，但不得用盘中资金倒填 `asset_snapshots(open)`，绩效继续以前收盘经济资产回退并保留缺失质量标记。
11. 传入 `--persist` 时，将报告写入 PostgreSQL `job_runs`，并在 `/v1/status.job_runs` 展示最近运行摘要，同时可在 `/jobs` 查看任务时间线、状态、耗时、错误摘要和完整 report JSON。
12. `/v1/status.trading_day.phase` 在 Meridian 明确当前日期不是交易日时返回 `non_trading`，不再按本地时钟误显示 `continuous` 或 `post_close`。
13. 任务结束后按报告聚合外部告警：任务失败或快照阻断为 `critical`，单账户异常为 `warning`；刷新超时、阻断账户和错误摘要写入 `relay.alert.v1` Webhook。非交易日正常跳过和 dry-run 不发送，投递结果回写同一条 `job_runs`。

示例配置：

```yaml
service:
  timezone: "Asia/Shanghai"

jobs:
  pre_open_init:
    enabled: true
    schedule: "1 9 * * 1-5"
  post_close_capture:
    enabled: true
    schedule: "1 15 * * 1-5"
  post_close_settlement:
    enabled: true
    trigger: "job_success"
    depends_on: "post_close_capture"
  performance_daily:
    enabled: true
    trigger: "job_success"
    depends_on: "post_close_settlement"
  performance_canonical:
    enabled: true
    schedule: "10 17 * * 1-5"
    upstream_schedule: "30 16 * * 1-5"
    ready_deadline: "17:05"
    retry_until: "19:10"
```

cron 部署时建议设置：

```cron
CRON_TZ=Asia/Shanghai
TZ=Asia/Shanghai
```

后续如果迁移到 systemd timer、Airflow 或其他调度器，也必须显式设置 `Asia/Shanghai`，不要依赖主机默认时区。

## 后续落地项

1. 为通用 Webhook 配置真实内部接收端，并在交易日验证失败重试、幂等去重和接收端展示。
2. 将日任务、API、worker 拆分为独立部署单元并补齐发布回滚检查。
