# 上游协议与 Cloudflare-only 约束

cloudproxy 提供统一的 HTTP CONNECT、HTTP 和 SOCKS5 入口。**生产上游只有 Cloudflare Workers**；这不是“任意兼容平台”的代理池。入口只接受实现了协议 2 的 `wss://主机/tunnel`，普通 HTTP 函数地址不能只填 URL 就变成 TCP 代理。

## 为什么只保留 Cloudflare

- 维护一套协议、一个部署器、一个额度模型，避免不同云平台的 TCP 能力差异渗入调度和故障分类。
- Cloudflare Workers Free 提供明确的账号级请求额度；多个账号可以用 `quota_group` 隔离额度。
- 免费额度带来的是 Cloudflare ASN 出口，而不是住宅/ISP 高信誉 IP。需要固定或高信誉出口时，应使用自有住宅/ISP 节点，而不是在本项目里再接入第二家免费云。

## 上游必须具备的能力

入口的协议 2 契约如下，Cloudflare Worker 和 `node.go` 参考实现都遵守它：

1. 提供有效证书保护的 `wss://主机/tunnel`，允许升级为 WebSocket。
2. 校验 `X-Tunnel-Token`，读取 `X-Tunnel-Target: host:port` 和 `X-Tunnel-Protocol: 2`。
3. 能自行解析目标域名、拒绝非公网地址和 25 端口，然后建立出站 TCP。不能只支持 HTTP fetch。
4. 升级后先发送 JSON 文本确认：成功 `{"ok":true}`；目标失败 `{"ok":false,"error":"target","detail":"原始错误"}`；平台明确不支持目标时用 `error:"unsupported"`。
5. 确认成功后通过二进制 WebSocket 帧转发 TCP 字节，支持文本 `EOF` 的单向半关闭；不要把业务数据转成 JSON 或 Base64。
6. 关闭连接时释放目标 socket；对令牌、消息大小、连接时长、空闲和流量设置边界。

完整流程及帧限制见 [架构与协议](ARCHITECTURE.md)。

## 配置字段

以下仅为字段说明。请在私有配置或控制台填写真实值，不提交到仓库。

```json
{
  "provider": "cloudflare",
  "region": "cf-account-a",
  "url": "wss://worker.example.workers.dev/tunnel",
  "token": "REPLACE_WITH_NODE_TOKEN",
  "quota_group": "cf-account-a"
}
```

- `provider` 必须是 `cloudflare`。旧配置中的 `tencent`、`edgeone`、`esa`、`volcengine` 或 `custom` 会被拒绝，升级时需要删除或替换这些节点。
- `quota_group` 标识 Cloudflare 账号。同一账号的多个 Worker 使用同一组名；不同账号使用不同组名。留空时使用默认组 `cloudflare`。
- 每个节点可以使用独立令牌；全部节点都有独立令牌时，无需顶层共享 `token`。旧共享令牌仍作为空节点令牌的回退。
- `rates` 字段仅为旧配置兼容而保留。Cloudflare 节点按零单价处理，不再使用三项付费单价。

## 多账号行为

- 每日额度按 `quota_group` 分别持久化到 `provider-daily-usage.json`。
- `quota_aware` 优先选择本地剩余额度更多的组；`round_robin` 在新连接间轮换。
- 同一账号的 Worker 共享目标故障范围；一个账号被目标限制不会停用其他账号。
- 本入口只统计自己发起的尝试。其他入口、直接访问 Worker 或账号内其他 Worker 的请求不在本地计数内。

## 上线验收

- 用 `-check` 检查配置，确认账户、地址、端口与节点令牌正确。
- 使用真实客户端分别验证 HTTP、HTTPS CONNECT、SOCKS5，以及目标域名解析。
- HTTPS 应看到目标站点的真实证书，无需安装本系统 CA。
- 测试一个不可达目标，确认错误可见且其他目标仍能工作。
- 配置两个不同 Cloudflare 账号的 Worker，临时停用其中一个，确认新连接可选择另一个；已有连接不会迁移。
- 验证每日配额和目标范围后再放量。本地零单价不等于 Cloudflare 账号可能存在其他计费资源。
