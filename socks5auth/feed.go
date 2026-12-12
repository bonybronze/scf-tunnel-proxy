package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

type feedBuilder struct {
	mu          sync.Mutex
	query       string
	nodes       map[string]feedNode
	stats       feedStats
	keepAuthAny bool
}

func newFeedBuilder(query string, keepAuthAny bool) *feedBuilder {
	return &feedBuilder{
		query:       query,
		nodes:       make(map[string]feedNode),
		keepAuthAny: keepAuthAny,
	}
}

func (b *feedBuilder) setCounts(candidates, skipped int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stats.Candidates = candidates
	b.stats.Skipped = skipped
}

func (b *feedBuilder) record(r result) {
	b.mu.Lock()
	defer b.mu.Unlock()

	switch r.Status {
	case statusVerified:
		b.nodes[r.key()] = feedNode{
			Host:       r.IP,
			Port:       r.Port,
			AuthMode:   "userpass",
			Username:   r.User,
			Password:   r.Pass,
			Country:    r.Country,
			LatencyMS:  r.LatencyMS,
			VerifiedAt: r.CheckedAt,
			Canary:     r.Canary,
		}
	case statusAuthAny:
		b.stats.AuthAny++
		if b.keepAuthAny {
			b.nodes[r.key()] = feedNode{
				Host:       r.IP,
				Port:       r.Port,
				AuthMode:   "auth_any",
				Username:   r.User,
				Password:   r.Pass,
				Country:    r.Country,
				LatencyMS:  r.LatencyMS,
				VerifiedAt: r.CheckedAt,
				Canary:     r.Canary,
			}
		} else {
			delete(b.nodes, r.key())
		}
	case statusNoAuth:
		b.stats.NoAuth++
		delete(b.nodes, r.key())
	case statusAuthFail:
		b.stats.AuthFail++
		delete(b.nodes, r.key())
	case statusCanaryFail:
		b.stats.CanaryFail++
		delete(b.nodes, r.key())
	case statusError:
		b.stats.Errors++
		delete(b.nodes, r.key())
	}
}

// seed republishes nodes that were verified by an earlier run. Without it a
// restart would publish an empty feed until every candidate had been probed
// again. Seeded nodes keep their original verified_at timestamp so consumers
// can age them out on their own schedule.
func (b *feedBuilder) seed(prior map[string]priorResult) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, p := range prior {
		if p.Status != statusVerified && !(b.keepAuthAny && p.Status == statusAuthAny) {
			continue
		}
		authMode := "userpass"
		if p.Status == statusAuthAny {
			authMode = "auth_any"
		}
		b.nodes[candidateKey(p.IP, p.Port)] = feedNode{
			Host:       p.IP,
			Port:       p.Port,
			AuthMode:   authMode,
			Username:   p.User,
			Password:   p.Pass,
			Country:    p.Country,
			LatencyMS:  p.LatencyMS,
			VerifiedAt: p.CheckedAt,
			Canary:     p.Canary,
		}
	}
}

func (b *feedBuilder) statsSnapshot() feedStats {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.stats
	out.Verified = len(b.nodes)
	return out
}

func (b *feedBuilder) snapshot(now time.Time) feedDocument {
	b.mu.Lock()
	defer b.mu.Unlock()
	nodes := make([]feedNode, 0, len(b.nodes))
	for _, node := range b.nodes {
		nodes = append(nodes, node)
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].LatencyMS != nodes[j].LatencyMS {
			return nodes[i].LatencyMS < nodes[j].LatencyMS
		}
		if nodes[i].Host != nodes[j].Host {
			return nodes[i].Host < nodes[j].Host
		}
		return nodes[i].Port < nodes[j].Port
	})
	stats := b.stats
	stats.Verified = len(nodes)
	return feedDocument{
		Version:     1,
		GeneratedAt: now,
		Query:       b.query,
		Stats:       stats,
		Nodes:       nodes,
	}
}

func writeFeed(path string, doc feedDocument) error {
	if path == "-" {
		raw, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(append(raw, '\n'))
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	temp, err := os.CreateTemp(dir, ".auth-feed-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if err = temp.Chmod(0o600); err == nil {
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
	return os.Rename(name, path)
}

type resultWriter struct {
	mu      sync.Mutex
	file    *os.File
	buf     *bufio.Writer
	pending int
	closed  bool
}

func newResultWriter(path string) (*resultWriter, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &resultWriter{file: file, buf: bufio.NewWriterSize(file, 64*1024)}, nil
}

func (w *resultWriter) write(r result) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err = w.buf.Write(raw); err != nil {
		return err
	}
	if err = w.buf.WriteByte('\n'); err != nil {
		return err
	}
	w.pending++
	if w.pending >= 256 {
		w.pending = 0
		return w.buf.Flush()
	}
	return nil
}

func (w *resultWriter) flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = 0
	return w.buf.Flush()
}

