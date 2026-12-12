package main

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"math/rand"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	proxyUnknown   = "unknown"
	proxyHealthy   = "healthy"
	proxyDegraded  = "degraded"
	proxyUnhealthy = "unhealthy"
	proxyDisabled  = "disabled"
)

type upstreamProxy struct {
	Host                    string    `json:"host"`
	Port                    int       `json:"port"`
	Country                 string    `json:"country,omitempty"`
	Source                  string    `json:"source"`
	SourceUpdatedAt         time.Time `json:"source_updated_at,omitempty"`
	Status                  string    `json:"status"`
	Disabled                bool      `json:"disabled,omitempty"`
	AddedAt                 time.Time `json:"added_at"`
	LastSeenAt              time.Time `json:"last_seen_at"`
	LastChecked             time.Time `json:"last_checked,omitempty"`
	LastSuccess             time.Time `json:"last_success,omitempty"`
	LastFailure             time.Time `json:"last_failure,omitempty"`
	Successes               uint64    `json:"successes"`
	Failures                uint64    `json:"failures"`
	ConsecutiveFailures     int       `json:"consecutive_failures"`
	LatencyMS               int64     `json:"latency_ms,omitempty"`
	LastError               string    `json:"last_error,omitempty"`
	LastErrorCategory       string    `json:"last_error_category,omitempty"`
	NextCheck               time.Time `json:"next_check,omitempty"`
	BlockedUntil            time.Time `json:"blocked_until,omitempty"`
	ClientSuccesses         uint64    `json:"client_successes"`
	ClientFailures          uint64    `json:"client_failures"`
	ClientTargetFailures    uint64    `json:"client_target_failures"`
	ClientLatencyMS         int64     `json:"client_latency_ms,omitempty"`
	LastClientSuccess       time.Time `json:"last_client_success,omitempty"`
	LastClientFailure       time.Time `json:"last_client_failure,omitempty"`
	LastClientTargetFailure time.Time `json:"last_client_target_failure,omitempty"`

	active   int
	checking bool
}

func (p *upstreamProxy) id() string { return net.JoinHostPort(p.Host, strconv.Itoa(p.Port)) }

type proxyView struct {
	ID                      string    `json:"id"`
	Host                    string    `json:"host"`
	Port                    int       `json:"port"`
	Country                 string    `json:"country,omitempty"`
	Source                  string    `json:"source"`
	SourceUpdatedAt         time.Time `json:"source_updated_at,omitempty"`
	Status                  string    `json:"status"`
	Disabled                bool      `json:"disabled"`
	Checking                bool      `json:"checking"`
	Selectable              bool      `json:"selectable"`
	SelectionBlockReason    string    `json:"selection_block_reason,omitempty"`
	Successes               uint64    `json:"successes"`
	Failures                uint64    `json:"failures"`
	ConsecutiveFailures     int       `json:"consecutive_failures"`
	LatencyMS               int64     `json:"latency_ms,omitempty"`
	Active                  int       `json:"active"`
	LastError               string    `json:"last_error,omitempty"`
	LastErrorCategory       string    `json:"last_error_category,omitempty"`
	AddedAt                 time.Time `json:"added_at"`
	LastSeenAt              time.Time `json:"last_seen_at"`
	LastChecked             time.Time `json:"last_checked,omitempty"`
	LastSuccess             time.Time `json:"last_success,omitempty"`
	LastFailure             time.Time `json:"last_failure,omitempty"`
	NextCheck               time.Time `json:"next_check,omitempty"`
	BlockedUntil            time.Time `json:"blocked_until,omitempty"`
	ClientSuccesses         uint64    `json:"client_successes"`
	ClientFailures          uint64    `json:"client_failures"`
	ClientTargetFailures    uint64    `json:"client_target_failures"`
	ClientLatencyMS         int64     `json:"client_latency_ms,omitempty"`
	LastClientSuccess       time.Time `json:"last_client_success,omitempty"`
	LastClientFailure       time.Time `json:"last_client_failure,omitempty"`
	LastClientTargetFailure time.Time `json:"last_client_target_failure,omitempty"`
}

