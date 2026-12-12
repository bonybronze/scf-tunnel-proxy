package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	xproxy "golang.org/x/net/proxy"
)

func startSOCKSListener(t *testing.T, a *agent) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() { _ = a.serveSOCKS(listener) }()
	return listener
}

func startBrokenProxy(t *testing.T, connects *atomic.Int64) (string, int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connects.Add(1)
			go func(c net.Conn) {
				defer c.Close()
				var header [2]byte
				_, _ = io.ReadFull(c, header[:])
				// Close before completing the SOCKS5 method negotiation.
			}(conn)
		}
	}()
	host, port := hostPort(t, listener.Addr())
	return host, port
}

func waitConnection(t *testing.T, a *agent, match func([]connectionEvent) bool) []connectionEvent {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		rows := a.connections.snapshot()["connections"].([]connectionEvent)
		if match(rows) {
			return rows
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("connection state did not settle")
	return nil
}

func TestSOCKSEndToEndThroughPool(t *testing.T) {
	c, a := setupTest(t)
	defer a.shutdown()
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 16))
		w.Write(append([]byte("echo:"), body...))
	}))
	defer target.Close()
	roots := x509.NewCertPool()
	roots.AddCert(target.Certificate())

	var connects atomic.Int64
	host, port := startRelayProxy(t, &connects)
	addVerifiedProxy(t, a.pool, host, port)
	listener := startSOCKSListener(t, a)

	dialer, err := xproxy.SOCKS5("tcp", listener.Addr().String(), &xproxy.Auth{User: c.User, Password: c.Password}, xproxy.Direct)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			return dialer.Dial(network, address)
		},
		TLSClientConfig: &tls.Config{RootCAs: roots},
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Post("https://"+target.Listener.Addr().String()+"/", "text/plain", strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	reply, err := io.ReadAll(response.Body)
	response.Body.Close()
	transport.CloseIdleConnections()
	if err != nil || string(reply) != "echo:hello" {
		t.Fatalf("reply = %q %v", reply, err)
	}
	if connects.Load() != 1 {
		t.Fatalf("upstream connections = %d", connects.Load())
	}
	rows := waitConnection(t, a, func(rows []connectionEvent) bool {
		return len(rows) == 1 && rows[0].Ended != nil
	})
	if rows[0].Connected == nil || rows[0].State != "closed" || rows[0].Uploaded == 0 || rows[0].Downloaded == 0 {
		t.Fatalf("connection record = %+v", rows[0])
	}
	if len(rows[0].Attempts) != 1 || !rows[0].Attempts[0].Succeeded || rows[0].Attempts[0].Ended == nil {
		t.Fatalf("successful attempt evidence = %+v", rows[0].Attempts)
	}
	if a.success.Load() != 1 || a.active.Load() != 0 {
		t.Fatalf("success=%d active=%d", a.success.Load(), a.active.Load())
	}
	summary := a.pool.summary(time.Now())
	if summary.Healthy != 1 {
		t.Fatalf("pool summary = %+v", summary)
	}
}

func TestSOCKSEndToEndRequiresEntryAuthentication(t *testing.T) {
	c, a := setupTest(t)
	defer a.shutdown()
	listener := startSOCKSListener(t, a)
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write([]byte{5, 1, 2}); err != nil {
		t.Fatal(err)
	}
	var reply [2]byte
	if _, err := io.ReadFull(conn, reply[:]); err != nil || reply != [2]byte{5, 2} {
		t.Fatal("method negotiation failed", err)
	}
	username, password := []byte("user"), []byte("wrong-password")
	auth := append([]byte{1, byte(len(username))}, username...)
	auth = append(auth, byte(len(password)))
	auth = append(auth, password...)
	if _, err := conn.Write(auth); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, reply[:]); err != nil || reply != [2]byte{1, 1} {
		t.Fatal("wrong password was accepted", err)
	}
	rows := a.connections.snapshot()["connections"].([]connectionEvent)
	if len(rows) != 0 {
		t.Fatalf("authentication probe polluted connection history: %+v", rows)
	}
	if a.authenticationFailed.Load() != 1 {
		t.Fatalf("authentication failure count = %d", a.authenticationFailed.Load())
	}
	_ = c
}

