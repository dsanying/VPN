package config

import (
	"regexp"
	"strconv"
	"strings"
)

// ---- rules.ts 移植：规则类型常量、逐类型值校验、CIDR 校验、旧规则迁移 ----

var ruleTypeIDs = []string{
	"domain",
	"domainSuffix",
	"domainKeyword",
	"domainRegex",
	"ipCidr",
	"sourceIpCidr",
	"port",
	"sourcePort",
	"sourceMac",
	"sourceHostname",
	"processName",
	"processPath",
	"processPathRegex",
	"geosite",
	"geoip",
	"ruleSet",
}

func isRuleTypeID(t string) bool {
	for _, id := range ruleTypeIDs {
		if id == t {
			return true
		}
	}
	return false
}

var (
	domainRe   = regexp.MustCompile(`^(\*\.)?([a-zA-Z0-9_](?:[a-zA-Z0-9_-]{0,61}[a-zA-Z0-9_])?\.)*[a-zA-Z0-9_-]{1,63}$`)
	geoTagRe   = regexp.MustCompile(`(?i)^[a-z0-9!_-]+$`)
	portRe     = regexp.MustCompile(`^\d{1,5}(-\d{1,5})?$`)
	octetRe    = regexp.MustCompile(`^(0|[1-9]\d{0,2})$`)
	hexGroupRe = regexp.MustCompile(`^[0-9a-fA-F]{1,4}$`)
	re2Reject  = regexp.MustCompile(`\(\?[=!<]|\\[1-9]`)
)

func isStrictIpv4(addr string) bool {
	octets := strings.Split(addr, ".")
	if len(octets) != 4 {
		return false
	}
	for _, o := range octets {
		if !octetRe.MatchString(o) {
			return false
		}
		n, err := strconv.Atoi(o)
		if err != nil || n > 255 {
			return false
		}
	}
	return true
}

func isStrictIpv6(addr string) bool {
	parts := strings.Split(addr, "::")
	if len(parts) > 2 {
		return false
	}
	hasCompression := len(parts) == 2
	var left, right []string
	if parts[0] == "" {
		left = nil
	} else {
		left = strings.Split(parts[0], ":")
	}
	if hasCompression {
		if parts[1] == "" {
			right = nil
		} else {
			right = strings.Split(parts[1], ":")
		}
	}
	groups := append(append([]string{}, left...), right...)
	ipv4Suffix := false
	for i, g := range groups {
		if i == len(groups)-1 && strings.Contains(g, ".") {
			if !isStrictIpv4(g) {
				return false
			}
			ipv4Suffix = true
		} else if !hexGroupRe.MatchString(g) {
			return false
		}
	}
	count := len(groups)
	if ipv4Suffix {
		count++
	}
	if hasCompression {
		return count <= 7
	}
	return count == 8
}

// IsValidIP-CIDR rules.ts isValidIpCidr 移植：IPv4/IPv6（可选掩码）严格校验。
func IsValidIPCIDR(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" {
		return false
	}
	slash := strings.Index(v, "/")
	var addr, maskStr string
	hasMask := false
	if slash == -1 {
		addr = v
	} else {
		addr = v[:slash]
		maskStr = v[slash+1:]
		hasMask = true
	}
	isV6 := strings.Contains(addr, ":")
	if hasMask {
		if !maskRe.MatchString(maskStr) {
			return false
		}
		n, _ := strconv.Atoi(maskStr)
		limit := 32
		if isV6 {
			limit = 128
		}
		if n > limit {
			return false
		}
	}
	if isV6 {
		return isStrictIpv6(addr)
	}
	return isStrictIpv4(addr)
}

func validPortToken(v string) bool {
	if !portRe.MatchString(v) {
		return false
	}
	parts := strings.Split(v, "-")
	nums := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return false
		}
		nums = append(nums, n)
	}
	for _, n := range nums {
		if n < 1 || n > 65535 {
			return false
		}
	}
	return len(nums) == 1 || nums[0] <= nums[1]
}

var (
	winPathRe = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	httpURLRe = regexp.MustCompile(`(?i)^https?://.+`)
	maskRe    = regexp.MustCompile(`^\d{1,3}$`)
)

// ValidateRuleValue：单条规则值是否合法（按类型）。空串一律非法。
func ValidateRuleValue(ruleType, value string) bool {
	v := strings.TrimSpace(value)
	if v == "" {
		return false
	}
	switch ruleType {
	case "domain", "domainSuffix":
		return domainRe.MatchString(v)
	case "domainKeyword":
		return len(v) > 0
	case "domainRegex", "processPathRegex":
		if re2Reject.MatchString(v) {
			return false
		}
		_, err := regexp.Compile(v)
		return err == nil
	case "ipCidr", "sourceIpCidr":
		return IsValidIPCIDR(v)
	case "port", "sourcePort":
		return validPortToken(v)
	case "sourceMac":
		return IsValidMacAddress(v)
	case "sourceHostname":
		return IsValidSourceHostname(v)
	case "processName":
		return !strings.Contains(v, "/") && !strings.Contains(v, "\\")
	case "processPath":
		return strings.HasPrefix(v, "/") || winPathRe.MatchString(v)
	case "geosite", "geoip":
		return geoTagRe.MatchString(v)
	case "ruleSet":
		if strings.HasPrefix(v, "res:") {
			return len(v) > 4
		}
		return httpURLRe.MatchString(v)
	default:
		return false
	}
}

// ---- 规则对象（map 承载）上的操作 ----

