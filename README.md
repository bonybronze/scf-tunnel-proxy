# cloudproxy

**面向长期运行、以 Cloudflare Workers 为唯一上游的 TCP 代理池。** 在自己的服务器上提供统一的 HTTP CONNECT、普通 HTTP 和 SOCKS5 入口，客户端只需配置一次；每个 Cloudflare 账号是一个独立额度池，可在页面中同时接入多个账号的 Worker。

同一条 TCP 连接固定使用同一条云端连接，新连接按账号剩余额度或轮换策略选择节点。HTTPS 保持端到端加密，无需安装私有 CA。实际公网出口由 Cloudflare 分配，不保证每次都不同。

**[更新记录](CHANGELOG.md) · [部署指南](docs/QUICKSTART.md) · [Cloudflare 节点](docs/CLOUDFLARE.md) · [页面配置](docs/SETTINGS.md) · [运维与恢复](docs/OPERATIONS.md)**

| 能力 | 提供的行为 |
| --- | --- |
| 单一上游 | 仅接入 Cloudflare Worker（协议 2），每节点独立令牌 |
| 多账号 | `quota_group` 标识 Cloudflare 账号；每个账号独立计算每日额度 |
| 连接稳定性 | 固定会话出口、失败目标退避、节点冷却、新连接最多两次尝试 |
| 可观测性 | 来源到目标、原始错误、成功记录、节点冷却/额度状态与运行时间 |
| 易配置 | 分组配置页、敏感值不回显、未保存提示、离线配置检查 |
| 易部署 | 交互配置向导、Linux amd64/arm64、systemd 安装与升级失败恢复 |
| 长期运行 | 自动重启、有界日志和队列、持久化配额、无云调用的本地检查 |

