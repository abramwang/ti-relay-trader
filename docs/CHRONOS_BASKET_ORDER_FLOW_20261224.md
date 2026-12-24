# Relay 给 Chronos：按订单回报推进篮子

2026-12-24，回复 Chronos《Relay 与 Chronos 联测建议：按订单回报推进篮子》。普通仿真 00030484 首验，实盘采用同一契约、独立绑定。**认可目标；当前没有等价的并行发送能力。以下提案不是已上线调用样例。**

## 现版边界

- SDK 0.1.51 的 `submit_order` 只在带 `condition` 时接受 `expected_environment`。现有条件单验证整户修订，活跃预留会挡住其他标的，续片要求前单终态及释放。普通单、`submit_orders` 不提供同等环境、会话及资源保证。不能删条件、改用批量、拆换篮子或并发调用绕过。
- [当前串行调用及恢复](CHRONOS_UNIFIED_SECURITIES_HANDOFF_20261221.md#条件单笔与原命令取回)仍有效。Chronos 的 11:17:08.017 至 11:17:23.110 是一次准备采集，未报单；51 次中间采集 × 15.093 秒 = 769.743 秒只是估算，不能算作已实现的提速。

## 建议契约（尚未发布）

首选原 SDK 单笔接口。**同户只串行登记和发布，不串行等待成交。** Chronos 先保存每笔意图，A 已确认发布且有可取回的预留后即可推进不同标的 B；不必并发发 HTTP。相同标的先收口原单，其他标的独立推进。

1. 双方用新的可发现能力（建议名 `orders.basket_progress.v1`）显式选择新模式。服务端和 SDK 都支持、目标账户通过准入才可选。原 v1 语义不变，能力不匹配明确停止，不自动降为无条件单。无新端点，不改 OC wire。
2. 每笔沿用 `submit_order` 的 `expected_environment`、`account_id`、`trade_date`、`basket_id`、`gateway_order_id`、`idempotency_key`。建议扩展条件，显式传 `counter_session_id` 和 `connection_generation`。每笔核对当前权限、交易日、会话、价格、数量、策略及适用费率版本，不把首单准入当作整篮子授权。
3. 首单使用已验证基线和整户修订。Relay 持久绑定该时点资源、来源位点和首单身份。后续以首笔已接受的 `command_id` 引用起点（建议字段 `anchor_command_id`），不复用 v1 的单后继 `parent_command_id`，不要求客户端逐笔刷新整户修订。锚点不是续期旧快照；服务端每次验证起点之后的变更完整、可解释。换会话或证据失连续须重新核对后显式重建起点，保留原篮子及历史子单。
4. 建议明确区分本次发布前拒绝、已登记但发布未明、已发布、柜台拒绝。仅有可靠的未发布证明才可判断该次未出站；冲突、响应超时、5xx、查询 404 都不能排除原键已执行。未知占用保留，禁止换键重报。发布成功不代表柜台受理、成交或撤成。

## 资源与回报

- Chronos 按任务、账户、篮子、证券及方向维护目标，在途和未决余量不能再下。按账户、交易日、原单和成交身份去重，同身份异文停核。委托累计量不叠加到成交明细。例：目标 300 股，A 报 300 成 100，撤余确认且明细核平后最多再报 200；撤单已发、拒撤或撤成前迟到成交均须按真实结果重算。`reservation.remaining_qty` 不是任务剩余量。
- Relay 要在同一账户发布锁和事务内核对所有来源，包括手工、策略、SDK 和已观察的外部变动。现金共享，可卖量按交易所和代码占用。活动买单按限价全额含费用，活动卖单按原量占用并留费用；终态核平后仅保留已成部分的保守预算。未确认卖款不回补现金，当日买入不补可卖量，实费异步归集。新实测余额和已有扣减不能重复计算。
- 若现有新报、撤单数为 N、C，在途还需预留 R 次撤单，新报前要求 N+C+R+2 不超日限、(C+R+1)×10000 不超 (N+1)×撤单比例基点；滚动一秒只计实际申报。撤单另核时点流控，只消耗原单对应额度，不因同户 B 在途挡住撤 A。撤单未决不重撤，拒撤后原单继续占用，额度不足暂停新增。

## Chronos 现在可接的恢复路径

沿用已保存的条件单原键。以下查询只读 Relay，不启动新一组柜台查询；客户端须先绑定正确账户与环境。

```python
receipt = client.get_order_intent(account_id=account, expected_environment=env,
                                  idempotency_key=submit_key)
orders = client.list_orders_page(account_id=account, trade_date=day, gateway_order_id=oid)
fills = list(client.iter_fills(account_id=account, trade_date=day, gateway_order_id=oid))
# 仅在确已请求撤单时，以独立撤单键取回发布凭证
cancel = client.get_cancel_intent(account_id=account, expected_environment=env,
                                  idempotency_key=cancel_key, cancel_id=cancel_id,
                                  gateway_order_id=oid, trade_date=day,
                                  submit_command_id=submit_command_id)
```

1. 持久化意图与请求键后再调用。按原命令和原单核对回报，不靠到达顺序。丢响应先查原键；单笔缺事件先查原单及成交全部页，不直接触发全户四查。撤单仍用原 `cancel_order`，独立撤单键，凭证只证明发布。
2. `stream_events_resilient(account_id=account, last_event_id=cursor, on_reconcile_required=reconcile)` 从最后已提交的事件位点续收。事件入账、去重与位点一起提交；不能用时间戳替代。缺口回调核对 SDK 提供的账户快照，无法核平返回 False 并暂停调度；不装回调时缺口会抛错。SSE 重连不等于柜台换代。
3. **仅新能力启用后**才将 `BeforeReconcile / AfterTerminal` 从逐单四查改为局部收口。柜台重连、无法修补的断流、外部操作影响目标或资源不明时，暂停受影响范围，按户合并刷新，核对未决后再推进。停止任务即停止新报，跟完旧单；结束统一对账，未决单列。

## 交付顺序与验收

| 阶段 | 责任及通过条件 |
| --- | --- |
| 资源核算 | Relay 已做隔离 PG 投影及流控边界测试，使用两条已登记命令构造重叠生命周期。仅覆盖条件单资源扣减，不代表并发登记或全来源验收。 |
| 服务端 | Relay 下一步接起点持久化、变更核对、全入口共享预留、按目标撤单；隔离竞争最后一份现金和可卖量，验证手工插单、异环境、换代、拒撤、超速、越价和未知发布。 |
| SDK 与调度 | Relay 同批交付能力、参数、错误语义、原键取回及示例。Chronos 可先做事件去重、按标的未决和耗时统计，保留旧模式；双方按能力启用，禁止临时 HTTP 旁路。 |
| 普通仿真 | A 工作中 B 成功发布；B 部成撤余后只补剩余；重复乱序、断流恢复、超时停发及最终账实相符。正常中间四查组数为 0。 |

同批记录准备开始/完成、第一笔与最后一笔确认发布时间、最后终态和对账完成时间；按准备、异常恢复、收尾分别统计实际柜台查询组数和命令数。另列发出、拒绝、未明、成交笔数与数量、撤余，不把轮询、SSE 重连或发布算作成交。
