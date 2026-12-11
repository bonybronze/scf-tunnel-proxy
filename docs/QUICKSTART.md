# 部署 cloudproxy

本指南面向带 systemd 的 Linux 服务器。入口只提供 `10801` 上的认证 SOCKS5；控制台默认仅本机可访问。上游来自 FOFA 官方 API 发现的无认证 SOCKS5 公共代理。

## 1. 构建入口

需要 Go（版本以 `go.mod` 为准）和 Python 3.11+。

```bash
git clone https://github.com/f0raway/cloudproxy.git
cd cloudproxy
bash ops/build.sh          # x86_64 / amd64
# ARM64：bash ops/build.sh arm64
```

可以在另一台机器交叉编译，再把二进制、`ops/` 和私有配置复制到服务器。检查与安装命令必须在匹配架构的 Linux 上执行。

## 2. 生成私有配置

```bash
python3 ops/configure.py --output config/agent.json
```

向导询问代理/页面密码，并生成默认的池、健康检查和 FOFA 设置。FOFA 邮箱/API Key 可留到页面填写；也可以加 `--email you@example.com` 在向导中录入。密码不回显，文件权限 600，已有文件不会覆盖。

## 3. 检查并安装

```bash
./dist/scf-tunnel-linux-amd64 -check -config config/agent.json
sudo bash ops/install.sh dist/scf-tunnel-linux-amd64 config/agent.json
sudo systemctl status scf-tunnel-proxy --no-pager
```

ARM64 替换二进制文件名。`-check` 不监听端口、不访问 FOFA、不连接任何代理，也不会修改池状态。

安装器会：

- 创建 `scftunnel` 系统用户；
- 安装到 `/opt/scf-tunnel-proxy`、`/etc/scf-tunnel-proxy`、`/var/lib/scf-tunnel-proxy`；
- 启用 `scf-tunnel-proxy` 和每两分钟一次的本地检查；
- 在升级前备份旧程序、服务文件和池状态目录；
- 失败时恢复服务文件，但不会回滚池状态。

## 4. 登录并配置 FOFA

```bash
ssh -N -L 18081:127.0.0.1:8081 your-user@your-server
```

浏览器打开 `http://127.0.0.1:18081`，用配置向导设置的账号密码登录。进入 **设置 → FOFA 抓取**：

1. 填写 FOFA 邮箱和 API Key。
2. 确认查询语句，例如：
   `protocol="socks5" && banner="Method:No Authentication" && country="CN"`
3. 设置每页数量、最大页数、单次最大结果和抓取间隔。
4. 勾选“启用自动定期抓取”，保存。
5. 点击 **立即抓取**，等待池中出现节点。
6. 点击 **立即健康检查** 或等待后台检查；只有验证通过的节点参与新连接。

FOFA 凭据也可以放在环境变量 `FOFA_EMAIL` / `FOFA_API_KEY` 中，但不建议同时写入 Git 或 shell 历史。

## 5. 验收

```bash
read -r -p 'Proxy username: ' PROXY_USER
read -r -s -p 'Proxy password: ' PROXY_PASSWORD
printf '\n'
curl --noproxy '' --proxy-user "$PROXY_USER:$PROXY_PASSWORD" \
  -x socks5h://SERVER_IP:10801 https://example.com/
unset PROXY_USER PROXY_PASSWORD
```

确认：

- 认证成功并完成一次真实 HTTPS 请求；
- 控制台的“已建立连接”和连接记录与实际一致；
- `10800` 已无监听；
- 一个不可达目标显示分类错误，其他目标仍可用；
- FOFA 抓取状态显示最近成功及新增数量。

默认只要求 2 个真实外部验证请求；扩大并发或批量测试需明确授权。

## 6. 客户端

- SOCKS5：`SERVER_IP:10801`，启用用户名/密码。
- 域名解析：优先使用 `socks5h`（域名交给上游）；入口仍会做本地安全预检。
- 内网目标：在客户端配置 Direct/VPN；公共代理无法访问你所在的内网。

## 限制

- 公共代理不稳定，节点数量不等于任意目标可达。
- 只支持 TCP CONNECT，不支持 UDP、BIND、QUIC。
- 同一 TCP 连接固定一个上游；轮换只发生在新连接。
- 单连接最长 2 小时、空闲 15 分钟；全局并发默认 64。
- 健康检查使用公网 TLS 金丝雀；本机整体断网时不会把所有节点判死。

## 现有部署

如果服务器上已经有 `cloudproxypool` 服务或旧的 Cloudflare/云函数配置，请先阅读 [迁移说明](MIGRATION.md)，备份配置、`settings.json` 和 `pool.json` 后再切换。
