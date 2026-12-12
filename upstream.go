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

// canaryRootCAs is nil in production. Tests inject a local CA so health
// checks can be exercised without contacting public canaries.
var canaryRootCAs *x509.CertPool

const (
	proxyCategoryTimeout  = "proxy_timeout"
	proxyCategoryConnect  = "proxy_connect"
	proxyCategoryAuth     = "proxy_auth"
	proxyCategoryProtocol = "proxy_protocol"
	proxyCategoryTarget   = "target_connect"
	proxyCategoryTLS      = "target_tls"
)

type proxyDialError struct {
	Category        string
	Proxy           string
	Target          string
	Detail          string
	TargetAmbiguous bool
	Err             error
}

func (e *proxyDialError) Error() string {
	detail := e.Detail
	if detail == "" && e.Err != nil {
		detail = e.Err.Error()
	}
	if detail == "" {
		detail = e.Category
	}
	if e.Target != "" {
		return fmt.Sprintf("上游代理 %s 连接 %s 失败：%s", e.Proxy, e.Target, detail)
	}
	return fmt.Sprintf("上游代理 %s 失败：%s", e.Proxy, detail)
}

func (e *proxyDialError) Unwrap() error { return e.Err }

func upstreamNetwork(network string) string {
	switch network {
	case "ipv4":
		return "tcp4"
	case "ipv6":
		return "tcp6"
	default:
		return "tcp"
	}
}

// dialUpstreamProxy performs a SOCKS5 no-authentication handshake and CONNECT
// request. It deliberately sends the target host name to the proxy so DNS is
// resolved by the upstream, not by this entry.
func dialUpstreamProxy(ctx context.Context, network, host string, port int, target string, timeout time.Duration) (net.Conn, error) {
	target, err := normalizeTarget(target)
	if err != nil {
		return nil, &proxyDialError{Category: proxyCategoryProtocol, Proxy: net.JoinHostPort(host, strconv.Itoa(port)), Target: target, Detail: "目标地址无效", Err: err}
	}
	proxyAddr := net.JoinHostPort(host, strconv.Itoa(port))
	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	dialer := net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	conn, err := dialer.DialContext(ctx, upstreamNetwork(network), proxyAddr)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
			return nil, &proxyDialError{Category: proxyCategoryTimeout, Proxy: proxyAddr, Target: target, Detail: "连接代理超时", Err: err}
		}
		return nil, &proxyDialError{Category: proxyCategoryConnect, Proxy: proxyAddr, Target: target, Detail: "无法连接代理端口", Err: err}
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetDeadline(deadline)
	fail := func(category, detail string, cause error) (net.Conn, error) {
		conn.Close()
		return nil, &proxyDialError{Category: category, Proxy: proxyAddr, Target: target, Detail: detail, Err: cause}
	}
	if _, err = conn.Write([]byte{5, 1, 0}); err != nil {
		return fail(proxyCategoryProtocol, "发送 SOCKS5 握手失败", err)
	}
	var method [2]byte
	if _, err = io.ReadFull(conn, method[:]); err != nil {
		if isTimeout(err) {
			return fail(proxyCategoryTimeout, "等待 SOCKS5 握手响应超时", err)
		}
		return fail(proxyCategoryProtocol, "读取 SOCKS5 握手响应失败", err)
	}
	if method[0] != 5 {
		return fail(proxyCategoryProtocol, "代理不是 SOCKS5", nil)
	}
	switch method[1] {
	case 0:
		// no authentication: the only mode accepted by this pool
	case 2:
		return fail(proxyCategoryAuth, "代理要求用户名密码认证", nil)
	case 0xff:
		return fail(proxyCategoryAuth, "代理拒绝无认证方式", nil)
	default:
		return fail(proxyCategoryProtocol, "代理选择了不支持的认证方式", nil)
	}
	request, err := socks5ConnectRequest(target)
	if err != nil {
		return fail(proxyCategoryProtocol, "无法编码目标地址", err)
	}
	if _, err = conn.Write(request); err != nil {
		return fail(proxyCategoryProtocol, "发送 SOCKS5 CONNECT 失败", err)
	}
	rep, err := readSOCKS5Reply(conn)
	if err != nil {
		if isTimeout(err) {
			// Once method negotiation succeeded, a CONNECT reply timeout is
			// ambiguous between the destination and the exit. Keep it scoped to
			// this target+proxy instead of declaring the whole proxy unhealthy.
			conn.Close()
			return nil, &proxyDialError{Category: proxyCategoryTarget, Proxy: proxyAddr, Target: target, Detail: "等待目标 CONNECT 响应超时", TargetAmbiguous: true, Err: err}
		}
		return fail(proxyCategoryProtocol, "读取 SOCKS5 CONNECT 响应失败", err)
	}
	if rep == 7 {
		return fail(proxyCategoryProtocol, "代理不支持 SOCKS5 CONNECT", nil)
	}
	if rep != 0 {
		return fail(proxyCategoryTarget, socks5ReplyDetail(rep), nil)
	}
	stop()
	conn.SetDeadline(time.Time{})
	return conn, nil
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
		request = binary.BigEndian.AppendUint16(request, uint16(port))
		return request, nil
	}
	if len(host) == 0 || len(host) > 255 {
		return nil, fmt.Errorf("invalid target host")
	}
	request := append([]byte{5, 1, 0, 3, byte(len(host))}, []byte(host)...)
	request = binary.BigEndian.AppendUint16(request, uint16(port))
	return request, nil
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

