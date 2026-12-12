package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type nginxConfig struct {
	User     string `json:"user"`
	Password string `json:"password,omitempty"`
}

// poolSettings controls the local proxy pool. The pool is filled by FOFA and
// has no cloud-provider quota or cost dimension.
type poolSettings struct {
	StatePath      string `json:"state_path,omitempty"`
	MaxSize        int    `json:"max_size"`
	MinHealthy     int    `json:"min_healthy"`
	MaxPerProxy    int    `json:"max_per_proxy"`
	Selection      string `json:"selection"`
	ClientRotation string `json:"client_rotation"`
}

// fofaConfig contains the FOFA API credentials and discovery policy. The API
// key is a secret: it is never returned by the settings API or written to logs.
type fofaConfig struct {
	Enabled           bool   `json:"enabled"`
	BaseURL           string `json:"base_url"`
	APIKey            string `json:"api_key,omitempty"`
	Query             string `json:"query"`
	PageSize          int    `json:"page_size"`
	MaxPages          int    `json:"max_pages"`
	MaxResults        int    `json:"max_results"`
	IntervalMinutes   int    `json:"interval_minutes"`
	MinRefreshMinutes int    `json:"min_refresh_minutes"`
	TimeoutSeconds    int    `json:"timeout_seconds"`
	MaxAgeDays        int    `json:"max_age_days"`
	maxAgeSet         bool
}

// UnmarshalJSON preserves the difference between an omitted max_age_days and
// an explicit zero, which intentionally disables FOFA age filtering.
func (c *fofaConfig) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	// FOFA now accepts key-only API authentication. Silently discard the legacy
	// email field so an upgrade also removes it from runtime configuration.
	delete(fields, "email")
	sanitized, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	type plain fofaConfig
	var decoded plain
	decoder := json.NewDecoder(bytes.NewReader(sanitized))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return err
	}
	*c = fofaConfig(decoded)
	_, c.maxAgeSet = fields["max_age_days"]
	return nil
}

// healthConfig controls the background SOCKS5 + TLS canary checks.
type healthConfig struct {
	Disabled           bool     `json:"disabled"`
	IntervalSeconds    int      `json:"interval_seconds"`
	TimeoutSeconds     int      `json:"timeout_seconds"`
	Concurrency        int      `json:"concurrency"`
	Canaries           []string `json:"canaries"`
	FailureThreshold   int      `json:"failure_threshold"`
	CooldownSeconds    int      `json:"cooldown_seconds"`
	MaxBackoffSeconds  int      `json:"max_backoff_seconds"`
	EvictAfterFailures int      `json:"evict_after_failures"`
	EvictAfterHours    int      `json:"evict_after_hours"`
}

type agentConfig struct {
	Logging      *logConfig `json:"logging,omitempty"`
	SettingsPath string     `json:"settings_path,omitempty"`
	DataDir      string     `json:"data_dir,omitempty"`
	TargetAllow  []string   `json:"target_allow,omitempty"`
	TargetDeny   []string   `json:"target_deny,omitempty"`
	TargetPorts  []int      `json:"target_ports,omitempty"`

	UpstreamNetwork string `json:"upstream_network,omitempty"`

	SOCKS          string      `json:"socks_addr"`
	Dashboard      string      `json:"dashboard_addr"`
	User           string      `json:"user"`
	Password       string      `json:"password"`
	SOCKS5User     string      `json:"socks5_user"`
	SOCKS5Password string      `json:"socks5_password,omitempty"`
	Nginx          nginxConfig `json:"nginx"`
	MaxConnections int         `json:"max_connections"`
	MaxPerClient   int         `json:"max_per_client"`
	// Legacy management_token remains accepted for configuration migration but
	// no longer enables any API or authentication path.
	ManagementToken string `json:"management_token,omitempty"`

	Pool   poolSettings `json:"pool"`
	Fofa   fofaConfig   `json:"fofa"`
	Health healthConfig `json:"health"`

	// Legacy fields are accepted only so an upgrade can return a precise
	// migration error instead of an opaque unknown-field failure. They never
	// select a data path in this version.
	LegacyHTTP        string            `json:"http_addr,omitempty"`
	LegacyLedger      string            `json:"ledger_path,omitempty"`
	LegacyBudget      *float64          `json:"monthly_limit_yuan,omitempty"`
	LegacyStrategy    string            `json:"routing_strategy,omitempty"`
	LegacyCFDaily     *int              `json:"cloudflare_daily_limit,omitempty"`
	LegacyNodes       []json.RawMessage `json:"nodes,omitempty"`
	LegacyToken       string            `json:"token,omitempty"`
	LegacyBilling     string            `json:"billing_cache_path,omitempty"`
	LegacyPaid        *bool             `json:"paid_fallback_disabled,omitempty"`
	LegacyNodeNetwork string            `json:"node_network,omitempty"`
}

