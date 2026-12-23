# relay 运行配置与任务管理

更新时间：`2026-09-18`

## 配置文件口径

真实数据库、Redis、账户路由等连接凭据可以放在部署机本地配置文件中，但不要提交到 Git。

推荐路径：

| 文件 | 是否提交 | 说明 |
| --- | --- | --- |
| `config/relay.example.yaml` | 是 | 配置模板，只放占位符 |
| `config/relay.test.example.yaml` | 是 | 券商测试环境模板，只放占位符 |
| `config/relay.prod.example.yaml` | 是 | 生产环境模板，只放占位符 |
| `config/relay.test.yaml` | 否 | 部署机测试配置，可包含测试凭据 |
| `config/relay.local.yaml` | 否 | 本地开发配置，可包含本地凭据 |
| `config/relay.prod.yaml` | 否 | 部署机生产配置，可包含真实凭据 |
| `config/relay.credentials.env` | 否 | OC 凭据主密钥和 Web 管理令牌，仅允许 `0400/0600` |

仓库通过 `.gitignore` 忽略 `config/*.yaml` 和 `config/*.yml`，只允许提交 `*.example.yaml` 或 `*.example.yml`。

华鑫登录凭据不再写入账户 YAML 或 OC 公共 `config.ini`。加密托管、轮换和停用流程见 [OC_CREDENTIAL_MANAGEMENT.md](OC_CREDENTIAL_MANAGEMENT.md)。

建议部署时使用：

```bash
export RELAY_CONFIG_PATH=/home/ti-relay-trader/config/relay.prod.yaml
```

配置文件权限建议：

```bash
chmod 600 /home/ti-relay-trader/config/relay.prod.yaml
```

## 配置内容

配置文件建议覆盖：

1. 9092 服务地址和最终服务口径。
2. PostgreSQL 连接 DSN、连接池参数。
3. Redis URL、env、broker、gateway。
4. account 到 broker/gateway/stream prefix 的多账户路由，以及账户别名默认值 `alias`。
5. 订单/成交事件驱动的资金持仓自动刷新限频参数。
6. 服务业务时区，统一为 `Asia/Shanghai`。
7. 日志级别和输出格式。
8. 后台任务开关和 cron 时间。

真实 PostgreSQL、Redis 等访问方式查阅 `http://doc.quantstage.com`。

当前实现：

1. Go 配置包位于 `internal/config`。
2. 支持 `docs`、`api`、`worker` 三种服务运行模式。
3. 支持 `service.environment=test|production` 显式标记运行环境，默认 `test`。
4. 支持从 `RELAY_CONFIG_PATH` 或 `-config` 指定的 YAML 文件读取配置。
5. 文档门户会用配置中的 `service.public_url` 和 `service.docs_addr` 覆盖默认值。
6. API 模式会使用 `service.api_addr`，并提供 `/healthz`、`/v1/status`、`/v1/accounts` 等基础接口；`/v1/status` 会返回 PostgreSQL、Redis、订单服务、行情代理、事件流和自动刷新状态摘要。
7. worker 模式会连接 PostgreSQL 和 Redis，持续消费 `reply/event/hb/dlq`，通过 `stream_checkpoints` 持久化每条 stream 的 `last_stream_id`。
8. 自动资金持仓刷新默认开启，订单/成交事件落账后会按账户合并并限频发送 `account.asset.query` 和 `account.positions.query`。
9. 默认业务时区为 `Asia/Shanghai`，配置加载会校验 `service.timezone` 是否为合法 IANA timezone。
10. 已校验服务模式、运行环境、业务时区、日志级别、日志格式、数据库连接池参数、自动刷新参数、重复账户路由、账户交易开关和 Redis Stream 前缀一致性。

## 测试/生产切换

测试环境和生产环境不要通过临时编辑同一个配置文件切换。推荐固定两份本地未跟踪配置：

```bash
cp config/relay.test.example.yaml config/relay.test.yaml
cp config/relay.prod.example.yaml config/relay.prod.yaml
chmod 600 config/relay.test.yaml config/relay.prod.yaml
```

9092 首页的“运行环境控制”会展示两类候选环境：

1. 测试环境：优先读取 `config/relay.test.yaml`，如果不存在则读取历史兼容的 `config/relay.local.yaml`。
2. 生产环境：读取 `config/relay.prod.yaml`。

首页只展示配置摘要和本机命令，不提供公网可点击切换按钮。真实切换必须登录部署机执行脚本：

切换测试环境：

```bash
scripts/switch-relay-env.sh test
```

切换生产环境：

```bash
scripts/switch-relay-env.sh production
```

默认切换会先执行目标数据库的全部待办迁移。仅切换环境、不发布尚未上线模块时，先核对目标数据库版本与 API/worker 的实际依赖；确认兼容后可显式保留原 schema：

```bash
scripts/switch-relay-env.sh production --skip-migrations
```

此选项不绕过生产下单权限检查。2026-11-07 切回生产时，A股 API/worker 不依赖独立 CTP 模块，生产保留000032，未应用 CTP 000033-000041。后续版本须重新核验，不能将跳过迁移作为默认发布方式。切换后检查域名 `/v1/status`、API/worker、账户权限及迁移状态；非交易日 `off_hours` 不代表柜台在线验证通过。

生产 Redis 的 host、port、auth、db 只写入 `config/relay.prod.yaml` 或进程环境变量，不写入 README、docs、示例配置、脚本或 Git commit。当前收到的生产 Redis 凭据尚未写入仓库。

生产配置必须显式设置：

```yaml
service:
  environment: "production"

redis:
  env: "prod"

accounts:
  - enabled: true
    alias: "生产账户"
    trading_enabled: false
    simulated: false
```

上线顺序：

1. 先保持生产账户 `trading_enabled: false`，启动只读链路。
2. 执行 `relayctl redis-scan -config config/relay.prod.yaml`，发现生产 Redis 中实际存在的账户 stream 前缀。
3. 将确认后的账户写入本地未跟踪配置 `accounts[]`，继续保持 `trading_enabled: false`。
4. 执行 `relayctl redis-probe -config config/relay.prod.yaml`，确认已配置账户的只读 stream、心跳和命名空间。
5. 检查 `GET /v1/status`，确认 `environment=production`、Redis/PostgreSQL 为 `ok`，账户摘要符合预期。
6. 打开 `/trade`，确认顶部显示“生产环境”红色标识，并核对账户号、broker、gateway。
7. 手动评审 `accounts[].stream_prefix`，必须等于 `relay:<redis.env>:v1:<broker_id>:<gateway_id>`。
8. 完成只读验证后，再把需要交易的生产账户 `trading_enabled` 改为 `true` 并重启服务。切换脚本默认拒绝带生产下单权限的配置；确需开放时必须在服务器本机执行 `scripts/switch-relay-env.sh production --allow-production-trading` 并输入确认短语。
9. 首次生产写入只发小额/最小单位测试单，确认订单、成交、撤单、资金持仓刷新和账本落盘全链路正常。

