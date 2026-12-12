package main

import (
	"context"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func hostPort(t *testing.T, address net.Addr) (string, int) {
	t.Helper()
	host, text, err := net.SplitHostPort(address.String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(text)
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

// startScriptedProxy accepts one SOCKS5 greeting per connection and then emits
// the configured method and CONNECT reply. It records the requested target.
func startScriptedProxy(t *testing.T, version, method, reply byte) (string, int, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	targets := make(chan string, 16)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				c.SetDeadline(time.Now().Add(5 * time.Second))
				var header [2]byte
				if _, err := io.ReadFull(c, header[:]); err != nil {
					return
				}
				methods := make([]byte, header[1])
				if _, err := io.ReadFull(c, methods); err != nil {
					return
				}
				if version != 5 {
					_, _ = c.Write([]byte{version, 0xff})
					return
				}
				_, _ = c.Write([]byte{5, method})
				if method != 0 {
					return
				}
				target, err := readSOCKS5Request(c)
				if err != nil {
					return
				}
				targets <- target
				_ = writeSOCKS5Reply(c, reply)
				if reply == 0 {
					_, _ = io.Copy(io.Discard, c)
				}
			}(conn)
		}
	}()
	host, port := hostPort(t, listener.Addr())
	return host, port, targets
}

func startRelayProxy(t *testing.T, connects *atomic.Int64) (string, int) {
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
				c.SetDeadline(time.Now().Add(10 * time.Second))
				var header [2]byte
				if _, err := io.ReadFull(c, header[:]); err != nil {
					return
				}
				methods := make([]byte, header[1])
				if _, err := io.ReadFull(c, methods); err != nil {
					return
				}
				_, _ = c.Write([]byte{5, 0})
				target, err := readSOCKS5Request(c)
				if err != nil {
					return
				}
				upstream, err := net.DialTimeout("tcp", target, 3*time.Second)
				if err != nil {
					_ = writeSOCKS5Reply(c, 5)
					return
				}
				defer upstream.Close()
				_ = writeSOCKS5Reply(c, 0)
				var wait sync.WaitGroup
				wait.Add(2)
				go func() { defer wait.Done(); _, _ = io.Copy(upstream, c); closeWrite(upstream) }()
				go func() { defer wait.Done(); _, _ = io.Copy(c, upstream); closeWrite(c) }()
				wait.Wait()
			}(conn)
		}
	}()
	host, port := hostPort(t, listener.Addr())
	return host, port
}

func TestUpstreamSOCKS5ErrorClassification(t *testing.T) {
	cases := []struct {
		name            string
		version, method byte
		reply           byte
		wantCategory    string
		wantTarget      string
	}{
		{"success", 5, 0, 0, "", "example.com:443"},
		{"auth required", 5, 2, 0, proxyCategoryAuth, ""},
		{"auth rejected", 5, 0xff, 0, proxyCategoryAuth, ""},
		{"unsupported method", 5, 1, 0, proxyCategoryProtocol, ""},
		{"target refused", 5, 0, 5, proxyCategoryTarget, "example.com:443"},
		{"not socks5", 4, 0, 0, proxyCategoryProtocol, ""},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			host, port, targets := startScriptedProxy(t, item.version, item.method, item.reply)
			conn, err := dialUpstreamProxy(context.Background(), "tcp", host, port, "example.com:443", 2*time.Second)
			if err == nil {
				conn.Close()
			}
			if item.wantCategory == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			} else {
				var proxyErr *proxyDialError
				if !errors.As(err, &proxyErr) || proxyErr.Category != item.wantCategory {
					t.Fatalf("wanted %s, got %v", item.wantCategory, err)
				}
			}
			select {
			case target := <-targets:
				if target != item.wantTarget {
					t.Fatalf("upstream target = %q", target)
				}
			case <-time.After(100 * time.Millisecond):
				if item.wantTarget != "" {
					t.Fatal("proxy never received a CONNECT target")
				}
			}
		})
	}
}

func TestUpstreamTimeoutIsClassified(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		time.Sleep(time.Second)
		conn.Close()
	}()
	host, port := hostPort(t, listener.Addr())
	_, err = dialUpstreamProxy(context.Background(), "tcp", host, port, "example.com:443", 200*time.Millisecond)
	var proxyErr *proxyDialError
	if !errors.As(err, &proxyErr) || proxyErr.Category != proxyCategoryTimeout {
		t.Fatalf("timeout was not classified: %v", err)
	}
}

func TestUpstreamTargetConnectTimeoutDoesNotKillProxy(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var header [2]byte
		if _, err := io.ReadFull(conn, header[:]); err != nil {
			return
		}
		methods := make([]byte, header[1])
		_, _ = io.ReadFull(conn, methods)
		_, _ = conn.Write([]byte{5, 0})
		_, _ = readSOCKS5Request(conn)
		time.Sleep(300 * time.Millisecond)
	}()
	host, port := hostPort(t, listener.Addr())
	_, err = dialUpstreamProxy(context.Background(), "tcp", host, port, "example.com:443", 50*time.Millisecond)
	var proxyErr *proxyDialError
	if !errors.As(err, &proxyErr) || proxyErr.Category != proxyCategoryTarget {
		t.Fatalf("target CONNECT timeout was treated as global proxy failure: %v", err)
	}
}

func TestSOCKS5ConnectRequestEncoding(t *testing.T) {
	domain, err := socks5ConnectRequest("example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	wantDomain := append([]byte{5, 1, 0, 3, 11}, []byte("example.com")...)
	wantDomain = binary.BigEndian.AppendUint16(wantDomain, 443)
	if string(domain) != string(wantDomain) {
		t.Fatalf("domain request = %x", domain)
	}
	ipv4, _ := socks5ConnectRequest("1.2.3.4:1080")
	if len(ipv4) != 10 || ipv4[3] != 1 || ipv4[4] != 1 || ipv4[5] != 2 || ipv4[6] != 3 || ipv4[7] != 4 {
		t.Fatalf("IPv4 request = %x", ipv4)
	}
	ipv6, _ := socks5ConnectRequest("[2001:db8::1]:443")
	if len(ipv6) != 22 || ipv6[3] != 4 {
		t.Fatalf("IPv6 request = %x", ipv6)
	}
}

func TestTLSThroughProxyVerifiesCertificate(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer target.Close()
	canary := target.Listener.Addr().String()
	roots := x509.NewCertPool()
	roots.AddCert(target.Certificate())
	previous := canaryRootCAs
	canaryRootCAs = roots
	defer func() { canaryRootCAs = previous }()

	var connects atomic.Int64
	host, port := startRelayProxy(t, &connects)
	if _, err := checkTLSThroughProxy(context.Background(), "tcp", host, port, []string{canary}, 5*time.Second); err != nil {
		t.Fatalf("valid TLS canary failed: %v", err)
	}
	if connects.Load() != 1 {
		t.Fatalf("proxy connections = %d", connects.Load())
	}

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer plain.Close()
	_, err := checkTLSThroughProxy(context.Background(), "tcp", host, port, []string{plain.Listener.Addr().String()}, 3*time.Second)
	var proxyErr *proxyDialError
	if !errors.As(err, &proxyErr) || proxyErr.Category != proxyCategoryTLS {
		t.Fatalf("plain TCP canary was not a TLS failure: %v", err)
	}
	if !directCanaryReachable(context.Background(), []string{canary}, 5*time.Second) {
		t.Fatal("direct canary baseline failed")
	}
	if directCanaryReachable(context.Background(), []string{"127.0.0.1:1"}, 300*time.Millisecond) {
		t.Fatal("closed direct canary reported reachable")
	}
}
