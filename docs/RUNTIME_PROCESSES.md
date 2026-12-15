# Relay 常驻进程

当前拓扑核对：`2026-12-14`；下方生产双进程机制最初记录于 `2026-08-02`。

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

后续 `998a198` 的现金调整代码比此程序新。12月15日只读复核，默认路径的磁盘文件已是 `57553cf`，早于单户净值与对账原子发布；这不证明任一次任务实际执行版本，也不是批准摘要。旧线上两套盘后任务均有按时间戳重建逻辑，指定路径不等于固定版本。[固定盘后发布程序](OPERATIONS.md#固定盘后发布程序)已在独立工作树验证，未替换线上任务或计划。以下检查不启动服务或构建：

```bash
go version -m "${RELAYCTL_BIN:-.runtime/bin/relayctl}"
sha256sum "${RELAYCTL_BIN:-.runtime/bin/relayctl}"
curl -fsS http://127.0.0.1:9092/healthz
```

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

## 环境切换

本机环境切换继续使用：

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
