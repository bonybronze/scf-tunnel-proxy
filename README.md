# cloudproxy

**以 FOFA 官方 API 发现的无认证 SOCKS5 公共代理池，对外只提供一个带认证的本地 SOCKS5 入口。**

入口只接受不需要用户名密码的公共 SOCKS5 上游；需要认证的代理会在健康检查中失败。系统持续抓取、验证和淘汰节点，目标是把可用的新连接上游保持在 `pool.min_healthy`（默认 100）以上。所有 SOCKS5 请求都只做 TCP CONNECT；不支持 UDP ASSOCIATE 或 BIND。

> 公共代理不是稳定基础设施。节点随时可能下线、限速或被目标封禁；本项目不提供住宅/ISP 高信誉 IP 承诺，也不能保证出口匿名性。FOFA 的“匿名”结果在这里只表示“无认证 SOCKS5”。

**[更新记录](CHANGELOG.md) · [部署指南](docs/QUICKSTART.md) · [多人共享](docs/MULTIUSER.md) · [Nginx 控制台保护](docs/NGINX.md) · [迁移说明](docs/MIGRATION.md) · [页面配置](docs/SETTINGS.md) · [运维与恢复](docs/OPERATIONS.md) · [安全边界](docs/SECURITY.md)**

## 能力与边界

| 能力 | 行为 |
| --- | --- |
| 单一入口 | `10801` SOCKS5，必须用户名/密码认证；`10800` HTTP/CONNECT 已移除 |
| 发现 | 只通过 FOFA 官方 HTTP API，查询语法完全自定义 |
| 上游 | 只接受无认证 SOCKS5；认证、协议错误和超时会被分类并影响节点健康 |
| 池维护 | 定时抓取、后台健康检查、失败退避、长期失效淘汰、手动抓取/检查 |
| 选择 | 健康度 + 延迟加权，或轮换；每客户端默认避开上一节点，每个上游有并发上限 |
| 连接粘性 | 一条已建立的 TCP 连接固定一个上游，绝不中途迁移或重放应用字节 |
| 健康检查 | SOCKS5 握手 + CONNECT + TLS 证书校验；不查询出口 IP |
| 配置 | 页面编辑 FOFA 凭据、查询、周期、池容量、健康检查和目标范围；密钥不回显 |
| 可观测性 | 来源、目标、上游、尝试、错误分类、流量、池状态与 FOFA 状态 |

不适合：UDP/QUIC、SYN 扫描、ICMP、内网穿透、固定出口 IP、要求稳定低延迟的生产业务，或需要高信誉住宅 IP 的登录场景。

## 架构

```text
客户端 --SOCKS5(认证)--> 本地入口 --SOCKS5(无认证)--> 公共代理 --TCP--> 目标
                              |
                              +-- FOFA API：发现候选 host:port
                              +-- 健康检查：握手 + CONNECT + TLS 金丝雀
```

- 每条客户端 TCP 连接先选择一个健康上游，再向上游发出 SOCKS5 CONNECT。只有上游返回成功且入口校验通过后，才向客户端返回 SOCKS5 成功。
- 如果在客户端收到成功响应之前上游失败，入口最多再尝试 `maxDialAttempts=3` 个不同上游；一旦返回成功，后续所有应用字节只走该上游。
- 目标侧 CONNECT 失败（例如目标拒绝、DNS 失败）记录为该“目标 + 上游”的失败，不把整个代理标记为不可用。
- 入口在本地只做域名安全预检：若域名只解析到私网/保留地址则拒绝；实际 TCP 连接仍把原始域名交给上游解析。这带来 DNS/SSRF 取舍，详见 [安全边界](docs/SECURITY.md)。

### 健康状态

| 状态 | 含义 |
| --- | --- |
| `unknown` | 刚发现，尚未通过健康检查 |
| `healthy` | 最近一次探测通过，且结果未过期 |
| `degraded` | 近期失败但未达到故障阈值，仍可能被选中 |
| `unhealthy` | 达到失败阈值，进入退避，不参与新连接 |
| `disabled` | 管理员手动停用 |

