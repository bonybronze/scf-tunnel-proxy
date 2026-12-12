package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseFofaResultShapes(t *testing.T) {
	cases := []struct {
		raw     string
		host    string
		port    int
		country string
		hasDate bool
		ok      bool
	}{
		{`["1.2.3.4","1080","CN","2026-01-02 03:04:05"]`, "1.2.3.4", 1080, "CN", true, true},
		{`"5.6.7.8:1081"`, "5.6.7.8", 1081, "", false, true},
		{`{"ip":"9.9.9.9","port":"1082","country":"US","lastupdatetime":"2026-01-01"}`, "9.9.9.9", 1082, "US", true, true},
		{`"not-an-address"`, "", 0, "", false, false},
		{`[]`, "", 0, "", false, false},
	}
	for _, item := range cases {
		got, ok := parseFofaResult(json.RawMessage(item.raw))
		if ok != item.ok {
			t.Fatalf("%s: ok=%t", item.raw, ok)
		}
		if !ok {
			continue
		}
		if got.Host != item.host || got.Port != item.port || got.Country != item.country || got.LastUpdate.IsZero() != !item.hasDate {
			t.Fatalf("%s: %+v", item.raw, got)
		}
	}
}

func fastFofaPaging(t *testing.T) {
	t.Helper()
	page, retry := fofaPageDelay, fofaRetryDelay
	fofaPageDelay, fofaRetryDelay = 0, 0
	t.Cleanup(func() {
		fofaPageDelay, fofaRetryDelay = page, retry
	})
}

func TestFofaSearchPaginationHeadersAndDedupe(t *testing.T) {
	fastFofaPaging(t)
	const query = `protocol="socks5" && country="CN"`
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		q := r.URL.Query()
		if q.Get("email") != "user@example.com" || q.Get("key") != "secret-key" {
			t.Errorf("credentials missing from request")
		}
		qb, _ := base64.StdEncoding.DecodeString(q.Get("qbase64"))
		if string(qb) != query {
			t.Errorf("qbase64 decoded to %q", qb)
		}
		if q.Get("fields") != "ip,port,country,lastupdatetime" {
			t.Errorf("unexpected fields %q", q.Get("fields"))
		}
		switch q.Get("page") {
		case "1":
			json.NewEncoder(w).Encode(map[string]any{
				"error": false,
				"results": []any{
					[]string{"1.2.3.4", "1080", "CN", "2026-01-01 00:00:00"},
					[]string{"1.2.3.4", "1080", "CN", "2026-01-01 00:00:00"},
				},
			})
		case "2":
			json.NewEncoder(w).Encode(map[string]any{
				"error":   false,
				"results": []any{[]string{"5.6.7.8", "1081", "CN", "2026-01-01 00:00:00"}},
			})
		default:
			json.NewEncoder(w).Encode(map[string]any{"error": false, "results": []any{}})
		}
	}))
	defer server.Close()
	f := newFofaClient()
	results, pages, err := f.search(context.Background(), fofaConfig{
		BaseURL: server.URL, Email: "user@example.com", APIKey: "secret-key", Query: query,
		PageSize: 2, MaxPages: 5, MaxResults: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if pages != 2 || len(results) != 2 || requests.Load() != 2 {
		t.Fatalf("pages=%d results=%d requests=%d", pages, len(results), requests.Load())
	}
	if results[0].Host != "1.2.3.4" || results[1].Host != "5.6.7.8" {
		t.Fatalf("unexpected results %+v", results)
	}
}

func TestFofaKeepsPartialResultsWhenALaterPageFails(t *testing.T) {
	fastFofaPaging(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			json.NewEncoder(w).Encode(map[string]any{
				"error": false,
				"results": []any{
					[]string{"1.2.3.4", "1080", "CN", "2026-01-01 00:00:00"},
					[]string{"5.6.7.8", "1081", "CN", "2026-01-01 00:00:00"},
				},
			})
			return
		}
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()
	f := newFofaClient()
	results, pages, err := f.search(context.Background(), fofaConfig{
		BaseURL: server.URL, Email: "user@example.com", APIKey: "secret-key", Query: `protocol="socks5"`,
		PageSize: 2, MaxPages: 5, MaxResults: 10,
	})
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("expected HTTP 500, got %v", err)
	}
	if pages != 1 || len(results) != 2 {
		t.Fatalf("partial results lost: pages=%d results=%d", pages, len(results))
	}
}

