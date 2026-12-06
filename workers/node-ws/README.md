# 通用 Node.js 原生 WebSocket/TCP 节点（实验适配）

该实现用于支持完整 Node.js 运行时的云产品，例如阿里云 ESA 云函数、火山引擎 veFaaS。它不是 V8 纯边缘函数的实现，也不能把 HTTP `fetch` 变成通用 TCP 代理。

## 本地验证

```bash
npm ci
npm test
PORT=9000 npm start
```

`GET /health` 只返回本地运行状态。`/tunnel` 使用协议 2，要求 `X-Tunnel-Token` 和 `X-Tunnel-Target`，成功先返回 `{"ok":true}`，随后用二进制 WebSocket 帧转发 TCP；文本 `EOF` 表示半关闭。

- 环境变量：`CLOUD_PROXY_TOKEN`（也兼容 `CLOUDPROXY_NODE_TOKEN`）、`PORT`；veFaaS 也可使用平台注入的 `_FAAS_RUNTIME_PORT`。
- 拒绝私网、回环、保留、Fake-IP、组播及文档地址。
- 单次连接默认最长 7200 秒、空闲 120 秒、上下行合计 128 MiB；平台自身更短的限制优先。
- 同一 WebSocket 固定使用同一条目标 socket，不重放应用数据，不迁移连接。
- 依赖锁定 `ws` 与 `ipaddr.js`，提交前运行 `npm audit` 和测试。

## 优雅接入方式

| 平台 | 使用方式 | 必须验证的边界 |
| --- | --- | --- |
| 阿里 ESA | 当前 CLI 与官方 Node/Express 指南会把这些入口打包为 V8 边缘函数，不能据此部署本适配器；Region 计算需另找明确入口 | Region 计算是否支持原始 TCP 与 WebSocket upgrade、300 秒上限、实际套餐费用 |
| 火山 veFaaS | 选择 `native-node20/v1`，使用 `./run.sh`，监听 `_FAAS_RUNTIME_PORT`；配置 API 网关与函数变量 | 网关 WebSocket 支持、冷启动、公网出流量、API 网关费用。火山纯边缘函数不适用 |

不要把纯边缘函数每日调用额度误算为云函数或 veFaaS 的免费代理额度。费用模型由实际套餐决定，在 cloudproxy 设置中填写真实费率；免费才明确填 0。

## 验收与额度

真实 HTTPS/SOCKS5 验证会消耗调用次数，不能作为高频健康检查。默认只做两次小流量验收；并发验证必须显式选择，超时和非法目标使用本地模拟。部署成功、本地编译或 WebSocket 握手都不能单独证明 TCP 业务可用。

相关官方文档：

- [ESA 原生 Node.js 服务](https://help.aliyun.com/zh/edge-security-acceleration/esa/user-guide/node)
- [ESA 云函数](https://help.aliyun.com/zh/edge-security-acceleration/esa/user-guide/cloud-function)
- [veFaaS 静态站点与 CLI 部署](https://www.volcengine.com/docs/6662/760348)
- [veFaaS 按量计费](https://docs.volcengine.com/docs/vefaas/pay-as-you-go-27?lang=zh)

2026-12-06 状态：本地协议与默认 TCP 连接路径已通过测试；veFaaS Native Node.js 函数已通过真实 `/health` 调用，云端实例内固定目标 TLS/TCP 探测也已通过，但公网 WebSocket 和完整代理尚未验收。ESA 的 CLI 与本地上传 Node 入口均未进入 Region 计算。尚未宣称任一云端平台已经通过真实代理验收。
