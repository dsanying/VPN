package config

import (
	"strconv"
	"strings"
)

// ---- tun-route-exclude.ts normalizeTunExcludeCidr 移植 ----

const (
	v4MinPrefix = 8
	v6MinPrefix = 7
)

// truthy：JS 真值语义（false/0/""/nil 为假，其余为真）。
func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	default:
		return true
	}
}

// NormalizeTunExcludeCIDR：规范化 + 严格校验单个「连入来源排除」条目，返回规范 CIDR 或 ""。
// TS 返回 null 表非法——Go 用 ""（合法 CIDR 恒非空）。第二个返回值表是否合法。
func NormalizeTunExcludeCIDR(raw string) (string, bool) {
	t := strings.TrimSpace(raw)
	if t == "" {
		return "", false
	}
	isV6 := strings.Contains(t, ":")
	cidr := t
	if !strings.Contains(t, "/") {
		if isV6 {
			cidr = t + "/128"
		} else {
			cidr = t + "/32"
		}
	}
	if !IsValidIPCIDR(cidr) {
		return "", false
	}
	prefix, err := strconv.Atoi(cidr[strings.Index(cidr, "/")+1:])
	if err != nil {
		return "", false
	}
	limit := v4MinPrefix
	if isV6 {
		limit = v6MinPrefix
	}
	if prefix < limit {
		return "", false
	}
	return cidr, true
}
