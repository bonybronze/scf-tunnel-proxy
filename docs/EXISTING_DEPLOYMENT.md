# 现有部署

仓库不保存任何真实 FOFA 凭据、代理密码、`pool.json`、日志或服务器地址。

## 现场版本目录

现场历史部署使用：

```text
服务：cloudproxypool
程序：/opt/cloudproxypool/scf-tunnel
基础配置：/etc/cloudproxypool/tunnel.json
页面覆盖：/var/lib/cloudproxypool/settings.json
代理池状态：/var/lib/cloudproxypool/pool.json
日志：/var/lib/cloudproxypool/service.log
健康检查：cloudproxypool-watchdog.timer
监听：SOCKS5 10801，控制台 127.0.0.1:8081
```

通用安装脚本使用 `scf-tunnel-proxy` / `scftunnel` 和对应目录，但二进制名仍是 `scf-tunnel`。两种命名可以并存于不同机器，不能在同一个端口上启动两个入口。

## 从旧 Cloudflare/云函数版本升级

旧配置包含 `http_addr`、`nodes`、`token`、`ledger_path`、`monthly_limit_yuan` 等字段，新版本会明确拒绝启动，不会静默忽略。完整步骤见 [MIGRATION.md](MIGRATION.md)。

升级前必须备份：

- `tunnel.json` / `agent.json`；
- `settings.json`；
- 旧二进制和 systemd 文件；
- 需要保留的旧日志。

`pool.json` 是新文件；旧 `usage.json` / `provider-daily-usage.json` 不再使用，可以随备份保留但不必恢复。

## 只替换二进制

如果基础配置和 `settings.json` 已经改成新结构，可以只替换二进制：

```bash
sudo systemctl stop cloudproxypool
sudo cp -p /opt/cloudproxypool/scf-tunnel /var/backups/cloudproxypool-scf-tunnel.old
sudo install -m 755 dist/scf-tunnel-linux-amd64 /opt/cloudproxypool/scf-tunnel
sudo systemctl start cloudproxypool
```

随后确认 `10800` 已关闭、`10801` 可认证、控制台可登录、FOFA 状态正常。旧健康检查如果仍请求已删除的路径，需要同步更新，否则可能误重启。

## 切换入口机器

1. 在新机器安装并生成私有配置。
2. 使用独立端口或维护窗口验证认证和真实 HTTPS。
3. 停止旧入口，确认旧连接关闭。
4. 更新客户端地址和防火墙/安全组。
5. 确认新机器 `pool.json` 权限和所有者正确。

不需要代理 CA；HTTPS 仍由客户端验证目标证书。

## 云端旧资源

Cloudflare Worker、云函数或旧容器不会因代码删除自动消失。确认不再使用后，由管理员按云平台流程人工删除；删除前先保留必要的审计记录。

## 验证边界

仓库测试覆盖配置、FOFA 客户端、SOCKS5 错误分类、池状态机、粘性/不重放、前端和运维脚本。安装器、升级和回滚仍应在隔离的 Linux systemd 服务上实际演练后再用于生产。
