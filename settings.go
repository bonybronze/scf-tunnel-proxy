package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

type runtimeSettings struct {
	Logging         *logConfig   `json:"logging,omitempty"`
	UpstreamNetwork string       `json:"upstream_network,omitempty"`
	User            string       `json:"user"`
	Password        string       `json:"password,omitempty"`
	SOCKS5User      string       `json:"socks5_user"`
	SOCKS5Password  string       `json:"socks5_password,omitempty"`
	Nginx           nginxConfig  `json:"nginx"`
	Allow           []string     `json:"target_allow"`
	Deny            []string     `json:"target_deny"`
	Ports           []int        `json:"target_ports"`
	Pool            poolSettings `json:"pool"`
	Fofa            fofaConfig   `json:"fofa"`
	Health          healthConfig `json:"health"`
}

func settingsFrom(c agentConfig) runtimeSettings {
	options := c.logOptions()
	return runtimeSettings{
		Logging:         &options,
		UpstreamNetwork: c.UpstreamNetwork,
		User:            c.User,
		Password:        c.Password,
		SOCKS5User:      c.SOCKS5User,
		SOCKS5Password:  c.SOCKS5Password,
		Nginx:           c.Nginx,
		Allow:           c.TargetAllow,
		Deny:            c.TargetDeny,
		Ports:           c.TargetPorts,
		Pool:            c.Pool,
		Fofa:            c.Fofa,
		Health:          c.Health,
	}
}

func applySettings(c agentConfig, s runtimeSettings) agentConfig {
	if s.Logging != nil {
		c.Logging = s.Logging
	}
	if s.UpstreamNetwork != "" {
		c.UpstreamNetwork = s.UpstreamNetwork
	}
	c.User = s.User
	c.Password = s.Password
	c.SOCKS5User = s.SOCKS5User
	c.SOCKS5Password = s.SOCKS5Password
	c.Nginx = s.Nginx
	c.TargetAllow = s.Allow
	c.TargetDeny = s.Deny
	c.TargetPorts = s.Ports
	c.Pool = s.Pool
	c.Fofa = s.Fofa
	c.Health = s.Health
	return c
}

func readSettings(c agentConfig) (agentConfig, error) {
	raw, err := os.ReadFile(c.settingsPath())
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return c, fmt.Errorf("cannot read private runtime settings")
	}
	var s runtimeSettings
	if json.Unmarshal(raw, &s) != nil {
		return c, fmt.Errorf("invalid runtime settings JSON")
	}
	// Old settings are accepted so that user/password and target rules survive
	// an upgrade. Cloudflare nodes and cost fields are simply ignored.
	if strings.Contains(string(raw), `"nodes"`) || strings.Contains(string(raw), `"routing_strategy"`) ||
		strings.Contains(string(raw), `"cloudflare_daily_limit"`) || strings.Contains(string(raw), `"monthly_limit_yuan"`) {
		log.Printf("settings_legacy_cloudflare_fields_ignored path=%s", c.settingsPath())
	}
	next := withDefaults(applySettings(c, s))
	if err = validateSettings(settingsFrom(next)); err != nil {
		return c, err
	}
	return next, nil
}

