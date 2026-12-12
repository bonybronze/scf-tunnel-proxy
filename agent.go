package main

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// The entry retries a new upstream only while the client is still waiting for a
// SOCKS5 reply. Once a success reply is sent, the TCP stream stays on exactly
// that upstream for its whole lifetime; application bytes are never replayed.
const (
	dialTimeout        = 8 * time.Second
	maxDialDuration    = 20 * time.Second
	queueWait          = 5 * time.Second
	maxDialAttempts    = 3
	maxDialSelections  = 8
	maxSessionSeconds  = 7200
	idleSessionSeconds = 900
)

type agent struct {
	started      time.Time
	configValue  atomic.Pointer[agentConfig]
	settingsMu   sync.Mutex
	csrf         string
	rejectionLog *log.Logger
	connections  *connectionLog
	targets      *targetPolicy
	clients      *clientPolicy
	pool         *proxyPool
	fofa         *fofaClient
	allowPrivate bool // tests only; never populated from configuration

	lifeMu   sync.Mutex
	stopping bool
	opening  sync.WaitGroup
	live     map[net.Conn]struct{}
	slots    chan struct{}
	stopCtx  context.Context
	cancel   context.CancelFunc

	active               atomic.Int64
	success              atomic.Uint64
	failed               atomic.Uint64
	rejectedPrivate      atomic.Uint64
	rejectedLimit        atomic.Uint64
	rejectedClient       atomic.Uint64
	ignoredHandshakes    atomic.Uint64
	authenticationFailed atomic.Uint64
	noUpstream           atomic.Uint64
	cachedTargetFailures atomic.Uint64

	logs *runtimeLogs

	healthMu        sync.RWMutex
	healthRuntime   healthRuntimeStatus
	healthWake      chan struct{}
	canaryReachable func(context.Context, []string, time.Duration) bool
}

func newAgent(c agentConfig) (*agent, error) {
	pool, err := openProxyPool(c.poolPath(), c.Pool, time.Duration(c.staleAfter())*time.Second)
	if err != nil {
		return nil, err
	}
	fofa := newFofaClient()
	fofa.restoreCursor(pool.fofaCursor())
	fofa.windowAdvance = pool.setFofaCursor
	limit := c.MaxConnections
	if limit == 0 {
		limit = 64
	}
	if limit < 1 || limit > 1024 {
		return nil, fmt.Errorf("max_connections must be between 1 and 1024")
	}
	stopCtx, cancel := context.WithCancel(context.Background())
	a := &agent{
		started:         time.Now(),
		csrf:            newCSRF(),
		rejectionLog:    log.New(os.Stderr, "proxy_reject ", log.LstdFlags),
		connections:     newConnectionLog(c),
		targets:         newTargetPolicy(),
		clients:         newClientPolicy(),
		pool:            pool,
		fofa:            fofa,
		live:            make(map[net.Conn]struct{}),
		slots:           make(chan struct{}, limit),
		stopCtx:         stopCtx,
		cancel:          cancel,
		healthWake:      make(chan struct{}, 1),
		canaryReachable: directCanaryReachable,
	}
	a.configValue.Store(&c)
	return a, nil
}

func (a *agent) config() agentConfig { return *a.configValue.Load() }

func (a *agent) applyConfig(next agentConfig) error {
	previous := a.config()
	next = withDefaults(next)
	a.pool.configure(next.Pool, time.Duration(next.staleAfter())*time.Second)
	a.connections.addSecrets(next)
	if a.logs != nil && next.Logging != nil {
		if err := a.logs.configure(*next.Logging); err != nil {
			return err
		}
	}
	a.configValue.Store(&next)
	if !slices.Equal(previous.Health.Canaries, next.Health.Canaries) {
		a.healthMu.Lock()
		a.healthRuntime.LastDirectCanaryAt = nil
		a.healthRuntime.LastDirectCanaryOK = nil
		a.healthRuntime.LastDirectCanaryErr = ""
		a.healthRuntime.DeferUntil = nil
		a.healthRuntime.DeferReason = ""
		a.healthMu.Unlock()
		a.wakeHealth()
	}
	return nil
}

