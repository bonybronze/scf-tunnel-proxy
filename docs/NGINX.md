# 使用 Nginx 保护控制台

Nginx 对外提供第一层 HTTP Basic 认证，通过后才会看到 cloudproxy 原有的登录页。应用自己的控制台账号、SOCKS5 账号、CSRF 和秘密脱敏逻辑保持独立。

> 这层保护只覆盖控制台。SOCKS5 客户端仍直接连接 `10801`，不经过 Nginx。HTTP Basic 本身不加密，只应在可信内网、VPN 或 SSH 隧道中使用；跨不可信网络时应配置 HTTPS。

## 端口关系

```text
浏览器 --HTTP 8081--> Nginx Basic 认证 --HTTP 127.0.0.1:8082--> cloudproxy 登录页 / 会话 / CSRF
SOCKS5 客户端 ------------------------ 10801 -----------------> cloudproxy 认证入口（不经过 Nginx）
```

后端只监听回环地址，外部不能绕过 Nginx 直接访问应用控制台。

## 新安装

以下命令适用于 Debian/Ubuntu，需 root。先安装程序包：

```bash
apt-get update
apt-get install -y nginx apache2-utils
```

创建独立的网关账号。请把 `CONSOLE_PASSWORD` 换成随机密码，不要把密码写进仓库。数据目录使用 setgid，让应用原子创建的新文件继承 `www-data` 组；该组只能进入目录，不能列出或修改目录，其他 0600 私钥仍不可读：

```bash
chown cloudproxy:www-data /var/lib/cloudproxypool
chmod 2710 /var/lib/cloudproxypool
htpasswd -bc /var/lib/cloudproxypool/nginx.htpasswd admin 'CONSOLE_PASSWORD'
chown cloudproxy:www-data /var/lib/cloudproxypool/nginx.htpasswd
chmod 640 /var/lib/cloudproxypool/nginx.htpasswd
ln -s /var/lib/cloudproxypool/nginx.htpasswd /etc/nginx/cloudproxypool.htpasswd
# /etc/nginx/nginx.conf 保持发行版默认：user www-data;
```

修改 cloudproxy 基础配置：

```json
{
  "dashboard_addr": "127.0.0.1:8082"
}
```

校验并重启应用：

```bash
/opt/cloudproxypool/scf-tunnel -check -config /etc/cloudproxypool/tunnel.json
systemctl restart cloudproxypool
curl --user 'APP_USER:APP_PASSWORD' http://127.0.0.1:8082/api/stats
```

安装 Nginx 配置并检查：

```bash
install -m 644 ops/nginx-cloudproxypool.conf.example /etc/nginx/conf.d/cloudproxypool.conf
nginx -t
systemctl enable --now nginx
systemctl reload nginx
```

验证：

```bash
# 未提供网关凭据：应为 401，且带 WWW-Authenticate
curl -i http://SERVER_IP:8081/

# 正确网关凭据：应返回 cloudproxy 登录页，而不是应用数据
curl --user 'admin:CONSOLE_PASSWORD' -i http://SERVER_IP:8081/login

# 后端地址只能在服务器本机访问
curl --user 'APP_USER:APP_PASSWORD' http://127.0.0.1:8082/api/stats
```

浏览器随后需要两次登录：

1. 浏览器弹出 Nginx 认证框，输入 `admin` 和独立网关密码；
2. 页面出现 cloudproxy 登录表单，再输入应用账号密码。

## 修改网关密码

推荐直接在 **设置 → 账户与认证 → Nginx 网关认证** 修改账号或新密码。应用调用 `htpasswd` 生成 bcrypt 条目并原子替换 `/var/lib/cloudproxypool/nginx.htpasswd`，Nginx 下次请求即使用新凭据，无需 reload；明文不会进入 `settings.json`。只修改用户名会保留原密码哈希，留空密码表示不修改。

如需命令行应急修改：

```bash
htpasswd -b /var/lib/cloudproxypool/nginx.htpasswd admin 'NEW_RANDOM_PASSWORD'
chown cloudproxy:www-data /var/lib/cloudproxypool/nginx.htpasswd
chmod 640 /var/lib/cloudproxypool/nginx.htpasswd
```

删除初始化密码记录（如果部署时创建过），不要长期保留明文。

## 升级与回滚

每次变更前备份：

```bash
cp -a /etc/nginx/conf.d/cloudproxypool.conf /var/backups/cloudproxypool.nginx.conf
cp -a /etc/cloudproxypool/tunnel.json /var/backups/cloudproxypool.tunnel.json
```

Nginx 回滚：

```bash
cp -a /var/backups/cloudproxypool.nginx.conf /etc/nginx/conf.d/cloudproxypool.conf
nginx -t && systemctl reload nginx
```

如需完全移除 Nginx 层，先停止 Nginx 的 cloudproxy 配置，再把 `dashboard_addr` 恢复为原地址并执行 `-check` 后重启应用。不要让 Nginx 和应用同时监听同一个 `8081`。

## 运维边界

- 本地健康检查和回环管理 API 直接访问 `127.0.0.1:8082`，不经过 Nginx。
- Nginx 的 `Authorization` 不会转发给应用，避免两套凭据混淆；浏览器应用登录使用原有会话 Cookie。
- 经 Nginx 的自动化请求不能只用一个 `Authorization` 头同时表示两套 Basic 凭据。控制台 Basic API 应在可信主机走回环后端，或使用受保护的独立管理通道；旧 Bearer 管理 Key 已移除。
- Nginx 登录端点带每来源 IP 每分钟 10 次的限制；SOCKS5 连接由应用自己的全局和每客户端限制保护。
