# 运行机制与协议

## 两种运行模式

同一个静态 Go 可执行程序有两种模式：

- 入口：`scf-tunnel -config /path/agent.json`，处理电脑的 HTTP/CONNECT/SOCKS5 请求。
- 参考节点：`scf-tunnel -node`，读取 `CLOUD_PROXY_TOKEN` 环境变量并监听 `:9000`。

参考节点只用于协议 2 的离线测试或自建验证，不是受支持的生产上游。生产上游只部署 `workers/cloudflare/` 中的 Worker；WSS 的公网 TLS 由 Cloudflare 承接。

## 一次新建连接的状态机

1. 入口完成用户认证；SOCKS5 通过 RFC1929，HTTP 通过 Proxy-Authorization Basic。
2. 已知私网、回环、链路本地及保留/测试网段（含 Fake-IP 常见的 198.18.0.0/15）在入口拒绝；25 端口也拒绝。失败目标退避从 30 秒递增至 10 分钟。同一未知/失败目标仅允许一次在途探测，成功后其他客户端各自建立独立隧道。
3. 申请并发槽位，最多等 5 秒；按 Cloudflare 配额组申请一次本地每日额度。
4. 按 `quota_aware` 或 `round_robin` 选择一个不在冷却中的 Worker，通过 WSS `/tunnel` 发送以下连接元数据：

   ```text
   X-Tunnel-Token: <节点令牌>
   X-Tunnel-Target: <目标域名或IP>:<端口>
   X-Tunnel-Protocol: 2
   ```

5. Worker 校验令牌并升级为 WebSocket，解析目标域名，过滤非公网地址和 25 端口并尝试 TCP 建连。
6. Worker 发送第一条文本消息，成功为 `{"ok":true}`；失败为 `{"ok":false,"error":"target","detail":"..."}`；平台限制为 `error:"unsupported"`。
7. 只有收到成功确认后，入口才向电脑报告 CONNECT/SOCKS5 成功。
8. 此后只传输二进制字节，不解释目标 TLS。正常单方向 EOF 使用文本控制消息 `EOF`，以保留 TCP 半关闭。
9. 所有方向结束或发生错误/限制时关闭隧道，释放槽位并按配额组结算。

## HTTP 与 SOCKS5

### HTTPS / CONNECT

入口收到 `CONNECT host:port` 后建立 Worker 隧道；成功才返回 `200 Connection Established`。之后浏览器和目标网站自行完成 TLS 握手。原始域名、网站证书和应用数据通过隧道，不签发代理证书。

### 普通 HTTP

HTTP Transport 通过同一 Worker 隧道建立到目标的 TCP 连接，转发 HTTP 请求，移除 hop-by-hop 和代理认证头。目标 keep-alive 连接可能被复用，不是每个请求重新选节点。

### SOCKS5

只启用账号密码认证；域名由 Worker 解析。入口本地不把域名提前替换为 IP，避免破坏目标域名语义。支持 TCP CONNECT，不实现 BIND 和 UDP ASSOCIATE。

## 三类失败分别处理

| 类型 | 典型情况 | 行为 |
|---|---|---|
| 目标错误 | DNS 不存在、目标拒绝、目标 TCP 超时 | 不增加节点故障计数；可回退到另一 Cloudflare 配额组，总计最多尝试两个节点，再按目标与配额组退避 |
| 节点 / 通道错误 | WSS 建立失败、确认读取失败、平台异常 | 节点故障计数增加，连续 3 次后冷却 30 秒；成功恢复计数 |
| 本地拒绝 | 私网、25 端口、配额、并发不足、进程停止 | 在本地返回错误，不据此停用节点 |

节点成功会清除其连续故障。已经建立的隧道发生故障时不切换节点、不重放应用写入，以避免重复提交或破坏 TLS/TCP 状态。

## 配额与调度

- 每个 `quota_group` 对应一个 Cloudflare 账号，独立持久化 UTC 日的本地尝试次数。
- `quota_aware` 选择本地剩余额度更多的组，并以轮询顺序打破平局；`round_robin` 在每个新连接间轮换。
- 同一账号的多个 Worker 共享额度与目标故障范围；不同账号互不影响。
- 本地计数只覆盖本入口发起的尝试，不包含直接访问 Worker 或其他入口的请求。

## 流量与会话生命周期

`stream.go` 将 WebSocket 消息包装为 `net.Conn` 风格字节流。单次分片 16KiB，写入间隔至少 150ms。

当前上限为 2 小时、空闲 120 秒、上下行合计 128MiB。Cloudflare 还可能因配额、资源、升级、网络或自身限制提前结束连接。**EOF 后另一方向仍可继续发送**；无后续数据时最终由空闲限制回收。

并发槽位同时计算正在建立和已经建立的隧道。页面上多个站点、DNS over HTTPS、后台应用都可能占用槽位，不应把单次请求测试当作真实浏览器并发验证。

## 本地费用估算

Cloudflare 节点按零单价处理。`meter.go` 仍保留滚动预留和旧账本兼容逻辑，用于显示本地估算，并防止旧部署在升级后意外突破原有预算；它不再代表任何 Cloudflare 计费。

## 不提供的保证

不提供固定可选公网 IP、不保证每条连接使用不同 IP、不提供连接迁移、不提供 UDP、不保证所有外网目标都可达，也不提供跨服务器的高可用。自动重启只恢复代理进程，原会话需要客户端重新建立。
