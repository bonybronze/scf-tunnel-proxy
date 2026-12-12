package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type options struct {
	Input            string
	Credentials      string
	Output           string
	FeedNDJSON       string
	Results          string
	ResultsMaxBytes  int64
	QueryLabel       string
	Concurrency      int
	Rate             int
	DialTimeout      time.Duration
	AuthTimeout      time.Duration
	CanaryTimeout    time.Duration
	Canaries         []string
	MaxCreds         int
	RecheckAfter     time.Duration
	RetryFailedAfter time.Duration
	KeepAuthAny      bool
	Verbose          bool
	Watch            bool
	WatchInterval    time.Duration
	FeedInterval     time.Duration
}

type stringList []string

func (s *stringList) String() string {
	return strings.Join(*s, ",")
}

func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func main() {
	opts, err := parseOptions()
	if err != nil {
		fmt.Fprintln(os.Stderr, "socks5auth:", err)
		os.Exit(2)
	}
	if err := run(opts); err != nil {
		fmt.Fprintln(os.Stderr, "socks5auth:", err)
		os.Exit(1)
	}
}

func parseOptions() (options, error) {
	var opts options
	var canaries stringList

	flag.StringVar(&opts.Input, "input", "", "fofa_merged.csv, parts directory, or CIDR run directory (required)")
	flag.StringVar(&opts.Credentials, "credentials", "", "ordered username:password file; built-in list when empty")
	flag.StringVar(&opts.Output, "output", "auth-feed.json", "merged authenticated-node feed; use - for stdout")
	flag.StringVar(&opts.FeedNDJSON, "feed-ndjson", "", "append-only verified-node event stream; empty disables")
	flag.StringVar(&opts.Results, "results", "results.ndjson", "append-only probe results used for resume")
	flag.Int64Var(&opts.ResultsMaxBytes, "results-max-bytes", 512<<20, "compact the result journal to one row per node above this size; 0 disables")
	flag.StringVar(&opts.QueryLabel, "query-label", "", "optional FOFA query label for the feed; read from state.json when empty")
	flag.IntVar(&opts.Concurrency, "concurrency", 400, "parallel node probes")
	flag.IntVar(&opts.Rate, "rate", 400, "maximum new connections per second; 0 disables pacing")
	flag.DurationVar(&opts.DialTimeout, "dial-timeout", 3*time.Second, "TCP dial timeout per connection")
	flag.DurationVar(&opts.AuthTimeout, "auth-timeout", 2*time.Second, "SOCKS5 greeting and authentication timeout")
	flag.DurationVar(&opts.CanaryTimeout, "canary-timeout", 5*time.Second, "CONNECT and TLS canary timeout")
	flag.Var(&canaries, "canary", "canary host:port for CONNECT + TLS verification (repeatable)")
	flag.IntVar(&opts.MaxCreds, "max-creds", 6, "maximum credential pairs sprayed per node")
	flag.DurationVar(&opts.RecheckAfter, "recheck-after", 24*time.Hour, "skip verified nodes checked within this window; 0 always rechecks")
	flag.DurationVar(&opts.RetryFailedAfter, "retry-failed-after", 168*time.Hour, "skip failed nodes checked within this window; 0 always retries")
	flag.BoolVar(&opts.KeepAuthAny, "keep-auth-any", false, "include proxies that accept any credential (excluded by default)")
	flag.BoolVar(&opts.Verbose, "verbose", false, "log each verified node")
	flag.BoolVar(&opts.Watch, "watch", false, "watch -input for new parts/*.csv files and keep publishing the feed")
	flag.DurationVar(&opts.WatchInterval, "watch-interval", 5*time.Second, "directory scan interval in watch mode")
	flag.DurationVar(&opts.FeedInterval, "feed-interval", 30*time.Second, "feed publication interval")

	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "socks5auth discovers authenticated SOCKS5 nodes from a fofa-cidr-collector CSV.\n\n")
		fmt.Fprintf(flag.CommandLine.Output(), "One-shot:\n  socks5auth -input cidr_results/<run> -output auth-feed.json\n\n")
		fmt.Fprintf(flag.CommandLine.Output(), "Continuous:\n  socks5auth -watch -input cidr_results -output auth-feed.json\n\nFlags:\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if strings.TrimSpace(opts.Input) == "" {
		return opts, fmt.Errorf("-input is required")
	}
	if len(canaries) == 0 {
		canaries = stringList{"www.cloudflare.com:443", "example.com:443"}
	}
	opts.Canaries = canaries
	if opts.Concurrency < 1 || opts.Concurrency > 10000 {
		return opts, fmt.Errorf("-concurrency must be between 1 and 10000")
	}
	if opts.Rate < 0 {
		return opts, fmt.Errorf("-rate must be zero or positive")
	}
	if opts.MaxCreds < 1 || opts.MaxCreds > 64 {
		return opts, fmt.Errorf("-max-creds must be between 1 and 64")
	}
	if opts.DialTimeout <= 0 || opts.AuthTimeout <= 0 || opts.CanaryTimeout <= 0 {
		return opts, fmt.Errorf("timeouts must be positive")
	}
	if opts.RecheckAfter < 0 || opts.RetryFailedAfter < 0 {
		return opts, fmt.Errorf("recheck windows must be zero or positive")
	}
	if opts.WatchInterval <= 0 || opts.FeedInterval <= 0 {
		return opts, fmt.Errorf("watch and feed intervals must be positive")
	}
	for _, canary := range opts.Canaries {
		host, port, err := net.SplitHostPort(canary)
		if err != nil || host == "" || port == "" {
			return opts, fmt.Errorf("invalid canary %q: expected host:port", canary)
		}
	}
	return opts, nil
}

