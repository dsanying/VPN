package core

// speedtest_transport_test.go — NetTransport 集成测试（本地 mock CONNECT 代理 + 明文/TLS origin，
// 对齐 TS speed-test-warm-ttfb.test.ts 的集成面）：
//   - warm RTT 只计第二次请求往返（建连/TLS 握手/第一次暖身不计入）；
//   - TLS 校验铁律：未信任证书 → tls-error 证书类，绝不伪装可达（InsecureSkipVerify 恒 false）；
//   - CONNECT 非 200 / 对端早关 / 整体超时 / 非 2xx 状态 四类失败传播；
//   - TCP 端口连通不能冒充代理可用（健康检查要求 204 语义）。

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

type mockProxyOpts struct {
	connectDelay    time.Duration
	firstDelay      time.Duration
	secondDelay     time.Duration
	status          int
	failConnect     bool
	closeAfterFirst bool
	tlsServe        bool
	cert            tls.Certificate
	firstBody       string
}

// startMockProxy：CONNECT 后按计次 GET 响应（时延模拟 connect/first/second 分离）。
func startMockProxy(t *testing.T, opts mockProxyOpts) (port int, closeFn func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port = ln.Addr().(*net.TCPAddr).Port
	serve := func(conn net.Conn) {
		defer conn.Close()
		// 读 CONNECT 头
		buf := make([]byte, 4096)
		total := []byte{}
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				total = append(total, buf[:n]...)
			}
			if strings.Contains(string(total), "\r\n\r\n") || err != nil {
				break
			}
		}
		reply := func() {
			if opts.failConnect {
				conn.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
				return
			}
			conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
			var stream net.Conn = conn
			if opts.tlsServe {
				tlsConn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{opts.cert}})
				if err := tlsConn.Handshake(); err != nil {
					return
				}
				stream = tlsConn
			}
			serveOrigin(stream, opts)
		}
		if opts.connectDelay > 0 {
			time.Sleep(opts.connectDelay)
		}
		reply()
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	return port, func() { ln.Close() }
}

func serveOrigin(conn net.Conn, opts mockProxyOpts) {
	status := opts.status
	if status == 0 {
		status = 204
	}
	reqBuf := []byte{}
	count := 0
	buf := make([]byte, 4096)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return
		}
		reqBuf = append(reqBuf, buf[:n]...)
		for strings.Contains(string(reqBuf), "\r\n\r\n") {
			idx := strings.Index(string(reqBuf), "\r\n\r\n")
			reqBuf = reqBuf[idx+4:]
			count++
			isFirst := count == 1
			delay := opts.secondDelay
			if isFirst {
				delay = opts.firstDelay
			}
			body := ""
			if isFirst {
				body = opts.firstBody
			}
			var resp string
			if body != "" {
				resp = "HTTP/1.1 200 OK\r\nContent-Length: " + itoa(len(body)) + "\r\n\r\n" + body
			} else {
				resp = "HTTP/1.1 " + itoa(status) + " X\r\nContent-Length: 0\r\n\r\n"
			}
			go func(resp string, delay time.Duration, closeNow bool) {
				time.Sleep(delay)
				if _, err := conn.Write([]byte(resp)); err != nil {
					return
				}
				if closeNow {
					conn.Close()
				}
			}(resp, delay, isFirst && opts.closeAfterFirst)
		}
	}
}

func makeTestCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "speedtest.local"},
		DNSNames:              []string{"speedtest.local"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	pool := x509.NewCertPool()
	pool.AddCert(&tmpl)
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool = x509.NewCertPool()
	pool.AddCert(parsed)
	return cert, pool
}

func TestNetTransportWarmRTTOnlySecondCounted(t *testing.T) {
	cert, _ := makeTestCert(t)
	_ = cert
	port, closeFn := startMockProxy(t, mockProxyOpts{
		connectDelay: 100 * time.Millisecond,
		firstDelay:   250 * time.Millisecond,
		secondDelay:  60 * time.Millisecond,
	})
	defer closeFn()
	transport := &NetTransport{}
	target := ResolveSpeedTestTarget("http://speedtest.local/generate_204")
	start := time.Now()
	m := transport.MeasureViaTunnel(context.Background(), port, 8*time.Second, target, 0)
	elapsed := time.Since(start)
	if !m.OK {
		t.Fatalf("期望测量成功，实际失败 reason=%q", m.Reason)
	}
	// warm RTT ≈ secondDelay(60ms)——远低于 connect(100)+first(250)。
	if m.Latency > 200 {
		t.Errorf("latency %d 过高（暖身/建连被计入）", m.Latency)
	}
	if elapsed < 400*time.Millisecond {
		t.Logf("总耗时 %v 正常包含暖身", elapsed)
	}
}