华鑫 7x24 柜台的 `order_entry_schedule` 只允许出现在测试环境账户配置中。Relay 将集合竞价和两段交易时间列为可报单窗口，排除 5 分钟、10 分钟休市以及结算阶段；生产配置出现该字段会拒绝启动，生产继续使用正常 A 股交易时段。完整示例见 `config/relay.example.yaml`。

### OC v1.2 Redis ACL

OC v1.2 为保证 Relay `gateway_order_id` 跨 OC 重启稳定，会在 Redis 保存交易幂等和订单身份 token 映射。OC 使用的 Redis 账号除 Stream 命令外，必须允许 `GET` 和 `SET ... NX EX`，并授权以下 key pattern：

```text
relay:{env}:v1:huaxin:{gateway_id}:cmd.trade:idempotency:v1:*
relay:{env}:v1:huaxin:{gateway_id}:cmd.trade:order-identity:v1:*
```

Relay 不生成、不解析 OC 内部 `oc#...` token，也不访问上述映射来重建订单 ID。ACL 不满足时，OC 应在调用柜台前拒绝新订单，不能静默降级为重启后 ID 可能变化的模式。该项需要在恢复生产交易权限前由部署侧逐账户验证。
配置加载会阻止以下明显危险配置：

1. 未知 `service.environment`。
2. `trading_enabled=true` 但账户 `enabled=false`。
3. 生产环境中 `trading_enabled=true` 且 `simulated=true`。
4. 生产环境配置测试柜台 `order_entry_schedule`。
4. 账户 `stream_prefix` 与 `redis.env`、`broker_id`、`gateway_id` 不一致。
5. `database.dsn` 的实际库名与 `database.expected_name` 不一致；校验错误不会回显数据库凭据。

注意：券商测试环境的 Redis Stream namespace 可能仍使用 `relay:prod:*`，所以 `redis.env=prod` 不能单独表示生产。以 `service.environment`、配置文件路径、账户权限和页面环境标识共同判断当前运行态。

## SDK 与落库隔离

Python SDK 和策略程序不承载测试/生产环境选择。SDK 只连接 relay 的 `base_url`，后端实际使用测试 Redis 还是生产 Redis，由 relay 服务端配置文件、账户路由和 `trading_enabled` 决定。策略侧应读取 `/v1/status.environment` 和 `/v1/accounts` 做运行前自检，但不要在 SDK 内维护另一套环境切换逻辑。

`accounts[].alias` 是 UI 和人工识别的默认别名，不参与 Redis Stream 命名、账本唯一键、幂等键或权限判断。多账户环境中建议为每个账户设置短别名，例如“生产查询账户”“一号量化”“高频测试”等；交易终端会优先显示别名，同时保留账号用于核对。

交易终端顶部账户区域的“别名”按钮会调用 `PATCH /v1/accounts/{account_id}/alias`，把用户修改写入 PostgreSQL `accounts.account_name`。`GET /v1/accounts` 读取账户列表时会优先使用落库别名，若落库值为空则回退到配置文件里的 `accounts[].alias`。首页接入账户表格和 `/operations` gateway/账户筛选器使用相同优先级，运维页仍在别名下保留 `account_id` 便于精确排错。别名修改只允许写入当前服务配置中存在的账户，不会改变 broker/gateway/stream prefix、账户权限或下单开关。

账户停止接入但仍需保留历史账本时，必须保留该账户的完整 `accounts[]` 路由，仅设置 `enabled: false` 和 `trading_enabled: false` 后重启 API/worker。停用账户仍由 `/v1/accounts` 返回，历史订单、成交、资金、持仓和绩效继续从 PostgreSQL 读取；盘前初始化、收盘捕获、默认结算、Gateway 监控和主动刷新不再选择该账户，刷新及交易命令会被服务端拒绝。worker 仍可归档 OC 停止前已经进入 output stream 的尾部事件。不得通过删除数据库账户、历史记录或 Redis Stream 达到停用目的。完成后应确认 `/v1/status.accounts` 的 `configured` 数不变、`enabled` 减一，且 `/v1/account-routes` 中该账户为 `enabled=false/query_enabled=false/trading_enabled=false`。

仅暂停交易、仍需持续持仓和盘后采集时，保留 `enabled: true`，只关闭 `trading_enabled`；这是交易只读，不是停止接入或清仓。核对公网路由的查询权限仍为true、交易权限为false，其他账户不变。没有明确恢复指令时不自动重新开启交易。重载前同时核对API与worker的实际构建版本及配置兼容性，不能只凭源码解析通过就认定旧worker也能读取新增配置；不得为了单个账户开关顺带部署未验收的开发版本或数据库迁移。

测试和生产现在使用独立 PostgreSQL 数据库：测试为 `relay_trader_test`，生产为 `relay_trader`。未跟踪配置必须分别声明匹配的 `database.expected_name`，服务在连接前解析 DSN 并拒绝串库。可执行以下命令核验两套配置的实际数据库身份和 migration 版本，输出不包含 DSN：

```bash
scripts/check-database-isolation.sh
```

页面和 SDK 查询生产数据时仍必须显式选择账户，不能用无账户过滤的研究导出结果直接混用测试/生产。

## 时区口径

relay 的业务时间统一使用 `Asia/Shanghai`，即东八区 UTC+8。A 股交易日、盘前初始化、收盘后结算、对账批次、报表展示、页面时间和 cron 调度都按这个时区解释。

建议：

1. 配置文件显式设置 `service.timezone: "Asia/Shanghai"`。
2. cron、systemd timer 或其他调度器显式设置 `CRON_TZ=Asia/Shanghai` 或等价配置。
3. 文档和日志不要使用容易歧义的三字母时区缩写，需要写时区时使用 `Asia/Shanghai` 或 `+08:00`。
4. 数据库继续使用 `timestamptz` 保存绝对时刻，业务展示和报告按 `Asia/Shanghai` 转换。

交易日主流程见 [docs/TRADING_DAY_WORKFLOW.md](/home/ti-relay-trader/docs/TRADING_DAY_WORKFLOW.md:1)。

## 自动资金持仓刷新

生产由独立 `relay-worker` 监听订单和成交落账结果；开发环境若保留内嵌同步，则由 docs/API 进程执行相同逻辑。如果某个账户出现 `order.event` 或 `fill.event`，worker 会按配置向该账户的 `cmd.query` 写入一轮资金和持仓查询命令。