func (a *agent) shutdown() {
	a.lifeMu.Lock()
	if a.stopping {
		a.lifeMu.Unlock()
		return
	}
	a.stopping = true
	a.cancel()
	connections := make([]net.Conn, 0, len(a.live))
	for conn := range a.live {
		connections = append(connections, conn)
	}
	a.lifeMu.Unlock()
	for _, conn := range connections {
		conn.Close()
	}
	a.opening.Wait()
	a.connections.finishActive(fmt.Errorf("proxy shutting down"))
	if err := a.pool.save(); err != nil {
		log.Printf("proxy_pool_save_failed error=%q", err)
	}
	log.Printf("proxy_shutdown active=%d", a.active.Load())
}

func upstreamAttemptTimeout(selected *selectedProxy) time.Duration {
	latency := selected.ClientLatencyMS
	if latency <= 0 {
		latency = selected.LatencyMS
	}
	if latency <= 0 {
		return 6 * time.Second
	}
	timeout := time.Duration(latency)*time.Millisecond*3 + 750*time.Millisecond
	if timeout < 2*time.Second {
		return 2 * time.Second
	}
	if timeout > dialTimeout {
		return dialTimeout
	}
	return timeout
}

func (a *agent) selectUpstream(clientKey string, cfg agentConfig, tried map[string]bool, now time.Time) *selectedProxy {
	if clientKey == "" || cfg.Pool.ClientRotation != "per_client" {
		return a.pool.selectProxy(tried, now)
	}
	previous := a.clients.previous(clientKey)
	selected := (*selectedProxy)(nil)
	if previous != "" && !tried[previous] {
		exclude := make(map[string]bool, len(tried)+1)
		for id, value := range tried {
			exclude[id] = value
		}
		exclude[previous] = true
		selected = a.pool.selectProxy(exclude, now)
	}
	if selected == nil {
		// Availability wins when the previous node is the only viable choice.
		selected = a.pool.selectProxy(tried, now)
	}
	if selected != nil {
		// Reserve the rotation position immediately so concurrent new connections
		// from the same client do not all choose the same next upstream.
		a.clients.remember(clientKey, selected.ID, now)
	}
	return selected
}

