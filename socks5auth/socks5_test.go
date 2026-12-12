package main

import (
	"context"
	"crypto/x509"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

// fakeProxy is a minimal authenticated SOCKS5 server used to exercise the
// probe path without touching the network.
type fakeProxy struct {
	ln         net.Listener
	user       string
	pass       string
	noAuth     bool
	acceptAny  bool
	ignorePass bool

	mu    sync.Mutex
	conns int
}

func startFakeProxy(t *testing.T, noAuth, acceptAny bool, user, pass string) *fakeProxy {
	return startProxy(t, &fakeProxy{user: user, pass: pass, noAuth: noAuth, acceptAny: acceptAny})
}

func startProxy(t *testing.T, p *fakeProxy) *fakeProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	p.ln = ln
	go p.serve()
	t.Cleanup(func() { ln.Close() })
	return p
}

func (p *fakeProxy) addr() string { return p.ln.Addr().String() }

func (p *fakeProxy) connectionCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.conns
}

func (p *fakeProxy) serve() {
	for {
		conn, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		p.conns++
		p.mu.Unlock()
		go p.handle(conn)
	}
}

func (p *fakeProxy) handle(conn net.Conn) {
	defer conn.Close()

	var greeting [2]byte
	if _, err := io.ReadFull(conn, greeting[:]); err != nil {
		return
	}
	if greeting[0] != 5 {
		return
	}
	methods := make([]byte, int(greeting[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return
	}
	if p.noAuth {
		conn.Write([]byte{5, 0xff})
		return
	}
	if conn.SetDeadline(time.Now().Add(5*time.Second)) != nil {
		return
	}
	conn.Write([]byte{5, 2})

	var head [2]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		return
	}
	user := make([]byte, int(head[1]))
	if _, err := io.ReadFull(conn, user); err != nil {
		return
	}
	var passLen [1]byte
	if _, err := io.ReadFull(conn, passLen[:]); err != nil {
		return
	}
	pass := make([]byte, int(passLen[0]))
	if _, err := io.ReadFull(conn, pass); err != nil {
		return
	}
	ok := p.acceptAny || (p.ignorePass && string(user) == p.user) || (string(user) == p.user && string(pass) == p.pass)
	if !ok {
		conn.Write([]byte{1, 1})
		return
	}
	conn.Write([]byte{1, 0})

	var request [4]byte
	if _, err := io.ReadFull(conn, request[:]); err != nil {
		return
	}
	var host string
	switch request[3] {
	case 1:
		buf := make([]byte, 4)
		if _, err := io.ReadFull(conn, buf); err != nil {
			return
		}
		host = net.IP(buf).String()
	case 4:
		buf := make([]byte, 16)
		if _, err := io.ReadFull(conn, buf); err != nil {
			return
		}
		host = net.IP(buf).String()
	case 3:
		var length [1]byte
		if _, err := io.ReadFull(conn, length[:]); err != nil {
			return
		}
		buf := make([]byte, int(length[0]))
		if _, err := io.ReadFull(conn, buf); err != nil {
			return
		}
		host = string(buf)
	default:
		return
	}
	var portBytes [2]byte
	if _, err := io.ReadFull(conn, portBytes[:]); err != nil {
		return
	}
	target := net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(portBytes[:]))))
	upstream, err := net.DialTimeout("tcp", target, 2*time.Second)
	if err != nil {
		conn.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()

	conn.SetDeadline(time.Time{})
	conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})

	// Closing upstream when the client side ends also unblocks the reverse
	// copy, so a probe that finishes its TLS handshake and hangs up does not
	// leave this handler stuck.
	go func() {
		io.Copy(upstream, conn)
		upstream.Close()
	}()
	io.Copy(conn, upstream)
}

func testTLSRoots(t *testing.T) (*x509.CertPool, string) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(server.Close)
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	return pool, server.Listener.Addr().String()
}

