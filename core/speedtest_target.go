package core

// speedtest_target.go — shared/speed-test.ts 的测速目标解析与状态判定移植（纯函数，无网络/FS）。
//
// 语义契约见 poc/golden-speedtest/target-parse.json 等语料；URL 解析复刻 WHATWG URL 在
// http(s) 下的可观测行为（scheme/host 小写化、默认端口省略、前导零端口归一、IPv6 括号、
// userinfo 拒绝、fragment 丢弃、path/query 原样保留）。

import (
	"strings"
)

const DefaultSpeedTestURL = "https://www.gstatic.com/generate_204"
const FallbackSpeedTestURL = "https://cp.cloudflare.com/generate_204"

type SpeedTestTarget struct {
	HTTPS       bool   `json:"https"`
	Host        string `json:"host"` // 不含端口
	Port        int    `json:"port"`
	Path        string `json:"path"` // 含前导 / 与 query
	HostHeader  string `json:"hostHeader"`
	AbsoluteURI string `json:"absoluteUri"`
}

// describeTarget：measureWithFallback 记录用（`http(s)://hostHeader/path`）。
func describeTarget(t SpeedTestTarget) string {
	scheme := "http"
	if t.HTTPS {
		scheme = "https"
	}
	return scheme + "://" + t.HostHeader + t.Path
}

// isWhatwgURLSpace：WHATWG 前后导 trim 的 ASCII 空白（JS String.prototype.trim 更宽，
// 但测速 URL 场景非 ASCII 空白不构成合法输入差异——URL 解析亦拒绝）。C0 控制已在前置检查拒绝。
func isWhatwgSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

// percentEncodeSet：path/query 的 WHATWG percent-encode 子集——C0 控制、space、">=0x7f 的非 ASCII
// 字节与 '"'<>'`{}' 等。'%' 本身不编码（WHATWG 不重编码合法百分号序列）。'#'/'?' 在进入
// path/query 前已是分隔符，不会出现于成分内。
func percentEncodeByte(b byte, inQuery bool) bool {
	if b < 0x20 || b >= 0x7f {
		return true
	}
	switch b {
	case '"', '<', '>', '`':
		return true
	case '{', '}', '^':
		return !inQuery // path 额外集合（^ 在 path encode set）
	}
	return false
}

func encodeComponent(s string, inQuery bool) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		b := s[i]
		if percentEncodeByte(b, inQuery) {
			const hexdigits = "0123456789ABCDEF"
			out.WriteByte('%')
			out.WriteByte(hexdigits[b>>4])
			out.WriteByte(hexdigits[b&0xf])
		} else {
			out.WriteByte(b)
		}
	}
	return out.String()
}

// parseWhatwgHTTPURL：http(s) 专用的 WHATWG URL 解析子集。返回值：

type whatwgURL struct {
	protocol string // "http:" | "https:"
	username string
	password string
	hostname string // 小写；IPv6 不带括号（WHATWG hostname 带括号，此处已按调用方需求剥除——见下）
	hostBrk  string // 原始 hostname 形态（含 IPv6 括号）
	port     string // 显式非默认端口（已归一化前导零）；默认/缺失 → ""
	pathname string
	search   string
	ok       bool
}

