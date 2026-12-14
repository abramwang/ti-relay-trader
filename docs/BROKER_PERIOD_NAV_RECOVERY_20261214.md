# 三户券商区间净值恢复

2026-12-14，Asia/Shanghai。用户要求继续富盈核对，并用更新的智算、涌盈券商CSV恢复净值。
本次已在生产账本完成下列限定写入；没有部署/重启API或worker、迁移、切环境、柜台查询、报撤或改账户权限。

## 结果与范围

| 账户 | 原当前NAV末日 | 新增区间 | 暂定NAV | 新确认出入金 |
| --- | --- | --- | ---: | ---: |
| 富盈13号 `314000045768` | 11-13 | 11-16至12-10 | 19 | 2 |
| 智算汇利 `307000051387` | 11-12 | 11-13至12-10 | 20 | 3 |
| 涌盈 `307000051388` | 11-12 | 11-13至12-10 | 20 | 4 |

全部59条为新版本的 `provisional`，使用既有受保护公式 `broker_reconstructed_provisional_nav.v1`；计算子类型为 `broker_period_with_original_cash_time.v1`。不是最终清算、完整成本账或策略归因验收。原已批准NAV不覆盖，日常失败任务不倒改为成功。

三个账户的 `economic-nav`、`series`、`default-range` 在线GET均通过，默认末日为12-10；逐日金额、收益率、资金时点及质量标记与预演一致。智算停用、涌盈仅查询不交易等原权限及六条启停历史保持不变。

## 证据与计算

- 每户六类报告：资金、资金流水、委托、成交、交割、持仓。新资金表实际覆盖10-08至12-10，共46个交易日，不冒称覆盖三个完整月份。
- 六类原文件与只读PG快照逐个固定摘要、保留副本。现金流水只兼容已知的“表头有余额列、数据缺该列”布局，其他错列、错户或重复身份拒绝；中文文件名的摘要清单使用UTF-8。
- 每户45个相邻交易日的现金收付桥和总资产/损益桥均通过；缺少第一天前一日资产不补造。成交/交割按多重集合核对，逆回购单位单独处理；委托/PG成交/持仓差异单列，不由总额通过推断逐笔账本完整。
- 富盈原27个重叠资金日未改；现金重叠行没有金融字段冲突，展示名称修订另列。11-13失败转款不登记为成功，真实出金按新报告的11-16时间登记。
- 仅导入有实际流水号、金额、方向和秒级时间的银证存取；原有历史资金记录保留。新范围已有非作废外部流水时拒绝自动合并，避免用新ID重复入账。
- 从最后一个当前NAV续接。日损益为券商日终总资产减前日已发布资产及实际外部净流，收益分母沿用09:30至15:00的日内资金计权；盘前权重1、盘后0。非正分母拒绝，不改用默认资本。
- 智算、涌盈开端的旧NAV与券商资产分别有9.907815元、10.086950元差异，显式保留为 `opening_basis_adjustment`，计入续接首日差异；不回写旧锚点，也不谎称该差额是当日柜台交易损益。
- 未拆分资产仍保留券商总值及差额，不用“现金+市值”替代总资产。保留 `account_ledger_verified=false`、ETF包含/私有清算未核验及策略归因待完成标记。停用不等于清仓或零收益，券商停用期间实际损益照实记录。

## 受控工具

`scripts/sql/broker-period-evidence.sql` 在只读事务中绑定账户、起止日三个参数，单语句取得一致的NAV、现金、快照和成交比较输入。它不是数据库迁移。审计脚本无网络/数据库写入：

```bash
python3 scripts/audit-broker-period.py \
  --account ACCOUNT --reference /private/broker-exports \
  --relay-snapshot /private/evidence.json --relay-snapshot-sha256 SHA256 \
  --output-dir /private/new-audit
```

`--previous` 可选，用于已有旧导出的重叠核对。输出目录必须新建；原报告仍保留，默认不修改或导入账本。发布器独立重读摘要固定的CSV并核算资产/现金桥，不能只凭审计JSON中的通过布尔值写库。

```bash
go run ./cmd/relayctl performance-broker-period-recover \
  -config /private/production.yaml \
  -audit /private/new-audit/audit.json -audit-sha256 SHA256 \
  -output /private/new-plan.json -backup /private/new-backup.json \
  -confirmed-by OPERATOR
```

默认只预演，核对Meridian交易日历，导出该账户全部NAV版本/现金及账户状态的范围备份和计划；文件0600，不覆盖已有文件。实际发布另需明确授权和精确摘要：

```bash
go run ./cmd/relayctl performance-broker-period-recover \
  -config /private/production.yaml -apply \
  -plan /private/new-plan.json -plan-sha256 PLAN_SHA256 \
  -backup /private/new-backup.json -backup-sha256 BACKUP_SHA256 \
  -output /private/new-result.json -confirmed-by OPERATOR
```

一户一事务：再次核对源文件和当前NAV/现金，串行化事务追加明确现金与暂定NAV。任何变化拒绝覆盖；已有完整同计划结果则零写入返回。同ID异内容、未知现金、交易日缺口不能靠重试绕过。没有自动定时导入、重置净值起点或清账功能。

本次三个范围备份、源副本、计划、实际结果及独立复算/在线GET留在 `.runtime/broker-period-recovery-20261214/`，不提交Git。恢复纠错应先比较备份与新计划、另行审核版本，不能直接恢复整库而覆盖后续业务写入。

## 验证与未完成项

- 180项既有券商Python回归、10项新审计测试通过；新测试覆盖账户/日期、摘要、缺行不当空仓、股东聚合、重复身份、现金/成交差异及中文清单。
- Go `cmd/relayctl`、`internal/performance`、`internal/api`、`cmd/relay-docs` 测试通过。新增发布器测试包括实际现金时点、开端差异、非正分母、源文件变化、默认不写及私有输出。
- 一次性Unix socket PostgreSQL运行race测试，验证事务回滚、真实写入、重复执行零写、旧NAV不变及发布后被修改拒绝。不读取生产DSN；默认无测试库时会跳过，不能把skip称为落库通过。
- 生产写前/写后核对：旧NAV、其他账户NAV、账户权限、启停历史、原始资产/持仓及成本内容一致。59条新NAV与9笔现金逐项核验，另用Decimal从冻结CSV独立复算全部金额、计权收益及连乘净值。

资金报告末日是12-10，12-11起未补。富盈11-18原close、智算停用后和涌盈部分日期的逐笔/快照缺口仍在；本次不导入历史成交或伪造完整当前持仓基线。涌盈当日采集登录问题、债享12-04深市逆回购识别仍另列。正式资金范围、ETF/私有清算和策略级归因继续按真实证据收敛，不能把本次暂定发布升级为全部绩效阻断已解决。