func (a *agent) dial(ctx context.Context, network, address string) (net.Conn, error) {
	record := recordFrom(ctx)
	if record != nil {
		record.target(address, "queued")
	}
	cfg := a.config()
	clientKey, _ := ctx.Value(clientContextKey{}).(string)
	ctx, cancel := context.WithTimeout(ctx, maxDialDuration)
	defer cancel()
	target, err := normalizeTarget(address)
	if err != nil {
		return nil, err
	}
	if !targetAllowed(cfg, target) {
		return nil, fmt.Errorf("target rejected by configured allow/deny/port scope")
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	if port == "25" {
		a.rejectedPrivate.Add(1)
		return nil, fmt.Errorf("target port 25 is not supported by this proxy pool")
	}
	if !a.allowPrivate {
		if ip := net.ParseIP(host); ip != nil && !publicTargetIP(ip) {
			a.rejectedPrivate.Add(1)
			return nil, fmt.Errorf("private/local or reserved target %s cannot be reached through the public proxy pool", target)
		}
		if err := rejectPrivateTarget(ctx, target, false); err != nil {
			a.rejectedPrivate.Add(1)
			return nil, err
		}
	}

	a.lifeMu.Lock()
	if a.stopping {
		a.lifeMu.Unlock()
		return nil, fmt.Errorf("proxy is stopping")
	}
	a.opening.Add(1)
	a.lifeMu.Unlock()
	defer a.opening.Done()

	queueTimer := time.NewTimer(queueWait)
	defer queueTimer.Stop()
	select {
	case a.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-a.stopCtx.Done():
		return nil, fmt.Errorf("proxy is stopping")
	case <-queueTimer.C:
		a.rejectedLimit.Add(1)
		a.rejectionLog.Printf("connection_reject reason=connection_limit active=%d target=%q", a.active.Load(), target)
		return nil, fmt.Errorf("maximum active connections reached")
	}
	slotHeld := true
	defer func() {
		if slotHeld {
			<-a.slots
		}
	}()

	clientHeld := false
	if clientKey != "" {
		if !a.clients.acquire(clientKey, cfg.MaxPerClient, time.Now()) {
			a.rejectedClient.Add(1)
			a.rejectionLog.Printf("connection_reject reason=client_connection_limit active=%d target=%q", a.active.Load(), target)
			return nil, fmt.Errorf("maximum active connections for client reached")
		}
		clientHeld = true
	}
	defer func() {
		if clientHeld {
			a.clients.release(clientKey, time.Now())
		}
	}()

	releaseProbe, gateErr := a.targets.acquire(ctx, target)
	if gateErr != nil {
		var gated *targetGateError
		if errors.As(gateErr, &gated) {
			a.cachedTargetFailures.Add(1)
		}
		return nil, gateErr
	}
	probeResult := gateErr
	defer func() { releaseProbe(probeResult) }()

	tried := make(map[string]bool)
	dialAttempts := 0
	targetFailures := 0
	var last error
	var lastTargetFailure error
	for selections := 0; selections < maxDialSelections && dialAttempts < maxDialAttempts; selections++ {
		selected := a.selectUpstream(clientKey, cfg, tried, time.Now())
		if selected == nil {
			break
		}
		tried[selected.ID] = true
		if a.targets.providerBlocked(target, selected.ID) {
			a.pool.release(selected.ID)
			continue
		}
		dialAttempts++
		if record != nil {
			record.attempt(selected.ID)
		}
		start := time.Now()
		conn, dialErr := dialUpstreamProxy(ctx, cfg.UpstreamNetwork, selected.Host, selected.Port, target, upstreamAttemptTimeout(selected))
		if dialErr != nil {
			a.failed.Add(1)
			a.pool.release(selected.ID)
			category := proxyCategoryProtocol
			var proxyErr *proxyDialError
			if errors.As(dialErr, &proxyErr) {
				category = proxyErr.Category
			}
			summary := a.connections.clean(dialErr.Error())
			if record != nil {
				record.attemptError(fmt.Errorf("%s", summary))
			}
			if category == proxyCategoryTarget {
				// The upstream itself is usable; only this destination failed or
				// its CONNECT reply was inconclusive.
				a.pool.recordClientTargetFailure(selected.ID, time.Now())
				strongEvidence := proxyErr == nil || !proxyErr.TargetAmbiguous
				a.targets.providerFailed(target, selected.ID, strongEvidence)
				targetFailures++
				lastTargetFailure = dialErr
				last = dialErr
				probeResult = dialErr
				continue
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			a.pool.recordClientProxyFailure(selected.ID, category, summary, time.Now(),
				time.Duration(cfg.Health.CooldownSeconds)*time.Second,
				time.Duration(cfg.Health.MaxBackoffSeconds)*time.Second,
				cfg.Health.FailureThreshold)
			a.targets.skipProvider(target, selected.ID, 30*time.Second)
			log.Printf("upstream_failed proxy=%s target=%q category=%s duration=%s error=%q",
				selected.ID, target, category, time.Since(start).Round(time.Millisecond), summary)
			last = dialErr
			probeResult = dialErr
			continue
		}
		now := time.Now()
		a.pool.recordClientSuccess(selected.ID, time.Since(start), now)
		a.targets.providerSucceeded(target, selected.ID)
		a.success.Add(1)
		a.active.Add(1)
		if record != nil {
			record.connected(selected.ID)
		}
		clientOwned := clientHeld
		tracked := &trackedConn{Conn: conn, onClose: func() {
			a.pool.release(selected.ID)
			a.active.Add(-1)
			if clientOwned {
				a.clients.release(clientKey, time.Now())
				clientOwned = false
			}
			<-a.slots
		}}
		a.lifeMu.Lock()
		if a.stopping {
			a.lifeMu.Unlock()
			slotHeld = false
			clientHeld = false
			tracked.Close()
			return nil, fmt.Errorf("proxy is stopping")
		}
		a.live[tracked] = struct{}{}
		a.lifeMu.Unlock()
		slotHeld = false
		clientHeld = false
		return &liveConn{trackedConn: tracked, agent: a, id: selected.ID}, nil
	}
	if last == nil {
		a.noUpstream.Add(1)
		a.rejectionLog.Printf("connection_reject reason=no_healthy_upstream target=%q", target)
		last = fmt.Errorf("no eligible upstream proxies: %s", a.pool.noEligibleReason())
	}
	if targetFailures >= 2 {
		// Independent exits failed for this destination. Back off the target
		// itself rather than letting repeated connections penalize the whole pool.
		probeResult = lastTargetFailure
	} else {
		probeResult = last
	}
	return nil, last
}

type trackedConn struct {
	net.Conn
	once    sync.Once
	onClose func()
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.onClose)
	return err
}

func (c *trackedConn) CloseWrite() error {
	if value, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return value.CloseWrite()
	}
	return nil
}

