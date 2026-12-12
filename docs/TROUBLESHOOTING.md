# 排查连接失败

先确认失败发生在哪一层：本地入口、FOFA 发现、代理健康、上游 SOCKS5、目标连接，还是目标网站自身。不同层的问题不要用一个“重启”处理。

| 现象 / 日志 | 含义 | 处理 |
| --- | --- | --- |
| SOCKS5 认证失败 | 客户端未提供正确用户名/密码 | 检查客户端是否启用 SOCKS5 用户名密码，使用配置中的账号而不是 SSH 账号 |
| `no eligible upstream proxies` | 池为空、全部过期、退避、停用或并发已满 | 查看 `/api/pool` 摘要；确认 FOFA 已配置并抓取，健康检查已运行 |
| `代理要求用户名密码认证` | FOFA 结果需要认证，不是无认证代理 | 收紧查询语句，例如加 `banner="Method:No Authentication"`；该节点会被判为不健康 |
| `代理不是 SOCKS5` / 握手响应无效 | 结果端口不是 SOCKS5 或服务已变化 | 属正常淘汰；确认 FOFA 查询协议字段正确 |
| 上游超时 | 公共代理不可达或过慢 | 节点进入退避；检查服务器出网与 `upstream_network` |
| `target_connect` | 上游无法连接目标（DNS/拒绝/超时） | 该目标+上游退避；换目标测试，确认不是全池故障 |
| `local_policy` | 私网、保留地址、25 端口或目标范围拒绝 | 内网目标走客户端 Direct/VPN；不要试图放开私网 |
| `local_limit` | 并发排队超时或目标退避 | 查看活跃连接、客户端重试、`max_connections` 和 `max_per_proxy` |
| 目标网页仍报错但记录已连接 | 只证明目标 TCP 建连成功 | 检查客户端 TLS/HTTP 结果；代理不保证网站业务成功 |
| FOFA 抓取失败 | Key 无效、查询语法错误、API 限流、F点不足或网络问题 | 看控制台 FOFA 最近错误；Key 已被脱敏，不会回显。分页请求已内置间隔并对单次 429 重试；仍失败时先等待额度恢复 |
| 池长期低于 100 | 公共代理存活率低、查询过窄或检查过严 | 调整 FOFA 查询、结果时效、并发和超时；这是公共代理的固有限制 |
| 健康检查整批推迟 | 本机无法直连任何 TLS 金丝雀 | 检查服务器 DNS/出网/证书时间；修好后再检查 |

## FOFA 查询

从宽到窄逐步收紧，避免一次加入过多条件：

```text
protocol="socks5"
protocol="socks5" && banner="Method:No Authentication"
protocol="socks5" && banner="Method:No Authentication" && country="CN"
```

即使 `banner` 匹配，最终仍以 SOCKS5 握手和 TLS 金丝雀为准。需要认证的代理会被拒绝，不能通过允许规则或手动编辑绕过。

## 健康检查与“可用”

- `unknown`：刚发现，尚未探测；
- `healthy`：探测通过；
- `degraded`：近期失败但未达阈值；
- `unhealthy`：达到阈值并在退避；
- `disabled`：手动停用。

“可选中”只表示下一条新连接可以尝试该上游，不代表你的目标一定可达。页面会分别显示池摘要、真实建连记录和 FOFA 状态。

## 本地入口

```bash
sudo systemctl status cloudproxypool --no-pager   # 或 scf-tunnel-proxy
sudo ss -ltnp | grep -E '10800|10801|8081'
curl --user USER -s http://127.0.0.1:8081/api/stats
```

期望：

- `10801` 监听；
- `8081` 仅回环监听；
- `10800` 没有监听；
- `/api/stats` 返回 `pool` 和 `fofa` 字段。

如果 `10800` 仍在监听，说明旧进程或旧 systemd 单元没有停止。

## Proxifier / 客户端

1. 选择 `SOCKS Version 5` 和 `10801`。
2. 启用用户名密码认证。
3. 为内网地址添加 Direct 规则。
4. 不要在客户端和 Proxifier 中重复配置代理。
5. 某些工具只代理 HTTP 模块，原始 TCP/UDP 不会自动走 SOCKS5。

## DNS 与 Fake-IP

`198.18.0.0/15` 等 Fake-IP 地址会被本地拒绝，因为上游无法还原客户端的域名映射。让客户端把原始域名交给 SOCKS5（例如 `socks5h`），而不是先解析成 Fake-IP。

## 升级后

- 确认基础配置中不再有 `http_addr`、`nodes`、`ledger_path` 等旧字段；
- 确认 `settings.json` 可由新版本读取；
- 确认本地检查使用新版本，避免旧健康检查请求已删除的路径；
- 确认 `pool.json` 权限为 600，服务用户可写。

详细迁移步骤见 [MIGRATION.md](MIGRATION.md)。
