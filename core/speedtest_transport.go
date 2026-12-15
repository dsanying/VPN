package core

// speedtest_transport.go — measureViaTunnel/queryDnsAOverTcpViaProxy 的真实网络实现（stdlib）。
//
// 铁律同 TS：经 127.0.0.1:proxyPort 的 HTTP 代理 CONNECT 隧道发真实请求；https 目标在隧道上
// 做**校验证书**的 TLS 握手（系统根 + 不跳过校验）；裸 TCP 建连绝不充当代理可用证据；
// 同一条隧道两次 GET、只计第二次响应头收齐的 warm RTT（对齐 mihomo unified-delay）。

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// NetTransport：生产 Transport + DNSProber。TLS 校验使用系统根证书（与 OS/浏览器同信任边界）。
type NetTransport struct {
	// DialContext：可注入拨号接缝（默认 net.Dialer）；测试/隔离网络可替换。
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	// RootCAs：nil = 系统根（ crypto/tls 默认——sing-box 出口语义对齐 OS 信任边界）。
	RootCAs *x509.CertPool
}

func (t *NetTransport) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if t.DialContext != nil {
		return t.DialContext(ctx, network, addr)
	}
	d := &net.Dialer{}
	return d.DialContext(ctx, network, addr)
}

// MeasureViaTunnel：CONNECT 隧道 + （https）TLS 握手 + 两次 GET warm RTT，单一总超时兜底。
func (t *NetTransport) MeasureViaTunnel(
	ctx context.Context,
	proxyPort int,
	timeout time.Duration,
	target SpeedTestTarget,
	requiredStatus int,
) TunnelMeasure {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// TS 语义：单一总超时定时器与整个 measure 竞速——计时器先触发即 'timeout'（无论处于
	// connect/TLS/GET 哪一阶段）；隧道序列本身的错误先产出则按其 reason。超时即关连接解阻塞。
	type tunnelOutcome struct {
		measure TunnelMeasure
		conn    net.Conn
	}
	outcomeCh := make(chan TunnelMeasure, 1)
	connCh := make(chan net.Conn, 1)
	go func() {
		outcomeCh <- t.measureTunnelSequence(ctx, proxyPort, target, requiredStatus, connCh)
	}()
	select {
	case m := <-outcomeCh:
		return m
	case <-ctx.Done():
		select {
		case conn := <-connCh:
			conn.Close()
		default:
		}
		// 连接可能尚未建立——稍后由 measureTunnelSequence 侧 defer 收尾；结果按超时判。
		select {
		case m := <-outcomeCh:
			_ = m // 序列已自收，丢弃（超时优先）
		default:
		}
		return TunnelMeasure{OK: false, Reason: "timeout"}
	}
}

// measureTunnelSequence：CONNECT + （https）TLS + 两次 GET 的隧道序列本体。
func (t *NetTransport) measureTunnelSequence(
	ctx context.Context,
	proxyPort int,
	target SpeedTestTarget,
	requiredStatus int,
	connCh chan<- net.Conn,
) TunnelMeasure {
	connectHost := target.Host + ":" + strconv.Itoa(target.Port)
	if isIpv6Literal(target.Host) {
		connectHost = "[" + target.Host + "]" + ":" + strconv.Itoa(target.Port)
	}
	proxyAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(proxyPort))
	conn, err := t.dial(ctx, "tcp", proxyAddr)
	if err != nil {
		if isTimeoutErr(err) {
			return TunnelMeasure{OK: false, Reason: "connect-timeout"}
		}
		return TunnelMeasure{OK: false, Reason: "connect-error"}
	}
	connCh <- conn
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	// CONNECT 始终显式 host:port（标准端口也带，避免非标端口拼接歧义）。
	connectReq := "CONNECT " + connectHost + " HTTP/1.1\r\nHost: " + connectHost + "\r\n\r\n"
	if _, err := conn.Write([]byte(connectReq)); err != nil {
		return TunnelMeasure{OK: false, Reason: finishConnErr(err)}
	}
	statusLine, err := readStatusLine(conn)
	if err != nil {
		return TunnelMeasure{OK: false, Reason: finishConnErr(err)}
	}
	code := ParseHTTPStatusCode(statusLine)
	if code == nil {
		return TunnelMeasure{OK: false, Reason: "connect-downgraded"}
	}
	if *code != 200 {
		return TunnelMeasure{OK: false, Reason: "connect-" + strconv.Itoa(*code)}
	}

	var stream net.Conn = conn
	if target.https() {
		serverName := target.Host
		if isIPLiteral(target.Host) {
			serverName = ""
		}
		tlsConn := tls.Client(conn, &tls.Config{
			ServerName:         serverName,
			InsecureSkipVerify: false, // 铁律：绝不关闭校验——拦截页不能冒充代理可用
			RootCAs:            t.RootCAs,
		})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return TunnelMeasure{OK: false, Reason: tlsErrorReason(err)}
		}
		stream = tlsConn
	}
	if tc, ok := stream.(interface{ SetNoDelay(bool) error }); ok {
		_ = tc.SetNoDelay(true)
	}

	session := newWarmRTTSession(target, requiredStatus, time.Now)
	writeReq := func() bool {
		if !session.takeNeedWrite() {
			return true
		}
		_, err := stream.Write(session.requestBytes())
		return err == nil
	}
	// 首请求立即发送（TS: conn.write 于注册处理器后）。
	session.needWrite = true
	if !writeReq() {
		return TunnelMeasure{OK: false, Reason: "tunnel-error"}
	}
	buf := make([]byte, 16384)
	for {
		if session.outcome.done {
			return TunnelMeasure{OK: session.outcome.measured, Latency: session.outcome.latencyMs, Reason: session.outcome.reason}
		}
		n, err := stream.Read(buf)
		if n > 0 {
			session.feedData(buf[:n])
			if session.takeNeedWrite() {
				if _, werr := stream.Write(session.requestBytes()); werr != nil && !session.outcome.done {
					return TunnelMeasure{OK: false, Reason: "tunnel-error"}
				}
			}
		}
		if err != nil {
			if !session.outcome.done {
				if errors.Is(err, io.EOF) {
					session.feedEnd()
				} else if isTimeoutErr(err) {
					session.complete(false, 0, "timeout")
				} else {
					session.feedError()
				}
			}
			if session.outcome.done {
				return TunnelMeasure{OK: session.outcome.measured, Latency: session.outcome.latencyMs, Reason: session.outcome.reason}
			}
			return TunnelMeasure{OK: false, Reason: "tunnel-error"}
		}
	}
}

