# relay 交易终端

更新时间：`2026-12-08`

## 目标

`/trade` 是面向手动联调和交易运维的成熟交易软件风格测试终端，用来补充 `/api-console` 的接口级测试能力。

它重点覆盖订单具备持续推新、状态刷新和撤单回报的使用场景：

1. 多账户切换。
2. 资金、持仓、订单、成交统一观察。
3. 手动单笔下单。
4. 从委托表直接撤单。
5. 订单状态变化高亮。
6. 委托详情、状态轨迹、原始 JSON 和成交执行记录查看。
7. 券商测试环境批量下单、逐行校验和批次发布结果查看。

## 当前入口

### 委托来源筛选

2026-12-09：期货终端的“委托”页新增“仅显示本系统订单”，默认勾选；取消勾选恢复当前视图的全部记录。实时回报和查询事实均应用该开关，并显示隐藏数量。选择按页面入口保存在浏览器本地，刷新及账户/页签切换不会重置；浏览器禁用存储时仍可在当前页面使用。

本系统身份取自后端已核验的 `local_orders`（原报单登记、发布及关联事件），按账户、交易日、`gateway_order_id` 精确匹配；不靠编号前缀、当前会话、柜台 SysID 或事实“已映射”状态猜测。未证明属于本系统的外部/待关联记录可隐藏，未获得委托回报的请求继续在“报撤命令”查看，不补造订单。

仅过滤显示，不修改查询覆盖计数、原始回包、日志、持仓、成交、告警统计或交易权限；筛选后为空不表示柜台无委托。先保留原委托的操作目标，再筛选/排序/分页，避免撤错单；查询事实仍没有撤单入口、不升级为业务快照。

126项JS回归（含110项期货）、当前源码及线上基线的网页Go测试和当前网页 `go vet` 通过。合成混合来源和公网真实数据分别完成1600/1024/390/320宽度的筛选、分页、刷新保持与无横向页面溢出验证；公网31条本系统委托保留，历史查询事实30条在开启时隐藏、关闭时完整显示，覆盖计数不变，全部浏览器写请求为0。截图与结果在忽略目录 `outputs/ui/futures-order-filter-20261209/`；可复跑：

```bash
node --test tests/unit/futures*.test.cjs
python3 tests/integration/futures_order_filter_smoke.py --url http://127.0.0.1:19309/trade
python3 tests/integration/futures_order_filter_smoke.py --url http://relay-trader.quantstage.com/futures-test/ --live
```

浏览器脚本需安装Playwright，第一条浏览器命令要求已运行隔离网页服务（使用 `tests/fixtures/futures_terminal_ui.yaml`，所有API为浏览器合成响应）；`--live`只读实际API，两种方式均拦截所有写请求。上线仅沿既有生产API基线替换三份网页文件并重载API（PID2877741），生产worker、TEST执行/收件器及OC未动；无环境切换、迁移、结算或报撤。生产仍为6配置/3启用/2可交易，既有degraded状态未因本次页面验收消除。

### 访问地址

```text
http://relay-trader.quantstage.com/trade
```

该页面在文档门户模式下直接同源调用 `/v1/*` API。9092 使用未跟踪 `config/relay.prod.yaml` 连接生产 PostgreSQL/Redis；当前账户启停及交易权限以服务端配置和 README 恢复卡片为准。独立 `/futures-test/` 通过受限同源代理连接 TEST 后端，不切换生产主服务。测试/生产选择由服务端配置和启动护栏控制，浏览器与 SDK 不携带环境凭据。

独立测试终端的浏览器标题及左上角名称均为“relay期货量化交易系统”，只读/可交易模式一致；TEST及只读标记在名称下方，窄屏保持完整显示、不与右侧环境标签重叠。生产 `/trade` 标题保持“Relay Trader - 交易终端”，左上角仍为“Relay Trader”。

## 实现结构

交易终端不复用文档门户的普通文章外壳，而是全屏工作台模板：

| 文件 | 说明 |
| --- | --- |
| `cmd/relay-docs/web/templates/trade_terminal.html` | 全屏交易终端页面结构 |
| `cmd/relay-docs/web/static/trade-terminal.css` | 交易终端布局、配色、表格、状态和细节面板样式 |
| `cmd/relay-docs/web/static/trade-terminal.js` | 页面状态、API 调用、轮询刷新、下单、撤单和渲染逻辑 |
| `cmd/relay-docs/web/static/echarts.min.js` | 本地 ECharts 运行时，用于交易测试分钟 K 线、买卖点标注和绩效净值/回撤主图 |

Go 侧只负责 `embed` 打包、`/trade` 路由和 `/assets/` 静态资源暴露。

## 当前 API 接入

| 能力 | 接口 |
| --- | --- |
| 服务状态 | `GET /v1/status` |
| 账户列表 | `GET /v1/accounts` |
| 账户别名更新 | `PATCH /v1/accounts/{account_id}/alias` |
| 资金读取 | `GET /v1/accounts/{account_id}/asset` |
| 持仓读取 | `GET /v1/accounts/{account_id}/positions` |
| 订单读取 | `GET /v1/orders?account_id=...` |
| 成交读取 | `GET /v1/fills?account_id=...` |
| 手动下单 | `POST /v1/orders` |
| 批量下单 | `POST /v1/orders/batch` |
| 撤单 | `POST /v1/orders/{gateway_order_id}/cancel` |
| 资金刷新指令 | `POST /v1/accounts/{account_id}/asset/refresh` |
| 持仓刷新指令 | `POST /v1/accounts/{account_id}/positions/refresh` |
| 委托刷新指令 | `POST /v1/accounts/{account_id}/orders/refresh` |
| 成交刷新指令 | `POST /v1/accounts/{account_id}/fills/refresh` |
| 实时事件流 | `GET /v1/events/stream?account_id=...` |
| 独立期货TEST日志 | `GET /futures-test/v1/futures/logs?account_id=...&kind=trade`，仅代理独立TEST只读接口 |
| Meridian 证券主数据代理 | `GET /v1/meridian/metadata/instruments` |
| Meridian 主数据质量代理 | `GET /v1/meridian/metadata/status` |
| Meridian 快照代理 | `GET /v1/meridian/market/snapshots` |
| Meridian bars 代理 | `GET /v1/meridian/market/bars` |
| Meridian 实时分钟 Bar SSE | `GET /v1/meridian/stream/market/bars`，当前作为可联调能力，终端仍使用 HTTP bars 初始加载和定时刷新 |
| 历史订单读取 | `GET /v1/history/orders?account_id=...&trade_date=...` |
| 历史成交读取 | `GET /v1/history/fills?account_id=...&trade_date=...` |
| ETF 成分股划转 | `GET /v1/transfers`、`GET /v1/history/transfers` |

行情和证券主数据相关字段约束全部以 Meridian 为准。relay 只做同源薄代理和交易页输入转换，不重新定义行情数据字段；响应保持 Meridian `data/meta/error` 结构，页面直接使用 `security_id`、`name`、`instrument_type`、`market_level`、`trade_date`、`last`、`pre_close`、`bids`、`asks` 等字段。

盘前持仓估值遵循 `last -> pre_close -> 上一交易日未复权日线 close` 的回退顺序。前两项来自当日 Meridian Level1；若某证券在首条快照发布前仍无价格，Relay 只为该缺失证券查询 Meridian 上一交易日 `frequency=1d&adjustment=none` 的收盘价。前端仅在全部正持仓都有有效估值时才用实时持仓重算总资产，否则保留资金接口结果，避免把日初证券市值短暂覆盖为 0。开盘后 `last` 到达即自然接管，不修改 OC 原始资金和持仓报文。

