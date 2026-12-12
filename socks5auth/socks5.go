package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"time"
)

var (
	// errNoAuth means the server did not select username/password auth. In this
	// tool that is a normal negative result, not a connectivity failure.
	errNoAuth = errors.New("server does not offer username/password authentication")
	// errAuthRejected means the server selected user/pass auth but rejected the
	// current pair. The caller should try the next pair.
	errAuthRejected = errors.New("username/password rejected")
	// errCanary means authentication accepted the pair but the proxy could not
	// complete a CONNECT + TLS canary check.
	errCanary = errors.New("canary verification failed")
)

type socksOptions struct {
	network       string
	dialTimeout   time.Duration
	authTimeout   time.Duration
	canaryTimeout time.Duration
	canaries      []string
	rootCAs       *x509.CertPool
	limiter       *limiter
}

func dialProxy(ctx context.Context, address string, o socksOptions) (net.Conn, error) {
	if o.limiter != nil {
		if err := o.limiter.wait(ctx); err != nil {
			return nil, err
		}
	}
	dialer := net.Dialer{Timeout: o.dialTimeout, KeepAlive: 30 * time.Second}
	return dialer.DialContext(ctx, o.network, address)
}

// authenticate opens a fresh connection and offers exactly one method:
// username/password (0x02). A no-auth-only server answers 0xff and is skipped;
// a user/pass server answers 0x02 and we perform RFC 1929 authentication.
func authenticate(ctx context.Context, address string, cred Credential, o socksOptions) (net.Conn, error) {
	conn, err := dialProxy(ctx, address, o)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			conn.Close()
		}
	}()

	conn.SetDeadline(time.Now().Add(o.authTimeout))
	if _, err = conn.Write([]byte{5, 1, 2}); err != nil {
		return nil, err
	}
	var method [2]byte
	if _, err = io.ReadFull(conn, method[:]); err != nil {
		return nil, err
	}
	if method[0] != 5 {
		return nil, fmt.Errorf("not a SOCKS5 server")
	}
	if method[1] != 2 {
		if method[1] == 0xff || method[1] == 0 {
			return nil, errNoAuth
		}
		return nil, fmt.Errorf("unexpected SOCKS5 method 0x%02x", method[1])
	}

	if len(cred.User) > 255 || len(cred.Pass) > 255 {
		return nil, fmt.Errorf("credential exceeds 255 bytes")
	}
	request := make([]byte, 0, 3+len(cred.User)+len(cred.Pass))
	request = append(request, 1, byte(len(cred.User)))
	request = append(request, cred.User...)
	request = append(request, byte(len(cred.Pass)))
	request = append(request, cred.Pass...)
	if _, err = conn.Write(request); err != nil {
		return nil, err
	}
	var status [2]byte
	if _, err = io.ReadFull(conn, status[:]); err != nil {
		return nil, err
	}
	if status[0] != 1 {
		return nil, fmt.Errorf("invalid authentication response version %d", status[0])
	}
	if status[1] != 0 {
		return nil, errAuthRejected
	}

	ok = true
	conn.SetDeadline(time.Time{})
	return conn, nil
}

// connectAndTLS sends CONNECT for one canary and completes a certificate-
// validating TLS handshake through the proxy. It does not close conn; the
// caller owns it.
func connectAndTLS(ctx context.Context, conn net.Conn, canary string, o socksOptions) (time.Duration, error) {
	start := time.Now()
	conn.SetDeadline(time.Now().Add(o.canaryTimeout))

	request, err := socks5ConnectRequest(canary)
	if err != nil {
		return 0, err
	}
	if _, err = conn.Write(request); err != nil {
		return 0, err
	}
	reply, err := readSOCKS5Reply(conn)
	if err != nil {
		return 0, err
	}
	if reply != 0 {
		return 0, fmt.Errorf("canary CONNECT failed: %s", socks5ReplyText(reply))
	}

	host, _, err := net.SplitHostPort(canary)
	if err != nil {
		return 0, err
	}
	tlsConn := tls.Client(conn, &tls.Config{
		ServerName: host,
		MinVersion: tls.VersionTLS12,
		RootCAs:    o.rootCAs,
	})
	if err = tlsConn.HandshakeContext(ctx); err != nil {
		return 0, err
	}
	return time.Since(start), nil
}

func socks5ConnectRequest(target string) ([]byte, error) {
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid target port")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		request := []byte{5, 1, 0}
		if addr.Is4() {
			request = append(request, 1)
			v := addr.As4()
			request = append(request, v[:]...)
		} else {
			request = append(request, 4)
			v := addr.As16()
			request = append(request, v[:]...)
		}
		return binary.BigEndian.AppendUint16(request, uint16(port)), nil
	}
	if len(host) == 0 || len(host) > 255 {
		return nil, fmt.Errorf("invalid target host")
	}
	request := append([]byte{5, 1, 0, 3, byte(len(host))}, []byte(host)...)
	return binary.BigEndian.AppendUint16(request, uint16(port)), nil
}

func readSOCKS5Reply(conn net.Conn) (byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return 0, err
	}
	if header[0] != 5 {
		return 0, fmt.Errorf("invalid SOCKS version")
	}
	var addressLength int
	switch header[3] {
	case 1:
		addressLength = 4
	case 4:
		addressLength = 16
	case 3:
		var length [1]byte
		if _, err := io.ReadFull(conn, length[:]); err != nil {
			return 0, err
		}
		addressLength = int(length[0])
	case 0:
		// Some proxies omit the bound address. The reply is still complete.
		return header[1], nil
	default:
		return 0, fmt.Errorf("invalid SOCKS address type")
	}
	if _, err := io.ReadFull(conn, make([]byte, addressLength+2)); err != nil {
		return 0, err
	}
	return header[1], nil
}

func socks5ReplyText(reply byte) string {
	switch reply {
	case 1:
		return "general failure"
	case 2:
		return "connection not allowed"
	case 3:
		return "network unreachable"
	case 4:
		return "host unreachable"
	case 5:
		return "connection refused"
	case 6:
		return "TTL expired"
	case 7:
		return "command not supported"
	case 8:
		return "address type not supported"
	default:
		return fmt.Sprintf("SOCKS5 reply %d", reply)
	}
}