健康检查结果过期（默认至少为检查间隔的两倍，且不少于 5 分钟）的节点不参与选择。连续失败按冷却时间和最大退避指数增长。只有长时间既没有成功、累计失败又超过阈值的节点才会被淘汰。

## 默认限制与端口

| 项目 | 默认值 |
| --- | --- |
| SOCKS5 入口 | `0.0.0.0:10801`，账号密码认证 |
| 控制台 | `127.0.0.1:8081`，HTTP Basic；也可用 [Nginx 双层认证](docs/NGINX.md) 保护 |
| 同时建连/活跃连接 | 64，可在 1–1024 内配置；排队最多 5 秒 |
| 每客户端连接 | 默认 16，可在 1–256 内配置 |
| 单次建连上游尝试 | 最多 3 个 |
| 单连接最长时长 | 2 小时 |
| 单连接空闲关闭 | 15 分钟 |
| 池容量 | 最多 5000 |
| 可用节点目标 | 100 |
| 每个上游并发上限 | 4 |
| FOFA 抓取间隔 | 360 分钟，手动最短 10 分钟 |
| 健康检查间隔 | 300 秒，并发 32 |
| 目标限制 | 私网/保留地址、25 端口始终拒绝；不支持 UDP/BIND |

`max_connections`、`max_per_client`、监听地址和代理池状态文件路径不在页面编辑，修改后需重启服务。

## 部署

整体顺序：**构建 → 生成私有配置 → 安装 → 登录页面填写 FOFA 凭据 → 验证 SOCKS5**。

### 1. 构建

需要 Go（版本以 `go.mod` 为准）和 Python 3.11+。入口安装脚本适用于带 systemd 的 Linux amd64 / arm64。

```bash
git clone https://github.com/f0raway/cloudproxy.git
cd cloudproxy
bash ops/build.sh          # amd64
# ARM64：bash ops/build.sh arm64
```

### 2. 生成入口配置

```bash
python3 ops/configure.py --output config/agent.json
```

向导只生成入口账号、密码和代理池默认值；FOFA 邮箱/API Key 可以不填，启动后在页面填写。密码不回显，文件权限 600，已有文件不会覆盖。

FOFA 凭据也可以来自环境变量 `FOFA_EMAIL` / `FOFA_API_KEY`。环境变量优先于配置文件，且不会写回页面读取接口。

### 3. 检查并安装

```bash
./dist/scf-tunnel-linux-amd64 -check -config config/agent.json
sudo bash ops/install.sh dist/scf-tunnel-linux-amd64 config/agent.json
sudo systemctl status scf-tunnel-proxy --no-pager
```

`-check` 只读取并校验配置，不监听端口、不联系 FOFA、不访问任何代理。安装器会创建低权限服务用户、开机自启和本地健康检查；不会修改防火墙。

已有现场服务使用 `cloudproxypool` 名称和 `/etc/cloudproxypool/tunnel.json`，升级方式见 [迁移说明](docs/MIGRATION.md)。

### 4. 打开控制台并配置 FOFA

```bash
ssh -N -L 18081:127.0.0.1:8081 your-user@your-server
```

浏览器访问 `http://127.0.0.1:18081`，使用配置向导设置的账号密码登录。进入 **设置 → FOFA 抓取**，填写：

- FOFA 账号邮箱和 API Key；
- 查询语句，例如：
  `protocol="socks5" && banner="Method:No Authentication" && country="CN"`
- 每页数量、最大页数、单次最大结果、抓取间隔、超时和结果最大时效。

然后启用自动抓取，点击 **立即抓取**。新发现节点会先进入 `unknown`，由后台健康检查验证后再参与新连接。也可以点击 **立即健康检查** 主动探测到期节点。