func validateSettings(s runtimeSettings) error {
	if s.Logging != nil && !validLogConfig(*s.Logging) {
		return fmt.Errorf("日志单文件上限需为 1–100 MB，保留旧文件数需为 0–5")
	}
	if s.UpstreamNetwork != "" && s.UpstreamNetwork != "auto" && s.UpstreamNetwork != "ipv4" && s.UpstreamNetwork != "ipv6" {
		return fmt.Errorf("上游网络应为自动、IPv4 或 IPv6")
	}
	if strings.TrimSpace(s.User) == "" || len(s.User) > 128 || strings.ContainsAny(s.User, ":\r\n") || len(s.Password) < 8 || len(s.Password) > 255 {
		return fmt.Errorf("控制台账号不能为空且不能含冒号；密码需为 8–255 字节")
	}
	if strings.TrimSpace(s.SOCKS5User) == "" || len(s.SOCKS5User) > 128 || strings.ContainsAny(s.SOCKS5User, ":\r\n") || len(s.SOCKS5Password) < 8 || len(s.SOCKS5Password) > 255 {
		return fmt.Errorf("SOCKS5 账号不能为空且不能含冒号；密码需为 8–255 字节")
	}
	if strings.TrimSpace(s.Nginx.User) == "" || len(s.Nginx.User) > 128 || strings.ContainsAny(s.Nginx.User, ":\r\n") || strings.HasPrefix(s.Nginx.User, "-") {
		return fmt.Errorf("Nginx 网关账号不能为空且不能含冒号或换行")
	}
	if s.Nginx.Password != "" && (len(s.Nginx.Password) < 8 || len(s.Nginx.Password) > 255) {
		return fmt.Errorf("Nginx 网关密码需为 8–255 字节，留空表示保留")
	}
	if s.Pool.MaxSize < 1 || s.Pool.MaxSize > 20000 {
		return fmt.Errorf("代理池容量需为 1–20000")
	}
	if s.Pool.MinHealthy < 1 || s.Pool.MinHealthy > s.Pool.MaxSize {
		return fmt.Errorf("可用节点目标需为 1–池容量")
	}
	if s.Pool.MaxPerProxy < 1 || s.Pool.MaxPerProxy > 64 {
		return fmt.Errorf("每个上游代理的并发连接需为 1–64")
	}
	if s.Pool.Selection != "weighted" && s.Pool.Selection != "round_robin" {
		return fmt.Errorf("出口选择策略应为健康度加权或轮换")
	}
	if s.Pool.ClientRotation != "per_client" && s.Pool.ClientRotation != "shared" {
		return fmt.Errorf("客户端连接策略应为每客户端避开上一节点或共享选择")
	}
	if s.Pool.StatePath == "" || !filepath.IsAbs(s.Pool.StatePath) {
		return fmt.Errorf("代理池状态文件必须使用绝对路径")
	}
	if s.Fofa.Enabled {
		if strings.TrimSpace(s.Fofa.Email) == "" || len(s.Fofa.Email) > 320 || strings.ContainsAny(s.Fofa.Email, "\r\n\x00") {
			return fmt.Errorf("启用 FOFA 时必须填写账号邮箱")
		}
		if s.Fofa.APIKey == "" || len(s.Fofa.APIKey) > 512 || strings.ContainsAny(s.Fofa.APIKey, " \t\r\n\x00") {
			return fmt.Errorf("启用 FOFA 时必须填写 API Key")
		}
	}
	base, err := url.Parse(s.Fofa.BaseURL)
	if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return fmt.Errorf("FOFA API 地址必须是 https:// 地址且不带账号、查询参数")
	}
	if strings.TrimSpace(s.Fofa.Query) == "" || len(s.Fofa.Query) > 1024 || strings.ContainsAny(s.Fofa.Query, "\r\n\x00") {
		return fmt.Errorf("FOFA 查询语句不能为空且最长 1024 字节")
	}
	if s.Fofa.PageSize < 1 || s.Fofa.PageSize > 1000 {
		return fmt.Errorf("FOFA 每页数量需为 1–1000")
	}
	if s.Fofa.MaxPages < 1 || s.Fofa.MaxPages > 100 {
		return fmt.Errorf("FOFA 最大页数需为 1–100")
	}
	if s.Fofa.MaxResults < 1 || s.Fofa.MaxResults > 10000 {
		return fmt.Errorf("FOFA 单次最大结果数需为 1–10000")
	}
	if s.Fofa.IntervalMinutes < 15 || s.Fofa.IntervalMinutes > 10080 {
		return fmt.Errorf("FOFA 抓取间隔需为 15–10080 分钟")
	}
	if s.Fofa.MinRefreshMinutes < 1 || s.Fofa.MinRefreshMinutes > 1440 {
		return fmt.Errorf("FOFA 手动刷新最短间隔需为 1–1440 分钟")
	}
	if s.Fofa.TimeoutSeconds < 5 || s.Fofa.TimeoutSeconds > 120 {
		return fmt.Errorf("FOFA 请求超时需为 5–120 秒")
	}
	if s.Fofa.MaxAgeDays < 0 || s.Fofa.MaxAgeDays > 3650 {
		return fmt.Errorf("FOFA 结果最大时效需为 0–3650 天")
	}
	if s.Health.IntervalSeconds < 30 || s.Health.IntervalSeconds > 86400 {
		return fmt.Errorf("健康检查间隔需为 30–86400 秒")
	}
	if s.Health.TimeoutSeconds < 2 || s.Health.TimeoutSeconds > 60 {
		return fmt.Errorf("健康检查超时需为 2–60 秒")
	}
	if s.Health.Concurrency < 1 || s.Health.Concurrency > 256 {
		return fmt.Errorf("健康检查并发需为 1–256")
	}
	if len(s.Health.Canaries) == 0 || len(s.Health.Canaries) > 8 {
		return fmt.Errorf("请配置 1–8 个健康检查金丝雀目标")
	}
	for _, canary := range s.Health.Canaries {
		address, e := normalizeTarget(canary)
		if e != nil {
			return fmt.Errorf("健康检查目标格式无效：%s", canary)
		}
		host, _, _ := net.SplitHostPort(address)
		if ip := net.ParseIP(host); ip != nil && !publicTargetIP(ip) {
			return fmt.Errorf("健康检查目标必须是公网地址：%s", canary)
		}
	}
	if s.Health.FailureThreshold < 1 || s.Health.FailureThreshold > 100 {
		return fmt.Errorf("健康检查失败阈值需为 1–100")
	}
	if s.Health.CooldownSeconds < 30 || s.Health.CooldownSeconds > 86400 {
		return fmt.Errorf("失败冷却需为 30–86400 秒")
	}
	if s.Health.MaxBackoffSeconds < s.Health.CooldownSeconds || s.Health.MaxBackoffSeconds > 604800 {
		return fmt.Errorf("最大退避需不小于冷却时间且不超过 604800 秒")
	}
	if s.Health.EvictAfterFailures < 1 || s.Health.EvictAfterFailures > 10000 {
		return fmt.Errorf("淘汰失败次数需为 1–10000")
	}
	if s.Health.EvictAfterHours < 1 || s.Health.EvictAfterHours > 8760 {
		return fmt.Errorf("淘汰最长未成功时间需为 1–8760 小时")
	}
	if len(s.Allow)+len(s.Deny) > 400 || len(s.Ports) > 128 {
		return fmt.Errorf("目标规则或端口数量过多")
	}
	for _, rule := range append(append([]string{}, s.Allow...), s.Deny...) {
		if len(rule) > 253 || strings.TrimSpace(rule) != rule || rule == "" || strings.ContainsAny(rule, " /\\@?#\r\n\t") && !strings.Contains(rule, "/") {
			return fmt.Errorf("目标规则格式无效")
		}
		if strings.Contains(rule, "/") {
			if _, e := netip.ParsePrefix(rule); e != nil {
				return fmt.Errorf("CIDR 格式无效")
			}
			continue
		}
		if net.ParseIP(rule) != nil {
			continue
		}
		name := strings.TrimPrefix(rule, "*.")
		if name == "" || strings.ContainsAny(name, "*: ") {
			return fmt.Errorf("请输入域名、*.域名、IP 或 CIDR")
		}
	}
	for _, port := range s.Ports {
		if port < 1 || port > 65535 {
			return fmt.Errorf("目标端口需为 1–65535")
		}
	}
	return nil
}