func (w *resultWriter) sync() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = 0
	if err := w.buf.Flush(); err != nil {
		return err
	}
	return w.file.Sync()
}

func (w *resultWriter) close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	w.pending = 0
	if err := w.buf.Flush(); err != nil {
		return err
	}
	if err := w.file.Sync(); err != nil {
		return err
	}
	return w.file.Close()
}

type feedEventWriter struct {
	mu     sync.Mutex
	file   *os.File
	buf    *bufio.Writer
	closed bool
}

func newFeedEventWriter(path string) (*feedEventWriter, error) {
	if path == "" {
		return &feedEventWriter{}, nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &feedEventWriter{file: file, buf: bufio.NewWriterSize(file, 32*1024)}, nil
}

func (w *feedEventWriter) writeNode(r result) {
	if w.file == nil {
		return
	}
	node := feedNode{
		Host:       r.IP,
		Port:       r.Port,
		AuthMode:   "userpass",
		Username:   r.User,
		Password:   r.Pass,
		Country:    r.Country,
		LatencyMS:  r.LatencyMS,
		VerifiedAt: r.CheckedAt,
		Canary:     r.Canary,
	}
	raw, err := json.Marshal(node)
	if err != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(raw)
	w.buf.WriteByte('\n')
}

func (w *feedEventWriter) flush() {
	if w.file == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Flush()
}

func (w *feedEventWriter) close() error {
	if w.file == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if err := w.buf.Flush(); err != nil {
		return err
	}
	if err := w.file.Sync(); err != nil {
		return err
	}
	return w.file.Close()
}

type priorResult struct {
	IP        string
	Port      int
	Status    string
	Country   string
	User      string
	Pass      string
	LatencyMS int64
	Canary    string
	CheckedAt time.Time
}

func loadPriorResults(path string) (map[string]priorResult, error) {
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return map[string]priorResult{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open prior results: %w", err)
	}
	defer file.Close()

	out := make(map[string]priorResult)
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var r result
		if json.Unmarshal(line, &r) != nil || r.IP == "" || r.Port == 0 || r.CheckedAt.IsZero() {
			continue
		}
		key := r.key()
		if current, ok := out[key]; !ok || r.CheckedAt.After(current.CheckedAt) {
			out[key] = priorResult{
				IP:        r.IP,
				Port:      r.Port,
				Status:    r.Status,
				Country:   r.Country,
				User:      r.User,
				Pass:      r.Pass,
				LatencyMS: r.LatencyMS,
				Canary:    r.Canary,
				CheckedAt: r.CheckedAt,
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read prior results: %w", err)
	}
	return out, nil
}

func shouldSkip(prior priorResult, now time.Time, recheckAfter, retryFailedAfter time.Duration) bool {
	age := now.Sub(prior.CheckedAt)
	if age < 0 {
		return false
	}
	if prior.Status == statusVerified {
		return recheckAfter > 0 && age < recheckAfter
	}
	return retryFailedAfter > 0 && age < retryFailedAfter
}

// compactResults rewrites the append-only journal with only the newest record
// per node once it outgrows maxBytes. A watch process runs for weeks, so the
// journal cannot be allowed to grow without bound.
func compactResults(path string, prior map[string]priorResult, maxBytes int64) (bool, error) {
	if maxBytes <= 0 {
		return false, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if info.Size() <= maxBytes {
		return false, nil
	}

	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".results-compact-*")
	if err != nil {
		return false, err
	}
	name := temp.Name()
	committed := false
	defer func() {
		if !committed {
			os.Remove(name)
		}
	}()

	keys := make([]string, 0, len(prior))
	for key := range prior {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	buf := bufio.NewWriterSize(temp, 64*1024)
	for _, key := range keys {
		p := prior[key]
		raw, err := json.Marshal(result{
			IP:        p.IP,
			Port:      p.Port,
			Country:   p.Country,
			Status:    p.Status,
			User:      p.User,
			Pass:      p.Pass,
			LatencyMS: p.LatencyMS,
			Canary:    p.Canary,
			CheckedAt: p.CheckedAt,
		})
		if err != nil {
			temp.Close()
			return false, err
		}
		if _, err = buf.Write(raw); err != nil {
			temp.Close()
			return false, err
		}
		if err = buf.WriteByte('\n'); err != nil {
			temp.Close()
			return false, err
		}
	}
	if err = buf.Flush(); err != nil {
		temp.Close()
		return false, err
	}
	if err = temp.Sync(); err != nil {
		temp.Close()
		return false, err
	}
	if err = temp.Close(); err != nil {
		return false, err
	}
	if err = os.Chmod(name, 0o600); err != nil {
		return false, err
	}
	if err = os.Rename(name, path); err != nil {
		return false, err
	}
	committed = true
	return true, nil
}
