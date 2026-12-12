package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConnectionHistoryBoundedConcurrentAndRedacted(t *testing.T) {
	c := agentConfig{Password: "private-password", ManagementToken: "private-management-token", Fofa: fofaConfig{APIKey: "private-fofa-key"}}
	l := newConnectionLog(c)
	active := l.begin("client:1", "SOCKS5")
	var wg sync.WaitGroup
	for n := 0; n < 8; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 160; j++ {
				r := l.begin("client:2", "SOCKS5")
				r.target("example.com:443", "queued")
				r.attempt("1.1.1.1:1080")
				r.attemptError(fmt.Errorf("%s %s %s", c.Password, c.ManagementToken, c.Fofa.APIKey))
				r.connected("1.1.1.1:1080")
				r.traffic(3, 7)
				r.finish(nil)
				l.snapshot()
			}
		}()
	}
	wg.Wait()
	snapshot := l.snapshot()
	rows := snapshot["connections"].([]connectionEvent)
	if len(rows) != historyLimit+1 || rows[0].ID != active.event.ID {
		t.Fatal("history evicted active connection or grew unbounded")
	}
	raw, _ := json.Marshal(snapshot)
	for _, secret := range []string{c.Password, c.ManagementToken, c.Fofa.APIKey} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("snapshot leaked %q", secret)
		}
	}
}

func TestClassifyConnectionCategories(t *testing.T) {
	cases := []struct {
		target, message, want string
		attempted             bool
	}{
		{"", "Failed to read destination address: EOF", "client_disconnect", false},
		{"", "proxy authentication failed", "authentication", false},
		{"example.org:443", "上游代理 1.1.1.1:1080 连接 example.org:443 失败：目标主机不可达", "target_connect", true},
		{"example.org:443", "上游代理 1.1.1.1:1080 连接 example.org:443 失败：代理要求用户名密码认证", "upstream", true},
		{"example.org:443", "上游代理 1.1.1.1:1080 失败：代理不是 SOCKS5", "upstream", true},
		{"example.org:443", "no eligible upstream proxies: 尚未验证 10", "local_limit", true},
		{"example.org:443", "maximum active connections reached", "local_limit", true},
		{"example.org:443", "private/local or reserved target cannot be reached", "local_policy", true},
		{"example.org:25", "target port 25 is not supported by this proxy pool", "local_policy", true},
		{"example.org:443", "target rejected by configured allow/deny/port scope", "local_policy", true},
	}
	for _, item := range cases {
		e := connectionEvent{Target: item.target, Error: item.message}
		if item.attempted {
			e.Attempts = []connectionAttempt{{Region: "1.1.1.1:1080"}}
		}
		classifyConnection(&e)
		if e.ErrorCategory != item.want {
			t.Fatalf("%q: wanted %s, got %+v", item.message, item.want, e)
		}
	}
	preserved := connectionEvent{Error: "some upstream detail", ErrorCategory: "upstream", Diagnosis: "kept"}
	classifyConnection(&preserved)
	if preserved.ErrorCategory != "upstream" || preserved.Diagnosis != "kept" {
		t.Fatal("explicit category was overwritten")
	}
}