默认配置：

```yaml
auto_refresh:
  enabled: true
  debounce_seconds: 2
  cooldown_seconds: 20
  timeout_seconds: 10
```

含义：

1. `debounce_seconds`：同一账户密集订单/成交事件先合并，等待该秒数后发查询。
2. `cooldown_seconds`：同一账户发出一轮资金+持仓查询后，冷却期内的新事件会继续合并到下一轮，避免高频查询柜台。
3. `timeout_seconds`：发布查询命令到 Redis 的单轮超时。
4. `enabled: false` 可关闭自动刷新，页面仍可通过手动刷新按钮发送查询。

## 运行模式

默认文档门户模式：

```bash
go run ./cmd/relay-docs -root .
```

指定配置文件：

```bash
RELAY_CONFIG_PATH=/home/ti-relay-trader/config/relay.prod.yaml go run ./cmd/relay-docs -root .
```

`cmd/relay-docs` 继续支持 `docs/api/worker` 兼容模式。正式生产使用独立 `cmd/relay-worker`，无需把共享生产配置的 `service.mode` 临时改成 `worker`。

worker 模式示例：

```bash
go run ./cmd/relay-worker -config /home/ti-relay-trader/config/relay.prod.yaml
```

生产已将 API/docs 和 worker 拆开部署；跨进程账本事件通过 PostgreSQL `LISTEN/NOTIFY` 回到 9092 SSE hub，HTTP 重启不影响 Redis checkpoint 推进。

### 批量发布

待部署版本按批次申请一次授权，不按提交逐个申请。先列出本批已验证且兼容的版本、影响范围和回退点，在隔离工作区合并演练；将生产计划直接导入的脚本和 SDK 也计入发布。授权后按依赖顺序安装，统一复核版本、巡检、计划及权限，记录实际生效范围。验证失败停止后续安装，说明已生效项和剩余项。历史备份、未验收功能及超出授权的迁移、切环境、交易和数据修订不并入批次。

### 9092 常驻服务脚本

容器内由 `scripts/relay-runtime-service.sh` 统一守护 API 和 worker；两个进程仍可独立操作。9092 日志写入 `/var/log/relay/relay-api.log`，worker 日志写入 `/var/log/relay/relay-worker.log`，PID 和当前/上一版本二进制位于未跟踪 `.runtime/`。

