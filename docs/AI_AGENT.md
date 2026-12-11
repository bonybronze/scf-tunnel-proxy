# AI Agent 授权安全测试接入

## 工作边界

本项目为 AI Agent 执行器提供 SOCKS5 TCP 出口。适合已授权的 Web/API 请求验证、浏览器访问和支持 SOCKS5 的 TCP 工具。

执行器负责确定目标、验证授权范围、设置 QPS/并发、约束重试并收集证据。项目没有内置授权判断、漏洞扫描引擎或任务审计系统；能通过代理连接不代表目标已被授权测试。

公共代理出口不稳定、可能被目标封禁，也不保证每次获得不同或高信誉 IP。

## 凭据注入

执行器只需要入口地址和代理账号密码，不需要 FOFA API Key。推荐通过 Secret/环境变量注入：

```bash
SCF_PROXY=socks5h://USER:PASSWORD@ENTRY_HOST:10801
TARGET_URL=https://authorized.example/
```

账号密码含 `@`、`:` 等字符时必须 URL 编码。不要把真实凭据放进提示词、任务记录、仓库或 CI 日志。代理认证本身没有 TLS，应通过可信内网、VPN 或本机 SSH 隧道访问入口。

## curl

```bash
read -r -p 'Proxy username: ' PROXY_USER
read -r -s -p 'Proxy password: ' PROXY_PASSWORD
printf '\n'
curl --noproxy '' --proxy-user "$PROXY_USER:$PROXY_PASSWORD" \
  --connect-timeout 10 --max-time 30 \
  -x socks5h://ENTRY_HOST:10801 "$TARGET_URL"
unset PROXY_USER PROXY_PASSWORD
```

HTTPS 应保持目标网站真实证书验证，不使用 `-k`、`verify=False` 或私有 CA。

## Python requests

```python
import os
import requests

proxy = "socks5h://{}:{}@{}:10801".format(
    os.environ["PROXY_USER"], os.environ["PROXY_PASSWORD"], os.environ["ENTRY_HOST"])
target = os.environ["TARGET_URL"]  # 执行器已经校验的授权目标

with requests.Session() as session:
    session.trust_env = False
    session.proxies = {"http": proxy, "https": proxy}
    response = session.get(target, timeout=(10, 30))
    response.raise_for_status()
    # 不要把认证 Cookie 等敏感内容无差别写入报告。
```

`requests` 需要额外安装 SOCKS 支持（例如 `requests[socks]`）。Session 复用 TCP/TLS 时出口保持一致；要观察新连接轮换，应新建会话。

## 浏览器与 Proxifier

- 代理类型：SOCKS5；
- 地址：入口服务器 IP；
- 端口：`10801`；
- 启用用户名/密码认证；
- 为内网地址添加 Direct 规则。

有些工具的“代理”只覆盖 HTTP 模块，原始 TCP/UDP 不会自动走 SOCKS5；使用前用受控目标验证实际路径。

## 并发与重试

- 默认 64 个共享建连/活跃槽位，排队最多 5 秒。
- 每个上游默认最多 4 个并发连接。
- 客户端成功响应前最多尝试 3 个上游；成功后连接固定，不重放应用数据。
- 目标失败按“目标 + 上游”退避 30 秒至 10 分钟。
- 单连接最长 2 小时、空闲 15 分钟。
- 有副作用的请求（POST、状态修改）应由任务层判断是否允许重试，不能因为换代理盲目重发。

## 记录与推断

执行器宜记录：任务 ID、授权目标、时间、入口、目标状态、超时、应用重试和是否命中本地保护。代理日志只包含目标主机/端口、上游和错误类型，没有完整请求/响应正文。

不应推断：

- 新连接选了不同上游，就一定获得不同出口 IP；
- 目标超时，就代表整个池不可用；
- 池中节点数超过 100，就代表所有目标可达；
- HTTPS 未被 MITM，就代表代理认证或普通 HTTP 也加密。

需要任务级隔离时，使用独立入口实例和独立 `pool.json`；不要让多个进程共享同一状态文件。
