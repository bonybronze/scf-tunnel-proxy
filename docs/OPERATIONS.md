# 部署、升级与日常运维

## 通用部署目录

| 路径 | 内容 |
|---|---|
| `/opt/scf-tunnel-proxy/scf-tunnel` | 当前入口程序 |
| `/etc/scf-tunnel-proxy/agent.json` | 代理认证、节点令牌、节点清单 |
| `/var/lib/scf-tunnel-proxy/usage.json` | 本地费用估算账本（兼容旧部署），升级时必须保留 |
| `/var/lib/scf-tunnel-proxy/provider-daily-usage.json` | 各 Cloudflare 配额组的每日尝试计数，升级时必须保留 |
| `/var/lib/scf-tunnel-proxy/service.log` | 有大小上限的运行日志 |
| `/var/lib/scf-tunnel-proxy/connections.jsonl` | 有大小上限的连接结构化日志与恢复来源 |
| `/etc/systemd/system/scf-tunnel-proxy.service` | 主服务 |
| `/etc/systemd/system/scf-tunnel-proxy-watchdog.timer` | 每两分钟本地检查 |

默认服务用户为 `scftunnel`。配置由 root 持有、服务组可读；数据目录仅服务用户可访问。运行时不读取 Cloudflare 管理 API Token。

## 首次部署顺序

1. 构建与入口 Linux 架构匹配的二进制。
2. 按 [Cloudflare 节点](CLOUDFLARE.md) 部署至少一个 Worker，保留节点令牌、地址与配额组。
3. 用 `ops/configure.py` 生成入口配置。
4. 将二进制、`ops/` 和私有 `agent.json` 安全送到入口服务器，执行 `-check` 检查配置。
5. 运行安装脚本，只向可信客户端开放代理端口；面板保留回环监听，通过 SSH 隧道访问。
6. 实际测试正确/错误认证、HTTP、HTTPS、SOCKS5、目标不可达、连接复用及预期并发，再投入使用。

## 更新云端 Worker

```bash
python3 deploy/cloudflare.py --credentials /path/to/private/cloudflare.toml --no-register
```

工具只更新自己标记为管理的 Worker；同名但不属于本工具的函数会拒绝覆盖。既有节点令牌会保留，避免把 Worker 更新成入口无法认证的状态。

先更新 Worker，再更新入口；协议 2 兼容旧入口建立的连接。发布过程和平台更新可能影响长连接，应选择合适维护窗口。

单个账号部署失败时，脚本退出非零并保留结果，不覆盖入口配置；其他账号已更新的 Worker 仍存在。排查后重新执行。

## 更新入口

先检查现有 `agent.json` 中账号、令牌、节点和账本路径，备份当前配置、数据和旧二进制，然后：

```bash
sudo bash ops/install.sh dist/scf-tunnel-linux-amd64 config/agent.json
```

该脚本不会清空账本。正常停止会关闭活跃隧道并结算，更新会使客户端需要重连。若需要同时修改节点清单，先验证云端新节点可用，再更新入口配置。

安装脚本面向通用路径，不会自动迁移本次历史部署；见 [迁移说明](EXISTING_DEPLOYMENT.md)。

## 启停与日志

```bash
sudo systemctl status scf-tunnel-proxy --no-pager
sudo systemctl restart scf-tunnel-proxy
sudo tail -100 /var/lib/scf-tunnel-proxy/service.log
curl --user YOUR_PROXY_USER -s http://127.0.0.1:8081/api/stats
sudo cat /var/lib/scf-tunnel-proxy/provider-daily-usage.json
```

主服务异常退出后约 10 秒重启；正常管理员停止不会被主服务自身拉起，但健康检查仍可能恢复它。**停用时同时关闭健康检查**：

```bash
sudo systemctl disable --now scf-tunnel-proxy-watchdog.timer scf-tunnel-proxy
```

恢复：

```bash
sudo systemctl enable --now scf-tunnel-proxy scf-tunnel-proxy-watchdog.timer
```

本地检查每两分钟访问回环面板并检查入口端口，连续两次异常才重启。不通过云端访问第三方网站，因此不会周期性创建收费隧道；它也不能证明某个目标站点可达。

