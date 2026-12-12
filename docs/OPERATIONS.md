# 部署、升级与日常运维

## 通用安装目录

| 路径 | 内容 |
| --- | --- |
| `/opt/scf-tunnel-proxy/scf-tunnel` | 当前入口程序 |
| `/etc/scf-tunnel-proxy/agent.json` | 基础配置：监听、账号、池和 FOFA 默认值 |
| `/etc/scf-tunnel-proxy/settings.json` | 页面保存的运行时覆盖（含密钥） |
| `/var/lib/scf-tunnel-proxy/pool.json` | 代理池与健康状态 |
| `/var/lib/scf-tunnel-proxy/service.log` | 有界运行日志 |
| `/var/lib/scf-tunnel-proxy/connections.jsonl` | 有界连接事件与恢复来源 |
| `/etc/systemd/system/scf-tunnel-proxy.service` | 主服务 |
| `/etc/systemd/system/scf-tunnel-proxy-watchdog.timer` | 每两分钟本地检查 |

现场历史部署使用 `cloudproxypool`、`/opt/cloudproxypool/scf-tunnel`、`/etc/cloudproxypool/tunnel.json` 和 `/var/lib/cloudproxypool`。两种命名都只提供同一个 SOCKS5 入口；迁移见 [MIGRATION.md](MIGRATION.md)。

默认服务用户为 `scftunnel`。配置由 root 持有、服务组可读；数据目录仅服务用户可访问。入口不持有 Cloudflare 管理密钥，也不再部署任何云端隧道。

## 首次部署

1. 构建与服务器架构匹配的二进制。
2. 用 `ops/configure.py` 生成私有配置；FOFA 凭据可留到页面填写。
3. 将二进制、`ops/` 和私有配置送到服务器，执行 `-check`。
4. 运行 `ops/install.sh`；只向可信客户端开放 `10801`，控制台保留回环监听。
5. 登录页面，填写 FOFA 邮箱/API Key，启用抓取。
6. 验证认证、真实 HTTPS、错误目标、池状态、日志和预期并发。

## 启动、停止与日志

```bash
sudo systemctl status scf-tunnel-proxy --no-pager
sudo systemctl restart scf-tunnel-proxy
sudo tail -100 /var/lib/scf-tunnel-proxy/service.log
curl --user YOUR_PROXY_USER -s http://127.0.0.1:8081/api/stats
```

主服务异常退出后约 10 秒重启。正常管理员停止不会被主服务自身拉起，但本地健康检查仍可能恢复它。需要完全停用时同时关闭两者：

```bash
sudo systemctl disable --now scf-tunnel-proxy-watchdog.timer scf-tunnel-proxy
```

恢复：

```bash
sudo systemctl enable --now scf-tunnel-proxy scf-tunnel-proxy-watchdog.timer
```

本地检查每两分钟访问回环控制台并连接 `socks_addr`，连续两次异常才重启。它不访问 FOFA、公共代理或第三方目标，因此不会因为上游整体失效而反复重启。

## 代理池维护

- 后台按 `fofa.interval_minutes` 抓取；失焦的自动抓取不会因为页面关闭而停止。
- 后台按 `health.interval_seconds` 检查到期节点；并发受 `health.concurrency` 限制。
- 页面“立即抓取”受 `min_refresh_minutes` 限制；“立即检查”立即唤醒后台调度，但仍受检查并发限制。
- 池低于 `min_healthy` 时页面显示降级，并优先检查待验证候选；FOFA 抓取频率只由显式配置决定。
- 删除或停用节点只影响新连接，不迁移已有连接。
- `pool.json` 损坏时会被改名为 `.corrupt-*` 备份，服务以空池启动；修好后由 FOFA 重新补充。

### 为什么健康检查不查出口 IP

出口 IP 检查需要额外请求第三方服务，且不能证明代理可连接你的目标。当前检查验证 SOCKS5 握手、CONNECT 和 TLS 证书，足以发现大部分不可用节点，但不会给出“匿名”或“未被封禁”的保证。

## 备份与恢复

必须备份：

- `/etc/.../agent.json` 或 `tunnel.json`；
- `/etc/.../settings.json`；
- `/var/lib/.../pool.json`；
- 旧二进制和 systemd 文件。

`pool.json` 保存健康历史；恢复空文件会丢失退避和成功计数，但不是配置错误。`settings.json` 含 FOFA Key 以及控制台/SOCKS5 密码，备份权限应为 600，保存在可信位置。Nginx 明文不写入该文件，独立保存为 `nginx.htpasswd` bcrypt 条目。

恢复时不要让旧进程和新进程同时写同一份 `pool.json`。

## 升级

1. `-check` 新二进制和新配置。
2. 备份私有配置、`settings.json`、`pool.json`、旧二进制和 systemd 文件。
3. 安排客户端可重连的窗口；升级会断开已有连接。
4. 替换二进制并重启。
5. 验证本地检查、认证、真实 HTTPS、错误目标、FOFA 抓取和池状态。
6. 确认 `10800` 没有监听。

通用安装器在失败时会恢复旧程序、配置和服务文件，但不会回滚 `pool.json`；安装前请自行备份。

## 密钥与网络

- FOFA API Key 只放在权限 600 的配置或环境变量中；不会从设置读取接口返回，也不会写入日志。
- 三套认证独立配置：Nginx 网关、控制台登录、SOCKS5 客户端。后台 API 管理 Key 已移除，旧 Bearer Key 不再授权。
- SOCKS5 认证和 HTTP Basic 本身不加密。入口应只对可信内网、VPN 或 SSH 隧道开放。
- 不要开放 `8081` 到公网；推荐 SSH 端口转发。
- 公共代理可观察目标域名/端口和明文 HTTP；HTTPS 仍由客户端验证目标证书。

## 已知运维边界

- 单入口是主机级单点，不提供跨机器高可用或会话迁移。
- 公共代理可能整批失效；没有手工稳定节点作为回退。
- 健康检查依赖公网 TLS 金丝雀；本机断网时整批检查推迟，不会把所有节点标记为坏。
- 已建立连接不会因池变更迁移；目标失败按“目标 + 上游”退避。
- 日志、连接历史和队列均有上限；崩溃或断电可能丢失最近事件。