type poolSummary struct {
	Total          int        `json:"total"`
	Healthy        int        `json:"healthy"`
	Degraded       int        `json:"degraded"`
	Unhealthy      int        `json:"unhealthy"`
	Unknown        int        `json:"unknown"`
	Disabled       int        `json:"disabled"`
	Eligible       int        `json:"eligible"`
	Selectable     int        `json:"selectable"`
	Cooling        int        `json:"cooling"`
	Stale          int        `json:"stale"`
	Saturated      int        `json:"saturated"`
	Checking       int        `json:"checking"`
	AvailableSlots int        `json:"available_slots"`
	LatencyP50MS   int64      `json:"latency_p50_ms"`
	LatencyP90MS   int64      `json:"latency_p90_ms"`
	SourceNetworks int        `json:"source_networks"`
	MinHealthy     int        `json:"min_healthy"`
	BelowTarget    bool       `json:"below_target"`
	Readiness      string     `json:"readiness"`
	LastChecked    *time.Time `json:"last_checked,omitempty"`
}

type selectedProxy struct {
	ID              string
	Host            string
	Port            int
	Country         string
	LatencyMS       int64
	ClientLatencyMS int64
}

type poolFile struct {
	Version      int             `json:"version"`
	UpdatedAt    time.Time       `json:"updated_at"`
	FofaQuery    string          `json:"fofa_query,omitempty"`
	FofaNextPage int             `json:"fofa_next_page,omitempty"`
	Proxies      []upstreamProxy `json:"proxies"`
}

type proxyPool struct {
	mu          sync.RWMutex
	saveMu      sync.Mutex
	path        string
	maxSize     int
	minHealthy  int
	maxPerProxy int
	selection   string
	staleAfter  time.Duration
	proxies     map[string]*upstreamProxy
	order       []string
	index       int
	now         func() time.Time
	rng         *rand.Rand
	dirty       bool
	lastSaveErr string
	fofaQuery   string
	fofaNext    int
}

func openProxyPool(path string, settings poolSettings, staleAfter time.Duration) (*proxyPool, error) {
	p := &proxyPool{
		path:        path,
		maxSize:     settings.MaxSize,
		minHealthy:  settings.MinHealthy,
		maxPerProxy: settings.MaxPerProxy,
		selection:   settings.Selection,
		staleAfter:  staleAfter,
		proxies:     make(map[string]*upstreamProxy),
		now:         time.Now,
		rng:         rand.New(rand.NewSource(time.Now().UnixNano())),
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	var file poolFile
	if err = json.Unmarshal(raw, &file); err != nil {
		corrupt := path + ".corrupt-" + p.now().UTC().Format("20060102T150405Z")
		if renameErr := os.Rename(path, corrupt); renameErr != nil {
			return nil, fmt.Errorf("代理池状态文件损坏且无法备份：%v", err)
		}
		log.Printf("proxy_pool_corrupt path=%s backup=%s error=%q", path, corrupt, err)
		return p, nil
	}
	now := p.now()
	p.fofaQuery = file.FofaQuery
	p.fofaNext = file.FofaNextPage
	for i := range file.Proxies {
		item := file.Proxies[i]
		host, e := normalizeProxyHost(item.Host)
		if e != nil || item.Port < 1 || item.Port > 65535 {
			continue
		}
		item.Host = host
		item.Source = "fofa"
		if item.Status != proxyHealthy && item.Status != proxyDegraded && item.Status != proxyUnhealthy && item.Status != proxyUnknown && item.Status != proxyDisabled {
			item.Status = proxyUnknown
		}
		if item.Disabled {
			item.Status = proxyDisabled
		}
		if item.AddedAt.IsZero() {
			item.AddedAt = now
		}
		if item.LastSeenAt.IsZero() {
			item.LastSeenAt = item.AddedAt
		}
		if (item.Status == proxyHealthy || item.Status == proxyDegraded) && (item.LastChecked.IsZero() || now.Sub(item.LastChecked) > staleAfter) {
			item.Status = proxyUnknown
		}
		if item.NextCheck.IsZero() || item.NextCheck.Before(now) {
			item.NextCheck = now
		}
		item.active = 0
		item.checking = false
		id := item.id()
		if _, exists := p.proxies[id]; exists {
			continue
		}
		p.proxies[id] = &item
		p.order = append(p.order, id)
	}
	p.trimLocked(now)
	return p, nil
}

func normalizeProxyHost(host string) (string, error) {
	host = strings.TrimSpace(host)
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return "", fmt.Errorf("代理地址必须是 IP")
	}
	addr = addr.Unmap()
	if !publicTargetIP(net.IP(addr.AsSlice())) {
		return "", fmt.Errorf("代理地址不是公网地址")
	}
	return addr.String(), nil
}

