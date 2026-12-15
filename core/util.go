package core

import (
	"fmt"
	"regexp"
	"strings"
)

// ---- collections.ts：dedupe / dedupeTrim ----

func dedupe(items []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, it := range items {
		if !seen[it] {
			seen[it] = true
			out = append(out, it)
		}
	}
	return out
}

func dedupeTrim(list []string) []string {
	trimmed := []string{}
	for _, s := range list {
		t := strings.TrimSpace(s)
		if t != "" {
			trimmed = append(trimmed, t)
		}
	}
	return dedupe(trimmed)
}

// ---- ip.ts：isIpv4（严格每段 0-255） ----

var ipv4Re = regexp.MustCompile(`^(?:(?:25[0-5]|2[0-4]\d|1?\d?\d)\.){3}(?:25[0-5]|2[0-4]\d|1?\d?\d)$`)

func isIpv4(host string) bool { return ipv4Re.MatchString(host) }

// ---- dns.ts 的 IPv6/字面量判定 ----

// 仅当两端配对括号时脱（'[::1]' → '::1'）；单边畸形原样返回。
func stripBrackets(host string) string {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return host[1 : len(host)-1]
	}
	return host
}

func isIpv4Literal(host string) bool { return isIpv4(host) }

var ipv6HexRe = regexp.MustCompile(`^[0-9a-fA-F:]+$`)

// 粗判 IPv6 字面量：去括号后至少两个冒号；纯 hex+冒号，或 IPv4-mapped 末段点分。
func isIpv6Literal(host string) bool {
	h := stripBrackets(host)
	if strings.Count(h, ":") < 2 {
		return false
	}
	if ipv6HexRe.MatchString(h) {
		return true
	}
	lastColon := strings.LastIndex(h, ":")
	prefix := h[:lastColon+1]
	lastSeg := h[lastColon+1:]
	return ipv6HexRe.MatchString(prefix) && isIpv4(lastSeg)
}

func isIPLiteral(host string) bool { return isIpv4Literal(host) || isIpv6Literal(host) }

// ---- duration.ts：normalizeDuration ----

var bareNumberRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// 时长规整：纯数字（含数字字符串）→ 视为毫秒补 ms；已带单位透传；空/非法 → 缺省。
func normalizeDuration(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "", false
	case float64:
		// JSON 数字
		return fmt.Sprintf("%vms", x), true
	case int:
		return fmt.Sprintf("%dms", x), true
	case int64:
		return fmt.Sprintf("%dms", x), true
	case string:
		t := strings.TrimSpace(x)
		if t == "" {
			return "", false
		}
		if bareNumberRe.MatchString(t) {
			return t + "ms", true
		}
		return t, true
	}
	return "", false
}

// ---- ws-early-data.ts ----

const defaultEarlyDataHeader = "Sec-WebSocket-Protocol"

type wsEarlyData struct {
	path                string
	maxEarlyData        *int
	earlyDataHeaderName *string
}

// URLSearchParams 语义的保序 query 解析（Go url.Values.Encode 会按 key 排序，与之不等价）。
type queryParams struct {
	keys   []string
	values map[string][]string
}

func parseQueryPreserveOrder(q string) *queryParams {
	p := &queryParams{values: map[string][]string{}}
	if q == "" {
		return p
	}
	for _, pair := range strings.Split(q, "&") {
		if pair == "" {
			continue
		}
		k, v, hasEq := strings.Cut(pair, "=")
		if !hasEq {
			v = ""
		}
		k = urlQueryUnescape(k)
		v = urlQueryUnescape(v)
		if _, ok := p.values[k]; !ok {
			p.keys = append(p.keys, k)
		}
		p.values[k] = append(p.values[k], v)
	}
	return p
}

