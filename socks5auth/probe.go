package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"
)

// limiter is a simple token bucket that paces connection creation. Pacing
// matters more than raw concurrency: per source address, Linux ephemeral ports
// and TIME_WAIT cap sustained new connections at roughly 400-500 per second.
type limiter struct {
	tokens chan struct{}
	stop   chan struct{}
	once   sync.Once
}

func newLimiter(perSecond int) *limiter {
	if perSecond <= 0 {
		return nil
	}
	interval := time.Second / time.Duration(perSecond)
	if interval <= 0 {
		interval = time.Microsecond
	}
	l := &limiter{
		tokens: make(chan struct{}, 1),
		stop:   make(chan struct{}),
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				select {
				case l.tokens <- struct{}{}:
				default:
				}
			case <-l.stop:
				return
			}
		}
	}()
	return l
}

func (l *limiter) wait(ctx context.Context) error {
	if l == nil {
		return nil
	}
	select {
	case <-l.tokens:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *limiter) close() {
	if l == nil {
		return
	}
	l.once.Do(func() { close(l.stop) })
}

type probeOutcome struct {
	Verified bool
	AuthOK   bool
	Latency  time.Duration
	Canary   string
	Err      error
}

func probeCandidate(ctx context.Context, cand candidate, creds []Credential, o socksOptions) result {
	address := cand.address()
	base := result{
		IP:        cand.IP,
		Port:      cand.Port,
		Country:   cand.Country,
		CheckedAt: time.Now(),
	}

	for _, cred := range creds {
		outcome := probeCredential(ctx, address, cred, o)
		switch {
		case outcome.Verified:
			any, _ := acceptsAnyCredential(ctx, address, cred.User, o)
			if any {
				base.Status = statusAuthAny
				base.User = cred.User
				base.Pass = cred.Pass
				base.LatencyMS = outcome.Latency.Milliseconds()
				base.Canary = outcome.Canary
				base.Error = "proxy accepted an arbitrary password"
				return base
			}
			base.Status = statusVerified
			base.User = cred.User
			base.Pass = cred.Pass
			base.LatencyMS = outcome.Latency.Milliseconds()
			base.Canary = outcome.Canary
			return base

		case outcome.AuthOK:
			// The pair was accepted but no canary completed. Another pair will
			// not fix a broken exit, so stop here. The credential is kept in the
			// internal journal to make later calibration possible.
			base.Status = statusCanaryFail
			base.User = cred.User
			base.Pass = cred.Pass
			base.Error = outcome.Err.Error()
			return base

		case errors.Is(outcome.Err, errNoAuth):
			base.Status = statusNoAuth
			base.Error = outcome.Err.Error()
			return base

		case errors.Is(outcome.Err, errAuthRejected):
			continue

		case ctx.Err() != nil:
			base.Status = statusError
			base.Error = ctx.Err().Error()
			return base

		default:
			base.Status = statusError
			base.Error = outcome.Err.Error()
			return base
		}
	}

	base.Status = statusAuthFail
	base.Error = "no credential accepted"
	return base
}

func probeCredential(ctx context.Context, address string, cred Credential, o socksOptions) probeOutcome {
	start := time.Now()
	conn, err := authenticate(ctx, address, cred, o)
	if err != nil {
		return probeOutcome{Err: err}
	}
	authOK := true

	var last error
	for i, canary := range o.canaries {
		if i > 0 {
			// A failed CONNECT leaves the SOCKS5 session unusable. Reconnect
			// with the same accepted credential for the next canary.
			conn, err = authenticate(ctx, address, cred, o)
			if err != nil {
				last = err
				break
			}
		}
		_, err = connectAndTLS(ctx, conn, canary, o)
		conn.Close()
		conn = nil
		if err == nil {
			return probeOutcome{
				Verified: true,
				AuthOK:   true,
				Latency:  time.Since(start),
				Canary:   canary,
			}
		}
		last = err
	}

	if last == nil {
		last = fmt.Errorf("no canary configured")
	}
	return probeOutcome{
		AuthOK: authOK,
		Err:    fmt.Errorf("%w: %v", errCanary, last),
	}
}

// acceptsAnyCredential detects proxies that accept any password for the
// accepted username, or any credential at all. Such a node is not a weak-
// credential node and is excluded from the auth feed by default. This costs
// one extra connection per verified node.
func acceptsAnyCredential(ctx context.Context, address, user string, o socksOptions) (bool, error) {
	bogus := Credential{
		User: user,
		Pass: "__socks5auth_" + randomHex(16),
	}
	conn, err := authenticate(ctx, address, bogus, o)
	if err != nil {
		if errors.Is(err, errAuthRejected) || errors.Is(err, errNoAuth) {
			return false, nil
		}
		return false, err
	}
	conn.Close()
	return true, nil
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}