func (p *proxyPool) configure(settings poolSettings, staleAfter time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.maxSize = settings.MaxSize
	p.minHealthy = settings.MinHealthy
	p.maxPerProxy = settings.MaxPerProxy
	p.selection = settings.Selection
	p.staleAfter = staleAfter
	p.trimLocked(p.now())
}

func (p *proxyPool) fofaCursor() (string, int) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.fofaQuery, p.fofaNext
}

func (p *proxyPool) setFofaCursor(query string, next int) {
	if next < 1 {
		next = 1
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fofaQuery != query || p.fofaNext != next {
		p.fofaQuery, p.fofaNext = query, next
		p.dirty = true
	}
}

func (p *proxyPool) addCandidate(host string, port int, country string, now time.Time) string {
	return p.addCandidateObserved(host, port, country, time.Time{}, now)
}

func (p *proxyPool) addCandidateObserved(host string, port int, country string, sourceUpdated time.Time, now time.Time) string {
	host, err := normalizeProxyHost(host)
	if err != nil || port < 1 || port > 65535 {
		return "rejected"
	}
	country = strings.TrimSpace(country)
	if len(country) > 64 {
		country = country[:64]
	}
	id := net.JoinHostPort(host, strconv.Itoa(port))
	p.mu.Lock()
	defer p.mu.Unlock()
	if existing, ok := p.proxies[id]; ok {
		existing.LastSeenAt = now
		if existing.Country == "" {
			existing.Country = country
		}
		if sourceUpdated.After(existing.SourceUpdatedAt) {
			existing.SourceUpdatedAt = sourceUpdated
		}
		p.dirty = true
		return "duplicate"
	}
	if len(p.proxies) >= p.maxSize && !p.evictOneLocked(now) {
		return "capacity_deferred"
	}
	item := &upstreamProxy{
		Host: host, Port: port, Country: country, Source: "fofa", SourceUpdatedAt: sourceUpdated,
		Status: proxyUnknown, AddedAt: now, LastSeenAt: now, NextCheck: now,
	}
	p.proxies[id] = item
	p.order = append(p.order, id)
	p.dirty = true
	return "added"
}

func (p *proxyPool) trimLocked(now time.Time) {
	if len(p.proxies) <= p.maxSize {
		return
	}
	for len(p.proxies) > p.maxSize {
		if !p.evictOneLocked(now) {
			break
		}
	}
}

// evictOneLocked removes only entries whose replacement cannot reduce the
// verified inventory. Fresh healthy/degraded nodes are never displaced by an
// unverified FOFA candidate. Known failures and old never-verified rows leave
// first; FOFA recency breaks ties within the unknown exploration backlog.
func (p *proxyPool) evictOneLocked(now time.Time) bool {
	worst := ""
	var worstScore float64
	for id, item := range p.proxies {
		if item.Disabled || item.active > 0 || item.checking {
			continue
		}
		score := 0.0
		switch item.Status {
		case proxyUnhealthy:
			score = 5 + math.Min(float64(item.ConsecutiveFailures), 100)/100
		case proxyUnknown:
			score = 3
		case proxyDegraded:
			if !item.LastSuccess.IsZero() && !item.LastChecked.IsZero() && now.Sub(item.LastChecked) <= p.staleAfter {
				continue
			}
			score = 2
		case proxyHealthy:
			if !item.LastSuccess.IsZero() && !item.LastChecked.IsZero() && now.Sub(item.LastChecked) <= p.staleAfter {
				continue
			}
			score = 1
		default:
			score = 4
		}
		age := now.Sub(item.LastSuccess)
		if item.LastSuccess.IsZero() {
			age = now.Sub(item.AddedAt)
			if !item.SourceUpdatedAt.IsZero() {
				// Older FOFA observations are less useful when choosing which
				// unexplored candidate to replace, but are never health evidence.
				score += math.Min(now.Sub(item.SourceUpdatedAt).Hours()/24, 365) / 10
			}
		}
		score += math.Min(age.Hours()/24, 365) / 100
		if worst == "" || score > worstScore {
			worst, worstScore = id, score
		}
	}
	if worst == "" {
		return false
	}
	p.removeLocked(worst)
	return true
}

func (p *proxyPool) removeLocked(id string) {
	delete(p.proxies, id)
	for i, key := range p.order {
		if key == id {
			p.order = append(p.order[:i], p.order[i+1:]...)
			break
		}
	}
	if len(p.order) == 0 {
		p.index = 0
	} else {
		p.index %= len(p.order)
	}
	p.dirty = true
}

func (p *proxyPool) remove(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.proxies[id]; !ok {
		return false
	}
	p.removeLocked(id)
	return true
}

func (p *proxyPool) setDisabled(id string, disabled bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	item, ok := p.proxies[id]
	if !ok {
		return false
	}
	item.Disabled = disabled
	if disabled {
		item.Status = proxyDisabled
	} else {
		item.Status = proxyUnknown
		item.ConsecutiveFailures = 0
		item.BlockedUntil = time.Time{}
		item.NextCheck = p.now()
	}
	p.dirty = true
	return true
}

func (p *proxyPool) forceCheck(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	item, ok := p.proxies[id]
	if !ok || item.Disabled {
		return false
	}
	item.NextCheck = p.now()
	p.dirty = true
	return true
}

func (p *proxyPool) forceCheckAll() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	n := 0
	for _, item := range p.proxies {
		if item.Disabled {
			continue
		}
		item.NextCheck = now
		n++
	}
	if n > 0 {
		p.dirty = true
	}
	return n
}

