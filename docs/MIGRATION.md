# 从 Cloudflare/云函数版本迁移

本版本移除了 Cloudflare Worker、WSS 隧道、节点模式、配额组、费用账本和 HTTP/CONNECT 入口。新版本只保留：

- `10801` 上的认证 SOCKS5；
- FOFA 官方 API 发现的无认证 SOCKS5 公共代理池；
- `8081` 控制台；
- 新的 `pool.json` 状态文件。

## 会拒绝的旧基础配置

`agent.json` / `tunnel.json` 中如果仍包含以下任一字段，程序会明确拒绝启动并提示迁移：

- `http_addr`
- `ledger_path`
- `monthly_limit_yuan`
- `routing_strategy`
- `cloudflare_daily_limit`
- `nodes`
- `token`
- `billing_cache_path`
- `paid_fallback_disabled`

旧字段不会静默映射到新模型，避免把 Cloudflare 节点误当成 SOCKS5 代理。

`settings.json` 是例外：旧版本留下的 `routing_strategy`、`monthly_limit_yuan`、`nodes` 等字段会被忽略，只保留其中的 `user`、`password` 和目标规则；下一次从页面保存时会写成新结构。这个兼容仅用于平滑升级，不会恢复旧节点。

## 迁移步骤

以现场 `cloudproxypool` 服务为例：

```bash
sudo systemctl stop cloudproxypool-watchdog.timer cloudproxypool-watchdog.service cloudproxypool
```

1. **备份**

```bash
sudo install -d -m 700 /var/backups/cloudproxy-migration
sudo cp -p /etc/cloudproxypool/tunnel.json /var/backups/cloudproxy-migration/
sudo cp -p /var/lib/cloudproxypool/settings.json /var/backups/cloudproxy-migration/
sudo cp -p /opt/cloudproxypool/scf-tunnel /var/backups/cloudproxy-migration/
sudo tar -czf /var/backups/cloudproxy-migration/data.tar.gz -C /var/lib cloudproxypool
```

备份包含敏感信息，权限应为 600/700，不要提交到 Git。

2. **改写基础配置**

保留账号、密码、监听地址、目标规则和日志设置，删除所有旧字段，加入 `pool`、`fofa`、`health`。可参考 [`config/agent.json.example`](../config/agent.json.example)。最低要求：

```json
{
  "socks_addr": "0.0.0.0:10801",
  "dashboard_addr": "127.0.0.1:8081",
  "user": "YOUR_USER",
  "password": "YOUR_PASSWORD",
  "max_connections": 64,
  "pool": {
    "state_path": "/var/lib/cloudproxypool/pool.json",
    "max_size": 5000,
    "min_healthy": 100,
    "max_per_proxy": 4,
    "selection": "weighted"
  },
  "fofa": {
    "enabled": false,
    "base_url": "https://fofa.info",
    "query": "protocol=\"socks5\" && banner=\"Method:No Authentication\"",
    "page_size": 1000,
    "max_pages": 5,
    "max_results": 5000,
    "interval_minutes": 360,
    "min_refresh_minutes": 10,
    "timeout_seconds": 20,
    "max_age_days": 30
  },
  "health": {
    "disabled": false,
    "interval_seconds": 300,
    "timeout_seconds": 8,
    "concurrency": 32,
    "canaries": ["www.cloudflare.com:443", "example.com:443"],
    "failure_threshold": 3,
    "cooldown_seconds": 600,
    "max_backoff_seconds": 21600,
    "evict_after_failures": 12,
    "evict_after_hours": 168
  }
}
```

先保持 `fofa.enabled=false`，启动后再从页面填写凭据并启用。

3. **检查配置**

```bash
sudo -u cloudproxypool /opt/cloudproxypool/scf-tunnel -check -config /etc/cloudproxypool/tunnel.json
```

若旧 `settings.json` 仍含 Cloudflare 字段，日志会提示忽略；确认账号密码和目标规则仍然正确。

4. **替换二进制并启动**

```bash
sudo systemctl stop cloudproxypool
sudo install -m 755 dist/scf-tunnel-linux-amd64 /opt/cloudproxypool/scf-tunnel
sudo systemctl start cloudproxypool
sudo systemctl status cloudproxypool --no-pager
```

如果原服务名是 `scf-tunnel-proxy`，相应替换即可。也可以使用通用安装器，但它使用 `scf-tunnel-proxy` 路径。

5. **确认监听变化**

```bash
sudo ss -ltnp | grep -E '10800|10801|8081'
```

期望只看到 `10801` 和 `8081`；`10800` 必须消失。若仍有监听，说明旧进程未停止或 systemd 单元仍启动旧程序。

6. **配置 FOFA 并验证**

通过 SSH 隧道打开控制台，填写 FOFA API Key，启用抓取，点击“立即抓取”。等待健康检查把节点转为 `healthy`，再执行一次真实 SOCKS5/TLS 请求。默认外部验证只做 2 个请求。

## 旧数据如何处理

| 旧数据 | 处理 |
| --- | --- |
| `usage.json` / `provider-daily-usage.json` | 新版本不再使用；可随备份保留，不必删除 |
| `settings.json` 中的 Cloudflare 节点字段 | 启动时忽略；保存一次页面配置后清除 |
| `nodes` / `token` / `http_addr` | 基础配置必须删除，否则拒绝启动 |
| Cloudflare Worker | 代码不再部署或使用；是否删除云端资源由管理员另行决定 |
| 旧日志 | 新版本使用数据目录下的有界日志，不依赖旧 logrotate |

## 回滚

如果新版本无法通过配置检查或验收：

1. 停止新服务；
2. 恢复备份的旧二进制、`tunnel.json`、`settings.json` 和 systemd 文件；
3. 删除或保留新生成的 `pool.json`（旧版本不会读取它）；
4. 启动旧服务并确认原端口和上游恢复。

回滚会恢复旧的 Cloudflare 通道；已经用新版本建立的 SOCKS5 连接会被断开。
