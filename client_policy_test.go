package main

import (
	"context"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPerClientRotationAvoidsPreviousAndFallsBack(t *testing.T) {
	_, a := setupTest(t)
	defer a.shutdown()
	a.pool.configure(poolSettings{MaxSize: 10, MinHealthy: 1, MaxPerProxy: 1, Selection: "round_robin", ClientRotation: "per_client"}, 10*time.Minute)
	addVerifiedProxy(t, a.pool, "1.1.1.1", 1080)
	addVerifiedProxy(t, a.pool, "8.8.8.8", 1080)
	const client = "192.0.2.10"
	first := a.selectUpstream(client, a.config(), nil, time.Now())
	if first == nil {
		t.Fatal("no first upstream")
	}
	a.pool.release(first.ID)
	second := a.selectUpstream(client, a.config(), nil, time.Now())
	if second == nil || second.ID == first.ID {
		t.Fatalf("client immediately reused upstream: first=%+v second=%+v", first, second)
	}
	a.pool.release(second.ID)
	third := a.selectUpstream(client, a.config(), nil, time.Now())
	if third == nil || third.ID != first.ID {
		t.Fatalf("rotation did not wrap after alternatives were used: first=%+v third=%+v", first, third)
	}
	a.pool.release(third.ID)

	a.pool.remove(second.ID)
	for i := 0; i < 2; i++ {
		selected := a.selectUpstream(client, a.config(), nil, time.Now())
		if selected == nil || selected.ID != third.ID {
			t.Fatalf("only viable upstream was not reused: %+v", selected)
		}
		a.pool.release(selected.ID)
	}
}

func TestPerClientConcurrentReservationsUseDifferentUpstreams(t *testing.T) {
	_, a := setupTest(t)
	defer a.shutdown()
	a.pool.configure(poolSettings{MaxSize: 10, MinHealthy: 1, MaxPerProxy: 2, Selection: "round_robin", ClientRotation: "per_client"}, 10*time.Minute)
	addVerifiedProxy(t, a.pool, "1.1.1.1", 1080)
	addVerifiedProxy(t, a.pool, "8.8.8.8", 1080)
	const client = "192.0.2.20"
	first := a.selectUpstream(client, a.config(), nil, time.Now())
	second := a.selectUpstream(client, a.config(), nil, time.Now())
	if first == nil || second == nil || first.ID == second.ID {
		t.Fatalf("concurrent reservations collided: first=%+v second=%+v", first, second)
	}
	a.pool.release(first.ID)
	a.pool.release(second.ID)
}

func TestPerClientConnectionLimitReleasesOnClose(t *testing.T) {
	_, a := setupTest(t)
	defer a.shutdown()
	cfg := a.config()
	cfg.MaxPerClient = 1
	a.configValue.Store(&cfg)
	var connections atomic.Int64
	host, port := startRelayProxy(t, &connections)
	addVerifiedProxy(t, a.pool, host, port)
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		for {
			conn, err := target.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()
	ctx := context.WithValue(context.Background(), clientContextKey{}, "192.0.2.30")
	first, err := a.dial(ctx, "tcp", target.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.dial(ctx, "tcp", target.Addr().String()); err == nil || !strings.Contains(err.Error(), "for client") {
		if err == nil {
			t.Fatal("second connection exceeded per-client limit")
		}
		t.Fatalf("unexpected error: %v", err)
	}
	if a.rejectedClient.Load() != 1 {
		t.Fatalf("client rejection count = %d", a.rejectedClient.Load())
	}
	first.Close()
	third, err := a.dial(ctx, "tcp", target.Addr().String())
	if err != nil {
		t.Fatalf("client slot was not released: %v", err)
	}
	third.Close()
	_, active := a.clients.stats()
	if active != 0 {
		t.Fatalf("client active count leaked: %d", active)
	}
}

func TestClientKeyFromAddr(t *testing.T) {
	if got := clientKeyFromAddr(&net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 1234}); got != "192.0.2.1" {
		t.Fatalf("IPv4 key = %q", got)
	}
	if got := clientKeyFromAddr(&net.TCPAddr{IP: net.ParseIP("2001:db8::1"), Port: 1234}); got != "2001:db8::1" {
		t.Fatalf("IPv6 key = %q", got)
	}
}
