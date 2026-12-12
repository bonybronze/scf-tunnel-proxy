package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func sampleResult() result {
	return result{
		IP:        "1.2.3.4",
		Port:      1080,
		Country:   "US",
		Status:    statusVerified,
		User:      "admin",
		Pass:      "admin",
		LatencyMS: 120,
		Canary:    "www.cloudflare.com:443",
		CheckedAt: time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC),
	}
}

func TestFeedRecordsVerifiedNode(t *testing.T) {
	feed := newFeedBuilder(`protocol="socks5"`, false)
	feed.record(sampleResult())
	feed.setCounts(10, 2)

	doc := feed.snapshot(time.Now())
	if doc.Stats.Verified != 1 || len(doc.Nodes) != 1 {
		t.Fatalf("stats = %+v, nodes = %d", doc.Stats, len(doc.Nodes))
	}
	if doc.Stats.Candidates != 10 || doc.Stats.Skipped != 2 {
		t.Fatalf("counts = %+v", doc.Stats)
	}
	node := doc.Nodes[0]
	if node.Host != "1.2.3.4" || node.AuthMode != "userpass" ||
		node.Username != "admin" || node.Password != "admin" {
		t.Fatalf("node = %+v", node)
	}
	if doc.Query != `protocol="socks5"` || doc.Version != 1 {
		t.Fatalf("document = %+v", doc)
	}
}

func TestFeedExcludesAuthAnyByDefault(t *testing.T) {
	r := sampleResult()
	r.Status = statusAuthAny

	feed := newFeedBuilder("", false)
	feed.record(r)
	if doc := feed.snapshot(time.Now()); len(doc.Nodes) != 0 || doc.Stats.AuthAny != 1 {
		t.Fatalf("stats = %+v, nodes = %d", doc.Stats, len(doc.Nodes))
	}

	kept := newFeedBuilder("", true)
	kept.record(r)
	doc := kept.snapshot(time.Now())
	if len(doc.Nodes) != 1 || doc.Nodes[0].AuthMode != "auth_any" {
		t.Fatalf("nodes = %+v", doc.Nodes)
	}
}

func TestFeedRemovesNodeAfterFailedRecheck(t *testing.T) {
	feed := newFeedBuilder("", false)
	feed.record(sampleResult())
	if len(feed.snapshot(time.Now()).Nodes) != 1 {
		t.Fatal("verified node missing")
	}

	r := sampleResult()
	r.Status = statusCanaryFail
	r.CheckedAt = r.CheckedAt.Add(time.Hour)
	feed.record(r)

	doc := feed.snapshot(time.Now())
	if len(doc.Nodes) != 0 {
		t.Fatalf("nodes = %+v, want none", doc.Nodes)
	}
	if doc.Stats.CanaryFail != 1 {
		t.Fatalf("canary_fail = %d", doc.Stats.CanaryFail)
	}
}

func TestFeedSeedKeepsPublishedNodes(t *testing.T) {
	prior := map[string]priorResult{
		"1.2.3.4:1080": {
			IP:        "1.2.3.4",
			Port:      1080,
			Status:    statusVerified,
			Country:   "US",
			User:      "root",
			Pass:      "root",
			LatencyMS: 90,
			Canary:    "example.com:443",
			CheckedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		},
		"5.6.7.8:1080": {
			IP:        "5.6.7.8",
			Port:      1080,
			Status:    statusAuthFail,
			CheckedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		},
	}

	feed := newFeedBuilder("", false)
	feed.seed(prior)

	doc := feed.snapshot(time.Now())
	if len(doc.Nodes) != 1 {
		t.Fatalf("nodes = %+v, want only the verified node", doc.Nodes)
	}
	if doc.Nodes[0].Username != "root" || doc.Nodes[0].VerifiedAt.IsZero() {
		t.Fatalf("node = %+v", doc.Nodes[0])
	}
}

func TestWriteFeedIsAtomicAndPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "auth-feed.json")
	doc := feedDocument{
		Version:     1,
		GeneratedAt: time.Now().UTC().Truncate(time.Second),
		Stats:       feedStats{Verified: 1},
		Nodes:       []feedNode{{Host: "1.2.3.4", Port: 1080, AuthMode: "userpass"}},
	}
	if err := writeFeed(path, doc); err != nil {
		t.Fatalf("writeFeed: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var back feedDocument
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal feed: %v", err)
	}
	if len(back.Nodes) != 1 || back.Nodes[0].Host != "1.2.3.4" {
		t.Fatalf("round trip = %+v", back)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("feed mode = %o, want 600", perm)
	}
}

func TestResultWriterRoundTripKeepsLatest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "results.ndjson")
	writer, err := newResultWriter(path)
	if err != nil {
		t.Fatalf("newResultWriter: %v", err)
	}

	first := sampleResult()
	first.Status = statusAuthFail
	first.User, first.Pass = "", ""
	second := sampleResult()
	second.CheckedAt = second.CheckedAt.Add(2 * time.Hour)

	if err := writer.write(first); err != nil {
		t.Fatal(err)
	}
	if err := writer.write(second); err != nil {
		t.Fatal(err)
	}
	if err := writer.close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := writer.close(); err != nil {
		t.Fatalf("second close: %v", err)
	}

	prior, err := loadPriorResults(path)
	if err != nil {
		t.Fatalf("loadPriorResults: %v", err)
	}
	entry, ok := prior["1.2.3.4:1080"]
	if !ok {
		t.Fatalf("missing prior entry: %+v", prior)
	}
	if entry.Status != statusVerified || entry.User != "admin" || entry.Pass != "admin" {
		t.Fatalf("entry = %+v", entry)
	}
	if !entry.CheckedAt.Equal(second.CheckedAt) {
		t.Fatalf("checked_at = %v, want %v", entry.CheckedAt, second.CheckedAt)
	}

	missing, err := loadPriorResults(filepath.Join(t.TempDir(), "absent.ndjson"))
	if err != nil || len(missing) != 0 {
		t.Fatalf("missing file: %v %+v", err, missing)
	}
}