// ruleConditions：唯一遍历入口。多条件取 conditions，否则退化单条件。
func ruleConditions(rule map[string]any) []map[string]any {
	if conds, ok := asArr(rule["conditions"]); ok && len(conds) > 0 {
		out := make([]map[string]any, 0, len(conds))
		for _, c := range conds {
			if m, ok := asMap(c); ok {
				out = append(out, m)
			} else {
				out = append(out, nil)
			}
		}
		return out
	}
	return []map[string]any{{
		"type":   rule["type"],
		"values": rule["values"],
	}}
}

// ValidateRule rules.ts validateRule 移植。
func ValidateRule(rule map[string]any) bool {
	if cm, present := rule["combineMode"]; present {
		// TS：null ≠ undefined —— 显式 null 同为非法 combineMode
		if cm != "and" && cm != "or" {
			return false
		}
	}
	rt, _ := rule["type"].(string)
	if !isRuleTypeID(rt) {
		return false
	}
	conds := ruleConditions(rule)
	if len(conds) == 0 {
		return false
	}
	for _, c := range conds {
		if c == nil {
			return false
		}
		ct, _ := c["type"].(string)
		if !isRuleTypeID(ct) {
			return false
		}
		vals, ok := c["values"].([]any)
		if !ok {
			// 单条件退化形态 values 直接挂在 rule 上：同样必须数组
			return false
		}
		strs := make([]string, 0, len(vals))
		for _, v := range vals {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				strs = append(strs, s)
			}
		}
		if len(strs) == 0 {
			return false
		}
		for _, v := range strs {
			if !ValidateRuleValue(ct, v) {
				return false
			}
		}
	}
	return true
}

// ---- 旧版 DomainRule 迁移 ----

func isLegacyDomainRule(r any) bool {
	m, ok := asMap(r)
	if !ok {
		return false
	}
	if _, has := m["type"]; has {
		return false
	}
	_, domainsIsArr := m["domains"].([]any)
	return domainsIsArr
}

func migrateLegacyDomainRule(old map[string]any) []map[string]any {
	out := []map[string]any{}
	action := "proxy"
	if a, ok := old["action"].(string); ok && (a == "proxy" || a == "direct" || a == "block") {
		action = a
	}
	enabled := old["enabled"] != false
	var domains, geositeTags []string
	if ds, ok := old["domains"].([]any); ok {
		for _, d := range ds {
			s, _ := d.(string)
			v := strings.TrimSpace(s)
			if v == "" {
				continue
			}
			lower := strings.ToLower(v)
			if strings.HasPrefix(lower, "geosite:") {
				tag := strings.TrimSpace(v[len("geosite:"):])
				if tag != "" {
					geositeTags = append(geositeTags, tag)
				}
			} else {
				domains = append(domains, strings.TrimPrefix(v, "*."))
			}
		}
	}
	id, _ := old["id"].(string)
	copyOptional := func(rule map[string]any, keys ...string) {
		for _, k := range keys {
			if v, ok := old[k]; ok {
				rule[k] = v
			}
		}
	}
	if len(domains) > 0 {
		rule := map[string]any{
			"id":      id,
			"type":    "domainSuffix",
			"values":  stringsToAny(domains),
			"action":  action,
			"enabled": enabled,
		}
		copyOptional(rule, "bypassFakeIP", "targetServerId", "remarks")
		out = append(out, rule)
	}
	if len(geositeTags) > 0 {
		rule := map[string]any{
			"id":      id + "_geosite",
			"type":    "geosite",
			"values":  stringsToAny(geositeTags),
			"action":  action,
			"enabled": enabled,
		}
		copyOptional(rule, "targetServerId", "remarks")
		out = append(out, rule)
	}
	if cidrs, ok := old["ipCidr"].([]any); ok && len(cidrs) > 0 {
		filtered := make([]string, 0, len(cidrs))
		for _, x := range cidrs {
			s, _ := x.(string)
			if strings.TrimSpace(s) != "" {
				filtered = append(filtered, s)
			}
		}
		rule := map[string]any{
			"id":      id + "_ip",
			"type":    "ipCidr",
			"values":  stringsToAny(filtered),
			"action":  action,
			"enabled": enabled,
		}
		copyOptional(rule, "targetServerId")
		if remarks, ok := old["remarks"].(string); ok {
			rule["remarks"] = remarks + " (IP)"
		}
		out = append(out, rule)
	}
	if len(out) == 0 {
		rule := map[string]any{
			"id":      id,
			"type":    "domainSuffix",
			"values":  []any{},
			"action":  action,
			"enabled": enabled,
		}
		copyOptional(rule, "bypassFakeIP", "targetServerId", "remarks")
		out = append(out, rule)
	}
	return out
}

// MigrateCustomRules：混合新旧规则数组迁移。幂等；脏数据丢弃。
func MigrateCustomRules(rules []any) []map[string]any {
	out := []map[string]any{}
	for _, r := range rules {
		if isLegacyDomainRule(r) {
			out = append(out, migrateLegacyDomainRule(r.(map[string]any))...)
		} else if m, ok := asMap(r); ok {
			if _, hasType := m["type"]; hasType {
				out = append(out, m)
			}
		}
	}
	return out
}

// CustomRulesNeedMigration：是否含旧版规则。
func CustomRulesNeedMigration(rules []any) bool {
	for _, r := range rules {
		if isLegacyDomainRule(r) {
			return true
		}
	}
	return false
}
