package business

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"
)

// ---- 共享小工具：文档访问、时间、哈希、JS 语义等价物 ----

// sha256Hex：portableSha256 的 Go 等价（同步）。
func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// isoNow：TS new Date().toISOString() 等价（UTC、毫秒精度、Z 后缀）。
func isoNow() string {
	return isoTime(time.Now())
}

func isoTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func asArr(v any) ([]any, bool) {
	a, ok := v.([]any)
	return a, ok
}

func asStr(v any) string {
	s, _ := v.(string)
	return s
}

func asNum(v any) float64 {
	n, _ := v.(float64)
	return n
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func hasKey(m map[string]any, key string) bool {
	_, ok := m[key]
	return ok
}

// jsTruthyStr：JS 字符串真值（非空即真）。
func jsTruthyStr(v any) bool {
	s, ok := v.(string)
	return ok && s != ""
}

// jsTrimTruthy：TS `server.uuid?.trim()` 类链的非空白判定。
func jsTrimNonEmpty(v any) bool {
	s, ok := v.(string)
	return ok && strings.TrimSpace(s) != ""
}

// formatJSNumber：TS 模板插值 `${number}` 的 JS 数字格式化（整数无小数点）。
func formatJSNumber(n float64) string {
	if n == math.Trunc(n) && !math.IsInf(n, 0) && math.Abs(n) < 1e21 {
		return strconv.FormatInt(int64(n), 10)
	}
	return strconv.FormatFloat(n, 'g', -1, 64)
}

func deepClone(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = deepClone(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = deepClone(x)
		}
		return out
	default:
		return v
	}
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	return deepClone(m).(map[string]any)
}

// canonicalJSON：键排序的确定性 JSON（measurement-identity canonical() 等价）。
// Go json.Marshal 对 map 键天然排序，故直接 Marshal 即 canonical。
func canonicalJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(raw)
}

// contentKeyJSON：reconcile 的内容比较键——剔除 id/createdAt/updatedAt/providerName 后序列化。
// 键序在比较两侧一致（Go 排序序列化），等值语义与 TS JSON.stringify 逐键深等相同。
func contentKeyJSON(server map[string]any) string {
	copy := make(map[string]any, len(server))
	for k, v := range server {
		switch k {
		case "id", "createdAt", "updatedAt", "providerName":
			continue
		}
		copy[k] = v
	}
	return canonicalJSON(copy)
}

func stringList(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func dedupeStrings(items []string) []string {
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, s := range items {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// mapKeysSorted 稳定遍历辅助。
func serverList(config map[string]any) []map[string]any {
	arr, _ := config["servers"].([]any)
	out := make([]map[string]any, 0, len(arr))
	for _, x := range arr {
		if m, ok := asMap(x); ok {
			out = append(out, m)
		}
	}
	return out
}

func subscriptionList(config map[string]any) []map[string]any {
	arr, _ := config["subscriptions"].([]any)
	out := make([]map[string]any, 0, len(arr))
	for _, x := range arr {
		if m, ok := asMap(x); ok {
			out = append(out, m)
		}
	}
	return out
}

func findSubscription(config map[string]any, id string) map[string]any {
	for _, sub := range subscriptionList(config) {
		if asStr(sub["id"]) == id {
			return sub
		}
	}
	return nil
}

func findServer(config map[string]any, id string) map[string]any {
	for _, srv := range serverList(config) {
		if asStr(srv["id"]) == id {
			return srv
		}
	}
	return nil
}

// directSelection：direct-selection.ts 哨兵。
const DirectServerID = "__direct__"

func isDirectSelection(selected any) bool {
	return selected == DirectServerID
}

func boolPtr(v bool) *bool { return &v }