func targetMatches(host, rule string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	rule = strings.ToLower(strings.TrimSuffix(rule, "."))
	if prefix, e := netip.ParsePrefix(rule); e == nil {
		ip, e := netip.ParseAddr(host)
		return e == nil && prefix.Contains(ip.Unmap())
	}
	if ip, e := netip.ParseAddr(rule); e == nil {
		target, e := netip.ParseAddr(host)
		return e == nil && ip.Unmap() == target.Unmap()
	}
	if strings.HasPrefix(rule, "*.") {
		suffix := rule[1:]
		return strings.HasSuffix(host, suffix) && len(host) > len(suffix)
	}
	return host == rule
}

func targetAllowed(c agentConfig, address string) bool {
	host, port, e := net.SplitHostPort(address)
	if e != nil {
		return false
	}
	for _, rule := range c.TargetDeny {
		if targetMatches(host, rule) {
			return false
		}
	}
	if len(c.TargetAllow) > 0 {
		matched := false
		for _, rule := range c.TargetAllow {
			if targetMatches(host, rule) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(c.TargetPorts) > 0 {
		for _, value := range c.TargetPorts {
			if port == fmt.Sprint(value) {
				return true
			}
		}
		return false
	}
	return true
}

func (a *agent) saveSettings(s runtimeSettings) error {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	current := a.config()
	if s.Password == "" {
		s.Password = current.Password
	}
	if s.SOCKS5User == "" {
		s.SOCKS5User = current.SOCKS5User
	}
	if s.SOCKS5Password == "" {
		s.SOCKS5Password = current.SOCKS5Password
	}
	if s.Nginx.User == "" {
		s.Nginx.User = current.Nginx.User
	}
	if s.Fofa.APIKey == "" {
		s.Fofa.APIKey = current.Fofa.APIKey
	}
	if s.Pool.StatePath == "" {
		s.Pool.StatePath = current.Pool.StatePath
	}
	if s.Fofa.Email == "" {
		s.Fofa.Email = current.Fofa.Email
	}
	if err := validateSettings(s); err != nil {
		return err
	}
	nginxChanged, rollbackNginx, err := prepareNginxUpdate(current, s)
	if err != nil {
		return err
	}
	// Only the derived bcrypt entry is persisted. The plaintext Nginx password
	// is never included in settings.json or retained in runtime configuration.
	s.Nginx.Password = ""
	path := current.settingsPath()
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		if nginxChanged {
			rollbackNginx()
		}
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".settings-")
	if err != nil {
		if nginxChanged {
			rollbackNginx()
		}
		return fmt.Errorf("无法保存配置，请检查服务配置目录权限")
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(raw)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		if nginxChanged {
			rollbackNginx()
		}
		return fmt.Errorf("配置写入失败，原配置保持有效")
	}
	next := withDefaults(applySettings(current, s))
	if err = os.Rename(file.Name(), path); err != nil {
		if nginxChanged {
			rollbackNginx()
		}
		return fmt.Errorf("配置保存失败，原配置保持有效")
	}
	if err = a.applyConfig(next); err != nil {
		if nginxChanged {
			rollbackNginx()
		}
		return fmt.Errorf("配置已保存，但部分运行参数应用失败：%v", err)
	}
	return nil
}

func authorizeManagementMutation(w http.ResponseWriter, r *http.Request, csrf string) bool {
	if csrf == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(csrf)) != 1 {
		http.Error(w, "请刷新配置页后重试", http.StatusForbidden)
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host != r.Host {
			http.Error(w, "跨站配置请求已拒绝", http.StatusForbidden)
			return false
		}
	}
	return true
}

