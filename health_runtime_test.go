package main

import (
	"context"
	"testing"
	"time"
)

func TestHealthCanaryOutageDefersEvenOneNodeWithoutFailure(t *testing.T) {
	_, a := setupTest(t)
	defer a.shutdown()
	id := addVerifiedProxy(t, a.pool, "1.1.1.1", 1080)
	a.pool.forceCheck(id)
	calls := 0
	a.canaryReachable = func(context.Context, []string, time.Duration) bool {
		calls++
		return false
	}
	a.runHealthCycle()
	view := a.pool.snapshot(time.Now())[0]
	if view.Failures != 0 || view.ConsecutiveFailures != 0 || view.LastError != "" {
		t.Fatalf("local outage was counted as proxy failure: %+v", view)
	}
	runtime := a.healthSnapshot()
	if runtime.State != "deferred" || runtime.Due != 1 || runtime.Checking != 0 || runtime.LastDirectCanaryOK == nil || *runtime.LastDirectCanaryOK {
		t.Fatalf("unexpected deferred runtime: %+v", runtime)
	}
	if calls != 1 {
		t.Fatalf("canary calls = %d", calls)
	}
	// A second cycle during the defer window neither probes the node nor
	// repeatedly taxes the already-failing local canary.
	a.pool.forceCheck(id)
	a.runHealthCycle()
	if calls != 1 {
		t.Fatalf("deferred cycle repeated the direct canary: %d", calls)
	}
	if view = a.pool.snapshot(time.Now())[0]; view.Failures != 0 {
		t.Fatalf("deferred retry recorded a proxy failure: %+v", view)
	}
}

func TestNextProbeTimeIsDeterministicAndJittered(t *testing.T) {
	now := time.Now()
	interval := 5 * time.Minute
	first := nextProbeTime(now, interval, "1.1.1.1:1080")
	if !first.Equal(nextProbeTime(now, interval, "1.1.1.1:1080")) {
		t.Fatal("jitter is not deterministic")
	}
	if first.Before(now.Add(4*time.Minute)) || first.After(now.Add(6*time.Minute)) {
		t.Fatalf("jitter outside safe bounds: %s", first)
	}
	if first.Equal(nextProbeTime(now, interval, "8.8.8.8:1080")) {
		t.Fatal("different nodes were not staggered")
	}
}
