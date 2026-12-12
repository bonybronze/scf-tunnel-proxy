package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const historyLimit = 1000

type connectionEvent struct {
	ErrorCategory string              `json:"error_category,omitempty"`
	Diagnosis     string              `json:"diagnosis,omitempty"`
	ID            uint64              `json:"id"`
	Source        string              `json:"source"`
	Target        string              `json:"target"`
	Protocol      string              `json:"protocol"`
	State         string              `json:"state"`
	Region        string              `json:"region"`
	Started       time.Time           `json:"started"`
	Connected     *time.Time          `json:"connected,omitempty"`
	ConnectMS     int64               `json:"connect_ms,omitempty"`
	Ended         *time.Time          `json:"ended,omitempty"`
	Uploaded      int64               `json:"uploaded"`
	Downloaded    int64               `json:"downloaded"`
	Error         string              `json:"error,omitempty"`
	Attempts      []connectionAttempt `json:"attempts"`
}

type connectionAttempt struct {
	Region     string     `json:"region"`
	Started    time.Time  `json:"started"`
	Ended      *time.Time `json:"ended,omitempty"`
	DurationMS int64      `json:"duration_ms,omitempty"`
	Succeeded  bool       `json:"succeeded"`
	Error      string     `json:"error,omitempty"`
}

type connectionLog struct {
	sink      *eventSink
	secretsMu sync.RWMutex
	mu        sync.Mutex
	next      uint64
	active    map[uint64]*connectionEvent
	recent    []connectionEvent
	secrets   []string
	omitted   uint64
}

type connectionRecord struct {
	log   *connectionLog
	event *connectionEvent
}

type connectionContextKey struct{}

func newConnectionLog(c agentConfig) *connectionLog {
	secrets := []string{c.Password, c.SOCKS5Password, c.Nginx.Password, c.ManagementToken, c.Fofa.APIKey}
	return &connectionLog{active: make(map[uint64]*connectionEvent), secrets: secrets}
}

func (l *connectionLog) redact(s string) string {
	l.secretsMu.RLock()
	defer l.secretsMu.RUnlock()
	for _, secret := range l.secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	return s
}

func (l *connectionLog) addSecrets(c agentConfig) {
	l.secretsMu.Lock()
	defer l.secretsMu.Unlock()
	for _, value := range []string{c.Password, c.SOCKS5Password, c.Nginx.Password, c.ManagementToken, c.Fofa.APIKey} {
		if value == "" {
			continue
		}
		found := false
		for _, old := range l.secrets {
			if old == value {
				found = true
				break
			}
		}
		if !found {
			l.secrets = append(l.secrets, value)
		}
	}
}

func (l *connectionLog) clean(s string) string {
	s = l.redact(s)
	if len(s) > 1024 {
		s = s[:1024] + "…"
	}
	return strings.Map(func(r rune) rune {
		if r < 32 && r != '\t' {
			return ' '
		}
		return r
	}, s)
}

func (l *connectionLog) begin(source, protocol string) *connectionRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Handshakes are also bounded so an unauthenticated peer cannot exhaust memory.
	if len(l.active) >= 256 {
		l.omitted++
		return nil
	}
	l.next++
	e := &connectionEvent{ID: l.next, Source: l.clean(source), Protocol: protocol, State: "negotiating", Started: time.Now(), Attempts: []connectionAttempt{}}
	l.active[e.ID] = e
	return &connectionRecord{l, e}
}

func (r *connectionRecord) update(fn func(*connectionEvent)) {
	if r == nil {
		return
	}
	r.log.mu.Lock()
	defer r.log.mu.Unlock()
	if r.event.Ended == nil {
		fn(r.event)
	}
}

func (r *connectionRecord) discard() {
	if r == nil {
		return
	}
	r.log.mu.Lock()
	defer r.log.mu.Unlock()
	// Authentication/port probes and malformed requests are not client TCP
	// sessions. Reclaim their bounded handshake slot without writing history.
	delete(r.log.active, r.event.ID)
}

func (r *connectionRecord) target(target, state string) {
	r.update(func(e *connectionEvent) { e.Target = r.log.clean(target); e.State = state })
}

func (r *connectionRecord) attempt(region string) {
	r.update(func(e *connectionEvent) {
		e.Region = r.log.clean(region)
		e.State = "connecting"
		e.Attempts = append(e.Attempts, connectionAttempt{Region: e.Region, Started: time.Now()})
	})
}

func (r *connectionRecord) attemptError(err error) {
	if err != nil {
		r.update(func(e *connectionEvent) {
			if len(e.Attempts) > 0 {
				attempt := &e.Attempts[len(e.Attempts)-1]
				attempt.Error = r.log.clean(err.Error())
				now := time.Now()
				attempt.Ended = &now
				attempt.DurationMS = now.Sub(attempt.Started).Milliseconds()
			}
		})
	}
}

