package business

import (
	"net/url"
	"regexp"
	"strings"
)

// ---- log-redact.ts 移植：存储/IPC 展示/诊断导出共用的最后防线 ----

// 节点分享链接 scheme 面（protocol-url-schemes.ts SUPPORTED_URL_SCHEMES，排除 http/https）。
var linkSchemes = []string{
	"vless", "vmess", "trojan", "hysteria2", "hy2", "hysteria", "wireguard", "wg",
	"ss", "ssr", "anytls", "snell", "tuic", "naive", "http2", `naive\+https`,
	"socks5", "socks", "s5",
}

var (
	redactHomePosixRe = regexp.MustCompile(`(?:/Users/|/home/)[^/\s]+`)
	redactHomeWinRe   = regexp.MustCompile(`(?i)[A-Z]:\\Users\\[^\\\s]+`)
	redactPrivKeyRe   = regexp.MustCompile(`-----BEGIN [^-]*(?:PRIVATE KEY|PRIVATE)-----[\s\S]*?-----END [^-]+-----`)
	redactLinkRe      = regexp.MustCompile(`(?i)\b(?:` + strings.Join(linkSchemes, "|") + `)://[^\s<>"']+`)
	redactHTTPURLRe   = regexp.MustCompile(`(?i)https?://[^\s<>"'）)]+`)
	redactUUIDRe      = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	redactAuthRe      = regexp.MustCompile(`(?i)\b(authorization\s*[:=]\s*)(?:Bearer|Basic)\s+[^\s,;]+`)
	redactCookieRe    = regexp.MustCompile(`(?i)\b(cookie|set-cookie)\s*:\s*[^\r\n]+`)
	redactSecretKVRe  = regexp.MustCompile(`(?i)(["']?(?:(?:privacy|obfs|tls[_-]?)?password|passwd|username|otp|passcode|verification[_-]?code|samlresponse|prelogin[_-]?cookie|portal[_-]?userauthcookie|uuid|private[_-]?key(?:passphrase)?|preshared[_-]?key|psk|(?:clashApi)?secret|(?:access[_-]?|refresh[_-]?)?token|auth[_-]?key|auth[_-]?str|license|api[_-]?key)["']?\s*[:=]\s*)("(?:\\.|[^"\\])*"|'[^']*'|[^\s,;}&"']+)`)
)

// formEncode：WHATWG application/x-www-form-urlencoded 序列化的近似
// （alnum + *-._ 直通，其余 %XX 大写）——URLSearchParams 序列化语义。
func formEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '*' || c == '-' || c == '.' || c == '_' {
			b.WriteByte(c)
		} else {
			const hex = "0123456789ABCDEF"
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0xf])
		}
	}
	return b.String()
}

// redactOneURL：保留 scheme/host，路径/凭据/查询/锚点打码。
// 编码与 WHATWG URL 序列化对齐：`<`/`>` 在 path/query/fragment/userinfo 均 %XX。
func redactOneURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "<redacted-url>"
	}
	var b strings.Builder
	b.WriteString(strings.ToLower(u.Scheme))
	b.WriteString("://")
	if u.User != nil {
		b.WriteString(formEncode("<redacted>"))
		b.WriteByte('@')
	}
	b.WriteString(u.Host)
	if u.Path != "" && u.Path != "/" {
		b.WriteString("/%3Credacted-path%3E")
	} else if u.Path == "/" {
		b.WriteString("/")
	}
	if u.RawQuery != "" {
		// 逐键打码（保键名与重复键结构，与 TS searchParams.set 首键语义近似：键去重）。
		seen := map[string]bool{}
		pairs := []string{}
		for _, pair := range strings.Split(u.RawQuery, "&") {
			key := pair
			if at := strings.IndexByte(pair, '='); at >= 0 {
				key = pair[:at]
			}
			decoded, err := url.QueryUnescape(key)
			if err != nil {
				decoded = key
			}
			if seen[decoded] {
				continue
			}
			seen[decoded] = true
			pairs = append(pairs, formEncode(decoded)+"=%3Credacted%3E")
		}
		b.WriteByte('?')
		b.WriteString(strings.Join(pairs, "&"))
	}
	if u.Fragment != "" {
		b.WriteString("#%3Credacted%3E")
	}
	return b.String()
}

// RedactLogText：文本脱敏——绝不把真实凭据插值进输出。
func RedactLogText(text string) string {
	text = redactHomePosixRe.ReplaceAllString(text, "<home>")
	text = redactHomeWinRe.ReplaceAllString(text, "<home>")
	text = redactPrivKeyRe.ReplaceAllString(text, "<redacted-private-key>")
	text = redactLinkRe.ReplaceAllString(text, "<redacted-link>")
	text = redactHTTPURLRe.ReplaceAllStringFunc(text, redactOneURL)
	text = redactUUIDRe.ReplaceAllString(text, "<redacted-uuid>")
	text = redactAuthRe.ReplaceAllString(text, "$1<redacted>")
	text = redactCookieRe.ReplaceAllString(text, "$1: <redacted>")
	text = redactSecretKVRe.ReplaceAllString(text, "$1<redacted>")
	return text
}

// RedactLogValue：保结构 JSON 的逐字符串叶脱敏。
func RedactLogValue(value any, depth int) any {
	if depth > 30 {
		return "<diagnostic-depth-limit>"
	}
	switch v := value.(type) {
	case string:
		return RedactLogText(v)
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = RedactLogValue(child, depth+1)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, child := range v {
			out[key] = RedactLogValue(child, depth+1)
		}
		return out
	default:
		return value
	}
}