程序在写入前检查文件大小并自动轮转。运行日志 `service.log` 与连接日志 `connections.jsonl` 各默认最多 5 MiB、2 份旧文件，两类日志合计最多约 30 MiB；旧文件编号为 `.1`、`.2`。权限为 600，目录限服务用户访问。配置页“日志与节点网络”可设置 1–100 MiB、0–5 份备份，并开关连接日志。下调上限时按完整行保留文件尾部，使已保留文件也符合新上限。

连接日志通过容量 512 的异步队列写入，避免慢磁盘阻塞转发；若丢弃记录或写入失败，监控页显示计数。已建立与已结束各记录一次，含来源、目标、时间、区域、流量、尝试和分类错误；不保存请求路径、正文、认证头或密码/节点令牌。内存保留最近 1,000 条结束记录，重启时从仍保留的文件恢复。进程崩溃、断电或队列积压时可能缺记录；没有结束事件不能推断会话一直活跃。

重复 SOCKS 错误每分钟采样并汇总；启动前及致命启动错误由 systemd journal 保管。通用安装器升级时先把旧日志放入 root 专属备份，再清理旧 `/var/log` 日志并切换，避免继续依赖每天一次的 logrotate。详情见 [日志与诊断](LOGGING.md)。

## 备份与恢复

备份必须包括：运行配置、账本、旧二进制、部署用节点令牌及必要管理配置。备份包含敏感信息，权限应为 600，保存在可信位置。

恢复时使用相互匹配的节点令牌、节点 URL 与 Worker Secret。不要为了恢复连接删除 `usage.json` 或 `provider-daily-usage.json`；也不要让旧进程与新进程同时写同一份账本。历史月份和活跃连接的估算不是精确的云结算金额。

安装脚本在已有通用部署上更新前，会生成 root 专属备份到 `/var/backups/`。安装器在切换后执行带认证的本地检查；失败时恢复旧程序、配置与服务文件，再恢复此前运行的服务。它不会倒退费用/配额账本。磁盘损坏、断电或强制终止安装器时仍需人工恢复；备份目录会保留以便核对。

## 密钥与成本

- Cloudflare 管理 API Token 只放在部署环境或权限 600 的本地配置，不给入口进程。
- 节点令牌只放在入口私有配置和 Worker Secret；不要把真实节点清单或带密码的配置提交 Git。
- 后台 API 管理 Key 独立于登录密码；需要自动化调用管理接口时使用，重设后旧 Key 立即失效。
- 代理入口必须限制网络可达范围。HTTP/SOCKS5 入口认证没有独立传输加密，应由可信内网或 VPN 保护。
- 需要轮换节点令牌时，计划同步更新入口和 Worker Secret，并验证。当前部署工具故意不自动轮换已有令牌。
- Cloudflare 免费额度按账号计算；本项目不创建账单告警，也不代替 Cloudflare 用量面板。


监控页及状态接口现在要求使用现有代理账号密码登录。升级时同步更新健康检查程序，否则旧请求收到 401 会触发误重启。连接明细、流量口径与记录保留见 [实时连接监控](MONITORING.md)。

## 长期运行验收与状态含义

控制台分别显示本次进程持续运行时间、可选择节点数，以及最近真实建连成功时间。节点初始状态为“尚未验证”；冷却、额度耗尽和停用分别展示。“可尝试”不是目标可达承诺，“已验证可连接”也只代表已有连接记录。

修改账户、目标范围、预算等普通配置时，完全未改变的节点保留故障冷却、成功计数与最近错误。修改节点自身地址、令牌等配置时重建其运行状态。已有 TCP 连接继续使用原配置。

7×24 运行是设计方向，不是单机可用性 SLA。本版本不包含跨入口高可用或会话迁移。主机故障、网络中断、平台维护、配额和连接上限仍可能导致中断；客户端必须支持重连。需要入口冗余时部署独立入口与独立账本，不能让多个进程共用一份本地账本，也不能因此把同一个 Cloudflare 账号的配额重复计算。

升级前：备份私有配置，检查新版本 `-check`，安排允许客户端重连的窗口。升级后：确认本地检查通过，再验证一条真实 HTTPS 连接、错误目标、其他账号回退、配额计数与日志。不要用删除账本或重启服务绕过本地配额保护。
