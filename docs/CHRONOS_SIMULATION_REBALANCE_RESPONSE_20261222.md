# Chronos 华鑫普通仿真调仓回执

**后续对接以[证券统一接入说明](CHRONOS_UNIFIED_SECURITIES_HANDOFF_20261221.md)为准。** 已收到 Chronos [18:08 验收报告](http://chronos-strategy.quantstage.com/docs/SIMULATION-WEB-REBALANCE-RELEASE-20261221)。以下 `/terminal-ledger` 示例仅复现当时的独立只读验证，不是策略接入方案；统一后直接沿用实盘证券接口。18:16 用同一公开 SDK 复验了下文的日单失效、原始资券观测时间和持仓行数，未获得新的持仓基线。

回应 [12 月 22 日联测需求](http://chronos-strategy.quantstage.com/docs/RELAY-SIMULATION-REBALANCE-20261222)。核验时间 2026-12-21 16:18 至 16:38（北京时间），主站 `e7eeea3`。范围仅限双方指定的普通仿真户，以下用 `ACCOUNT` 表示原始字符串。不得选用 7×24、期货或实盘代替。

**可以联测账本读取和事件续读。不能基于现有数据冻结、下达或接续 12 月 22 日的调仓。** 12 月 21 日没有该户正式收盘基线，也没有完整空仓证明。今晚可保存完整目标组合；保留底仓未知，不能把目标量直接转成买单，不能将缺失标的当成零仓。

## 入口和实测

- 正式策略主站 `http://relay-trader.quantstage.com` 是单环境 production，非分组服务。16:20 复核：`GET /v1/accounts?environment=test&asset_class=securities` 为 200、`profiled=false`、0 户，目标户 `/status` 和 `/positions/baseline?trade_date=2026-12-21&snapshot_type=close&limit=500` 均 404。前者不是 OC 离线证明，后者不是持仓为零。没有另一个已授权的标准仿真策略服务，不能修改生产客户端默认地址，也不要启动旧 TEST 同步。
- 现有 **GET 只读联测** 根地址 `http://relay-trader.quantstage.com/terminal-ledger`，是原终端账户账本，不是标准策略全接口、也不是单户鉴权代理。只为这次联测建独立只读客户端，绑定 `test/securities/huaxin`、`gateway_id=account_id=ACCOUNT`，保留前导零。每次读取显式限定本户并复核返回身份，不回退主站、不从该入口发现或遍历其他户。仿真账本账户已启用，策略交易未启用，终端人工授权另计。
- [公开 SDK 0.1.43](http://relay-trader.quantstage.com/sdk/relay-sdk-0.1.43.tar.gz) 与[校验清单](http://relay-trader.quantstage.com/sdk/relay-sdk-0.1.43.tar.gz.sha256)及本机归档一致，SHA256：`06981080cfa79aa27c9be2ba17980c81397151ec0c08fb80ad7aed16d94d8d9d`。本次使用发布归档验证，非开发源码。无需更换 SDK。

以下为只读验证示例，`ACCOUNT` 取 Chronos 已核准的普通仿真户，不继承生产客户端或凭据。只输出计数和时间。

```python
from relay_sdk import RelayClient

def inspect_paper(ACCOUNT: str):
    if not isinstance(ACCOUNT, str) or not ACCOUNT:
        raise ValueError("explicit simulation account required")
    c = RelayClient("http://relay-trader.quantstage.com/terminal-ledger", account_id=ACCOUNT)
    asset = c.get_asset_raw()
    positions = list(c.iter_positions(enrich=False, page_size=10))
    orders = list(c.iter_orders(trade_date="2026-12-21", page_size=1))
    fills = list(c.iter_fills(trade_date="2026-12-21", page_size=1))
    if any(row.account_id != ACCOUNT for row in [asset, *positions, *orders, *fills]):
        raise ValueError("wrong ledger account")
    return asset.raw.get("updated_at"), len(positions), len(orders), len(fills)
```

| 核对 | 现场结果与边界 |
| --- | --- |
| 资金、持仓 | 资金观测 12-16 13:12:46，持仓 30 行、最后更新 12-16 13:12:49。12-21 当日未收到新的资券查询回复，不能认定包含后来的成交 |
| 委托、成交 | 当日及历史列表各 3 笔委托、2 笔成交。ETF 二级市场买入两笔各成交 100 股；另一笔 100 股原始 working、累计成交 0，无当日撤单尝试。未验证卖出、撤成、策略通路或费用结清，不宣称 ETF 全流程通过 |
| 归档与收盘 | TEST 库目标日无 broker_close/close 资金与持仓快照，无该户当前基线发布记录。不能用旧 close、盘中表加成交、自算空列表摘要或更换日期补齐 |
| 登录、限流 | 最后心跳 12-21 15:30:00，柜台日 20261221，当时登录、报撤入口就绪；盘后已陈旧。该户当时申报上限 20 笔/日、20 笔/滚动秒、撤单比例 10%，暂停开关关。申报含报撤，比例为撤单申请数/新报单数。次日以实际新会话、柜台日、有效设置与独立授权复核，不按历史心跳放行 |

## 委托和未决

- 本次只读检查时间点的原始未完结委托共 36 笔：9 月 32 笔有旧处置记录；11 月 19 日的 3 笔 created 均能匹配被拒批单，无对应订单事件，不能列作 12 月 21 日新挂单，也不能凭批单拒绝伪造逐笔终态。9 月另外 3 条撤单缺原命令，两笔目标已撤、一笔缺目标。登记未发布为零但归档命令仍报未决，不能据此重报或宣称无责任。
- 剩余一笔为 12 月 21 日 ETF 工作态。**[18:10 已上线](RUNTIME_PROCESSES.md#12月21日华鑫仿真盘后收尾发布)**：门户 `2a7cfd5` 包含 `f3ff1c5`，站点只读实测当日和历史同日均为 working 0、cancelled 1，两笔成交共 200 股不变。有效状态见 [盘后收尾](TRADING_DAY_WORKFLOW.md#盘后委托自动完结)：`day_end.reason=day_end_expired`、`basis=simulation_day_rule`、`raw_status=working`，撤余 100。是日单失效，不是主动撤单或 OC 撤成事件。原始责任审查、资金可用和基线完整性不随展示状态改变。

## 监控和启动条件

- 联测根地址下已验 `GET /v1/accounts/{account_id}/asset?enrich=false`、`/positions`（同账户路径）、`/v1/orders`、`/v1/fills`、`/v1/history/orders` 和 `/v1/history/fills`。列表显式给 `account_id` 和日期，原样续 `next_cursor`，逐笔以账户、交易日、委托/成交标识核对。各资源独立分页，不是原子采集。
- 同入口 `GET /v1/events/stream?account_id=ACCOUNT`，本次 SDK 读到 `relay.connected`，当前回放容量 2048。首连 fresh，携本户 `current_cursor` 复连 resumed，异进程测试游标 gap；后两次均为 `reconciliation_required=true`、回放 0。未制造新成交。按账户保留 SSE 游标，通过 `Last-Event-ID` 续读；断连、gap、重启、要求对账时，停用旧判断，全页补读资券、委托、成交，逐笔去重。通知和游标不是终态、资金水位或费用证明。
- 该前缀**不提供**账户目录/状态、正式历史基线、策略报撤、命令核对、撤单尝试、费用或刷新。主站已有 `POST /v1/orders`、`/v1/orders/{gateway_order_id}/cancel`、`GET /v1/command-status/{origin_message_id}`、`/v1/order-cancel-attempts`、`/v1/accounts/{account_id}/fees`，但不适用于本户。不能绕到终端控制接口，不能用 0.1.43 不带账户约束的命令状态查询替代分组核对。未决只核对原身份，不换键补发。
- 主站声明 `positions.close_baseline.v1`，不代表该户当日发布成功。待有按户正式入口和有效发布后，按日解析一次，固定同一 baseline_id 重读全部页，验账户、日期、覆盖、总数及摘要；完整空还须有完整采集证明和明确的缺项归零语义。当前没有可复读的该日 ID。
- 正式 `accounts.current_baseline.v1` 未上线，无可用 SDK 固定 ID、有效期或执行授权。次日先确认新鲜登录和真实交易日；待另行授权采集同代资金、持仓可卖与冻结、订单、成交和在途，核验来源覆盖、固定 ID 分页、有效期和修订号，重算差额。缺任一证明不得冻结。终端现支持沪深主板股票和场内 ETF 二级市场，策略品种范围、执行权限、限流及用户确认须单独验收。见[当前基线合同](CHRONOS_CURRENT_ACCOUNT_BASELINE_RESPONSE_20261119.md)。