价格精度只依据 Meridian `metadata_instrument.v2`：`price_decimals` 控制显示位数，`price_tick` 控制下单价格输入步长；当前沪深股票为 2 位，ETF/可转债为 3 位。证券主数据与行情快照合并刷新时保留价位字段；缺失规则时价格框使用 `step=any`，2 位仅作为中性展示回退，不代表可报价格校验。当前实盘不支持北交所，未来开通权限后再补独立契约验收。

## 刷新策略

当前页面优先通过 `GET /v1/events/stream?account_id=...` 建立 SSE 实时通道。9092 服务端会启动轻量后台 Redis `reply/event/dlq` 同步循环，把前置订单状态、普通成交、ETF 划转、资金和持仓回报持续写入 PostgreSQL；同步循环在落账后广播 `order.changed`、`fill.changed`、`asset.changed` 和 `positions.changed` 事件，页面收到事件后合并触发账本查询刷新。订单监控中的“ETF 划转”页签独立展示 `transfer.event/fill_page.component_transfers[]`，不会混入普通成交。

页面仍保留 3 秒轮询作为兜底：如果浏览器不支持 EventSource、SSE 断线重连或服务端临时不可用，订单、成交、资金和持仓仍会通过轮询刷新。

订单监控区额外提供“刷新委托”和“刷新成交”按钮，分别向前置发送 `order.list.query` 和 `fill.list.query`。这两个按钮只负责触发柜台查询，查询结果仍通过 `order_page/fill_page` reply 进入账本，再由本地账本查询和 SSE/轮询刷新到页面。

订单或成交事件落账后，服务端会按账户自动调度一轮资金和持仓刷新查询，写入前置 `cmd.query`。默认策略是 2 秒 debounce 合并、20 秒 cooldown 冷却、10 秒发布超时，配置项为 `auto_refresh.debounce_seconds`、`auto_refresh.cooldown_seconds` 和 `auto_refresh.timeout_seconds`。这样 `/trade` 的持仓可以跟随成交更新，同时不会因为订单状态连续推送而高频查询柜台。

订单状态签名包含：

- `status`
- `gateway_status`
- `cum_filled_qty`
- `leaves_qty`
- `last_updated_at`
- `reject_message`

签名变化时，委托行会短暂高亮，并在推送日志 tab 中记录状态变化。

## 页面结构

1. 顶部状态栏：环境、API/Redis/DB 状态、账户 tab、所属券商、服务器时间和 RT 身份块。账户标签来自 `/v1/accounts[].broker_id`，当前 `huaxin` 显示为“华鑫证券”，未知券商直接显示其稳定 ID。
2. 左侧导航：交易测试、订单监控、资金持仓、绩效分析、接口 Console、系统状态。
3. 左侧主面板：Meridian 行情、五档盘口和手动下单表单。
4. 中央主面板：Meridian 1m 分钟 K 线、成交量和买卖订单/成交点位标注。
5. 右侧主面板：压缩版资金摘要和持仓表。
6. 底部面板：当日委托、当日成交、撤单记录、推送日志、原始报文。
7. 右侧详情栏：委托详情、状态轨迹、原始 JSON 和成交执行记录。
8. 右下角弹出框：下单、撤单、初始化失败等操作反馈。
9. 底部状态栏：API、Redis 延迟口径、交易阶段和 `Asia/Shanghai` 服务时间。

左侧导航当前在 `/trade` 内切换五类主要工作区：

1. `交易测试`：保留行情、下单、持仓摘要、委托/成交底部面板和右侧委托详情。
2. `批量下单`：面向券商测试环境的篮子委托工作台，支持逐行编辑和粘贴 `代码,方向,价格,数量`，展示批次金额、申购/赎回笔数、命令 Message/Stream/Request ID 及逐笔草稿状态。
3. `订单监控`：用底部订单模块扩展成完整页面，展示委托数、活动委托、成交数和最近回报；成交回报不再是独立页面，而是该页面里的 `当日成交` tab。
4. `资金持仓`：用当前持仓模块扩展成完整页面，展示总资产、可用资金、市值、当日盈亏，以及资金总额、股票市值、基金市值、持仓盈亏、平仓盈亏、手续费和持仓表。持仓表同时展示 `盈亏/%` 和 `当日盈亏/%`：前者按买入成本计算总浮盈，后者老仓按今日开盘价、当日买入按成交成本计算日内浮动贡献。CSV 资金摘要同时导出账户别名、所属券商和原始 `broker_id`。
5. `绩效分析`：承接收盘后 close/open 快照、经济净值、证券贡献、交易质量、NAV 对账和 CSV 导出。默认区间以账户最近一个权威绩效交易日为结束日、向前取一个自然月；当天只有 Level1 临时净值或尚未完成权威行情复算时自动回退，不读取当天 preview 形成阻断。主图展示账户归一化净值、上证指数基准、超额收益及账户/基准回撤；数据质量区固定检查资产快照、Meridian bars、收益归因、订单成交账本、T+1 NAV 对账和盘前/盘后任务。不再单独提供“盘后对账”页面入口，详细口径见 [docs/PERFORMANCE_ANALYSIS_DESIGN.md](/home/ti-relay-trader/docs/PERFORMANCE_ANALYSIS_DESIGN.md:1)。

批量下单工作台采用三段式写入流程：先编辑或导入委托，再校验代码、枚举、价格、数量及客户端/Relay 订单号唯一性，最后输入账户后四位二次确认。任何账户、幂等键或逐行字段变化都会使已校验状态失效。只有 `/v1/status.environment=test` 且所选账户 `trading_enabled=true` 时写控件才会启用；环境未知、生产环境和只读账户都在浏览器侧锁定，API 的账户路由权限仍作为服务端最终门禁。生产只读 Playwright 会强制操作禁用按钮并确认没有 `/v1/*` 写请求。

`交易测试` 视图中的右侧持仓区域采用压缩版资金摘要、工具栏和表格行高，中间区域使用 ECharts `candlestick` 绘制 Meridian `bars` 1m 分钟 K 线并叠加成交量，给手动下单提供点位参考；`资金持仓` 独立工作区仍保留完整资金拆分和分页持仓表。分钟 K 线只服务手工交易测试，后续不会作为绩效分析主图。

`交易测试` 的证券分钟 K 线使用同源 `/v1/meridian/market/bars`，默认请求 1m、`09:30:00` 到 `15:00:00`、最多 300 条。若页面输入的是当天或空日期，后端会先调用 Meridian 交易日接口取得 `previous_or_current_trading_date`：当前交易日 15:00 前使用 `data_scope=realtime`，15:00 后使用 `auto` 读取当日归档；非交易日读取最近交易日 historical bars，并把实际交易日回填到页面输入框。bars 代理对同 key 请求做短 TTL 缓存、并发合并和 stale fallback，因此交易终端图表、API Console 和绩效 benchmark 共享同一层抗压保护。

### 期货分钟线读取

期货走`/v1/meridian/futures/bars`，`series_type=contract`、单页limit1000并沿游标读取；不套用证券09:30起止时间。自动模式原样传`data_scope=auto`，不能按快照TradingDay、自然日或采集进程状态改成realtime/historical。日期选择与存储选择分开，Meridian对请求的相同交易日选择已发布归档或同日已闭合记录；缺口、源隔离、归档质量失败及游标错误仍报错并清除旧图，不换日、不造零量或填充价格。

