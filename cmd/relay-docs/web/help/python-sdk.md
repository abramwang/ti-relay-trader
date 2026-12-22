# Python SDK

## 下载与校验

从当前服务下载 /sdk/relay-sdk-0.1.47.tar.gz 以及同名的 .sha256 文件。使用发布方提供的可信摘要核对版本，再在独立 Python 环境安装。

```bash
sha256sum -c relay-sdk-0.1.47.tar.gz.sha256
python -m pip install ./relay-sdk-0.1.47.tar.gz
```

## 查询持仓

仿真和实盘共用 `client.get_positions_raw()`，返回当前账本全部页，不受采集时长限制。需要主动查柜台时用 `client.get_positions_raw(refresh=True)`，失败后核对原请求，不自动重发。历史日期查询与主动刷新不可合用。

## 执行前核对

需要单笔查询回执时，用 `client.refresh_positions(request_id=key, trade_date=day)`，保存回执后用 `client.wait_for_refresh(receipt)` 核实结果。委托、成交、资金和费用查询使用相同参数。

已获主动查询权限且账户支持当前基线时，用 `client.refresh_account_baseline(trade_date=day, expected_environment=env, request_prefix=run_key, on_receipt=save_receipt)` 显式串行采集委托、成交、资金和持仓。每次使用新的任务键，回调保存每笔原命令号；发生错误只核对原请求，不重发。普通持仓读取无需此步骤，核对成功也不授予报单权限。

## 只读连接

将 RELAY_BASE_URL 设置为已批准的服务地址。以下示例只读取服务状态。

```python
import os
from relay_sdk import RelayClient

client = RelayClient(base_url=os.environ["RELAY_BASE_URL"], timeout=10)
print(client.status().get("environment"))
```

按户接入时，使用 `client.list_accounts(environment="test", asset_class="securities", require_profiled=True)` 发现已接入的仿真账户，再按指定账户调用 `get_account_status(account_id, expected_environment="test")`。实盘保留默认目录。服务状态不等于账户权限，账户读取不代表已允许策略执行。
