package orchestrator

import (
	"strings"

	core "github.com/dsanying/shadowvpn-core"
)

// HotSwitchPlan：planHotSwitch 的完整输出。Kind 对应 TS kind；MustRestart 只在
// 规则目标无法热切且会被 target-out-of-norm 遮蔽时置真。
type HotSwitchPlan struct {
	Kind        string // none | global | rules | both
	Puts        []SelectorPut
	MustRestart bool
}

func meshAllowsInternet(server core.ServerConfig) bool {
	p := strings.ToLower(server.Protocol)
	if p == "wireguard" {
		if server.WireGuardSettings != nil && server.WireGuardSettings.AllowInternet != nil {
			return *server.WireGuardSettings.AllowInternet
		}
		return true
	}
	if p == "tailscale" {
		return server.TailscaleSettings != nil && server.TailscaleSettings.ExitNode != nil &&
			strings.TrimSpace(*server.TailscaleSettings.ExitNode) != ""
	}
	return true
}

func meshSelectedExitFallsBackToDirect(c *Config) bool {
	if proxyMode(c) == "direct" {
		return false
	}
	sel := serverByID(c, selectedServerID(c))
	if sel == nil {
		return false
	}
	protocol, _ := stringAt(sel, "protocol")
	p := strings.ToLower(protocol)
	if p != "wireguard" && p != "tailscale" {
		return false
	}
	return !meshAllowsInternet(decodeServer(sel))
}

func meshAlwaysRoutesSubnets(server core.ServerConfig) bool {
	p := strings.ToLower(server.Protocol)
	if p == "wireguard" {
		if server.WireGuardSettings != nil && server.WireGuardSettings.AlwaysRouteSubnets != nil {
			return *server.WireGuardSettings.AlwaysRouteSubnets
		}
		return true
	}
	if p == "tailscale" {
		if server.TailscaleSettings != nil && server.TailscaleSettings.AlwaysRouteSubnets != nil {
			return *server.TailscaleSettings.AlwaysRouteSubnets
		}
		return true
	}
	return true
}

func isEndpointProtocol(protocol string) bool {
	p := strings.ToLower(protocol)
	return p == "wireguard" || p == "tailscale"
}

func selectedOnlyForcesSubnets(server map[string]any) bool {
	if server == nil {
		return false
	}
	protocol, _ := stringAt(server, "protocol")
	if !isEndpointProtocol(protocol) {
		return false
	}
	decoded := decodeServer(server)
	return !meshAlwaysRoutesSubnets(decoded) && len(core.EndpointForcedRouteCIDRs(decoded)) > 0
}

func resolveGlobalExitTag(selected string, idToTag map[string]string) string {
	if isDirectSelection(selected) {
		return "direct"
	}
	if selected == "" || idToTag == nil {
		return ""
	}
	return idToTag[selected]
}

type targetValue struct {
	present bool
	text    string
	truthy  bool
}

func readTarget(rule map[string]any) targetValue {
	v, present := rule["targetServerId"]
	s, isString := v.(string)
	return targetValue{present: present, text: s, truthy: isString && s != ""}
}

func sameTarget(a, b targetValue) bool {
	if a.present != b.present {
		return false
	}
	if !a.present {
		return true
	}
	return a.text == b.text
}

func serverIsDirty(id string, config *Config, runningFingerprint map[string]string) bool {
	if runningFingerprint == nil {
		return false
	}
	fp, ok := runningFingerprint[id]
	if !ok {
		return false
	}
	s := serverByID(config, id)
	return s != nil && fp != serverFingerprint(s)
}

// planRuleHotSwitch：custom/app 规则 targetServerId diff → rule-sel PUT 列表。
// 返回 puts=nil 且 impossible=true 对应 TS return null（目标不在运行 selector 或 dirty，必须重启）。
func planRuleHotSwitch(
	oldCfg, newCfg *Config,
	ruleTargetMap map[string]RuleTarget,
	idToTag map[string]string,
	runningFingerprint map[string]string,
) (puts []SelectorPut, impossible bool) {
	if ruleTargetMap == nil {
		return []SelectorPut{}, false
	}
	if idToTag == nil {
		return nil, true
	}
	puts = []SelectorPut{}
	visit := func(ruleKey string, oldRule, newRule map[string]any) bool {
		oldTarget := readTarget(oldRule)
		newTarget := readTarget(newRule)
		if sameTarget(oldTarget, newTarget) {
			return true
		}
		entry, ok := ruleTargetMap[ruleKey]
		if !ok {
			return true // 启动时未生成 selector（如 gate 剔除）→ 跳过，不阻断其它规则
		}
		memberTag := "proxy-selector"
		if newTarget.truthy {
			memberTag = idToTag[newTarget.text]
			if memberTag == "" {
				return false
			}
			if serverIsDirty(newTarget.text, newCfg, runningFingerprint) {
				return false
			}
		}
		oldMemberTag := "proxy-selector"
		if oldTarget.truthy {
			if tag := idToTag[oldTarget.text]; tag != "" {
				oldMemberTag = tag
			}
		}
		puts = append(puts, SelectorPut{
			SelectorTag: entry.SelectorTag, MemberTag: memberTag, OldMemberTag: oldMemberTag,
		})
		return true
	}

	oldRules := map[string]map[string]any{}
	for _, rv := range arrayAt(oldCfg.Raw, "customRules") {
		rule, ok := rv.(map[string]any)
		if !ok {
			continue
		}
		if enabled, _ := boolAt(rule, "enabled"); enabled {
			if id, _ := stringAt(rule, "id"); id != "" {
				oldRules[id] = rule
			}
		}
	}
	for _, rv := range arrayAt(newCfg.Raw, "customRules") {
		rule, ok := rv.(map[string]any)
		if !ok {
			continue
		}
		if enabled, _ := boolAt(rule, "enabled"); !enabled {
			continue
		}
		id, _ := stringAt(rule, "id")
		oldRule := oldRules[id]
		if oldRule == nil {
			continue
		}
		if !visit("custom:"+id, oldRule, rule) {
			return nil, true
		}
	}

	oldApps := map[string]map[string]any{}
	for _, rv := range arrayAt(oldCfg.Raw, "appRules") {
		rule, ok := rv.(map[string]any)
		if !ok {
			continue
		}
		if enabled, _ := boolAt(rule, "enabled"); enabled {
			if id, _ := stringAt(rule, "appId"); id != "" {
				oldApps[id] = rule
			}
		}
	}
	for _, rv := range arrayAt(newCfg.Raw, "appRules") {
		rule, ok := rv.(map[string]any)
		if !ok {
			continue
		}
		if enabled, _ := boolAt(rule, "enabled"); !enabled {
			continue
		}
		id, _ := stringAt(rule, "appId")
		oldRule := oldApps[id]
		if oldRule == nil {
			continue
		}
		if !visit("app:"+id, oldRule, rule) {
			return nil, true
		}
	}
	return puts, false
}

