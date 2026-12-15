package subscription

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// jsURL 是 WHATWG URL 的够包子集，覆盖订阅解析链消费的切面：
// protocol / username / password（均保 percent-encoded 原形）/ hostname（非特殊 scheme 为
// opaque host 不大小写折叠；特殊 scheme domain 折叠小写；IPv6 带括号）/ port（去前导零的数字串或空）
// / pathname / search / hash。解析失败即 "Invalid URL"（与 Node 同文）。
type jsURL struct {
	protocol string // 含尾冒号，如 "vless:"
	username string
	password string
	hasPass  bool   // userinfo 里出现过 ':'
	hostname string // ipv6 含括号
	hostSet  bool
	port     string
	pathname string
	search   string // 含前导 '?'
	hash     string // 含前导 '#'
	special  bool
}

var specialSchemes = map[string]int{
	"http": 80, "https": 443, "ws": 80, "wss": 443, "ftp": 21, "file": 0,
}

var errInvalidURL = errors.New("Invalid URL")

func isValidScheme(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range s {
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if i > 0 {
			ok = ok || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.'
		}
		if !ok {
			return false
		}
	}
	return (s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')
}

// parseJSURL：镜像 Node 的 new URL() 于分享链接形态（恒带 scheme://）的接受面。
func parseJSURL(raw string) (*jsURL, error) {
	// WHATWG 前置：剥首尾 C0 控制符/空白，去内嵌 TAB/LF/CR
	raw = strings.TrimLeft(raw, " \t\n\r")
	raw = strings.TrimRight(raw, " \t\n\r")
	raw = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(raw)
	if raw == "" {
		return nil, errInvalidURL
	}
	colon := strings.IndexByte(raw, ':')
	if colon <= 0 || !isValidScheme(raw[:colon]) {
		return nil, errInvalidURL
	}
	u := &jsURL{}
	scheme := strings.ToLower(raw[:colon])
	u.protocol = scheme + ":"
	_, u.special = specialSchemes[scheme]
	rest := raw[colon+1:]

	var afterAuthority string
	if strings.HasPrefix(rest, "//") {
		authority := rest[2:]
		end := strings.IndexAny(authority, "/?#")
		if end >= 0 {
			afterAuthority = authority[end:]
			authority = authority[:end]
		} else {
			afterAuthority = ""
		}
		// userinfo：最后一个 '@' 分隔；之前的 '@' 百分号编码进 userinfo
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			userinfo := authority[:at]
			authority = authority[at+1:]
			if ci := strings.IndexByte(userinfo, ':'); ci >= 0 {
				u.username = encodeUserinfoPart(userinfo[:ci])
				u.password = encodeUserinfoPart(userinfo[ci+1:])
				u.hasPass = true
			} else {
				u.username = encodeUserinfoPart(userinfo)
			}
		}
		// host[:port]
		hostport := authority
		var hostPart, portPart string
		hasPort := false
		if strings.HasPrefix(hostport, "[") {
			closeIdx := strings.IndexByte(hostport, ']')
			if closeIdx < 0 {
				return nil, errInvalidURL
			}
			inner := hostport[1:closeIdx]
			if !validIPv6(inner) {
				return nil, errInvalidURL
			}
			hostPart = "[" + strings.ToLower(inner) + "]"
			rest2 := hostport[closeIdx+1:]
			if rest2 != "" {
				if !strings.HasPrefix(rest2, ":") {
					return nil, errInvalidURL
				}
				portPart = rest2[1:]
				hasPort = true
			}
		} else {
			if idx := strings.LastIndexByte(hostport, ':'); idx >= 0 {
				hostPart = hostport[:idx]
				portPart = hostport[idx+1:]
				hasPort = true
			} else {
				hostPart = hostport
			}
		}
		if hostPart == "" {
			// 非 file 特殊 scheme 与一般 scheme 在 authority 形态下空 host 非法
			return nil, errInvalidURL
		}
		if strings.HasPrefix(hostPart, "[") {
			u.hostname = hostPart
		} else {
			h, err := parseHost(hostPart, u.special)
			if err != nil {
				return nil, err
			}
			u.hostname = h
		}
		u.hostSet = true
		if hasPort && portPart != "" {
			for _, c := range portPart {
				if c < '0' || c > '9' {
					return nil, errInvalidURL
				}
			}
			// 去前导零
			trimmed := strings.TrimLeft(portPart, "0")
			if trimmed == "" {
				trimmed = "0"
			}
			// 数值校验 ≤65535
			n := 0
			for _, c := range trimmed {
				n = n*10 + int(c-'0')
				if n > 65535 {
					return nil, errInvalidURL
				}
			}
			if def, ok := specialSchemes[scheme]; ok && u.special && n == def {
				// 特殊 scheme 默认端口剥除
			} else {
				u.port = trimmed
			}
		}
	} else {
		afterAuthority = rest
	}

	// path/query/fragment
	part := afterAuthority
	if hi := strings.IndexByte(part, '#'); hi >= 0 {
		u.hash = part[hi:]
		part = part[:hi]
	}
	if qi := strings.IndexByte(part, '?'); qi >= 0 {
		u.search = part[qi:]
		part = part[:qi]
	}
	u.pathname = part
	return u, nil
}

