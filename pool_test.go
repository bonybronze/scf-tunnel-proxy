package main

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestPool(t *testing.T, settings poolSettings) *proxyPool {
	t.Helper()
	if settings.MaxSize == 0 {
		settings.MaxSize = 50
	}
	if settings.MinHealthy == 0 {
		settings.MinHealthy = 1
	}
	if settings.MaxPerProxy == 0 {
		settings.MaxPerProxy = 2
	}
	if settings.Selection == "" {
		settings.Selection = "weighted"
	}
	pool, err := openProxyPool(filepath.Join(t.TempDir(), "pool.json"), settings, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

func addVerifiedProxy(t *testing.T, pool *proxyPool, host string, port int) string {
	t.Helper()
	now := time.Now()
	id := net.JoinHostPort(host, strconv.Itoa(port))
	pool.mu.Lock()
	if _, exists := pool.proxies[id]; !exists {
		pool.order = append(pool.order, id)
	}
	pool.proxies[id] = &upstreamProxy{
		Host: host, Port: port, Source: "fofa", Status: proxyHealthy,
		AddedAt: now, LastSeenAt: now, LastChecked: now, LastSuccess: now,
		LatencyMS: 80, NextCheck: now.Add(time.Minute),
	}
	pool.mu.Unlock()
	return id
}

func TestPoolRejectsPrivateAndDeduplicates(t *testing.T) {
	pool := newTestPool(t, poolSettings{})
	now := time.Now()
	if got := pool.addCandidate("127.0.0.1", 1080, "CN", now); got != "rejected" {
		t.Fatalf("private candidate = %s", got)
	}
	if got := pool.addCandidate("10.0.0.1", 1080, "CN", now); got != "rejected" {
		t.Fatalf("private candidate = %s", got)
	}
	if got := pool.addCandidate("1.1.1.1", 1080, "CN", now); got != "added" {
		t.Fatalf("public candidate = %s", got)
	}
	if got := pool.addCandidate("1.1.1.1", 1080, "CN", now); got != "duplicate" {
		t.Fatalf("repeat candidate = %s", got)
	}
	if pool.count() != 1 {
		t.Fatalf("pool size = %d", pool.count())
	}
}

func TestPoolPersistsAtomicFileAndReloadsHealth(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pool.json")
	settings := poolSettings{MaxSize: 10, MinHealthy: 1, MaxPerProxy: 2, Selection: "weighted", StatePath: path}
	pool, err := openProxyPool(path, settings, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	pool.addCandidate("1.1.1.1", 1080, "CN", now)
	id := net.JoinHostPort("1.1.1.1", "1080")
	pool.recordSuccess(id, 90*time.Millisecond, now.Add(time.Minute), now)
	pool.setFofaCursor(`protocol="socks5"`, 7)
	if err := pool.save(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("pool permissions = %o", info.Mode().Perm())
	}
	reloaded, err := openProxyPool(path, settings, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	summary := reloaded.summary(time.Now())
	if summary.Total != 1 || summary.Healthy != 1 || summary.Eligible != 1 {
		t.Fatalf("reloaded summary = %+v", summary)
	}
	view := reloaded.snapshot(time.Now())[0]
	if view.Status != proxyHealthy || view.LatencyMS != 90 {
		t.Fatalf("reloaded proxy = %+v", view)
	}
	if query, next := reloaded.fofaCursor(); query != `protocol="socks5"` || next != 7 {
		t.Fatalf("FOFA cursor was not preserved: query=%q next=%d", query, next)
	}
}

func TestPoolStaleHealthIsNotSelectable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pool.json")
	settings := poolSettings{MaxSize: 10, MinHealthy: 1, MaxPerProxy: 2, Selection: "weighted"}
	pool, err := openProxyPool(path, settings, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	pool.mu.Lock()
	pool.proxies["1.1.1.1:1080"] = &upstreamProxy{Host: "1.1.1.1", Port: 1080, Source: "fofa", Status: proxyHealthy, AddedAt: old, LastSeenAt: old, LastChecked: old, LastSuccess: old}
	pool.order = []string{"1.1.1.1:1080"}
	pool.mu.Unlock()
	if selected := pool.selectProxy(nil, time.Now()); selected != nil {
		t.Fatalf("stale proxy was selected: %+v", selected)
	}
	if summary := pool.summary(time.Now()); summary.Eligible != 0 || !summary.BelowTarget {
		t.Fatalf("stale summary = %+v", summary)
	}
}

func TestPoolMaxSizeEvictsAndRespectsCapacity(t *testing.T) {
	pool := newTestPool(t, poolSettings{MaxSize: 2})
	now := time.Now()
	pool.addCandidate("1.1.1.1", 1080, "CN", now)
	pool.addCandidate("8.8.8.8", 1080, "CN", now)
	pool.addCandidate("9.9.9.9", 1080, "CN", now)
	if pool.count() != 2 {
		t.Fatalf("pool exceeded max size: %d", pool.count())
	}
}

func TestPoolSelectionConcurrencyAndExclusion(t *testing.T) {
	pool := newTestPool(t, poolSettings{MaxPerProxy: 1, Selection: "round_robin"})
	addVerifiedProxy(t, pool, "1.1.1.1", 1080)
	addVerifiedProxy(t, pool, "8.8.8.8", 1080)
	now := time.Now()
	first := pool.selectProxy(nil, now)
	if first == nil {
		t.Fatal("no first selection")
	}
	second := pool.selectProxy(map[string]bool{first.ID: true}, now)
	if second == nil || second.ID == first.ID {
		t.Fatalf("exclusion failed: %+v", second)
	}
	if third := pool.selectProxy(nil, now); third != nil {
		t.Fatalf("per-proxy concurrency cap ignored: %+v", third)
	}
	pool.release(first.ID)
	if again := pool.selectProxy(nil, now); again == nil {
		t.Fatal("released proxy was not selectable")
	}
}

func TestPoolFailureBackoffSuccessAndEviction(t *testing.T) {
	pool := newTestPool(t, poolSettings{})
	id := addVerifiedProxy(t, pool, "1.1.1.1", 1080)
	now := time.Now()
	pool.recordFailure(id, proxyCategoryAuth, "auth required", now, 30*time.Second, 5*time.Minute, 2)
	view := pool.snapshot(now)[0]
	if view.Status != proxyDegraded || view.ConsecutiveFailures != 1 {
		t.Fatalf("first failure = %+v", view)
	}
	pool.recordFailure(id, proxyCategoryProtocol, "bad handshake", now, 30*time.Second, 5*time.Minute, 2)
	view = pool.snapshot(now)[0]
	if view.Status != proxyUnhealthy || view.NextCheck.Before(now.Add(59*time.Second)) {
		t.Fatalf("second failure = %+v", view)
	}
	pool.recordSuccess(id, 50*time.Millisecond, now.Add(time.Minute), now)
	view = pool.snapshot(now)[0]
	if view.Status != proxyHealthy || view.ConsecutiveFailures != 0 || view.LastError != "" {
		t.Fatalf("success did not recover proxy: %+v", view)
	}
}

func TestPoolEvictionOnlyRemovesLongDeadProxies(t *testing.T) {
	pool := newTestPool(t, poolSettings{})
	id := addVerifiedProxy(t, pool, "1.1.1.1", 1080)
	now := time.Now()
	pool.mu.Lock()
	item := pool.proxies[id]
	item.Status = proxyUnhealthy
	item.ConsecutiveFailures = 20
	item.LastSuccess = now.Add(-200 * time.Hour)
	pool.mu.Unlock()
	if removed := pool.evict(now, healthConfig{EvictAfterFailures: 12, EvictAfterHours: 168}); removed != 1 {
		t.Fatalf("removed = %d", removed)
	}
	if pool.count() != 0 {
		t.Fatal("dead proxy was retained")
	}
}

func TestPoolDisableEnableDeleteAndForceCheck(t *testing.T) {
	pool := newTestPool(t, poolSettings{})
	id := addVerifiedProxy(t, pool, "1.1.1.1", 1080)
	if !pool.setDisabled(id, true) {
		t.Fatal("disable failed")
	}
	if view := pool.snapshot(time.Now())[0]; !view.Disabled || view.Status != proxyDisabled {
		t.Fatalf("disabled view = %+v", view)
	}
	if selected := pool.selectProxy(nil, time.Now()); selected != nil {
		t.Fatal("disabled proxy was selected")
	}
	if !pool.setDisabled(id, false) {
		t.Fatal("enable failed")
	}
	if !pool.forceCheck(id) {
		t.Fatal("force check failed")
	}
	if view := pool.snapshot(time.Now())[0]; view.NextCheck.After(time.Now().Add(time.Second)) {
		t.Fatalf("force check did not schedule now: %+v", view)
	}
	if !pool.remove(id) || pool.count() != 0 {
		t.Fatal("delete failed")
	}
}

func TestPoolSummaryUsesEligibleAgainstMinimum(t *testing.T) {
	pool := newTestPool(t, poolSettings{MinHealthy: 2})
	addVerifiedProxy(t, pool, "1.1.1.1", 1080)
	pool.addCandidate("8.8.8.8", 1080, "US", time.Now())
	summary := pool.summary(time.Now())
	if summary.Healthy != 1 || summary.Eligible != 1 || !summary.BelowTarget || summary.Readiness != "degraded" {
		t.Fatalf("summary = %+v", summary)
	}
	addVerifiedProxy(t, pool, "8.8.8.8", 1080)
	summary = pool.summary(time.Now())
	if summary.Eligible != 2 || summary.BelowTarget || summary.Readiness != "ready" {
		t.Fatalf("summary = %+v", summary)
	}
}

func TestPoolCorruptFileIsBackedUpNotFatal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pool.json")
	if err := os.WriteFile(path, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	pool, err := openProxyPool(path, poolSettings{MaxSize: 10, MinHealthy: 1, MaxPerProxy: 1, Selection: "weighted"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if pool.count() != 0 {
		t.Fatal("corrupt pool was partially loaded")
	}
	matches, _ := filepath.Glob(path + ".corrupt-*")
	if len(matches) != 1 {
		t.Fatalf("corrupt backup not created: %v", matches)
	}
}

func TestPoolNeverVerifiedFailureNeverBecomesEligible(t *testing.T) {
	pool := newTestPool(t, poolSettings{MaxPerProxy: 1})
	now := time.Now()
	if got := pool.addCandidate("1.1.1.1", 1080, "CN", now); got != "added" {
		t.Fatal(got)
	}
	id := "1.1.1.1:1080"
	pool.recordFailure(id, proxyCategoryTLS, "certificate failed", now, time.Minute, 5*time.Minute, 3)
	later := now.Add(2 * time.Minute)
	view := pool.snapshot(later)[0]
	if view.Status != proxyUnknown || view.Selectable {
		t.Fatalf("never-verified view = %+v", view)
	}
	if selected := pool.selectProxy(nil, later); selected != nil {
		t.Fatalf("never-verified proxy became selectable: %+v", selected)
	}
	summary := pool.summary(later)
	if summary.Eligible != 0 || summary.Selectable != 0 {
		t.Fatalf("never-verified summary = %+v", summary)
	}
}

func TestClientSuccessDoesNotOverwriteProbeEvidence(t *testing.T) {
	pool := newTestPool(t, poolSettings{})
	now := time.Now()
	pool.addCandidate("1.1.1.1", 1080, "CN", now)
	pool.recordClientSuccess("1.1.1.1:1080", 40*time.Millisecond, now)
	if summary := pool.summary(now); summary.Eligible != 0 || summary.Selectable != 0 {
		t.Fatalf("client CONNECT admitted an unverified node: %+v", summary)
	}

	id := addVerifiedProxy(t, pool, "8.8.8.8", 1080)
	pool.recordFailure(id, proxyCategoryTLS, "TLS failed", now, time.Minute, 5*time.Minute, 3)
	before := pool.snapshot(now)[0]
	if before.ID != id {
		for _, item := range pool.snapshot(now) {
			if item.ID == id {
				before = item
			}
		}
	}
	pool.recordClientSuccess(id, 35*time.Millisecond, now.Add(time.Second))
	var after proxyView
	for _, item := range pool.snapshot(now.Add(time.Second)) {
		if item.ID == id {
			after = item
		}
	}
	if after.Status != proxyDegraded || !after.LastChecked.Equal(before.LastChecked) || !after.NextCheck.Equal(before.NextCheck) || after.LastError == "" {
		t.Fatalf("client success overwrote probe state: before=%+v after=%+v", before, after)
	}
	if after.ClientSuccesses != 1 || after.ClientLatencyMS == 0 || after.LastClientSuccess.IsZero() {
		t.Fatalf("client evidence was not recorded separately: %+v", after)
	}
}

func TestPoolCapacityProtectsVerifiedInventory(t *testing.T) {
	pool := newTestPool(t, poolSettings{MaxSize: 1})
	now := time.Now()
	id := addVerifiedProxy(t, pool, "1.1.1.1", 1080)
	if got := pool.addCandidate("8.8.8.8", 1080, "CN", now); got != "capacity_deferred" {
		t.Fatalf("healthy pool admission = %s", got)
	}
	if _, ok := pool.proxies[id]; !ok || pool.count() != 1 {
		t.Fatal("fresh healthy proxy was displaced by an unknown candidate")
	}

	pool = newTestPool(t, poolSettings{MaxSize: 2})
	healthy := addVerifiedProxy(t, pool, "1.1.1.1", 1080)
	pool.addCandidate("8.8.8.8", 1080, "CN", now)
	if got := pool.addCandidate("9.9.9.9", 1080, "CN", now); got != "added" {
		t.Fatal(got)
	}
	if _, ok := pool.proxies[healthy]; !ok {
		t.Fatal("unknown candidate displaced verified inventory instead of the old unknown row")
	}
	if _, ok := pool.proxies["8.8.8.8:1080"]; ok {
		t.Fatal("old unknown row was not replaced")
	}
}

func TestPoolSummarySeparatesSaturationFromCooldown(t *testing.T) {
	pool := newTestPool(t, poolSettings{MaxPerProxy: 1, MinHealthy: 1})
	id := addVerifiedProxy(t, pool, "1.1.1.1", 1080)
	now := time.Now()
	selected := pool.selectProxy(nil, now)
	if selected == nil {
		t.Fatal("expected selection")
	}
	summary := pool.summary(now)
	if summary.Eligible != 1 || summary.Selectable != 0 || summary.Saturated != 1 || summary.Readiness != "degraded" {
		t.Fatalf("saturated summary = %+v", summary)
	}
	if reason := pool.noEligibleReason(); !strings.Contains(reason, "并发已满") || strings.Contains(reason, "失败冷却") {
		t.Fatalf("saturation reason = %q", reason)
	}
	pool.release(id)
	if summary = pool.summary(now); summary.Selectable != 1 || summary.AvailableSlots != 1 || summary.Readiness != "ready" {
		t.Fatalf("released summary = %+v", summary)
	}
}

func TestPoolDueProtectsVerifiedBeforeExploringRecentCandidates(t *testing.T) {
	pool := newTestPool(t, poolSettings{})
	now := time.Now()
	verified := addVerifiedProxy(t, pool, "1.1.1.1", 1080)
	pool.mu.Lock()
	pool.proxies[verified].NextCheck = now
	pool.mu.Unlock()
	pool.addCandidateObserved("8.8.8.8", 1080, "CN", now.Add(-24*time.Hour), now)
	pool.addCandidateObserved("9.9.9.9", 1080, "CN", now.Add(-time.Hour), now)
	due := pool.due(now, 1)
	if len(due) != 1 || due[0].ID != verified {
		t.Fatalf("verified node was starved by unknown backlog: %+v", due)
	}
	pool.finishCheck(verified)
	pool.mu.Lock()
	pool.proxies[verified].NextCheck = now.Add(time.Hour)
	pool.mu.Unlock()
	due = pool.due(now, 1)
	if len(due) != 1 || due[0].ID != "9.9.9.9:1080" {
		t.Fatalf("newer FOFA candidate was not prioritized: %+v", due)
	}
}

func TestPoolConcurrentAccess(t *testing.T) {
	pool := newTestPool(t, poolSettings{MaxSize: 200, MaxPerProxy: 2})
	var wait sync.WaitGroup
	for i := 0; i < 16; i++ {
		wait.Add(1)
		go func(n int) {
			defer wait.Done()
			now := time.Now()
			for j := 0; j < 40; j++ {
				host := "1.1." + strconv.Itoa(n) + "." + strconv.Itoa(j)
				pool.addCandidate(host, 1080, "CN", now)
				pool.summary(now)
				pool.snapshot(now)
				if selected := pool.selectProxy(nil, now); selected != nil {
					pool.release(selected.ID)
				}
			}
		}(i)
	}
	wait.Wait()
	if pool.count() > 200 {
		t.Fatalf("pool exceeded max size: %d", pool.count())
	}
}