func (p *proxyPool) forceCheckPending() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	n := 0
	for _, item := range p.proxies {
		if item.Disabled || item.Status != proxyUnknown {
			continue
		}
		item.NextCheck = now
		n++
	}
	if n > 0 {
		p.dirty = true
	}
	return n
}

type dueProxy struct {
	ID   string
	Host string
	Port int
}

func (p *proxyPool) due(now time.Time, limit int) []dueProxy {
	p.mu.Lock()
	defer p.mu.Unlock()
	type candidate struct {
		id            string
		score         int
		next          time.Time
		sourceUpdated time.Time
	}
	var candidates []candidate
	for id, item := range p.proxies {
		if item.Disabled || item.checking || item.NextCheck.After(now) {
			continue
		}
		score := 0
		switch item.Status {
		case proxyHealthy, proxyDegraded:
			// Protect proven inventory before spending capacity on exploration.
			score = 0
		case proxyUnknown:
			score = 1
		default:
			score = 2
		}
		candidates = append(candidates, candidate{id: id, score: score, next: item.NextCheck, sourceUpdated: item.SourceUpdatedAt})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score < candidates[j].score
		}
		if candidates[i].score == 1 && !candidates[i].sourceUpdated.Equal(candidates[j].sourceUpdated) {
			return candidates[i].sourceUpdated.After(candidates[j].sourceUpdated)
		}
		if !candidates[i].next.Equal(candidates[j].next) {
			return candidates[i].next.Before(candidates[j].next)
		}
		return candidates[i].id < candidates[j].id
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	out := make([]dueProxy, 0, len(candidates))
	for _, c := range candidates {
		item := p.proxies[c.id]
		item.checking = true
		out = append(out, dueProxy{ID: c.id, Host: item.Host, Port: item.Port})
	}
	return out
}