func (c agentConfig) dataDir() string {
	if c.DataDir != "" {
		return filepath.Clean(c.DataDir)
	}
	if c.SettingsPath != "" {
		return filepath.Dir(filepath.Clean(c.SettingsPath))
	}
	return "."
}

func (c agentConfig) settingsPath() string {
	if c.SettingsPath != "" {
		return filepath.Clean(c.SettingsPath)
	}
	return filepath.Join(c.dataDir(), "settings.json")
}

func (c agentConfig) poolPath() string {
	if c.Pool.StatePath != "" {
		return filepath.Clean(c.Pool.StatePath)
	}
	return filepath.Join(c.dataDir(), "pool.json")
}

func (c agentConfig) nginxAuthPath() string {
	return filepath.Join(c.dataDir(), "nginx.htpasswd")
}

func (c agentConfig) staleAfter() int {
	seconds := c.Health.IntervalSeconds * 2
	if seconds < 300 {
		seconds = 300
	}
	return seconds
}

func withDefaults(c agentConfig) agentConfig {
	if c.UpstreamNetwork == "" && c.LegacyNodeNetwork != "" {
		c.UpstreamNetwork = c.LegacyNodeNetwork
	}
	if c.UpstreamNetwork == "" {
		c.UpstreamNetwork = "auto"
	}
	if c.MaxConnections == 0 {
		c.MaxConnections = 64
	}
	if c.MaxPerClient == 0 {
		c.MaxPerClient = 16
	}
	if c.SOCKS5User == "" {
		c.SOCKS5User = c.User
	}
	if c.SOCKS5Password == "" {
		c.SOCKS5Password = c.Password
	}
	if c.Nginx.User == "" {
		c.Nginx.User = "admin"
	}
	if c.Pool.MaxSize == 0 {
		c.Pool.MaxSize = 5000
	}
	if c.Pool.MinHealthy == 0 {
		c.Pool.MinHealthy = 100
	}
	if c.Pool.MaxPerProxy == 0 {
		c.Pool.MaxPerProxy = 4
	}
	if c.Pool.Selection == "" {
		c.Pool.Selection = "weighted"
	}
	if c.Pool.ClientRotation == "" {
		c.Pool.ClientRotation = "per_client"
	}
	if c.Pool.StatePath == "" {
		c.Pool.StatePath = filepath.Join(c.dataDir(), "pool.json")
	}
	if c.Fofa.BaseURL == "" {
		c.Fofa.BaseURL = "https://fofa.info"
	}
	if c.Fofa.Query == "" {
		c.Fofa.Query = `protocol="socks5" && banner="Method:No Authentication"`
	}
	if c.Fofa.PageSize == 0 {
		c.Fofa.PageSize = 1000
	}
	if c.Fofa.MaxPages == 0 {
		c.Fofa.MaxPages = 5
	}
	if c.Fofa.MaxResults == 0 {
		c.Fofa.MaxResults = 5000
	}
	if c.Fofa.IntervalMinutes == 0 {
		c.Fofa.IntervalMinutes = 360
	}
	if c.Fofa.MinRefreshMinutes == 0 {
		c.Fofa.MinRefreshMinutes = 10
	}
	if c.Fofa.TimeoutSeconds == 0 {
		c.Fofa.TimeoutSeconds = 20
	}
	if c.Fofa.MaxAgeDays == 0 && !c.Fofa.maxAgeSet {
		c.Fofa.MaxAgeDays = 30
	}
	if c.Health.IntervalSeconds == 0 {
		c.Health.IntervalSeconds = 300
	}
	if c.Health.TimeoutSeconds == 0 {
		c.Health.TimeoutSeconds = 8
	}
	if c.Health.Concurrency == 0 {
		c.Health.Concurrency = 32
	}
	if len(c.Health.Canaries) == 0 {
		c.Health.Canaries = []string{"www.cloudflare.com:443", "example.com:443"}
	}
	if c.Health.FailureThreshold == 0 {
		c.Health.FailureThreshold = 3
	}
	if c.Health.CooldownSeconds == 0 {
		c.Health.CooldownSeconds = 600
	}
	if c.Health.MaxBackoffSeconds == 0 {
		c.Health.MaxBackoffSeconds = 21600
	}
	if c.Health.EvictAfterFailures == 0 {
		c.Health.EvictAfterFailures = 12
	}
	if c.Health.EvictAfterHours == 0 {
		c.Health.EvictAfterHours = 168
	}
	if key := strings.TrimSpace(os.Getenv("FOFA_API_KEY")); key != "" {
		c.Fofa.APIKey = key
	}
	return c
}