func TestShouldSkip(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	verified := priorResult{Status: statusVerified, CheckedAt: now.Add(-time.Hour)}
	failed := priorResult{Status: statusAuthFail, CheckedAt: now.Add(-time.Hour)}
	future := priorResult{Status: statusVerified, CheckedAt: now.Add(time.Hour)}

	tests := []struct {
		name           string
		prior          priorResult
		now            time.Time
		recheck, retry time.Duration
		want           bool
	}{
		{"fresh verified", verified, now, 24 * time.Hour, 168 * time.Hour, true},
		{"stale verified", verified, now.Add(30 * time.Hour), 24 * time.Hour, 168 * time.Hour, false},
		{"fresh failure", failed, now, 24 * time.Hour, 168 * time.Hour, true},
		{"stale failure", failed, now.Add(200 * time.Hour), 24 * time.Hour, 168 * time.Hour, false},
		{"recheck disabled", verified, now, 0, 168 * time.Hour, false},
		{"retry disabled", failed, now, 24 * time.Hour, 0, false},
		{"clock skew", future, now, 24 * time.Hour, 168 * time.Hour, false},
	}
	for _, tc := range tests {
		if got := shouldSkip(tc.prior, tc.now, tc.recheck, tc.retry); got != tc.want {
			t.Errorf("%s: shouldSkip = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestFeederRequeuesPublishedNodes(t *testing.T) {
	checkedAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	prior := map[string]priorResult{
		"1.2.3.4:1080": {IP: "1.2.3.4", Port: 1080, Status: statusVerified, User: "admin", Pass: "admin", CheckedAt: checkedAt},
	}
	var read, skipped atomic.Int64
	feeder := newFeeder(prior, false, 24*time.Hour, 168*time.Hour, &read, &skipped)

	now := checkedAt.Add(25 * time.Hour)
	due := feeder.dueRecheck(now, 24*time.Hour)
	if len(due) != 1 || due[0].IP != "1.2.3.4" {
		t.Fatalf("due = %+v", due)
	}
	if again := feeder.dueRecheck(now.Add(time.Minute), 24*time.Hour); len(again) != 0 {
		t.Fatalf("node requeued twice: %+v", again)
	}

	feeder.observe(result{IP: "1.2.3.4", Port: 1080, Status: statusCanaryFail, CheckedAt: now})
	if due := feeder.dueRecheck(now.Add(48*time.Hour), 24*time.Hour); len(due) != 0 {
		t.Fatalf("failed node still queued: %+v", due)
	}
}

func TestFeederOfferSkipsRecentlyVerified(t *testing.T) {
	now := time.Now()
	prior := map[string]priorResult{
		"1.2.3.4:1080": {IP: "1.2.3.4", Port: 1080, Status: statusVerified, CheckedAt: now.Add(-time.Hour)},
	}
	var read, skipped atomic.Int64
	feeder := newFeeder(prior, false, 24*time.Hour, 168*time.Hour, &read, &skipped)
	jobs := make(chan candidate, 1)

	if err := feeder.offer(t.Context(), candidate{IP: "1.2.3.4", Port: 1080}, jobs); err != nil {
		t.Fatalf("offer: %v", err)
	}
	select {
	case cand := <-jobs:
		t.Fatalf("unexpected job: %+v", cand)
	default:
	}
	if read.Load() != 1 || skipped.Load() != 1 {
		t.Fatalf("read = %d, skipped = %d", read.Load(), skipped.Load())
	}

	if err := feeder.offer(t.Context(), candidate{IP: "1.2.3.4", Port: 1080}, jobs); err != nil {
		t.Fatalf("duplicate offer: %v", err)
	}
	if read.Load() != 1 {
		t.Fatalf("duplicate candidate was counted again: %d", read.Load())
	}
}

func TestCompactResultsKeepsLatestPerNode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "results.ndjson")
	writer, err := newResultWriter(path)
	if err != nil {
		t.Fatalf("newResultWriter: %v", err)
	}

	superseded := sampleResult()
	superseded.Status = statusAuthFail
	superseded.User, superseded.Pass = "", ""
	latest := sampleResult()
	latest.CheckedAt = latest.CheckedAt.Add(time.Hour)
	other := sampleResult()
	other.IP = "5.6.7.8"
	other.Port = 9050

	for _, r := range []result{superseded, other, latest} {
		if err := writer.write(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.close(); err != nil {
		t.Fatal(err)
	}

	prior, err := loadPriorResults(path)
	if err != nil {
		t.Fatalf("loadPriorResults: %v", err)
	}
	compacted, err := compactResults(path, prior, 1)
	if err != nil {
		t.Fatalf("compactResults: %v", err)
	}
	if !compacted {
		t.Fatal("expected the oversized journal to be compacted")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if lines := bytes.Count(raw, []byte("\n")); lines != 2 {
		t.Fatalf("journal lines = %d, want 2\n%s", lines, raw)
	}

	again, err := loadPriorResults(path)
	if err != nil {
		t.Fatalf("loadPriorResults after compaction: %v", err)
	}
	if entry := again["1.2.3.4:1080"]; entry.Status != statusVerified || entry.User != "admin" {
		t.Fatalf("entry = %+v", entry)
	}
	if _, ok := again["5.6.7.8:9050"]; !ok {
		t.Fatalf("unrelated node was dropped: %+v", again)
	}

	compacted, err = compactResults(path, again, 1<<20)
	if err != nil || compacted {
		t.Fatalf("small journal was compacted: %v %v", compacted, err)
	}
	if compacted, err := compactResults(filepath.Join(t.TempDir(), "absent.ndjson"), nil, 1); err != nil || compacted {
		t.Fatalf("missing journal: %v %v", compacted, err)
	}
}