type liveConn struct {
	*trackedConn
	agent *agent
	id    string
}

func (c *liveConn) Close() error {
	c.agent.lifeMu.Lock()
	delete(c.agent.live, c.trackedConn)
	c.agent.lifeMu.Unlock()
	return c.trackedConn.Close()
}

// serveSOCKS accepts authenticated SOCKS5 clients. The upstream is dialed before
// the success reply is written, so a retry can never replay client bytes.
func (a *agent) serveSOCKS(listener net.Listener) error {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		go a.handleSOCKS(conn)
	}
}

func (a *agent) handleSOCKS(conn net.Conn) {
	defer conn.Close()
	record := a.connections.begin(conn.RemoteAddr().String(), "SOCKS5")
	if record == nil {
		return
	}
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	cfg := a.config()
	if err := socks5Negotiate(conn, cfg); err != nil {
		record.discard()
		a.authenticationFailed.Add(1)
		return
	}
	target, err := readSOCKS5Request(conn)
	if err != nil {
		record.discard()
		a.ignoredHandshakes.Add(1)
		return
	}
	record.target(target, "queued")
	// Negotiation has its own short deadline. The connect phase gets one
	// coherent overall budget so a late upstream cannot succeed after the
	// client socket has already expired.
	conn.SetDeadline(time.Now().Add(maxDialDuration + 5*time.Second))
	ctx := context.WithValue(context.Background(), connectionContextKey{}, record)
	ctx = context.WithValue(ctx, clientContextKey{}, clientKeyFromAddr(conn.RemoteAddr()))
	remote, err := a.dial(ctx, "tcp", target)
	if err != nil {
		_ = writeSOCKS5Reply(conn, socksReplyFor(err))
		record.categoryFor(err)
		record.finish(err)
		return
	}
	if err := writeSOCKS5Reply(conn, 0); err != nil {
		remote.Close()
		record.finish(err)
		return
	}
	conn.SetDeadline(time.Time{})
	limit := time.Now().Add(maxSessionSeconds * time.Second)
	client := &timeoutConn{Conn: &trafficConn{Conn: conn, record: record}, idle: idleSessionSeconds * time.Second, deadline: limit}
	remote = &timeoutConn{Conn: remote, idle: idleSessionSeconds * time.Second, deadline: limit}
	result := relayTCP(client, remote)
	remote.Close()
	record.finish(result)
}