func legacyConfigError(c agentConfig) error {
	var found []string
	if c.LegacyHTTP != "" {
		found = append(found, "http_addr")
	}
	if c.LegacyLedger != "" {
		found = append(found, "ledger_path")
	}
	if c.LegacyBudget != nil {
		found = append(found, "monthly_limit_yuan")
	}
	if c.LegacyStrategy != "" {
		found = append(found, "routing_strategy")
	}
	if c.LegacyCFDaily != nil {
		found = append(found, "cloudflare_daily_limit")
	}
	if len(c.LegacyNodes) > 0 {
		found = append(found, "nodes")
	}
	if c.LegacyToken != "" {
		found = append(found, "token")
	}
	if c.LegacyBilling != "" {
		found = append(found, "billing_cache_path")
	}
	if c.LegacyPaid != nil {
		found = append(found, "paid_fallback_disabled")
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("检测到旧版 Cloudflare/云函数配置字段 %s；本版本只支持 SOCKS5 代理池，请按 docs/MIGRATION.md 迁移配置", strings.Join(found, ", "))
}

// Validation is read-only: no listener, FOFA request or target connection.
func loadAgentConfig(path string) (agentConfig, error) {
	var c agentConfig
	raw, err := os.ReadFile(path)
	if err != nil {
		return c, fmt.Errorf("cannot read agent config: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if len(raw) > 1024*1024 || decoder.Decode(&c) != nil {
		return c, fmt.Errorf("invalid agent JSON or unknown configuration field")
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return c, fmt.Errorf("agent config must contain one JSON object")
	}
	if err := legacyConfigError(c); err != nil {
		return c, err
	}
	c = withDefaults(c)
	// The settings overlay is the authoritative UI-managed configuration.
	c, err = readSettings(c)
	if err != nil {
		return c, err
	}
	c = withDefaults(c)
	if err = validateSettings(settingsFrom(c)); err != nil {
		return c, err
	}
	if c.MaxConnections < 1 || c.MaxConnections > 1024 {
		return c, fmt.Errorf("max_connections must be between 1 and 1024")
	}
	if c.MaxPerClient < 1 || c.MaxPerClient > 256 {
		return c, fmt.Errorf("max_per_client must be between 1 and 256")
	}
	if strings.Contains(c.Password, "CHANGE_ME") {
		return c, fmt.Errorf("replace placeholder credentials before starting")
	}
	listeners := map[string]bool{}
	for _, item := range []struct{ name, address string }{{"socks_addr", c.SOCKS}, {"dashboard_addr", c.Dashboard}} {
		host, port, e := net.SplitHostPort(item.address)
		number, numberErr := strconv.Atoi(port)
		if e != nil || numberErr != nil || number < 1 || number > 65535 || (host != "localhost" && host != "" && net.ParseIP(host) == nil) {
			return c, fmt.Errorf("%s must be an IP or localhost and a port between 1 and 65535", item.name)
		}
		if listeners[port] {
			return c, fmt.Errorf("SOCKS5 and dashboard listeners must use different ports")
		}
		listeners[port] = true
	}
	if !filepath.IsAbs(c.settingsPath()) {
		return c, fmt.Errorf("settings_path must be an absolute path")
	}
	if !filepath.IsAbs(c.poolPath()) || filepath.Clean(c.poolPath()) == filepath.Clean(c.settingsPath()) {
		return c, fmt.Errorf("pool.state_path must be an absolute path different from settings_path")
	}
	if c.Fofa.Enabled {
		if c.Fofa.APIKey == "" {
			return c, fmt.Errorf("启用 FOFA 抓取时必须配置 api_key；可通过 FOFA_API_KEY 环境变量注入")
		}
	}
	return c, nil
}