func TestTargetPolicyFailureIsScopedToProxy(t *testing.T) {
	policy := newTargetPolicy()
	address := "example.com:443"
	release, err := policy.acquire(context.Background(), address)
	if err != nil {
		t.Fatal(err)
	}
	// An upstream failure says nothing about the destination.
	release(&proxyDialError{Category: proxyCategoryConnect})
	if _, err := policy.acquire(context.Background(), address); err != nil {
		t.Fatalf("upstream failure blocked the target: %v", err)
	}
	policy.providerFailed(address, "1.1.1.1:1080")
	if !policy.providerBlocked(address, "1.1.1.1:1080") {
		t.Fatal("failed proxy was not blocked for this target")
	}
	if policy.providerBlocked(address, "8.8.8.8:1080") {
		t.Fatal("target failure leaked to another proxy")
	}
	policy.providerSucceeded(address, "1.1.1.1:1080")
	if policy.providerBlocked(address, "1.1.1.1:1080") {
		t.Fatal("successful proxy remained blocked")
	}

	other := "example.net:443"
	release, err = policy.acquire(context.Background(), other)
	if err != nil {
		t.Fatal(err)
	}
	policy.providerFailed(other, "1.1.1.1:1080")
	release(&proxyDialError{Category: proxyCategoryTarget})
	release, err = policy.acquire(context.Background(), other)
	if err != nil {
		t.Fatalf("one blocked proxy incorrectly backed off the target: %v", err)
	}
	release(nil)
	if policy.cooling() != 0 {
		t.Fatal("single target+proxy failure opened the target circuit")
	}
	for _, provider := range []string{"2.2.2.2:1080", "3.3.3.3:1080", "4.4.4.4:1080"} {
		release, err = policy.acquire(context.Background(), other)
		if err != nil {
			t.Fatal(err)
		}
		policy.providerFailed(other, provider)
		release(&proxyDialError{Category: proxyCategoryTarget})
	}
	if _, err = policy.acquire(context.Background(), other); err == nil || !strings.Contains(err.Error(), "recently failed") {
		t.Fatalf("diverse target failures did not back off: %v", err)
	}
	if policy.cooling() != 1 {
		t.Fatalf("cooling = %d", policy.cooling())
	}
}

func TestAmbiguousTargetTimeoutsDoNotOpenTargetCircuit(t *testing.T) {
	policy := newTargetPolicy()
	address := "example.org:443"
	for _, provider := range []string{"1.1.1.1:1080", "2.2.2.2:1080", "3.3.3.3:1080", "4.4.4.4:1080"} {
		release, err := policy.acquire(context.Background(), address)
		if err != nil {
			t.Fatal(err)
		}
		policy.providerFailed(address, provider, false)
		release(&proxyDialError{Category: proxyCategoryTarget, TargetAmbiguous: true})
	}
	if _, err := policy.acquire(context.Background(), address); err != nil {
		t.Fatalf("ambiguous timeouts opened the target circuit: %v", err)
	}
	if policy.cooling() != 0 {
		t.Fatal("ambiguous timeouts contributed to target circuit state")
	}
}

