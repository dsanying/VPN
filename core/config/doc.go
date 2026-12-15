// Package config 暗影VPN 配置数据层（TS shared/config-* 簇的 Go 移植）：
// 加载清洗（validateUserConfig sanitize 防数据丢失）、默认值合成、可移植操作的
// 共享语义（订阅/节点组/规则）、退役字段清理。
//
// 配置文档一律以 map[string]any 承载（JSON 解码形态），保留「键缺失 vs null」语义——
// 这是 sanitize 语义的核心：TS 侧 undefined/null/非法类型各有处置，JSON 对象模型
// 是唯一无损失的载体。数值经 JSON 解码统一为 float64。
package config

import (
	"fmt"
	"math"
	"strings"
)

// ---- JSON 文档访问助手（区分「键缺失」与「键为 null」：TS undefined vs null 语义） ----

func has(m map[string]any, key string) bool {
	_, ok := m[key]
	return ok
}

func isMap(v any) bool {
	_, ok := v.(map[string]any)
	return ok
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func isArr(v any) bool {
	_, ok := v.([]any)
	return ok
}

func asArr(v any) ([]any, bool) {
	a, ok := v.([]any)
	return a, ok
}

func isStr(v any) bool {
	_, ok := v.(string)
	return ok
}

func asStr(v any) string {
	s, _ := v.(string)
	return s
}

func isNum(v any) bool {
	_, ok := v.(float64)
	return ok
}

func asNum(v any) float64 {
	n, _ := v.(float64)
	return n
}

func isBool(v any) bool {
	_, ok := v.(bool)
	return ok
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func isInteger(n float64) bool {
	return n == math.Trunc(n) && !math.IsInf(n, 0)
}

func strPtr(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func trimStr(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// jsTruthyStr：JS 字符串真值（非空即真，不 trim）+ typeof string 双重判定。
func jsTruthyStr(v any) bool {
	s, ok := v.(string)
	return ok && s != ""
}

// deepClone：JSON 文档的 structuredClone 等价。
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

func deleteKey(m map[string]any, key string) {
	delete(m, key)
}

func toStringList(v any) ([]string, bool) {
	arr, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		s, ok := x.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func anyListToStrings(arr []any) []string {
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func stringsToAny(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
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

func formatErr(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}