func parseWhatwgHTTPURL(raw string) whatwgURL {
	var u whatwgURL
	// 1. trim（WHATWG 在前导/后导引号空白剥离）
	s := strings.Trim(raw, " \t\n\r\f")
	// fragment 在解析期剥离：首个 '#' 起全部丢弃
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	// 2. scheme
	colon := strings.IndexByte(s, ':')
	if colon <= 0 {
		return u
	}
	scheme := s[:colon]
	for i := 0; i < len(scheme); i++ {
		c := scheme[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if i == 0 && !isAlpha {
			return u
		}
		if !isAlpha && !(c >= '0' && c <= '9') && c != '+' && c != '-' && c != '.' {
			return u
		}
	}
	scheme = strings.ToLower(scheme)
	if scheme != "http" && scheme != "https" {
		return u
	}
	u.protocol = scheme + ":"
	rest := s[colon+1:]
	// 3. authority（special scheme 必须以 // 引 authority；否则 host 空 → 调用方判 null）
	if !strings.HasPrefix(rest, "//") {
		// http:example.com 之类——host 为空，交由调用方判 null（u.ok 仍为 true 无妨，hostname 空）
		u.pathname = encodeComponent(rest, false)
		u.ok = true
		return u
	}
	rest = rest[2:]
	authEnd := len(rest)
	for i := 0; i < len(rest); i++ {
		if rest[i] == '/' || rest[i] == '?' {
			authEnd = i
			break
		}
	}
	authority := rest[:authEnd]
	tail := rest[authEnd:]
	// 4. userinfo（最后一个 @ 之前）
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		userinfo := authority[:at]
		authority = authority[at+1:]
		if colonIdx := strings.IndexByte(userinfo, ':'); colonIdx >= 0 {
			u.username = userinfo[:colonIdx]
			u.password = userinfo[colonIdx+1:]
		} else {
			u.username = userinfo
		}
	}
	// 5. host/port
	var hostport = authority
	var host, port string
	hasPort := false
	if strings.HasPrefix(hostport, "[") {
		close := strings.IndexByte(hostport, ']')
		if close < 0 {
			return u
		}
		host = hostport[:close+1] // 含括号
		if len(hostport) > close+1 {
			if hostport[close+1] != ':' {
				return u
			}
			port = hostport[close+2:]
			hasPort = true
		}
	} else {
		if idx := strings.LastIndexByte(hostport, ':'); idx >= 0 {
			host = hostport[:idx]
			port = hostport[idx+1:]
			hasPort = true
		} else {
			host = hostport
		}
	}
	if hasPort {
		if port != "" {
			for i := 0; i < len(port); i++ {
				if port[i] < '0' || port[i] > '9' {
					return u
				}
			}
			// 前导零归一化 + >65535 → 解析失败
			n := 0
			for i := 0; i < len(port); i++ {
				n = n*10 + int(port[i]-'0')
				if n > 65535 {
					return u
				}
			}
			port = itoa(n)
		}
	}
	// 6. host 处理：小写化；IPv6 保留压缩形态输入（语料只含已压缩形态；非压缩形态按原样小写透传，
	//   与 WHATWG 的零压缩序列化差异不影响 host 既不含大写亦不改变语料结论）。
	hostLower := strings.ToLower(host)
	u.hostBrk = hostLower
	if strings.HasPrefix(hostLower, "[") && strings.HasSuffix(hostLower, "]") {
		u.hostname = hostLower[1 : len(hostLower)-1]
	} else {
		u.hostname = hostLower
	}
	// 默认端口省略（WHATWG：显式默认端口 → port 序列化为空）
	defaultPort := "80"
	if scheme == "https" {
		defaultPort = "443"
	}
	if port == defaultPort {
		port = ""
	}
	u.port = port
	// 7. path/query
	if tail == "" {
		u.pathname = "/"
	} else if tail[0] == '?' {
		u.pathname = "/"
		u.search = encodeComponent(tail[1:], true)
		if u.search != "" {
			u.search = "?" + u.search
		}
	} else {
		pathPart := tail
		if qi := strings.IndexByte(tail, '?'); qi >= 0 {
			pathPart = tail[:qi]
			u.search = encodeComponent(tail[qi+1:], true)
			if u.search != "" {
				u.search = "?" + u.search
			}
		}
		u.pathname = encodeComponent(pathPart, false)
	}
	u.ok = true
	return u
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// ParseSpeedTestURL：TS parseSpeedTestUrl 移植。非法/非 http(s)/无 host/userinfo/非法端口 → nil。
func ParseSpeedTestURL(raw string) *SpeedTestTarget {
	if raw == "" {
		return nil
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 32 || raw[i] == 127 {
			return nil
		}
	}
	u := parseWhatwgHTTPURL(raw)
	if !u.ok {
		return nil
	}
	if u.hostname == "" || u.username != "" || u.password != "" {
		return nil
	}
	https := u.protocol == "https:"
	defaultPort := 80
	if https {
		defaultPort = 443
	}
	port := defaultPort
	if u.port != "" {
		p := 0
		for i := 0; i < len(u.port); i++ {
			p = p*10 + int(u.port[i]-'0')
		}
		port = p
	}
	if port <= 0 || port > 65535 {
		return nil
	}
	host := u.hostname
	authorityHost := host
	if strings.Contains(host, ":") {
		authorityHost = "[" + host + "]"
	}
	path := u.pathname + u.search
	hostHeader := authorityHost
	if port != defaultPort {
		hostHeader = authorityHost + ":" + itoa(port)
	}
	return &SpeedTestTarget{
		HTTPS:       https,
		Host:        host,
		Port:        port,
		Path:        path,
		HostHeader:  hostHeader,
		AbsoluteURI: "http://" + hostHeader + path,
	}
}

var defaultSpeedTestTarget = ParseSpeedTestURL(DefaultSpeedTestURL)

// ResolveSpeedTestTarget：非法/空回落默认。
func ResolveSpeedTestTarget(raw string) SpeedTestTarget {
	if t := ParseSpeedTestURL(raw); t != nil {
		return *t
	}
	return *defaultSpeedTestTarget
}

// ParseHTTPStatusCode：/^HTTP\/\d(?:\.\d)?\s+(\d{3})\b/i，码界 [100,599]。
func ParseHTTPStatusCode(responseHead string) *int {
	if responseHead == "" {
		return nil
	}
	i := 0
	if len(responseHead) < 5 || !strings.EqualFold(responseHead[:5], "http/") {
		return nil
	}
	i = 5
	if i >= len(responseHead) || responseHead[i] < '0' || responseHead[i] > '9' {
		return nil
	}
	i++
	// 可选小版本 .x（单 digit）
	if i+1 < len(responseHead) && responseHead[i] == '.' && responseHead[i+1] >= '0' && responseHead[i+1] <= '9' {
		i += 2
	}
	// \s+ ：JS \s 含 \t\n\v\f\r 空格及 Unicode 空白；HTTP 状态行仅 ASCII 相关
	if i >= len(responseHead) || !isJSWhitespace(responseHead[i]) {
		return nil
	}
	for i < len(responseHead) && isJSWhitespace(responseHead[i]) {
		i++
	}
	if i+3 > len(responseHead) {
		return nil
	}
	for j := 0; j < 3; j++ {
		if responseHead[i+j] < '0' || responseHead[i+j] > '9' {
			return nil
		}
	}
	// \b 词界：三位数字后若紧跟 digit/letter/_ 则不匹配
	if i+3 < len(responseHead) {
		c := responseHead[i+3]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' {
			return nil
		}
	}
	code := int(responseHead[i]-'0')*100 + int(responseHead[i+1]-'0')*10 + int(responseHead[i+2]-'0')
	if code < 100 || code > 599 {
		return nil
	}
	return &code
}

