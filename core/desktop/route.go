package desktop

// singbox-route-builder.ts 直译：buildRouteConfig 全量（sniff/探针/DNS 直连·劫持/节点排除/
// 网银 U盾/endpoint 强制路由/私网直连/自定义规则/应用分流/QUIC 阻断/geo rule_set/悬空剪枝）。

import (
	"fmt"
	"net/url"
	"strings"

	core "github.com/dsanying/shadowvpn-core"
)

var bootstrapDirectDNSIPs = []string{
	"223.5.5.5",
	"223.6.6.6",
	"1.12.12.12",
	"119.29.29.29",
	"119.28.28.28",
	"114.114.114.114",
}

var ukeyLocalDomains = []string{".microdone.cn"}

var googleKeywords = []string{"google", "gmail", "youtube", "gstatic", "googleapis", "googlevideo"}

// udp443RejectRule：QUIC(UDP/443) reject 规则工厂。
func udp443RejectRule(matcher map[string]any) map[string]any {
	m := map[string]any{}
	for k, v := range matcher {
		m[k] = v
	}
	m["network"] = []any{"udp"}
	m["port"] = []any{443}
	m["action"] = "reject"
	return m
}

var udp443MatcherExclude = map[string]bool{
	"action": true, "outbound": true, "network": true, "port": true, "port_range": true,
	"type": true, "mode": true, "rules": true,
}

