package core

// speedtest_node.go — isSpeedTestable（endpoint-routes.ts）+ measurementFingerprint
// （NodeMeasurementStore.ts / measurement-identity.ts）+ isSubscriptionNotice 移植。
// 语义契约：poc/golden-speedtest/testable.json / fingerprint.json。

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"
)

// ---- subscription-notice.ts ----

var noticePrefixes = []string{
	"剩余流量", "剩餘流量", "已用流量", "已使用流量", "总流量", "總流量", "流量总额",
	"账户余额", "帳戶餘額", "余额", "餘額",
	"remaining traffic", "traffic remaining", "used traffic", "total traffic", "balance",
	"expires", "expire", "expiry",
	"套餐到期", "订阅到期", "訂閱到期", "到期时间", "到期時間",
}

func isSubscriptionNotice(name string) bool {
	if name == "" {
		return false
	}
	text := strings.TrimSpace(name)
	lower := lowerASCII(text)
	for _, prefix := range noticePrefixes {
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		rest := lower[len(prefix):]
		rest = strings.TrimLeft(rest, " \t\n\v\f\r ")
		if strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, "：") {
			return true
		}
	}
	// /^过滤掉\s*\d+\s*条线路$/
	if strings.HasPrefix(text, "过滤掉") && strings.HasSuffix(text, "条线路") {
		mid := strings.TrimSuffix(strings.TrimPrefix(text, "过滤掉"), "条线路")
		mid = strings.TrimSpace(mid)
		if mid != "" && isAllDigits(mid) {
			return true
		}
	}
	// /^[↓]+必看[↓]+$/
	if strings.Contains(text, "必看") {
		parts := strings.SplitN(text, "必看", 2)
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" &&
			isAllArrows(parts[0]) && isAllArrows(parts[1]) {
			return true
		}
	}
	return false
}

func isAllArrows(s string) bool {
	for _, r := range s {
		if r != '↓' {
			return false
		}
	}
	return s != ""
}

// ---- endpoint-routes.ts：isSpeedTestable（path-aware，§16.1） ----

// IsSpeedTestable：caps.mainCorePool 表达主核探测池可用态。
func IsSpeedTestable(server ServerConfig, mainCorePool bool) bool {
	if server.SubscriptionID != nil && *server.SubscriptionID != "" && isSubscriptionNotice(server.Name) {
		return false
	}
	p := lowerASCII(server.Protocol)
	if p == "enterprise" {
		return false
	}
	if p == "tailscale" {
		return mainCorePool &&
			meshAllowsInternet(server) &&
			!meshUsesSystemInterface(server)
	}
	if meshUsesSystemInterface(server) {
		return false
	}
	if p == "custom" && server.CustomSettings != nil && server.CustomSettings.IsEndpoint {
		return false
	}
	return true
}

// ---- measurement-identity.ts / NodeMeasurementStore.ts：fingerprint ----

// MeasurementFingerprint：sha256(nodeMeasurementIdentity(node, target))。
// 输入为节点的**原始 JSON 对象**（map 形态）——剥离 id/name/createdAt/updatedAt/subscriptionId 后
// 递归键序归一序列化；target=nil 视同 TS undefined（键不进 identity——JSON.stringify 丢弃 undefined 值）。
func MeasurementFingerprint(node map[string]any, target *string) string {
	transport := map[string]any{}
	for k, v := range node {
		switch k {
		case "id", "name", "createdAt", "updatedAt", "subscriptionId":
			continue
		}
		transport[k] = v
	}
	// TS 恒为 {transport: {...}, target, ...} 形态——transport 是嵌套键而非平铺。
	identity := map[string]any{"transport": transport}
	if target != nil {
		identity["target"] = *target
	}
	if protocol, _ := node["protocol"].(string); protocol == "enterprise" {
		identity["enterpriseRevision"] = node["updatedAt"]
		identity["enterpriseProbeVersion"] = float64(4)
	}
	sum := sha256.Sum256([]byte(canonicalJSON(identity)))
	return hex.EncodeToString(sum[:])
}

// canonicalJSON：TS JSON.stringify(canonical(v)) 等价——对象键递归排序（ASCII 键字节序 == localeCompare
// 语料域），字符串按 JS 转义，整数无小数点。undefined 已在 JSON 输入层消失；null 保留。
func canonicalJSON(v any) string {
	var b strings.Builder
	writeCanonical(&b, v)
	return b.String()
}

func writeCanonical(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		writeJSString(b, x)
	case float64:
		writeJSNumber(b, x)
	case int:
		writeJSNumber(b, float64(x))
	case int64:
		writeJSNumber(b, float64(x))
	case []any:
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writeCanonical(b, item)
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		first := true
		for _, k := range keys {
			if first {
				first = false
			} else {
				b.WriteByte(',')
			}
			writeJSString(b, k)
			b.WriteByte(':')
			writeCanonical(b, x[k])
		}
		b.WriteByte('}')
	default:
		b.WriteString("null")
	}
}

// writeJSString：JSON.stringify 的字符串转义——" \ 与 <0x20 控制符（\b\f\n\r\t 短式，其余 \u00xx 小写hex），
// 非 ASCII 原样输出（Go string 已 UTF-8）。
func writeJSString(b *strings.Builder, s string) {
	const hexDigits = "0123456789abcdef"
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte(hexDigits[(r>>4)&0xf])
				b.WriteByte(hexDigits[r&0xf])
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// writeJSNumber：JS Number → JSON 序列化。整数（|x|<1e21）无小数点；其余最短表示。
func writeJSNumber(b *strings.Builder, f float64) {
	if f == float64(int64(f)) && f > -1e21 && f < 1e21 {
		b.WriteString(strconv.FormatInt(int64(f), 10))
		return
	}
	b.WriteString(strconv.FormatFloat(f, 'g', -1, 64))
}
