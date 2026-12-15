package config

// ---- retired-config-data.ts 移植：每个配置边界清除过时运行控制/资源数据 ----

var retiredRuntimeKeys = []string{
	"autoCheckUpdate",
	"autoUpdateCore",
	"mainSessionViaProxy",
	"autoUpdateSubscriptionOnStart",
	"subscriptionUpdateIntervalHours",
	"blockQuic",
	"speedTestUrl",
	"logLevel",
	"diagnosticCapture",
	"helperPromptDismissed",
	"helperDisabledPromptDismissed",
	"helperUpgradePromptDismissed",
}

var retiredDNSKeys = []string{"enableFakeIp", "fakeIpToggleMigrated", "fakeIpTunAutoEnable"}

// ClearRetiredRuntimeSettings：删除过时运行时开关。返回是否有变更。
func ClearRetiredRuntimeSettings(config map[string]any) bool {
	changed := false
	for _, key := range retiredRuntimeKeys {
		if _, present := config[key]; present {
			delete(config, key)
			changed = true
		}
	}
	if dns, ok := asMap(config["dnsConfig"]); ok {
		for _, key := range retiredDNSKeys {
			if _, present := dns[key]; present {
				delete(dns, key)
				changed = true
			}
		}
	}
	return changed
}

var retiredDataKeys = []string{
	"ruleResources",
	"ruleResourceAutoUpdate",
	"ruleResourceUpdateIntervalHours",
	"builtinGeoMeta",
	"subscriptionProxyPolicy",
	"subscriptionUpdateViaProxy",
	"subscriptionUserAgent",
}

var retiredSubscriptionKeys = []string{"updateViaProxy", "userAgent", "protocolPreference"}

var retiredRuleConditionTypes = map[string]bool{"geosite": true, "geoip": true, "ruleSet": true}

// ClearRetiredConfigData：显式移除（非兼容）：过时资源与其依赖规则一并丢弃。
func ClearRetiredConfigData(config map[string]any) bool {
	changed := ClearRetiredRuntimeSettings(config)
	for _, key := range retiredDataKeys {
		if _, present := config[key]; present {
			delete(config, key)
			changed = true
		}
	}
	if subs, ok := config["subscriptions"].([]any); ok {
		for _, sub := range subs {
			if m, ok := asMap(sub); ok {
				for _, key := range retiredSubscriptionKeys {
					if _, present := m[key]; present {
						delete(m, key)
						changed = true
					}
				}
			}
		}
	}
	// 依赖退役资源的规则整条丢弃（geosite/geoip/ruleSet 条件）
	if rulesRaw, ok := config["customRules"].([]any); ok {
		kept := make([]any, 0, len(rulesRaw))
		for _, r := range rulesRaw {
			rule, isObj := asMap(r)
			drop := false
			if isObj {
				for _, cond := range ruleConditions(rule) {
					if cond == nil {
						continue
					}
					ct, _ := cond["type"].(string)
					if retiredRuleConditionTypes[ct] {
						drop = true
						break
					}
				}
			}
			if !drop {
				kept = append(kept, r)
			}
		}
		if len(kept) != len(rulesRaw) {
			config["customRules"] = kept
			changed = true
		}
	}
	if sets, ok := config["customRuleSets"].([]any); ok && len(sets) > 0 {
		config["customRuleSets"] = []any{}
		changed = true
	}
	// customAppPresets：无 installedApplication 的剔除；geo 标签清空
	var originalPresets []any
	if p, ok := config["customAppPresets"].([]any); ok {
		originalPresets = p
	}
	presets := make([]any, 0, len(originalPresets))
	for _, p := range originalPresets {
		preset, isObj := asMap(p)
		if !isObj || !truthy(preset["installedApplication"]) {
			continue
		}
		geoSite, _ := preset["geositeTags"].([]any)
		geoIP, _ := preset["geoipTags"].([]any)
		if len(geoSite) > 0 || len(geoIP) > 0 {
			changed = true
			np := cloneMap(preset)
			np["geositeTags"] = []any{}
			delete(np, "geoipTags")
			presets = append(presets, np)
		} else {
			presets = append(presets, p)
		}
	}
	if len(presets) != len(originalPresets) {
		changed = true
	}
	if changed {
		if _, present := config["customAppPresets"]; present && truthy(config["customAppPresets"]) {
			config["customAppPresets"] = presets
		}
	}
	installedIDs := map[string]bool{}
	for _, p := range presets {
		if m, ok := asMap(p); ok {
			if id, ok := m["id"].(string); ok {
				installedIDs[id] = true
			}
		}
	}
	if appsRaw, ok := config["appRules"].([]any); ok {
		kept := make([]any, 0, len(appsRaw))
		for _, a := range appsRaw {
			if m, isObj := asMap(a); isObj {
				if id, ok := m["appId"].(string); ok && installedIDs[id] {
					kept = append(kept, a)
					continue
				}
			}
		}
		if len(kept) != len(appsRaw) {
			config["appRules"] = kept
			changed = true
		}
	}
	return changed
}
