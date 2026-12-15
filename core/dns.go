package core

import (
	"net/url"
	"strconv"
	"strings"
)

// 默认 DNS 端点（dns.ts DEFAULT_DNS_ENDPOINTS）。
const (
	defaultDNSDirect = "https://doh.pub/dns-query"
	defaultDNSProxy  = "https://dns.google/dns-query"
)

type parsedDNSServer struct {
	typ      string // https | tls | udp
	server   string
	port     int
	path     string // 仅 https，默认 /dns-query
	isDomain bool
}

// WHATWG URL 的 special scheme 默认端口：显式写默认端口时 URL.port 归一为空串。
var specialSchemeDefaultPorts = map[string]int{
	"http": 80, "https": 443, "ws": 80, "wss": 443, "ftp": 21,
}

// parseDnsServerSpec 直译 dns.ts：支持 https:// tls:// udp:// 与裸 IP 字面量；裸域名/非法 → nil。
func parseDNSServerSpec(spec string) *parsedDNSServer {
	if spec == "" {
		return nil
	}
	s := strings.TrimSpace(spec)
	if s == "" {
		return nil
	}

	fromURL := func(typ string, defaultPort int, withPath bool) *parsedDNSServer {
		u, err := url.Parse(s)
		if err != nil {
			return nil
		}
		host := stripBrackets(u.Hostname())
		if host == "" {
			return nil
		}
		port := defaultPort
		if ps := u.Port(); ps != "" {
			p, err := strconv.Atoi(ps)
			if err != nil || p < 1 || p > 65535 {
				return nil
			}
			// special scheme（https）显式默认端口被 URL 归一为空 → 仍回落 defaultPort，语义一致；
			// 非 special scheme（tls/udp）无默认端口概念，显式值原样保留。
			if dp, special := specialSchemeDefaultPorts[u.Scheme]; special && p == dp {
				port = defaultPort
			} else {
				port = p
			}
		}
		out := &parsedDNSServer{typ: typ, server: host, port: port, isDomain: !isIPLiteral(host)}
		if withPath {
			if u.EscapedPath() != "" && u.Path != "/" && u.Path != "" {
				out.path = u.Path
			} else {
				out.path = "/dns-query"
			}
		}
		return out
	}

	if strings.HasPrefix(s, "https://") {
		return fromURL("https", 443, true)
	}
	if strings.HasPrefix(s, "tls://") {
		return fromURL("tls", 853, false)
	}
	if strings.HasPrefix(s, "udp://") {
		return fromURL("udp", 53, false)
	}

	// 裸 IP 字面量（无 scheme、无端口）→ UDP:53；去 IPv6 方括号
	if isIpv4Literal(s) || isIpv6Literal(s) {
		return &parsedDNSServer{typ: "udp", server: stripBrackets(s), port: 53, isDomain: false}
	}
	return nil
}
