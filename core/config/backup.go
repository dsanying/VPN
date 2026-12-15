package config

import (
	"encoding/json"
	"strings"
)

// ---- backup-categories.ts / backup-format.ts 移植：选择性备份/恢复纯函数 ----

// BackupCategory 有序类别清单。
var BackupCategories = []string{
	"manualNodes",
	"meshNodes",
	"subscriptions",
	"customRules",
	"appRules",
	"generalSettings",
}

func isBackupCategory(c string) bool {
	for _, cat := range BackupCategories {
		if cat == c {
			return true
		}
	}
	return false
}

func isEndpointProtocol(protocol string) bool {
	p := strings.ToLower(protocol)
	return p == "wireguard" || p == "tailscale"
}

// classifyServer：订阅节点 > 组网节点 > 手动节点。
func classifyServer(s map[string]any) string {
	if truthy(s["subscriptionId"]) {
		return "subscriptions"
	}
	p, _ := s["protocol"].(string)
	if isEndpointProtocol(p) {
		return "meshNodes"
	}
	return "manualNodes"
}

func configServers(config map[string]any) []any {
	servers, _ := config["servers"].([]any)
	return servers
}

func arrLen(config map[string]any, key string) int {
	arr, _ := config[key].([]any)
	return len(arr)
}

var dataFields = map[string]bool{
	"servers": true, "subscriptions": true, "customRules": true, "customRuleSets": true,
	"appRules": true, "appRulesSeeded": true, "customAppPresets": true, "selectedServerId": true,
}

// excludedFromBackup 敏感/临时态字段：绝不写入备份文件（凭据脱壳）。
var excludedFromBackup = map[string]bool{
	"clashApiSecret":                  true,
	"privacyPassword":                 true,
	"diagnosticCapture":               true,
	"builtinGeoMeta":                  true,
	"ruleResources":                   true,
	"ruleResourceAutoUpdate":          true,
	"ruleResourceUpdateIntervalHours": true,
}

func isGeneralKey(key string) bool {
	return !dataFields[key] && !excludedFromBackup[key]
}

func hasGeneralSettings(config map[string]any) bool {
	for k := range config {
		if isGeneralKey(k) {
			return true
		}
	}
	return false
}

// CountCategory：某类在 config 中的数量（generalSettings 恒计 1=整组）。
func CountCategory(config map[string]any, cat string) int {
	servers := configServers(config)
	count := 0
	switch cat {
	case "manualNodes", "meshNodes":
		for _, s := range servers {
			if m, ok := asMap(s); ok && classifyServer(m) == cat {
				count++
			}
		}
		return count
	case "subscriptions":
		return arrLen(config, "subscriptions")
	case "customRules":
		return arrLen(config, "customRules") + arrLen(config, "customRuleSets")
	case "appRules":
		return arrLen(config, "appRules")
	case "generalSettings":
		if hasGeneralSettings(config) {
			return 1
		}
		return 0
	}
	return 0
}

// DetectCategories：config/备份里「有数据」的类。
func DetectCategories(config map[string]any) []string {
	out := []string{}
	for _, cat := range BackupCategories {
		if cat == "subscriptions" {
			if arrLen(config, "subscriptions") > 0 {
				out = append(out, cat)
				continue
			}
			found := false
			for _, s := range configServers(config) {
				if m, ok := asMap(s); ok && classifyServer(m) == "subscriptions" {
					found = true
					break
				}
			}
			if found {
				out = append(out, cat)
			}
			continue
		}
		if CountCategory(config, cat) > 0 {
			out = append(out, cat)
		}
	}
	return out
}

func inSel(sel map[string]bool, cat string) bool { return sel[cat] }

