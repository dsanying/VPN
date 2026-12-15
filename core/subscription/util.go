package subscription

import (
	"encoding/base64"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ---- portable-codec.ts ----

// normalizeSubscriptionInput：剥 UTF-8 BOM + CR/LF 折叠（与 TS normalizeSubscriptionInput 同语义）。
func normalizeSubscriptionInput(text string) string {
	text = strings.TrimPrefix(text, "\uFEFF")
	for strings.HasPrefix(text, "\uFEFF") {
		text = strings.TrimPrefix(text, "\uFEFF")
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return text
}

// decodeBase64Utf8：镜像 TS 的宽松解码——剥 '=' 后段、URL-safe 字符替换、丢弃非法字符、
// len%4==1 时去尾字符，余下按 base64 解码（容忍缺 padding），按 UTF-8 解码。
func decodeBase64Utf8(value string) (string, error) {
	if idx := strings.IndexByte(value, '='); idx >= 0 {
		value = value[:idx]
	}
	value = strings.ReplaceAll(value, "-", "+")
	value = strings.ReplaceAll(value, "_", "/")
	var b strings.Builder
	for _, r := range value {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '+' || r == '/' {
			b.WriteRune(r)
		}
	}
	normalized := b.String()
	usable := normalized
	if len(normalized)%4 == 1 {
		usable = normalized[:len(normalized)-1]
	}
	// atob 对 len%4∈{2,3} 容忍缺 padding；%4==0 正常。Go RawStdEncoding 同此容忍。
	var data []byte
	var err error
	if len(usable)%4 == 0 {
		data, err = base64.StdEncoding.DecodeString(padBase64(usable))
	} else {
		data, err = base64.RawStdEncoding.DecodeString(usable)
	}
	if err != nil {
		// atob 对无效输入 throw；但本函数前置清洗已几乎不会失败
		return "", fmt.Errorf("invalid base64")
	}
	// TextDecoder(utf-8) 对无效字节替换为 U+FFFD，不 throw
	return string(data), nil
}

func padBase64(s string) string {
	for len(s)%4 != 0 {
		s += "="
	}
	return s
}

// isIpv6Literal：URL 的 IPv6 语法（无括号、无 scope 非法字符）。
func isIpv6Literal(value string) bool {
	if !strings.Contains(value, ":") || strings.ContainsAny(value, "[]") {
		return false
	}
	if strings.Count(value, "%") > 1 {
		return false
	}
	address := value
	if idx := strings.IndexByte(value, '%'); idx >= 0 {
		address = value[:idx]
		zone := value[idx+1:]
		if matched, _ := regexp.MatchString(`^[0-9A-Za-z.:-]+$`, zone); !matched {
			return false
		}
	}
	return validIPv6(address)
}

// validIPv6：宽松 IPv6 文本校验（覆盖压缩形态），对齐 WHATWG URL IPv6 parser 的接受面。
func validIPv6(s string) bool {
	if s == "" {
		return false
	}
	// ipv4-in-ipv6 尾部允许
	if strings.Count(s, "::") > 1 {
		return false
	}
	// 借 netip 做主判定，但 netip 不接受前导 '::' 的部分手写形态差异小，直接用
	return parseIPv6Loose(s)
}

func parseIPv6Loose(s string) bool {
	// 手工解析：最多一个 "::"，每段 1-4 hex，尾段可嵌 IPv4
	if strings.Contains(s, "::") {
		halves := strings.SplitN(s, "::", 2)
		left, right := halves[0], halves[1]
		n := 0
		if left != "" {
			n += countIPv6Groups(left)
			if n < 0 {
				return false
			}
		}
		if right != "" {
			r := countIPv6Groups(right)
			if r < 0 {
				return false
			}
			n += r
		}
		return n < 8
	}
	return countIPv6Groups(s) == 8
}

func countIPv6Groups(s string) int {
	groups := strings.Split(s, ":")
	count := 0
	for i, g := range groups {
		if g == "" {
			return -1
		}
		if strings.Contains(g, ".") {
			// 必须是最后一段，合法 IPv4，算 2 组
			if i != len(groups)-1 || !validIPv4(g) {
				return -1
			}
			count += 2
			continue
		}
		if len(g) > 4 {
			return -1
		}
		for _, c := range g {
			if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
				return -1
			}
		}
		count++
	}
	return count
}

func validIPv4(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return false
	}
	for _, p := range parts {
		if p == "" || len(p) > 3 {
			return false
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				return false
			}
		}
		n, _ := strconv.Atoi(p)
		if n > 255 {
			return false
		}
	}
	return true
}

// ---- duration.ts ----

var pureNumberRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// normalizeDuration：纯数字（number 或数字字符串）→ 毫秒补 ms；已带单位透传；其它 nil。
func normalizeDuration(v any) *string {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil
		}
		return new(formatJSNumber(x) + "ms")
	case int:
		return new(strconv.Itoa(x) + "ms")
	case string:
		t := strings.TrimSpace(x)
		if t == "" {
			return nil
		}
		if pureNumberRe.MatchString(t) {
			return new(t + "ms")
		}
		return new(t)
	}
	return nil
}

// formatJSNumber：JS String(number) 的最简形态（够用面：整数无小数点）。
func formatJSNumber(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// ---- collections.ts ----

func dedupeTrim(list []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range list {
		t := strings.TrimSpace(s)
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// ---- clash 解析的标量规整（str/num/bool） ----

func asStr(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	switch x := v.(type) {
	case string:
		return x, true
	case float64:
		return formatJSNumber(x), true
	case bool:
		if x {
			return "true", true
		}
		return "false", true
	}
	return "", false
}

func asNum(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case string:
		if strings.TrimSpace(x) != "" {
			if n, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

func asBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		if x == "true" || x == "1" {
			return true, true
		}
		if x == "false" || x == "0" {
			return false, true
		}
	case float64:
		if x == 1 {
			return true, true
		}
		if x == 0 {
			return false, true
		}
	}
	return false, false
}

// jsString：fmt 风格的 any → string（仅用于错误消息，非语义面）
func utf8Valid(s string) bool { return utf8.ValidString(s) }