本仓库由原 [CloudProxyPool](https://github.com/25smoking/CloudProxyPool) 的使用需求重新实现，项目现名为 `cloudproxy`。历史可执行文件 `scf-tunnel`、systemd 服务 `scf-tunnel-proxy`、安装目录继续保留兼容，升级无需改动已有账本与私有配置。项目的核心是稳定代理池，AI Agent 授权安全测试是其中一种应用。

## 阅读路线

- **第一次部署**：从[部署与首次配置](#部署与首次配置)开始。
- **已有服务**：查看[页面配置](#页面配置逐项说明)与[客户端配置](#使用方法)。
- **理解底层**：查看[架构与原理](#架构与原理)、[调度和失败处理](#节点调度与失败处理)。
- **长期维护**：查看[日常运维](#长期运行与升级)、[故障排查](docs/TROUBLESHOOTING.md)。

## 界面预览

控制台包含运行概览、连接记录、上游节点和设置四个工作区。页面只显示事实：本地进程是否运行、节点是否可选、是否观察到成功建连，以及实际 HTTP/业务结果分别展示。

## 适合什么场景

- 需要在多台机器或 CI 中统一配置一个 HTTP/SOCKS5 出口。
- 授权渗透测试、批量漏洞扫描等需要按新 TCP 连接轮换 Cloudflare 出口的任务。
- 希望不依赖付费云函数，又需要比单台 VPS 更易扩展的 TCP 代理入口。

不适合：需要固定住宅/ISP 高信誉出口、UDP/QUIC、SYN 扫描、ICMP、内网穿透或按数据包选择出口的场景。Cloudflare Workers 的出口是 Cloudflare 的 IP 段，目标侧看到的是 Cloudflare 而非你的服务器。

## 架构与原理

```text
客户端 --HTTP CONNECT / SOCKS5--> 入口服务器 --WSS 协议 2--> Cloudflare Worker --TCP--> 目标
```

入口完成认证、目标校验、并发与配额检查后，通过 `X-Tunnel-Token`、`X-Tunnel-Target`、`X-Tunnel-Protocol: 2` 建立 WSS。Worker 校验令牌并连接目标，返回 `{"ok":true}` 或目标错误；只有收到成功确认后，入口才向客户端报告 CONNECT/SOCKS5 成功。之后只传输原始二进制字节，单方向 EOF 使用文本控制消息保留 TCP 半关闭。

### 为什么一条连接不能中途换 IP

已建立的 TCP 连接必须保持同一出口，避免重放已发送的应用字节、破坏登录态或让目标观察到连接中途换源。轮换单位是**新 TCP 连接**，不是网页刷新或单个 HTTP 请求。同一连接存活期间始终使用最初选中的 Worker。

### 为什么先建立 WSS，再连接目标

Cloudflare 可能在 WebSocket 升级前用普通 HTTP 响应报告错误。先完成认证 WSS，再在隧道内返回目标建连结果，可以把“平台/节点故障”和“目标不可达”分开统计，避免一个坏目标影响其他网站。

### 节点调度与失败处理

1. **认证与范围校验**：校验入口账号，读取目标域名或 IP、端口，检查允许/拒绝规则。私网、回环、保留地址和 25 端口在本地拒绝。
2. **取得资源**：检查并发槽位、月预算、Cloudflare 每日配额、节点停用/冷却及目标退避状态。
3. **选择节点**：`quota_aware` 优先选择剩余额度更多的 Cloudflare 账号，并用轮询顺序打破平局；`round_robin` 在每个符合条件的新连接间轮换。
4. **确认目标可达**：建立 WSS、通过节点令牌认证，再等待 Worker 的目标 TCP 建连结果。
5. **固定转发**：二进制帧携带原始 TCP 字节，支持单向 EOF；不解密 HTTPS，不重新执行已经发送的应用请求。
6. **结束与结算**：对关闭、超时、限额或错误记录结果，更新本地配额与节点状态，释放 socket、队列槽位。

建连阶段每次最多尝试两个节点。Worker 故障会影响节点健康；目标 DNS/TCP 失败按目标及配额组退避。不同 Cloudflare 账号的目标限制互不影响；同一账号的 Worker 共享该账号的故障范围。

### 三种凭据分别在哪里使用

| 凭据 | 使用位置 | 是否交给客户端 / 页面 |
| --- | --- | --- |
| 代理账号与密码 | 电脑 → 入口；浏览器 → 管理面板 | 客户端需要；页面与代理共用账号 |
| 节点令牌 | 入口 → Worker 隧道 | 仅入口私有配置和 Worker Secret；保存后页面不回显 |
| 后台 API 管理 Key | 脚本 / 自动化 → 管理接口 | 独立于登录密码；页面可查看、复制、重设 |
| Cloudflare API Token | 部署工具 → Cloudflare 管理 API | 不写入客户端，不交给入口代理进程 |

Cloudflare API Token 不能当节点令牌使用。节点地址必须是已经部署了本项目协议的 `wss://…/tunnel`，不是随便一个 Worker HTTP URL。

## 当前默认限制

| 项目 | 默认值 / 行为 |
|---|---|
| HTTP / CONNECT | `10800`，必须账号认证 |
| SOCKS5 | `10801`，必须用户名/密码认证 |
| 监控 | `127.0.0.1:8081`，仅本机 |
| 同时建连或活跃隧道 | 32，可配置 1–64；突发最多排队 5 秒 |
| 单连接最长时长 | 7200 秒（2 小时） |
| 空闲关闭 | 120 秒（2 分钟） |
| 单连接累计流量 | 上下行合计 128 MiB |
| 数据分片与节奏 | 16 KiB，写入间隔 150ms |
| 新连接故障切换 | 每次建连最多 2 个节点；成功后不迁移连接 |
| 节点冷却 | 节点故障连续 3 次，冷却 30 秒 |
| 失败目标退避 | 同一未知目标仅一次探测；目标失败按地址退避 30 秒至 10 分钟 |
| Cloudflare 每日额度 | 本地默认 90,000 次/账号/UTC 日；官方免费为 100,000 次/账号/日 |
| 私网 / 回环 / 25 端口 | 拒绝；应在电脑上配置 Direct |
| UDP | 不支持 SOCKS5 UDP ASSOCIATE；不支持 QUIC 等 UDP 流量 |

时长、流量和平台限制仍会断开连接，客户端需要重连；进程自动恢复也不能无损恢复原 TCP 会话。

## 部署与首次配置

整体顺序：**下载构建 → 部署至少一个 Worker → 生成入口配置 → 安装服务 → 登录页面 → 验证客户端**。

### 1. 下载并构建

准备 Go **1.26.5 或更高兼容版本**、Python **3.11+**、Git。入口安装脚本适用于带 systemd 的 Linux amd64 / arm64。可以在开发电脑交叉编译。

```bash
git clone https://github.com/f0raway/cloudproxy.git
cd cloudproxy
bash ops/build.sh          # amd64
# ARM64 入口改为：bash ops/build.sh arm64
```

### 2. 部署 Cloudflare Worker

1. 登录 Cloudflare，在 **My Profile → API Tokens** 创建自定义 API Token，给目标账号 **Account → Workers Scripts → Edit** 权限；不要使用 Global API Key。workers.dev 部署不需要修改 DNS 的权限。
2. 进入 **Workers & Pages** 的账号信息复制 **Account ID**，它不是 API Token 的 ID。
3. 在可信部署机器创建仓库外的私有文件：

```bash
install -d -m 700 "$HOME/.config/cloudproxy"
install -m 600 config/cloudflare.toml.example "$HOME/.config/cloudproxy/cloudflare.toml"
# 使用你熟悉的编辑器填写 account_id、api_token、worker_name；不要提交真实文件。
```

4. 先检查打包，再部署：

```bash
python3 deploy/cloudflare.py --dry-run
python3 deploy/cloudflare.py \
  --credentials "$HOME/.config/cloudproxy/cloudflare.toml" --no-register
```

凭据文件旁会生成两个私有文件：`cloudflare-node-token` 保存节点令牌；`cloudflare-node.json` 保存 `url`、`token`、`provider`、`quota_group`。权限均为 600。**下一步配置向导中填写的是这里的节点 URL 和 token，不能填管理 API Token。**

若入口网络无法访问 workers.dev，可在 Cloudflare 给该 Worker 绑定已有域名的独立子域名，再设置 `custom_domain = "proxy.example.com"`。部署器会核对现有绑定，不代替创建绑定。

**多账号**：对第二个 Cloudflare 账号重复以上步骤，使用不同的 `worker_name` 和独立凭据文件。部署器会为每个账号写入 `quota_group = "cf-<account_id>"`；同一账号的多个 Worker 必须使用同一个组名，不同账号不能共用组名。

### 3. 生成入口私有配置

```bash
python3 ops/configure.py --output config/agent.json
```

依次输入：Worker WSS 地址、节点令牌、入口账号、入口密码、Cloudflare 账号配额组、月度本地费用保护上限。向导不创建云资源、不访问节点，不覆盖已有文件；密码和令牌不回显，输出权限 600。

### 4. 安装到 Linux 入口服务器

```bash
./dist/scf-tunnel-linux-amd64 -check -config config/agent.json
sudo bash ops/install.sh dist/scf-tunnel-linux-amd64 config/agent.json
sudo systemctl status scf-tunnel-proxy --no-pager
```

`-check` 只读检查有效配置，不发云请求，也不证明目标可达。安装器创建低权限服务用户、开机自启和本地健康检查，默认把配置安装到 `/etc/scf-tunnel-proxy/agent.json`。默认开放监听 HTTP `10800`、SOCKS5 `10801`；防火墙不会被脚本修改，请只允许可信内网、VPN 或指定来源访问。

### 5. 打开管理页面

默认面板仅监听服务器的 `127.0.0.1:8081`。在自己的电脑执行：

```bash
ssh -N -L 18081:127.0.0.1:8081 your-user@your-server
```

访问 `http://127.0.0.1:18081`，使用向导设置的**代理账号密码**登录。`your-user` 是服务器 SSH 用户，与代理账号无关。已有历史部署先参考[现有部署迁移](docs/EXISTING_DEPLOYMENT.md)。

登录后可在 **设置 → 账户与调度** 查看或重设**后台 API 管理 Key**。它独立于登录密码，用于 `Authorization: Bearer …` 调用管理接口；重设后旧 Key 立即失效。

### 6. 完成第一次验收

先按[使用方法](#使用方法)配置 curl 或 Proxifier，再在“连接记录”确认出现自己的来源和目标、TCP 建连成功、上下行数据。访问 HTTPS 成功时应验证目标网站真实证书；随后测试一个不可达目标，确认原始错误可见且其他目标仍可用。只有进程运行或节点“可尝试”，还不能视作转发验证通过。

## 使用方法

从 `/etc/scf-tunnel-proxy/agent.json` 读取 `user`、`password`。**代理密码和 Cloudflare API Token 是两套不同的凭据。**

```bash
read -r -p 'Proxy username: ' PROXY_USER
read -r -s -p 'Proxy password: ' PROXY_PASSWORD
printf '\n'

curl --noproxy '' --proxy-user "$PROXY_USER:$PROXY_PASSWORD" \
  -x http://203.0.113.10:10800 https://myip.ipip.net

curl --noproxy '' --proxy-user "$PROXY_USER:$PROXY_PASSWORD" \
  -x socks5h://203.0.113.10:10801 https://myip.ipip.net
```

测试完成后运行 `unset PROXY_USER PROXY_PASSWORD`。`SOCKS5h` 将域名交给 Worker 解析；HTTPS 应看到目标网站真实证书。

### Proxifier

- Address：入口服务器 IP；Port：`10801`；Protocol：`SOCKS Version 5`。
- 启用 `Authentication`，填写代理账号密码，然后运行 `Check`。
- 若使用 `10800`，协议应选 **HTTPS（CONNECT）**。
- 添加“内网直连”规则：`192.168.0.0/16; 10.0.0.0/8; 172.16.0.0/12`，Action：`Direct`。

Cloudflare 无法替电脑访问电脑所在的内网，私网目标显示不可达不等于代理服务离线。

### 轮换与粘性

- `round_robin`：每个新 TCP 连接轮换节点，适合批量扫描。
- `quota_aware`：优先选择剩余额度更多的账号，适合登录态、长流程或需要减少账号切换的脚本。

同一 TCP 连接不会中途换出口；浏览器或 HTTP 客户端复用 keep-alive 时，多个请求可能共享一个出口。需要每个请求不同出口时，应让客户端不要复用连接。

## 页面配置逐项说明

打开左侧 **设置**，按分组编辑，完成后点击保存。配置在服务端整体校验后写入私有覆盖文件；失败时保留原配置。切换工作区保留未保存的编辑，离开页面会提示。

| 分组 / 配置 | 如何填写 | 生效与注意事项 |
| --- | --- | --- |
| 账户与调度 · 用户名、密码 | 设置自己的代理管理账号；密码至少 8 字节 | 保存后客户端同步更新认证；密码留空保留，页面不回显 |
| 后台 API 管理 Key | 点击“查看”读取，或“生成 / 重设” | 独立于登录密码；重设后旧 Key 立即失效 |
| 每月费用保护上限 | 人民币金额，本地估算 | Cloudflare 节点单价为 0；该上限主要用于兼容旧账本与本地保护 |
| 新连接出口选择 | 粘性优先或每个新连接轮换 | 仅影响新连接；轮换仍受节点健康与额度约束 |
| Cloudflare 每日限额 | 默认 90,000；0 表示停止新建 Cloudflare 连接 | 本入口按 UTC 换日、失败尝试也计数；不是账号剩余额度 |
| 上游配置 · 节点名称、地址 | 使用部署器输出的 `wss://主机/tunnel` | 名称便于辨认；只填 URL 不能部署 Worker |
| 节点令牌 | 填部署时生成的节点 token | 已保存的同 URL 节点留空保留；新增 URL 应明确填令牌 |
| 配额组 | 同一 Cloudflare 账号所有 Worker 用同组 | 不同账号用不同组；多入口仍需自行分摊账号额度 |
| 目标范围 | 域名、通配子域名、IP/CIDR；端口单独填写 | 拒绝优先；允许留空表示不额外缩小公网范围 |
| 日志与网络 | 连接日志开关、单文件大小、备份数量、上游地址族 | IPv4/IPv6 选择影响入口连接 Worker；不改变目标规则 |

目标范围示例：允许 `example.com` 与 `*.example.com`，拒绝 `admin.example.com`，端口只允许 `80` 和 `443`。`*.example.com` 不包含根域名；不要填 URL 路径。IP/CIDR 规则只匹配客户端直接提交的 IP，不在入口提前解析域名。私网与 Fake-IP 始终拒绝。

并发上限 `max_connections`（默认 32，可设 1–64）、入口监听地址和账本路径不在页面编辑；修改后需重启服务。页面覆盖优先于基础配置的对应可编辑字段。详细字段与接口见 [设置说明](docs/SETTINGS.md)。

## 费用保护与配额

Cloudflare Workers Free 在本地全部按零单价处理，因此本地费用账本主要用于兼容旧部署和记录估算；真正需要保护的是**每个账号的每日请求额度**。

- 本地默认 `cloudflare_daily_limit=90000`，按 UTC 换日，失败尝试也计数。
- 同一 `quota_group` 的 Worker 共享一份本地计数；不同账号分别计数。
- 本地计数只覆盖本入口发起的尝试，不包含直接访问 Worker 或其他入口的请求，因此不能代表账号真实剩余额度。
- 达到本地额度后，该账号的新连接会被拒绝，其他账号仍可继续。已有连接不受影响。
- 不要通过删除 `provider-daily-usage.json` 恢复额度；删除本地文件不会恢复 Cloudflare 账号的真实额度。

官方额度：[Workers 价格](https://developers.cloudflare.com/workers/platform/pricing/) · [限制](https://developers.cloudflare.com/workers/platform/limits/)

## 监控、日志与排查

```bash
curl --user YOUR_PROXY_USER -s http://127.0.0.1:8081/api/stats
sudo tail -100 /var/lib/scf-tunnel-proxy/service.log
sudo systemctl status scf-tunnel-proxy --no-pager
```

监控页每 2 秒更新；费用区分本地运行估算与待用预留，配额区域显示每个 Cloudflare 配额组的本地今日尝试次数。

连接明细包括：

- **来源 → 目标**：来源 IP/端口、目标域名或 IP/端口、协议与所选节点。
- **逐条状态**：握手/认证、等待、连接中、TCP 已连接、已结束、失败。
- **错误 / 响应**：直接显示脱敏原始错误；HTTP 响应码另行展示。
- **筛选与排查**：搜索、协议与状态筛选、暂停刷新；接口中断时明确标记旧数据。
- **历史记录**：内存保留最近 1,000 条结束记录，活跃记录单独保留；开启本地连接日志后可从保留文件恢复。

页面及接口均使用**现有代理账号和密码**进行 HTTP Basic 登录。默认只监听回环地址，推荐通过 SSH 隧道访问。

**已连接表示目标 TCP 建连成功，不保证 TLS 或网站业务成功**；HTTP 4xx/5xx 不冒充代理网络失败。服务器无法读取客户端的进程名；来源经过 NAT 后可能相同。[错误码与排查](docs/TROUBLESHOOTING.md)

## 长期运行与升级

安装器提供开机自启、进程异常恢复、本地健康检查以及有上限的日志。健康检查不调用云隧道；上游暂时不可达不会单凭这一点触发反复重启。它仍是单入口服务，不能提供无中断升级、跨机器会话迁移或可用性 SLA。

升级前备份基础配置、`settings.json`、`usage.json`、`provider-daily-usage.json`、旧程序及节点令牌。升级重启会断开已有连接，客户端需要重连；配额文件必须保留。

| 现象 | 先看哪里 | 常见解释 |
| --- | --- | --- |
| 面板能打开，代理不通 | 连接记录的最终错误与节点状态 | 面板只证明入口运行，不证明 Worker 或目标可达 |
| Proxifier 认证失败 | 10801 条目的认证设置 | 需要启用用户名/密码；使用代理账号而非 SSH 账号 |
| `198.18.x.x` 被拒绝 | 客户端 DNS / Clash Fake-IP 模式 | Worker 没有客户端的映射表；改为代理侧解析域名 |
| 25 端口被拒绝 | 目标端口 | Cloudflare TCP 接口不允许 SMTP 25 端口 |
| workers.dev DNS/TLS 失败 | 入口服务器到 Worker 的网络 | 检查 DNS 与路径，必要时绑定自有域名 |
| TCP 已连接但网站仍报错 | 客户端 TLS/HTTP 结果 | 建连成功不是业务成功；HTTPS 正文对代理不可见 |
| 日配额不足 | 配额组、节点状态、Cloudflare 账号 | 保留账本；本地删除文件不会恢复账号额度 |

详见 [错误排查](docs/TROUBLESHOOTING.md)、[成本与配额](docs/COSTS.md)、[日志保留](docs/LOGGING.md)。

## 开发与验证

```bash
go test -race -timeout 90s ./...
go vet ./...
python3 -m unittest discover -s deploy -p 'test_*.py' -v
python3 -m unittest discover -s ops -p 'test_*.py' -v
node --test workers/cloudflare/bridge.test.mjs tests/*.test.cjs
python3 deploy/cloudflare.py --dry-run
bash -n ops/build.sh ops/install.sh
```

Go 测试覆盖 TLS 证书透传与连接复用、SOCKS5 认证、二进制流与半关闭、目标错误分类、私网与 25 端口拒绝、失败目标退避、多账号配额隔离、账本持久化与正常停止结算。Python 测试覆盖 Worker 打包格式/Secret 绑定、私有文件权限、配置生成与多账号配额组。前端测试覆盖配置加载、节点编辑、管理 Key 查看/复制/重设与安全渲染。

`node.go` 是协议 2 的 Go 参考实现和测试夹具，便于离线验证 Worker 契约；生产路径只部署 Cloudflare Worker。

## 文件结构

```text
agent.go             入口代理、认证、节点调度、故障分类与退出结算
providers.go         Cloudflare-only 配额组模型与每日额度账本
stream.go            字节流封装、分片、半关闭和时长/流量限制
monitor.go           有界连接记录、认证监控接口
settings.go / settings.js  私密配置覆盖、管理 Key 与页面
target_policy.go     非公网拦截、单次探测和指数退避
dashboard.html       内嵌控制台结构
dashboard.js / .css   运行概览、连接明细与样式
config.go            实际配置的只读校验
meter.go             兼容旧部署的小额滚动预留与本地估算
node.go              协议 2 参考节点（测试 / 自建验证）
workers/cloudflare/  Worker 入口与隧道实现
deploy/cloudflare.py Worker 部署工具
ops/                 构建、systemd 安装、本地健康检查
docs/                机制、运维、排查与旧部署迁移说明
```

## 安全边界与依赖

入口 HTTP Basic / SOCKS5 用户名密码本身不加密，应使用可信内网或 VPN。HTTPS 内容仍由客户端与网站 TLS 保护；普通 HTTP 的明文内容不具备这种保护。入口与 Worker 通过正常校验服务证书的 WSS 连接。

Worker 使用应用层随机令牌认证；未授权请求仍可能触发 Cloudflare 请求计数。不要公布节点 URL 和令牌。代码不抓取或保存 HTTPS 正文；错误日志会包含目标主机/端口等连接元数据。

依赖为 Gorilla WebSocket、go-socks5 和 Go x/net，相关许可证见 [THIRD_PARTY_NOTICES](THIRD_PARTY_NOTICES.md)。仓库暂未选择原创代码的开源许可证。

## 官方参考

- [Cloudflare Workers 价格](https://developers.cloudflare.com/workers/platform/pricing/)
- [Workers 限制](https://developers.cloudflare.com/workers/platform/limits/)
- [TCP sockets API](https://developers.cloudflare.com/workers/runtime-apis/tcp-sockets/)
