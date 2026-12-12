package main

import (
	"time"
)

// healthRuntimeStatus makes background maintenance observable without
// confusing scheduled work, in-flight probes, and completed probe evidence.
type healthRuntimeStatus struct {
	State               string     `json:"state"`
	CycleStartedAt      *time.Time `json:"cycle_started_at,omitempty"`
	CycleFinishedAt     *time.Time `json:"cycle_finished_at,omitempty"`
	Due                 int        `json:"due"`
	Checking            int        `json:"checking"`
	LastSucceeded       int        `json:"last_succeeded"`
	LastFailed          int        `json:"last_failed"`
	LastEvicted         int        `json:"last_evicted"`
	DeferUntil          *time.Time `json:"defer_until,omitempty"`
	DeferReason         string     `json:"defer_reason,omitempty"`
	LastDirectCanaryAt  *time.Time `json:"last_direct_canary_at,omitempty"`
	LastDirectCanaryOK  *bool      `json:"last_direct_canary_ok,omitempty"`
	LastDirectCanaryErr string     `json:"last_direct_canary_error,omitempty"`
}

func healthTime(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	copy := value
	return &copy
}

func (a *agent) healthSnapshot() healthRuntimeStatus {
	a.healthMu.RLock()
	defer a.healthMu.RUnlock()
	out := a.healthRuntime
	out.State = a.healthRuntime.State
	if out.State == "" {
		out.State = "idle"
	}
	return out
}

func (a *agent) healthBegin(due int) {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	now := time.Now()
	a.healthRuntime.State = "running"
	a.healthRuntime.CycleStartedAt = healthTime(now)
	a.healthRuntime.Due = due
	a.healthRuntime.Checking = 0
	a.healthRuntime.LastSucceeded = 0
	a.healthRuntime.LastFailed = 0
	a.healthRuntime.DeferUntil = nil
	a.healthRuntime.DeferReason = ""
}

func (a *agent) healthBaseline() {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	a.healthRuntime.State = "baseline"
	a.healthRuntime.Checking = 0
}

func (a *agent) healthProbing(due int) {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	a.healthRuntime.State = "running"
	a.healthRuntime.Checking = due
}

func (a *agent) healthProbeDone(succeeded bool) {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	if a.healthRuntime.Checking > 0 {
		a.healthRuntime.Checking--
	}
	if succeeded {
		a.healthRuntime.LastSucceeded++
	} else {
		a.healthRuntime.LastFailed++
	}
}

func (a *agent) healthFinish(evicted int) {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	a.healthRuntime.State = "idle"
	a.healthRuntime.CycleFinishedAt = healthTime(time.Now())
	a.healthRuntime.Checking = 0
	a.healthRuntime.LastEvicted = evicted
}

func (a *agent) healthIdle(evicted int) {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	now := time.Now()
	a.healthRuntime.State = "idle"
	a.healthRuntime.CycleStartedAt = healthTime(now)
	a.healthRuntime.CycleFinishedAt = healthTime(now)
	a.healthRuntime.Due = 0
	a.healthRuntime.Checking = 0
	a.healthRuntime.LastEvicted = evicted
}

func (a *agent) healthDisabled() {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	a.healthRuntime.State = "disabled"
	a.healthRuntime.Checking = 0
	a.healthRuntime.CycleFinishedAt = healthTime(time.Now())
}

func (a *agent) healthDeferred(count int, delay time.Duration, reason string) {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	now := time.Now()
	a.healthRuntime.State = "deferred"
	a.healthRuntime.CycleFinishedAt = healthTime(now)
	a.healthRuntime.Due = count
	a.healthRuntime.Checking = 0
	a.healthRuntime.DeferUntil = healthTime(now.Add(delay))
	a.healthRuntime.DeferReason = reason
}

func (a *agent) healthDeferRemaining() time.Duration {
	a.healthMu.RLock()
	defer a.healthMu.RUnlock()
	if a.healthRuntime.State != "deferred" || a.healthRuntime.DeferUntil == nil {
		return 0
	}
	remaining := time.Until(*a.healthRuntime.DeferUntil)
	if remaining < 0 {
		return 0
	}
	return remaining
}

func (a *agent) directCanaryFresh() bool {
	a.healthMu.RLock()
	defer a.healthMu.RUnlock()
	return a.healthRuntime.LastDirectCanaryOK != nil && *a.healthRuntime.LastDirectCanaryOK &&
		a.healthRuntime.LastDirectCanaryAt != nil && time.Since(*a.healthRuntime.LastDirectCanaryAt) < time.Minute
}

func (a *agent) recordDirectCanary(ok bool) {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	a.healthRuntime.LastDirectCanaryAt = healthTime(time.Now())
	value := ok
	a.healthRuntime.LastDirectCanaryOK = &value
	if ok {
		a.healthRuntime.LastDirectCanaryErr = ""
	} else {
		a.healthRuntime.LastDirectCanaryErr = "服务器直连所有 TLS 金丝雀均失败"
	}
}

func (a *agent) wakeHealth() {
	select {
	case a.healthWake <- struct{}{}:
	default:
	}
}