func TestNetTransportTLSVerificationEnforced(t *testing.T) {
	cert, pool := makeTestCert(t)
	port, closeFn := startMockProxy(t, mockProxyOpts{tlsServe: true, cert: cert, secondDelay: 20 * time.Millisecond})
	defer closeFn()
	target := ResolveSpeedTestTarget("https://speedtest.local/generate_204")

	// 未信任证书 → tls-error 证书类（绝不伪装可达）。
	untrusted := &NetTransport{}
	m := untrusted.MeasureViaTunnel(context.Background(), port, 2*time.Second, target, 0)
	if m.OK {
		t.Fatal("未信任证书竟测量成功——TLS 校验失效")
	}
	if !strings.HasPrefix(m.Reason, "tls-error:") {
		t.Errorf("reason 期望 tls-error: 实际 %q", m.Reason)
	}
	if got := ClassifySpeedTestFailure(m.Reason); got != "certificate" {
		t.Errorf("自签证书应归入 certificate 类，实际 %q", got)
	}

	// 信任测试 CA → 成功（TLS 握手归入暖身，不计入）。
	trusted := &NetTransport{RootCAs: pool}
	port2, closeFn2 := startMockProxy(t, mockProxyOpts{
		tlsServe: true, cert: cert, firstDelay: 100 * time.Millisecond, secondDelay: 30 * time.Millisecond,
	})
	defer closeFn2()
	m2 := trusted.MeasureViaTunnel(context.Background(), port2, 5*time.Second, target, 0)
	if !m2.OK {
		t.Fatalf("信任 CA 下测量失败 reason=%q", m2.Reason)
	}
	if m2.Latency > 150 {
		t.Errorf("latency %d 过高（TLS 握手被计入）", m2.Latency)
	}
}

func TestNetTransportFailurePropagation(t *testing.T) {
	target := ResolveSpeedTestTarget("http://speedtest.local/generate_204")
	transport := &NetTransport{}

	// CONNECT 非 200 → connect-502。
	port, closeFn := startMockProxy(t, mockProxyOpts{failConnect: true})
	m := transport.MeasureViaTunnel(context.Background(), port, time.Second, target, 0)
	closeFn()
	if m.OK || !strings.HasPrefix(m.Reason, "connect-") {
		t.Errorf("CONNECT 502: 期望 connect-* 实际 %+v", m)
	}

	// 对端早关 → early-close。
	port2, closeFn2 := startMockProxy(t, mockProxyOpts{firstDelay: 10 * time.Millisecond, closeAfterFirst: true})
	m2 := transport.MeasureViaTunnel(context.Background(), port2, 2*time.Second, target, 0)
	closeFn2()
	if m2.OK || m2.Reason != "early-close" {
		t.Errorf("早关: 期望 early-close 实际 %+v", m2)
	}

	// 整体超时（响应迟迟不来）→ timeout，且在总超时附近返回。
	port3, closeFn3 := startMockProxy(t, mockProxyOpts{firstDelay: 5 * time.Second})
	start := time.Now()
	m3 := transport.MeasureViaTunnel(context.Background(), port3, 300*time.Millisecond, target, 0)
	elapsed := time.Since(start)
	closeFn3()
	if m3.OK || m3.Reason != "timeout" {
		t.Errorf("超时: 期望 timeout 实际 %+v", m3)
	}
	if elapsed > 1500*time.Millisecond {
		t.Errorf("超时返回过晚: %v", elapsed)
	}

	// 非 2xx（CF-Workers 403 实况）→ http-403，不当成功记 TTFB。
	port4, closeFn4 := startMockProxy(t, mockProxyOpts{status: 403, firstDelay: 5 * time.Millisecond, secondDelay: 5 * time.Millisecond})
	m4 := transport.MeasureViaTunnel(context.Background(), port4, 2*time.Second, target, 0)
	closeFn4()
	if m4.OK || m4.Reason != "http-403" {
		t.Errorf("403: 期望 http-403 实际 %+v", m4)
	}

	// requiredStatus=204 健康语义：200 可达但不满足 204 契约（TCP 通/页面可达 ≠ 代理可用）。
	port5, closeFn5 := startMockProxy(t, mockProxyOpts{status: 200, firstDelay: 5 * time.Millisecond, secondDelay: 5 * time.Millisecond})
	m5 := transport.MeasureViaTunnel(context.Background(), port5, 2*time.Second, target, 204)
	closeFn5()
	if m5.OK || m5.Reason != "http-200" {
		t.Errorf("requiredStatus: 期望 http-200 实际 %+v", m5)
	}
}

func TestNetTransportTCPConnectNeverCountsAsUsable(t *testing.T) {
	// 裸 TCP 监听器（非 HTTP 代理、不应答）——即便端口连通也不得产出可用结果。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			// 永不响应——模拟黑洞端点
			go func() { time.Sleep(3 * time.Second); conn.Close() }()
		}
	}()
	transport := &NetTransport{}
	target := ResolveSpeedTestTarget("http://speedtest.local/generate_204")
	m := transport.MeasureViaTunnel(context.Background(), ln.Addr().(*net.TCPAddr).Port, 400*time.Millisecond, target, 0)
	if m.OK {
		t.Fatal("裸 TCP 端口连通竟产出可用测速结果——违反仓库铁律")
	}
}