func (r *connectionRecord) connected(region string) {
	r.update(func(e *connectionEvent) {
		t := time.Now()
		already := e.Connected != nil
		e.Connected = &t
		e.Region = r.log.clean(region)
		e.State = "connected"
		if !already {
			e.ConnectMS = t.Sub(e.Started).Milliseconds()
			if len(e.Attempts) > 0 {
				attempt := &e.Attempts[len(e.Attempts)-1]
				attempt.Ended = &t
				attempt.DurationMS = t.Sub(attempt.Started).Milliseconds()
				attempt.Succeeded = true
			}
			r.log.sink.record("connection.connected", *e)
		}
	})
}

func (r *connectionRecord) traffic(up, down int) {
	r.update(func(e *connectionEvent) { e.Uploaded += int64(up); e.Downloaded += int64(down) })
}

func (r *connectionRecord) categoryFor(err error) {
	cat, diag := "upstream", "上游代理建连或传输异常"
	var proxyErr *proxyDialError
	switch {
	case errors.As(err, &proxyErr):
		switch proxyErr.Category {
		case proxyCategoryTarget:
			cat, diag = "target_connect", "目标 DNS/TCP 建连失败；仅在当前上游上退避，不代表代理池整体故障"
		case proxyCategoryTimeout:
			cat, diag = "upstream", "上游代理握手或 CONNECT 超时；仅影响该代理的后续选择"
		case proxyCategoryAuth:
			cat, diag = "upstream", "上游代理要求认证，已被无认证 SOCKS5 池拒绝"
		case proxyCategoryConnect:
			cat, diag = "upstream", "无法连接上游代理端口；代理已按失败退避"
		case proxyCategoryProtocol:
			cat, diag = "upstream", "上游不是可用的无认证 SOCKS5 服务；代理已按失败退避"
		}
	case strings.Contains(err.Error(), "no eligible upstream"):
		cat, diag = "local_limit", "当前没有通过健康检查且有并发空位的上游；这不是单个目标故障"
	case strings.Contains(err.Error(), "maximum active connections"):
		cat, diag = "local_limit", "入口或单客户端并发连接已达上限，请稍后重试"
	case strings.Contains(err.Error(), "recently failed"), strings.Contains(err.Error(), "probe in progress"):
		cat, diag = "local_limit", "目标最近失败或正在探测，本地短暂退避"
	case strings.Contains(err.Error(), "target rejected"), strings.Contains(err.Error(), "private/local"),
		strings.Contains(err.Error(), "port 25"), strings.Contains(err.Error(), "invalid target"),
		strings.Contains(err.Error(), "requires host:port"), strings.Contains(err.Error(), "SOCKS command unsupported"):
		cat, diag = "local_policy", "目标范围、端口或地址被本地安全规则拒绝"
	case strings.Contains(err.Error(), "authentication failed"), strings.Contains(err.Error(), "no supported authentication"):
		cat, diag = "authentication", "入口 SOCKS5 认证失败或客户端未提供用户名密码"
	}
	r.update(func(e *connectionEvent) {
		e.ErrorCategory = cat
		e.Diagnosis = diag
	})
}

func (r *connectionRecord) finish(err error) {
	if r == nil {
		return
	}
	l := r.log
	l.mu.Lock()
	defer l.mu.Unlock()
	e := r.event
	if e.Ended != nil {
		return
	}
	now := time.Now()
	e.Ended = &now
	e.State = "closed"
	if e.Error != "" {
		e.State = "failed"
	} else if err != nil {
		e.State = "failed"
		e.Error = l.clean(err.Error())
	}
	classifyConnection(e)
	l.sink.record("connection.end", *e)
	delete(l.active, e.ID)
	if len(l.recent) == historyLimit {
		copy(l.recent, l.recent[1:])
		l.recent = l.recent[:historyLimit-1]
	}
	l.recent = append(l.recent, *e)
}

func (l *connectionLog) snapshot() map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	rows := make([]connectionEvent, 0, len(l.active)+len(l.recent))
	copyEvent := func(e connectionEvent) connectionEvent {
		e.Attempts = append([]connectionAttempt{}, e.Attempts...)
		return e
	}
	for _, e := range l.active {
		rows = append(rows, copyEvent(*e))
	}
	for _, e := range l.recent {
		rows = append(rows, copyEvent(e))
	}
	sort.Slice(rows, func(i, j int) bool {
		if (rows[i].Ended == nil) != (rows[j].Ended == nil) {
			return rows[i].Ended == nil
		}
		return rows[i].ID > rows[j].ID
	})
	return map[string]any{"connections": rows, "active": len(l.active), "history_limit": historyLimit, "omitted": l.omitted, "server_time": time.Now()}
}

func recordFrom(ctx context.Context) *connectionRecord {
	r, _ := ctx.Value(connectionContextKey{}).(*connectionRecord)
	return r
}

//go:embed dashboard.html
var dashboardHTML string

//go:embed dashboard.js
var dashboardJS string

//go:embed dashboard.css
var dashboardCSS string

//go:embed settings.js
var settingsJS string

