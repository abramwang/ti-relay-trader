# Python SDK

## 下载与校验

从当前服务下载 [relay-sdk 0.1.53](/sdk/relay-sdk-0.1.53.tar.gz) 和 [SHA256 文件](/sdk/relay-sdk-0.1.53.tar.gz.sha256)。使用发布方提供的可信摘要核对版本，再在独立 Python 环境安装。

```bash
sha256sum -c relay-sdk-0.1.53.tar.gz.sha256
python -m pip install ./relay-sdk-0.1.53.tar.gz
```

## 同户多笔在途

门户与当前账户都需声明 `orders.account_submit.v1`、`orders.intent_lookup.v1`、`orders.cancel_intent_lookup.v1`。普通仿真先核实一次账户基线。沿用 `submit_order`，传预期环境、账户、交易日、原单号和幂等键，不传 `condition`，无需篮子号。撤单用 `cancel_order`，传相同环境、账户及原单号，另给独立撤单号和撤单键。

发布不等于成交。结果未明按原键查证，禁止换键重发。柜台换代、外部变动或证据缺失时先核对账户；正常执行中间不逐单刷新四项。现有显式条件单仍按串行约定执行。

## 账户任务历史

普通仿真单户可读盘前初始化、盘后采集和收盘估值。预期环境只核对响应，不影响服务端选路。没有估值记录不表示空仓，也不影响使用已确认的当日盘前基线。

```python
runs = client.list_job_runs(job_names=["post_close_settlement"], account_ids=[account_id],
                            trade_date=trade_date, expected_environment="test", limit=1)
```

## 条件单与原键查询

从同一份策略配置取得账户和预期环境，发单前随原键保存。恢复时使用原绑定，即使终端已切换账户。

```python
scope = dict(account_id=binding.account_id, expected_environment=binding.environment)
receipt = client.submit_order(**scope, **intent, condition=condition)
original = client.get_order_intent(**scope, idempotency_key=intent["idempotency_key"])
```

`intent` 不重复放入绑定字段。预期环境只接受 `test` 或 `production`，省略仍限仿真。只在门户和单户都声明条件单与原键查询能力时提交，不因传参开通实盘。取回失败、路由不符或结果未知时核查原键，不换键重发。

若门户及单户都声明 `orders.cancel_intent_lookup.v1`，可只读取回原条件单的一次撤单发布记录：

```python
publication = client.get_cancel_intent(
    **scope, idempotency_key=attempt_key, cancel_id=attempt_id,
    gateway_order_id=intent["gateway_order_id"], trade_date=intent["trade_date"],
    submit_command_id=original.raw["command_id"],
)
```

使用发出撤单前保存的原键和撤单编号。发布成功不代表撤成，查不到也不能推断未执行。按原报单重新核对委托、成交和预留，不自动重撤。

## 查询持仓

仿真和实盘共用 `client.get_positions_raw()`，返回当前账本全部页，不受采集时长限制。需要主动查柜台时用 `client.get_positions_raw(refresh=True)`，失败后核对原请求，不自动重发。历史日期查询与主动刷新不可合用。

## 执行前核对

需要单笔查询回执时，用 `client.refresh_positions(request_id=key, trade_date=day)`，保存回执后用 `client.wait_for_refresh(receipt)` 核实结果。委托、成交、资金和费用查询使用相同参数。

已获主动查询权限且账户支持当前基线时，用 `client.refresh_account_baseline(trade_date=day, expected_environment=env, request_prefix=run_key, on_receipt=save_receipt)` 显式串行采集委托、成交、资金和持仓。每次使用新的任务键，回调保存每笔原命令号；发生错误只核对原请求，不重发。普通持仓读取无需此步骤，核对成功也不授予报单权限。

## 订单实费

使用 `client.iter_order_fee_pages(trade_date=day, gateway_order_id=order_id)` 逐页读账，其中 `order_id` 是柜台网关委托标识。空结果不是免费，末页也不代表费用完整。按账户、交易日和原委托核对 `record_scope=order`、`fee_complete` 与 `association_complete`，同一委托的 `total_fee` 只计一次，不能按每条成交重复扣费。

主动查费不在四项中。仅在已授权且柜台在线时对当前柜台交易日调用 `client.refresh_fees(request_id=key, trade_date=day)`，保存回执、等待原命令完成，再读账核对 `row.raw["origin_message_id"]` 与查费回执的 `message_id`。主动查费会改变账户修订；需要执行核对时先查费、后刷新连续四项，再读新固定版与额度。

## 只读连接

将 RELAY_BASE_URL 设置为已批准的服务地址。以下示例只读取服务状态。

```python
import os
from relay_sdk import RelayClient

client = RelayClient(base_url=os.environ["RELAY_BASE_URL"], timeout=10)
print(client.status().get("environment"))
```

按户接入时，使用 `client.list_accounts(environment="test", asset_class="securities", require_profiled=True)` 发现已接入的仿真账户，再按指定账户调用 `get_account_status(account_id, expected_environment="test")`。实盘保留默认目录。服务状态不等于账户权限，账户读取不代表已允许策略执行。