DCE的HTTP realtime不支持，来源选择中该项禁用；从其他市场带入realtime时切回可见的auto。显式historical仍是严格归档读取，其他市场的显式realtime不变。`meta.read.finality=provisional/mixed`或`provisional=true`显示“暂定分钟 · 非完整归档”，archived显示“已归档”；未知质量不推断完整性。分钟图不授予报撤能力，也不改变盘外人工限价或OC心跳规则。

12月7日真实复现：M2701.DCE@20261207的realtime返回`not_implemented / DCE bars请使用默认auto读取归档或同日已闭合记录`，auto已返回345根，问题为Relay客户端改写参数。20:58:12仅网页/API按线上基线42d96ea加两份静态文件更新，PID1747040；未部署近期账户基线/数据库迭代，生产worker1568649、TEST收件1680756及后端1681267未重启。6配置/3启用/2可交易及388停止交易状态不变；没有柜台查询、报撤或结算动作。

72项前端回归、Go网页/API/行情包通过，合成桌面/手机覆盖自动选源、DCE分页及暂定标记、错误清图、跨市场切换。浏览器初次断言使用Playwright对option的is_disabled未反映原生属性，改为检查option.disabled后通过，未改业务逻辑以迁就断言。公网1600x1000与390x844分别验证M2701.DCE、A2701.DCE当日345根、归档标记、非空canvas、无横向溢出/JS错误，全部写请求被拦截且实际0次。截图和结果保留`outputs/recovery/dce-bars-20261207-*`，不入Git。

只读复跑（显式日期，不修改当前行情或交易状态）：

```bash
python tests/integration/futures_bars_live_smoke.py \
  --base-url http://relay-trader.quantstage.com --security A2701.DCE \
  --trade-date 20261207 --output outputs/recovery/dce-bars-live-review
```

### 无快照的人工TEST委托

12月7日修复同合约空快照刷新会清空手填价格的问题。选中合约与是否取得快照分开记录；320毫秒行情防抖期间输入的价格，以及后续相同合约刷新，均保留人工输入。真正切换合约仍清除旧报价/委托价，旧 HTTP/SSE 响应不能覆盖新选择。

表单缺价格、缺手数、数量超限、交易日不一致分别显示具体原因，不再统一显示“期货报单不可用”；真实权限、心跳、收件、未决委托和幂等检查不变。快照查询已返回空集合时显示“Meridian 未提供当前合约快照”，与加载中、无有效盘口、隔离及错误区分。仅显式飞泰人工 TEST 策略可以不依赖快照填写限价，生产及正常 Meridian 定价不放宽，不用归档 K 线伪造当前快照。

80项前端回归及相关Go网页/API测试通过；合成浏览器覆盖报撤及未知请求不重发，公网桌面/手机使用真实API验证A2701.DCE手填5179/2手、无快照刷新保价、价格为空提示和预检/报单按钮。公网仅执行无柜台副作用的preview，报撤写请求被拦截且实际0次；没有新订单或结算动作。首次本地静态覆盖测试误匹配资源路径，失败证据保留，修正为实际 `/futures-test/assets/` 后及部署后均通过。