func run(opts options) error {
	creds, err := loadCredentials(opts.Credentials, opts.MaxCreds)
	if err != nil {
		return err
	}

	var files []string
	if opts.Watch {
		info, err := os.Stat(opts.Input)
		if err != nil {
			return fmt.Errorf("read watch directory: %w", err)
		}
		if !info.IsDir() {
			return fmt.Errorf("-watch requires -input to be a directory")
		}
	} else {
		files, err = resolveInputs(opts.Input)
		if err != nil {
			return err
		}
	}

	query := strings.TrimSpace(opts.QueryLabel)
	if query == "" {
		query = readBaseQuery(opts.Input)
	}
	prior, err := loadPriorResults(opts.Results)
	if err != nil {
		return err
	}
	if compacted, err := compactResults(opts.Results, prior, opts.ResultsMaxBytes); err != nil {
		return fmt.Errorf("compact results: %w", err)
	} else if compacted {
		log.Printf("compacted results journal path=%s nodes=%d", opts.Results, len(prior))
	}
	writer, err := newResultWriter(opts.Results)
	if err != nil {
		return err
	}
	defer writer.close()
	feedEvents, err := newFeedEventWriter(opts.FeedNDJSON)
	if err != nil {
		return err
	}
	defer feedEvents.close()

	feed := newFeedBuilder(query, opts.KeepAuthAny)
	feed.seed(prior)
	limiter := newLimiter(opts.Rate)
	defer limiter.close()

	socks := socksOptions{
		network:       "tcp",
		dialTimeout:   opts.DialTimeout,
		authTimeout:   opts.AuthTimeout,
		canaryTimeout: opts.CanaryTimeout,
		canaries:      opts.Canaries,
		limiter:       limiter,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Publish seeded nodes immediately so a restart does not leave the feed
	// empty while the first new candidates are still being probed.
	if err := writeFeed(opts.Output, feed.snapshot(time.Now())); err != nil {
		return err
	}

	jobs := make(chan candidate, 1024)
	results := make(chan result, 1024)
	var candidatesRead atomic.Int64
	var candidatesSkipped atomic.Int64
	var probesDone atomic.Int64
	feeder := newFeeder(prior, opts.KeepAuthAny, opts.RecheckAfter, opts.RetryFailedAfter, &candidatesRead, &candidatesSkipped)

	var readerErr error
	var readerErrMu sync.Mutex
	setReaderErr := func(err error) {
		readerErrMu.Lock()
		if readerErr == nil {
			readerErr = err
		}
		readerErrMu.Unlock()
	}

	go func() {
		defer close(jobs)
		if opts.Watch {
			err := watchParts(ctx, opts.Input, opts.WatchInterval, feeder, jobs)
			if err != nil && !errors.Is(err, context.Canceled) {
				setReaderErr(err)
				stop()
			}
			return
		}
		err := forEachCandidate(files, func(cand candidate) error {
			return feeder.offer(ctx, cand, jobs)
		})
		if err != nil && !errors.Is(err, context.Canceled) {
			setReaderErr(err)
			stop()
		}
	}()

	var workers sync.WaitGroup
	for i := 0; i < opts.Concurrency; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for cand := range jobs {
				if ctx.Err() != nil {
					return
				}
				results <- probeCandidate(ctx, cand, creds, socks)
			}
		}()
	}
	go func() {
		workers.Wait()
		close(results)
	}()

	// In watch mode the collector may already be finished, so no new CSV will
	// ever re-offer a published node. Requeue published nodes on their own
	// schedule to keep the feed honest instead of permanently stale.
	if opts.Watch {
		go recheckLoop(ctx, feeder, jobs, opts.RecheckAfter)
	}

	mode := "oneshot"
	if opts.Watch {
		mode = "watch"
	}
	log.Printf("start mode=%s input=%s credentials=%d concurrency=%d rate=%d/s canaries=%s",
		mode, opts.Input, len(creds), opts.Concurrency, opts.Rate, strings.Join(opts.Canaries, ","))

	lastLog := time.Now()
	feedTicker := time.NewTicker(opts.FeedInterval)
	defer feedTicker.Stop()

	publish := func(now time.Time) {
		feed.setCounts(int(candidatesRead.Load()), int(candidatesSkipped.Load()))
		if err := writeFeed(opts.Output, feed.snapshot(now)); err != nil {
			log.Printf("write feed: %v", err)
		}
	}

	// Publish on a timer instead of only after a result so the feed's
	// generated_at keeps proving liveness while the queue is idle.
