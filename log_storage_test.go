package main

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestRotatingLogHardLimitAndNewestEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	w, err := openRotatingFile(path, 128, 2)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		line := fmt.Sprintf("%03d %s\n", i, strings.Repeat("x", 20))
		if _, err = w.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = w.Write(bytes.Repeat([]byte("x"), 129)); err == nil {
		t.Fatal("oversize write bypassed cap")
	}
	for _, p := range w.files() {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > 128 || info.Mode().Perm() != 0600 {
			t.Fatal("file size or permission not bounded")
		}
	}
	current, _ := os.ReadFile(path)
	if !bytes.Contains(current, []byte("029 ")) || bytes.Contains(current, []byte("000 ")) {
		t.Fatal("rotation did not retain newest data")
	}
	if err = w.setLimits(64, 1); err != nil {
		t.Fatal(err)
	}
	for _, p := range w.files() {
		info, err := os.Stat(p)
		if err != nil || info.Size() > 64 {
			t.Fatal("shrinking limit left oversize file")
		}
	}
	if _, err = os.Stat(path + ".2"); !os.IsNotExist(err) {
		t.Fatal("extra backup retained")
	}
	w.Close()
}

func TestConcurrentLogWritesRemainCompleteAndBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.log")
	w, err := openRotatingFile(path, 1024, 2)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for n := 0; n < 8; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				if _, err := w.Write([]byte(fmt.Sprintf("%02d-%03d\n", n, i))); err != nil {
					t.Error(err)
				}
			}
		}(n)
	}
	wg.Wait()
	w.Close()
	for _, p := range w.files() {
		raw, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > 1024 {
			t.Fatal("concurrent write exceeded cap")
		}
		for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
			if len(line) != 6 {
				t.Fatal("interleaved or partial line")
			}
		}
	}
}

func TestConnectionJournalRedactsAndRestoresEndedRecords(t *testing.T) {
	c := agentConfig{Password: "private-password", ManagementToken: "private-management-token", Fofa: fofaConfig{APIKey: "private-fofa-key"}}
	l := newConnectionLog(c)
	w, err := openRotatingFile(filepath.Join(t.TempDir(), "events.jsonl"), 8192, 2)
	if err != nil {
		t.Fatal(err)
	}
	l.sink = newEventSink(w, true)
	r := l.begin("client:100", "SOCKS5")
	r.target("example.com:443", "queued")
	r.attempt("1.1.1.1:1080")
	r.connected("1.1.1.1:1080")
	r.connected("1.1.1.1:1080")
	r.traffic(7, 9)
	r.finish(fmt.Errorf("%s %s %s", c.Password, c.ManagementToken, c.Fofa.APIKey))
	l.sink.Close()
	raw, err := os.ReadFile(w.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{c.Password, c.ManagementToken, c.Fofa.APIKey} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatal("secret in connection journal")
		}
	}
	lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
	if len(lines) != 2 {
		t.Fatal("connected event duplicated or terminal event missing")
	}
	restored := newConnectionLog(c)
	restored.restore(w.files())
	rows := restored.snapshot()["connections"].([]connectionEvent)
	if len(rows) != 1 || rows[0].Uploaded != 7 || rows[0].Downloaded != 9 || rows[0].Ended == nil {
		t.Fatalf("history restore failed %+v", rows)
	}
	if next := restored.begin("client:101", "SOCKS5"); next.event.ID <= r.event.ID {
		t.Fatal("restart reused journal IDs")
	}
}

func TestRuntimeOperationLogRedactsSecrets(t *testing.T) {
	c, a := setupTest(t)
	defer a.shutdown()
	c.Password = "operation-password"
	c.ManagementToken = "operation-management-token"
	c.Fofa.APIKey = "operation-fofa-key"
	a.connections.addSecrets(c)
	logs, err := startRuntimeLogs(c, a)
	if err != nil {
		t.Fatal(err)
	}
	log.Printf("test sensitive values %s %s %s", c.Password, c.ManagementToken, c.Fofa.APIKey)
	logs.Close()
	raw, err := os.ReadFile(filepath.Join(c.DataDir, "service.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{c.Password, c.ManagementToken, c.Fofa.APIKey} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("operation log leaked %q", secret)
		}
	}
	if !bytes.Contains(raw, []byte("[redacted]")) {
		t.Fatal("operation log did not apply redaction")
	}
}
