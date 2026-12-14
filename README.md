# relay - TI Relay Trader

Relay 负责账户路由、交易命令、可靠收件、账本、交易日任务和绩效；OC 对接柜台，Meridian 提供行情，Chronos 消费数据并执行策略。

## 新进程接手

1. 读 [AGENTS.md](AGENTS.md)，检查 Git 工作区，保留用户未提交修改。
2. 读本页和[当前路线图](docs/ROADMAP.md)，选择一个明确任务；历史归档不必通读。
3. 涉及线上工作时先执行下方只读检查。文档、旧 session、昨日 ready 都不能代替当前状态。
4. 只按任务读取专项文档和测试入口。源码提交不等于已部署，离线测试不等于在线验收。
5. 完成迭代后审查 diff、运行相关测试、检查敏感信息并提交本地 Git；不自动推送或部署。

## 运行摘要

以下是截至 **2026-12-14** 的核对结果，不是持续更新的实时状态。

| 项目 | 当前安排 |
| --- | --- |
| 工作目录 / 业务时区 | `/home/ti-relay-trader` / `Asia/Shanghai` |
| 公网入口 | `http://relay-trader.quantstage.com`，主 API 端口 `9092` |
| 主服务 | 保持生产；API 与账本 worker 独立运行，不为期货联调整体切 TEST |
| 生产账户 | 6 个配置、3 个启用、2 个可交易；债享5号/富盈13号可交易，涌盈 `307000051388` 暂停交易，保留只读采集，暂停期间不检查柜台登录 |
| 期货 TEST | `/futures-test/` 使用独立后端、收件器和数据库；飞泰固定路由 `test / ctp_1022 / 600102001` |
| TEST 权限 | 人工限价持续授权；暂停新报单的真实控制已上线，撤单/查询不受此暂停影响；授权不代替新鲜心跳及收件就绪 |
| 交付边界 | 12月9日用户确认飞泰券商测试全部通过，不再重复测评；等待正式 CTP 账户与环境后整合生产。生产业务核验、CFFEX 日盘及完整当前账户基线仍单列 |
| 待关注 | [债享暂定净值](docs/PERFORMANCE_BLOCK_REVIEW_20261211.md#债享12月14日补发布)已至12-11，沪深回购修复已上线，待验盘后自动接续；[富盈、智算、涌盈](docs/BROKER_PERIOD_NAV_RECOVERY_20261214.md)已按券商CSV续接至12-10，逐笔账本/清算缺口仍保留 |

12-11已窄范围发布账户启停API/页面及迁移69。12-14补发布四户历史暂定净值后，按授权更新生产 API 和盘后 relayctl，仅重启 API，见[发布记录](docs/RUNTIME_PROCESSES.md)。生产权限、TEST、原始回包、旧净值和每日任务报告未改。线上各服务并非同版，不能直接用 HEAD 覆盖。

## 当前优先级

完整缺项、负责人和验收条件见[路线图](docs/ROADMAP.md)。建议顺序，待用户确认排期：

1. 先处理生产数据可用性：每日绩效阻断、任务与业务结果分层。
2. 推进 Chronos 当前完整只读基线；飞泰券商测评已完成，不再占用开发主线。
3. 等正式 CTP 账户与环境到位，再接生产核验和终端归并；等待期间仅准备已知生产差距与发布清单。
4. N13 长期质量收敛、N15 产品级绩效分阶段推进。

## 不变边界

- **Relay 决策，OC 执行**：权限、时段、价格、数量、资金风险及结算决策在 Relay。OC 保留账户路由、编码、关联、幂等、可靠投递与执行未知不重发。
- **交付到 Redis**：OC 收到目标 Stream 的 XADD 成功响应和 entry ID 并持久保存后结束该条投递，不等待 Relay 落库回执；Redis 之后的续收、去重、账本和长期保存归 Relay/运维。
- **未知不补造**：accepted 不等于成交或撤成；查询完整性、字段质量、业务可用性分开。未知资金不直接进风控，缺失持仓不按清仓处理。
- **身份和原文保留**：重试沿用原命令身份；发布未知不换新 ID 重报。修复留审计、不覆盖原始事实；逐笔成交时间使用 `fill.matched_at`。
- **环境隔离**：独立 TEST 不改变生产账户权限；生产部署、迁移、切换、结算及交易按明确授权执行。只读 GET 不隐式发柜台查询。
- **正常重启自动接续**：按新鲜心跳识别新 session；Redis 实例变化须通过连续性核验，不要求用户每日手抄 run_id，也不把缺键当新路由重建。
- **首期生产只做中金所日盘**：普通编码不按交易所名称硬设白名单；不安排夜盘。OC 每日计划启停，固定 state/路由/epoch 不清空。
- **不扩建重复系统**：不建设模拟柜台、OC 历史账本或二次审批；本期不做 Relay 期货批量撤单。

## 只读检查与验证

```bash
git status --short --untracked-files=all
git ls-files --cached --ignored --exclude-standard  # 应为空；忽略规则不会自动解除旧文件跟踪
scripts/relay-runtime-service.sh status
curl -fsS http://127.0.0.1:9092/healthz
curl -fsS http://127.0.0.1:9092/v1/status

# 按改动选择测试；带业务端点/凭据的在线用例需单独确认
go test ./cmd/relay-docs
PYTHONPATH=sdk/python .venv/bin/python -m unittest discover -s sdk/python/tests -p 'test_*.py'
```

生产任务/报告入口为 `/jobs`、`/operations` 和 `/var/log/relay/reports/`；期货 TEST 日志为 `/futures-test/logs`，本地导出在 `logs/futures-test/`。不要把页面计数或进程存活当作柜台已就绪。

## 按需导航

| 任务 | 入口 |
| --- | --- |
| 架构、模块与数据 | [架构](docs/ARCHITECTURE.md)、[数据模型](docs/DATA_MODEL.md)；`cmd/`、`internal/`、`src/` |
| 运行与发布 | [运维](docs/OPERATIONS.md)、[进程](docs/RUNTIME_PROCESSES.md)、[迁移](docs/MIGRATIONS.md)、[备份恢复](docs/DATABASE_BACKUP_RESTORE.md) |
| 日常采集与绩效 | [交易日流程](docs/TRADING_DAY_WORKFLOW.md)、[绩效设计](docs/PERFORMANCE_ANALYSIS_DESIGN.md) |
| Chronos 基线 | [当前基线](docs/CHRONOS_CURRENT_ACCOUNT_BASELINE_RESPONSE_20261119.md)、[历史 close 基线](docs/CHRONOS_POSITION_BASELINE_RESPONSE_20261013.md) |
| 期货职责与联调 | [职责边界及进度](docs/OC_RELAY_RESPONSIBILITY_SIMPLIFICATION_20261118.md)、[每日启停](docs/OC_RELAY_DAILY_LIFECYCLE_COORDINATION_20261121.md) |
| 终端与券商测评 | [终端](docs/TRADING_TERMINAL.md)、[飞泰联调](docs/OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md) |
| API、SDK、示例与测试 | [API](docs/TRADING_API_SCHEMA.md)、[SDK](docs/PYTHON_SDK.md)、[demo](demo/README.md)、[测试索引](tests/README.md) |
| 旧决策追溯 | [README 归档](docs/README_HISTORY_20261209.md)、[路线图归档](docs/ROADMAP_HISTORY_20261209.md)、[更早归档](docs/README_HISTORY_20260826.md) |

源码 SDK 0.1.44 与公网下载 0.1.43 的发布差异仍须按[SDK文档](docs/PYTHON_SDK.md)核对；不要把本地构建当已发布能力。专项文档内的旧时点记录只作追溯。

## 文档维护

- README 保持约 100 行，只放接手、边界和入口；路线图保持约 200 行，只放当前工作线、依赖和完成标准。
- 详细实现、PID、session、逐条报文及验收流水放专项文档或本地证据；不再往两个入口逐日堆叠。
- 同一缺项在路线图只保留一个当前状态；标明源码、部署、在线验收，已替代的方案移至归档。
- 核心源码、迁移、测试、公共 schema、SDK、脚本和维护文档按功能本地提交；凭据、私有配置、`reference/`、`.runtime/`、日志和构建产物不入 Git。