loop:
	for {
		select {
		case r, ok := <-results:
			if !ok {
				break loop
			}
			if err := writer.write(r); err != nil {
				log.Printf("write result: %v", err)
			}
			feed.record(r)
			feeder.observe(r)
			probesDone.Add(1)
			if r.Status == statusVerified {
				feedEvents.writeNode(r)
				if opts.Verbose {
					log.Printf("verified host=%s port=%d latency_ms=%d", r.IP, r.Port, r.LatencyMS)
				}
			}

			now := time.Now()
			if now.Sub(lastLog) >= 10*time.Second {
				logProgress(candidatesRead.Load(), candidatesSkipped.Load(), probesDone.Load(), feed.statsSnapshot())
				if err := writer.sync(); err != nil {
					log.Printf("sync results: %v", err)
				}
				feedEvents.flush()
				lastLog = now
			}
		case now := <-feedTicker.C:
			publish(now)
		}
	}

	readerErrMu.Lock()
	readErr := readerErr
	readerErrMu.Unlock()

	feed.setCounts(int(candidatesRead.Load()), int(candidatesSkipped.Load()))
	if err := writer.close(); err != nil {
		log.Printf("close results: %v", err)
	}
	if err := feedEvents.close(); err != nil {
		log.Printf("close feed events: %v", err)
	}
	doc := feed.snapshot(time.Now())
	if err := writeFeed(opts.Output, doc); err != nil {
		return err
	}
	log.Printf("done candidates=%d skipped=%d verified=%d no_auth=%d auth_fail=%d canary_fail=%d auth_any=%d errors=%d output=%s",
		doc.Stats.Candidates, doc.Stats.Skipped, doc.Stats.Verified,
		doc.Stats.NoAuth, doc.Stats.AuthFail, doc.Stats.CanaryFail,
		doc.Stats.AuthAny, doc.Stats.Errors, opts.Output)

	return readErr
}

type feeder struct {
	seen             map[string]struct{}
	prior            map[string]priorResult
	recheckAfter     time.Duration
	retryFailedAfter time.Duration
	read             *atomic.Int64
	skipped          *atomic.Int64

	mu          sync.Mutex
	nodes       map[string]candidate
	checkedAt   map[string]time.Time
	keepAuthAny bool
}

