package main

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const collectorHeader = "link,host,ip,port,protocol,title,country,region,city,domain\n"

func writeTempCSV(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "part.csv")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadCSVCollectorHeader(t *testing.T) {
	path := writeTempCSV(t, collectorHeader+
		"http://a,1.2.3.4:1080,1.2.3.4,1080,socks5,title,US,CA,LA,\n"+
		"http://b,5.6.7.8:9050,5.6.7.8,9050,SOCKS5,title,DE,,,\n"+
		"http://c,10.0.0.1:1080,10.0.0.1,1080,socks5,title,US,,,\n"+
		"http://d,9.9.9.9:8080,9.9.9.9,8080,http,title,US,,,\n")

	var got []candidate
	if err := readCSVFile(path, func(c candidate) error {
		got = append(got, c)
		return nil
	}); err != nil {
		t.Fatalf("readCSVFile: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("candidates = %d (%v), want 2", len(got), got)
	}
	if got[0].IP != "1.2.3.4" || got[0].Port != 1080 || got[0].Country != "US" {
		t.Fatalf("unexpected first candidate: %+v", got[0])
	}
}

func TestReadCSVFallsBackToHostColumn(t *testing.T) {
	path := writeTempCSV(t, "host,port,protocol,country\n1.2.3.4:1080,1080,socks5,US\n")
	var got []candidate
	if err := readCSVFile(path, func(c candidate) error {
		got = append(got, c)
		return nil
	}); err != nil {
		t.Fatalf("readCSVFile: %v", err)
	}
	if len(got) != 1 || got[0].IP != "1.2.3.4" {
		t.Fatalf("unexpected candidates: %+v", got)
	}
}

func TestReadCSVRejectsMissingPortColumn(t *testing.T) {
	path := writeTempCSV(t, "ip,protocol\n1.2.3.4,socks5\n")
	err := readCSVFile(path, func(candidate) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "port") {
		t.Fatalf("error = %v, want a missing-port error", err)
	}
}

func TestReadCSVAcceptsLastUpdateTime(t *testing.T) {
	path := writeTempCSV(t, "ip,port,protocol,lastupdatetime\n1.2.3.4,1080,socks5,2026-01-02 03:04:05\n")
	var got []candidate
	if err := readCSVFile(path, func(c candidate) error {
		got = append(got, c)
		return nil
	}); err != nil {
		t.Fatalf("readCSVFile: %v", err)
	}
	if len(got) != 1 || got[0].LastUpdate.IsZero() {
		t.Fatalf("unexpected candidates: %+v", got)
	}
}

func TestPublicAddressFilter(t *testing.T) {
	tests := map[string]bool{
		"1.2.3.4":         true,
		"8.8.8.8":         true,
		"2001:4860::8888": true,
		"127.0.0.1":       false,
		"10.1.2.3":        false,
		"172.16.0.1":      false,
		"192.168.1.1":     false,
		"169.254.1.1":     false,
		"100.64.0.1":      false,
		"100.127.255.1":   false,
		"100.128.0.1":     true,
		"192.0.2.10":      false,
		"198.18.0.1":      false,
		"198.51.100.1":    false,
		"203.0.113.9":     false,
		"0.0.0.0":         false,
		"224.0.0.1":       false,
		"::1":             false,
		"fe80::1":         false,
	}
	for ip, want := range tests {
		if got := publicAddress(mustAddr(t, ip)); got != want {
			t.Errorf("publicAddress(%s) = %v, want %v", ip, got, want)
		}
	}
}

func TestResolveInputsAndGlobParts(t *testing.T) {
	parent := t.TempDir()
	run := filepath.Join(parent, "20261212_000000_000000")
	parts := filepath.Join(run, "parts")
	if err := os.MkdirAll(parts, 0o700); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(parts, "1_2_3_0_24.csv")
	if err := os.WriteFile(part, []byte(collectorHeader), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := resolveInputs(run)
	if err != nil {
		t.Fatalf("resolveInputs(run): %v", err)
	}
	if len(got) != 1 || got[0] != part {
		t.Fatalf("resolveInputs(run) = %v, want [%s]", got, part)
	}

	all, err := globPartFiles(parent)
	if err != nil {
		t.Fatalf("globPartFiles: %v", err)
	}
	if len(all) != 1 || all[0] != part {
		t.Fatalf("globPartFiles = %v, want [%s]", all, part)
	}

	merged := filepath.Join(run, "fofa_merged.csv")
	if err := os.WriteFile(merged, []byte(collectorHeader), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = resolveInputs(run)
	if err != nil {
		t.Fatalf("resolveInputs(merged): %v", err)
	}
	if len(got) != 1 || got[0] != merged {
		t.Fatalf("resolveInputs(merged) = %v, want [%s]", got, merged)
	}

	if _, err := resolveInputs(filepath.Join(parent, "missing")); err == nil {
		t.Fatal("expected an error for a missing input")
	}
}

func TestReadBaseQueryFromState(t *testing.T) {
	run := t.TempDir()
	state := `{"version":1,"base_query":"protocol=\"socks5\"","pending":[]}`
	if err := os.WriteFile(filepath.Join(run, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readBaseQuery(run); got != `protocol="socks5"` {
		t.Fatalf("readBaseQuery = %q", got)
	}
	if got := readBaseQuery(filepath.Join(run, "missing.json")); got != "" {
		t.Fatalf("readBaseQuery(missing) = %q, want empty", got)
	}
}

func mustAddr(t *testing.T, text string) netip.Addr {
	t.Helper()
	parsed, err := netip.ParseAddr(text)
	if err != nil {
		t.Fatalf("parse %s: %v", text, err)
	}
	return parsed
}