func TestSOCKS5AuthenticationIsIndependentFromDashboard(t *testing.T) {
	_, a := setupTest(t)
	defer a.shutdown()
	cfg := a.config()
	cfg.User = "dashboard-user"
	cfg.Password = "dashboard-password"
	cfg.SOCKS5User = "socks-user"
	cfg.SOCKS5Password = "socks-password"
	authenticate := func(user, password string) ([]byte, error) {
		server, client := net.Pipe()
		defer client.Close()
		done := make(chan error, 1)
		go func() {
			defer server.Close()
			done <- socks5Negotiate(server, cfg)
		}()
		_ = client.SetDeadline(time.Now().Add(time.Second))
		_, _ = client.Write([]byte{5, 1, 2})
		reply := make([]byte, 2)
		_, _ = io.ReadFull(client, reply)
		auth := append([]byte{1, byte(len(user))}, []byte(user)...)
		auth = append(auth, byte(len(password)))
		auth = append(auth, []byte(password)...)
		_, _ = client.Write(auth)
		_, _ = io.ReadFull(client, reply)
		return reply, <-done
	}
	if reply, err := authenticate(cfg.User, cfg.Password); err == nil || reply[1] != 1 {
		t.Fatalf("dashboard credentials accepted for SOCKS5: %x %v", reply, err)
	}
	if reply, err := authenticate(cfg.SOCKS5User, cfg.SOCKS5Password); err != nil || reply[1] != 0 {
		t.Fatalf("independent SOCKS5 credentials rejected: %x %v", reply, err)
	}
}

func TestRetryHappensBeforeClientSeesSuccess(t *testing.T) {
	_, a := setupTest(t)
	defer a.shutdown()
	a.pool.configure(poolSettings{MaxSize: 10, MinHealthy: 1, MaxPerProxy: 2, Selection: "round_robin"}, 10*time.Minute)
	var brokenConnects, workingConnects atomic.Int64
	brokenHost, brokenPort := startBrokenProxy(t, &brokenConnects)
	addVerifiedProxy(t, a.pool, brokenHost, brokenPort)
	host, port := startRelayProxy(t, &workingConnects)
	addVerifiedProxy(t, a.pool, host, port)

	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		conn, err := echo.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(conn, conn)
	}()
	conn, err := a.dial(context.Background(), "tcp", echo.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 3)
	if _, err := io.ReadFull(conn, buffer); err != nil || string(buffer) != "abc" {
		t.Fatalf("echo = %q %v", buffer, err)
	}
	if brokenConnects.Load() != 1 || workingConnects.Load() != 1 {
		t.Fatalf("broken=%d working=%d", brokenConnects.Load(), workingConnects.Load())
	}
	if a.success.Load() != 1 {
		t.Fatalf("success = %d", a.success.Load())
	}
	brokenID := net.JoinHostPort(brokenHost, strconv.Itoa(brokenPort))
	view := a.pool.snapshot(time.Now())
	if len(view) != 2 {
		t.Fatalf("pool view = %+v", view)
	}
	for _, item := range view {
		if item.ID == brokenID && item.Status == proxyHealthy {
			t.Fatal("broken proxy remained healthy")
		}
	}
}