### 5. 验收

```bash
read -r -p 'Proxy username: ' PROXY_USER
read -r -s -p 'Proxy password: ' PROXY_PASSWORD
printf '\n'

curl --noproxy '' --proxy-user "$PROXY_USER:$PROXY_PASSWORD" \
  -x socks5h://127.0.0.1:10801 https://example.com/
unset PROXY_USER PROXY_PASSWORD
```

同时确认：

- `10801` 可认证并完成一次真实 HTTPS 请求；
- `10800` 没有监听；
- 控制台显示“已建立连接”，且连接记录中的上游与目标正确；
- 错误目标显示分类错误，其他目标仍可继续使用；
- FOFA 抓取成功并持续补充节点。

默认验证只发起 2 个真实外部请求；扩大并发、批量扫描或大规模探测需要得到明确授权。

## 使用方法

### curl

```bash
curl --noproxy '' --proxy-user "$PROXY_USER:$PROXY_PASSWORD" \
  -x socks5h://203.0.113.10:10801 https://example.com/
```

`socks5h` 表示域名由上游代理解析。HTTPS 保持端到端加密，客户端应继续验证目标网站的真实证书。

### Proxifier

- Address：入口服务器 IP；Port：`10801`；Protocol：`SOCKS Version 5`。
- 启用 Authentication，填写代理账号密码。
- 为内网地址添加 Direct 规则：`127.0.0.0/8; 10.0.0.0/8; 172.16.0.0/12; 192.168.0.0/16`。

公共上游无法访问你所在的内网；入口也会拒绝私网目标。

### 连接粘性

同一 TCP 连接不会中途换上游。浏览器或 HTTP 客户端复用 keep-alive 时，多个请求可能共享同一个出口。要让每个请求使用不同代理，需要让客户端不复用连接。

## 页面配置

设置分为六组：

| 分组 | 内容 |
| --- | --- |
| 账户与认证 | 独立的 Nginx、控制台、SOCKS5 账号；SOCKS5 连接串按需查看/复制 |
| FOFA 抓取 | 启用开关、邮箱、API Key、查询、分页、结果上限、周期、超时、最大时效 |
| 代理池与健康 | 池容量、可用节点目标、每上游并发、选择策略、检查间隔/超时/并发、失败阈值、退避、淘汰 |
| 金丝雀目标 | 手工编辑 1–8 个 TLS 验证站点 |
| 目标范围 | 允许/拒绝规则与允许端口 |
| 日志与网络 | 连接日志开关、单文件大小、备份数、上游地址族 |

保存前服务端完整校验，配置以权限 600 原子写入 `settings.json` 并立即应用；已有 TCP 连接保持原上游。密码和 FOFA Key 留空表示保留现有值，读取接口不会返回明文。Nginx 密码只保存 bcrypt 哈希。后台 API 管理 Key 已移除，旧 Bearer Key 不再授权。

### 目标范围

- 允许规则留空时允许所有通过公网检查的目标；否则至少匹配一条。
- 拒绝规则优先。支持域名、`*.域名`、IP 和 CIDR；`*.example.com` 不包含根域名。
- 允许端口留空不额外限制；否则只允许列出的端口。
- 私网、回环、链路本地、保留地址、Fake-IP 段和 25 端口始终拒绝，不能通过允许规则打开。

## 选择、失败与恢复

- `weighted`：按历史成功率平方除以延迟因子加权，`degraded` 节点权重减半。
- `round_robin`：在符合条件的新连接间顺序轮换。
- 每个上游活跃连接达到 `max_per_proxy` 后不再被选中；达到并发上限后最多等待 5 秒。
- 上游握手/认证/协议失败：记录失败，进入退避；再尝试下一个上游。
- 目标 CONNECT 失败：只记录“该目标 + 该上游”的退避，不判死代理。
- 本机无法访问所有 TLS 金丝雀时，推迟整批健康检查，避免把本地断网误判为全池故障。
- 已建立连接不因池编辑、停用或健康检查失败而迁移。