func (p *proxyPool) finishCheck(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if item := p.proxies[id]; item != nil {
		item.checking = false
	}
}

func (p *proxyPool) recordCheckSuccess(id string, latency time.Duration, next, now time.Time) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	item := p.proxies[id]
	if item == nil {
		return ""
	}
	old := item.Status
	item.Successes++
	item.ConsecutiveFailures = 0
	item.Status = proxyHealthy
	item.LastChecked = now
	item.LastSuccess = now
	item.BlockedUntil = time.Time{}
	item.LastError = ""
	item.LastErrorCategory = ""
	item.NextCheck = next
	item.LatencyMS = ewmaLatency(item.LatencyMS, latency)
	p.dirty = true
	return old
}

func (p *proxyPool) recordFailure(id, category, message string, now time.Time, cooldown, maxBackoff time.Duration, threshold int) string {
	return p.recordFailureEvidence(id, category, message, now, cooldown, maxBackoff, threshold, true)
}

func (p *proxyPool) recordFailureEvidence(id, category, message string, now time.Time, cooldown, maxBackoff time.Duration, threshold int, probe bool) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	item := p.proxies[id]
	if item == nil {
		return ""
	}
	old := item.Status
	item.Failures++
	item.ConsecutiveFailures++
	switch {
	case item.LastSuccess.IsZero() && item.ConsecutiveFailures < threshold:
		// A failed first probe is not evidence that an untested proxy can be
		// used later. Only a full successful probe admits a node to selection.
		item.Status = proxyUnknown
	case item.ConsecutiveFailures >= threshold:
		item.Status = proxyUnhealthy
	default:
		item.Status = proxyDegraded
	}
	delay := cooldown
	for i := 1; i < item.ConsecutiveFailures && delay < maxBackoff; i++ {
		delay *= 2
	}
	if delay > maxBackoff {
		delay = maxBackoff
	}
	if probe {
		item.LastChecked = now
	}
	item.LastFailure = now
	item.LastError = truncateError(message)
	item.LastErrorCategory = category
	item.BlockedUntil = now.Add(delay)
	item.NextCheck = now.Add(delay)
	p.dirty = true
	return old
}

func (p *proxyPool) recordClientProxyFailure(id, category, message string, now time.Time, cooldown, maxBackoff time.Duration, threshold int) string {
	p.mu.Lock()
	if item := p.proxies[id]; item != nil {
		item.ClientFailures++
		item.LastClientFailure = now
	}
	p.mu.Unlock()
	return p.recordFailureEvidence(id, category, message, now, cooldown, maxBackoff, threshold, false)
}

func (p *proxyPool) recordClientTargetFailure(id string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if item := p.proxies[id]; item != nil {
		// Destination failures are scoped to target+proxy. They must not lower
		// the proxy's global client reliability score or full-probe health.
		item.ClientTargetFailures++
		item.LastClientTargetFailure = now
		p.dirty = true
	}
}

// recordClientSuccess records CONNECT-only evidence for ranking. It deliberately
// does not refresh full-probe health, clear probe failures, or postpone the next
// certificate-validating TLS check.
func (p *proxyPool) recordClientSuccess(id string, latency time.Duration, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	item := p.proxies[id]
	if item == nil {
		return
	}
	item.ClientSuccesses++
	item.LastClientSuccess = now
	item.ClientLatencyMS = ewmaLatency(item.ClientLatencyMS, latency)
	p.dirty = true
}

func (p *proxyPool) deferChecks(ids []string, delay time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	for _, id := range ids {
		if item := p.proxies[id]; item != nil {
			item.NextCheck = now.Add(delay)
			item.checking = false
		}
	}
	p.dirty = true
}

func ewmaLatency(old int64, sample time.Duration) int64 {
	value := sample.Milliseconds()
	if value < 1 {
		value = 1
	}
	if old <= 0 {
		return value
	}
	return int64(float64(old)*0.7 + float64(value)*0.3)
}

