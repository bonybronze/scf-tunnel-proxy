# 部署 cloudproxy

本指南面向已有 Cloudflare Worker 上游的 Linux systemd 服务器。HTTP/SOCKS5 端口只应对可信客户端开放；控制台默认仅本机可访问。Cloudflare 管理密钥留在部署工具中，入口只需要 Worker 地址和节点令牌。

## 1. 部署一个 Cloudflare Worker

按 [Cloudflare 部署](CLOUDFLARE.md) 创建 API Token、填写私有凭据并运行：

```bash
python3 deploy/cloudflare.py --credentials "$HOME/.config/cloudproxy/cloudflare.toml" --no-register
```

得到 `wss://…/tunnel` 和该节点实际使用的令牌，以及记录的 `quota_group`。多账号时对每个账号重复部署，使用不同的配额组。

## 2. 构建入口

需要 Go 版本以 `go.mod` 为准、Python 3.11+，并使用支持 systemd 的 Linux 服务器。

```bash
git clone https://github.com/f0raway/cloudproxy.git
cd cloudproxy
bash ops/build.sh          # x86_64 / amd64
# ARM64 服务器改用：bash ops/build.sh arm64
```

可在另一台机器上交叉编译，再把二进制、`ops/` 和私有配置复制到服务器。下面的检查与安装命令必须在匹配架构的 Linux 上执行。

## 3. 交互生成私有配置

```bash
python3 ops/configure.py --output config/agent.json
```

向导询问 Worker WSS 地址、节点令牌、代理账号密码、Cloudflare 账号配额组与月度本地保护金额。密码和令牌不回显，文件权限为 600；已有文件不会覆盖。此步骤不会联系 Cloudflare 或创建资源。

同一 Cloudflare 账号的所有 Worker 使用同一 `quota_group`；不同账号使用不同组名。部署器生成的 `cloudflare-node.json` 已包含正确组名。

## 4. 检查并安装

```bash
./dist/scf-tunnel-linux-amd64 -check -config config/agent.json
sudo bash ops/install.sh dist/scf-tunnel-linux-amd64 config/agent.json
```

ARM64 替换二进制文件名。检查会同时读取已有页面配置覆盖值，验证实际生效的配置，不监听端口、不修改账本、不调用云端。

安装后确认服务状态：

```bash
sudo systemctl status scf-tunnel-proxy --no-pager
```

## 5. 登录与验收

通过 SSH 隧道打开面板：

```bash
ssh -N -L 18081:127.0.0.1:8081 your-user@your-server
```

浏览器访问 `http://127.0.0.1:18081`，使用向导设置的代理账号密码登录。在 **设置 → 账户与调度** 可以查看或重设独立的后台 API 管理 Key。

随后按 [README 的使用方法](../README.md#使用方法) 验证 HTTP、HTTPS CONNECT 和 SOCKS5，并测试一个不可达目标。只有实际观察到来源、目标、TCP 建连成功和双向流量，才算代理可用。

## 多账号与额度

- 每个 Cloudflare 账号每天有独立的免费请求额度。
- 本地默认每个配额组 `90,000` 次/UTC 日，失败尝试也计数。
- `quota_aware` 优先使用剩余额度更多的账号；`round_robin` 在新连接间轮换。
- 本入口的计数不包含直接访问 Worker 或其他入口的请求，不能当作账号真实剩余额度。

## 限制

- Cloudflare TCP 出站不能连接 Cloudflare IP、私网和 25 端口；入口会提前拒绝私网与 25 端口。
- 同一 TCP 连接不会中途换出口；轮换只发生在新连接。
- 不支持 UDP、QUIC、SYN 扫描或 ICMP；内网目标需要在客户端走 Direct/VPN。
- 免费 Cloudflare 出口是 Cloudflare ASN，不提供住宅/ISP 高信誉 IP。
