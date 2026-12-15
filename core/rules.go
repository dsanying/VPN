package core

import (
	"regexp"
	"strconv"
	"strings"
)

// ---- rules.ts：ruleConditions / parsePortValues ----

func ruleConditions(rule Rule) []RuleCondition {
	if len(rule.Conditions) > 0 {
		return rule.Conditions
	}
	return []RuleCondition{{Type: rule.Type, Values: rule.Values}}
}

var portTokenRe = regexp.MustCompile(`^\d{1,5}(-\d{1,5})?$`)

func validPortToken(v string) bool {
	if !portTokenRe.MatchString(v) {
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

// 端口值数组 → port（单端口）与 port_range("start:end") 两组。
func parsePortValues(values []string) (ports []int, ranges []string) {
	for _, raw := range values {
		v := strings.TrimSpace(raw)
		if !validPortToken(v) {
			continue
		}
		if strings.Contains(v, "-") {
			a, b, _ := strings.Cut(v, "-")
			ai, _ := strconv.Atoi(a)
			bi, _ := strconv.Atoi(b)
			ranges = append(ranges, strconv.Itoa(ai)+":"+strconv.Itoa(bi))
		} else {
			n, _ := strconv.Atoi(v)
			ports = append(ports, n)
		}
	}
	return ports, ranges
}

// ---- unified-rules.ts ----

var regexEscapeRe = regexp.MustCompile(`[.*+?^${}()|[\]\\]`)

func escapeRegex(value string) string {
	return regexEscapeRe.ReplaceAllStringFunc(value, func(m string) string { return "\\" + m })
}

// 应用目录与精确可执行路径共用一个 OR matcher。
func applicationRuleValues(app InstalledApplication) []string {
	vals := append([]string{}, app.ProcessPathRegex...)
	for _, p := range app.ProcessPaths {
		vals = append(vals, "^"+escapeRegex(p)+"$")
	}
	return dedupe(vals)
}

// normalizeApplicationRule：旧版单应用字段归一为 applications 数组。
func normalizeApplicationRule(rule Rule) Rule {
	if rule.Applications != nil {
		return rule
	}
	if rule.Application == nil {
		return rule
	}
	out := rule
	out.Application = nil
	out.Applications = []InstalledApplication{*rule.Application}
	return out
}

// unifiedUserRules：legacy appRules 在前（保持旧顺序），后接 customRules（归一化）。
func unifiedUserRules(config *UserConfig) []Rule {
	used := map[string]bool{}
	for _, r := range config.CustomRules {
		used[r.ID] = true
	}
	legacy := []Rule{}
	for _, ar := range config.AppRules {
		var application *InstalledApplication
		for _, preset := range config.CustomAppPresets {
			if preset.ID == ar.AppID && preset.InstalledApplication != nil {
				application = preset.InstalledApplication
				break
			}
		}
		if application == nil {
			continue
		}
		id := "application:" + ar.AppID
		for used[id] {
			id += ":"
		}
		used[id] = true
		// 剥 iconDataUrl（TS: const { iconDataUrl: _icon, ...identity }）
		identity := *application
		identity.IconDataURL = nil
		legacy = append(legacy, Rule{
			ID:             id,
			Type:           "processPathRegex",
			Values:         applicationRuleValues(identity),
			Applications:   []InstalledApplication{identity},
			Action:         ar.Action,
			TargetServerID: ar.TargetServerID,
			Enabled:        config.AppRoutingEnabled && ar.Enabled,
		})
	}
	out := append(legacy, mapSlice(config.CustomRules, normalizeApplicationRule)...)
	return out
}

func mapSlice[T any](in []T, f func(T) T) []T {
	out := make([]T, len(in))
	for i, v := range in {
		out[i] = f(v)
	}
	return out
}

// ---- rule-compilation.ts ----

var extTypes = map[string]bool{
	"domain": true, "domainSuffix": true, "domainKeyword": true, "domainRegex": true,
	"ipCidr": true, "sourceIpCidr": true, "port": true, "sourcePort": true,
	"processName": true, "processPath": true, "processPathRegex": true,
}

var orGroup = map[string]bool{
	"domain": true, "domainSuffix": true, "domainKeyword": true, "domainRegex": true, "ipCidr": true,
}

func trimVals(cond RuleCondition) []string {
	out := []string{}
	for _, v := range cond.Values {
		if t := strings.TrimSpace(v); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// condMatcherFields：单个 EXT 条件 → headless matcher 字段对象；无有效值/非 EXT → nil。
func condMatcherFields(cond RuleCondition) map[string]any {
	vals := trimVals(cond)
	if len(vals) == 0 {
		return nil
	}
	switch cond.Type {
	case "domain":
		return map[string]any{"domain": vals}
	case "domainSuffix":
		out := make([]string, len(vals))
		for i, d := range vals {
			out[i] = strings.TrimPrefix(d, "*.")
		}
		return map[string]any{"domain_suffix": out}
	case "domainKeyword":
		return map[string]any{"domain_keyword": vals}
	case "domainRegex":
		return map[string]any{"domain_regex": vals}
	case "ipCidr":
		return map[string]any{"ip_cidr": vals}
	case "sourceIpCidr":
		return map[string]any{"source_ip_cidr": vals}
	case "port":
		ports, ranges := parsePortValues(vals)
		if len(ports) == 0 && len(ranges) == 0 {
			return nil
		}
		o := map[string]any{}
		if len(ports) > 0 {
			o["port"] = ports
		}
		if len(ranges) > 0 {
			o["port_range"] = ranges
		}
		return o
	case "sourcePort":
		ports, ranges := parsePortValues(vals)
		if len(ports) == 0 && len(ranges) == 0 {
			return nil
		}
		o := map[string]any{}
		if len(ports) > 0 {
			o["source_port"] = ports
		}
		if len(ranges) > 0 {
			o["source_port_range"] = ranges
		}
		return o
	case "processName":
		return map[string]any{"process_name": vals}
	case "processPath":
		return map[string]any{"process_path": vals}
	case "processPathRegex":
		return map[string]any{"process_path_regex": vals}
	}
	return nil
}

func mergeFields(target, src map[string]any) {
	// 值为 []string 或 []int（port）；单条件 mergeable 时两者都可能进入合并路径。
	for k, v := range src {
		switch add := v.(type) {
		case []string:
			prev, _ := target[k].([]string)
			target[k] = append(prev, add...)
		case []int:
			prev, _ := target[k].([]int)
			target[k] = append(prev, add...)
		}
	}
}

type rulePlan struct {
	kind      string // inline | ext-skip | ext
	fileRules []map[string]any
}

// planCustomRule：规则外化计划（mergeable/fail-closed/logical 判定与 TS 逐字等价）。
// android 链路不消费 dnsRules（bypassFakeIP 的 DNS headless 规则属桌面 ProxyManager 路径），故不移植。
func planCustomRule(rule Rule) rulePlan {
	rawConds := ruleConditions(rule)
	for _, c := range rawConds {
		if !extTypes[c.Type] {
			return rulePlan{kind: "inline"}
		}
	}

	type cv struct {
		typ    string
		values []string
	}
	conds := []cv{}
	for _, c := range rawConds {
		vals := trimVals(c)
		if len(vals) > 0 {
			conds = append(conds, cv{c.Type, vals})
		}
	}
	if len(conds) == 0 {
		return rulePlan{kind: "ext-skip"}
	}
	combineMode := ""
	if rule.CombineMode != nil {
		combineMode = *rule.CombineMode
	}
	// AND 模式任一条件值全空被丢 → 整条跳过（fail-closed）
	if combineMode == "and" && len(conds) < len(rawConds) {
		return rulePlan{kind: "ext-skip"}
	}

	mergeable := len(conds) == 1
	if !mergeable && combineMode != "and" {
		mergeable = true
		for _, c := range conds {
			if !orGroup[c.typ] {
				mergeable = false
				break
			}
		}
	}

	var fileRules []map[string]any
	if mergeable {
		merged := map[string]any{}
		has := false
		for _, c := range conds {
			f := condMatcherFields(RuleCondition{Type: c.typ, Values: c.values})
			if f != nil {
				mergeFields(merged, f)
				has = true
			}
		}
		if has {
			fileRules = []map[string]any{merged}
		}
	} else {
		subRules := []map[string]any{}
		dropped := false
		for _, c := range conds {
			f := condMatcherFields(RuleCondition{Type: c.typ, Values: c.values})
			if f != nil {
				subRules = append(subRules, f)
			} else {
				dropped = true
			}
		}
		if combineMode == "and" && dropped {
			fileRules = nil // fail-closed
		} else if len(subRules) == 1 {
			fileRules = []map[string]any{subRules[0]}
		} else if len(subRules) > 1 {
			mode := combineMode
			if mode == "" {
				mode = "or"
			}
			fileRules = []map[string]any{{"type": "logical", "mode": mode, "rules": subRules}}
		}
	}
	if fileRules == nil {
		return rulePlan{kind: "ext-skip"}
	}
	return rulePlan{kind: "ext", fileRules: fileRules}
}