func newFeeder(prior map[string]priorResult, keepAuthAny bool, recheckAfter, retryFailedAfter time.Duration, read, skipped *atomic.Int64) *feeder {
	f := &feeder{
		seen:             make(map[string]struct{}),
		prior:            prior,
		recheckAfter:     recheckAfter,
		retryFailedAfter: retryFailedAfter,
		read:             read,
		skipped:          skipped,
		nodes:            make(map[string]candidate),
		checkedAt:        make(map[string]time.Time),
		keepAuthAny:      keepAuthAny,
	}
	// Restoring published nodes lets watch mode re-verify them even when the
	// collector has finished and no CSV will ever mention them again.
	for key, p := range prior {
		if p.Status != statusVerified && !(keepAuthAny && p.Status == statusAuthAny) {
			continue
		}
		f.nodes[key] = candidate{IP: p.IP, Port: p.Port, Country: p.Country}
		f.checkedAt[key] = p.CheckedAt
	}
	return f
}

func (f *feeder) offer(ctx context.Context, cand candidate, jobs chan<- candidate) error {
	key := cand.address()
	if _, ok := f.seen[key]; ok {
		return nil
	}
	f.seen[key] = struct{}{}
	f.read.Add(1)
	if previous, ok := f.prior[key]; ok && shouldSkip(previous, time.Now(), f.recheckAfter, f.retryFailedAfter) {
		f.skipped.Add(1)
		return nil
	}
	select {
	case jobs <- cand:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// observe keeps the recheck set in sync with the published feed: a verified
// node becomes eligible for periodic re-verification, anything else is dropped.
func (f *feeder) observe(r result) {
	key := r.key()
	published := r.Status == statusVerified || (f.keepAuthAny && r.Status == statusAuthAny)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checkedAt[key] = r.CheckedAt
	if published {
		f.nodes[key] = candidate{IP: r.IP, Port: r.Port, Country: r.Country}
		return
	}
	delete(f.nodes, key)
}

// dueRecheck returns published nodes whose last probe is older than window and
// marks them as freshly checked so an in-flight probe is not queued twice.
func (f *feeder) dueRecheck(now time.Time, window time.Duration) []candidate {
	if window <= 0 {
		window = time.Hour
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []candidate
	for key, cand := range f.nodes {
		if last, ok := f.checkedAt[key]; ok && now.Sub(last) < window {
			continue
		}
		f.checkedAt[key] = now
		out = append(out, cand)
	}
	return out
}

func recheckLoop(ctx context.Context, feeder *feeder, jobs chan<- candidate, window time.Duration) {
	scan := time.Minute
	if window > 0 && window < scan {
		scan = window
	}
	ticker := time.NewTicker(scan)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			for _, cand := range feeder.dueRecheck(now, window) {
				select {
				case jobs <- cand:
				case <-ctx.Done():
					return
				}
			}
		}
	}
}

func watchParts(ctx context.Context, parent string, interval time.Duration, feeder *feeder, jobs chan<- candidate) error {
	processed := make(map[string]struct{})
	scan := func() error {
		files, err := globPartFiles(parent)
		if err != nil {
			return err
		}
		for _, file := range files {
			if _, ok := processed[file]; ok {
				continue
			}
			err := readCSVFile(file, func(cand candidate) error {
				return feeder.offer(ctx, cand, jobs)
			})
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return err
				}
				// The collector writes each part atomically; a read error here
				// should not stop the whole pipeline. Skip it and keep watching.
				log.Printf("watch_skip_part path=%s error=%v", file, err)
			}
			processed[file] = struct{}{}
		}
		return nil
	}

	if err := scan(); err != nil {
		return err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := scan(); err != nil {
				return err
			}
		}
	}
}

// globPartFiles supports both "-input <run-dir>" and "-input <parent-of-runs>".
func globPartFiles(parent string) ([]string, error) {
	patterns := []string{
		filepath.Join(parent, "parts", "*.csv"),
		filepath.Join(parent, "*", "parts", "*.csv"),
	}
	var files []string
	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return nil, err
		}
		files = append(files, matches...)
	}
	sort.Strings(files)
	return files, nil
}

func logProgress(candidates, skipped, probes int64, stats feedStats) {
	log.Printf("progress candidates=%d skipped=%d probes=%d verified=%d no_auth=%d auth_fail=%d canary_fail=%d auth_any=%d errors=%d",
		candidates, skipped, probes, stats.Verified, stats.NoAuth, stats.AuthFail,
		stats.CanaryFail, stats.AuthAny, stats.Errors)
}