func socks5Negotiate(conn net.Conn, c agentConfig) error {
	var header [2]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return err
	}
	if header[0] != 5 {
		return fmt.Errorf("invalid SOCKS version")
	}
	methods := make([]byte, header[1])
	if _, err := io.ReadFull(conn, methods); err != nil {
		return err
	}
	supportsUserPass := false
	for _, method := range methods {
		if method == 2 {
			supportsUserPass = true
		}
	}
	if !supportsUserPass {
		_, _ = conn.Write([]byte{5, 0xff})
		return fmt.Errorf("no supported authentication: username/password is required")
	}
	if _, err := conn.Write([]byte{5, 2}); err != nil {
		return err
	}
	var authHeader [2]byte
	if _, err := io.ReadFull(conn, authHeader[:]); err != nil {
		return err
	}
	if authHeader[0] != 1 {
		return fmt.Errorf("invalid SOCKS authentication version")
	}
	username := make([]byte, authHeader[1])
	if _, err := io.ReadFull(conn, username); err != nil {
		return err
	}
	var passwordLength [1]byte
	if _, err := io.ReadFull(conn, passwordLength[:]); err != nil {
		return err
	}
	password := make([]byte, passwordLength[0])
	if _, err := io.ReadFull(conn, password); err != nil {
		return err
	}
	expected := []byte(c.SOCKS5User + ":" + c.SOCKS5Password)
	actual := append(append([]byte{}, username...), ':')
	actual = append(actual, password...)
	if len(expected) == 0 || subtle.ConstantTimeCompare(expected, actual) != 1 {
		_, _ = conn.Write([]byte{1, 1})
		return fmt.Errorf("proxy authentication failed")
	}
	_, err := conn.Write([]byte{1, 0})
	return err
}

func readSOCKS5Request(conn net.Conn) (string, error) {
	var header [4]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return "", err
	}
	if header[0] != 5 {
		return "", fmt.Errorf("invalid SOCKS request version")
	}
	if header[1] != 1 {
		_ = writeSOCKS5Reply(conn, 7)
		return "", fmt.Errorf("SOCKS command unsupported: only TCP CONNECT is available")
	}
	var host string
	switch header[3] {
	case 1:
		address := make([]byte, 4)
		if _, err := io.ReadFull(conn, address); err != nil {
			return "", err
		}
		host = net.IP(address).String()
	case 4:
		address := make([]byte, 16)
		if _, err := io.ReadFull(conn, address); err != nil {
			return "", err
		}
		host = net.IP(address).String()
	case 3:
		var length [1]byte
		if _, err := io.ReadFull(conn, length[:]); err != nil {
			return "", err
		}
		name := make([]byte, length[0])
		if _, err := io.ReadFull(conn, name); err != nil {
			return "", err
		}
		host = string(name)
	default:
		return "", fmt.Errorf("invalid SOCKS address type")
	}
	var port [2]byte
	if _, err := io.ReadFull(conn, port[:]); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(port[:])))), nil
}

func writeSOCKS5Reply(conn net.Conn, code byte) error {
	_, err := conn.Write([]byte{5, code, 0, 1, 0, 0, 0, 0, 0, 0})
	return err
}

func socksReplyFor(err error) byte {
	var proxyErr *proxyDialError
	if errors.As(err, &proxyErr) {
		switch proxyErr.Category {
		case proxyCategoryTarget:
			return 5
		case proxyCategoryTimeout:
			return 4
		default:
			return 1
		}
	}
	message := err.Error()
	switch {
	case strings.Contains(message, "target rejected"), strings.Contains(message, "private/local"),
		strings.Contains(message, "port 25"), strings.Contains(message, "invalid target"),
		strings.Contains(message, "requires host:port"):
		return 2
	default:
		return 1
	}
}

type trafficConn struct {
	net.Conn
	record *connectionRecord
}

func (c *trafficConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.record.traffic(n, 0)
	}
	return n, err
}

func (c *trafficConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.record.traffic(0, n)
	}
	return n, err
}

func (c *trafficConn) CloseWrite() error {
	if value, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return value.CloseWrite()
	}
	return nil
}

// timeoutConn bounds both lifetime and inactivity. Every read or write extends
// the idle deadline, so a connection that is actively transferring is not cut
// off, while a dead client or upstream is reclaimed.
type timeoutConn struct {
	net.Conn
	idle     time.Duration
	deadline time.Time
}

func (c *timeoutConn) Read(p []byte) (int, error) {
	c.arm()
	return c.Conn.Read(p)
}