// URLSearchParams 的 percent-decode + '+'→space。
func urlQueryUnescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '+' {
			b.WriteByte(' ')
		} else if c == '%' && i+2 < len(s) {
			hi, lo := unhex(s[i+1]), unhex(s[i+2])
			if hi >= 0 && lo >= 0 {
				b.WriteByte(byte(hi<<4 | lo))
				i += 2
			} else {
				b.WriteByte(c)
			}
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func unhex(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func urlQueryEscape(s string) string {
	// URLSearchParams.toString() 编码口径：保留 unreserved + 少数字符，空格为 '+'。
	const safe = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.!~*'()"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if strings.IndexByte(safe, c) >= 0 {
			b.WriteByte(c)
		} else if c == ' ' {
			b.WriteByte('+')
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func (p *queryParams) get(key string) (string, bool) {
	vs, ok := p.values[key]
	if !ok || len(vs) == 0 {
		return "", false
	}
	return vs[0], true
}

func (p *queryParams) del(key string) {
	delete(p.values, key)
	keys := p.keys[:0]
	for _, k := range p.keys {
		if k != key {
			keys = append(keys, k)
		}
	}
	p.keys = keys
}

func (p *queryParams) encode() string {
	parts := []string{}
	for _, k := range p.keys {
		vs, ok := p.values[k]
		if !ok {
			continue
		}
		for _, v := range vs {
			parts = append(parts, urlQueryEscape(k)+"="+urlQueryEscape(v))
		}
	}
	return strings.Join(parts, "&")
}

// 解析 WS path 的早数据约定：无 ?ed= 或 ed 非正整数 → 原样返回。
func parseWsEarlyData(rawPath string) wsEarlyData {
	path := rawPath
	if path == "" {
		path = "/"
	}
	qIdx := strings.Index(path, "?")
	if qIdx < 0 {
		return wsEarlyData{path: path}
	}
	pathname := path[:qIdx]
	params := parseQueryPreserveOrder(path[qIdx+1:])
	edRaw, ok := params.get("ed")
	if !ok {
		return wsEarlyData{path: path}
	}
	ed := 0
	for _, c := range edRaw {
		if c < '0' || c > '9' {
			ed = -1
			break
		}
		ed = ed*10 + int(c-'0')
	}
	if edRaw == "" {
		ed = -1
	}
	if ed <= 0 {
		return wsEarlyData{path: path}
	}
	eh, ok := params.get("eh")
	if !ok || eh == "" {
		eh = defaultEarlyDataHeader
	}
	params.del("ed")
	params.del("eh")
	rest := params.encode()
	out := pathname
	if rest != "" {
		out = pathname + "?" + rest
	}
	return wsEarlyData{path: out, maxEarlyData: &ed, earlyDataHeaderName: &eh}
}

// ---- tls-spoof.ts ----

func isValidTLSSpoofMethod(m string) bool {
	switch m {
	case "wrong-ack", "wrong-md5", "wrong-timestamp":
		return true
	}
	return false
}

func isTLSSpoofSupportedArch(arch string) bool {
	if arch == "" {
		return false
	}
	a := strings.ToLower(arch)
	return a != "arm64" && a != "arm" && a != "aarch64"
}

func isTLSSpoofSupportedProtocol(protocol string) bool {
	p := strings.ToLower(protocol)
	return p != "hysteria2" && p != "tuic" && p != "naive"
}

// validateTlsSpoof 直译：方法/arch/诱饵非空/诱饵非 IP/协议/诱饵≠真 SNI/真 SNI 非 IP 七重门控。
func validateTLSSpoof(spoofSNI *string, method *string, arch string, protocol, serverSNI *string) bool {
	if method == nil || !isValidTLSSpoofMethod(*method) {
		return false
	}
	if !isTLSSpoofSupportedArch(arch) {
		return false
	}
	sni := ""
	if spoofSNI != nil {
		sni = strings.TrimSpace(*spoofSNI)
	}
	if sni == "" {
		return false
	}
	if isIPLiteral(sni) {
		return false
	}
	if protocol != nil && !isTLSSpoofSupportedProtocol(*protocol) {
		return false
	}
	if serverSNI != nil && sni == *serverSNI {
		return false
	}
	if serverSNI != nil && isIPLiteral(*serverSNI) {
		return false
	}
	return true
}