func TestNoRetryAfterSuccessReply(t *testing.T) {
	_, a := setupTest(t)
	defer a.shutdown()
	a.pool.configure(poolSettings{MaxSize: 10, MinHealthy: 1, MaxPerProxy: 2, Selection: "round_robin"}, 10*time.Minute)
	var firstConnects, secondConnects atomic.Int64
	host, port := startRelayProxy(t, &firstConnects)
	addVerifiedProxy(t, a.pool, host, port)
	secondHost, secondPort := startRelayProxy(t, &secondConnects)
	addVerifiedProxy(t, a.pool, secondHost, secondPort)

	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := target.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	conn, err := a.dial(context.Background(), "tcp", target.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	upstreamTarget := <-accepted
	// The upstream side drops after the client already received SOCKS success.
	upstreamTarget.Close()
	conn.Close()
	if firstConnects.Load()+secondConnects.Load() != 1 {
		t.Fatalf("a second upstream was opened after success: %d+%d", firstConnects.Load(), secondConnects.Load())
	}
	if a.success.Load() != 1 {
		t.Fatalf("success = %d", a.success.Load())
	}
}

func TestProxyPoolRejectsUnsafeTargets(t *testing.T) {
	_, a := setupTest(t)
	defer a.shutdown()
	a.allowPrivate = false

	_, err := a.dial(context.Background(), "tcp", "127.0.0.1:80")
	if err == nil || !strings.Contains(err.Error(), "private/local") {
		t.Fatalf("private target = %v", err)
	}
	if a.rejectedPrivate.Load() != 1 {
		t.Fatal("private rejection was not counted")
	}
	_, err = a.dial(context.Background(), "tcp", "example.com:25")
	if err == nil || !strings.Contains(err.Error(), "port 25") {
		t.Fatalf("port 25 = %v", err)
	}
	if a.rejectedPrivate.Load() != 2 {
		t.Fatal("port 25 rejection was not counted")
	}
	_, err = a.dial(context.Background(), "tcp", "8.8.8.8:443")
	if err == nil || !strings.Contains(err.Error(), "no eligible upstream") {
		t.Fatalf("empty pool = %v", err)
	}
}

func TestAuthRequiredUpstreamIsNotSelected(t *testing.T) {
	_, a := setupTest(t)
	defer a.shutdown()
	host, port, _ := startScriptedProxy(t, 5, 2, 0)
	addVerifiedProxy(t, a.pool, host, port)
	_, err := a.dial(context.Background(), "tcp", "example.com:443")
	var proxyErr *proxyDialError
	if !errors.As(err, &proxyErr) || proxyErr.Category != proxyCategoryAuth {
		t.Fatalf("error = %v", err)
	}
	view := a.pool.snapshot(time.Now())[0]
	if view.Status != proxyDegraded || view.LastErrorCategory != proxyCategoryAuth {
		t.Fatalf("proxy view = %+v", view)
	}
	if selected := a.pool.selectProxy(nil, time.Now()); selected != nil {
		t.Fatal("auth-required proxy remained selectable")
	}
}

func TestTwoTargetFailuresDoNotBackoffTargetOrPool(t *testing.T) {
	_, a := setupTest(t)
	defer a.shutdown()
	firstHost, firstPort, _ := startScriptedProxy(t, 5, 0, 5)
	secondHost, secondPort, _ := startScriptedProxy(t, 5, 0, 5)
	addVerifiedProxy(t, a.pool, firstHost, firstPort)
	addVerifiedProxy(t, a.pool, secondHost, secondPort)
	_, err := a.dial(context.Background(), "tcp", "example.com:443")
	var proxyErr *proxyDialError
	if !errors.As(err, &proxyErr) || proxyErr.Category != proxyCategoryTarget {
		t.Fatalf("initial target failure = %v", err)
	}
	if a.targets.cooling() != 0 {
		t.Fatal("two WAF-like failures incorrectly opened the target circuit")
	}
	_, err = a.dial(context.Background(), "tcp", "example.com:443")
	var gateErr *targetGateError
	if errors.As(err, &gateErr) {
		t.Fatalf("two failures incorrectly triggered global target backoff: %v", err)
	}
	if a.cachedTargetFailures.Load() != 0 {
		t.Fatalf("cached target failure count = %d", a.cachedTargetFailures.Load())
	}
	summary := a.pool.summary(time.Now())
	if summary.Eligible != 2 || summary.Selectable != 2 {
		t.Fatalf("target outage marked the pool unavailable: %+v", summary)
	}
	for _, view := range a.pool.snapshot(time.Now()) {
		if view.ClientFailures != 0 || view.ClientTargetFailures != 1 || view.Status != proxyHealthy {
			t.Fatalf("target failure leaked into global proxy score: %+v", view)
		}
	}
}

func TestTargetFailureDoesNotKillProxy(t *testing.T) {
	_, a := setupTest(t)
	defer a.shutdown()
	host, port, _ := startScriptedProxy(t, 5, 0, 5)
	id := addVerifiedProxy(t, a.pool, host, port)
	_, err := a.dial(context.Background(), "tcp", "example.com:443")
	var proxyErr *proxyDialError
	if !errors.As(err, &proxyErr) || proxyErr.Category != proxyCategoryTarget {
		t.Fatalf("error = %v", err)
	}
	view := a.pool.snapshot(time.Now())[0]
	if view.ID != id || view.Status != proxyHealthy || view.Failures != 0 || view.ClientFailures != 0 || view.ClientTargetFailures != 1 {
		t.Fatalf("target failure marked the proxy dead: %+v", view)
	}
	if !a.targets.providerBlocked("example.com:443", id) {
		t.Fatal("target failure was not scoped to this proxy")
	}
	if a.targets.providerBlocked("example.com:443", "other-proxy") {
		t.Fatal("target failure leaked to another proxy")
	}
}