func (c *timeoutConn) Write(p []byte) (int, error) {
	c.arm()
	return c.Conn.Write(p)
}

func (c *timeoutConn) arm() {
	next := time.Now().Add(c.idle)
	if !c.deadline.IsZero() && c.deadline.Before(next) {
		next = c.deadline
	}
	_ = c.Conn.SetDeadline(next)
}

func (c *timeoutConn) CloseWrite() error {
	if value, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return value.CloseWrite()
	}
	return nil
}

func relayTCP(client, remote net.Conn) error {
	var wait sync.WaitGroup
	wait.Add(2)
	errs := make(chan error, 2)
	go func() {
		defer wait.Done()
		_, err := io.Copy(remote, client)
		closeWrite(remote)
		errs <- err
	}()
	go func() {
		defer wait.Done()
		_, err := io.Copy(client, remote)
		closeWrite(client)
		errs <- err
	}()
	first := <-errs
	second := <-errs
	wait.Wait()
	for _, err := range []error{first, second} {
		if err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.EOF) {
			return err
		}
	}
	return nil
}

func closeWrite(conn net.Conn) {
	if value, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = value.CloseWrite()
	}
}

func (a *agent) healthLoop() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-a.stopCtx.Done():
			return
		case <-ticker.C:
			a.runHealthCycle()
		case <-a.healthWake:
			a.runHealthCycle()
		}
	}
}

func (a *agent) runHealthCycle() {
	cfg := a.config()
	if cfg.Health.Disabled {
		a.healthDisabled()
		return
	}
	now := time.Now()
	due := a.pool.due(now, cfg.Health.Concurrency)
	if len(due) == 0 {
		a.healthIdle(a.pool.evict(now, cfg.Health))
		return
	}
	remaining := a.healthDeferRemaining()
	a.healthBegin(len(due))
	ids := make([]string, 0, len(due))
	for _, item := range due {
		ids = append(ids, item.ID)
	}
	if remaining > 0 {
		a.pool.deferChecks(ids, remaining)
		a.healthDeferred(len(due), remaining, "等待服务器本地网络恢复后重新检查")
		return
	}
	timeout := time.Duration(cfg.Health.TimeoutSeconds) * time.Second
	if !a.directCanaryFresh() {
		a.healthBaseline()
		reachable := a.canaryReachable(a.stopCtx, cfg.Health.Canaries, timeout)
		a.recordDirectCanary(reachable)
		if !reachable {
			a.pool.deferChecks(ids, 60*time.Second)
			a.healthDeferred(len(due), 60*time.Second, "服务器直连 TLS 金丝雀失败；未将这些失败计入代理")
			log.Printf("health_probe_deferred reason=local_canary_unreachable count=%d", len(due))
			return
		}
	}
	a.healthProbing(len(due))
	var wait sync.WaitGroup
	for _, item := range due {
		item := item
		wait.Add(1)
		go func() {
			defer wait.Done()
			defer a.pool.finishCheck(item.ID)
			a.probeUpstream(item, cfg, timeout)
		}()
	}
	wait.Wait()
	a.healthFinish(a.pool.evict(time.Now(), cfg.Health))
}

func nextProbeTime(now time.Time, interval time.Duration, id string) time.Time {
	// Deterministic per-node jitter spreads expiry and avoids a herd after a
	// large FOFA import or service restart. It stays well inside staleAfter.
	var hash uint32 = 2166136261
	for i := 0; i < len(id); i++ {
		hash ^= uint32(id[i])
		hash *= 16777619
	}
	factor := 0.8 + float64(hash%4000)/10000
	return now.Add(time.Duration(float64(interval) * factor))
}