// PickCategories：导出——从完整 config 抽出选中类的字段。
func PickCategories(config map[string]any, selected []string) map[string]any {
	sel := map[string]bool{}
	for _, c := range selected {
		sel[c] = true
	}
	out := map[string]any{}
	nodeCats := map[string]bool{}
	for _, c := range []string{"manualNodes", "meshNodes", "subscriptions"} {
		if sel[c] {
			nodeCats[c] = true
		}
	}
	if len(nodeCats) > 0 {
		kept := []any{}
		for _, s := range configServers(config) {
			if m, ok := asMap(s); ok && nodeCats[classifyServer(m)] {
				kept = append(kept, s)
			}
		}
		out["servers"] = kept
	}
	if inSel(sel, "subscriptions") {
		if subs, present := config["subscriptions"]; present && truthy(subs) {
			out["subscriptions"] = subs
		}
	}
	if inSel(sel, "customRules") {
		out["customRules"] = config["customRules"]
		if rs, present := config["customRuleSets"]; present {
			out["customRuleSets"] = rs
		} else {
			out["customRuleSets"] = []any{}
		}
	}
	if inSel(sel, "appRules") {
		if ar, present := config["appRules"]; present && truthy(ar) {
			out["appRules"] = ar
		}
		if v, present := config["appRulesSeeded"]; present {
			out["appRulesSeeded"] = v
		}
		if presets, present := config["customAppPresets"]; present && truthy(presets) {
			out["customAppPresets"] = presets
		}
	}
	if inSel(sel, "generalSettings") {
		for k, v := range config {
			if isGeneralKey(k) {
				out[k] = v
			}
		}
	}
	return out
}

func filterServersByClass(servers []any, class string) []any {
	out := []any{}
	for _, s := range servers {
		if m, ok := asMap(s); ok && classifyServer(m) == class {
			out = append(out, s)
		}
	}
	return out
}

// MergeCategories：导入——选中类整类替换 + 空跳过，未选类保留。返回新 config + skipped。
func MergeCategories(current, backup map[string]any, selected []string) (map[string]any, []string) {
	sel := map[string]bool{}
	for _, c := range selected {
		sel[c] = true
	}
	skipped := []string{}
	result := cloneMap(current)

	curServers := configServers(current)
	bakServers := configServers(backup)
	newServers := []any{}

	for _, cat := range []string{"manualNodes", "meshNodes"} {
		curNodes := filterServersByClass(curServers, cat)
		bakNodes := filterServersByClass(bakServers, cat)
		if !inSel(sel, cat) {
			newServers = append(newServers, curNodes...)
		} else if len(bakNodes) > 0 {
			newServers = append(newServers, bakNodes...)
		} else {
			newServers = append(newServers, curNodes...)
			skipped = append(skipped, cat)
		}
	}

	curSubNodes := filterServersByClass(curServers, "subscriptions")
	bakSubNodes := filterServersByClass(bakServers, "subscriptions")
	if !inSel(sel, "subscriptions") {
		newServers = append(newServers, curSubNodes...)
	} else {
		hasData := arrLen(backup, "subscriptions") > 0 || len(bakSubNodes) > 0
		if hasData {
			newServers = append(newServers, bakSubNodes...)
			if subs, present := backup["subscriptions"]; present {
				result["subscriptions"] = subs
			} else {
				result["subscriptions"] = []any{}
			}
		} else {
			newServers = append(newServers, curSubNodes...)
			skipped = append(skipped, "subscriptions")
		}
	}
	result["servers"] = newServers

	if inSel(sel, "customRules") {
		hasData := arrLen(backup, "customRules") > 0 || arrLen(backup, "customRuleSets") > 0
		if hasData {
			if v, present := backup["customRules"]; present {
				result["customRules"] = v
			} else {
				result["customRules"] = []any{}
			}
			if v, present := backup["customRuleSets"]; present {
				result["customRuleSets"] = v
			} else {
				result["customRuleSets"] = []any{}
			}
		} else {
			skipped = append(skipped, "customRules")
		}
	}

	if inSel(sel, "appRules") {
		if arrLen(backup, "appRules") > 0 {
			result["appRules"] = backup["appRules"]
			if v, present := backup["appRulesSeeded"]; present {
				result["appRulesSeeded"] = v
			}
			if v, present := backup["customAppPresets"]; present {
				result["customAppPresets"] = v
			} else {
				result["customAppPresets"] = []any{}
			}
		} else {
			skipped = append(skipped, "appRules")
		}
	}

	if inSel(sel, "generalSettings") {
		applied := false
		for k, v := range backup {
			if isGeneralKey(k) {
				result[k] = v
				applied = true
			}
		}
		if !applied {
			skipped = append(skipped, "generalSettings")
		}
	}

	// 导入后失效 selectedServerId 主动归零；null 与 direct 哨兵不动
	if sel2, present := result["selectedServerId"]; present && truthy(sel2) && !isDirectSelection(sel2) {
		selStr, _ := sel2.(string)
		found := false
		for _, s := range newServers {
			if m, ok := asMap(s); ok && m["id"] == selStr {
				found = true
				break
			}
		}
		if !found {
			result["selectedServerId"] = nil
		}
	}

	return result, skipped
}