发布与定时任务互斥时，各层 `flock` 均用 `-n -o`（`--close`），由父进程持锁至命令结束。不要用 `-F` 将锁传给常驻服务；`setsid` 不会释放继承的文件描述符。发布后检查新 PID 的 `/proc/<pid>/fd`，并在任务空闲时用同组锁执行 `true` 验证可用。若发现占用，先核实具体持有者与任务时点，不要删除锁文件。参见[12 月 17 日处理记录](RUNTIME_PROCESSES.md#12月17日外部拒单归档明细发布)。

常用命令：

```bash
scripts/relay-runtime-service.sh probe
scripts/relay-runtime-service.sh status
scripts/relay-docs-service.sh restart
scripts/relay-worker-service.sh restart
scripts/relay-runtime-service.sh rollback-api
scripts/relay-runtime-service.sh rollback-worker
```

启动脚本的防继承改动需与 `scripts/relay-service-exec.py` 配套安装。先安装该文件，再更新两个服务脚本；仅替换脚本无需重启。下一次启动时，`setsid` 内的 Python 引导程序关闭标准输入、输出及错误之外的文件描述符，随后用 `exec` 原位执行目标程序。外层锁仍保护整个启动过程。该机制不解除现存进程的锁，不代替发布时使用 `flock -n -o` 及事后复核。

隔离回归：`go test -race ./cmd/relay-worker -run 'Test(ServiceStart|WorkerStop)' -count=1`。测试使用临时文件锁和本机就绪替身，不依赖真实服务或交易账户。

安装容器启动自恢复和进程健康守护：

```bash
scripts/relay-runtime-service.sh install-cron
```

该命令会删除旧的 `RELAY_DOCS_AUTOSTART` 块，并在 root crontab 中维护 `RELAY_RUNTIME_AUTOSTART` 块：

```cron
# RELAY_RUNTIME_AUTOSTART_BEGIN
@reboot cd /home/ti-relay-trader && /home/ti-relay-trader/scripts/relay-runtime-service.sh start >> /var/log/relay/relay-runtime-service-cron.log 2>&1
* * * * * cd /home/ti-relay-trader && /home/ti-relay-trader/scripts/relay-runtime-service.sh start >> /var/log/relay/relay-runtime-service-cron.log 2>&1
# RELAY_RUNTIME_AUTOSTART_END
```

脚本启动前会做生产护栏检查：当 `RELAY_EXPECTED_ENV=production` 时，配置必须声明 `service.environment=production`；如果配置里存在 `trading_enabled: true`，脚本默认拒绝自动启动，除非显式设置 `RELAY_ALLOW_PRODUCTION_TRADING=true`。因此生产下单权限不会因为容器重启被静默放开。

统一分钟计划调用 `start`，生产禁启时改为[只读巡检](RUNTIME_PROCESSES.md#容器自启动)。手工用 `scripts/relay-runtime-service.sh probe` 核对 PID 和轻量健康端点，不设置交易放行变量。API `/healthz` 存活不表示 `/v1/status` 正常；后者还会查询 Meridian 交易日信息。详见[批次记录](RUNTIME_PROCESSES.md#12月17日巡检与费用分页合并发布)。

## 日志与响应

当前 Go 服务使用结构化日志：

1. 默认 `service.log_format=json`，可改为 `text`。
2. 默认 `service.log_level=info`，可设为 `debug`、`warn`、`error`。
3. HTTP 请求日志包含 `request_id`、method、path、status、bytes、duration_ms、remote_addr。
4. API 模式统一返回 JSON envelope，包含 `ok`、`data` 或 `error`、`request_id`、`time`。

## 健康检查口径

1. `GET /healthz` 只用于进程存活探测，不做数据库或 Redis ping。
2. `GET /v1/status` 用于服务状态和依赖健康检查，包含账户摘要、PostgreSQL、Redis、订单服务、Meridian 行情代理、SSE 事件流和自动刷新状态；任务状态页依赖这里的 Meridian 交易日结果判断“交易日任务运行/非交易日跳过”。
3. PostgreSQL 和 Redis 已配置时会执行短超时 ping；未配置时返回 `not_configured`，已配置但不可用时返回 `error`、`timeout` 或 `unavailable`。
4. 健康检查响应不返回 DSN、密码、Token、Redis URL 或底层错误原文，只返回通用摘要，避免把本地配置泄露到页面和日志里。

## 接口测试台

文档门户提供 Apifox 风格接口测试台：

```text
http://relay-trader.quantstage.com/api-console
```

当前测试台用于 API 联调和只读/写入接口验证。交易写接口已经接入测试账户链路；只有在启动配置包含 PostgreSQL、Redis、账户路由且账户 `enabled=true`、`trading_enabled=true` 时才可成功发布 Redis 命令。纯文档配置下，交易和账本接口会返回明确的服务不可用或空结果。

## PostgreSQL Migration

当前交易账本和位点 DDL 位于：

```text
migrations/postgres/*.up.sql
migrations/postgres/*.down.sql
```

真实 DSN 仍放在部署机本地配置或安全渠道。测试和生产数据库应应用 `000001` 到 `000030`。

当前环境已安装 `psql`，同时可使用内置 runner：

```bash
RELAY_DATABASE_URL=postgres://... go run ./cmd/relayctl migrate status
RELAY_DATABASE_URL=postgres://... go run ./cmd/relayctl migrate up
```

如果使用配置文件：

```bash
go run ./cmd/relayctl migrate up -config config/relay.local.yaml
```

完整 migration/repository 临时库回归：

```bash
scripts/test-postgres-integration.sh
```

该脚本自动创建唯一临时数据库、执行全部 migration、运行真实 repository 幂等测试，并在退出时销毁临时库。

生产全量备份、SHA256/manifest 校验、临时恢复和按交易日 raw archive 重放见 [DATABASE_BACKUP_RESTORE.md](DATABASE_BACKUP_RESTORE.md)。常用命令：

```bash
scripts/backup-postgres.sh config/relay.prod.yaml outputs/backups
scripts/restore-postgres-drill.sh outputs/backups/relay_trader_*.dump 2026-07-31 config/relay.prod.yaml
```

## 前置测试环境

当前用户已启动前置程序测试环境，relay 已基于测试 Redis 跑通查询、下单、批量下单、撤单、reply/event 合并和 SSE 推送。继续联调时优先使用以下入口：

1. `relayctl redis-scan` 发现账户前缀，`relayctl redis-probe` 只读探测 `reply`、`event`、`hb`、`dlq` stream。
2. `/api-console` 或 SDK 发送资金、持仓、订单、成交刷新命令。
3. `/trade` 或 SDK 做小流量下单、批量下单、撤单。
4. `relayctl ledger-sync` 或 worker 回放/追赶指定 stream。
5. `/v1/status`、`/jobs` 和 `/trade` 检查依赖、任务和账本状态。

联调必须继续遵守凭据管理约定：Redis 密码、账号密码、柜台地址等只放本地未提交配置或安全渠道。

只读探测入口见 [docs/REDIS_STREAM_PROBE.md](/home/ti-relay-trader/docs/REDIS_STREAM_PROBE.md:1)。

## Gateway、Stream 与 DLQ 运维

### CTP 期货账户状态

`2026-11-18` 起，`/operations` 的账户表、筛选和在线数量同时纳入已配置的 TEST CTP 观察账户。`GET /v1/operations/status` 新增 `futures_accounts`，复用期货终端绑定的来源/run_id/epoch/原生身份校验，仅读取心跳，不加载历史查询账本或向 OC 发送查询。原 `gateways`、`summary`、`streams` 仍保持证券监控口径；页面单独合并期货在线数，不把未采集的期货 PEL/lag 记为零。

显示别名、账户、路由、最后心跳、登录/查询/结算/订单快照、OC 报撤声明及会话/交易日。超时和停止的心跳明确标为历史，终端只读权限不因 OC 报撤 ready 而开放。绑定缺失显示 `epoch_missing_or_changed`，不得重建旧键来消除显示错误；新联调路由须核验绑定后更新私有 manifest。生产不会读取 TEST CTP 观察账户，期货也不进入华鑫凭据管理列表。观察器未初始化时返回 `futures_error`，保留证券账户展示。

独立页面 `/operations` 和接口 `GET /v1/operations/status` 统一展示：

1. 每个 broker/gateway/account 的最新 OC 心跳、组件状态、账户级下单准入、下一次时段切换、pending trade/query 和最近 `BROKER_NOT_READY`。
2. `reply/event/hb/dlq` 的 Redis 最新 ID、PostgreSQL checkpoint、最近消费时间、累计处理/错误数和 lag。
3. DLQ 的待处理、已自动恢复、已确认、已忽略、已重放数量及原始报文。
4. `/v1/status.runtime` 的紧凑摘要，供首页、探针和外部监控读取。

默认阈值和写保护：

```yaml
operations:
  actions_write_enabled: false
  heartbeat_stale_seconds: 30
  lag_warning_entries: 500
  lag_critical_entries: 5000
  snapshot_cache_seconds: 5
```

lag 不是 Redis stream ID 的数值差。Relay 在 checkpoint 与最新 ID 不同时，通过有上限的 Redis 服务端遍历计算 checkpoint 之后的实际条数；达到 critical 上限后返回下界并标记 `lag_capped=true`，避免异常积压拖慢状态页。`hb` 用于读取最新 gateway 状态，不作为业务账本消费 lag。

告警窗口由 Meridian 交易日和 `08:55-15:30 Asia/Shanghai` 共同决定，与生产 OC 当前 15:30 关停计划一致。非交易日、盘前和关停后 gateway/stream 显示 `off_hours`，历史心跳、checkpoint 错误和 DLQ 证据仍保留可查。

测试环境若账户配置了 7x24 `order_entry_schedule`，运维窗口改由该时间表驱动且不受 Meridian 交易日限制；这项覆盖只对测试生效。`GET /v1/accounts/{account_id}/readiness?force=true` 用于策略写入前的强制准入检查。

DLQ 读取始终可用。审核动作使用以下接口，并写入不可变 `stream_dlq_reviews` 审计记录：

- `GET /v1/operations/dlq`
- `GET /v1/operations/dlq/reviews`
- `POST /v1/operations/dlq/review`

生产默认 `actions_write_enabled=false`。`replayed` 仅表示操作人记录“已通过受控流程重放”，该接口不会把原始坏消息自动重新发布到 Redis，避免误触交易命令。

`QUERY_INTERRUPTED` 有一个严格的自动恢复分支：同一查询命令的 `origin_message_id` 后续收到与 action 匹配的 `completed/is_last=true` 终态，并且成功终态晚于中断回报时，命令状态返回 `state=completed`、`success=true`、`recovered=true`，对应未人工审核的 DLQ 显示为 `recovered`，不计入 `pending_dead_letters`。该逻辑不删除或覆盖中断回报和 DLQ 原文；非 `QUERY_INTERRUPTED`、错误结果类型、缺失末页、成功后又中断等情况仍按矛盾终态告警。

### 检查点异常分类

[12月17日已发布](RUNTIME_PROCESSES.md#12月17日检查点异常分类发布)。`GET /v1/operations/status` 的 `streams[].checkpoint_error_state` 只标注仍有 `active_error` 的流。`summary.checkpoint_errors` 与 `/v1/status.runtime.summary.checkpoint_errors` 按流计数，不是订单数，也不与 `streams_attention` 相加。运维页按账户、流和异常分类筛选，展开可核对观测时间、原错误和 entry ID。

| 值 | 含义 |
| --- | --- |
| `historical_pending` | 历史未决。单一 `CHECKPOINT_ERROR` 在上海自然日之前观测，错误身份一致，位点已严格越过该 ID 并与非空流最新 ID 一致，无积压，后续最近批次解析、入账、死信及质量异常计数都为零。不是原业务已处理的证明。 |
| `observed_today` | 当日错误。单一错误身份及观测时间明确，即使后续已追平也保留当日标记。 |
| `paused_login` | 已按原规则识别为暂停账户的只读登录错误，积压为零；不据此抑制其他错误。 |
| `unverified` | 待核实。包括多错误、信息冲突、缺少观测时间或历史位点未证明追平等，先核对原始证据。 |

分类在原恢复判定之后计算，不写检查点、不豁免死信、不改变监控状态或交易准入。监控期的历史未决仍可引起整体降级，盘外 `off_hours` 也不表示未决问题消失。

**[未匹配的华鑫拒单](RUNTIME_PROCESSES.md#12月17日外部拒单归档明细发布)**：仅 `GET /v1/operations/status` 可补充 `streams[].archived_rejection`。展开事件流异常可见交易日、[委托核对码](TRADING_DAY_WORKFLOW.md#盘后采集覆盖核对)、回报累计成交 0 及委托量或限价缺有效正值的提示。描述的是该次回报与收件时的匹配结果，不是柜台拒绝原因，也不证明以后没有成交或已完成核销。

对当日或历史单条 `order not found` 告警，按物理流名和原 entry ID 一次批量查账本归档。须匹配环境、账户、网关、日期、外部编号和完整原错误，且原文明确为终态拒单、累计成交为零。读取失败、超时、缺证或冲突时只保留原告警；不读暂停账户的登录状态。不会在 `/v1/status`、交易或收件路径增加查档。隔离复验：`RELAY_TEST_BASELINE_PATTERN='Test(CurrentAccountBaselineUnmatchedExternalRejection|CheckpointRejection)' bash scripts/test-position-baseline-postgres.sh`。

12月20日上线：`MULTIPLE_CHECKPOINT_ERRORS` 保存的是同一收件批次中第一条错误的 ID 和信息，不能据此还原其他错误。若首条身份与时间一致且处理位点已经越过该条，可按上述条件只展示这一条，`archived_rejection.batch_first_only=true`。批次仍为 `unverified`，不可用累计错误数推断拒单笔数，也不能用一个样本核销整批。

### 历史检查点专项复核

`relayctl checkpoint-review` 仅处理华鑫实盘的两种已核实历史异常，默认只读。不是通用清警、重放或对账指令。每次传入明确的事件流错误 ID，不能用最新位点代替。

```bash
relayctl checkpoint-review -config "$CONFIG" -account "$ACCOUNT" -entry "$EVENT_ERROR_ID"
relayctl checkpoint-review -config "$CONFIG" -account "$ACCOUNT" -entry "$EVENT_ERROR_ID" -etf-reply "$REPLY_ERROR_ID"
```

- 单流：外部终态拒单，委托量、累计成交、剩余量及原生费用等明确为零，原生失败状态一致。核对完整外部身份，无关联交易、资金或未决差异。不能按证券代码或短委托号合并。
- 双流：仅凭归档，ETF 申购空代码回报为 `etf_cash_substitution_candidate`。核对原查询和唯一完成页、普通成交及组件划转逐条覆盖；每条例外须有对应原事件、已成申购委托及足额份额划转，未作为证券或现金入账。两条检查点同事务处置。
- 有券商证据时，双流命令追加 `-broker-prefix /受限目录/文件前缀`（不含下划线及表名），按原字节读取资金、资金流水、委托、成交、交割单五份 CSV，**按每行客户号和资金账户识别，不用文件名选户**。当前仅核对已观测的华鑫沪市外部申购编号格式，须有完整委托号、同日同秒同金额的零数量现金替代行、交割单、明确的替代现金划出流水和当日现金余额勾稽。成交号截断不能单独关联。匹配后为 `etf_cash_substitution_debit`，五表摘要纳入复核摘要；缺证或矛盾时报错，不退回候选。仅证实当日划出，不是最终退补清算（`cash_settlement_verified=false`），不额外扣现金、计份额或发布净值。
- 每条须为 `historical_pending`，未有旧核销记录，且 Redis 非空、最新 ID 与 PG 位点相符。保留原始检查点和预演结果至受限证据目录，人工复核后另取生产写入授权。只可对相同参数追加 `-apply-sha256 <本次 review_sha256>`；摘要绑定账户、错误 ID、观测时刻与证据，不是授权本身。变更时重查资料与流尾，任一不符即停。若提交结果未知先查检查点，不自动重试。
- 仅将对应 `metadata.active_error` 置为 null 并写入 `last_recovered_error` 及复核记录，保留错误原文、次数和收件位点。无服务重启、无 Redis 写入、无账务或权限变更。核对操作后 `/v1/operations/status` 与 `/v1/status`，不得把盘外状态当成盘中恢复。新异常按原规则告警。

隔离验收：指定本地 PostgreSQL 工具和 `RELAY_BASELINE_LOCAL_REDIS_SERVER` 后运行 `RELAY_TEST_BASELINE_PATTERN=TestCheckpointReview bash scripts/test-position-baseline-postgres.sh`。

## Cron 任务管理

后台批处理可以优先采用 cron 管理，适合以下任务：

1. 盘前初始化。
2. 收盘后结算。
3. 盘后对账。
4. 资产快照。
5. 持仓快照。
6. 账户盈亏统计。
7. 历史数据补拉。
8. 对账报告生成。

低延迟交易主链路、Redis Stream 实时消费和 9092 在线 API 不建议由 cron 触发，应使用常驻服务进程。

## 固定盘后发布程序

尚未切换到固定任务包的计划直接读取工作区，未经授权不要覆盖正在使用的脚本和 SDK。发布前选择与 API 计算口径及数据库版本兼容的 Linux 程序和任务版本，用独立受保护的绝对路径，不用软链接、不原地改写、不与开发构建共用目标。摘要来自已核准清单，不能在执行时对当前文件现算现批。

以下只读预检不启动发布程序、不访问账本，也不修改定时任务。由发布操作提供两个环境变量，前者为路径，后者为 64 位小写十六进制摘要。逐字核对 `go version -m` 的 `vcs.revision` 与预定发布提交，并确认 `vcs.modified=false`。嵌套工作树构建可能记录外层仓库的提交；标识不符时隔离产物，从独立干净副本重新构建，不能仅靠文件名或摘要放行。

```bash
go version -m "$RELAYCTL_BIN"
python3 src/relay/jobs/relayctl_release.py --check
```

### 固定日任务包

`RELAY_JOB_REVISION` 是已审核的 40 位 Git 提交，`RELAY_JOB_DIR` 是受保护父目录下全新的绝对目录。构建器只取该提交中登记的启动器、两个流水线脚本、任务模块及 Python SDK，不含配置、运行数据、分组发布器或未提交文件。构建会做导入和 Shell 语法检查，不执行任务。输出的摘要覆盖相对路径、内容和提交号，先离线独立复建比对，再登记到发布清单。

```bash
/usr/bin/python3 -I -S scripts/trading-job-release.py build "$RELAY_JOB_REVISION" "$RELAY_JOB_DIR"
```

从清单设置 `RELAY_JOB_SHA256`，并同时导出已有的 `RELAYCTL_BIN`、`RELAYCTL_SHA256` 和当前选户、日志目录等计划参数。以下步骤只读，须从实际部署根目录执行：

```bash
export RELAY_JOB_DIR RELAY_JOB_SHA256 RELAYCTL_BIN RELAYCTL_SHA256
/usr/bin/python3 -I -S scripts/trading-job-release.py check "$RELAY_JOB_DIR" "$RELAY_JOB_SHA256"
scripts/trading-jobs-cron.sh check-release
```

授权后选空闲时段，保存旧任务代码、程序、摘要和完整 crontab。核实原账户清单、时点、配置、日志和锁，在原预检环境执行 `scripts/trading-jobs-cron.sh pin-release`。它只允许更换发布入口和摘要，写前重读、写后比对。避免同时编辑，差异时停止，禁止用 `install` 绕过。核对 `status`：盘前、盘后及三行权威轮询应固定同一包，后四行仍须固定 CLI。未切换的旧计划兼容仅固定 CLI；已有任务包时漏传参数、部分切换或多个包混用均拒绝正常换版。

[12 月 22 日起](RUNTIME_PROCESSES.md#12月22日普通仿真持仓与采集计划)另有两条普通仿真采集计划，核对 7 条同一任务包。执行上面预检或固定版本切换前还需导出 `RELAY_SNAPSHOT_CATALOG`、`RELAY_SNAPSHOT_PROFILE`、`RELAY_SNAPSHOT_ACCOUNT`、`RELAY_SNAPSHOT_CTL_BIN`、`RELAY_SNAPSHOT_CTL_SHA256`，见[采集参数](TRADING_DAY_WORKFLOW.md#窗口内采集)。保留原账户路径和审批过的独立程序摘要，另持有对应 `/tmp/relay-snapshot-<账户>.lock`。不能把生产绩效 CLI 当作仿真采集 CLI。

[12 月 23 日已启用](RUNTIME_PROCESSES.md#12月23日普通仿真收盘估值发布)第 8 条[普通仿真收盘估值](TRADING_DAY_WORKFLOW.md#普通仿真收盘估值)。首次安装需单独批准计划变更；在原 7 条参数下先做正常 `check-release`，再按审批用 `RELAY_SNAPSHOT_CLOSE_ENABLED=true` 和 `install` 增加第 8 条。启用后所有预检和换版必须同样指定 `true`，不能漏传；明确停用时才以 `false` 安装回 7 条。`pin-release` 不能增删任务。保留原 crontab，检查同一任务包、原 5 条实盘参数和独立 CLI 摘要、账户锁及时间，写后再次 `check-release`。旧包不支持 `close`，不得在保留 8 条时回退为旧包。

任务在原锁内启动，先验证包的文件集合、模式、摘要，再从包内导入。目录 `0500`、文件 `0400`，使用任务所属用户，父目录和启动器必须可信。保留原 `RELAY_HOME`、外部配置、告警文件、日志和报告路径；计划中原 `PYTHONPATH` 不影响新入口。核对下次自然运行日志中的 `job release: revision=... sha256=...` 及逐户结果，预检通过不等于发布业务成功。

检查安装结果，避免与系统级计划重复执行。需要回退时按同一流程核对旧包及 CLI 摘要并换回；首次切换前的旧计划只能在确认无其他变更并获授权后连同原代码成套恢复。已尝试业务写入先查回执与账本，不删除标记或重跑。

## Cron 示例

以下为旧工作区模式的系统级时刻示例，含用户列，不含任务包或 CLI 固定参数，不要直接安装。实际用户级计划由脚本生成，不含用户列。正式启用前核对版本、9092 地址、账户范围、日志目录和输出目录：

```cron
SHELL=/bin/bash
CRON_TZ=Asia/Shanghai
TZ=Asia/Shanghai
RELAY_HOME=/home/ti-relay-trader
RELAY_CONFIG_PATH=/home/ti-relay-trader/config/relay.prod.yaml
PYTHONPATH=/home/ti-relay-trader/src:/home/ti-relay-trader/sdk/python
RELAY_BASE_URL=http://relay-trader.quantstage.com

# A 股交易日盘前初始化，09:01 Asia/Shanghai。前置程序 09:00 启动后再查询。
1 9 * * 1-5 root cd $RELAY_HOME && flock -n /tmp/relay-pre-open-init.lock python3 -m relay.jobs.pre_open_init --persist --trigger cron --output /var/log/relay/reports/pre_open_init.json >> /var/log/relay/pre_open_init.log 2>&1

# A 股生产环境盘后流水线，15:01 先独立捕获券商数据，再结算和计算绩效。
RELAYCTL_BIN=/approved/release/relayctl
RELAYCTL_SHA256=<approved-release-sha256>
RELAY_PERFORMANCE_ACCOUNT_IDS=307000051387,307000051388,314000046830,314000045768
1 15 * * 1-5 root cd $RELAY_HOME && flock -n /tmp/relay-post-close-pipeline.lock $RELAY_HOME/scripts/run-post-close-pipeline.sh >> /var/log/relay/post_close_pipeline.log 2>&1

# Meridian 16:30 启动、16:40/16:50 校准复验、17:05 状态机截止；Relay 17:10 首查，每 10 分钟重试至 19:10。
10,20,30,40,50 17 * * 1-5 root cd $RELAY_HOME && flock -n /tmp/relay-performance-canonical.lock $RELAY_HOME/scripts/run-canonical-performance.sh >> /var/log/relay/performance_canonical.log 2>&1
*/10 18 * * 1-5 root cd $RELAY_HOME && flock -n /tmp/relay-performance-canonical.lock $RELAY_HOME/scripts/run-canonical-performance.sh >> /var/log/relay/performance_canonical.log 2>&1
0,10 19 * * 1-5 root cd $RELAY_HOME && flock -n /tmp/relay-performance-canonical.lock $RELAY_HOME/scripts/run-canonical-performance.sh >> /var/log/relay/performance_canonical.log 2>&1
```

生产 OC 的部署计划当前在 15:30 关停。Relay 机器上另有一条 15:10 调用 `/home/dist/production_env/stop_services.sh` 的历史计划，该脚本只关闭本地行情采集进程，不包含 OC trader commander，不应再用它推断交易前置的关停时间。

11月16日起，盘后流水线的绩效账户取“配置名单、成功券商捕获、成功正式结算”的交集。单户结算错误保留在原任务和日志中，不再挡住其他成功户；全局错误仍停止。资金快照必须已写入，持仓写入数必须等于查询数（真实空仓0/0可通过），正式结算必须是同日、来自`broker_close`且非试算/仅快照。没有合格账户时不发布。该检查不放宽绩效引擎对成本、资金桥和最终性的要求。

注意：

1. 使用 `flock -n` 防止同一任务重复运行。
2. cron 日志写入 `/var/log/relay/`，并配置 logrotate。
3. cron 环境变量少，必须显式设置 `RELAY_CONFIG_PATH`。
4. 当前 Python jobs 通过 `PYTHONPATH=$RELAY_HOME/src:$RELAY_HOME/sdk/python` 复用仓库内源码和 SDK。
5. cron 时区必须和 `service.timezone` 保持一致，当前固定为 `Asia/Shanghai`。
6. 首次部署前在隔离环境验证任务，生产只做获准的操作。

首次安装或单独授权替换完整计划时才使用下列命令；仅更新发布程序使用上面的版本核对流程：

```bash
scripts/trading-jobs-cron.sh install
scripts/trading-jobs-cron.sh status
```

手动 dry-run 示例：

```bash
cd /home/ti-relay-trader
PYTHONPATH=src:sdk/python python3 -m relay.jobs.pre_open_init \
  --base-url http://relay-trader.quantstage.com \
  --dry-run \
  --output outputs/jobs/pre_open_init.dry-run.json

PYTHONPATH=src:sdk/python python3 -m relay.jobs.post_close_capture \
  --base-url http://relay-trader.quantstage.com \
  --dry-run \
  --output outputs/jobs/post_close_capture.dry-run.json

PYTHONPATH=src:sdk/python python3 -m relay.jobs.post_close_settlement \
  --base-url http://relay-trader.quantstage.com \
  --target-date YYYYMMDD \
  --skip-refresh \
  --dry-run \
  --output outputs/jobs/post_close_settlement.dry-run.json

PYTHONPATH=src:sdk/python python3 -m relay.jobs.performance_daily \
  --base-url http://relay-trader.quantstage.com \
  --account-id 307000051387 \
  --account-id 307000051388 \
  --account-id 314000045768 \
  --account-id 314000046830 \
  --output outputs/jobs/performance_daily.json

RELAY_PERFORMANCE_ACCOUNT_IDS=307000051387,307000051388,314000046830,314000045768 \
  scripts/run-canonical-performance.sh
```

盘后流水线输出三份独立 JSON 报告。`post_close_capture` 在 15:01 只校验数据库、Redis、订单服务和事件流，优先向所有账户发布资金、持仓查询，再发布订单、成交和费用查询；Meridian 即使 degraded 也不会阻断。查询终态和新鲜度通过后写入 `broker_close` 资金持仓，成功账户集合原样传给下游。生产 cron 的 OC 查询等待门限为 180 秒，可通过 `RELAY_REFRESH_TIMEOUT_SECONDS` 调整；OC 返回 `BROKER_NOT_READY` 时，任务按 `RELAY_TRANSIENT_QUERY_RETRY_SECONDS`（生产默认 5 秒）只重发失败步骤，直到成功或耗尽同一等待窗口。业务拒绝、协议错误和陈旧账本仍按原规则阻断。`post_close_settlement` 才校验 Meridian，并使用 `input_snapshot_type=broker_close` 生成正式 `close`、对账输入和差异；它带 `--skip-refresh`，不会再次连接 OC。若 Meridian 故障，捕获任务仍为成功，结算报告明确失败/延后；恢复后以 `--target-date YYYYMMDD` 重跑即可，不受 OC 已关闭或次日 current positions 覆盖影响。历史目标日使用 Meridian 官方 `security_ids + start_date/end_date + frequency=1d + adjustment=none` 批量取得未复权开收盘价；若任一正持仓仍无法形成有效市值，该账户不会覆盖已有 close，并在结算账户错误中列出最多 10 个缺失证券。正式结算成功后才启动 `performance_daily`。各任务均提供默认 60 秒依赖等待和多账户最多 3 路快照并发，完整查询证据保存在 PostgreSQL raw archive 和 `/v1/command-status/{origin_message_id}`。

`run-canonical-performance.sh` 不查询 OC。Meridian 16:30 启动权威任务，16:40/16:50 校准和复验，17:05 截止。Relay 从 17:10 每 10 分钟轮询至 19:10；同一交易日复用 `performance_canonical-YYYYMMDD-watermark-poll` 及 `/var/log/relay/reports/performance_canonical.json`。未达水位时等待，截止仍未就绪则报告上游阻塞。`/v1/status.job_runs` 与 `/jobs` 展示每日绩效和权威复算。

按[定时复算选户](TRADING_DAY_WORKFLOW.md#定时复算选户)核对 `RELAY_JOB_REPORT_DIR/performance_daily.json`、数据库中的同日盘后报告和当前资格。定时名单是上限，不是强制重算清单。脚本与盘后共用 `RELAY_PERFORMANCE_LOCK`，仍须配置同一已核准的 `RELAYCTL_BIN` 和 `RELAYCTL_SHA256`。新脚本与 Python 模块一起发布，不单独替换其中一个。

只有满足条件才调用 `relayctl performance-rebuild -persist`；之后记录 `trigger=meridian_canonical_ready` 的日绩效质量，不将它重新当作盘后选户依据。差异门限 `RELAY_CANONICAL_NAV_DELTA_WARNING_CNY` 与 `RELAY_CANONICAL_NAV_DELTA_WARNING_BP` 默认 50 元和 0.1 bp。任务执行成功仍可能有单户阻断，应查 `.review` 和账户报告；不能删除旧标记或改名单重发。

快照恢复默认仍使用实际调用时间。仅当资金/持仓账本内容已确认来自原任务且不能再次查询柜台时，才可传入 `--skip-refresh --snapshot-only --snapshot-captured-at '<RFC3339 +08:00>'`，按原始业务时间幂等补写。`snapshot_only` 必须和 `captured_at` 同时使用，只固化源资金/持仓，不按当前行情重估，不读取当前订单/成交，也不写 reconciliation；API 还会校验 `captured_at` 的日期必须与 `trade_date` 一致。

若盘中当前账本已被后续查询覆盖，不得再使用上述模式把当前值标成日初。此时只允许从 `raw_stream_messages` 按原始 `origin_message_id` 恢复，并逐账户验证唯一成功终态、路由账户、证券集合、数量及捕获时间。资金和持仓证据分别判定：仅持仓证据完整时只恢复 open 持仓，open 资金继续缺失并触发前收盘经济资产回退；只有存在同一盘前窗口的成功资金回报时才能恢复完整 open 资产。原任务失败终态和错误报告必须保留，恢复证据通过 `report.recovery` 与快照 `raw_payload` 追加审计。

局部账户恢复完成后，必须再对当日全部启用账户执行一次 `post_close_settlement --skip-refresh`，让最新任务报告形成完整的账户集合，避免复核页把未包含在局部报告中的已成功账户误判为 `post_close snapshot is missing`。同一稳定结算批次重跑时，本轮不再出现的旧 open 断点会自动转为 `resolved`，并记录 `resolution_source=successful_settlement_rerun`；原始断点内容和 Redis/数据库审计证据继续保留。

任务报告需要进入 9092 状态面板时，使用 `--persist`。该参数会调用 `POST /v1/jobs/runs` 写入 PostgreSQL `job_runs`，`/v1/status` 展示最近盘前、盘后和绩效任务摘要，`/jobs` 提供页面化任务监控。任务状态页会读取 `/v1/status.trading_day.is_trading_day`；Meridian 明确当天不是交易日时，`phase=non_trading`，计划显示为“非交易日跳过”，避免工作日休市被误判成“今日未完成”。

每日任务已内置 `relay.alert.v1` 通用 JSON Webhook。任务失败、快照阻断和绩效计算阻断为 `critical`；单账户查询异常及费用数据待完善的绩效账户为 `warning`；刷新超时同时标记 `refresh_timeout` 与 `snapshot_blocked`。绩效 `not_applicable` 不发送通知。同一轮多账户异常只聚合投递一次。正常成功、非交易日正常跳过不发送，`--dry-run` 始终抑制通知。每条通知带稳定 `dedupe_key` 和 HTTP `Idempotency-Key`，网络异常、429 和 5xx 最多重试 3 次。投递结果保存到同一条 `job_runs.report.alert_delivery`，可在 `/jobs` 的“告警”列查看；任务结果与通知状态相互独立，通道关闭或投递失败不会把已成功的账表任务改判为失败。

真实配置只允许写入被 Git 忽略的 `config/relay.alerts.env`，建议权限为 `0600`：

```bash
cp config/relay.alerts.env.example config/relay.alerts.env
chmod 600 config/relay.alerts.env
```

```dotenv
RELAY_ALERT_ENABLED=true
RELAY_ALERT_ENVIRONMENT=production
RELAY_ALERT_PUBLIC_URL=http://relay-trader.quantstage.com
RELAY_ALERT_WEBHOOK_URL=https://<internal-alert-gateway>/relay
RELAY_ALERT_WEBHOOK_TOKEN=<bearer-token>
RELAY_ALERT_TIMEOUT_SECONDS=5
RELAY_ALERT_MAX_ATTEMPTS=3
```

环境变量优先于文件配置；可用 `RELAY_ALERT_CONFIG_PATH` 指向其它受控路径。Webhook URL 和 Token 不写入任务报告或日志。未配置接收端时保持 `RELAY_ALERT_ENABLED=false`；异常任务的 `alert_delivery.status=disabled` 在页面显示“检测到告警 · 未配置外部通知”，无异常任务显示“未检测到告警”。

配置完成后先发送一条不写账本的 `info` 测试通知：

```bash
PYTHONPATH=src python3 scripts/test-job-alert-webhook.py
```

命令只输出状态码、尝试次数、耗时和去重键，不输出 URL 或 Token。返回 `delivered` 后，再等待真实交易日任务验证 `warning/critical` 展示。

`GET /v1/jobs/runs?trade_date=YYYYMMDD&job_name=pre_open_init,post_close_settlement,performance_daily` 返回指定交易日任务记录。`GET /v1/reconciliations/review-report?trade_date=YYYYMMDD` 聚合任务报告和对账差异，按账户输出日初/日终资产、持仓、订单、成交、未终态订单、开放差异、快照是否落盘及阻断原因。`/jobs` 的交易日选择器、账户复核表和“导出 JSON”使用同一只读接口。

12月20日上线：复核接口在每个 `open/close` 下增加 `count_sources`，逐项说明 `positions_count/orders_count/fills_count/non_terminal_orders` 的来源。旧数值字段保留兼容，不能仅凭 0 判断空仓或当日无交易。落盘结果且该项有效为 `snapshot`；缺结算行时有明确标记的当前持仓为 `ledger_pages_complete`、委托成交为 `sample`，都不是收盘证明。未采集、读取失败或旧报告来源不明为 `unavailable`，任务页显示 `--`。来源标签不改变复核状态，也不代替交易基线。

12月21日上线：[委托和成交完整分页](TRADING_DAY_WORKFLOW.md#委托成交摘要分页)后也可标为 `ledger_pages_complete`，不再将新报告计为样本。仅保存快照（含 `broker_close`）时不显示未统计的交易数；采集任务另外列示账本计数或旧样本、费用完整条数/总条数。任一户缺范围、无有效数量或新旧口径混用，不将其他户小计当全体结果。

## 待增强项

当前仍需补齐：

1. 正式部署脚本、systemd unit 或 `/etc/cron.d/relay-trader` 模板。
2. cron 安装后验收 `/v1/status` 和 `/jobs` 中的日流程最近运行状态。
3. 将 `/v1/status.runtime` 的 warning/critical 状态接入外部告警通知。
4. 为通用 Webhook 配置真实内部接收端，并在交易日验收 `delivered`、幂等去重和接收端展示。