func (a *agent) probeUpstream(item dueProxy, cfg agentConfig, timeout time.Duration) {
	latency, err := checkTLSThroughProxy(a.stopCtx, cfg.UpstreamNetwork, item.Host, item.Port, cfg.Health.Canaries, timeout)
	now := time.Now()
	if err != nil {
		category := proxyCategoryTimeout
		var proxyErr *proxyDialError
		if errors.As(err, &proxyErr) {
			category = proxyErr.Category
		}
		a.pool.recordFailure(item.ID, category, a.connections.clean(err.Error()), now,
			time.Duration(cfg.Health.CooldownSeconds)*time.Second,
			time.Duration(cfg.Health.MaxBackoffSeconds)*time.Second,
			cfg.Health.FailureThreshold)
		a.healthProbeDone(false)
		return
	}
	next := nextProbeTime(now, time.Duration(cfg.Health.IntervalSeconds)*time.Second, item.ID)
	a.pool.recordSuccess(item.ID, latency, next, now)
	a.healthProbeDone(true)
}

func (a *agent) scrapeLoop() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-a.stopCtx.Done():
			return
		case <-ticker.C:
			cfg := a.config()
			if !cfg.Fofa.Enabled {
				continue
			}
			status := a.fofa.status(true, cfg.Fofa)
			if status.Running {
				continue
			}
			interval := time.Duration(cfg.Fofa.IntervalMinutes) * time.Minute
			if status.LastAttempt != nil && time.Since(*status.LastAttempt) < interval {
				continue
			}
			if err := a.triggerScrape(false); err != nil {
				log.Printf("fofa_scrape_skipped error=%q", err)
			}
		}
	}
}

func (a *agent) triggerScrape(manual bool) error {
	cfg := a.config()
	if !manual && !cfg.Fofa.Enabled {
		return fmt.Errorf("FOFA 自动抓取未启用")
	}
	if cfg.Fofa.Email == "" || cfg.Fofa.APIKey == "" {
		return fmt.Errorf("请先保存 FOFA 邮箱和 API Key")
	}
	if manual {
		status := a.fofa.status(true, cfg.Fofa)
		if status.Running {
			return fmt.Errorf("FOFA 抓取正在进行")
		}
		if status.LastSuccess != nil {
			wait := time.Duration(cfg.Fofa.MinRefreshMinutes)*time.Minute - time.Since(*status.LastSuccess)
			if wait > 0 {
				return fmt.Errorf("距上次成功抓取不足 %d 分钟，请稍后再试", cfg.Fofa.MinRefreshMinutes)
			}
		}
	}
	if !a.fofa.begin() {
		return fmt.Errorf("FOFA 抓取正在进行")
	}
	go a.runScrape(cfg)
	return nil
}