21:42:38仅以线上基线42d96ea叠加三份网页文件更新API，PID1805713；生产worker1568649、TEST收件1680756、后端1681267和OC未重启。6配置/3启用/2可交易、388停止交易及TEST常开授权均不变。浏览器截图和结果保留 `outputs/recovery/futures-manual-empty-20261207-*`，不入Git。上游DCE订阅日期阻断仍待Meridian处理，见[直连核对](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#12月7日有k线但无当前快照的直连核对)。

后续用户反馈填价后移入报单按钮即清空。公网新加载页面按悬停、失焦和20秒自动刷新复测，桌面/手机均保价且可预检；价格赋值调用记录未发现填价后清空。用户强制刷新后确认正常，与原页面仍执行更新前脚本一致；没有新增运行代码修复、服务重启或柜台动作。既有 `futures_manual_terminal_smoke.py` 增加 `--hover-seconds`（默认12秒，1..60秒），保留实际脚本URL、快照响应及有限价格写入调用栈，失败时导出定位材料；仍禁止报撤请求，原始结果在 `outputs/recovery/futures-manual-hover-20261207-*`，不入Git。

### TEST刷新与委托核对

12月7日22:14网页更新减少重复请求和无变化重绘：

- 独立TEST账户/回报视图由1秒改为2秒读取；新订单状态、成交和连接仍持续更新。正常页面原5秒账户读取不变，发布后主动刷新保留。心跳5秒准入期限及前后端过期拒绝不延长，本地每秒过期判断继续。
- 独立TEST行情HTTP兜底由5秒改为15秒，隐藏页面暂停该轮询；SSE推送、切换合约及显式刷新不变。HTTP频率不是行情时效标准，不能延长旧报价有效性。
- 已取得 `published` 的命令不再周期查询发布接口；它不是柜台成交/撤成，状态仍从真实回报读取。仅unknown/registered/attempted自动GET原幂等键，首次等待3秒，随后间隔10秒、30秒，手动核对保留；失败不自动发单、不解除未知状态或生成新身份。
- 本页命令记录和查询表格仅在显示内容、来源、分页/排序、错误或可撤状态变化时重绘，不因心跳时间更新重新创建全部行。空查询、失败、事实原文和已确认业务回报仍分开展示。
- 人工限价预检由点击发起，不自动重复POST。5秒状态期限到达后保留合约/价格/手数摘要，明确为“核对时”结果并标记过期，实际报单独立重新检查当前权限/心跳/价位等；编辑意图会立即使旧预检失效。正常Meridian定价的行情证据过期处理不变。

83项JS回归、相关Go网页/API测试及桌面/手机合成报撤通过，新增同数据刷新保留DOM、确认发布后不再GET、未知结果退避/不重发、人工预检过期不追加请求。公网预部署覆盖及部署后预检只使用只读GET与无柜台副作用的preview，未发报撤/结算。现场也已观察到A2701的Meridian快照到达，仅作为此次页面观测，不替代上游全市场/整日验收。

仅更新线上基线42d96ea的四份网页文件，API PID1823759；生产worker1568649、TEST收件1680756及后端1681267不变，生产6配置/3启用/2可交易及388停止交易、TEST常开授权保持。截图及结果保留 `outputs/recovery/futures-refresh-20261207-*`，构建/备份在 `.runtime/dce-bars-20261207/`，均不入Git。已打开页面需刷新一次加载新版本，不能据服务器更新认为旧页脚本已替换。

### 期货回报表格高度

期货账户区域的明细表保留至少300像素可视高度，委托/成交页可同时查看多行，超出部分在表格内滚动，表头固定。桌面采用三列：左侧300像素行情/下单栏占满可用高度，中间K线与回报表同宽、上下排列，右侧260像素合约信息独立显示。中间列纵向滚动不会带走左侧下单区；下单区内容较长时独立滚动，表单不再被下方表格挤压。长编号省略显示，悬停仍可查看完整值。移动端沿用纵向布局，表格可独立横向/纵向滚动，分页及本页报撤记录保留。

`futures_live_events_smoke.py` 使用12笔合成委托/成交，覆盖1920、1440、1366、1024及390像素宽度，检查至少6行完整可见、表格滚动和分页可达；桌面同时检查下单区全高、图表/表格同宽、三列无重叠及提交按钮可达。全部API拦截，不发送柜台命令。此调整不改变刷新频率、交易权限或回报数据；证券模式下中间容器使用display:contents，保留原布局。

12月8日07:21仅沿线上基线更新样式及模板缓存版本，API PID2001319；生产worker1568649、TEST收件1680756及后端1681267未重启。42项JS及相关Go通过，四尺寸合成检查可见7行委托/8行成交，公网桌面/手机真实数据均可见7行委托，零写请求。截图/结果保留 `outputs/recovery/futures-ledger-height-20261208-{synthetic,public}/`，不入Git。

07:28按用户反馈改为上述独立三列布局，仅更新网页，API PID2011571，其他进程及权限不变。五尺寸合成回归、证券布局检查及公网1920/1366/390宽度检查通过：下单栏与工作区同高、图表/表格同宽且无重叠，提交按钮可达；零写请求。截图/结果保留 `outputs/recovery/futures-order-column-20261208-{synthetic,final,public}/`，不入Git。

### 重复平仓监测

12月8日已上线飞泰TEST终端的重复平仓提示，不新增OC字段或审批，不自动拦单。以柜台TradingDay、账户/路由及来源为范围，匹配合约、方向、平仓类型C/CT/CY、投保、手数和限价。价格按十进制字符串比较，5180与5180.00相同，开仓、不同合约或方向不混计。

- 统计来自Relay持久登记且确认发布的单笔报单，跨浏览器刷新、会话和服务重启保留，不受委托表分页影响；未发布/发布未知不算已报，重投同命令不重复计数。不是SDK调用次数或成交次数。
- 第一笔发布后，匹配表单及原有确认框提示“本次将是第2笔”；第二笔发布后，账户区红色提示列出两条委托及真实柜台状态。重复数不含每组首笔，2笔相同指令计1笔重复。已成交或已撤记录仍属于当日已报统计。
- 数据读取异常显示统计不可用，不补零、不以告警代替原有可平量、权限、心跳或未知执行保护。用户取消确认不发单。
- 同时修正TEST平仓基线误判：仅排除明确标记`acceptance_baseline_boundary_not_business`的历史收件起点，要求各流第一条、早于本路由命令登记、旧交易日、原文摘要/路由/角色一致且无本地命令关联。保留原隔离行和计数；普通pending、其他quarantine、当前日、冲突或已登记责任继续阻断。不清状态，不将历史起点改为业务已处理。

13:01经用户授权，通过公网TEST终端连续发送两笔A2701.DCE卖出平仓，各1手、限价5180，分别取得真实全部成交及成交回报。第一笔明确成交后才发第二笔；两笔共8条reply/event均已收件处理。页面显示2笔相同平仓、1笔重复，第二次确认框提示及刷新保留均通过。初次发送前因上述历史起点误判被拒，未发布，不计入两笔；失败记录保留。柜台成交源时间与当前采集日不一致，保留原值，统计按真实TradingDay，不改写柜台时间或声称结算验收完成。

实际截图及请求/响应留在`outputs/recovery/close-repetition-20261208-live/browser-verified/`，`duplicate-close-desktop.png`同时包含TEST账户、表单、两笔匹配委托及红色提示；`duplicate-close-evidence.png`是提示区截图。合成浏览器回归另存`close-repetition-20261208-smoke/`，不冒充柜台证据。81项JS、Go futures/API/web、vet、隔离PG统计和并发平仓回归通过；桌面/手机提示及既有五尺寸布局通过。

生产保持production及6配置/3启用/2允许交易，388仍只查询；仅在既有线上基线叠加网页文件，API PID2169890。独立TEST后端PID2184085更新，生产worker1568649、TEST收件1680756及OC未重启，无结算确认、开仓或额外报撤；无迁移、wire或授权变化。测试截图/原文、私有构建和部署备份均不入Git。

### 重复撤单监测

12月8日13:38上线。Relay复用原命令登记、发布结果和原委托，不要求OC增加字段、计数或审批。

- 以账户/路由、来源和柜台交易日为范围，匹配原合约、买卖、开平、投保、原委托数量和精确十进制限价。5180与5180.00相同；部分成交后的剩余数量不改变原条件。相同条件两笔已发布撤单计1笔重复，不把同命令重读/重投计两次。
- `activity.cancel_repetition`来自PG已确认发布记录，与页面委托分页无关，跨会话/刷新/服务重启保留。发布未知、明确未发出不计已发；原委托缺失或原文校验失败时重复统计不可用，既有报撤总数不补零。它不是SDK调用或柜台撤成次数。
- 同一目标已有本页撤单请求或持久发布记录时，操作显示“重复撤单检查”。再次点击明确提示并拦截，绝不另发取消命令；原撤单尚待结果也不重发。后端既有并发/同目标防重继续保留，不能只依赖按钮。
- 不同目标但原条件相同，在首次撤单确认框提醒已有同条件计数；提示本身不禁止合法撤单。正常订单身份、当前会话、可撤状态及收件校验不放宽。
- 红色区域列出原委托、合约、方向、原手数、原价格、已发撤单、本页拦截和真实柜台状态。本页拦截以浏览器sessionStorage按路由/交易日保存，刷新保留；不是全服务端拦截审计或跨浏览器总数，存储异常明确提示。拦截不伪造柜台rejected/cancelled回报。

公网核验使用用户13:21/13:22已有两笔A2701.DCE买开2手、5195的委托，均有真实撤成、成交0。PG命令27/29为报单，28/30为撤单；已发撤单2、同条件重复1。桌面/手机各点击一笔原撤单，页面显示本页拦截1次、未发送柜台，刷新后保持；全部写请求被拦截监测，实际为0。没有额外开仓、重撤、查询或结算。截图及读取结果保留`outputs/recovery/cancel-repetition-20261208-public/`，`duplicate-cancel-1920.png`包含TEST账户、重复提示及真实委托表，`duplicate-cancel-evidence-1920.png`为提示区域。这里的重复点击属于Relay本地拦截，不是柜台再次拒撤。

88项JS、Go futures/API/网页及vet、15组隔离PG/race测试通过，覆盖原始条件、超过页面大小、十进制等价、不同账户/来源/日/条件、发布未知/未发、损坏和缺原委托；既有取消并发/未知结果不重发保护继续通过。桌面/手机合成首次撤单及重复拦截、既有五尺寸表格/下单栏布局通过。合成材料在`cancel-repetition-20261208-{smoke,final,layout}/`，不冒充真实柜台。

独立TEST后端PID2219377，生产线上基线仅更新网页为PID2219435，生产worker1568649/TEST收件1680756/OC保持。无迁移、环境切换、授权或wire变更，生产仍6配置/3启用/2交易。已打开页面需要刷新加载新版；不清浏览器原报撤请求或账户历史。

### 最小变动价位校验

12月8日13:58完成真实终端负向验收。期货价格使用所选合约的Meridian `price_tick`，不是写死DCE为1；前端按最多9位小数转为精确整数比较，服务端保留既有有理数校验，不用浮点余数或容差。错误价格原样保留，不自动取整、改价或重新下单；缺少合约规则时不补默认tick，服务端仍独立查验真实目录。

- 价格输入框立即标红，显示“价格5195.5不符合最小变动价位1，须为其整数倍”。点击报单后保留“报单失败 · Relay校验拒绝”，列出账户、合约、方向、手数及价格，并明确“未发送柜台 · 未产生柜台委托”。页面自动刷新不清除未修改意图的错误结果。
- HTML校验和表单提交处理均拦截；绕过页面直接调用HTTP，服务端在命令登记及发布前拒绝。沿用HTTP400/BAD_REQUEST，`error.detail`提供`reason=price_off_tick`、原`price`、`price_tick`和`command_published=false`；不改OC协议或制造订单rejected事件。
- 服务端错误在“本页报撤请求”显示为请求被拒绝，保留中文原因，不自动核对/重发、不占据待核对阻断。修正合法价格只解除表单错误，不自动发送。此前已登记原键仍优先返回原责任，不能用新价格改写历史请求。

公网真实API及合约资料验证：账户600102001、A2701.DCE、买开2手、5195.5，目录tick=1。1920x1200与390x844均显示错误和失败，输入保持；一笔刻意绕过表单的同价HTTP反例返回400、未发布。前后PG命令32条/发布28条/最大command_id34不变，同会话SDK报单10/撤单3不变。没有真实报撤、柜台查询、结算或OC重启；这是终端拒绝验收，不是柜台拒单测试。

截图及原响应：`outputs/recovery/price-tick-20261208-public/`，不入Git。`price-rejection-form-1920.png`包含完整价格、中文错误与报单失败；`http-rejection-desktop.png`同时包含TEST账户、真实合约最小价位、失败提示及HTTP请求拒绝记录；手机截图另留。`http-rejection.json`、`pg-before/after.json`和`result.json`记录核验结果。

91项JS、Go futures/API/网页及vet、7组隔离PG/race通过，覆盖小数tick、9位精度、重复错误请求不登记/不发布、合法价格及原责任防重。合成桌面/手机的API全部拦截，五尺寸旧布局回归通过。首次API测试用错既有`detail`字段名、首次浏览器检查发现CSS覆盖hidden，均修正并复跑；旧失败材料保留，不将其冒充通过。

生产仅在既有线上基线更新四份网页资源，API PID2235895；独立TEST后端PID2235809，生产worker1568649/TEST收件1680756不变。无迁移、环境切换或权限变更；已打开页面需刷新加载新资源，不清原请求记录。

### 交易日志中心

12月8日按券商2.1连通性、2.2基础交易日志要求，在 `/futures-test/` 回报区新增“日志中心”。**用户明确暂不实现Relay批量撤单；本轮不开发或宣称2.10通过，单笔撤单不能代替批量验收。** 不增加OC协议或柜台动作，不切换生产环境。

- 基础交易：从已持久登记的报撤命令和Redis原始回报收件读取，展示命令登记/发布、命令回执、委托状态、成交及柜台错误。已受理不等于成交；同一回报的重复运输记录仍可追溯，不重复入账。日志检索不会发布命令、查询柜台、ACK或改变收件状态。
- 检索：固定配置的TEST账户，按东八区日志归档日期、记录类型和原文字面关键词筛选，支持合约、message_id、gateway_order_id、OrderRef等；交易页按时间及行ID稳定翻页，不因行情刷新反复检索。日志只有打开、主动检索或翻页时读取。切换账户及读取失败不展示旧账户结果；未加载时导出不可用。
- 原文：展开行可查看消息/原命令/原生身份、物理Stream、entry ID、原始body的UTF-8长度和SHA256。后端核对持久原文字节、作用域及接收来源；失败不伪装为空结果。原文中的金额、null及前导零不重写，入库时间与原始发送/业务时间分别保留。
- 导出：下载按钮导出**当前检索页**。JSON包含筛选条件、范围说明及每条原始body字符串/摘要，CSV为便于检索的摘要，防止单元格公式执行；完整交易记录可沿`next_cursor`分页读取。页面与原文均按纯文本渲染，错误码不会作为HTML执行。
- 连接记录：只读核对run_id/epoch后读取最近256条留存心跳，提取真实`last_front_disconnected`及`last_login_success`，去重相同观测。仅同会话中有先断连、后登录成功及代次递增的证据才显示“重连登录成功”；代次增加本身不作成功证明。**这是留存窗口，不是完整连接历史或新的持久连接事件库**，页面和导出均明确标注范围/首末entry。没有原始观测不补造时间、原因或中间代次。

新增只读 `GET /v1/futures/logs`，参数为`account_id`、`kind=trade|connection`、可选`date/category/search/cursor/limit`。trade默认50、最多100条/页，单页原文最多16MiB；连接返回256条心跳中的去重观测，不支持游标或业务类别。API仅TEST可用，非法/重复参数400、未配置账户404、证据失败503、写方法405。生产主站只在现有隔离代理中增加GET，不连接TEST数据库或新增写权限。

现场只读验收保留在 `outputs/recovery/terminal-logs-20261208-live-verified/`，不入Git：

| 文件 | 真实内容 |
| --- | --- |
| `01-connectivity.png` | 09:09:02断连原因4097、09:16:50登录成功代次4；来自实际心跳，不是本轮主动断网 |
| `02-basic-trading.png` | M2701买开1手实际成交，以及超量平4手ErrorID30拒单；命令登记、回报与原生Ref同页 |
| `03-single-cancel.png` | 用户既有A2701买开2手5190，报成至撤成的命令/回执/回报链路；非批量撤单 |
| `04-raw-trace.png` | 展开原消息身份、物理位点、摘要及原文 |
| `trade-pages.json` / `connection.json` | 当日68条交易日志、2条连接观测，逐条长度/SHA核对通过 |
| `*-export.json` / `basic-trading-export.csv` | 从页面下载的当前筛选结果；JSON原文再次核验 |
| `logs-*.png` / `result.json` | 1920/1440/1024/390/360五尺寸，刷新保留、无自动日志轮询、零写请求/页面错误 |

Go API/网页定向、vet、104项期货JS及隔离PG/race和Unix socket Redis测试通过，覆盖分页、筛选、原文损坏/来源拒绝及读取无副作用；合成浏览器覆盖失败/空结果、XSS、导出及五尺寸。首次公网刷新检查发现载入前导出按钮短暂启用，已补初始禁用和账户切换保护，最终复跑通过；旧截图保留，不冒称首跑全绿。

复现脚本为 `tests/integration/futures_logs_smoke.py`（API全拦截合成）和 `tests/integration/futures_logs_live_smoke.py`（真实只读）。后者参数：`--base-url http://relay-trader.quantstage.com/futures-test --output <全新本地目录> --account 600102001 --date 2026-12-08 --symbol m2701`，用本机`.venv/bin/python`运行；只读检索既有事实，不发送订单。

15:17最终网页重载PID2310091，独立TEST后端PID2304858；生产仍用既有线上后端基线，仅叠加页面/代理，不部署最新账户基线或生产迁移。生产worker1568649、TEST收件1680756及OC未动；6配置/3启用/2可交易不变。当前日志功能与截图通过不等于券商最终认可、完整历史连接审计或期货生产验收。

### 指定价格多笔开仓验证

2026年12月8日08:28-08:29 UTC，按用户明确参数，通过现有程序API向飞泰TEST账户600102001发送A2701.DCE买入开仓、投机、限价5199，1/2/3/4手各一笔。不是批量撤单或生产交易；没有改代码、权限、价格或交易意图。各请求独立幂等身份，逐笔等待真实订单回报，未重发任何POST。

| 手数 | Relay命令 | 原生OrderRef | 最新观察结果 |
| --- | --- | --- | --- |
| 1 | 48 | 000000010053 | 全部成交1手，成交价5199 |
| 2 | 49 | 000000010054 | 已报、成交0、剩余2手，SysID52757；未撤单 |
| 3 | 50 | 000000010055 | 拒单、成交0；原始StatusMsg为`40045:已撤单报单被拒绝DCE:该市场状态已关闭` |
| 4 | 51 | 000000010056 | 全部成交4手，成交价5199 |

3手回报标准错误字段缺失，40045仅为原始状态文本中的内嵌码，不补造ErrorID，也不由此推断整个市场关闭。两笔成交共5手，TEST新增多头保留；2手工作态挂单保留。未执行平仓、撤单、结算确认或新的柜台查询。会话仍为dad748/代次4/TradingDay20261208，SDK报单调用14至18、撤单调用仍3，收件保持ready。

初次准备检查遇心跳年龄5.053秒即退出，尚未生成订单请求或发布命令；保留该检查，等新鲜心跳后执行上述四笔，不放宽5秒门限。正式执行的4条命令及12条关联原始回报共16条，从日志API逐条核对UTF-8长度/SHA；终端四笔委托及两笔成交均已显示。原生`matched_at`为2025-12-30，与本次采集日不同，原值保留，不改写为当前时间或声称该时间质量已通过。

本机证据位于 `outputs/recovery/a2701-open-5199-20261208-execution/`：`authorized-intentions.json`、逐笔请求/预检/响应/终端快照、`correlated-logs.json`及`result.json`；`orders-terminal.png`、`fills-terminal.png`为公网只读截图。原文和一次性执行脚本不入Git。生产环境、权限、各服务及OC均未变更。

### 柜台持仓不足回报

2026-12-08完成真实飞泰TEST测试。先通过已登记持仓查询确认M2701.DCE无仓，再买开1手；成交后完整查询确认多头1手、冻结0，最后卖平4手。两笔柜台报单均经既有终端登记/发送/持续收件链路，不使用临时直连或伪造回报。

本轮接线：

- 下单区新增逐笔勾选的“持仓不足测评 · 飞泰 TEST”，仅固定TEST账户600102001、DCE普通平仓和已启用人工限价策略可用。HTTP请求可选`test_insufficient_position=true`；不进入OC wire。默认关闭，切换合约/方向/开平后取消，发送一次后取消，确认框明确测试及实际成交风险。
- 仍要求本会话完整持仓、两分钟内采样、有仓且可平量小于测试手数、无相关冻结/本地占量，手数2..10。数据库保存真实可平量及测评标记，不把1手补成4手；发送前复核，未知执行仍占量，不自动重报。未勾选及其他路由保持原校验。
- 仅测评记录在原子发送明确`not_published/atomic_gate_changed`、无entry、目标及命令摘要一致时不继续占量；原记录保留，有矛盾订单/成交仍拒绝。未发布、accepted、rejected三种状态不混淆。
- 展示层新增`adapter_context.native_error.ErrorMsg_hex`解码：保留81字节原文/摘要来源、ErrorID及GB18030文本，检查NUL尾部、编码往返和代码一致性。标准`reject_message`不改写，与中文原文分列。真实零成交拒单可保留原始`leaves_qty=order_qty`，不当作仍有工作单或伪造为0；矛盾成交仍阻断。

真实结果（Asia/Shanghai）：

| 项目 | 结果 |
| --- | --- |
| 开仓 | 命令43，14:43:04，M2701买开1手3161，OrderRef000000010051 / SysID23611，filled / 1手 |
| 持仓证据 | 命令44及46完整成功，14:43:24及14:45:39均为多头1手、冻结0 |
| 首次平仓意图 | 命令45，发送瞬间心跳变化，原子拒绝，not_published、entry=null；没有柜台调用，不计拒单验收 |
| 实际超量平仓 | 核对未发布并显式衔接新持仓基线后，命令47，14:45:59，卖平4手3158，OrderRef000000010052 / SDK29，rejected / 成交0 |
| 柜台错误 | 独立ErrorID=30；标准文本`CTP ErrorID=30`；原始ErrorMsg=`CTP:平仓量超过持仓量`，不是StatusMsg内嵌码 |
| 原文核对 | 两笔实际报单及全部关联输出Redis/PG字节与SHA一致；47的cmd entry1796712359034-0、reply1796712359368-0、event1796712359728-0均保留 |

本轮真实新增1手M2701多头保留，无自动平仓、撤单、结算确认、OC重启或生产权限变动。3笔新持仓查询、2笔实际报单和1笔未发布意图分别计数，不将用户同时操作算成本轮动作。首次浏览器合约选择同时匹配M/JM，发送前失败，记录保留，未重复开仓。

未跟踪证据目录：`outputs/recovery/insufficient-position-20261208-live/`。`live-open/`、`live-close/`保留真实请求、回报及发送前图；`transport-43/`、`transport-47/`保留原body及核对结果；`close-45-not-published/`保留未发事实。
可提交截图：`final-screenshots/01-terminal-insufficient-position.png`（下单区、拒单提示、委托同屏）、`02-broker-error-30.png`、`03-orders.png`、`04-close-form.png`。最终截图过程全部只读，未再次报单；证据未自动上传券商平台。

101项期货JS、相关Go/vet、隔离PG/race平仓/终端回归通过；`tests/integration/futures_broker_rejection_smoke.py --position-error`以全API拦截验证五尺寸、原始中文、注入转义和折叠清除。真实公网也验证五尺寸、刷新保留及清除，零截图写请求。只更新既有生产网页基线和独立TEST后端，无迁移；生产worker、TEST收件器、OC会话与权限保持。该测评选项不代表生产可跳过可平量风控。

### 柜台资金不足回报

2026-12-08新增真实柜台拒单显示：委托表分列标准`reject_code`、`reject_message`和原始`StatusMsg`；本页请求、持久报撤命令及可折叠拒单提示同步显示。提示清除只改变本页展示，记录仍在，刷新可重读；不会自动重发委托。

`GET /v1/futures/terminal`新增仅供展示的`local_order_diagnostics`。从已通过路由、原命令、会话及摘要校验的持久事件读取`adapter_context.ctp_raw.StatusMsg`，保留事件ID、Stream entry ID、原hex和编码。UTF-8或可逐字节往返验证的GB18030才展示文本；损坏、超长、未终止字段保持未知，不编造原因。文本中的数字前缀只叫`StatusMsg 内嵌码`，不填入标准拒单字段或冒充独立`ErrorID`。不修改OC wire、原收件正文、账本终态或资金余额。

真实TEST验证（Asia/Shanghai）：

- 14:22仅发布一笔A2701.DCE买开10手、限价5192，命令37，OrderRef000000010050、SDK24；未补报、撤单、平仓、结算确认或重启OC。
- 柜台返回`rejected`、成交0；标准错误字段均null，原始文本为`50077:已撤单报单被拒绝DCE:资金不够`。终端显示原文及内嵌码50077，并注明未提供独立ErrorID；不能把测试手数规则或accepted回执当作真实错误依据。
- 命令entry1796710921999-0、reply1796710924316-0、event1796710924552-0逐项与PG原字节/SHA一致；两条回报delivered。保留原生submitted_at14:20:25与采集时刻14:22:04的差异，不改柜台测试时钟。
- 原始证据与截图在未跟踪目录`outputs/recovery/insufficient-funds-20261208-live/`；`01-order-entry.png`为发送前界面，`final-screenshots/07-terminal-insufficient-funds.png`和`08-native-broker-error.png`为真实已收回报。最终截图阶段全部只读；没有把合成测试图当券商回包。
- 已向OC询问同一已存在请求是否另有ErrorID/ErrorMsg回调，不要求重测。本项已验证真实状态文本展示，不宣称独立ErrorID字段或券商最终审批通过，也不据该测试推定账户实际余额不足。

104项前端回归、相关Go/vet及隔离PG/race终端测试通过；`tests/integration/futures_broker_rejection_smoke.py`在五尺寸验证标准错误/原始状态文本、注入转义、折叠清除和新拒单提示，所有API拦截，零柜台副作用。真实公网桌面/手机、刷新及清除保留通过。只更新既有生产网页基线与独立TEST后端（无迁移）；生产交易配置/worker、TEST收件器和OC均保持。

### 提示折叠与清除

12月8日14:09上线：价位错误/报单失败合并为一个可折叠提示；重复平仓、重复撤单及报撤阈值提醒同样可点击标题折叠、右侧关闭图标清除当前提示。折叠保留摘要，清除仅隐藏该提示，不删除委托/请求/统计、不改变阈值、输入原价、HTML校验或服务端规则。“本页报撤请求”继续使用原生折叠，不清未决责任。

12月9日阈值提醒已更新上线：报单、撤单各自按`已确认发布笔数 >= 对应提示阈值`提醒，等于即触发，低于不提醒，超过仍提醒；标题和正文统一为“达到阈值”。仍按原交易日去重统计，未知发布不计入，不改成SDK调用次数，不自动拦单。阈值保存、折叠和清除逻辑不变。

111项期货JS、网页Go测试及vet通过；桌面/手机覆盖低于、等于、超过，以及清除后相同状态刷新不重现、阈值改变重新提醒。公网资源摘要与源码一致，截图/结果位于忽略目录`outputs/ui/futures-threshold-20261209-{predeploy,deployed}/`；合成API已全部拦截写操作，不将其当柜台业务验收。仅沿原线上基线更新网页/API，生产环境、权限、worker、TEST后端/收件器与OC不变，没有报撤或新的柜台查询。

显示偏好仅在当前页面内有效，普通心跳/轮询不反复展开同一提示；重新打开页面会重新显示当前警告。账户/交易日、错误意图或重复命令/拦截次数变化会重新提醒，明确再次提交同一个错误价格也强制恢复提示并拒绝。后台状态字段不用于保存折叠偏好，不新增OC协议、API写入或迁移。

94项JS、网页/API Go及vet通过；合成桌面/手机覆盖折叠、清除、周期刷新保持、错误价仍拦截、重复撤单再次操作、平仓及阈值统计不清零，五尺寸布局无回退。首轮漏放临时页面静态资源白名单导致脚本404，补精确资源路由及Go回归后通过；一次平仓浏览器进程被SIGTERM，未计通过，独立复跑完整成功。

公网1920x1200及390x844用真实账户/合约及既有重复委托验证，所有写请求均拦截监测，实际0次；没有报撤/查询/结算。截图和结果在`outputs/recovery/notices-20261208-public/`，折叠及清除区域分别为`monitor-folded-*`、`monitor-cleared-*`，价位折叠为`price-folded-*`，不入Git。API PID2248011，仅在原线上基线更新前端及一个静态路径；生产worker1568649、TEST后端2235809、收件1680756和OC未重启，原权限不变。已打开页面需刷新资源。

### 未登记请求核对与列表顺序

12月8日上午日志显示08:53:18（东八区）`POST /v1/futures/orders`返回503，之后原请求GET持续404。此前前端把请求保留为unknown，却没有“未登记”核对的结束路径，因而长期停在“上一笔待核对”。该POST原意图/幂等键未写入请求日志，当前PG没有今天新登记的2手/3手命令；不能推断它们已经报柜台或凭此生成拒单委托。浏览器保留的原请求仍是对应具体意图的核对入口。

- 新增仅TEST的`POST /v1/futures/order-command/reconcile`，body与原报单请求相同。只核对本地持久登记，不查询行情、不访问Redis、不调用SDK、不发布报撤。生产同源代理仅把该路径转发至原独立TEST服务，保留同源JSON及后端TEST身份检查。
- 在与报单登记相同的路由行锁下，已有命令返回真实publication状态，包括attempted未知；没有登记才把原意图/摘要持久保存到`futures_closed_order_requests`。迟到的原发送流程在登记时拒绝该请求键，不能在“未发出”返回后又取得发送资格。重复核对、GET和重新提交原键均返回原关闭结果；改参数复用键冲突。
- 关闭响应为`request_closed=true`、`command_id=0`、`not_published/unregistered_request_closed`，没有message/order/client ID，不伪造柜台状态，`broker_state_known/retry_safe=false`。真正重试必须是用户新的显式意图，不自动补单。
- 页面只在无既有登记结果、且GET返回精确的请求未找到错误时调用上述核对。普通404、断网、核对失败、来源/意图矛盾继续待核对，不靠清sessionStorage或猜测未执行放行。
- “本页报撤请求”移至回报表上方，显示原提交时间（东八区）、买卖/开平、数量、价格及失败原因。它不是柜台委托列表。委托/成交默认按`captured_at`倒序，列头手动排序保留，不改原生报单/成交时间，不补造未登记订单。

13:19上线：独立TEST库仅增加迁移000066，后端PID2203319；生产既有基线仅叠加网页及TEST代理，API PID2203854，生产库不迁移。原worker1568649、TEST收件1680756及OC保持，生产6配置/3启用/2交易不变；本轮无新柜台查询、报撤或结算。若关闭表已有数据，不允许直接回滚旧TEST发送程序或删除该表，否则可能丢失原请求不可执行的保护；down迁移有记录时拒绝。

84项JS、相关Go/vet及隔离PG/race通过，覆盖未登记关闭、已发布/未知保留、与迟到Submit并发、重开防重、损坏拒绝及有记录时回滚拒绝。桌面/手机合成检查确认自动核对后解除阻塞、保留2手价格原值、3手最新委托在前且无真实报单；既有五尺寸表格/下单栏布局继续通过。合成结果在`outputs/recovery/order-request-reconcile-20261208-smoke/`及`order-request-live-layout-20261208-smoke/`，不得当作用户那几笔实际柜台订单。已打开页面需刷新加载新版脚本，不能据服务器更新声称用户原请求已完成核对。

公网桌面/手机只读检查通过：16条真实委托可见、最新采集回报在首行，A2701.DCE手填价格和2手后报单按钮可用；未点击报单，浏览器写请求为0。截图/结果在`outputs/recovery/order-request-reconcile-20261208-public/`。公开脚本摘要与本次源码一致；13:20核对独立TEST命令仍24条、最新ID26，关闭表0条，用户旧页面尚需刷新后携原意图完成核对。

### 证券成交标记

证券分钟 K 线买卖点来自 relay 本地账本，不新增行情字段定义：

1. 成交优先，使用 `fills.price` 和 `fills.matched_at`；`match_timestamp` 只作原始审计，不作为页面成交时间回退值。
2. 同一订单已有成交时，不重复绘制该订单的委托点。
3. 未成交订单使用 `orders.limit_price` 和 `created_at/inserted_at/accepted_at/last_updated_at`。
4. 买点用红色上三角，卖点用绿色下三角；tooltip 展示成交/委托、ID、状态、价格和数量。
5. 打开交易测试页、切换证券代码、手动刷新 K 线或收到 `order.changed/fill.changed` SSE 事件时，会刷新当前图表标的的标注。

`当日成交` 表、订单详情中的逐笔执行记录和 K 线成交点统一显示 `fill.matched_at`。订单详情轨迹中的受理、状态刷新和终态时间来自订单生命周期字段；测试环境会明确标记为“测试柜台状态时钟”，避免把华鑫 7x24 回放行情时钟误认为逐笔成交时间。生产页面保持正常正式柜台语义。

## 订单 ID 口径

前置程序在同一订单状态变化时，会推送完整订单快照。relay 账本处理这类 `order.event` 时按整单 upsert，而不是只更新状态字段。

当日委托表展示三类当日唯一 ID：

| 页面字段 | relay 字段 | 说明 |
| --- | --- | --- |
| `ReqID` | `client_order_id` | 本地客户端维护的请求/委托 ID |
| `柜台 ID` | `order_id` | 前置系统或券商柜台返回的订单 ID |
| `交易所 ID` | `order_stream_id` | 交易所委托流号 |

`gateway_order_id` 仍作为 relay 和前置之间的北向关联键，用于撤单、事件归属和内部排查；页面在 `ReqID` 下方以小字展示。

成交记录与订单具有关联关系。成交表会通过 `gateway_order_id` 回查订单，并展示：

| 页面字段 | 成交字段 | 关联说明 |
| --- | --- | --- |
| `成交编号` | `fill_id` | 成交自身编号 |
| `ReqID` | `orders.client_order_id` | 通过 `fills.gateway_order_id` 关联订单后展示 |
| `柜台 ID` | `fills.order_id` 或 `orders.order_id` | 成交回报里的柜台订单 ID，缺失时使用订单表字段 |
| `交易所 ID` | `fills.order_stream_id` 或 `orders.order_stream_id` | 成交回报里的交易所委托流号，缺失时使用订单表字段 |

方向列不再只按买卖二分。页面会结合 `trade_side` 与 `business_type` 展示 `买入`、`卖出`、`ETF申购` 和 `ETF赎回`。成交明细如果自身没有 `business_type` 字段，会优先读取 `fills.adapter_context.business_type`，再回查关联订单；因此生产前置返回 `trade_side=R`、`business_type=E` 的 ETF 赎回成交会在订单监控、成交表、订单详情和分钟 K 线标注中显示为 `ETF赎回`，区别于普通 `卖出`。

## 当前边界

1. 行情/盘口当前通过 Meridian `/v1/market/snapshots` 获取；如果当日不是交易日，relay 会先调用 Meridian `/v1/metadata/trading-day` 取得最近交易日再读取 historical 快照。生产环境的交易终端采用 `/v1/status.trading_day.previous_or_current_trading_date` 作为订单、成交和资金持仓默认日期；测试环境的订单/成交监控默认使用东八区自然日，以便在周末或节假日验证券商测试柜台。行情与资金持仓继续使用最近交易日，绩效则以该日期为参考再回退到账户最近的权威绩效日。若当日是交易日，relay 会显式带上 `trade_date=东八区当天`，避免 Meridian 实时缓存尚未换日时回放旧交易日快照。交易测试页分钟 K 线通过 Meridian `/v1/market/bars` 获取：当前交易日盘中使用 realtime，15:00 后使用 auto，非交易日回退最近交易日 historical。
2. 实时推送使用 9092 内部事件 hub 和 SSE；生产由持久化位点 worker 成功落账后发送 PostgreSQL 通知，API 事件桥接收后驱动同一个 SSE 出口。
3. 撤单记录 tab 当前占位，等待撤单查询或事件分类落盘后展示。
4. Redis/DB 状态来自 `/v1/status` 依赖健康检查；页面顶部当前展示摘要状态，后续可扩展为更细的 lag、DLQ 和 pending query/trade 监控。
5. 代码补全当前使用 Meridian `/v1/metadata/instruments`，按 `exchange/instrument_type/status/limit/cursor` 取沪深股票、ETF、可转债主数据并在前端过滤输入前缀。持仓、委托和成交表格按当前可见代码通过 `security_ids` 批量补齐 `name/instrument_type/price_tick/price_decimals`；这些字段只用于页面，不写入 Relay 自建证券主数据。
6. 页面同时服务测试和生产账户，但环境由服务端统一选择；生产交易权限受账户级 `trading_enabled`、启动脚本风险确认和 API 写权限共同控制，当前生产全部只读。

## 平仓持仓基线缺失

12月9日补充服务端诊断：普通平仓必须使用当前来源、OC会话、连接代次和柜台交易日的完整持仓查询，不能沿用昨天的页面持仓，也不能仅从本地开仓成交推断全账户可平量。

- 没有匹配的持仓查询发布记录时，返回HTTP503及`error.detail.reason=current_session_position_query_required`，明确本次未登记或发布新命令；不再只给笼统的可平量核对提示。数据库读取失败、已有查询失败/未完成、持仓不足仍分别保留原保护，不误报为没有查询。
- `order-preview`只检查价格、权限及市场意图，不完成持仓预留；`price_valid=true`和空`blockers`不代表平仓可发送，`can_submit`仍为false。真正发送时继续原子核对基线、冻结、成交与本地平仓占用。
- 恢复步骤是经既有登记/发送入口发一笔当前会话的只读持仓查询，等待完整结果落库后核对可平量；不自动重发平仓、不换请求键规避未知执行，也不启用“持仓不足测评”绕过普通检查。已有平仓预留需要原有基线衔接，不能直接覆盖。

本次现场已补齐TEST当前会话的完整持仓并通过平仓通路只读核验，未发新报撤。诊断源码和回归已补齐，尚未部署该提示增量；未重启服务或切换生产环境。现场原文与核验输出保存在忽略目录`.runtime/close-baseline-20261209/`。

## 后续工作

1. 在 Meridian 提供更完整证券主数据搜索能力后，增强代码输入的名称/拼音补全。
2. 增加订单详情里的前置原始 reply/event 链路查看。
3. 在现有页面和绩效 Playwright 冒烟测试上继续扩展账户切换、异常接口和写权限护栏场景。

## 独立研究成本视图

2026-11-14新增 `/trade#research`，位于侧栏“分析 / 研究成本”，不替代正式绩效。选择账户后只读取版本目录，必须显式选择版本并查询，无默认latest。支持交易日、状态、成本类别、代码/成本桶筛选，日期/代码/数量/成本排序，以及20/50/100条分页。

详情保留研究和正式成本的全部字段，缺失显示`--`；申赎成本转出不称作亏损，成分股估值基数不称作买入成本。CSV导出当前筛选的全部行而非当前页，包含账户/版本/SHA、审计一致性、双方期末数量/成本及整数微元差额，缺失为空。切换账户、版本、离开视图、请求失败都会撤销旧请求并清空结果，避免跨账户残留。

只读接口：

- `GET /v1/accounts/{account_id}/performance/research-cost-versions`
- `GET /v1/accounts/{account_id}/performance/research-cost-comparison?version_id=...`

账户必须存在配置路由，版本归属由数据库查询限定；所有结果`Cache-Control: no-store`。无写入接口，无在线迁移，无行情请求或正式计算依赖。`anchor_and_allocations_match`只验证期初成本及活动分配审计，不代表所有订单/成交/行情和清算事实已复核；`economic_nav_publishable=false`保持不变。完整边界与复验见[研究成本终端验收](FUYING13_BROKER_ASSET_SCOPE_20261028.md#研究成本终端与只读接口)。