func testOptions(t *testing.T, canaries ...string) socksOptions {
	t.Helper()
	pool, defaultCanary := testTLSRoots(t)
	if len(canaries) == 0 {
		canaries = []string{defaultCanary}
	}
	return socksOptions{
		network:       "tcp",
		dialTimeout:   2 * time.Second,
		authTimeout:   2 * time.Second,
		canaryTimeout: 3 * time.Second,
		canaries:      canaries,
		rootCAs:       pool,
	}
}

func TestProbeVerifiesUserPass(t *testing.T) {
	proxy := startFakeProxy(t, false, false, "admin", "admin")
	cred := Credential{User: "admin", Pass: "admin"}

	got := probeCandidate(context.Background(),
		candidate{IP: "127.0.0.1", Port: proxy.ln.Addr().(*net.TCPAddr).Port},
		[]Credential{cred}, testOptions(t))

	if got.Status != statusVerified {
		t.Fatalf("status = %q (%s), want verified", got.Status, got.Error)
	}
	if got.User != "admin" || got.Pass != "admin" {
		t.Fatalf("credential = %s:%s, want admin:admin", got.User, got.Pass)
	}
	if got.Canary == "" {
		t.Fatal("canary address not recorded")
	}
	if got.LatencyMS < 0 {
		t.Fatalf("latency = %d", got.LatencyMS)
	}
}

func TestProbeStopsAtFirstAcceptedCredential(t *testing.T) {
	proxy := startFakeProxy(t, false, false, "root", "root")
	creds := []Credential{
		{User: "admin", Pass: "admin"},
		{User: "root", Pass: "root"},
		{User: "test", Pass: "test"},
	}

	got := probeCandidate(context.Background(),
		candidate{IP: "127.0.0.1", Port: proxy.ln.Addr().(*net.TCPAddr).Port},
		creds, testOptions(t))

	if got.Status != statusVerified || got.User != "root" {
		t.Fatalf("status = %q user = %q (%s)", got.Status, got.User, got.Error)
	}
	// Two rejected pairs are not dialed again; only the accepted pair is used,
	// plus one accept-any detection connection.
	if conns := proxy.connectionCount(); conns != 3 {
		t.Fatalf("connections = %d, want 3", conns)
	}
}

func TestProbeSkipsNoAuthServer(t *testing.T) {
	proxy := startFakeProxy(t, true, false, "", "")
	creds := []Credential{{User: "admin", Pass: "admin"}, {User: "root", Pass: "root"}}

	got := probeCandidate(context.Background(),
		candidate{IP: "127.0.0.1", Port: proxy.ln.Addr().(*net.TCPAddr).Port},
		creds, testOptions(t))

	if got.Status != statusNoAuth {
		t.Fatalf("status = %q, want no_auth", got.Status)
	}
	if conns := proxy.connectionCount(); conns != 1 {
		t.Fatalf("connections = %d, want 1", conns)
	}
}

func TestProbeReportsAuthFailAfterSpray(t *testing.T) {
	proxy := startFakeProxy(t, false, false, "root", "root")
	creds := []Credential{
		{User: "admin", Pass: "admin"},
		{User: "test", Pass: "test"},
	}

	got := probeCandidate(context.Background(),
		candidate{IP: "127.0.0.1", Port: proxy.ln.Addr().(*net.TCPAddr).Port},
		creds, testOptions(t))

	if got.Status != statusAuthFail {
		t.Fatalf("status = %q, want auth_fail", got.Status)
	}
	if conns := proxy.connectionCount(); conns != len(creds) {
		t.Fatalf("connections = %d, want %d", conns, len(creds))
	}
}

func TestProbeDetectsAcceptAnyProxy(t *testing.T) {
	proxy := startFakeProxy(t, false, true, "", "")

	got := probeCandidate(context.Background(),
		candidate{IP: "127.0.0.1", Port: proxy.ln.Addr().(*net.TCPAddr).Port},
		[]Credential{{User: "admin", Pass: "admin"}}, testOptions(t))

	if got.Status != statusAuthAny {
		t.Fatalf("status = %q, want auth_any", got.Status)
	}
}