## 监控、日志与排查

```bash
curl --user YOUR_PROXY_USER -s http://127.0.0.1:8081/api/stats
sudo tail -100 /var/lib/scf-tunnel-proxy/service.log
```

监控页每 2 秒刷新，可筛选连接。连接记录区分本地拒绝、认证/客户端断开、目标失败和上游失败；只有收到 SOCKS5 成功响应后才显示“已连接”。已连接只表示目标 TCP 建连成功，不代表 TLS 或网站业务成功。

内存保留最近 1000 条结束记录；开启连接日志后可从保留文件恢复。日志有大小上限、异步写入和丢弃计数。敏感值在页面、日志和接口中脱敏。

详见 [监控](docs/MONITORING.md)、[日志](docs/LOGGING.md)、[排查](docs/TROUBLESHOOTING.md)。

## 长期运行

安装器提供开机自启、异常重启和每两分钟本地检查。本地检查只访问回环控制台和入口端口；上游暂时不可用不会单独触发重启循环。健康检查会按配置抓取并维护池，但公共代理仍可能整批失效。

升级前备份：

- 基础配置 `agent.json` / `tunnel.json`；
- 私有覆盖 `settings.json`；
- 代理池状态 `pool.json`；
- 旧二进制和 systemd 文件。

升级重启会断开已有连接。不要为了“重新开始”删除 `pool.json` 或用空文件覆盖；它保存池状态和健康历史。

## 开发与验证

```bash
gofmt -l .
go vet ./...
go test -race ./...
node --test tests/dashboard.test.cjs
python3 -m unittest discover -s ops -p 'test_*.py' -v
bash -n ops/build.sh ops/install.sh
```

Go 测试覆盖 FOFA 解析/分页/重定向拒绝、凭据脱敏、SOCKS5 握手与错误分类、池持久化与并发、健康状态机、粘性与不重放、私网/25 端口拒绝、TARGET 失败隔离和独立认证。前端测试覆盖配置加载、FOFA/池设置提交、SOCKS5 连接串、CSRF 相关行为和安全文本渲染。Python 测试覆盖配置生成和本地健康检查。

## 文件结构

```text
agent.go          入口生命周期、SOCKS5 服务、拨号/重试/转发、后台循环
upstream.go       无认证 SOCKS5 客户端、错误分类、TLS 金丝雀检查
pool.go           JSON 代理池、健康状态、选择、淘汰、原子保存
fofa.go           FOFA API 客户端、分页、去重、错误脱敏
target_policy.go  私网目标检查、目标/上游退避
settings.go       运行时设置、校验、三套认证与密钥保留
nginx_auth.go     Nginx bcrypt 凭据生成、原子写入与回滚
monitor.go        有界连接记录、控制台与 API
log_storage.go    有界日志轮转与恢复
config.go         基础配置、默认值、旧配置拒绝
dashboard.html    控制台结构
dashboard.js / settings.js / dashboard.css
ops/              构建、配置向导、systemd 安装、本地健康检查
docs/             机制、运维、迁移与排查
```

## 安全边界

- 代理入口只监听 `10801`；控制台默认只监听回环地址。SOCKS5 用户名密码和 HTTP Basic 本身不加密，应通过可信内网、VPN 或 SSH 隧道访问。
- FOFA API Key 只保存在权限 600 的私有配置中，不从设置读取接口返回，不写入日志；请求固定 HTTPS 且禁止重定向。
- 公共代理由第三方控制，可观察经过它的目标域名/端口和明文 HTTP 内容。HTTPS 内容仍由客户端与目标网站的 TLS 保护。
- 不要提交真实 FOFA 凭据、代理密码、`pool.json`、日志或服务器地址。参考 [SECURITY.md](docs/SECURITY.md)。

依赖与许可证见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
