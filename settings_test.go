package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func settingsRequest(t *testing.T, h http.Handler, c agentConfig, s runtimeSettings, csrf, origin string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(s)
	r := httptest.NewRequest("POST", "http://monitor.example/api/settings", strings.NewReader(string(body)))
	r.SetBasicAuth(c.User, c.Password)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-CSRF-Token", csrf)
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestSettingsNeverReturnsSecretsAndPreservesFOFAKey(t *testing.T) {
	c, a := setupTest(t)
	c.Fofa.APIKey = "fofa-secret-key"
	a.configValue.Store(&c)
	h := dashboardHandler(c, a)
	get := httptest.NewRequest("GET", "http://monitor.example/api/settings", nil)
	get.SetBasicAuth(c.User, c.Password)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, get)
	body := w.Body.String()
	if w.Code != 200 {
		t.Fatalf("GET settings = %d", w.Code)
	}
	for _, secret := range []string{c.Password, c.ManagementToken, "fofa-secret-key"} {
		if strings.Contains(body, secret) {
			t.Fatalf("settings response leaked %q", secret)
		}
	}
	if !strings.Contains(body, `"fofa_api_key_set":true`) || !strings.Contains(body, `"management_token_set":true`) {
		t.Fatal("settings response did not report stored secrets")
	}
	if strings.Contains(body, `"api_key"`) || strings.Contains(body, `"management_token"`) {
		t.Fatal("settings payload contained a secret field")
	}

	s := editableSettings(a)
	s.Fofa.APIKey = ""
	if w := settingsRequest(t, h, c, s, a.csrf, ""); w.Code != 200 {
		t.Fatalf("save = %d: %s", w.Code, w.Body.String())
	}
	if a.config().Fofa.APIKey != "fofa-secret-key" {
		t.Fatalf("empty FOFA key did not preserve the stored value")
	}
	s = editableSettings(a)
	s.Fofa.APIKey = "new-fofa-key"
	if w := settingsRequest(t, h, c, s, a.csrf, ""); w.Code != 200 {
		t.Fatalf("save new key = %d: %s", w.Code, w.Body.String())
	}
	if a.config().Fofa.APIKey != "new-fofa-key" {
		t.Fatal("new FOFA key was not applied")
	}
}