func TestFofaRetriesOneRateLimit(t *testing.T) {
	fastFofaPaging(t)
	var pageTwo atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			json.NewEncoder(w).Encode(map[string]any{
				"error": false,
				"results": []any{
					[]string{"1.2.3.4", "1080", "CN", "2026-01-01 00:00:00"},
					[]string{"5.6.7.8", "1081", "CN", "2026-01-01 00:00:00"},
				},
			})
			return
		}
		if pageTwo.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"error":   false,
			"results": []any{[]string{"9.9.9.9", "1082", "CN", "2026-01-01 00:00:00"}},
		})
	}))
	defer server.Close()
	f := newFofaClient()
	results, pages, err := f.search(context.Background(), fofaConfig{
		BaseURL: server.URL, Email: "user@example.com", APIKey: "secret-key", Query: `protocol="socks5"`,
		PageSize: 2, MaxPages: 5, MaxResults: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if pages != 2 || len(results) != 3 || pageTwo.Load() != 2 {
		t.Fatalf("pages=%d results=%d pageTwoRequests=%d", pages, len(results), pageTwo.Load())
	}
}

func TestFofaRotatesPageWindowWithoutIncreasingBudget(t *testing.T) {
	fastFofaPaging(t)
	var pages []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		pages = append(pages, page)
		results := []any{[]string{"1.1.1.1", "1080", "CN", "2026-01-01 00:00:00"}, []string{"2.2.2.2", "1080", "CN", "2026-01-01 00:00:00"}}
		if page == "2" {
			results = []any{[]string{"3.3.3.3", "1080", "CN", "2026-01-01 00:00:00"}}
		}
		json.NewEncoder(w).Encode(map[string]any{"error": false, "results": results})
	}))
	defer server.Close()
	f := newFofaClient()
	cfg := fofaConfig{BaseURL: server.URL, Email: "user@example.com", APIKey: "secret", Query: `protocol="socks5"`, PageSize: 2, MaxPages: 1, MaxResults: 10, TimeoutSeconds: 2}
	for i := 0; i < 3; i++ {
		if _, _, err := f.search(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(pages, ",") != "1,2,1" {
		t.Fatalf("FOFA page window did not rotate and wrap: %v", pages)
	}
}

func TestFofaCursorRestoreAndAdvanceCallback(t *testing.T) {
	f := newFofaClient()
	f.restoreCursor(`protocol="socks5"`, 7)
	if got := f.windowStart(`protocol="socks5"`); got != 7 {
		t.Fatalf("restored page = %d", got)
	}
	var query string
	var next int
	f.windowAdvance = func(q string, page int) { query, next = q, page }
	f.advanceWindow(`protocol="socks5"`, 8, false, 1)
	if query != `protocol="socks5"` || next != 8 {
		t.Fatalf("cursor callback = %q %d", query, next)
	}
}

func TestFofaCursorAdvanceFromRestoredPageDoesNotSkip(t *testing.T) {
	fastFofaPaging(t)
	var requested []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = append(requested, r.URL.Query().Get("page"))
		json.NewEncoder(w).Encode(map[string]any{"error": false, "results": []any{[]string{r.URL.Query().Get("page") + ".1.1.1", "1080", "CN", "2026-01-01 00:00:00"}}})
	}))
	defer server.Close()
	f := newFofaClient()
	const query = `protocol="socks5"`
	f.restoreCursor(query, 3)
	next := 0
	f.windowAdvance = func(_ string, page int) { next = page }
	results, pages, err := f.search(context.Background(), fofaConfig{BaseURL: server.URL, Email: "user@example.com", APIKey: "secret", Query: query, PageSize: 1, MaxPages: 2, MaxResults: 10, TimeoutSeconds: 2})
	if err != nil {
		t.Fatal(err)
	}
	if pages != 4 || len(results) != 2 || strings.Join(requested, ",") != "3,4" || next != 5 {
		t.Fatalf("restored window skipped pages: last=%d results=%d requests=%v next=%d", pages, len(results), requested, next)
	}
}