func copyMatcher(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// buildRouteConfig：generateRouteConfig 直译。onDegraded 可 nil。
func buildRouteConfig(
	config *UserConfig,
	idToTagMap map[string]string,
	host *Host,
	pendingEndpoints []any,
	onDegraded func(),
) map[string]any {
	rules := []any{}
	proxyMode := proxyModeLower(config)
	region := effectiveRegionRouting(config)

	ruleTargetedServerIDs := collectRuleTargetedServerIDs(effectiveCustomRules(config), effectiveAppRules(config))

	// mesh 重叠 warn（layer-2 兜底）。
	meshCidrsForWarn := meshForcedRouteCidrs(meshForceRoutedServers(config.Servers, config.SelectedServerID, ruleTargetedServerIDs))
	if len(meshCidrsForWarn) > 0 {
		overlapping := map[string]bool{}
		overlapList := []string{}
		for _, rule := range effectiveCustomRules(config) {
			if !rule.Enabled {
				continue
			}
			for _, c := range ruleIpCidrs(rule) {
				if cidrOverlapsAny(c, meshCidrsForWarn) && !overlapping[c] {
					overlapping[c] = true
					overlapList = append(overlapList, c)
				}
			}
		}
		if len(overlapList) > 0 {
			sample := overlapList
			suffix := ""
			if len(sample) > 5 {
				sample = sample[:5]
				suffix = "…"
			}
			host.log("warn", fmt.Sprintf("%d 个自定义规则网段（%s%s）与组网(WG/Tailscale)路由段重叠：按优先级将覆盖组网路由，该段可能不走组网节点。如非有意请调整规则或组网配置。", len(overlapList), strings.Join(sample, ", "), suffix))
		}
	}

	selectedServerTag := "proxy-selector"

	// D4/D7：off-mesh 选中回退。
	exitFallback := meshSelectedExitFallsBackToDirect(config)
	userExitTag := selectedServerTag
	if exitFallback {
		userExitTag = "direct"
		host.log("warn", "选中的组网节点已关闭外网访问：外网流量已回退直连（具体网段仍经组网节点），如需经此节点全隧道请开启该节点「允许访问外网」")
	}

	browserDohKeywords := effectiveBrowserDohKeywords(config)
	blockProxyQuic := protectProxyQuic(config)
	proxyUdpRejectFor := func(matcher map[string]any) map[string]any {
		if !blockProxyQuic {
			return nil
		}
		return udp443RejectRule(matcher)
	}

	webrtcLeak := config.WebRTCLeakProtection
	if webrtcLeak == "" {
		webrtcLeak = "off"
	}

	// A. 嗅探。
	rules = append(rules, map[string]any{"action": "sniff"})
	if webrtcLeak != "off" {
		rules = append(rules, map[string]any{
			"network": []any{"udp"},
			"action":  "sniff",
			"sniffer": []any{"stun"},
			"timeout": "300ms",
		})
	}

	// A2. 出口 IP 探针钉死。
	if host.ProbeDirectPort > 0 && host.ProbeProxyPort > 0 {
		rules = append(rules,
			map[string]any{"inbound": []any{"probe-direct-in"}, "action": "route", "outbound": "direct"},
			map[string]any{"inbound": []any{"probe-proxy-in"}, "action": "route", "outbound": selectedServerTag},
		)
	}

	// A2b. 探测池钉死。
	for k := range host.ProbePoolPorts {
		rules = append(rules, map[string]any{
			"inbound":  []any{"probe-in-" + itoa(k)},
			"action":   "route",
			"outbound": "probe-selector-" + itoa(k),
		})
	}

	// A3. update-in 钉死。
	if host.UpdateInPort > 0 {
		out := userExitTag
		if proxyMode == "direct" {
			out = "direct"
		}
		rules = append(rules, map[string]any{
			"inbound":  []any{"update-in"},
			"action":   "route",
			"outbound": out,
		})
	}

	// 1. sing-box 核心进程直连。
	processNames := []any{"sing-box", "sing-box.exe"}
	hasEnterprise := false
	for _, s := range config.Servers {
		if s.EnterpriseSettings != nil {
			hasEnterprise = true
			break
		}
	}
	if hasEnterprise {
		processNames = append(processNames, "openconnect", "openconnect.exe", "enterprise-runtime", "enterprise-runtime.exe")
	}
	rules = append(rules, map[string]any{
		"process_name": processNames,
		"action":       "route",
		"outbound":     "direct",
	})

	// C. bootstrap DNS 直连（hijack-dns 之前）。
	customDomesticDNS := getCustomDomesticDnsEndpoint(config)
	ipCidrs := []string{}
	for _, ip := range bootstrapDirectDNSIPs {
		ipCidrs = append(ipCidrs, ip+"/32")
	}
	if customDomesticDNS != nil {
		if c := hostToExcludeCidr(customDomesticDNS.IP); c != "" {
			ipCidrs = append(ipCidrs, c)
		}
	}
	if host.LanResolverForDNS != "" {
		if c := hostToExcludeCidr(host.LanResolverForDNS); c != "" {
			ipCidrs = append(ipCidrs, c)
		}
	}
	for _, ip := range host.RaceUpstreamIps {
		if c := hostToExcludeCidr(ip); c != "" {
			ipCidrs = append(ipCidrs, c)
		}
	}
	ipCidrs = dedupe(ipCidrs)
	ports := []int{53, 443}
	if customDomesticDNS != nil {
		ports = append(ports, customDomesticDNS.Port)
	}
	ports = dedupeInts(ports)
	rules = append(rules, map[string]any{
		"ip_cidr":  strsToAnys(ipCidrs),
		"port":     intsToAnys(ports),
		"action":   "route",
		"outbound": "direct",
	})

	// D. DNS 劫持。
	rules = append(rules, map[string]any{
		"port":   []any{53},
		"action": "hijack-dns",
	})

	rules = append(rules, map[string]any{
		"process_name": strsToAnys([]string{
			"Surge", "Surge 4", "Surge 5", "Clash", "Clash for Windows", "ClashX", "ClashX Pro",
			"clash-meta", "Quantumult X", "sing-box", "sing-box.exe", "mDNSResponder", "apsd",
			"nsurlsessiond", "airportd", "syspolicyd", "trustd", "ocspd", "securityd", "taskgated",
			"findmydeviced", "cloudd",
		}),
		"action":   "route",
		"outbound": "direct",
	})

	final := userExitTag
	if proxyMode == "direct" {
		final = "direct"
	} else if proxyMode == "smart" && region.Enabled && region.Reverse {
		final = "direct"
	}
	routeConfig := map[string]any{
		"rules":                   rules,
		"find_process":            true,
		"default_domain_resolver": "dns-bootstrap",
		"auto_detect_interface":   true,
		"final":                   final,
	}

	// 浏览器 DoH 泄漏 reject。
	if len(browserDohKeywords) > 0 {
		rules = append(rules, map[string]any{
			"domain_keyword": strsToAnys(browserDohKeywords),
			"port":           []any{443, 853},
			"action":         "reject",
		})
	}

	// 节点域名/IP 排除（防回流）。
	{
		ipSet := map[string]bool{}
		ipList := []string{}
		domainSet := map[string]bool{}
		domainList := []string{}
		for _, s := range config.Servers {
			hosts := []string{}
			if s.Address != "" {
				hosts = append(hosts, s.Address)
			}
			if sn := tlsServerName(s); sn != "" {
				hosts = append(hosts, sn)
			}
			if s.EnterpriseSettings != nil && s.EnterpriseSettings.Gateway != "" {
				if u, err := url.Parse(s.EnterpriseSettings.Gateway); err == nil && u.Hostname() != "" {
					hosts = append(hosts, u.Hostname())
				}
			}
			for _, h := range hosts {
				if isIpv4Host(h) || isIpv6Host(h) {
					if cidr := hostToExcludeCidr(h); cidr != "" {
						if !ipSet[cidr] {
							ipSet[cidr] = true
							ipList = append(ipList, cidr)
						}
						continue
					}
				}
				if !domainSet[h] {
					domainSet[h] = true
					domainList = append(domainList, h)
				}
			}
		}
		if len(domainList) > 0 {
			suffixes := []any{}
			for _, d := range domainList {
				suffixes = append(suffixes, "."+d)
			}
			rules = append(rules, map[string]any{
				"domain":        strsToAnys(domainList),
				"domain_suffix": suffixes,
				"action":        "route",
				"outbound":      "direct",
			})
		}
		if len(ipList) > 0 {
			rules = append(rules, map[string]any{
				"ip_cidr":  strsToAnys(ipList),
				"action":   "route",
				"outbound": "direct",
			})
		}
	}

	// 0a. U盾本地伪域名 override_address。
	otherBankDomains := []string{}
	ukeySet := map[string]bool{}
	for _, d := range ukeyLocalDomains {
		ukeySet[d] = true
	}
	for _, d := range domesticBankAndStockDomains {
		if !ukeySet[d] {
			otherBankDomains = append(otherBankDomains, d)
		}
	}
	rules = append(rules, map[string]any{
		"domain_suffix":    strsToAnys(ukeyLocalDomains),
		"action":           "route",
		"outbound":         "direct",
		"override_address": "127.0.0.1",
	})

	// 0b. 其余银行/证券域名直连。
	if len(otherBankDomains) > 0 {
		rules = append(rules, map[string]any{
			"domain_suffix": strsToAnys(otherBankDomains),
			"action":        "route",
			"outbound":      "direct",
		})
	}

	// WebRTC 防泄露。
	if webrtcLeak == "proxy" && proxyMode != "direct" && len(config.Servers) > 0 {
		rules = append(rules, map[string]any{
			"protocol": "stun", "action": "route", "outbound": selectedServerTag,
		})
	} else if webrtcLeak == "block" {
		rules = append(rules, map[string]any{
			"protocol": "stun", "action": "reject",
		})
	}

	// #347 拨号前 resolve。
	if resolvesDestinationAhead(config) {
		rules = append(rules, map[string]any{"action": "resolve", "timeout": "5s"})
	}

	// 应用分流（精确进程身份在用户域名规则之前）。
	for _, appRule := range effectiveAppRules(config) {
		if !appRule.Enabled {
			continue
		}
		preset := getAppPreset(appRule.AppID, config.CustomAppPresets)
		if preset == nil {
			continue
		}
		for _, matcher := range applicationProcessMatchers(preset) {
			if appRule.Action == "proxy" {
				if reject := proxyUdpRejectFor(matcher); reject != nil {
					rules = append(rules, reject)
				}
			}
			entry := copyMatcher(matcher)
			if appRule.Action == "block" {
				entry["action"] = "reject"
			} else {
				entry["action"] = "route"
				if appRule.Action == "direct" {
					entry["outbound"] = "direct"
				} else {
					entry["outbound"] = "rule-sel-app-" + appRule.AppID
				}
			}
			rules = append(rules, entry)
		}
	}

	// 3. 自定义规则（仅 smart）。
	if proxyMode == "smart" {
		customRules, customRuleSets := buildCustomRules(
			effectiveCustomRules(config),
			idToTagMap,
			selectedServerTag,
			usesFakeIp(config),
			host,
			onDegraded,
		)
		for _, crAny := range customRules {
			cr, ok := crAny.(map[string]any)
			if !ok {
				rules = append(rules, crAny)
				continue
			}
			action, _ := cr["action"].(string)
			outbound, hasOutbound := cr["outbound"].(string)
			isProxyOut := action == "route" && hasOutbound && outbound != "direct"
			if isProxyOut && blockProxyQuic {
				if cr["type"] == "logical" {
					mode, _ := cr["mode"].(string)
					rules = append(rules, map[string]any{
						"action": "reject",
						"type":   "logical",
						"mode":   "and",
						"rules": []any{
							map[string]any{"type": "logical", "mode": mode, "rules": cr["rules"]},
							map[string]any{"network": []any{"udp"}, "port": []any{443}},
						},
					})
				} else {
					matcher := map[string]any{}
					for k, v := range cr {
						if !udp443MatcherExclude[k] && v != nil {
							matcher[k] = v
						}
					}
					if len(matcher) > 0 {
						rules = append(rules, udp443RejectRule(matcher))
					}
				}
			}
			rules = append(rules, cr)
		}

		if len(customRuleSets) > 0 {
			rs := getRuleSetList(routeConfig)
			rs = append(rs, customRuleSets...)
			routeConfig["rule_set"] = rs
		}

		// bypassProcesses 兼容兜底。
		if len(config.BypassProcesses) > 0 {
			rules = append(rules, map[string]any{
				"process_name": strsToAnys(config.BypassProcesses),
				"action":       "route",
				"outbound":     "direct",
			})
		}
	}

	// 0c. endpoint force-route。
	{
		emittedEndpointTags := map[string]bool{}
		for _, e := range pendingEndpoints {
			if m, ok := e.(map[string]any); ok {
				if t, ok := m["tag"].(string); ok {
					emittedEndpointTags[t] = true
				}
			}
		}
		claimedCidrs := map[string]bool{}
		forceRouteConflicts := 0
		for _, s := range config.Servers {
			tag := idToTagMap[s.ID]
			if tag == "" || !emittedEndpointTags[tag] {
				continue
			}
			if !shouldForceRouteSubnets(s, config.SelectedServerID, ruleTargetedServerIDs) {
				continue
			}
			proto := strings.ToLower(s.Protocol)
			usePreferredBy := !core.MeshNodeCarriesFullTunnel(s) && proto == "wireguard"
			if usePreferredBy {
				rules = append(rules, map[string]any{
					"preferred_by": []any{tag},
					"action":       "route",
					"outbound":     tag,
				})
				continue
			}
			cidrs := []string{}
			for _, c := range core.EndpointForcedRouteCIDRs(s) {
				if claimedCidrs[c] {
					forceRouteConflicts++
					continue
				}
				claimedCidrs[c] = true
				cidrs = append(cidrs, c)
			}
			if len(cidrs) > 0 {
				rules = append(rules, map[string]any{
					"ip_cidr":  strsToAnys(cidrs),
					"action":   "route",
					"outbound": tag,
				})
			}
		}
		if forceRouteConflicts > 0 {
			host.log("warn", fmt.Sprintf("%d 个 endpoint 路由段被多个节点重复声明，已按节点顺序去重（先声明者生效）", forceRouteConflicts))
		}
	}

	// 1. 私网直连（bypassLAN）。
	bypassLANEnabled := config.BypassLAN == nil || *config.BypassLAN
	if bypassLANEnabled {
		fakeipRanges := []string{}
		if usesFakeIp(config) {
			fakeipRanges = append(fakeipRanges, fakeipInet4Range)
			if config.EnableIPv6 {
				fakeipRanges = append(fakeipRanges, fakeipInet6Range)
			}
		}
		overlapping, bypassCidrs := partitionCidrsByOverlap(bypassLanCidrs(effectiveBypassLan(config)), fakeipRanges)
		if len(overlapping) > 0 {
			host.log("warn", fmt.Sprintf("旁路局域网清单含与 FakeIP 段(%s)相交的条目，已剔除以免假 IP 被当私网直连：%s", strings.Join(fakeipRanges, ", "), strings.Join(overlapping, ", ")))
		}
		if len(bypassCidrs) > 0 {
			rules = append(rules, map[string]any{
				"ip_cidr":  strsToAnys(bypassCidrs),
				"action":   "route",
				"outbound": "direct",
			})
		}
		if proxyMode != "direct" && host.validSRS(joinPath(host.runtimeRulesDir(), "geosite-private.srs")) {
			rules = append(rules, map[string]any{
				"rule_set": "geosite-private",
				"action":   "route",
				"outbound": "direct",
			})
		}
	}

	// ICMP 兜底。
	rules = append(rules, map[string]any{
		"network":  []any{"icmp"},
		"action":   "route",
		"outbound": "direct",
	})

	// DNS 死循环防范。
	rules = append(rules, map[string]any{
		"protocol": "dns",
		"action":   "route",
		"outbound": "direct",
	})

	rules = append(rules, map[string]any{
		"domain_suffix": []any{"doh.pub"},
		"action":        "route",
		"outbound":      "direct",
	})

	// 地区分流 geo 基线层（仅 smart + enabled）。
	if proxyMode == "smart" && region.Enabled {
		localGeo := localRegionGeo(region)
		foreignGeo := foreignRegionGeo(region)
		localOut := "direct"
		if region.Reverse {
			localOut = userExitTag
		}
		foreignOut := userExitTag
		if region.Reverse {
			foreignOut = "direct"
		}
		foreignToProxy := !region.Reverse
		localToProxy := region.Reverse

		pushForeign := func(matcher map[string]any) {
			if foreignToProxy && !exitFallback {
				if r := proxyUdpRejectFor(matcher); r != nil {
					rules = append(rules, r)
				}
			}
			entry := copyMatcher(matcher)
			entry["action"] = "route"
			entry["outbound"] = foreignOut
			rules = append(rules, entry)
		}
		if !region.Automatic {
			pushForeign(map[string]any{"domain_keyword": strsToAnys(googleKeywords)})
		}
		for _, tag := range foreignGeo {
			pushForeign(map[string]any{"rule_set": tag})
		}

		pushLocal := func(matcher map[string]any) {
			if localToProxy && !exitFallback {
				if r := proxyUdpRejectFor(matcher); r != nil {
					rules = append(rules, r)
				}
			}
			entry := copyMatcher(matcher)
			entry["action"] = "route"
			entry["outbound"] = localOut
			rules = append(rules, entry)
		}
		for _, tag := range localGeo.geosite {
			pushLocal(map[string]any{"rule_set": tag})
		}
		for _, tag := range localGeo.geoip {
			pushLocal(map[string]any{"rule_set": tag})
		}
	}

	// rule_set 定义注入（非 direct）。
	if proxyMode != "direct" {
		ruleSets := getRuleSetList(routeConfig)
		inactiveRegionGeoTags := map[string]bool{}
		for _, rid := range []string{"ir", "ru"} {
			if !region.Enabled || region.Region != rid {
				if g, ok := regionLocalGeo[rid]; ok {
					for _, t := range append(append([]string{}, g.geosite...), g.geoip...) {
						inactiveRegionGeoTags[t] = true
					}
				}
			}
		}
		for _, rs := range getLocalGeoRuleSets(config) {
			if inactiveRegionGeoTags[rs.tag] {
				continue
			}
			filePath := joinPath(host.runtimeRulesDir(), rs.fileName)
			if !host.validSRS(filePath) {
				continue
			}
			ruleSets = append(ruleSets, map[string]any{
				"tag":    rs.tag,
				"type":   "local",
				"format": "binary",
				"path":   filePath,
			})
		}
		routeConfig["rule_set"] = ruleSets
	}

	// automatic 模式 geoip-<country> 定义。
	if proxyMode == "smart" && region.Automatic && region.Enabled {
		for _, tag := range localRegionGeo(region).geoip {
			filePath := joinPath(host.runtimeRulesDir(), tag+".srs")
			if host.validSRS(filePath) {
				ruleSets := getRuleSetList(routeConfig)
				ruleSets = append(ruleSets, map[string]any{
					"tag":    tag,
					"type":   "local",
					"format": "binary",
					"path":   filePath,
				})
				routeConfig["rule_set"] = ruleSets
			}
		}
	}

	// 代理向 QUIC 兜底。
	if blockProxyQuic {
		rules = append(rules, udp443RejectRule(map[string]any{}))
	}

	// rule_set 按 tag 去重。
	{
		ruleSets := getRuleSetList(routeConfig)
		if len(ruleSets) > 0 {
			seenTags := map[string]bool{}
			kept := []any{}
			for _, rsAny := range ruleSets {
				if m, ok := rsAny.(map[string]any); ok {
					if t, ok := m["tag"].(string); ok {
						if seenTags[t] {
							continue
						}
						seenTags[t] = true
					}
				}
				kept = append(kept, rsAny)
			}
			routeConfig["rule_set"] = kept
		}
	}

	// fail-closed 悬空剪枝。注意：routeConfig["rules"] 须在剪枝前刷新——Go slice append 重分配，
	// 初始捕获的 slice header 已陈旧（TS 数组引用恒活，无此问题）。
	routeConfig["rules"] = rules
	{
		definedTags := map[string]bool{}
		for _, rsAny := range getRuleSetList(routeConfig) {
			if m, ok := rsAny.(map[string]any); ok {
				if t, ok := m["tag"].(string); ok {
					definedTags[t] = true
				}
			}
		}
		referenced := map[string]bool{}
		var collectRefs func(rs []any)
		collectRefs = func(rs []any) {
			for _, rAny := range rs {
				rule, ok := rAny.(map[string]any)
				if !ok {
					continue
				}
				if sub, ok := rule["rules"].([]any); ok {
					collectRefs(sub)
				}
				switch v := rule["rule_set"].(type) {
				case string:
					referenced[v] = true
				case []any:
					for _, t := range v {
						if ts, ok := t.(string); ok {
							referenced[ts] = true
						}
					}
				}
			}
		}
		collectRefs(rules)
		dangling := map[string]bool{}
		danglingList := []string{}
		for t := range referenced {
			if !definedTags[t] {
				dangling[t] = true
				danglingList = append(danglingList, t)
			}
		}
		if len(dangling) > 0 {
			applyRuleSetPrune(routeConfig, dangling)
			rules = routeConfigRules(routeConfig)
			host.log("warn", fmt.Sprintf("规则资源：%s 缺少本地副本，已跳过引用它的规则以避免代理启动失败（在「规则资源」页下载后自动恢复；应用分流仍按进程名生效）", strings.Join(danglingList, ", ")))
		}
	}

	routeConfig["rules"] = rules
	return routeConfig
}

func getRuleSetList(routeConfig map[string]any) []any {
	if rs, ok := routeConfig["rule_set"].([]any); ok {
		return rs
	}
	return []any{}
}

func routeConfigRules(routeConfig map[string]any) []any {
	if rs, ok := routeConfig["rules"].([]any); ok {
		return rs
	}
	return []any{}
}

func dedupeInts(items []int) []int {
	seen := map[int]bool{}
	out := []int{}
	for _, x := range items {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
