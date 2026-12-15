# Python SDK

## 下载与校验

从当前服务下载 /sdk/relay-sdk-0.1.43.tar.gz 以及同名的 .sha256 文件。使用发布方提供的可信摘要核对版本，再在独立 Python 环境安装。

```bash
sha256sum -c relay-sdk-0.1.43.tar.gz.sha256
python -m pip install ./relay-sdk-0.1.43.tar.gz
```

## 只读连接

将 RELAY_BASE_URL 设置为已批准的服务地址。以下示例只读取服务状态。

```python
import os
from relay_sdk import RelayClient

client = RelayClient(base_url=os.environ["RELAY_BASE_URL"], timeout=10)
print(client.status().get("environment"))
```

核对环境后再读取授权账户。接口定义见 /v1/schema。
