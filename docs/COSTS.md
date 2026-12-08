# 配额、成本与本地估算

## 真正需要保护的资源

本项目只使用 Cloudflare Workers Free，节点单价为 0。需要调度和保护的是**每个 Cloudflare 账号的每日请求额度**，而不是按秒/字节计费的预算。

- 官方免费额度为每个账号每天 100,000 次请求（以 Cloudflare 当前条款为准）。
- WebSocket 初始 Upgrade 计一次请求；后续消息不按请求额外计数。
- 本地默认每个配额组 `90,000` 次/UTC 日，留出余量给直接访问、其他入口或账号内其他 Worker。
- `quota_group` 必须与 Cloudflare 账号一一对应。同一账号的多个 Worker 共用额度，不能当成多个池。
- 计数写入 `provider-daily-usage.json`，UTC 换日，失败尝试也计数；重启不会恢复额度。

本地计数只覆盖本入口发起的尝试，**不是账号真实剩余额度**。达到本地额度后，该账号的新连接被拒绝，其他账号仍可继续；已有连接不受影响。删除本地文件不会恢复 Cloudflare 的真实额度。

## 减少无效请求

1. 入口校验主机/端口，并拒绝私网、回环、链路本地、CGNAT、文档与基准测试等非公网 IP，包括 `198.18.0.0/15`，以及 Cloudflare 不支持的 25 端口。拒绝发生在调用 Worker 和占用配额之前。
2. 对同一未知或失败目标（规范化后的 host:port）只允许一个在途探测。并发等待者在探测失败后本地返回；成功后分别建立自己的 TCP 隧道。
3. 目标 DNS/TCP 错误按目标与配额组退避，间隔依次为 30 秒、1/2/4/8/10 分钟。成功恢复后清除失败计数；长时间没有请求也会重置失败级别。Worker 自身的握手等故障仍最多换节点重试一次。
4. 目标状态最多 2,048 项，优先淘汰非在途探测的旧记录。等待初始探测最长 5 秒，取消或服务停止可打断等待。
5. 重复配额/并发/无节点拒绝的磁盘日志每分钟采样并汇总；页面连接记录与计数照常更新。

## 本地费用估算（兼容旧部署）

`meter.go` 仍保留滚动预留和月阈值，原因是旧账本、页面字段和升级兼容。Cloudflare 节点按零单价处理，因此：

- `cost_estimate.estimated_yuan` 通常为 0；它不再是云账单。
- `cost_breakdown.usage_estimated_yuan` 与 `pending_reserve_yuan` 仍可用于观察旧账本或旧付费节点迁移后的估算。
- `legacy_estimated_yuan` / `legacy_fixed_allowance_removed_yuan` 仅为历史审计字段。
- `monthly_limit_yuan` 不再限制 Cloudflare 连接；真正的限制是 `cloudflare_daily_limit` 与配额组。

旧账本同月且尚无 `model_version` 时，仍会执行一次旧算法校正，记录审计字段并设置 `model_version=2`。这是本地估算变化，不是云账单退款。

## 不提供的保证

- 不保证 Cloudflare 免费额度永久不变，也不保证平台不会因 CPU、连接时长或资源限制提前关闭连接。
- 不保证每条连接使用不同出口 IP；Cloudflare 可能让多个连接共享出口。
- 免费 Cloudflare 出口是 Cloudflare ASN，不是住宅/ISP 高信誉 IP。
- 本入口不统计绕过它直接访问 Worker 的请求，也不统计其他入口或账号内其他 Worker 的流量。

调度与配额行为见 [页面配置](SETTINGS.md)，部署与多账号见 [Cloudflare 节点](CLOUDFLARE.md)。
