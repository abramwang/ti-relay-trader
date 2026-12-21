# TI Relay Trader

Relay 管理账户、交易决策、可靠收件、账本与绩效。OC 对接柜台，Meridian 提供行情，Chronos 使用账户数据执行策略。业务时区为 `Asia/Shanghai`。

## 新进程接手

1. 先读 [AGENTS.md](AGENTS.md)，执行 `git status --short --untracked-files=all`，保留已有修改。
2. 当前最高优先级：[证券实盘与仿真统一接入](docs/ROADMAP.md#p0-1-证券实盘与仿真统一接入)。见 [Chronos 对接说明](docs/CHRONOS_UNIFIED_SECURITIES_HANDOFF_20261221.md)和[架构与评审](docs/ARCHITECTURE.md)。
3. 线上操作先核对[实际进程与发布版本](docs/RUNTIME_PROCESSES.md)。源码、已部署版本和在线验收是三件事。

## 运行边界

- 生产主站 `:9092` 与证券 worker 分开运行。[华鑫仿真及两个 7×24 账户](docs/HUAXIN_SPOT_ACCEPTANCE.md)在原 `/trade` 切换，独立收件；`/futures-test/` 使用独立 TEST 后端和数据库，不为联调切换主站。
- 终端按账户、入口和操作授权，新增账户不设置网页解锁密钥。[内网直达已发布](docs/RUNTIME_PROCESSES.md#12月20日终端内网直达)。
- 涌盈暂停交易，保留只读采集，不检查柜台登录。飞泰测评已通过，正式 CTP 等账户和环境，首期只做中金所日盘。
- 受理不等于成交或撤成，执行未知不换 ID 重报，缺失持仓不作清仓。发布、迁移、切环境、结算和交易均须单独授权。

## 按任务查阅

| 任务 | 入口 |
| --- | --- |
| 交易与策略 | [API](docs/TRADING_API_SCHEMA.md) · [SDK](docs/PYTHON_SDK.md) · [示例](demo/README.md) · [Chronos 基线](docs/CHRONOS_CURRENT_ACCOUNT_BASELINE_RESPONSE_20261119.md) |
| 收盘与绩效 | [日任务](docs/TRADING_DAY_WORKFLOW.md) · [净值设计](docs/PERFORMANCE_ANALYSIS_DESIGN.md) · [阻断排查](docs/PERFORMANCE_BLOCK_REVIEW_20261211.md) |
| 页面与柜台 | [终端](docs/TRADING_TERMINAL.md) · [OC 分工](docs/OC_RELAY_RESPONSIBILITY_SIMPLIFICATION_20261118.md) |
| 运维与数据 | [运维](docs/OPERATIONS.md) · [账表](docs/DATA_MODEL.md) · [迁移](docs/MIGRATIONS.md) · [恢复](docs/DATABASE_BACKUP_RESTORE.md) |

## 本地验证

按改动选择[测试](tests/README.md)。以下不启动服务；连接真实端点的测试另行授权。

```bash
go test ./cmd/relay-docs ./internal/...
PYTHONPATH=sdk/python .venv/bin/python -m unittest discover -s sdk/python/tests -p 'test_*.py'
git diff --check
```

每轮审查变更并本地提交。凭据、私有配置、券商文件、日志和运行证据不入库。
