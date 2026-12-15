package desktop

// singbox-custom-rules.ts + custom-rule-files.ts + rule-compilation.ts（desktop 全量版，含 dnsRules）直译。

import (
	"crypto/sha1"
	"encoding/hex"
	"regexp"
	"strings"

	core "github.com/dsanying/shadowvpn-core"
)

// customRuleFileBase：id 仅 [A-Za-z0-9_-] → custom-rule-<id>；否则 sha1 hash 12 位。
func customRuleFileBase(id string) string {
	if regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(id) {
		return "custom-rule-" + id
	}
	sum := sha1.Sum([]byte(id))
	return "custom-rule-h" + hex.EncodeToString(sum[:])[:12]
}

var extTypes = map[string]bool{
	"domain": true, "domainSuffix": true, "domainKeyword": true, "domainRegex": true,
	"ipCidr": true, "sourceIpCidr": true, "port": true, "sourcePort": true,
	"processName": true, "processPath": true, "processPathRegex": true,
}

var orGroupTypes = map[string]bool{
	"domain": true, "domainSuffix": true, "domainKeyword": true, "domainRegex": true, "ipCidr": true,
}

func trimVals(vals []string) []string {
	out := []string{}
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// dnsHeadlessRules：bypassFakeIP 规则的 DNS 域名 headless 规则（domain_suffix 用 [d, .d] 形态）。
func dnsHeadlessRules(rule Rule) []any {
	if !rule.BypassFakeIP {
		return nil
	}
	domain := []string{}
	suffix := []string{}
	keyword := []string{}
	for _, cond := range core.RuleConditions(rule) {
		vals := trimVals(cond.Values)
		if len(vals) == 0 {
			continue
		}
		switch cond.Type {
		case "domain":
			domain = append(domain, vals...)
		case "domainSuffix":
			for _, d := range vals {
				suffix = append(suffix, strings.TrimPrefix(d, "*."))
			}
		case "domainKeyword":
			keyword = append(keyword, vals...)
		}
	}
	if len(domain) == 0 && len(suffix) == 0 && len(keyword) == 0 {
		return nil
	}
	m := map[string]any{}
	if len(domain) > 0 {
		m["domain"] = strsToAnys(domain)
	}
	if len(suffix) > 0 {
		flat := []string{}
		for _, d := range suffix {
			flat = append(flat, d, "."+d)
		}
		m["domain_suffix"] = strsToAnys(flat)
	}
	if len(keyword) > 0 {
		m["domain_keyword"] = strsToAnys(keyword)
	}
	return []any{m}
}

type rulePlan struct {
	kind      string // inline | ext-skip | ext
	fileRules []any
	dnsRules  []any // nil = 无
}

// planCustomRule：规则外化计划（rule-compilation.ts 全量直译，含 dnsRules——android 版无此）。
func planCustomRule(rule Rule) rulePlan {
	rawConds := core.RuleConditions(rule)
	for _, c := range rawConds {
		if !extTypes[c.Type] {
			return rulePlan{kind: "inline"}
		}
	}

	dnsRules := dnsHeadlessRules(rule)
	type cv struct {
		typ    string
		values []string
	}
	conds := []cv{}
	for _, c := range rawConds {
		vals := trimVals(c.Values)
		if len(vals) > 0 {
			conds = append(conds, cv{c.Type, vals})
		}
	}
	if len(conds) == 0 {
		return rulePlan{kind: "ext-skip", dnsRules: dnsRules}
	}
	combineMode := ""
	if rule.CombineMode != nil {
		combineMode = *rule.CombineMode
	}
	if combineMode == "and" && len(conds) < len(rawConds) {
		return rulePlan{kind: "ext-skip", dnsRules: dnsRules}
	}

	mergeable := len(conds) == 1
	if !mergeable && combineMode != "and" {
		mergeable = true
		for _, c := range conds {
			if !orGroupTypes[c.typ] {
				mergeable = false
				break
			}
		}
	}

	var fileRules []any
	if mergeable {
		merged := map[string]any{}
		has := false
		for _, c := range conds {
			f := core.CondMatcherFields(core.RuleCondition{Type: c.typ, Values: c.values})
			if f != nil {
				mergeMatcherFields(merged, f)
				has = true
			}
		}
		if has {
			fileRules = []any{merged}
		}
	} else {
		subRules := []any{}
		dropped := false
		for _, c := range conds {
			f := core.CondMatcherFields(core.RuleCondition{Type: c.typ, Values: c.values})
			if f != nil {
				subRules = append(subRules, f)
			} else {
				dropped = true
			}
		}
		if combineMode == "and" && dropped {
			fileRules = nil
		} else if len(subRules) == 1 {
			fileRules = []any{subRules[0]}
		} else if len(subRules) > 1 {
			mode := combineMode
			if mode == "" {
				mode = "or"
			}
			fileRules = []any{map[string]any{"type": "logical", "mode": mode, "rules": subRules}}
		}
	}
	if fileRules == nil {
		return rulePlan{kind: "ext-skip", dnsRules: dnsRules}
	}
	return rulePlan{kind: "ext", fileRules: fileRules, dnsRules: dnsRules}
}

// mergeMatcherFields：值并集合并（TS mergeFields——prev 缺失按空数组）。
func mergeMatcherFields(target, src map[string]any) {
	for k, v := range src {
		switch add := v.(type) {
		case []string:
			prev, _ := target[k].([]string)
			target[k] = append(prev, add...)
		case []int:
			prev, _ := target[k].([]int)
			target[k] = append(prev, add...)
		case []any:
			prev, _ := target[k].([]any)
			target[k] = append(prev, add...)
		default:
			target[k] = v
		}
	}
}

// resolvesDestinationAhead：#347 拨号前解析目的域名（route action resolve）单一真值。
func resolvesDestinationAhead(config *UserConfig) bool {
	if proxyModeLower(config) == "direct" {
		return false
	}
	if meshSelectedExitFallsBackToDirect(config) {
		return false
	}
	if config.ResolveDestination {
		return true
	}
	return config.ProxyMode == "smart" && config.RegionRouting != nil &&
		config.RegionRouting.Automatic && config.RegionRouting.Enabled
}

// toAnySlice：core.CondMatcherFields 的 []string/[]int/[]any 值统一为 []any。
func toAnySlice(v any) []any {
	switch arr := v.(type) {
	case []any:
		return append([]any{}, arr...)
	case []string:
		return strsToAnys(arr)
	case []int:
		return intsToAnys(arr)
	}
	return nil
}

// pushUnion：TS pushU——target 字段值并集（类型不敏感，先归一为 []any）。
func pushUnion(existing any, items any) []any {
	out := []any{}
	if existing != nil {
		out = append(out, toAnySlice(existing)...)
	}
	return append(out, toAnySlice(items)...)
}

// buildCustomRules：自定义路由规则生成（route 规则 + 本地 headless rule_set 引用）。
func buildCustomRules(
	customRules []Rule,
	idToTagMap map[string]string,
	selectedServerTag string,
	registerDnsBypass bool,
	host *Host,
	onDegraded func(),
) (rules []any, ruleSets []any) {
	rules = []any{}
	ruleSets = []any{}

	// applyConditionFields：条件 type→matcher 字段累积到 target。返回 hasMatcher。
	applyConditionFields := func(cond RuleCondition, target map[string]any) bool {
		if extTypes[cond.Type] {
			fields := core.CondMatcherFields(cond)
			if fields == nil {
				return false
			}
			for k, v := range fields {
				target[k] = pushUnion(target[k], v)
			}
			return true
		}
		vals := trimVals(cond.Values)
		if len(vals) == 0 {
			return false
		}
		switch cond.Type {
		case "sourceMac":
			if !isSourceDeviceMatchSupported(host.Platform) {
				return false
			}
			macs := []any{}
			for _, m := range vals {
				if isValidMacAddress(m) {
					macs = append(macs, m)
				}
			}
			if len(macs) == 0 {
				return false
			}
			target["source_mac_address"] = pushUnion(target["source_mac_address"], macs)
			return true
		case "sourceHostname":
			if !isSourceDeviceMatchSupported(host.Platform) {
				return false
			}
			hosts := []any{}
			for _, hv := range vals {
				if isValidSourceHostname(hv) {
					hosts = append(hosts, hv)
				}
			}
			if len(hosts) == 0 {
				return false
			}
			target["source_hostname"] = pushUnion(target["source_hostname"], hosts)
			return true
		}
		return false
	}

	for _, rule := range customRules {
		// geo/ruleSet 条件规则整条跳过（inline 生成不支持——headless 不能嵌套 rule_set）
		if !rule.Enabled {
			continue
		}
		hasGeo := false
		for _, c := range core.RuleConditions(rule) {
			if c.Type == "geosite" || c.Type == "geoip" || c.Type == "ruleSet" {
				hasGeo = true
				break
			}
		}
		if hasGeo {
			continue
		}

		plan := planCustomRule(rule)
		extBase := customRuleFileBase(rule.ID)
		// DNS 文件注册须在 ext-skip 跳过之前。
		if registerDnsBypass && rule.BypassFakeIP && plan.kind != "inline" && plan.dnsRules != nil {
			dnsFileName := extBase + ".dns.json"
			if host.customRuleFileExists(dnsFileName) && !ruleSetsHasTag(ruleSets, extBase+"-dns") {
				ruleSets = append(ruleSets, map[string]any{
					"tag":    extBase + "-dns",
					"type":   "local",
					"format": "source",
					"path":   joinPath(host.CustomRulesDir, dnsFileName),
				})
			}
		}
		if plan.kind == "ext-skip" {
			continue
		}
		if plan.kind == "ext" {
			fileName := extBase + ".json"
			if host.customRuleFileExists(fileName) {
				if !ruleSetsHasTag(ruleSets, extBase) {
					ruleSets = append(ruleSets, map[string]any{
						"tag":    extBase,
						"type":   "local",
						"format": "source",
						"path":   joinPath(host.CustomRulesDir, fileName),
					})
				}
				extRule := map[string]any{"action": "route", "rule_set": []any{extBase}}
				applyRuleAction(extRule, rule, idToTagMap, selectedServerTag, host)
				rules = append(rules, extRule)
				continue
			}
			// 文件未落盘 → 标记降级，回落 inline。
			if onDegraded != nil {
				onDegraded()
			}
		}

		rawConds := core.RuleConditions(rule)
		type cv struct {
			typ    string
			values []string
		}
		conds := []cv{}
		for _, c := range rawConds {
			vals := trimVals(c.Values)
			if len(vals) > 0 {
				conds = append(conds, cv{c.Type, vals})
			}
		}
		if len(conds) == 0 {
			continue
		}
		combineMode := ""
		if rule.CombineMode != nil {
			combineMode = *rule.CombineMode
		}
		if combineMode == "and" && len(conds) < len(rawConds) {
			continue
		}

		mergeable := len(conds) == 1
		if !mergeable && combineMode != "and" {
			mergeable = true
			for _, c := range conds {
				if !orGroupTypes[c.typ] {
					mergeable = false
					break
				}
			}
		}

		var finalRule map[string]any
		if mergeable {
			singboxRule := map[string]any{"action": "route"}
			hasMatcher := false
			for _, c := range conds {
				if applyConditionFields(core.RuleCondition{Type: c.typ, Values: c.values}, singboxRule) {
					hasMatcher = true
				}
			}
			if hasMatcher {
				finalRule = singboxRule
			}
		} else {
			subRules := []any{}
			dropped := false
			for _, c := range conds {
				sub := map[string]any{}
				if applyConditionFields(core.RuleCondition{Type: c.typ, Values: c.values}, sub) {
					subRules = append(subRules, sub)
				} else {
					dropped = true
				}
			}
			if combineMode == "and" && dropped {
				finalRule = nil
			} else if len(subRules) == 1 {
				merged := subRules[0].(map[string]any)
				merged["action"] = "route"
				finalRule = merged
			} else if len(subRules) > 1 {
				mode := combineMode
				if mode == "" {
					mode = "or"
				}
				finalRule = map[string]any{
					"action": "route",
					"type":   "logical",
					"mode":   mode,
					"rules":  subRules,
				}
			}
		}
		if finalRule == nil {
			continue
		}

		applyRuleAction(finalRule, rule, idToTagMap, selectedServerTag, host)
		rules = append(rules, finalRule)
	}

	return rules, ruleSets
}

func ruleSetsHasTag(ruleSets []any, tag string) bool {
	for _, item := range ruleSets {
		if m, ok := item.(map[string]any); ok {
			if m["tag"] == tag {
				return true
			}
		}
	}
	return false
}

// applyRuleAction：规则动作应用到 sing-box 规则对象（proxy/direct/block + TLS spoof）。
func applyRuleAction(
	singboxRule map[string]any,
	rule Rule,
	idToTagMap map[string]string,
	selectedServerTag string,
	host *Host,
) {
	action := rule.Action
	if action == "proxy" {
		// anti-drift：rule-sel-<ruleId> 独立 selector；缺 ruleId 回落旧行为。
		if rule.ID != "" {
			singboxRule["outbound"] = "rule-sel-" + rule.ID
		} else if rule.TargetServerID != nil && *rule.TargetServerID != "" {
			targetTag := idToTagMap[*rule.TargetServerID]
			if targetTag == "" {
				targetTag = "proxy-" + *rule.TargetServerID
			}
			singboxRule["outbound"] = targetTag
		} else {
			singboxRule["outbound"] = selectedServerTag
		}
	} else if action == "direct" {
		singboxRule["outbound"] = "direct"
	} else if action == "block" {
		singboxRule["action"] = "reject"
		delete(singboxRule, "outbound")
	} else {
		singboxRule["outbound"] = selectedServerTag
	}

	// TLS spoof（仅非 block）：validateTlsSpoof 单一真值（route action 无 protocol/serverSni 上下文）。
	if action != "block" {
		spoofSNI := ""
		if rule.TLSSpoof != nil {
			spoofSNI = strings.TrimSpace(*rule.TLSSpoof)
		}
		if core.ValidateTLSSpoof(rule.TLSSpoof, rule.TLSSpoofMethod, host.Arch, nil, nil) {
			singboxRule["tls_spoof"] = spoofSNI
			singboxRule["tls_spoof_method"] = *rule.TLSSpoofMethod
		}
	}
}