func TestFofaPaginationUsesRawRowsWhenSomeAreMalformed(t *testing.T) {
	fastFofaPaging(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		results := []any{[]string{"1.1.1.1", "1080", "CN", "2026-01-01 00:00:00"}, "not-an-address"}
		if r.URL.Query().Get("page") == "2" {
			results = []any{[]string{"2.2.2.2", "1080", "CN", "2026-01-01 00:00:00"}}
		}
		json.NewEncoder(w).Encode(map[string]any{"error": false, "results": results})
	}))
	defer server.Close()
	f := newFofaClient()
	results, pages, err := f.search(context.Background(), fofaConfig{BaseURL: server.URL, Email: "user@example.com", APIKey: "secret", Query: `protocol="socks5"`, PageSize: 2, MaxPages: 2, MaxResults: 10, TimeoutSeconds: 2})
	if err != nil {
		t.Fatal(err)
	}
	if pages != 2 || len(results) != 2 {
		t.Fatalf("malformed row prematurely stopped pagination: pages=%d results=%d", pages, len(results))
	}
}

func TestFofaFailureBackoffAndRecovery(t *testing.T) {
	f := newFofaClient()
	cfg := fofaConfig{IntervalMinutes: 120}
	for index, expected := range []time.Duration{2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 12 * time.Hour, 12 * time.Hour} {
		if !f.begin() {
			t.Fatal("scrape did not start")
		}
		f.finish(errors.New("quota exhausted"), 0, 0, 0, 0, 0, 0, cfg.IntervalMinutes)
		status := f.status(true, cfg)
		if status.FailureCount != index+1 || status.NextAttempt == nil || status.LastFinished == nil {
			t.Fatalf("failure status = %+v", status)
		}
		if got := status.NextAttempt.Sub(*status.LastFinished); got != expected {
			t.Fatalf("failure %d backoff = %s, want %s", index+1, got, expected)
		}
		if f.autoDue(cfg.IntervalMinutes, time.Now()) {
			t.Fatal("failed scrape was immediately retried")
		}
	}
	f.mu.Lock()
	f.nextAttempt = time.Now().Add(-time.Second)
	f.mu.Unlock()
	if !f.autoDue(cfg.IntervalMinutes, time.Now()) {
		t.Fatal("backoff did not expire")
	}
	if !f.begin() {
		t.Fatal("recovery scrape did not start")
	}
	f.finish(nil, 1, 1, 0, 0, 0, 1, cfg.IntervalMinutes)
	status := f.status(true, cfg)
	if status.FailureCount != 0 || status.NextAttempt != nil || status.LastSuccess == nil {
		t.Fatalf("successful scrape did not reset backoff: %+v", status)
	}
}

func TestFofaErrorsRedactURLEncodedCredentials(t *testing.T) {
	cfg := fofaConfig{Email: "user+tag@example.com", APIKey: "a/b+c=d"}
	raw := `Get "https://fofa.info/api/v1/search/all?email=user%2Btag%40example.com&key=a%2Fb%2Bc%3Dd&page=6": context deadline exceeded`
	got := sanitizeFofaText(raw, cfg)
	if !strings.Contains(got, "[redacted]") {
		t.Fatalf("redaction marker missing: %s", got)
	}
	for _, leaked := range []string{"user%2Btag", "user+tag@example.com", "a%2Fb", "a/b+c=d"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("credential %q leaked: %s", leaked, got)
		}
	}
}

func TestFofaNeverFollowsRedirects(t *testing.T) {
	var followed atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		followed.Add(1)
		json.NewEncoder(w).Encode(map[string]any{"error": false, "results": []any{}})
	}))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/leak", http.StatusFound)
	}))
	defer server.Close()
	f := newFofaClient()
	_, _, err := f.search(context.Background(), fofaConfig{
		BaseURL: server.URL, Email: "u@example.com", APIKey: "top-secret", Query: `protocol="socks5"`,
		PageSize: 10, MaxPages: 1, MaxResults: 10,
	})
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("redirect was not rejected: %v", err)
	}
	if followed.Load() != 0 {
		t.Fatal("API key was forwarded through a redirect")
	}
}

func TestFofaErrorsNeverContainCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"error":  true,
			"errmsg": "key top-secret rejected for user@example.com",
		})
	}))
	defer server.Close()
	f := newFofaClient()
	_, _, err := f.search(context.Background(), fofaConfig{
		BaseURL: server.URL, Email: "user@example.com", APIKey: "top-secret", Query: `protocol="socks5"`,
		PageSize: 10, MaxPages: 1, MaxResults: 10,
	})
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "top-secret") || strings.Contains(err.Error(), "user@example.com") {
		t.Fatalf("credential leaked: %v", err)
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("redaction marker missing: %v", err)
	}
}
