package orchestrator

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	core "github.com/dsanying/shadowvpn-core"
)

// 本文件的 planCustomRule/dnsHeadlessRules 是 TS shared/rule-compilation.ts 的编排侧副本。
// desktop/customrules.go 也有一份生成侧直译；它未导出且本任务提交边界限定 orchestrator，
// 因此这里复制纯判定，避免跨包修改造成第二事实源之外的耦合。

var safeRuleFileID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func customRuleFileBase(id string) string {
	if safeRuleFileID.MatchString(id) {
		return "custom-rule-" + id
	}
	sum := sha1.Sum([]byte(id))
	return "custom-rule-h" + hex.EncodeToString(sum[:])[:12]
}

func trimStringValues(vals []string) []string {
	out := []string{}
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func stringsToAny(vals []string) []any {
	out := make([]any, len(vals))
	for i, v := range vals {
		out[i] = v
	}
	return out
}

// dnsHeadlessRules：bypassFakeIP 的 DNS 域名 headless 规则（domain_suffix=[d,.d] 形态）。
func dnsHeadlessRules(rule core.Rule) []any {
	if !rule.BypassFakeIP {
		return nil
	}
	domain := []string{}
	suffix := []string{}
	keyword := []string{}
	for _, cond := range core.RuleConditions(rule) {
		vals := trimStringValues(cond.Values)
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
		m["domain"] = stringsToAny(domain)
	}
	if len(suffix) > 0 {
		flat := []string{}
		for _, d := range suffix {
			flat = append(flat, d, "."+d)
		}
		m["domain_suffix"] = stringsToAny(flat)
	}
	if len(keyword) > 0 {
		m["domain_keyword"] = stringsToAny(keyword)
	}
	return []any{m}
}

type externalRulePlan struct {
	kind      string
	fileRules []any
	dnsRules  []any
}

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

// planExternalRule：mergeable/fail-closed/logical 与 TS 逐字等价。inline 判定与 normalize.go 同族。
func planExternalRule(rule core.Rule) externalRulePlan {
	rawConds := core.RuleConditions(rule)
	for _, c := range rawConds {
		if !externalConditionTypes[c.Type] {
			return externalRulePlan{kind: "inline"}
		}
	}

	dnsRules := dnsHeadlessRules(rule)
	type cv struct {
		typ    string
		values []string
	}
	conds := []cv{}
	for _, c := range rawConds {
		vals := trimStringValues(c.Values)
		if len(vals) > 0 {
			conds = append(conds, cv{c.Type, vals})
		}
	}
	if len(conds) == 0 {
		return externalRulePlan{kind: "ext-skip", dnsRules: dnsRules}
	}
	combineMode := ""
	if rule.CombineMode != nil {
		combineMode = *rule.CombineMode
	}
	if combineMode == "and" && len(conds) < len(rawConds) {
		return externalRulePlan{kind: "ext-skip", dnsRules: dnsRules}
	}

	mergeable := len(conds) == 1
	if !mergeable && combineMode != "and" {
		mergeable = true
		for _, c := range conds {
			if !orGroupConditionTypes[c.typ] {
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
			fields := core.CondMatcherFields(core.RuleCondition{Type: c.typ, Values: c.values})
			if fields != nil {
				mergeMatcherFields(merged, fields)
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
			fields := core.CondMatcherFields(core.RuleCondition{Type: c.typ, Values: c.values})
			if fields != nil {
				subRules = append(subRules, fields)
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
		return externalRulePlan{kind: "ext-skip", dnsRules: dnsRules}
	}
	return externalRulePlan{kind: "ext", fileRules: fileRules, dnsRules: dnsRules}
}

var orGroupConditionTypes = map[string]bool{
	"domain": true, "domainSuffix": true, "domainKeyword": true, "domainRegex": true, "ipCidr": true,
}

func decodeCoreRule(raw map[string]any) core.Rule {
	var out core.Rule
	b, err := json.Marshal(raw)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(b, &out)
	return out
}

type customRuleFileEntry struct {
	Name    string
	Content string
}

// expectedCustomRuleFiles：TS buildCustomRuleFiles（fileName→JSON 内容）。RUNTIME_POLICY.fakeIp 恒 true。
// 内容用规范化紧凑 JSON；JSON 对象/数组语义与 TS pretty-print 完全相同，空白不作为行为面。
func expectedCustomRuleFiles(c *Config) []customRuleFileEntry {
	if c == nil || proxyMode(c) != "smart" {
		return nil
	}
	entries := []customRuleFileEntry{}
	for _, rv := range arrayAt(c.Raw, "customRules") {
		raw, ok := rv.(map[string]any)
		if !ok {
			continue
		}
		rule := decodeCoreRule(raw)
		if !rule.Enabled {
			continue
		}
		plan := planExternalRule(rule)
		if plan.kind == "inline" {
			continue
		}
		base := customRuleFileBase(rule.ID)
		if plan.kind == "ext" {
			content := stableStringify(map[string]any{"version": json.Number("1"), "rules": normalizeJSONDomain(plan.fileRules)})
			entries = append(entries, customRuleFileEntry{Name: base + ".json", Content: content})
		}
		if plan.dnsRules != nil {
			content := stableStringify(map[string]any{"version": json.Number("1"), "rules": normalizeJSONDomain(plan.dnsRules)})
			entries = append(entries, customRuleFileEntry{Name: base + ".dns.json", Content: content})
		}
	}
	return entries
}

// customRuleFilesKey：TS stableStringify([...buildCustomRuleFiles(config)])。Map insertion order=customRules 顺序。
func customRuleFilesKey(c *Config) string {
	entries := []any{}
	for _, file := range expectedCustomRuleFiles(c) {
		entries = append(entries, []any{file.Name, file.Content})
	}
	return stableStringify(entries)
}

// normalizeJSONDomain 把 plan 里的 []string/[]int 规整到 JSON 类型域，保证 stableStringify 不含 Go 私有形状。
func normalizeJSONDomain(v any) any {
	switch x := v.(type) {
	case []string:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = item
		}
		return out
	case []int:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = json.Number(strconv.Itoa(item))
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeJSONDomain(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = normalizeJSONDomain(item)
		}
		return out
	default:
		return x
	}
}