// parseHost：opaque host（非特殊 scheme）保大小写、禁 host 码点；
// 特殊 scheme domain 折叠小写。百分号编码字节原样保留（不解码）。
func parseHost(h string, special bool) (string, error) {
	if strings.ContainsAny(h, " \t\n\r#/:<>?@[\\]^|") {
		return "", errInvalidURL
	}
	// 非法 '%'（不跟两位 hex）→ invalid（WHATWG opaque host 不允许裸 %）
	for i := 0; i < len(h); i++ {
		if h[i] == '%' {
			if i+2 >= len(h) || !isHex(h[i+1]) || !isHex(h[i+2]) {
				return "", errInvalidURL
			}
			i += 2
		}
	}
	if special {
		return strings.ToLower(h), nil
	}
	return h, nil
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// encodeUserinfoPart：userinfo 中裸 '@' 编码为 %40（其余字节按原样，
// 分享链里的 userinfo 已是编码形态，我们只补 '@' 这一处差异）。
func encodeUserinfoPart(s string) string {
	return strings.ReplaceAll(s, "@", "%40")
}

// decodeURIComponentJS：镜像 JS decodeURIComponent——非法 % 序列或非法 UTF-8 throw URIError("URI malformed")。
func decodeURIComponentJS(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' {
			if i+2 >= len(s) || !isHex(s[i+1]) || !isHex(s[i+2]) {
				return "", errors.New("URI malformed")
			}
			// 收集连续百分号序列按 UTF-8 解码
			j := i
			var bytes []byte
			for j+2 < len(s)+1 && j < len(s) && s[j] == '%' {
				if j+2 >= len(s) || !isHex(s[j+1]) || !isHex(s[j+2]) {
					return "", errors.New("URI malformed")
				}
				hi := hexVal(s[j+1])
				lo := hexVal(s[j+2])
				bytes = append(bytes, byte(hi*16+lo))
				j += 3
			}
			if !utf8.Valid(bytes) {
				return "", errors.New("URI malformed")
			}
			b.Write(bytes)
			i = j - 1
		} else {
			b.WriteByte(s[i])
		}
	}
	return b.String(), nil
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	default:
		return int(c-'A') + 10
	}
}

// queryParams：URLSearchParams 的 get 语义——'+'→空格、宽松百分号解码（非法序列原样保留）、首值命中。
type queryParams struct {
	keys   []string
	values []string
}

func parseQueryParams(search string) *queryParams {
	q := &queryParams{}
	s := strings.TrimPrefix(search, "?")
	if s == "" {
		return q
	}
	for _, pair := range strings.Split(s, "&") {
		if pair == "" {
			continue
		}
		var k, v string
		if eq := strings.IndexByte(pair, '='); eq >= 0 {
			k, v = pair[:eq], pair[eq+1:]
		} else {
			k = pair
		}
		q.keys = append(q.keys, formDecode(k))
		q.values = append(q.values, formDecode(v))
	}
	return q
}

func (q *queryParams) get(key string) (string, bool) {
	for i, k := range q.keys {
		if k == key {
			return q.values[i], true
		}
	}
	return "", false
}

// formDecode：application/x-www-form-urlencoded 解码——'+'→空格；
// 非法 % 序列与非法 UTF-8 不 throw（替换字符），与 URLSearchParams 一致。
func formDecode(s string) string {
	if !strings.ContainsAny(s, "%+") {
		return s
	}
	var b []byte
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '+':
			b = append(b, ' ')
		case '%':
			if i+2 < len(s)+1 && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
				b = append(b, byte(hexVal(s[i+1])*16+hexVal(s[i+2])))
				i += 2
			} else {
				b = append(b, '%')
			}
		default:
			b = append(b, s[i])
		}
	}
	// 非法 UTF-8 字节替换为 U+FFFD（TextDecoder 语义）
	return strings.ToValidUTF8(string(b), "�")
}