func truncateError(message string) string {
	if len(message) > 512 {
		return message[:512] + "…"
	}
	return message
}

func (p *proxyPool) release(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if item := p.proxies[id]; item != nil && item.active > 0 {
		item.active--
	}
}

func (p *proxyPool) eligible(item *upstreamProxy, now time.Time) bool {
	if item.Disabled || item.LastSuccess.IsZero() || (item.Status != proxyHealthy && item.Status != proxyDegraded) {
		return false
	}
	if now.Before(item.BlockedUntil) {
		return false
	}
	if item.LastChecked.IsZero() || now.Sub(item.LastChecked) > p.staleAfter {
		return false
	}
	return true
}

func proxySelectionWeight(item *upstreamProxy, now time.Time) float64 {
	probeRate := (float64(item.Successes) + 1) / (float64(item.Successes+item.Failures) + 2)
	latency := float64(item.ClientLatencyMS)
	if latency < 1 {
		latency = float64(item.LatencyMS)
	}
	if latency < 1 {
		latency = 1000
	}
	clientFactor := 1.0
	if item.ClientSuccesses+item.ClientFailures > 0 {
		clientRate := (float64(item.ClientSuccesses) + 1) / (float64(item.ClientSuccesses+item.ClientFailures) + 2)
		clientFactor = 0.5 + clientRate
	}
	weight := probeRate * probeRate * clientFactor / (0.2 + latency/500)
	if item.Status == proxyDegraded {
		weight *= 0.35
	}
	if item.active > 0 {
		weight /= 1 + float64(item.active)
	}
	if !item.LastClientSuccess.IsZero() && now.Sub(item.LastClientSuccess) < 10*time.Minute {
		weight *= 1.15
	}
	if weight < 0.001 {
		return 0.001
	}
	return weight
}

func (p *proxyPool) selectProxy(exclude map[string]bool, now time.Time) *selectedProxy {
	p.mu.Lock()
	defer p.mu.Unlock()
	var candidates []*upstreamProxy
	for _, item := range p.proxies {
		if exclude[item.id()] || item.active >= p.maxPerProxy || !p.eligible(item, now) {
			continue
		}
		candidates = append(candidates, item)
	}
	if len(candidates) == 0 {
		return nil
	}
	var chosen *upstreamProxy
	if p.selection == "round_robin" {
		for i := 0; i < len(p.order); i++ {
			index := (p.index + i) % len(p.order)
			item := p.proxies[p.order[index]]
			if item == nil || exclude[p.order[index]] || item.active >= p.maxPerProxy || !p.eligible(item, now) {
				continue
			}
			chosen = item
			p.index = (index + 1) % len(p.order)
			break
		}
	} else {
		total := 0.0
		weights := make([]float64, len(candidates))
		for i, item := range candidates {
			weight := proxySelectionWeight(item, now)
			weights[i] = weight
			total += weight
		}
		pick := p.rng.Float64() * total
		for i, item := range candidates {
			pick -= weights[i]
			if pick <= 0 {
				chosen = item
				break
			}
		}
		if chosen == nil {
			chosen = candidates[len(candidates)-1]
		}
	}
	if chosen == nil {
		return nil
	}
	chosen.active++
	return &selectedProxy{ID: chosen.id(), Host: chosen.Host, Port: chosen.Port, Country: chosen.Country, LatencyMS: chosen.LatencyMS, ClientLatencyMS: chosen.ClientLatencyMS}
}

func (p *proxyPool) recordSuccess(id string, latency time.Duration, next, now time.Time) string {
	return p.recordCheckSuccess(id, latency, next, now)
}

