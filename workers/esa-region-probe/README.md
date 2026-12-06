# ESA Region 计算最小探针

该 Next.js 应用只用于确认 ESA Region 计算是否具备真实 Node.js 出站 TCP/TLS 能力，不是通用代理，也不会加入代理池。

- `GET /api/health`：返回 Node.js 运行时版本。
- `GET /api/tcp`：仅连接固定的 `example.com:443`，强制校验 TLS 证书并读取一行 HTTP 响应。
- 不接受目标地址参数，不转发用户数据，不包含任何凭据。

`esa.jsonc` 不配置边缘函数 `entry`，使用 `npm ci` 和 `npm run build`。部署成功或健康响应均不能单独证明 TCP 可用；只有 `/api/tcp` 的真实证书校验和 HTTP 响应才能作为出站证据。WebSocket 网关兼容性仍需另行验证。