func TestProbeDetectsIgnoredPassword(t *testing.T) {
	proxy := startProxy(t, &fakeProxy{user: "admin", ignorePass: true})

	got := probeCandidate(context.Background(),
		candidate{IP: "127.0.0.1", Port: proxy.ln.Addr().(*net.TCPAddr).Port},
		[]Credential{{User: "admin", Pass: "admin"}}, testOptions(t))

	if got.Status != statusAuthAny {
		t.Fatalf("status = %q, want auth_any", got.Status)
	}
}

func TestProbeFallsBackToSecondCanary(t *testing.T) {
	proxy := startFakeProxy(t, false, false, "admin", "admin")
	opts := testOptions(t)
	good := opts.canaries[0]
	opts.canaries = []string{"127.0.0.1:1", good}

	got := probeCandidate(context.Background(),
		candidate{IP: "127.0.0.1", Port: proxy.ln.Addr().(*net.TCPAddr).Port},
		[]Credential{{User: "admin", Pass: "admin"}}, opts)

	if got.Status != statusVerified {
		t.Fatalf("status = %q (%s), want verified", got.Status, got.Error)
	}
	if got.Canary != good {
		t.Fatalf("canary = %q, want %q", got.Canary, good)
	}
}

func TestProbeReportsCanaryFailure(t *testing.T) {
	proxy := startFakeProxy(t, false, false, "admin", "admin")
	opts := testOptions(t)
	opts.canaries = []string{"127.0.0.1:1"}

	got := probeCandidate(context.Background(),
		candidate{IP: "127.0.0.1", Port: proxy.ln.Addr().(*net.TCPAddr).Port},
		[]Credential{{User: "admin", Pass: "admin"}}, opts)

	if got.Status != statusCanaryFail {
		t.Fatalf("status = %q, want canary_fail", got.Status)
	}
}

func TestProbeRejectsNonSOCKSListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
			conn.Close()
		}
	}()

	got := probeCandidate(context.Background(),
		candidate{IP: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port},
		[]Credential{{User: "admin", Pass: "admin"}}, testOptions(t))

	if got.Status != statusError {
		t.Fatalf("status = %q, want error", got.Status)
	}
}

func TestSocks5ConnectRequestEncodesTargets(t *testing.T) {
	tests := []struct {
		target string
		want   []byte
	}{
		{"1.2.3.4:80", []byte{5, 1, 0, 1, 1, 2, 3, 4, 0, 80}},
		{"example.com:443", append([]byte{5, 1, 0, 3, 11}, append([]byte("example.com"), 0x01, 0xbb)...)},
		{"[2001:db8::1]:1080", append([]byte{5, 1, 0, 4, 0x20, 0x01, 0x0d, 0xb8}, append(make([]byte, 10), 0x00, 0x01, 0x04, 0x38)...)},
	}
	for _, tc := range tests {
		got, err := socks5ConnectRequest(tc.target)
		if err != nil {
			t.Fatalf("%s: %v", tc.target, err)
		}
		if string(got) != string(tc.want) {
			t.Fatalf("%s: got %v, want %v", tc.target, got, tc.want)
		}
	}
	if _, err := socks5ConnectRequest("nope"); err == nil {
		t.Fatal("expected an error for a target without a port")
	}
}

func TestAuthenticateUsesOnlyUserPassMethod(t *testing.T) {
	proxy := startFakeProxy(t, false, false, "admin", "admin")
	conn, err := authenticate(context.Background(), proxy.addr(), Credential{User: "admin", Pass: "admin"}, testOptions(t))
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	if tc, ok := conn.(*net.TCPConn); !ok || tc == nil {
		t.Fatalf("expected a TCP connection, got %T", conn)
	}
	conn.Close()

	// The TLS canary is irrelevant here; ensure the plain connection is closed
	// and that the fake proxy observed the password method.
	if _, err := conn.Write([]byte{1}); err == nil {
		t.Fatal("expected the closed connection to reject writes")
	}
}
