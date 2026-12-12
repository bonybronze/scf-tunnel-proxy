# socks5auth

独立的**认证 SOCKS5** 节点采集器。它消费
[`fofa-cidr-collector`](https://github.com/f0raway/fofa-cidr-collector) 产出的
CSV，喷洒一份很短的凭据列表，用 CONNECT + TLS 验证节点确实可用，然后发布
`auth-feed.json` 供 cloudproxy 之类的下游消费。

本目录是一个独立的 Go module，**不 import 任何 cloudproxy 代码**，也不读写
cloudproxy 的配置或池状态。后续若要合并，只需修改引用即可。

---

## 流水线

```text
fofa-cidr-collector（按 CIDR 二分突破 1w 上限）
        │  parts/*.csv（原子写入）
        ▼
socks5auth -watch（本工具）
        │  只保留 0x02 认证 → 短字典喷洒 → canary TLS
        ▼
auth-feed.json（0600）
        ▼
cloudproxy（后期：外部 feed 源 + 带凭据拨号）
```

`-watch` 会持续扫描 `parts/`，边采集边探测；collector 跑完后仍会按
`-recheck-after` 定期复检已发布节点，避免 feed 长期保留失效节点。

---

## 为什么不是用户名/密码笛卡尔积

弱口令节点不是“用户名和密码独立随机组合”，而是**少数几组固定默认凭据被
批量部署**。所以喷洒列表是一个**有序的 `(user, pass)` 序列**，每个节点最多
尝试 `-max-creds` 条，首个成功即停止。字典越长，失败节点的连接成本线性增长。

内置 6 组：

```text
admin:admin
admin:123456
root:root
user:user
test:test
guest:guest
```

建议先拿几百个认证节点校准一次（见下文“凭据校准”），再把命中率最高的 6 组
固定下来。

---

## 快速开始

```bash
cd socks5auth
go build -o socks5auth .

# 一次性：读取某个 collector 运行目录
./socks5auth \
  -input ../cidr_results/20261212_030000_000000 \
  -output auth-feed.json

# 常驻：边采集边探测
./socks5auth -watch \
  -input ../cidr_results \
  -output state/auth-feed.json \
  -results state/results.ndjson
```

`-input` 可以是：

| 形式 | 行为 |
| --- | --- |
| `.../<run>/fofa_merged.csv` | 直接读合并文件 |
| `.../<run>/` | 优先 `fofa_merged.csv`，否则 `parts/*.csv` |
| 多个 run 的父目录 + `-watch` | 扫描 `<dir>/*/parts/*.csv` |

---

## 全自动运行

`run-pipeline.sh` 同时拉起 collector 和探测器：

```bash
export COLLECTOR_DIR=~/src/fofa-cidr-collector
export STATE_DIR=~/socks5-state
./run-pipeline.sh -concurrency 400 -rate 400
```

脚本行为：

1. 后台循环运行 collector；失败后等 `COLLECTOR_INTERVAL` 再试。
2. 前台运行 `socks5auth -watch`，持续发布 `$STATE_DIR/auth-feed.json`。
3. `Ctrl-C` 同时结束两者；collector 的断点在它自己的 `state.json` 里。

可用环境变量：`COLLECTOR_DIR`（必填）、`FOFA_QUERY`、`RUNS_DIR`、
`STATE_DIR`、`COLLECTOR_INTERVAL`、`CONCURRENCY`、`RATE`、`CANARY`。

systemd 单元示例见 `deploy/socks5auth.service`。collector 与探测器的运行目录
必须是可写且仅服务账号可见（`0700`）。

### 部署到服务器

```bash
sudo useradd --system --home /var/lib/socks5auth --shell /usr/sbin/nologin socks5auth
sudo install -d -o socks5auth -g socks5auth -m 0700 /opt/socks5auth
sudo install -m 0755 socks5auth /opt/socks5auth/socks5auth
sudo install -m 0644 deploy/socks5auth.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now socks5auth
```

collector 作为独立的服务/定时器运行，并把 `-o` 指向
`/var/lib/socks5auth/cidr_results`；两者必须使用同一个服务账号或同一个可写
目录。`-input` 目录不存在时探测器会直接报错退出，不会空转。

---

## FOFA 查询

collector 通过 `-q` 接收基础查询。**先用小样本确认 banner 文本，再跑全量**，
避免把额度浪费在错误的匹配上：

```text
# 1) 采样：看认证节点在 FOFA 里怎么描述
protocol="socks5"
fields=ip,port,banner,lastupdatetime
```

在样本里找到类似 `Method:Username/Password` 的 banner 之后，可以收紧为：

```text
protocol="socks5" && banner="Method:Username/Password"
```

无论查询多严格，探测阶段都会再次过滤：只提供 `0x02` 方法的服务器会返回
`0xff`，这类无认证节点直接计入 `no_auth`，不会进入字典。

---

## 凭据校准

```bash
# 把候选凭据按“最可能命中”排序写进文件，一行一组
cat > creds.txt <<'EOF'
admin:admin
admin:123456
root:root
user:user
test:test
guest:guest
admin:password
proxy:proxy
EOF

./socks5auth -input <run> -credentials creds.txt -max-creds 12
```

观察结果里的命中分布，然后保留命中率最高的 6 组作为线上列表
（`-max-creds 6`）。没有冒号的行按“用户名 + 空密码”处理；空行和 `#` 注释忽略。

---

## 探测语义

对每个 `ip:port`：

```text
连接 #1
  greeting: 05 01 02          # 只提供用户名/密码认证
  服务端 05 02                # 支持认证
    → RFC1929(cred[0])
        失败 → 关闭连接，换 cred[1]
        成功 → 同一条连接继续
              → CONNECT canary
              → TLS 握手 + 证书校验
                  成功 → verified，停止
                  失败 → canary_fail，停止
  服务端 0xff                 # 无认证节点
    → no_auth，停止（不进入字典）
```

要点：

- **认证失败必须重连**：SOCKS5 认证失败后服务端通常会关闭连接。
- **认证成功不重连**：直接在同一条连接上做 canary，省一次握手。
- **canary 必须是 TLS 证书校验**：只做 CONNECT 无法区分“能连上”和“真的能用”。
- **accept-any 检测**：认证成功的节点会再用“同一用户名 + 随机密码”连一次；如果
  也成功，标记 `auth_any`，默认**不**进入 feed。这类节点不校验密码，不是弱口令
  节点。用同一用户名而不是随机用户名，可以同时识别“不校验密码”的部署。
- 每个节点连接数上限 = 命中位置 +（1 次 accept-any 检测，仅成功时）。

超时默认：连接 3s、认证 2s、canary 5s。

---

## 限速与容量

瓶颈不是并发，而是**新建连接速率**。单源 IP 受临时端口和 TIME_WAIT 限制：

```text
约 28000 个临时端口 / 60s ≈ 450 条新连接/秒
```

默认 `-rate 400`、`-concurrency 400`。提高并发不会突破这个上限，只会增加
超时和端口压力。数量级参考：

| 候选数 | 最坏连接数（6 组） | 400 条/秒 |
| ---: | ---: | ---: |
| 10 万 | 60 万 | 约 25 分钟 |
| 50 万 | 300 万 | 约 2 小时 |
| 100 万 | 600 万 | 约 4 小时 |

要压到更短时间需要多出口 IP / 多机分片，而不是继续加并发。

---

## feed 格式

`auth-feed.json` 原子替换（临时文件 + `rename`），权限 `0600`：

```json
{
  "version": 1,
  "generated_at": "2026-12-12T12:00:00Z",
  "query": "protocol=\"socks5\"",
  "stats": {
    "candidates": 100000,
    "skipped": 4200,
    "verified": 3100,
    "no_auth": 38000,
    "auth_fail": 51000,
    "canary_fail": 6000,
    "auth_any": 120,
    "errors": 1780
  },
  "nodes": [
    {
      "host": "1.2.3.4",
      "port": 1080,
      "auth_mode": "userpass",
      "username": "admin",
      "password": "admin",
      "country": "US",
      "latency_ms": 180,
      "verified_at": "2026-12-12T11:58:31Z",
      "canary": "www.cloudflare.com:443"
    }
  ]
}
```

- `stats.verified` 等于 `len(nodes)`；其余计数是本次进程内的结果分布。
- 节点按 `latency_ms` 升序排列。
- `verified_at` 是**上次验证时间**，不是“当前仍然可用”的保证；下游应自行
  做健康检查或按时间老化。
- `auth_mode` 目前只有 `userpass`；加 `-keep-auth-any` 时才会出现 `auth_any`。
- 需要增量消费时传 `-feed-ndjson <path>` 打开逐条事件流（默认关闭，避免文件
  无限增长）。

---

## 状态、增量与复检

`-results results.ndjson` 是恢复用的追加日志，也是唯一的状态来源：

- 启动时加载每个节点**最新**的一条结果，用于：
  - 重新发布上次已验证的节点（避免重启后 feed 短暂清空）；
  - 跳过 `-recheck-after` 内已验证的节点；
  - 跳过 `-retry-failed-after` 内失败的节点。
- 超过 `-results-max-bytes`（默认 512 MiB）时，启动阶段压缩为“每节点一行”，
  避免常驻进程把日志写爆。
- `-watch` 模式会对已发布节点按 `-recheck-after`（默认 24h）重新排队复检；
  复检失败会立即从 feed 移除。`-recheck-after 0` 表示每次都复检，此时复检
  扫描退化为 1 小时。

删除 `results.ndjson` 等于放弃增量缓存，下一轮会重新探测全部候选。

---

## 与 cloudproxy 的对接（后期）

本工具只负责“发现 + 验证 + 发布”。要让节点真正进入 cloudproxy 池子，
cloudproxy 侧需要两个独立改动（**本仓库当前未实现**）：

1. **外部 feed 源**：从文件或 HTTP 读取上述 JSON，保留原有 FOFA 发现路径。
2. **带凭据拨号**：`upstreamProxy` 增加 `username/password`，握手改为
   `05 02 00 02`（或已知时 `05 01 02`），并按 RFC1929 发送凭据。

建议的 cloudproxy 侧策略：

- 只接受 `auth_mode == "userpass"`，`auth_any` 默认拒绝；
- 入池前再做一次自己的健康检查，不要相信 feed 的时间戳；
- 失败节点进入冷却，不要因为 feed 里再次出现就立刻重试；
- 凭据必须进入现有的日志脱敏路径，不能出现在 UI 或连接日志里；
- 同一 `/24` 或 ASN 设置占比上限，避免单网段刷满池子。

feed 是**只读契约**：本工具不会反向调用 cloudproxy，也不共享状态文件。

---

## 安全

- `auth-feed.json` / `results.ndjson` 含**明文可用凭据**：目录 `0700`、文件
  `0600`，不要提交到 git，不要放进公开备份或日志采集。
- 日志只输出 `host/port/latency` 与计数，不输出用户名密码。
- 只探测公网地址：回环、私网、链路本地、CGNAT、文档网段都会被丢弃。
- 不要提交 collector 的 `config.json`（含 FOFA key）。
- 认证不等于可信：认证节点仍可能是蜜罐、商业代理或流量记录器。`auth_fail` /
  `canary_fail` 只说明这次探测的结果。

---

## 测试

```bash
cd socks5auth
go test -race ./...
go vet ./...
```

测试使用本地假 SOCKS5 服务器和 `httptest` TLS 服务，覆盖：

- 认证成功、逐条喷洒、首中即停；
- 无认证服务器跳过、全部凭据被拒、accept-any 识别；
- canary 失败与多 canary 回退；
- CSV 解析、私网过滤、part 文件发现；
- 凭据文件解析与去重；
- feed 组装、`auth_any` 过滤、原子写入权限；
- 结果日志恢复、压缩、复检排队。

---

## 已知限制

- 不自己查 FOFA，完全依赖 collector 的 CSV。
- 不校验出口 IP 的地理位置或 ASN 归属，`country` 只是 FOFA 的标注。
- 不区分“节点可用”和“节点可信”。
- 单机速率受临时端口限制；百万级候选需要多机分片。
- 常驻模式的内存随候选数增长（去重集合、复检集合）；百万级约数百 MB。
- 没有 UI、没有 HTTP API；只通过文件契约交互。