func (p *proxyPool) noEligibleReason() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	now := p.now()
	disabled, unhealthy, stale, cooling, saturated, unknown := 0, 0, 0, 0, 0, 0
	for _, item := range p.proxies {
		switch {
		case item.Disabled:
			disabled++
		case item.LastSuccess.IsZero():
			unknown++
		case item.Status != proxyHealthy && item.Status != proxyDegraded:
			unhealthy++
		case item.LastChecked.IsZero() || now.Sub(item.LastChecked) > p.staleAfter:
			stale++
		case now.Before(item.BlockedUntil):
			cooling++
		case item.active >= p.maxPerProxy:
			saturated++
		}
	}
	total := len(p.proxies)
	if total == 0 {
		return "代理池为空；请启用 FOFA 抓取或立即抓取候选"
	}
	var reasons []string
	for _, part := range []struct {
		count int
		text  string
	}{{disabled, "已停用"}, {unknown, "尚未通过完整验证"}, {unhealthy, "故障"}, {stale, "健康状态过期"}, {cooling, "失败冷却中"}, {saturated, "并发已满"}} {
		if part.count > 0 {
			reasons = append(reasons, fmt.Sprintf("%s %d", part.text, part.count))
		}
	}
	if len(reasons) == 0 {
		return "当前无满足条件的上游，请稍后重试"
	}
	return strings.Join(reasons, "；")
}

func percentileLatency(values []int64, percentile float64) int64 {
	if len(values) == 0 {
		return 0
	}
	index := int(float64(len(values)-1) * percentile)
	return values[index]
}

