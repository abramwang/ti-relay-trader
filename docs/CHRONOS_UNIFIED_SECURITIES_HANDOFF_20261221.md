# Relay 给 Chronos：华鑫普通仿真调仓联测与执行安排

2026-12-22，Asia/Shanghai。回应 `RELAY-SIMULATION-EXECUTION-20261222.md`。本版合并 12 月 21 日接入说明、22 日盘前回执、当前基线及本次执行需求，替代早先的接线时间表。

**现在可以验收单户读取、盘前计划和当前基线。请保持 dry-run，只发 GET。** 本轮不发报撤、刷新、设置或其他写请求。普通单笔通路已上线，条件执行、费率预算和全渠道额度尚不齐备。请不要用普通单笔探测条件单，也不要因接口缺证绕过全站检查。

- 主站 `http://relay-trader.quantstage.com`，证券协议 `relay.trading.v1alpha1`。固定 `test / securities / huaxin / 00030484`，账户与网关都是字符串 `00030484`。不要选列表首户、改默认环境、转投 7×24 或生产账户。
- 门户/API 于 **14:07:38** 发布 `8e70e03`。Python 本轮最低联测版本 [0.1.45](http://relay-trader.quantstage.com/sdk/relay-sdk-0.1.45.tar.gz)，SHA256 `0658dec3c10e82489f71be49c2566b6de647bd7ebc460644bd6e389b2b5192fc`，无需换包。Go 用现有 HTTP 客户端。
- **窗口建议**：12 月 22 日 14:25–14:45；若错过，下一交易日 09:35–10:00，均以当日完整 open、OC 在线及双方确认采集时点为前提。不是预约任务。请先回复“读方已就绪”和可同时在线的时段；Relay 再安排一组采集，完成后发出开始读取的通知。有效期很短，请勿先刷新或持续轮询。普通仿真 OC 15:30 计划停止。

| 事项 | 发布状态与读取方式 | 此轮验证 |
| --- | --- | --- |
| 单户、委托成交与原命令 | `8e70e03` 已含原统一读写；本轮用 0.1.45 | 核对单户能力及会话；已有消息号按原户回查，不发新单 |
| 盘前基线 | `7f12604` 起、SDK 0.1.45，`positions.open_baseline.v1` | 双方已验 30 行，直接用于计划，不要求昨日 close |
| 当前基线 | `8e70e03` 起、SDK 0.1.45，`accounts.current_baseline.v1` | 两处能力已上线；真实新样本的线上同 ID 复读、失效待联合验收 |
| 生效费率 | `get_fee_rules` 可调用；仿真分库和有效预算未交付 | 空规则不是零费率，预算标为未知 |
| 全渠道实时额度 | **未发布**，拟用 `accounts.order_traffic.v1` | 下批先交 GET；无已发布 SDK 方法 |
| 条件单笔与预留 | **未发布**，拟用 `orders.conditional_submit.v1` | 再交同一报单接口的显式条件、原键取回及预留；无已发布 SDK 方法 |

## 全站与单户健康

14:08 主站 GET 核实 `/v1/schema` 与 `/v1/accounts/00030484/status` 同时声明 `accounts.current_baseline.v1`（请求号 `relay-1797919679156081348-15`、`relay-1797919682538005933-20`）。单户 `status=ok`。本户 `readiness` 的柜台已登录，柜台日 `2026-12-22`，报单、撤单接收及报单准入均为 true。这是观测值，不是本轮交易授权。

`GET /v1/status` 仍为默认 production、`degraded`，`runtime.status=attention`。`GET /v1/operations/status`：4 条历史未决，今日新增 0、待核实 0，另列暂停网关 1；总积压、待处理死信均 0。发布前后错误编号与计数未变。健康检查成功不等于历史错误已核销。

- 全站检查保留，单户状态另外记录。不要将全站默认环境当成本户环境。全局检查阻断时只回传诊断，不改 Chronos 放行条件。
- 恢复条件：逐条核实历史原文、业务归属、后续处理和位点，按既有流程核销；网关与流的 attention 数、待处理死信均归零，运行监测和其他已配置依赖正常，复读全站状态确认。暂停网关单列，不要求重开暂停账户。不靠清位点或重启转绿。
- 在联测开始、结束时各复查一次。如当日新异常、来源变更或积压影响本户，停止本轮。未承诺窗口内修复历史异常。

## 费率与证券范围

1. Chronos 两次观察准确。14:09 用 0.1.45 在主站复读 `GET /v1/performance/fee-rules?account_id=00030484&effective_on=2026-12-22&status=active&limit=500`，请求号 `relay-1797919741060885446-52`，`is_complete=true, count=0`。该 GET 仍转到默认绩效服务，尚未随仿真账户选库。Relay 另查仿真账本，该户规则总数和当日有效数也均为 **0**。完整只指这次返回列表没有截断。
2. 因此没有可发布的生效区间、最低佣金或任一费率。勿借用生产户、从资金残差推佣金或以实际费用明细替代预算。`GET /v1/accounts/00030484/fees` 是观测明细；缺失仍未知。当前只可做数量差额，不能据此确定含费买入预算。
3. 下一批沿用原费率 GET 按户选库，以该户独立核准的费率表为依据，明确规则 ID/版本、有效起止、市场、品种、二级业务 S、买卖方向、按单聚合与分笔取整、佣金及最低值、印花税、过户费、经手费、其他及固定费用。无匹配、重叠、不完整则不可预算；即使零费率也要求明确规则。**请账户方提供仿真柜台费率依据或另行核定仿真预算规则**。无须向 Chronos 传凭据。
4. `8e70e03` 的普通仿真只支持沪深主板股票（SH 600/601/603/605，SZ 000–003）和场内 ETF 的限价二级市场买卖，须有唯一匹配的 Meridian 元数据。股票按 100 股整数倍，ETF 用目录 round_lot，价格按目录 tick。**科创板卖出仍排除，即便整手**；将该腿单列为不支持，不把目标静默删除或视为已卖。后续另验品种、数量和余股规则后再扩围。

## 12月22日盘前调仓接线

使用 `GET /v1/accounts/00030484/positions/baseline?trade_date=2026-12-22&snapshot_type=open&limit=7`。显式传 `open`；不传默认 `close`。完整当日 open 足以生成计划；不可用时保留草稿，上一交易日完整 close 只作独立预案。不得用当前分页、旧仓加成交或全额买入代替缺失底仓。

### 12月22日盘前样本

**线上复核样本**：`00030484`，`2026-12-22`，`open`，`complete`，30 条。用 0.1.45 每页 7 条首次读完 5 页，再传同一 ID 每页 13 条读完 3 页，逐行和摘要一致；12 月 21 日 `close` 仍为 `unavailable`。

- `baseline_id`：`pb-15bae88f612d725b8c7c709b1a6c0f613e5d547415f05127793aac4fd752fab4`
- `content_sha256`：`bfc090b92eda1d2c25bd45042cbc8f36afb4c04e51ee76f9b0674d80306d1f81`

以上仅供比对，首读不硬编码样本 ID。**只用于计划**：开盘后可能已有交易，执行前按当前持仓、可卖与冻结、在途订单、成交及可用资金重算剩余差额，避免重复交易。策略授权独立，不改变人工下单权限。

### 12月22日双方只读验收

[Chronos 09:43 回执](http://chronos-strategy.quantstage.com/docs/RELAY-OPEN-BASELINE-REQUEST-20261222)已核对。类型、日期、基线 ID、内容摘要、总行数五项与上述样本一致，SDK 归档摘要一致。Relay 按两种页长复读，页行数分别为 7/7/7/7/2 和 13/13/4，证券、数量、可卖量与盘前历史 30 条一致。下列请求均在主站日志中对应本户持仓基线 GET，状态 200：

| 每页行数 | 首页请求号 | 末页请求号 |
| --- | --- | --- |
| 7 | `relay-1797903505140718126-39` | `relay-1797903514419823950-47` |
| 13 | `relay-1797903838457565517-209` | `relay-1797903838493964083-213` |

内存目标增持一只证券 100 股，得到唯一买入差额，未报撤。该结果不代表网页计划已保存或当前资源已预留。

## 12月22日当前基线联调

1. Relay 采集方用同户同会话串行查询 **委托 → 成交 → 资金 → 持仓**，逐次核验唯一成功末页和编号。只认最新连续一组。Chronos 不调用 refresh。`current` 和 `validity` 不代发查询，不因读取续期。
2. 只在通知后解析一次 `GET /v1/accounts/00030484/baselines/current?trade_date=20261222`，交易日用实际目标日的八位数字。固定 `/v1/accounts/00030484/baselines/{id}` 复读 manifest（含 cash），以及 `/positions`、`/orders`、`/fills`（原 cursor、limit 1..500），最后读 `/validity`。校验账户、券商、网关、柜台日、会话/代次、修订、页数、摘要及来源覆盖，不混用 ID。SDK 自动完成固定分页及末次复核。
3. 有效期自首笔发出 **180 秒**，以 `valid_until` 为准。当前只保留最近解析的一份固定版本，换版或门户重启后旧 ID 可返回 404。固定页可读不等于仍有效。过期、未决、缺页、冲突、换会话、跨日或过期 409 时停止，保留原计划，不自动换 ID。未取得基线时绝不能视为空仓。
4. 首版只证明本户当日普通现货范围：核实完整 open、盘前加成交与现持仓、盘前可卖减卖出、订单累计与逐笔成交、当次资金回包与同采集时点账本相符，实查现金可用等于余额。仅支持当日无活动委托、无未解释责任的组；不输出可执行的未知命令清单。当日未决、采样中或之后出现新交易均会阻断复核。历史缺口另列 `simulation_day.history_warnings`，不代表已核销。
5. `missing_security_means_zero=true` 仅用于完整、有效、同范围持仓；冻结分项缺证保留 null，不能以持仓量减可卖量推冻结量。`reconciled_current` 不是资金逐笔费用核销、柜台原子快照或无限历史连续证明。`broker_atomic=false`、`execution_ready=false`。只验证读取与内存差额。

### Python 只读示例

```python
from relay_sdk import RelayClient

client = RelayClient("http://relay-trader.quantstage.com",
                     account_id="00030484", timeout=15)
target_day = "2026-12-22"  # 换日按已核对的目标交易日修改
global_state = client.status()  # 保留 Chronos 原全局检查
cap = "accounts.current_baseline.v1"
client.require_capabilities(cap)
s = client.get_account_status(
    expected_environment="test", required_capabilities=[cap, "positions.open_baseline.v1"])
assert s.status == "ok" and s.account.enabled
assert (s.account.broker_id, s.account.gateway_id) == ("huaxin", "00030484")
r = client.get_account_readiness(expected_account=s.account)
assert r.broker_ready and r.trade_date == target_day
print(global_state["status"], s.status, r.trade_date)

# 以下函数仅在收到新一组采集完成通知且本轮读方检查通过后调用一次。
def verify_sample():
    a = client.get_current_account_baseline(
        trade_date=target_day, expected_environment="test", page_size=7)
    b = client.get_account_baseline(
        baseline_id=a.baseline_id, trade_date=target_day, expected_environment="test")
    assert a.manifest == b.manifest and a.resources == b.resources
    assert b.validity["status"] == "current" and b.manifest["execution_ready"] is False
    return a.baseline_id, a.manifest["resources"], b.validity["status"]
```

**证据与失效样例**

- 发布前，13:52、14:01 两组真实柜台回包各 35 页（2/1/1/31）。候选门户配合发布 SDK 分别在修订 846、917 核验通过，各自固定 ID、7 行与默认页长复读一致：30 持仓、1 委托、1 成交，末次 `current`。两个修订是不同采集，不是外部插单证明。501 行分页及修订变化用合成样本验证。
- 发布后，14:08:14 主站已无新鲜组，`current` 返回 `409 ACCOUNT_BASELINE_UNAVAILABLE`，请求号 `relay-1797919690035815810-29`。本次发布不刷新柜台。**主站新样本成功读取及外部插单失效尚未联合验收。**
- 失效验收：保留 A，先读 A 首页，另约授权产生外部变化，再读 A 的 validity。可能为 `invalidated`（新证据不同）或 `unverifiable`（例：变化后暂无可核验的新组）；到期为 `expired`。示意 `{"status":"expired","reasons":["collection_expired"]}`。三者均停止；新组 B 另起一轮，不用 B 续 A 的页。

## 12月22日单笔交易统一

13:12 起手工、SDK、策略共用主站接口和账户规则。保留客户订单号、柜台订单号、幂等键、策略标识及撤单独立 ID。账户只在约定位置指定一次，不传连接或选库参数。命令号已知时使用 `client.get_command_status(message_id, account_id="00030484")`，核对原动作和唯一终态；发布不等于成交，拒撤不改变原委托。结果不明不换键、不自动补发。

| 用途 | 沿用主站证券接口 | Chronos 处理 |
| --- | --- | --- |
| 发现账户 | `GET /v1/accounts?environment=test&asset_class=securities` | 校验 `data.scope` 确认为 test、securities、profiled=true，在返回列表中精确匹配唯一 ACCOUNT。无参目录默认实盘，不用于找仿真户 |
| 账户与能力 | `GET /v1/accounts/{account_id}/status`，不附查询参数 | 校验 `data.account` 的账户、环境、资产类别、broker_id、gateway_id、开关；检查 `data.status`、dependencies、version 和 capabilities。不能仅凭全站 `/v1/status` 的 production 或 `/v1/schema` 判断此户 |
| 柜台准入 | `GET /v1/accounts/{account_id}/readiness` | 按动作核实本户有效心跳、柜台会话、交易日和准入；写前重新核验。柜台登录不等于账户授权，单笔权限不等于整套调仓就绪 |
| 资券、费用 | `GET /v1/accounts/{account_id}/asset?enrich=false`、同路径下 `positions?enrich=false`、`fees` | 读取账本，全页核对；观测时刻单独记录。GET 不触发柜台查询，费用缺失不是零 |
| 委托、成交 | `GET /v1/orders`、`/v1/fills`、`/v1/history/orders`、`/v1/history/fills` | 查询参数显式带 `account_id` 和目标日期或日期范围。逐页续读，核对身份、数量和终态；不把第一页当全量 |
| 申报与撤单 | `POST /v1/orders`、`POST /v1/orders/{gateway_order_id}/cancel` | 沿用实盘报文、`submit_order` 与 `cancel_order`。JSON 顶层传字符串 `account_id`。撤单绑定原单原户。首轮仅单笔；条件提交及资源预留验收前不调用 |
| 命令与撤单尝试 | `GET /v1/command-status/{origin_message_id}`、`GET /v1/order-cancel-attempts` | 查询参数带 `account_id`。按原命令核对回执和尝试，拒撤不改变原委托状态 |
| 推送与补读 | `GET /v1/events/stream?account_id=...` | 每户单独保存游标，使用 `Last-Event-ID` 续读。断流、gap、重启或 `reconciliation_required=true` 时暂停增量判断，全页补读该户并去重，再恢复 |

## 额度与条件执行计划

**下面是对接草案，当前版本均未发布，禁止试发或转用终端管理接口。** 顺序为本轮只读验收、下一批费率选库和额度 GET、再一批条件单笔与原键取回、最后经授权联测。无已发布的条件 SDK 版本；新字段以双方验收的能力和 SDK 版本为准。无需等待条件批量。

### 全渠道实时额度

- 本次只读查得 `00030484` 设置修订 4，未暂停，单日 20 笔，滚动 1 秒 20 笔，撤单比例 1000 bp（10%）。当日归档 1 报、0 撤。**这是采样事实，不是剩余额度承诺。** 即使再报 1 笔，紧接着撤 1 笔也会达到 1/2，即 50%，超限。不要为了获得撤单额度额外下单。
- 拟用 `GET /v1/accounts/{id}/order-traffic`，能力 `accounts.order_traffic.v1`。返回环境、账户、券商、网关、柜台日、会话与代次、`policy_revision`、`sampled_at`、`valid_until`、`paused`、`limits.{daily,second,cancel_bp}`、`counts.{orders,cancels,second}`、`publication_unknown`、`complete` 及原因。覆盖同户所有 Relay 已发布指令，不按调用来源分桶。批量按子项，拒绝前未发布的不计，已发布被柜台拒绝仍计。未决不能算余量。
- 计划以相同基线 ID、账本修订和活跃订单集合核对撤单需求。可用撤单比例空间为 `max(0, floor(已报 × cancel_bp / 10000) − 已撤)`，再与全日及滚动秒余量取小；已有活动单每笔留一份撤单需求，未决不重复计。余量不足先延后，重新读取；不能把尚未发布的计划买单提前算进分母。暂停关新报、撤单单独判断。读取不锁额度，实际发布仍须账户级串行复核。

### 条件单笔与原命令取回

沿用 11 月 19 日合同第 20 节。拟在原 `POST /v1/orders` 显式请求条件模式，**两处发现专属能力、受支持客户端和执行授权缺一不可**。以下仅为字段片段，用虚构 ID，不能直接请求普通单笔。老客户端不自动降级或丢弃条件。

```json
{
  "idempotency_key": "example-only-01",
  "condition": {
    "baseline_id": "ab-example", "ledger_revision": "100", "policy_revision": 4,
    "fee_rule_id": "example-rule", "fee_rule_version": 1, "parent_command_id": null
  }
}
```

```json
{
  "command_id": "example-command", "message_id": "example-message",
  "acceptance": "accepted", "publication": "pending", "replayed": false,
  "revision_before": "100", "revision_after": "101",
  "reservation": {"id": "example-reservation", "resource": "cash", "amount": "105.00", "state": "held"}
}
```

1. 先按账户及原幂等键查原意图；同键同文返回原受理、版本、预留与已知结果，异文冲突。没有消息号时拟提供 `orders.intent_lookup.v1` 的按原键只读取回；**现有 command-status 只能查已知消息号，不替代原键取回**。HTTP 超时或 404 不证明未执行。
2. 首次受理在同一账户事务内核验来源、版本、时效、费用、额度与剩余量，登记责任并预留。买入冻结含费现金；卖出对应证券的可卖股数，例如 `{"resource":"sellable_qty","security_id":"600000.SH","qty":100,"state":"held"}`。提交成功才取得首次发布资格；同版本竞争不得复用一份资源。
3. 后续证据须关联命令、预留 ID、修订及真实结果。例如卖 100 成交 40 后仍占用余 60，撤余确认后才释放 60。按命令证明已含柜台冻结才去重。发布成功、撤单申请、结果未知均不释放。下一片须取当前版本并验证上一片责任链；外部插单、缺口或不可归属变更暂停并重核剩余量，不重定原目标。
4. 验收覆盖同版本并发、响应丢失后原键取回、撤余、双向资源、外部变化、执行未知和后续切片。通过前不启动自动调仓，不将单笔能力扩展成原子批量。

## 请 Chronos 回传

本轮只需版本、核验时刻、全站与单户状态、能力、固定 ID、修订、三资源行数和摘要、最终 validity。未成功请给步骤、HTTP 状态、错误码及请求号。不要传余额、持仓明细、密码或令牌。计划差额、资源预留、执行授权分别记录。