func (a *agent) runScrape(cfg agentConfig) {
	pageTimeout := time.Duration(cfg.Fofa.TimeoutSeconds) * time.Second
	wholeTimeout := time.Duration(cfg.Fofa.MaxPages+1)*pageTimeout + time.Duration(cfg.Fofa.MaxPages)*fofaPageDelay + fofaRetryDelay
	if wholeTimeout > 15*time.Minute {
		wholeTimeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(a.stopCtx, wholeTimeout)
	defer cancel()
	results, pages, err := a.fofa.search(ctx, cfg.Fofa)
	now := time.Now()
	added, duplicate, rejected, deferred := 0, 0, 0, 0
	for _, item := range results {
		switch a.pool.addCandidateObserved(item.Host, item.Port, item.Country, item.LastUpdate, now) {
		case "added":
			added++
		case "duplicate":
			duplicate++
		case "capacity_deferred":
			deferred++
		default:
			rejected++
		}
	}
	if err != nil {
		// Keep candidates from pages that already succeeded; a later page can
		// fail without throwing away useful pool entries.
		a.fofa.finish(err, len(results), added, duplicate, rejected, deferred, pages)
		log.Printf("fofa_scrape_partial error=%q total=%d added=%d duplicate=%d rejected=%d deferred=%d pages=%d pool=%d",
			err, len(results), added, duplicate, rejected, deferred, pages, a.pool.count())
		if len(results) > 0 && a.pool.summary(now).BelowTarget {
			a.pool.forceCheckPending()
			a.wakeHealth()
		}
		return
	}
	a.fofa.finish(nil, len(results), added, duplicate, rejected, deferred, pages)
	log.Printf("fofa_scrape_ok total=%d added=%d duplicate=%d rejected=%d deferred=%d pages=%d pool=%d",
		len(results), added, duplicate, rejected, deferred, pages, a.pool.count())
	if a.pool.summary(now).BelowTarget {
		a.pool.forceCheckPending()
		a.wakeHealth()
	}
}

func (a *agent) stats() map[string]any {
	cfg := a.config()
	now := time.Now()
	summary := a.pool.summary(now)
	logging := a.loggingStatus()
	trackedClients, clientActive := a.clients.stats()
	return map[string]any{
		"version":                 buildVersion(),
		"started_at":              a.started,
		"uptime_seconds":          int64(time.Since(a.started).Seconds()),
		"readiness":               summary.Readiness,
		"active":                  a.active.Load(),
		"opening_or_active":       len(a.slots),
		"max_connections":         cap(a.slots),
		"max_per_client":          cfg.MaxPerClient,
		"tracked_clients":         trackedClients,
		"client_active":           clientActive,
		"client_rotation":         cfg.Pool.ClientRotation,
		"success":                 a.success.Load(),
		"failed":                  a.failed.Load(),
		"rejected_limit":          a.rejectedLimit.Load(),
		"rejected_client_limit":   a.rejectedClient.Load(),
		"ignored_handshakes":      a.ignoredHandshakes.Load(),
		"authentication_failed":   a.authenticationFailed.Load(),
		"rejected_private":        a.rejectedPrivate.Load(),
		"rejected_no_upstream":    a.noUpstream.Load(),
		"cached_target_failures":  a.cachedTargetFailures.Load(),
		"cooling_targets":         a.targets.cooling(),
		"target_retry_policy":     "目标+代理独立退避 30 秒至 10 分钟；仅 4 个不同网段明确失败后短暂熔断目标，超时和池健康分开",
		"logging":                 logging,
		"upstream_network":        cfg.UpstreamNetwork,
		"socks_addr":              cfg.SOCKS,
		"dashboard_addr":          cfg.Dashboard,
		"pool":                    summary,
		"fofa":                    a.fofa.status(cfg.Fofa.Enabled, cfg.Fofa),
		"health":                  cfg.Health,
		"health_runtime":          a.healthSnapshot(),
		"pool_settings":           cfg.Pool,
		"pool_save_error":         a.pool.saveError(),
		"connect_budget_ms":       maxDialDuration.Milliseconds(),
		"max_connection_seconds":  maxSessionSeconds,
		"max_connection_idle_sec": idleSessionSeconds,
	}
}

func runAgent(path string) error {
	c, err := loadAgentConfig(path)
	if err != nil {
		return err
	}
	a, err := newAgent(c)
	if err != nil {
		return err
	}
	logs, logErr := startRuntimeLogs(c, a)
	if logErr != nil {
		a.shutdown()
		return fmt.Errorf("cannot initialize bounded logs: %w", logErr)
	}
	defer func() { a.shutdown(); logs.Close() }()

	errorsChan := make(chan error, 3)
	listener, err := net.Listen("tcp", c.SOCKS)
	if err != nil {
		return err
	}
	defer listener.Close()
	go func() { errorsChan <- a.serveSOCKS(listener) }()
	go a.healthLoop()
	go a.scrapeLoop()
	go a.pool.flushLoop(a.stopCtx.Done())

	monitorServer := &http.Server{Addr: c.Dashboard, Handler: dashboardHandler(c, a), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 * 1024}
	defer monitorServer.Close()
	go func() { errorsChan <- monitorServer.ListenAndServe() }()

	log.Printf("SOCKS5 proxy pool started SOCKS5=%s dashboard=%s pool=%d min_healthy=%d fofa_enabled=%t",
		c.SOCKS, c.Dashboard, a.pool.count(), c.Pool.MinHealthy, c.Fofa.Enabled)

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	select {
	case err := <-errorsChan:
		return err
	case <-signals:
		return nil
	}
}
