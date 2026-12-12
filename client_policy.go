package main

import (
	"net"
	"sync"
	"time"
)

const maxTrackedClients = 2048

type clientContextKey struct{}

type clientUpstreamState struct {
	lastUpstream string
	active       int
	lastUsed     time.Time
}

// clientPolicy bounds per-client history and concurrency. It contains only
// runtime data; source addresses are never added to logs or API responses.
type clientPolicy struct {
	mu      sync.Mutex
	entries map[string]*clientUpstreamState
}

func newClientPolicy() *clientPolicy {
	return &clientPolicy{entries: make(map[string]*clientUpstreamState)}
}

func clientKeyFromAddr(address net.Addr) string {
	if address == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(address.String())
	if err != nil {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return ""
}

func (p *clientPolicy) previous(key string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if item := p.entries[key]; item != nil {
		return item.lastUpstream
	}
	return ""
}

func (p *clientPolicy) evictOldestInactiveLocked(now time.Time) bool {
	oldestKey := ""
	var oldest time.Time
	for key, item := range p.entries {
		if item.active == 0 && (oldestKey == "" || item.lastUsed.Before(oldest)) {
			oldestKey, oldest = key, item.lastUsed
		}
	}
	if oldestKey == "" {
		return false
	}
	delete(p.entries, oldestKey)
	return true
}

func (p *clientPolicy) remember(key, upstream string, now time.Time) {
	if key == "" || upstream == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	item := p.entries[key]
	if item == nil {
		if len(p.entries) >= maxTrackedClients && !p.evictOldestInactiveLocked(now) {
			return
		}
		item = &clientUpstreamState{}
		p.entries[key] = item
	}
	item.lastUpstream = upstream
	item.lastUsed = now
}

func (p *clientPolicy) acquire(key string, limit int, now time.Time) bool {
	if key == "" {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	item := p.entries[key]
	if item == nil {
		if len(p.entries) >= maxTrackedClients && !p.evictOldestInactiveLocked(now) {
			return false
		}
		item = &clientUpstreamState{}
		p.entries[key] = item
	}
	if item.active >= limit {
		return false
	}
	item.active++
	item.lastUsed = now
	return true
}

func (p *clientPolicy) release(key string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if item := p.entries[key]; item != nil {
		if item.active > 0 {
			item.active--
		}
		item.lastUsed = now
	}
}

func (p *clientPolicy) stats() (tracked, active int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, item := range p.entries {
		if item.active > 0 {
			active += item.active
		}
	}
	return len(p.entries), active
}