// ---- backup-format.ts ----

// ParseBackupContent：解析备份文件。返回 (config, platform, errCode)。
// errCode 为空串表成功；platform 为空串表未携带（TS undefined）。
func ParseBackupContent(raw string) (map[string]any, string, string) {
	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, "", "invalid_json"
	}
	doc, ok := parsed.(map[string]any)
	if !ok {
		return nil, "", "invalid_format"
	}
	var content any
	_, hasVersion := doc["version"]
	_, hasConfig := doc["config"]
	isNewFormat := hasVersion && truthy(doc["version"]) && hasConfig && truthy(doc["config"])
	if isNewFormat {
		content = doc["config"]
	} else {
		content = doc
	}
	contentMap, ok := content.(map[string]any)
	if !ok {
		return nil, "", "invalid_format"
	}
	for _, key := range []string{"servers", "subscriptions", "customRules", "customRuleSets", "appRules", "customAppPresets"} {
		if v, present := contentMap[key]; present {
			arr, isArr := v.([]any)
			if !isArr {
				return nil, "", "invalid_format"
			}
			for _, item := range arr {
				if _, isObj := asMap(item); !isObj {
					return nil, "", "invalid_format"
				}
			}
		}
	}
	if isNewFormat {
		platform := ""
		if p, ok := doc["platform"].(string); ok {
			platform = p
		}
		return contentMap, platform, ""
	}
	if _, present := doc["servers"]; present {
		return contentMap, "", ""
	}
	return nil, "", "invalid_format"
}

// SanitizeCrossPlatformRules：跨平台导入禁用进程规则。原地变更，返回禁用条数。
func SanitizeCrossPlatformRules(config map[string]any, backupPlatform, targetPlatform string) int {
	if backupPlatform == "" || backupPlatform == targetPlatform {
		return 0
	}
	rules, ok := config["customRules"].([]any)
	if !ok {
		return 0
	}
	n := 0
	for _, r := range rules {
		rule, ok := asMap(r)
		if !ok {
			continue
		}
		if rule["enabled"] != false && RuleHasProcessCondition(rule) {
			rule["enabled"] = false
			n++
		}
	}
	return n
}

// BuildBackupInfo：备份统计信息。crossPlatformDisabledRules 0 → 键缺省（TS undefined）。
func BuildBackupInfo(config map[string]any, crossPlatformDisabledRules int) map[string]any {
	servers := configServers(config)
	manual, mesh := 0, 0
	for _, s := range servers {
		if m, ok := asMap(s); ok {
			switch classifyServer(m) {
			case "manualNodes":
				manual++
			case "meshNodes":
				mesh++
			}
		}
	}
	info := map[string]any{
		"serverCount":       float64(len(servers)),
		"manualServerCount": float64(manual),
		"meshServerCount":   float64(mesh),
		"subscriptionCount": float64(arrLen(config, "subscriptions")),
		"ruleCount":         float64(arrLen(config, "customRules")),
		"ruleSetCount":      float64(arrLen(config, "customRuleSets")),
		"appRuleCount":      float64(arrLen(config, "appRules")),
	}
	if crossPlatformDisabledRules != 0 {
		info["crossPlatformDisabledRules"] = float64(crossPlatformDisabledRules)
	}
	return info
}
