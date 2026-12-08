package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// cloudproxy is Cloudflare-only. Every selectable node is a protocol-2 Worker;
// the quota group identifies the Cloudflare account that owns the daily request
// allowance. Keeping the group explicit is what makes multi-account scheduling
// safe: two Workers from the same account must never be counted as two pools.
const cloudflareProvider = "cloudflare"

// costRates remains in the configuration and ledger for upgrade compatibility.
// Cloudflare Workers Free is always zero-rated, so node rates are ignored.
type costRates struct {
	Compute float64 `json:"compute_yuan_per_second"`
	Traffic float64 `json:"traffic_yuan_per_gb"`
	Request float64 `json:"request_yuan"`
}

func (r costRates) valid() bool {
	for _, v := range []float64{r.Compute, r.Traffic, r.Request} {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}
func (r costRates) estimate(d time.Duration, n int64) float64 {
	return math.Max(0, d.Seconds())*r.Compute + float64(n)*2*r.Traffic/(1024*1024*1024) + r.Request
}
func (r costRates) window() float64 {
	return 30*r.Compute + 2*256*1024*r.Traffic/(1024*1024*1024)
}
func defaultRates() costRates {
	return costRates{Compute: computeRate, Traffic: .8, Request: requestRate}
}

// provider is intentionally constant. A non-Cloudflare provider name is
// rejected by validateSettings during upgrade instead of being silently used.
func (n nodeConfig) provider() string { return cloudflareProvider }

func (n nodeConfig) knownProvider() bool { return true }

// Cloudflare is free. The meter still records attempts and bytes for the local
// dashboard, but no node can consume the legacy paid budget.
func (n nodeConfig) rates() costRates { return costRates{} }
func (n nodeConfig) isFree() bool     { return true }

// A quota group is one Cloudflare account. Target exclusions are scoped to the
// account, so one account hitting a Worker restriction does not remove a
// different account from the pool.
func (n nodeConfig) failureScope() string {
	return cloudflareProvider + ":" + n.quotaGroup()
}

func (n nodeConfig) quotaGroup() string {
	group := strings.TrimSpace(n.QuotaGroup)
	if group == "" {
		return cloudflareProvider
	}
	return group
}

type providerTargetError struct{ detail string }

func (e *providerTargetError) Error() string { return "Cloudflare cannot reach target: " + e.detail }

var errQuotaExhausted = errors.New("Cloudflare daily request limit reached")

type dailyUsage struct {
	Day  string `json:"utc_day"`
	Used int    `json:"used"`
}
type dailyQuota struct {
	mu     sync.Mutex
	path   string
	groups map[string]dailyUsage
	now    func() time.Time
}

func openDailyQuota(path string) (*dailyQuota, error) {
	q := &dailyQuota{path: path, groups: make(map[string]dailyUsage), now: time.Now}
	raw, e := os.ReadFile(path)
	if e != nil && !os.IsNotExist(e) {
		return nil, e
	}
	if e == nil && json.Unmarshal(raw, &q.groups) != nil {
		return nil, fmt.Errorf("invalid Cloudflare daily quota ledger")
	}
	if q.groups == nil {
		q.groups = make(map[string]dailyUsage)
	}
	return q, nil
}
func (q *dailyQuota) available(group string, limit int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	s := q.groups[group]
	return limit > 0 && (s.Day != q.now().UTC().Format("2006-01-02") || s.Used < limit)
}

// used returns today's conservative attempt count for one Cloudflare account.
func (q *dailyQuota) used(group string) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	s := q.groups[group]
	if s.Day != q.now().UTC().Format("2006-01-02") {
		return 0
	}
	return s.Used
}

// remaining is the local headroom for one account. It is an entry-side
// estimate, not the account's remaining Cloudflare allowance.
func (q *dailyQuota) remaining(group string, limit int) int {
	if limit <= 0 {
		return 0
	}
	left := limit - q.used(group)
	if left < 0 {
		return 0
	}
	return left
}

func (q *dailyQuota) reserve(group string, limit int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	day := q.now().UTC().Format("2006-01-02")
	old := q.groups[group]
	s := old
	if s.Day != day {
		s = dailyUsage{Day: day}
	}
	if limit <= 0 || s.Used >= limit {
		return fmt.Errorf("%w for %s; no new Worker attempts", errQuotaExhausted, group)
	}
	s.Used++
	q.groups[group] = s
	raw, e := json.Marshal(q.groups)
	if e != nil {
		return e
	}
	if e = os.WriteFile(q.path+".tmp", raw, 0600); e == nil {
		e = os.Rename(q.path+".tmp", q.path)
	}
	if e != nil {
		q.groups[group] = old
		return fmt.Errorf("cannot persist Cloudflare quota; cloud request not started")
	}
	return nil
}
func (q *dailyQuota) snapshot() map[string]dailyUsage {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make(map[string]dailyUsage)
	day := q.now().UTC().Format("2006-01-02")
	for group, s := range q.groups {
		if s.Day != day {
			s = dailyUsage{Day: day}
		}
		out[group] = s
	}
	return out
}
func quotaPath(c agentConfig) string {
	return filepath.Join(filepath.Dir(c.Ledger), "provider-daily-usage.json")
}
