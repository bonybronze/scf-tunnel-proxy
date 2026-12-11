package main

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	fofaPageDelay  = 1500 * time.Millisecond
	fofaRetryDelay = 3 * time.Second
)

type fofaHTTPError struct{ Status int }

func (e *fofaHTTPError) Error() string {
	return fmt.Sprintf("FOFA API 返回 HTTP %d；请检查账号权限、API Key 或查询额度", e.Status)
}

type fofaResult struct {
	Host       string
	Port       int
	Country    string
	LastUpdate time.Time
}

type fofaStatus struct {
	Enabled       bool       `json:"enabled"`
	Running       bool       `json:"running"`
	LastAttempt   *time.Time `json:"last_attempt,omitempty"`
	LastSuccess   *time.Time `json:"last_success,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	LastTotal     int        `json:"last_total"`
	LastAdded     int        `json:"last_added"`
	LastDuplicate int        `json:"last_duplicate"`
	LastRejected  int        `json:"last_rejected"`
	LastPages     int        `json:"last_pages"`
	Query         string     `json:"query,omitempty"`
	EmailSet      bool       `json:"email_set"`
	APIKeySet     bool       `json:"api_key_set"`
	IntervalMin   int        `json:"interval_minutes"`
}

type fofaClient struct {
	mu            sync.Mutex
	running       bool
	lastAttempt   time.Time
	lastSuccess   time.Time
	lastError     string
	lastTotal     int
	lastAdded     int
	lastDuplicate int
	lastRejected  int
	lastPages     int
	httpClient    *http.Client
}

func newFofaClient() *fofaClient {
	transport := &http.Transport{
		Proxy:                 nil,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		MaxIdleConns:          2,
		IdleConnTimeout:       30 * time.Second,
	}
	return &fofaClient{httpClient: &http.Client{
		Timeout:   30 * time.Second,
		Transport: transport,
		// Never follow a redirect: the API key is in the request URL and a
		// redirect could forward it to a different host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (f *fofaClient) begin() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running {
		return false
	}
	f.running = true
	f.lastAttempt = time.Now()
	f.lastError = ""
	return true
}

func (f *fofaClient) finish(err error, total, added, duplicate, rejected, pages int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running = false
	f.lastTotal, f.lastAdded, f.lastDuplicate, f.lastRejected, f.lastPages = total, added, duplicate, rejected, pages
	if err != nil {
		f.lastError = err.Error()
		return
	}
	f.lastSuccess = time.Now()
	f.lastError = ""
}

func (f *fofaClient) status(enabled bool, cfg fofaConfig) fofaStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := fofaStatus{
		Enabled: enabled, Running: f.running, LastError: f.lastError,
		LastTotal: f.lastTotal, LastAdded: f.lastAdded, LastDuplicate: f.lastDuplicate,
		LastRejected: f.lastRejected, LastPages: f.lastPages,
		Query: cfg.Query, EmailSet: cfg.Email != "", APIKeySet: cfg.APIKey != "",
		IntervalMin: cfg.IntervalMinutes,
	}
	if !f.lastAttempt.IsZero() {
		t := f.lastAttempt
		out.LastAttempt = &t
	}
	if !f.lastSuccess.IsZero() {
		t := f.lastSuccess
		out.LastSuccess = &t
	}
	return out
}

type fofaResponse struct {
	Error   bool              `json:"error"`
	ErrMsg  string            `json:"errmsg"`
	Size    int               `json:"size"`
	Page    int               `json:"page"`
	Results []json.RawMessage `json:"results"`
}

func (f *fofaClient) search(ctx context.Context, cfg fofaConfig) ([]fofaResult, int, error) {
	base, err := url.Parse(strings.TrimRight(cfg.BaseURL, "/") + "/api/v1/search/all")
	if err != nil {
		return nil, 0, fmt.Errorf("FOFA API 地址无效")
	}
	seen := make(map[string]bool)
	out := make([]fofaResult, 0, cfg.MaxResults)
	cutoff := time.Time{}
	if cfg.MaxAgeDays > 0 {
		cutoff = time.Now().Add(-time.Duration(cfg.MaxAgeDays) * 24 * time.Hour)
	}
	pages := 0
	for page := 1; page <= cfg.MaxPages && len(out) < cfg.MaxResults; page++ {
		if page > 1 && !waitContext(ctx, fofaPageDelay) {
			return out, pages, ctx.Err()
		}
		results, err := f.searchPage(ctx, base, cfg, page)
		if err != nil {
			var httpErr *fofaHTTPError
			if errors.As(err, &httpErr) && httpErr.Status == http.StatusTooManyRequests {
				// FOFA rate-limits rapid paging. Retry once so a transient 429
				// does not discard candidates from pages that already succeeded.
				if !waitContext(ctx, fofaRetryDelay) {
					return out, pages, err
				}
				results, err = f.searchPage(ctx, base, cfg, page)
			}
			if err != nil {
				return out, pages, err
			}
		}
		pages = page
		if len(results) == 0 {
			break
		}
		for _, item := range results {
			if len(out) >= cfg.MaxResults {
				break
			}
			if !cutoff.IsZero() && !item.LastUpdate.IsZero() && item.LastUpdate.Before(cutoff) {
				continue
			}
			host, err := normalizeProxyHost(item.Host)
			if err != nil || item.Port < 1 || item.Port > 65535 {
				continue
			}
			key := net.JoinHostPort(host, strconv.Itoa(item.Port))
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, fofaResult{Host: host, Port: item.Port, Country: item.Country, LastUpdate: item.LastUpdate})
		}
		if len(results) < cfg.PageSize {
			break
		}
	}
	return out, pages, nil
}

func waitContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (f *fofaClient) searchPage(ctx context.Context, base *url.URL, cfg fofaConfig, page int) ([]fofaResult, error) {
	query := base.Query()
	query.Set("email", cfg.Email)
	query.Set("key", cfg.APIKey)
	query.Set("qbase64", base64.StdEncoding.EncodeToString([]byte(cfg.Query)))
	query.Set("page", strconv.Itoa(page))
	query.Set("size", strconv.Itoa(cfg.PageSize))
	query.Set("fields", "ip,port,country,lastupdatetime")
	base.RawQuery = query.Encode()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("无法构造 FOFA 请求")
	}
	request.Header.Set("User-Agent", "cloudproxy-fofa/1")
	request.Header.Set("Accept", "application/json")
	response, err := f.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("FOFA 请求失败：%s", sanitizeFofaError(err, cfg))
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 8*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("读取 FOFA 响应失败：%s", sanitizeFofaError(err, cfg))
	}
	if response.StatusCode != http.StatusOK {
		return nil, &fofaHTTPError{Status: response.StatusCode}
	}
	var payload fofaResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("FOFA 返回了无法解析的 JSON")
	}
	if payload.Error {
		message := strings.TrimSpace(payload.ErrMsg)
		if len(message) > 200 {
			message = message[:200]
		}
		if message == "" {
			message = "未知错误"
		}
		return nil, fmt.Errorf("FOFA API 错误：%s", sanitizeFofaText(message, cfg))
	}
	out := make([]fofaResult, 0, len(payload.Results))
	for _, raw := range payload.Results {
		if item, ok := parseFofaResult(raw); ok {
			out = append(out, item)
		}
	}
	return out, nil
}

func parseFofaResult(raw json.RawMessage) (fofaResult, bool) {
	var values []string
	if json.Unmarshal(raw, &values) == nil && len(values) > 0 {
		item := fofaResult{Host: strings.TrimSpace(values[0])}
		if len(values) > 1 {
			item.Port, _ = strconv.Atoi(strings.TrimSpace(values[1]))
		}
		if len(values) > 2 {
			item.Country = strings.TrimSpace(values[2])
		}
		if len(values) > 3 {
			item.LastUpdate = parseFofaTime(values[3])
		}
		if value, port, ok := splitFofaHost(item.Host); ok {
			item.Host, item.Port = value, port
		}
		return item, item.Port > 0 && item.Host != ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		host, port, ok := splitFofaHost(text)
		if !ok {
			return fofaResult{}, false
		}
		return fofaResult{Host: host, Port: port}, true
	}
	var object map[string]any
	if json.Unmarshal(raw, &object) == nil {
		item := fofaResult{}
		for _, key := range []string{"ip", "host"} {
			if value, ok := object[key].(string); ok && value != "" {
				item.Host = value
				break
			}
		}
		if value, ok := object["port"]; ok {
			item.Port = anyPort(value)
		}
		if value, ok := object["country"].(string); ok {
			item.Country = value
		}
		if value, ok := object["lastupdatetime"].(string); ok {
			item.LastUpdate = parseFofaTime(value)
		}
		if value, port, ok := splitFofaHost(item.Host); ok {
			item.Host, item.Port = value, port
		}
		return item, item.Host != "" && item.Port > 0
	}
	return fofaResult{}, false
}

func splitFofaHost(value string) (string, int, bool) {
	value = strings.TrimSpace(value)
	if strings.Contains(value, "://") {
		if parsed, err := url.Parse(value); err == nil && parsed.Host != "" {
			value = parsed.Host
		}
	}
	host, portText, err := net.SplitHostPort(value)
	if err != nil {
		return value, 0, false
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return value, 0, false
	}
	return host, port, true
}

func anyPort(value any) int {
	switch v := value.(type) {
	case float64:
		return int(v)
	case string:
		n, _ := strconv.Atoi(v)
		return n
	default:
		return 0
	}
}

func parseFofaTime(value string) time.Time {
	value = strings.TrimSpace(value)
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02", time.RFC3339} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed
		}
	}
	return time.Time{}
}

func sanitizeFofaText(value string, cfg fofaConfig) string {
	for _, secret := range []string{cfg.APIKey, cfg.Email} {
		if secret == "" {
			continue
		}
		for _, form := range []string{secret, url.QueryEscape(secret), url.PathEscape(secret)} {
			if form != "" {
				value = strings.ReplaceAll(value, form, "[redacted]")
			}
		}
	}
	if len(value) > 300 {
		value = value[:300] + "…"
	}
	return value
}

func sanitizeFofaError(err error, cfg fofaConfig) string {
	if err == nil {
		return ""
	}
	return sanitizeFofaText(err.Error(), cfg)
}