// planHotSwitch：TS ProxyManager.planHotSwitch。oldCfg 是运行配置；newCfg 是待应用配置。
func planHotSwitch(
	oldCfg, newCfg *Config,
	idToTag map[string]string,
	ruleTargetMap map[string]RuleTarget,
	runningFingerprint map[string]string,
	loginFallbackEngaged bool,
) HotSwitchPlan {
	if oldCfg == nil {
		return HotSwitchPlan{Kind: "none", Puts: []SelectorPut{}}
	}
	if configGenerationNorm(oldCfg, nil) != configGenerationNorm(newCfg, nil) {
		return HotSwitchPlan{Kind: "none", Puts: []SelectorPut{}}
	}
	puts := []SelectorPut{}
	globalChanged := false

	if !jsonValueEqual(oldCfg.Raw, "selectedServerId", newCfg.Raw, "selectedServerId") {
		newSelected := selectedServerID(newCfg)
		if newSelected != "" {
			toDirect := isDirectSelection(newSelected)
			if !toDirect && serverByID(oldCfg, newSelected) == nil {
				return HotSwitchPlan{Kind: "none", Puts: []SelectorPut{}}
			}
			if !toDirect && serverIsDirty(newSelected, newCfg, runningFingerprint) {
				return HotSwitchPlan{Kind: "none", Puts: []SelectorPut{}}
			}
			oldSel := serverByID(oldCfg, selectedServerID(oldCfg))
			newSel := serverByID(newCfg, newSelected)
			if meshSelectedExitFallsBackToDirect(oldCfg) != meshSelectedExitFallsBackToDirect(newCfg) ||
				selectedOnlyForcesSubnets(oldSel) || selectedOnlyForcesSubnets(newSel) {
				return HotSwitchPlan{Kind: "none", Puts: []SelectorPut{}}
			}
			targetTag := resolveGlobalExitTag(newSelected, idToTag)
			if targetTag == "" {
				return HotSwitchPlan{Kind: "none", Puts: []SelectorPut{}}
			}
			oldGlobalTag := resolveGlobalExitTag(selectedServerID(oldCfg), idToTag)
			if loginFallbackEngaged {
				oldGlobalTag = "direct"
			}
			puts = append(puts, SelectorPut{
				SelectorTag: "proxy-selector", MemberTag: targetTag, OldMemberTag: oldGlobalTag,
			})
			globalChanged = true
		}
	}

	rulePuts, impossible := planRuleHotSwitch(oldCfg, newCfg, ruleTargetMap, idToTag, runningFingerprint)
	if impossible {
		return HotSwitchPlan{Kind: "none", Puts: []SelectorPut{}, MustRestart: true}
	}
	puts = append(puts, rulePuts...)
	if len(puts) == 0 {
		return HotSwitchPlan{Kind: "none", Puts: []SelectorPut{}}
	}
	kind := "rules"
	if globalChanged && len(rulePuts) > 0 {
		kind = "both"
	} else if globalChanged {
		kind = "global"
	}
	return HotSwitchPlan{Kind: kind, Puts: puts}
}

// SwitchedMemberPair：热切换实际改变了指向的 (selector, 旧成员) 对。
type SwitchedMemberPair struct {
	SelectorTag  string
	OldMemberTag string
}

// ConnectionMatchesSwitchedPairs：chains 同时含 selectorTag 与 oldMemberTag 才命中；
// 嵌套 chain 不折叠，故能区分「规则固定旧节点」与「规则跟全局」。
func ConnectionMatchesSwitchedPairs(chainList []string, pairs []SwitchedMemberPair) bool {
	if len(chainList) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, c := range chainList {
		seen[c] = true
	}
	for _, p := range pairs {
		if seen[p.SelectorTag] && seen[p.OldMemberTag] {
			return true
		}
	}
	return false
}