func (p *proxyPool) summary(now time.Time) poolSummary {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := poolSummary{Total: len(p.proxies), MinHealthy: p.minHealthy}
	var last time.Time
	var latencies []int64
	networks := make(map[string]struct{})
	for _, item := range p.proxies {
		if item.checking {
			out.Checking++
		}
		if now.Before(item.BlockedUntil) {
			out.Cooling++
		}
		if item.Disabled {
			out.Disabled++
			continue
		}
		switch item.Status {
		case proxyHealthy:
			out.Healthy++
		case proxyDegraded:
			out.Degraded++
		case proxyUnhealthy:
			out.Unhealthy++
		default:
			out.Unknown++
		}
		if !item.LastSuccess.IsZero() && (item.Status == proxyHealthy || item.Status == proxyDegraded) &&
			(item.LastChecked.IsZero() || now.Sub(item.LastChecked) > p.staleAfter) {
			out.Stale++
		}
		if p.eligible(item, now) {
			out.Eligible++
			if item.LatencyMS > 0 {
				latencies = append(latencies, item.LatencyMS)
			}
			if addr, err := netip.ParseAddr(item.Host); err == nil {
				bits := 24
				if addr.Unmap().Is6() {
					bits = 48
				}
				networks[netip.PrefixFrom(addr.Unmap(), bits).Masked().String()] = struct{}{}
			}
			if item.active >= p.maxPerProxy {
				out.Saturated++
			} else {
				out.Selectable++
				out.AvailableSlots += p.maxPerProxy - item.active
			}
		}
		if item.LastChecked.After(last) {
			last = item.LastChecked
		}
	}
	if !last.IsZero() {
		out.LastChecked = &last
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	out.LatencyP50MS = percentileLatency(latencies, 0.50)
	out.LatencyP90MS = percentileLatency(latencies, 0.90)
	out.SourceNetworks = len(networks)
	out.BelowTarget = out.Selectable < p.minHealthy
	switch {
	case out.Selectable >= p.minHealthy:
		out.Readiness = "ready"
	case out.Healthy > 0 || out.Degraded > 0:
		out.Readiness = "degraded"
	default:
		out.Readiness = "blocked"
	}
	return out
}

func (p *proxyPool) selectionBlockReason(item *upstreamProxy, now time.Time) string {
	switch {
	case item.Disabled:
		return "已手动停用"
	case item.LastSuccess.IsZero():
		return "尚未通过完整 TLS 验证"
	case item.Status != proxyHealthy && item.Status != proxyDegraded:
		return "连续失败，等待恢复探测"
	case now.Before(item.BlockedUntil):
		return "失败冷却中"
	case item.LastChecked.IsZero() || now.Sub(item.LastChecked) > p.staleAfter:
		return "完整验证已过期，等待重新探测"
	case item.active >= p.maxPerProxy:
		return "单节点并发已满"
	default:
		return ""
	}
}

func (p *proxyPool) snapshot(now time.Time) []proxyView {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]proxyView, 0, len(p.proxies))
	for _, item := range p.proxies {
		selectable := p.eligible(item, now) && item.active < p.maxPerProxy
		out = append(out, proxyView{
			ID: item.id(), Host: item.Host, Port: item.Port, Country: item.Country,
			Source: item.Source, SourceUpdatedAt: item.SourceUpdatedAt, Status: item.Status, Disabled: item.Disabled,
			Checking: item.checking, Selectable: selectable, SelectionBlockReason: p.selectionBlockReason(item, now),
			Successes: item.Successes, Failures: item.Failures,
			ConsecutiveFailures: item.ConsecutiveFailures, LatencyMS: item.LatencyMS,
			Active: item.active, LastError: item.LastError, LastErrorCategory: item.LastErrorCategory,
			AddedAt: item.AddedAt, LastSeenAt: item.LastSeenAt, LastChecked: item.LastChecked,
			LastSuccess: item.LastSuccess, LastFailure: item.LastFailure, NextCheck: item.NextCheck,
			BlockedUntil: item.BlockedUntil, ClientSuccesses: item.ClientSuccesses,
			ClientFailures: item.ClientFailures, ClientTargetFailures: item.ClientTargetFailures,
			ClientLatencyMS: item.ClientLatencyMS, LastClientSuccess: item.LastClientSuccess,
			LastClientFailure: item.LastClientFailure, LastClientTargetFailure: item.LastClientTargetFailure,
		})
	}
	priority := func(status string) int {
		switch status {
		case proxyHealthy:
			return 0
		case proxyDegraded:
			return 1
		case proxyUnknown:
			return 2
		case proxyUnhealthy:
			return 3
		default:
			return 4
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if priority(out[i].Status) != priority(out[j].Status) {
			return priority(out[i].Status) < priority(out[j].Status)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (p *proxyPool) evict(now time.Time, cfg healthConfig) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	removed := 0
	for id, item := range p.proxies {
		if item.Disabled || item.active > 0 || item.checking || item.Status != proxyUnhealthy ||
			item.ConsecutiveFailures < cfg.EvictAfterFailures {
			continue
		}
		last := item.LastSuccess
		if last.IsZero() {
			last = item.AddedAt
		}
		if now.Sub(last) < time.Duration(cfg.EvictAfterHours)*time.Hour {
			continue
		}
		p.removeLocked(id)
		removed++
	}
	return removed
}

func (p *proxyPool) save() error {
	p.saveMu.Lock()
	defer p.saveMu.Unlock()
	p.mu.RLock()
	file := poolFile{Version: 1, UpdatedAt: p.now(), FofaQuery: p.fofaQuery, FofaNextPage: p.fofaNext, Proxies: make([]upstreamProxy, 0, len(p.proxies))}
	for _, item := range p.proxies {
		file.Proxies = append(file.Proxies, *item)
	}
	p.mu.RUnlock()
	raw, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(p.path), ".pool-")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if err = temp.Chmod(0600); err == nil {
		_, err = temp.Write(raw)
	}
	if err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(name, p.path); err != nil {
		return err
	}
	p.mu.Lock()
	p.dirty = false
	p.lastSaveErr = ""
	p.mu.Unlock()
	return nil
}

func (p *proxyPool) flushLoop(ctxDone <-chan struct{}) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctxDone:
			_ = p.save()
			return
		case <-ticker.C:
			p.mu.RLock()
			dirty := p.dirty
			p.mu.RUnlock()
			if dirty {
				if err := p.save(); err != nil {
					p.mu.Lock()
					p.lastSaveErr = err.Error()
					p.mu.Unlock()
					log.Printf("proxy_pool_save_failed error=%q", err)
				}
			}
		}
	}
}

func (p *proxyPool) saveError() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.lastSaveErr
}

func (p *proxyPool) count() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.proxies)
}
