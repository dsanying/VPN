package config

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ---- config-validation.ts 移植：宿主机无关的配置迁移 + 校验。原地变更 draft。----

const (
	dnsTimeoutMinMs = 1
	dnsTimeoutMaxMs = 60000
	tunMTUMin       = 1280
	tunMTUMax       = 65535
)

var tunStackValues = map[string]bool{"auto": true, "system": true, "gvisor": true, "mixed": true}

// LogFn 告警回调（TS log(level, message)）。
type LogFn func(level, message string)

func noopLog(_, _ string) {}

// jsNum：JS 模板插值数字/值格式化（告警文案同文）。
func jsNum(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprintf("%v", v)
	}
}

func lowerStr(v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	return strings.ToLower(s), true
}

// ValidateUserConfig：canonical 迁移 + 校验。返回 error 等价 TS throw（消息同文）。
func ValidateUserConfig(config map[string]any, log LogFn) error {
	if log == nil {
		log = noopLog
	}
	if config == nil {
		return errors.New("Config is null or undefined")
	}

	// mixed-only 迁移 + 治理
	{
		mp, present := config["mixedPort"]
		mpNum, mpIsNum := mp.(float64)
		needsMigration := !present || mp == nil || (mpIsNum && mpNum <= 0) || (!mpIsNum && !truthy(mp))
		// TS `!config.mixedPort` 对 truthy 非数字（如字符串）为 false、`<= 0` 数字比较亦为 false → 跳过迁移。
		if !mpIsNum && mp != nil && truthy(mp) {
			needsMigration = false
		}
		if needsMigration {
			legacy := float64(0)
			hasLegacy := false
			if hp, ok := config["httpPort"].(float64); ok && hp > 0 && hp != 65533 {
				legacy = hp
				hasLegacy = true
			}
			if hasLegacy {
				config["mixedPort"] = legacy
			} else {
				config["mixedPort"] = float64(7890)
			}
		}
	}
	deleteKey(config, "httpPort")
	deleteKey(config, "socksPort")

	// 远程实例 feature 已移除 → 彻底清除死字段残留（含明文 secret）
	deleteKey(config, "remoteInstances")
	deleteKey(config, "activeInstanceId")

	// 控制端口：未设 → 9090；与 mixedPort 撞口 → 回退
	{
		cp, present := config["controlPort"]
		cpNum, cpIsNum := cp.(float64)
		if !present || cp == nil || (cpIsNum && cpNum <= 0) || (!cpIsNum && !truthy(cp)) {
			config["controlPort"] = float64(9090)
		}
		if config["controlPort"] == config["mixedPort"] {
			fallback := float64(9090)
			if mixed, ok := config["mixedPort"].(float64); ok && mixed == 9090 {
				fallback = 9091
			}
			log("warn", fmt.Sprintf("[ConfigManager] controlPort 与 mixedPort 撞口（%s），已改写为 %s",
				jsNum(config["mixedPort"]), jsNum(fallback)))
			config["controlPort"] = fallback
		}
	}

	// 旧版自定义规则迁移（必须先于 customRules 校验）
	if rules, ok := config["customRules"].([]any); ok && CustomRulesNeedMigration(rules) {
		migrated := MigrateCustomRules(rules)
		out := make([]any, len(migrated))
		for i, m := range migrated {
			out[i] = m
		}
		config["customRules"] = out
	}

	// 旧「排除进程」→ 自定义规则迁移
	if bp, ok := config["bypassProcesses"].([]any); ok && len(bp) > 0 {
		seen := map[string]bool{}
		values := []string{}
		for _, p := range bp {
			s := trimStr(p)
			if s == "" || seen[s] {
				continue
			}
			seen[s] = true
			values = append(values, s)
		}
		alreadyMigrated := false
		if rules, ok := config["customRules"].([]any); ok {
			for _, r := range rules {
				if m, ok := asMap(r); ok && m["id"] == "migrated_bypass_processes" {
					alreadyMigrated = true
					break
				}
			}
		}
		if len(values) > 0 && !alreadyMigrated {
			if _, ok := config["customRules"].([]any); !ok {
				config["customRules"] = []any{}
			}
			config["customRules"] = append(config["customRules"].([]any), map[string]any{
				"id":      "migrated_bypass_processes",
				"type":    "processName",
				"values":  stringsToAny(values),
				"action":  "direct",
				"enabled": true,
				"remarks": "排除进程（自动迁移）",
			})
		}
		config["bypassProcesses"] = []any{}
	}

	// subscriptions 校验 + 逐条 sanitize（TS 按真值判进入：null/空串/0 回落为空数组）
	if subsRaw, present := config["subscriptions"]; present && truthy(subsRaw) {
		subs, isArray := subsRaw.([]any)
		if !isArray {
			return errors.New("subscriptions must be an array")
		}
		dropped := 0
		kept := make([]any, 0, len(subs))
		for _, sub := range subs {
			m, ok := asMap(sub)
			good := ok && jsTruthyStr(m["id"]) && jsTruthyStr(m["name"]) && jsTruthyStr(m["url"])
			if !good {
				dropped++
				continue
			}
			kept = append(kept, sub)
		}
		config["subscriptions"] = kept
		if dropped > 0 {
			log("warn", fmt.Sprintf("[ConfigManager] 丢弃 %d 条非法订阅（缺 id/name/url）", dropped))
		}
	} else {
		config["subscriptions"] = []any{}
	}

	// nodeGroups 校验 + 逐条 sanitize（缺/重复 id、缺 name 剔除；falsy 值整块跳过、字段原样保留）
	if ngRaw, present := config["nodeGroups"]; present && truthy(ngRaw) {
		groups, isArray := ngRaw.([]any)
		if !isArray {
			deleteKey(config, "nodeGroups")
		} else {
			dropped := 0
			seenIDs := map[string]bool{}
			kept := make([]any, 0, len(groups))
			for _, g := range groups {
				m, ok := asMap(g)
				id, idok := "", false
				name, nameok := "", false
				if ok {
					id, idok = m["id"].(string)
					name, nameok = m["name"].(string)
				}
				if !ok || !idok || id == "" || !nameok || name == "" || seenIDs[id] {
					dropped++
					continue
				}
				seenIDs[id] = true
				kept = append(kept, g)
			}
			config["nodeGroups"] = kept
			if dropped > 0 {
				log("warn", fmt.Sprintf("[ConfigManager] 丢弃 %d 条非法自定义节点组（缺/重复 id 或缺 name）", dropped))
			}
		}
	}

	// servers 数组
	serversRaw, _ := config["servers"]
	servers, isArray := serversRaw.([]any)
	if !isArray {
		return errors.New("servers must be an array")
	}

	// 逐节点校验：结构性非法剔除而非 throw
	droppedServers := 0
	droppedCidrs := 0
	sanitizeCidrs := func(list any) (any, int) {
		arr, ok := list.([]any)
		if !ok {
			return list, 0
		}
		cleaned := make([]any, 0, len(arr))
		for _, c := range arr {
			s := trimStr(c)
			if IsValidIPCIDR(s) {
				cleaned = append(cleaned, s)
			}
		}
		return cleaned, len(arr) - len(cleaned)
	}
	sanitizeAllowInternet := func(m map[string]any) {
		if m == nil {
			return
		}
		if v, present := m["allowInternet"]; present {
			if _, ok := v.(bool); !ok {
				deleteKey(m, "allowInternet")
			}
		}
	}
	keptServers := make([]any, 0, len(servers))
	for _, srv := range servers {
		server, ok := asMap(srv)
		drop := func() {
			droppedServers++
		}
		if !ok {
			drop()
			continue
		}
		if !jsTruthyStr(server["id"]) || !jsTruthyStr(server["name"]) {
			drop()
			continue
		}
		protocolLower, protoIsStr := lowerStr(server["protocol"])
		if !protoIsStr || !isKnownProtocol(protocolLower) {
			drop()
			continue
		}
		if !isAccountBasedProtocol(protocolLower) && protocolLower != "custom" {
			if !jsTruthyStr(server["address"]) {
				drop()
				continue
			}
			port, portIsNum := server["port"].(float64)
			if !portIsNum || !isInteger(port) || port < 1 || port > 65535 {
				drop()
				continue
			}
		}
		if ProtocolRequirementError(server) != "" {
			drop()
			continue
		}
		// endpoint 节点 CIDR/地址 sanitize
		if wg, ok := asMap(server["wireguardSettings"]); ok {
			if la, present := wg["localAddress"]; present {
				if cleaned, dropped := sanitizeCidrs(la); true {
					droppedCidrs += dropped
					if _, isArr := cleaned.([]any); isArr {
						wg["localAddress"] = cleaned
					}
				}
			}
			if ai, present := wg["allowedIPs"]; present {
				cleaned, dropped := sanitizeCidrs(ai)
				droppedCidrs += dropped
				wg["allowedIPs"] = cleaned
			}
			sanitizeAllowInternet(wg)
		}
		if ts, ok := asMap(server["tailscaleSettings"]); ok {
			if r, present := ts["routes"]; present {
				cleaned, dropped := sanitizeCidrs(r)
				droppedCidrs += dropped
				ts["routes"] = cleaned
			}
			if ar, present := ts["advertiseRoutes"]; present {
				cleaned, dropped := sanitizeCidrs(ar)
				droppedCidrs += dropped
				ts["advertiseRoutes"] = cleaned
			}
			deleteKey(ts, "allowInternet")
		}
		keptServers = append(keptServers, server)
	}
	config["servers"] = keptServers
	if droppedServers > 0 {
		log("warn", fmt.Sprintf("[ConfigManager] 丢弃 %d 个结构非法节点（无 id/name、未知协议、缺 address/port 或协议必填缺失）", droppedServers))
	}
	if droppedCidrs > 0 {
		log("warn", fmt.Sprintf("[ConfigManager] 丢弃 %d 处非法 CIDR（endpoint allowedIPs/routes）", droppedCidrs))
	}

	// groupId 清洗：订阅节点剥除；失效组清除
	{
		validGroupIDs := map[string]bool{}
		if groups, ok := config["nodeGroups"].([]any); ok {
			for _, g := range groups {
				if m, ok := asMap(g); ok {
					if id, ok := m["id"].(string); ok {
						validGroupIDs[id] = true
					}
				}
			}
		}
		droppedGroupIDs := 0
		for _, srv := range keptServers {
			server := srv.(map[string]any)
			gid, present := server["groupId"]
			if !present {
				continue
			}
			gidStr, _ := gid.(string)
			if truthy(server["subscriptionId"]) || !validGroupIDs[gidStr] {
				droppedGroupIDs++
				deleteKey(server, "groupId")
			}
		}
		if droppedGroupIDs > 0 {
			log("warn", fmt.Sprintf("[ConfigManager] 清除 %d 个节点的失效分组归属（组已删除或节点属订阅），节点回落「手动添加」", droppedGroupIDs))
		}
	}

	// Tailscale 单节点硬限：保留第一个、丢弃其余
	{
		firstSeen := false
		droppedTS := 0
		kept := make([]any, 0, len(keptServers))
		for _, srv := range keptServers {
			server := srv.(map[string]any)
			if protocolOf(server) != "tailscale" {
				kept = append(kept, srv)
				continue
			}
			if !firstSeen {
				firstSeen = true
				kept = append(kept, srv)
				continue
			}
			droppedTS++
		}
		keptServers = kept
		config["servers"] = kept
		if droppedTS > 0 {
			log("warn", fmt.Sprintf("[ConfigManager] Tailscale 单节点硬限：丢弃 %d 个多余 Tailscale 节点（保留第一个）", droppedTS))
		}
	}

	// selectedServerId 校验 + sanitize（悬空/类型非法归 null）
	{
		sel, present := config["selectedServerId"]
		isNull := present && sel == nil
		if !isNull && !isDirectSelection(sel) {
			serverIDs := map[string]bool{}
			for _, srv := range keptServers {
				server := srv.(map[string]any)
				if id, ok := server["id"].(string); ok {
					serverIDs[id] = true
				}
			}
			if selStr, ok := sel.(string); !ok {
				log("warn", "[ConfigManager] selectedServerId 类型非法，归零为未选节点")
				config["selectedServerId"] = nil
			} else if !serverIDs[selStr] {
				log("warn", "[ConfigManager] selectedServerId 指向已不存在的节点（坏节点已剔除 / Tailscale 去重），归零为未选节点")
				config["selectedServerId"] = nil
			}
		}
	}

	// proxyMode
	{
		mode, isStr := lowerStr(config["proxyMode"])
		if !isStr || (mode != "global" && mode != "smart" && mode != "direct") {
			return errors.New("proxyMode must be global, smart, or direct")
		}
	}

	// proxyModeType 归一 camelCase 规范值
	{
		canonical := map[string]string{
			"systemproxy": "systemProxy",
			"tun":         "tun",
			"manual":      "manual",
		}
		mt, isStr := lowerStr(config["proxyModeType"])
		canon, ok := canonical[mt]
		if !isStr || !ok {
			return errors.New("proxyModeType must be systemProxy, tun, or manual")
		}
		config["proxyModeType"] = canon
	}

	// tunConfig
	{
		tunRaw, present := config["tunConfig"]
		if !present || !truthy(tunRaw) {
			return errors.New("tunConfig is required")
		}
		tun, _ := asMap(tunRaw)
		if tun == nil {
			tun = map[string]any{}
		}
		mtu := tun["mtu"]
		if mtu != "auto" {
			n, isNum := mtu.(float64)
			if !isNum || n < tunMTUMin || n > tunMTUMax {
				return fmt.Errorf("tunConfig.mtu must be 'auto' or a number between %d and %d", tunMTUMin, tunMTUMax)
			}
		}
		stack, _ := tun["stack"].(string)
		if !tunStackValues[stack] {
			return errors.New("tunConfig.stack must be auto, system, gvisor, or mixed")
		}
		if _, ok := tun["autoRoute"].(bool); !ok {
			return errors.New("tunConfig.autoRoute must be a boolean")
		}
		if _, ok := tun["strictRoute"].(bool); !ok {
			return errors.New("tunConfig.strictRoute must be a boolean")
		}

		// inboundExcludeCidrs sanitize（不 throw）
		if raw, present := tun["inboundExcludeCidrs"]; present {
			arr, isArr := raw.([]any)
			if !isArr {
				deleteKey(tun, "inboundExcludeCidrs")
			} else {
				cleaned := []string{}
				dropped := 0
				for _, c := range arr {
					s, ok := c.(string)
					if !ok {
						dropped++
						continue
					}
					n, valid := NormalizeTunExcludeCIDR(s)
					if !valid {
						dropped++
					} else {
						cleaned = append(cleaned, n)
					}
				}
				deduped := dedupeStrings(cleaned)
				if dropped > 0 {
					log("warn", fmt.Sprintf("[ConfigManager] tunConfig.inboundExcludeCidrs 剔除 %d 条非法/过宽网段（须合法 CIDR，不含 0.0.0.0/0 等过宽段）", dropped))
				}
				if len(deduped) > 0 {
					tun["inboundExcludeCidrs"] = stringsToAny(deduped)
				} else {
					deleteKey(tun, "inboundExcludeCidrs")
				}
			}
		}
	}

	// dnsTimeoutMs sanitize
	if dns, ok := asMap(config["dnsConfig"]); ok {
		if ms, present := dns["dnsTimeoutMs"]; present {
			n, isNum := ms.(float64)
			if !isNum || math.IsNaN(n) || math.IsInf(n, 0) || n < dnsTimeoutMinMs || n > dnsTimeoutMaxMs {
				deleteKey(dns, "dnsTimeoutMs")
				log("warn", fmt.Sprintf("[ConfigManager] 丢弃非法 dns.timeout（须 %d..%dms）: %s", dnsTimeoutMinMs, dnsTimeoutMaxMs, jsNum(ms)))
			} else if !isInteger(n) {
				dns["dnsTimeoutMs"] = math.Round(n)
			}
		}
	}

	// customRules 校验：一律告警不 throw
	if _, ok := config["customRules"].([]any); !ok {
		config["customRules"] = []any{}
	}
	{
		rules := config["customRules"].([]any)
		droppedRules := 0
		sanitizedIssues := 0
		kept := make([]any, 0, len(rules))
		for _, r := range rules {
			rule, ok := asMap(r)
			if !ok || !jsTruthyStr(rule["id"]) {
				droppedRules++
				continue
			}
			rt, _ := rule["type"].(string)
			if !isRuleTypeID(rt) {
				droppedRules++
				continue
			}
			values, valuesIsArr := rule["values"].([]any)
			action, _ := rule["action"].(string)
			_, enabledIsBool := rule["enabled"].(bool)
			if !valuesIsArr || (action != "proxy" && action != "direct" && action != "block") || !enabledIsBool {
				droppedRules++
				continue
			}
			strValues := make([]any, 0, len(values))
			for _, v := range values {
				if s, ok := v.(string); ok {
					strValues = append(strValues, s)
				}
			}
			rule["values"] = strValues
			for _, v := range strValues {
				s := v.(string)
				if strings.TrimSpace(s) != "" && !ValidateRuleValue(rt, s) {
					sanitizedIssues++
				}
			}
			// conditions/combineMode sanitize
			if condsRaw, present := rule["conditions"]; present {
				conds, isArr := condsRaw.([]any)
				if !isArr {
					sanitizedIssues++
					deleteKey(rule, "conditions")
				} else {
					cleaned := []map[string]any{}
					for _, cond := range conds {
						cm, ok := asMap(cond)
						if !ok {
							sanitizedIssues++
							continue
						}
						ct, _ := cm["type"].(string)
						if !isRuleTypeID(ct) {
							sanitizedIssues++
							continue
						}
						cvalsRaw, _ := cm["values"].([]any)
						vals := make([]any, 0, len(cvalsRaw))
						for _, v := range cvalsRaw {
							if s, ok := v.(string); ok {
								vals = append(vals, s)
							}
						}
						if len(vals) == 0 {
							sanitizedIssues++
							continue
						}
						for _, v := range vals {
							s := v.(string)
							if strings.TrimSpace(s) != "" && !ValidateRuleValue(ct, s) {
								sanitizedIssues++
							}
						}
						cleaned = append(cleaned, map[string]any{"type": ct, "values": vals})
					}
					if len(cleaned) == 0 {
						deleteKey(rule, "conditions")
					} else {
						out := make([]any, len(cleaned))
						for i, c := range cleaned {
							out[i] = c
						}
						rule["conditions"] = out
						// 镜像同步：type/values = 首条件
						rule["type"] = cleaned[0]["type"]
						vals := cleaned[0]["values"].([]any)
						cp := make([]any, len(vals))
						copy(cp, vals)
						rule["values"] = cp
					}
				}
			}
			if cm, present := rule["combineMode"]; present {
				if cm != "and" && cm != "or" {
					sanitizedIssues++
					deleteKey(rule, "combineMode")
				}
			}
			kept = append(kept, rule)
		}
		config["customRules"] = kept
		if droppedRules > 0 {
			log("warn", fmt.Sprintf("[ConfigManager] 丢弃 %d 条非法规则", droppedRules))
		}
		if sanitizedIssues > 0 {
			log("warn", fmt.Sprintf("[ConfigManager] 清洗 %d 处规则非法字段（已保留/重置默认）", sanitizedIssues))
		}
	}

	// 布尔字段
	if _, ok := config["autoStart"].(bool); !ok {
		return errors.New("autoStart must be a boolean")
	}
	if v, present := config["silentStart"]; present {
		if _, ok := v.(bool); !ok {
			return errors.New("silentStart must be a boolean")
		}
	} else {
		config["silentStart"] = false
	}
	// language：非 string/空串删（sanitize 不 throw）
	if v, present := config["language"]; present {
		if s, ok := v.(string); !ok || s == "" {
			log("warn", "language must be a non-empty string; removing invalid value")
			deleteKey(config, "language")
		}
	}
	if v, present := config["appRoutingEnabled"]; present {
		if _, ok := v.(bool); !ok {
			log("warn", "appRoutingEnabled must be a boolean; resetting to default (disabled)")
			deleteKey(config, "appRoutingEnabled")
		}
	}
	if v, present := config["singboxDashboard"]; present {
		if _, ok := v.(bool); !ok {
			log("warn", "singboxDashboard must be a boolean; dropping it (falls back to disabled)")
			deleteKey(config, "singboxDashboard")
		}
	}
	if v, present := config["singboxDashboardUrl"]; present {
		if s, ok := v.(string); !ok || strings.TrimSpace(s) == "" {
			deleteKey(config, "singboxDashboardUrl")
		} else {
			config["singboxDashboardUrl"] = strings.TrimSpace(s)
		}
	}
	if _, ok := config["autoConnect"].(bool); !ok {
		return errors.New("autoConnect must be a boolean")
	}
	if _, ok := config["minimizeToTray"].(bool); !ok {
		return errors.New("minimizeToTray must be a boolean")
	}
	if v, present := config["hardwareAcceleration"]; present {
		if _, ok := v.(bool); !ok {
			log("warn", "hardwareAcceleration must be a boolean; resetting to default (enabled)")
			deleteKey(config, "hardwareAcceleration")
		}
	}
	if v, present := config["windowEffects"]; present {
		if _, ok := v.(bool); !ok {
			log("warn", "windowEffects must be a boolean; resetting to default (enabled)")
			deleteKey(config, "windowEffects")
		}
	}
	if v, present := config["autoLightweightMode"]; present {
		if _, ok := v.(bool); !ok {
			return errors.New("autoLightweightMode must be a boolean")
		}
	} else {
		config["autoLightweightMode"] = false
	}
	if v, present := config["rememberWindowSize"]; present {
		if _, ok := v.(bool); !ok {
			return errors.New("rememberWindowSize must be a boolean")
		}
	} else {
		config["rememberWindowSize"] = true
	}
	if _, present := config["interruptConnectionsOnSwitch"]; !present {
		config["interruptConnectionsOnSwitch"] = true
	}
	config["restartOnNodeChange"] = config["restartOnNodeChange"] == true

	// bypassProcesses 兼容
	if _, present := config["bypassProcesses"]; !present {
		config["bypassProcesses"] = []any{}
	}
	if _, ok := config["bypassProcesses"].([]any); !ok {
		return errors.New("bypassProcesses must be an array")
	}

	// 端口校验
	mp, mpIsNum := config["mixedPort"].(float64)
	if !mpIsNum || mp < 1 || mp > 65535 {
		return errors.New("mixedPort must be a number between 1 and 65535")
	}
	if v, present := config["controlPort"]; present {
		n, ok := v.(float64)
		if !ok || n < 1 || n > 65535 {
			return errors.New("controlPort must be a number between 1 and 65535")
		}
	}
	if v, present := config["socksPort"]; present {
		n, ok := v.(float64)
		if !ok || n < 1 || n > 65535 {
			return errors.New("socksPort must be a number between 1 and 65535")
		}
	}
	if v, present := config["httpPort"]; present {
		n, ok := v.(float64)
		if !ok || n < 1 || n > 65535 {
			return errors.New("httpPort must be a number between 1 and 65535")
		}
	}
	return nil
}
