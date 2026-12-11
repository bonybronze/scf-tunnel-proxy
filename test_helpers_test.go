package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// setupTest builds a local agent with private targets allowed. Health and FOFA
// loops are not started; tests drive dialing and checking directly.
func setupTest(t *testing.T) (agentConfig, *agent) {
	t.Helper()
	dir := t.TempDir()
	c := withDefaults(agentConfig{
		SettingsPath:   filepath.Join(dir, "settings.json"),
		DataDir:        dir,
		SOCKS:          "127.0.0.1:0",
		Dashboard:      "127.0.0.1:0",
		User:           "user",
		Password:       "password123",
		MaxConnections: 8,
		Pool: poolSettings{
			StatePath:   filepath.Join(dir, "pool.json"),
			MaxSize:     100,
			MinHealthy:  1,
			MaxPerProxy: 4,
			Selection:   "weighted",
		},
		Fofa: fofaConfig{
			BaseURL:           "https://fofa.info",
			Query:             `protocol="socks5"`,
			PageSize:          10,
			MaxPages:          1,
			MaxResults:        10,
			IntervalMinutes:   60,
			MinRefreshMinutes: 1,
			TimeoutSeconds:    5,
		},
		Health: healthConfig{
			IntervalSeconds:    60,
			TimeoutSeconds:     5,
			Concurrency:        4,
			Canaries:           []string{"example.com:443"},
			FailureThreshold:   2,
			CooldownSeconds:    30,
			MaxBackoffSeconds:  300,
			EvictAfterFailures: 10,
			EvictAfterHours:    168,
		},
	})
	c.ManagementToken = strings.Repeat("m", 32)
	a, err := newAgent(c)
	if err != nil {
		t.Fatal(err)
	}
	a.allowPrivate = true
	return c, a
}

func editableSettings(a *agent) runtimeSettings { return settingsFrom(a.config()) }