// readStatusLine：CONNECT 响应头读取（至 \r\n\r\n），返回首行。上限 64K 对齐 warm 头界。
func readStatusLine(conn net.Conn) (string, error) {
	var buf []byte
	tmp := make([]byte, 4096)
	for {
		if idx := bytes.Index(buf, []byte("\r\n\r\n")); idx >= 0 {
			line := string(buf[:idx])
			if nl := strings.IndexByte(line, '\n'); nl >= 0 {
				line = line[:nl]
			}
			return strings.TrimRight(line, "\r") + "\r\n", nil
		}
		if len(buf) > 65536 {
			return "", errors.New("connect-response-too-large")
		}
		n, err := conn.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
		}
		if err != nil {
			return "", err
		}
	}
}

func isTimeoutErr(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func finishConnErr(err error) string {
	if isTimeoutErr(err) {
		return "connect-timeout"
	}
	return "connect-error"
}

// tlsErrorReason：保留证书拒绝 vs 握手重置的分流（classifySpeedTestFailure 依赖 CERT_/UNABLE_TO_ 前缀）。
func tlsErrorReason(err error) string {
	var hostErr x509.HostnameError
	if errors.As(err, &hostErr) {
		return "tls-error:ERR_TLS_CERT_ALTNAME_INVALID"
	}
	var unknownAuthority x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthority) {
		return "tls-error:UNABLE_TO_VERIFY_LEAF_SIGNATURE"
	}
	var invalidErr x509.CertificateInvalidError
	if errors.As(err, &invalidErr) {
		if invalidErr.Reason == x509.Expired {
			return "tls-error:CERT_HAS_EXPIRED"
		}
		return "tls-error:CERT_INVALID"
	}
	if isTimeoutErr(err) {
		return "tls-error:TIMEOUT"
	}
	// 重置/版本错误等网络层 TLS 失败——不含证书标记，归入 network 类。
	msg := err.Error()
	if strings.Contains(msg, "reset") {
		return "tls-error:ECONNRESET"
	}
	return "tls-error:unknown"
}

func (t SpeedTestTarget) https() bool { return t.HTTPS }

// QueryDNSAOverTCP：经代理 CONNECT 223.5.5.5:53 的 DNS-over-TCP A 查询（endpoint 失败诊断）。
func (t *NetTransport) QueryDNSAOverTCP(ctx context.Context, proxyPort int, hostname string, timeout time.Duration) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	proxyAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(proxyPort))
	conn, err := t.dial(ctx, "tcp", proxyAddr)
	if err != nil {
		if isTimeoutErr(err) {
			return nil, errors.New("dns-probe-connect-timeout")
		}
		return nil, errors.New("dns-probe-connect-error")
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if _, err := conn.Write([]byte("CONNECT 223.5.5.5:53 HTTP/1.1\r\nHost: 223.5.5.5:53\r\n\r\n")); err != nil {
		return nil, errors.New("dns-probe-connect-error")
	}
	statusLine, err := readStatusLine(conn)
	if err != nil {
		if isTimeoutErr(err) {
			return nil, errors.New("dns-probe-connect-timeout")
		}
		return nil, errors.New("dns-probe-connect-error")
	}
	code := ParseHTTPStatusCode(statusLine)
	if code == nil {
		return nil, errors.New("dns-probe-connect-downgraded")
	}
	if *code != 200 {
		return nil, errors.New("dns-probe-connect-" + strconv.Itoa(*code))
	}
	if tc, ok := conn.(interface{ SetNoDelay(bool) error }); ok {
		_ = tc.SetNoDelay(true)
	}
	txid := uint16(time.Now().UnixNano() & 0xffff)
	frame, err := BuildDNSTCPQuery(hostname, 1, txid)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Write(frame); err != nil {
		return nil, errors.New("dns-probe-socket-error")
	}
	// TCP 帧：两字节长度前缀 + 报文。
	lenBuf := make([]byte, 2)
	if _, err := io.ReadFull(conn, lenBuf); err != nil {
		return nil, dnsProbeReadErr(err)
	}
	msgLen := int(lenBuf[0])<<8 | int(lenBuf[1])
	msg := make([]byte, msgLen)
	if _, err := io.ReadFull(conn, msg); err != nil {
		return nil, dnsProbeReadErr(err)
	}
	ips, err := ParseDNSAResponse(msg)
	if err != nil {
		return nil, err
	}
	return ips, nil
}

func dnsProbeReadErr(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("dns-probe-early-close")
	}
	if isTimeoutErr(err) {
		return errors.New("dns-probe-timeout")
	}
	return errors.New("dns-probe-socket-error")
}