func isJSWhitespace(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\v', '\f', '\r', 0xa0:
		return true
	}
	return false
}

// IsAcceptableSpeedTestStatus：仅 2xx 判成功。
func IsAcceptableSpeedTestStatus(code int) bool {
	return code >= 200 && code <= 299
}

// SpeedTestConcurrency：主核/临时核/入口统一并发上限。
const SpeedTestConcurrency = 16
const ProbePoolSize = SpeedTestConcurrency

// ClassifySpeedTestFailure：tls 证书拒绝 vs 重置分流；两腿混合 → network。
func ClassifySpeedTestFailure(reason string) string {
	classify := func(leg string) string {
		if strings.HasPrefix(leg, "http-") {
			rest := leg[len("http-"):]
			if len(rest) > 0 && rest[0] >= '0' && rest[0] <= '9' {
				allDigits := true
				for i := 0; i < len(rest); i++ {
					if rest[i] < '0' || rest[i] > '9' {
						allDigits = false
						break
					}
				}
				if allDigits {
					return "http"
				}
			}
		}
		for _, marker := range []string{
			"CERT_", "ERR_TLS_CERT", "DEPTH_ZERO_SELF_SIGNED_CERT", "SELF_SIGNED_CERT",
			"UNABLE_TO_VERIFY", "UNABLE_TO_GET_ISSUER_CERT",
		} {
			if strings.HasPrefix(leg, "tls-error:") && strings.Contains(leg[len("tls-error:"):], marker) {
				return "certificate"
			}
		}
		if strings.Contains(leg, "timeout") || leg == "" {
			return "timeout"
		}
		return "network"
	}
	legs := strings.Split(reason, "; fallback:")
	kinds := make([]string, len(legs))
	for i, leg := range legs {
		kinds[i] = classify(leg)
	}
	for _, k := range kinds {
		if k != kinds[0] {
			return "network"
		}
	}
	return kinds[0]
}