func socks5ReplyDetail(rep byte) string {
	switch rep {
	case 1:
		return "代理返回通用失败"
	case 2:
		return "代理规则禁止连接该目标"
	case 3:
		return "目标网络不可达"
	case 4:
		return "目标主机不可达"
	case 5:
		return "目标连接被拒绝"
	case 6:
		return "目标 TTL 过期"
	case 7:
		return "代理不支持 CONNECT 命令"
	case 8:
		return "代理不支持目标地址类型"
	default:
		return fmt.Sprintf("代理返回 SOCKS5 错误码 %d", rep)
	}
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// checkTLSThroughProxy verifies that the proxy can reach at least one canary
// and complete a certificate-validating TLS handshake. A TCP-only probe would
// treat broken or intercepting proxies as healthy.
func checkTLSThroughProxy(ctx context.Context, network, host string, port int, canaries []string, timeout time.Duration) (time.Duration, error) {
	if len(canaries) == 0 {
		return 0, &proxyDialError{Category: proxyCategoryProtocol, Proxy: net.JoinHostPort(host, strconv.Itoa(port)), Detail: "没有健康检查目标"}
	}
	started := time.Now()
	overall, cancelOverall := context.WithTimeout(ctx, timeout)
	defer cancelOverall()
	perCanary := timeout / time.Duration(len(canaries))
	if perCanary < 100*time.Millisecond {
		perCanary = 100 * time.Millisecond
	}
	var last error
	for _, canary := range canaries {
		attempt, cancel := context.WithTimeout(overall, perCanary)
		conn, err := dialUpstreamProxy(attempt, network, host, port, canary, perCanary)
		if err == nil {
			canaryHost, _, _ := net.SplitHostPort(canary)
			tlsConn := tls.Client(conn, &tls.Config{ServerName: canaryHost, MinVersion: tls.VersionTLS12, RootCAs: canaryRootCAs})
			tlsConn.SetDeadline(time.Now().Add(perCanary))
			err = tlsConn.HandshakeContext(attempt)
			if err == nil {
				tlsConn.Close()
				cancel()
				return time.Since(started), nil
			}
			conn.Close()
			last = &proxyDialError{Category: proxyCategoryTLS, Proxy: net.JoinHostPort(host, strconv.Itoa(port)), Target: canary, Detail: "TLS 证书或握手校验失败", Err: err}
		} else {
			last = err
		}
		cancel()
		var proxyErr *proxyDialError
		if errors.As(last, &proxyErr) && (proxyErr.Category == proxyCategoryAuth || proxyErr.Category == proxyCategoryConnect || proxyErr.Category == proxyCategoryProtocol) {
			break
		}
		if overall.Err() != nil {
			break
		}
	}
	if last == nil {
		last = &proxyDialError{Category: proxyCategoryTimeout, Proxy: net.JoinHostPort(host, strconv.Itoa(port)), Detail: "健康检查超时", Err: overall.Err()}
	}
	return 0, last
}

// directCanaryReachable is a baseline guard: if the local network cannot reach
// any canary, a sweep of proxy failures is inconclusive and must not be used to
// mark the whole pool unhealthy.
func directCanaryReachable(ctx context.Context, canaries []string, timeout time.Duration) bool {
	if len(canaries) == 0 {
		return false
	}
	overall, cancelOverall := context.WithTimeout(ctx, timeout)
	defer cancelOverall()
	perCanary := timeout / time.Duration(len(canaries))
	if perCanary < 100*time.Millisecond {
		perCanary = 100 * time.Millisecond
	}
	for _, canary := range canaries {
		host, _, err := net.SplitHostPort(canary)
		if err != nil {
			continue
		}
		attempt, cancel := context.WithTimeout(overall, perCanary)
		dialer := &net.Dialer{Timeout: perCanary}
		conn, err := dialer.DialContext(attempt, "tcp", canary)
		if err != nil {
			cancel()
			continue
		}
		tlsConn := tls.Client(conn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: canaryRootCAs})
		tlsConn.SetDeadline(time.Now().Add(perCanary))
		err = tlsConn.HandshakeContext(attempt)
		tlsConn.Close()
		cancel()
		if err == nil {
			return true
		}
		if overall.Err() != nil {
			break
		}
	}
	return false
}