func TestPoolAPIAndManagementActions(t *testing.T) {
	c, a := setupTest(t)
	defer a.shutdown()
	id := addVerifiedProxy(t, a.pool, "1.1.1.1", 1080)
	h := dashboardHandler(c, a)
	get := func(path string) (int, string) {
		r := httptest.NewRequest("GET", "http://monitor.example"+path, nil)
		r.SetBasicAuth(c.User, c.Password)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	action := func(payload string) (int, string) {
		r := httptest.NewRequest("POST", "http://monitor.example/api/pool/action", strings.NewReader(payload))
		r.SetBasicAuth(c.User, c.Password)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", a.csrf)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	code, body := get("/api/pool")
	if code != 200 || !strings.Contains(body, id) || !strings.Contains(body, `"total":1`) {
		t.Fatalf("pool GET = %d %s", code, body)
	}
	if code, body := action(fmt.Sprintf(`{"id":%q,"action":"disable"}`, id)); code != 200 {
		t.Fatalf("disable = %d %s", code, body)
	}
	if view := a.pool.snapshot(time.Now())[0]; !view.Disabled {
		t.Fatal("proxy was not disabled")
	}
	if code, body := action(fmt.Sprintf(`{"id":%q,"action":"enable"}`, id)); code != 200 {
		t.Fatalf("enable = %d %s", code, body)
	}
	if code, body := action(fmt.Sprintf(`{"id":%q,"action":"check"}`, id)); code != 200 {
		t.Fatalf("check = %d %s", code, body)
	}
	if code, body := action(fmt.Sprintf(`{"id":%q,"action":"delete"}`, id)); code != 200 {
		t.Fatalf("delete = %d %s", code, body)
	}
	if a.pool.count() != 0 {
		t.Fatal("proxy was not deleted")
	}
	if code, _ := action(`{"id":"not-an-address","action":"delete"}`); code != 400 {
		t.Fatal("invalid proxy ID accepted")
	}
}

func TestPoolAPIPagination(t *testing.T) {
	c, a := setupTest(t)
	defer a.shutdown()
	for port := 1080; port < 1083; port++ {
		addVerifiedProxy(t, a.pool, "1.1.1.1", port)
	}
	get := func(path string) (int, []byte) {
		r := httptest.NewRequest("GET", "http://monitor.example"+path, nil)
		r.SetBasicAuth(c.User, c.Password)
		w := httptest.NewRecorder()
		dashboardHandler(c, a).ServeHTTP(w, r)
		return w.Code, w.Body.Bytes()
	}
	code, body := get("/api/pool?limit=1&offset=1")
	if code != 200 {
		t.Fatalf("pool page status = %d: %s", code, body)
	}
	var page struct {
		Proxies   []proxyView `json:"proxies"`
		TotalRows int         `json:"total_rows"`
		Offset    int         `json:"offset"`
		Limit     int         `json:"limit"`
		Truncated bool        `json:"truncated"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatal(err)
	}
	if page.TotalRows != 3 || page.Offset != 1 || page.Limit != 1 || !page.Truncated || len(page.Proxies) != 1 || page.Proxies[0].Port != 1081 {
		t.Fatalf("unexpected middle page: %+v", page)
	}
	code, body = get("/api/pool?limit=2&offset=99")
	if code != 200 {
		t.Fatalf("out-of-range page status = %d: %s", code, body)
	}
	page = struct {
		Proxies   []proxyView `json:"proxies"`
		TotalRows int         `json:"total_rows"`
		Offset    int         `json:"offset"`
		Limit     int         `json:"limit"`
		Truncated bool        `json:"truncated"`
	}{}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatal(err)
	}
	if page.TotalRows != 3 || page.Offset != 3 || len(page.Proxies) != 0 {
		t.Fatalf("out-of-range page was not bounded: %+v", page)
	}
}

func TestScrapeAndCheckEndpointsRespectCSRF(t *testing.T) {
	c, a := setupTest(t)
	defer a.shutdown()
	h := dashboardHandler(c, a)
	post := func(path, csrf string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "http://monitor.example"+path, nil)
		r.SetBasicAuth(c.User, c.Password)
		r.Header.Set("X-CSRF-Token", csrf)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := post("/api/actions/check", ""); w.Code != 403 {
		t.Fatal("check without CSRF accepted")
	}
	addVerifiedProxy(t, a.pool, "1.1.1.1", 1080)
	if w := post("/api/actions/check", a.csrf); w.Code != 200 {
		t.Fatalf("check = %d %s", w.Code, w.Body.String())
	}
	if err := a.triggerScrape(false); err == nil || !strings.Contains(err.Error(), "未启用") {
		t.Fatalf("automatic scrape while disabled = %v", err)
	}
	if w := post("/api/actions/scrape", a.csrf); w.Code != 400 || !strings.Contains(w.Body.String(), "请先保存") {
		t.Fatalf("manual scrape without credentials = %d %s", w.Code, w.Body.String())
	}
}

func TestSOCKS5ServerRejectsNonConnectCommands(t *testing.T) {
	c, a := setupTest(t)
	defer a.shutdown()
	listener := startSOCKSListener(t, a)
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = conn.Write([]byte{5, 1, 2})
	reply := make([]byte, 2)
	if _, err := conn.Read(reply); err != nil || reply[0] != 5 || reply[1] != 2 {
		t.Fatal("method negotiation failed")
	}
	auth := append([]byte{1, byte(len(c.User))}, []byte(c.User)...)
	auth = append(auth, byte(len(c.Password)))
	auth = append(auth, []byte(c.Password)...)
	_, _ = conn.Write(auth)
	if _, err := conn.Read(reply); err != nil || reply[0] != 1 || reply[1] != 0 {
		t.Fatal("authentication failed")
	}
	// UDP ASSOCIATE must be rejected locally without touching the pool.
	_, _ = conn.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0})
	response := make([]byte, 10)
	if _, err := conn.Read(response); err != nil || response[1] != 7 {
		t.Fatalf("UDP command reply = %x %v", response, err)
	}
	rows := a.connections.snapshot()["connections"].([]connectionEvent)
	if len(rows) != 0 {
		t.Fatalf("unsupported command polluted connection history: %+v", rows)
	}
	if a.ignoredHandshakes.Load() != 1 {
		t.Fatalf("ignored handshake count = %d", a.ignoredHandshakes.Load())
	}
}