func TestSettingsExplicitZeroFOFAAgeSurvivesSaveAndReload(t *testing.T) {
	c, a := setupTest(t)
	h := dashboardHandler(c, a)
	s := editableSettings(a)
	s.Fofa.MaxAgeDays = 0
	if w := settingsRequest(t, h, c, s, a.csrf, ""); w.Code != 200 {
		t.Fatalf("save zero age = %d: %s", w.Code, w.Body.String())
	}
	if got := a.config().Fofa.MaxAgeDays; got != 0 {
		t.Fatalf("explicit zero was replaced by a default: %d", got)
	}
	reloaded, err := readSettings(withDefaults(agentConfig{SettingsPath: c.settingsPath(), DataDir: c.dataDir()}))
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Fofa.MaxAgeDays != 0 {
		t.Fatalf("zero age did not survive reload: %d", reloaded.Fofa.MaxAgeDays)
	}
	var omitted fofaConfig
	if err := json.Unmarshal([]byte(`{"query":"protocol=\"socks5\""}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if got := withDefaults(agentConfig{Fofa: omitted}).Fofa.MaxAgeDays; got != 30 {
		t.Fatalf("omitted age did not receive default: %d", got)
	}
}

func TestSettingsRequireCSRFAndSameOrigin(t *testing.T) {
	c, a := setupTest(t)
	h := dashboardHandler(c, a)
	s := editableSettings(a)
	if w := settingsRequest(t, h, c, s, "", "http://monitor.example"); w.Code != 403 {
		t.Fatal("missing CSRF accepted")
	}
	if w := settingsRequest(t, h, c, s, a.csrf, "https://evil.example"); w.Code != 403 {
		t.Fatal("cross-origin settings accepted")
	}
	if w := settingsRequest(t, h, c, s, a.csrf, "http://monitor.example"); w.Code != 200 {
		t.Fatalf("valid same-origin settings rejected: %d %s", w.Code, w.Body.String())
	}
}

func TestSettingsValidationRejectsUnsafeFOFAAndHealth(t *testing.T) {
	base := settingsFrom(withDefaults(agentConfig{}))
	base.User, base.Password = "user", "password123"
	base.Pool.StatePath = filepath.Join(t.TempDir(), "pool.json")
	if err := validateSettings(base); err != nil {
		t.Fatalf("baseline settings invalid: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*runtimeSettings)
		want   string
	}{
		{"fofa missing email", func(s *runtimeSettings) { s.Fofa.Enabled = true; s.Fofa.APIKey = "key" }, "邮箱"},
		{"fofa missing key", func(s *runtimeSettings) { s.Fofa.Enabled = true; s.Fofa.Email = "a@b.c" }, "API Key"},
		{"fofa insecure base", func(s *runtimeSettings) { s.Fofa.BaseURL = "http://fofa.info" }, "https"},
		{"empty query", func(s *runtimeSettings) { s.Fofa.Query = " " }, "查询语句"},
		{"short interval", func(s *runtimeSettings) { s.Fofa.IntervalMinutes = 1 }, "抓取间隔"},
		{"min healthy above capacity", func(s *runtimeSettings) { s.Pool.MinHealthy = s.Pool.MaxSize + 1 }, "可用节点"},
		{"bad selection", func(s *runtimeSettings) { s.Pool.Selection = "random" }, "选择策略"},
		{"relative pool path", func(s *runtimeSettings) { s.Pool.StatePath = "pool.json" }, "绝对路径"},
		{"no canaries", func(s *runtimeSettings) { s.Health.Canaries = nil }, "金丝雀"},
		{"private canary", func(s *runtimeSettings) { s.Health.Canaries = []string{"127.0.0.1:443"} }, "公网"},
		{"short health interval", func(s *runtimeSettings) { s.Health.IntervalSeconds = 1 }, "健康检查间隔"},
		{"backoff below cooldown", func(s *runtimeSettings) { s.Health.MaxBackoffSeconds = 1 }, "退避"},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			s := base
			s.Health.Canaries = append([]string{}, base.Health.Canaries...)
			item.mutate(&s)
			err := validateSettings(s)
			if err == nil || !strings.Contains(err.Error(), item.want) {
				t.Fatalf("wanted error containing %q, got %v", item.want, err)
			}
		})
	}
}

func TestManagementTokenResetInvalidatesOldKey(t *testing.T) {
	c, a := setupTest(t)
	h := dashboardHandler(c, a)
	old := c.ManagementToken
	post := httptest.NewRequest("POST", "http://monitor.example/api/management-token/reset", nil)
	post.SetBasicAuth(c.User, c.Password)
	post.Header.Set("X-CSRF-Token", a.csrf)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, post)
	if w.Code != 200 {
		t.Fatalf("reset = %d: %s", w.Code, w.Body.String())
	}
	var payload struct {
		Token string `json:"management_token"`
	}
	if err := json.NewDecoder(w.Body).Decode(&payload); err != nil || payload.Token == "" || payload.Token == old {
		t.Fatalf("reset token = %+v %v", payload, err)
	}
	stats := func(token string) int {
		r := httptest.NewRequest("GET", "http://monitor.example/api/stats", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		recorder := httptest.NewRecorder()
		h.ServeHTTP(recorder, r)
		return recorder.Code
	}
	if stats(old) != 401 {
		t.Fatal("old management key still accepted")
	}
	if stats(payload.Token) != 200 {
		t.Fatal("new management key rejected")
	}
}

func TestLegacyAgentConfigIsRejectedWithMigrationHint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.json")
	raw := `{"socks_addr":"0.0.0.0:10801","dashboard_addr":"127.0.0.1:8081","user":"u","password":"password123","http_addr":"0.0.0.0:10800","nodes":[{"region":"cf","url":"wss://example/tunnel"}]}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := loadAgentConfig(path)
	if err == nil || !strings.Contains(err.Error(), "旧版") {
		t.Fatalf("legacy config was accepted: %v", err)
	}
}

func TestLegacySettingsOverlayPreservesCredentials(t *testing.T) {
	dir := t.TempDir()
	settingsPath := filepath.Join(dir, "settings.json")
	raw := `{"user":"kept","password":"password123","routing_strategy":"quota_aware","monthly_limit_yuan":8,"nodes":[{"region":"cf","url":"wss://example/tunnel"}]}`
	if err := os.WriteFile(settingsPath, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	c := withDefaults(agentConfig{SettingsPath: settingsPath, DataDir: dir, SOCKS: "127.0.0.1:10801", Dashboard: "127.0.0.1:8081", User: "base", Password: "password123", MaxConnections: 4})
	loaded, err := readSettings(c)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.User != "kept" || loaded.Password != "password123" {
		t.Fatalf("legacy overlay lost credentials: %+v", loaded)
	}
	if loaded.Fofa.APIKey != "" || loaded.Pool.MinHealthy != 100 {
		t.Fatalf("legacy overlay produced unexpected defaults: %+v", loaded)
	}
}

func TestFOFACredentialsCanComeFromEnvironment(t *testing.T) {
	t.Setenv("FOFA_EMAIL", "env@example.com")
	t.Setenv("FOFA_API_KEY", "env-key")
	c := withDefaults(agentConfig{})
	if c.Fofa.Email != "env@example.com" || c.Fofa.APIKey != "env-key" {
		t.Fatalf("environment credentials ignored: %+v", c.Fofa)
	}
}