func dashboardHandler(c agentConfig, a *agent) http.Handler {
	sessions := dashboardSessions{items: make(map[string]dashboardSession), loginTokens: make(map[string]time.Time)}
	origin := http.NewCrossOriginProtection()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/settings", a.settingsHandler)
	mux.HandleFunc("/api/socks5-url", a.socks5URLHandler)
	mux.HandleFunc("/api/stats", func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(a.stats()) })
	mux.HandleFunc("/api/pool", func(w http.ResponseWriter, r *http.Request) { a.poolJSON(w, r) })
	mux.HandleFunc("/api/pool/action", a.poolActionHandler)
	mux.HandleFunc("/api/actions/scrape", a.scrapeHandler)
	mux.HandleFunc("/api/actions/check", a.checkHandler)
	mux.HandleFunc("/api/connections", func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(a.connections.snapshot()) })
	mux.HandleFunc("/dashboard.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		io.WriteString(w, dashboardJS)
	})
	mux.HandleFunc("/dashboard.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		io.WriteString(w, dashboardCSS)
	})
	mux.HandleFunc("/settings.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		io.WriteString(w, settingsJS)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, dashboardHTML)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		c := a.config()
		switch r.URL.Path {
		case "/login", "/logout":
			if err := origin.Check(r); err != nil {
				// Login has no ambient authority and requires a one-time token when
				// an HTTP/IP browser supplies an opaque Origin instead of a host.
				if !(r.URL.Path == "/login" && r.Method == http.MethodPost && r.Header.Get("Origin") == "null") {
					http.Error(w, "跨站请求已拒绝", http.StatusForbidden)
					return
				}
			}
			if r.URL.Path == "/login" {
				sessions.login(w, r, c)
				return
			}
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", "POST")
				http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
				return
			}
			sessions.remove(r)
			setDashboardCookie(w, r, "", -1)
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		hasSession := sessions.valid(r, c)
		if r.URL.Path == "/" && !hasSession && r.Method == http.MethodGet {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		user, pass, ok := r.BasicAuth()
		if !hasSession && !(ok && validCredentials(c, user, pass)) {
			if ok {
				w.Header().Set("WWW-Authenticate", `Basic realm="CloudProxy", charset="UTF-8"`)
			}
			http.Error(w, "Authentication required", 401)
			return
		}
		mutating := r.Method == http.MethodPost
		if mutating {
			switch r.URL.Path {
			case "/api/settings", "/api/pool/action", "/api/actions/scrape", "/api/actions/check":
			default:
				w.Header().Set("Allow", "GET")
				http.Error(w, "Method not allowed", 405)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		mux.ServeHTTP(w, r)
	})
}

func (a *agent) poolJSON(w http.ResponseWriter, r *http.Request) {
	limit := 500
	if value := r.URL.Query().Get("limit"); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 && parsed <= 5000 {
			limit = parsed
		}
	}
	offset := 0
	if value := r.URL.Query().Get("offset"); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed >= 0 {
			offset = parsed
		}
	}
	now := time.Now()
	all := a.pool.snapshot(now)
	if offset > len(all) {
		offset = len(all)
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	rows := all[offset:end]
	truncated := offset > 0 || end < len(all)
	cfg := a.config()
	json.NewEncoder(w).Encode(map[string]any{
		"summary":      a.pool.summary(now),
		"proxies":      rows,
		"total_rows":   len(all),
		"offset":       offset,
		"limit":        limit,
		"truncated":    truncated,
		"fofa":         a.fofa.status(cfg.Fofa.Enabled, cfg.Fofa),
		"save_error":   a.pool.saveError(),
		"server_time":  now,
		"upstream_net": cfg.UpstreamNetwork,
	})
}

func (a *agent) poolActionHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !authorizeManagementMutation(w, r, a.csrf) {
		return
	}
	var payload struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&payload); err != nil {
		http.Error(w, "请求 JSON 无效", 400)
		return
	}
	if _, _, err := net.SplitHostPort(payload.ID); err != nil {
		http.Error(w, "代理 ID 必须是 host:port", 400)
		return
	}
	ok := false
	switch payload.Action {
	case "disable":
		ok = a.pool.setDisabled(payload.ID, true)
	case "enable":
		ok = a.pool.setDisabled(payload.ID, false)
	case "delete":
		ok = a.pool.remove(payload.ID)
	case "check":
		if a.config().Health.Disabled {
			http.Error(w, "后台健康检查已暂停；请先在设置中启用", http.StatusBadRequest)
			return
		}
		ok = a.pool.forceCheck(payload.ID)
		if ok {
			a.wakeHealth()
		}
	default:
		http.Error(w, "未知操作", 400)
		return
	}
	if !ok {
		http.Error(w, "代理不存在或操作不可用", 404)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "action": payload.Action, "id": payload.ID})
}

func (a *agent) scrapeHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !authorizeManagementMutation(w, r, a.csrf) {
		return
	}
	if err := a.triggerScrape(true); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"started": true})
}

func (a *agent) checkHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !authorizeManagementMutation(w, r, a.csrf) {
		return
	}
	if a.config().Health.Disabled {
		http.Error(w, "后台健康检查已暂停；请先在设置中启用", http.StatusBadRequest)
		return
	}
	scheduled := a.pool.forceCheckAll()
	a.wakeHealth()
	json.NewEncoder(w).Encode(map[string]any{"scheduled": scheduled, "started": true})
}