func (a *agent) socks5URLHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	c := a.config()
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	_, port, err := net.SplitHostPort(c.SOCKS)
	if err != nil || host == "" {
		http.Error(w, "无法生成 SOCKS5 地址", http.StatusInternalServerError)
		return
	}
	credentials := url.UserPassword(c.SOCKS5User, c.SOCKS5Password).String()
	json.NewEncoder(w).Encode(map[string]any{"socks5_url": "socks5://" + credentials + "@" + net.JoinHostPort(host, port)})
}

func (a *agent) settingsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		c := a.config()
		s := settingsFrom(c)
		s.Password = ""
		s.SOCKS5Password = ""
		s.Nginx.Password = ""
		// Secret values are fetched only by their dedicated on-demand endpoint
		// or entered as replacements; loading settings never exposes them.
		s.Fofa.APIKey = ""
		json.NewEncoder(w).Encode(map[string]any{
			"settings": s, "csrf_token": a.csrf, "password_set": true,
			"socks5_password_set": c.SOCKS5Password != "",
			"nginx_password_set":  nginxPasswordSet(c.nginxAuthPath()),
			"fofa_api_key_set":    c.Fofa.APIKey != "",
			"note":                "保存即时生效；已有 TCP 连接保持原上游。密码和 FOFA Key 留空表示保留现有值。",
		})
		return
	}
	if r.Method != "POST" {
		http.Error(w, "Method not allowed", 405)
		return
	}
	if !authorizeManagementMutation(w, r, a.csrf) {
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "JSON required", 415)
		return
	}
	var s runtimeSettings
	decoder := json.NewDecoder(io.LimitReader(r.Body, 256*1024))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&s) != nil {
		http.Error(w, "配置 JSON 无效", 400)
		return
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		http.Error(w, "配置 JSON 无效", 400)
		return
	}
	previous := a.config()
	nginxReauthenticate := s.Nginx.Password != "" || s.Nginx.User != previous.Nginx.User
	if err := a.saveSettings(s); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	current := a.config()
	json.NewEncoder(w).Encode(map[string]any{"saved": true, "reauthenticate": previous.User != current.User || previous.Password != current.Password, "nginx_reauthenticate": nginxReauthenticate})
}

func newCSRF() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("cannot initialize secure settings token")
	}
	return hex.EncodeToString(b[:])
}
