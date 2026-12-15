package desktop

// singbox-dns-builder.ts 直译：buildDnsConfig 全量（服务器/rules/final/strategy/reverse_mapping/
// fakeip/region 二分/bypassFakeIP 分桶/出口影子规则/用户规则投影/tailnet 按名解析/探测池键控规则）。

import (
	"fmt"
	"math"
	"strings"

	core "github.com/dsanying/shadowvpn-core"
)

const fakeipRewriteTTL = 60
const tsNameDNSTag = "dns-tailscale"

var internalDNSSuffixes = []string{".arpa", ".lan", ".home.arpa"}

var directPrivateAnswerCIDRs = []string{
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"100.64.0.0/10",
	"127.0.0.0/8",
	"169.254.0.0/16",
	"fc00::/7",
	"fe80::/10",
	"::1/128",
}

func withDotPrefix(d string) []string { return []string{d, "." + d} }

func flatDotPrefix(in []string) []any {
	out := []any{}
	for _, d := range in {
		out = append(out, d, "."+d)
	}
	return out
}

// buildDnsConfig：buildDnsConfig 全量直译。返回 dns 配置子树（map）。
func buildDnsConfig(
	config *UserConfig,
	selectedServerTag string,
	idToTagMap map[string]string,
	host *Host,
	pendingEndpoints []any,
) map[string]any {
	proxyMode := proxyModeLower(config)
	lanResolver := host.LanResolverForDNS // "" = 无

	// enterpriseResolver：smart 以外/direct 返回 nil；port 非法 nil。
	enterpriseResolver := func(tag string, id *string) map[string]any {
		if proxyMode == "direct" {
			return nil
		}
		var port int
		if id != nil {
			if node := findServer(config.Servers, *id); node != nil && node.EnterpriseSettings != nil {
				port = node.EnterpriseSettings.DNSPort
			}
		}
		if port > 0 && port <= 65535 {
			return map[string]any{"tag": tag, "type": "udp", "server": "127.0.0.1", "server_port": port}
		}
		return nil
	}

	type dnsCfg struct {
		domestic, foreign string
		optimisticCache   bool
		dnsTimeoutMs      *float64
	}
	userDNS := dnsCfg{
		domestic: "https://doh.pub/dns-query",
		foreign:  "https://dns.google/dns-query",
	}
	if config.DNSConfig != nil {
		userDNS.domestic = config.DNSConfig.DomesticDNS
		userDNS.foreign = config.DNSConfig.ForeignDNS
		userDNS.optimisticCache = config.DNSConfig.OptimisticCache
		userDNS.dnsTimeoutMs = config.DNSConfig.DNSTimeoutMs
	}

	enableFakeIP := usesFakeIPDesktop(config)
	resolveAhead := resolvesDestinationAhead(config)

	domestic := core.ParseDNSServerSpec(userDNS.domestic)
	if domestic == nil {
		if userDNS.domestic != "" {
			host.log("warn", `国内 DNS 无法解析，已回退默认 doh.pub: `+userDNS.domestic)
		}
		domestic = &core.ParsedDNSServerInfo{Type: "https", Server: "doh.pub", Port: 443, Path: "/dns-query", IsDomain: true}
	}
	foreign := core.ParseDNSServerSpec(userDNS.foreign)
	if foreign == nil {
		if userDNS.foreign != "" {
			host.log("warn", `境外 DNS 无法解析，已回退默认 dns.google: `+userDNS.foreign)
		}
		foreign = &core.ParsedDNSServerInfo{Type: "https", Server: "dns.google", Port: 443, Path: "/dns-query", IsDomain: true}
	}

	buildUserDNS := func(tag string, p *core.ParsedDNSServerInfo, detour string) map[string]any {
		m := map[string]any{
			"tag":         tag,
			"type":        p.Type,
			"server":      p.Server,
			"server_port": p.Port,
		}
		if p.Type == "https" {
			path := p.Path
			if path == "" {
				path = "/dns-query"
			}
			m["path"] = path
		}
		if p.IsDomain {
			m["domain_resolver"] = "dns-bootstrap"
		}
		if detour != "" {
			m["detour"] = detour
		}
		return m
	}

	dnsServers := []any{
		map[string]any{
			"tag": "dns-bootstrap", "type": "https", "server": "223.5.5.5", "server_port": 443, "path": "/dns-query",
		},
		map[string]any{
			"tag": "dns-node", "type": "https", "server": "1.12.12.12", "server_port": 443, "path": "/dns-query",
		},
		map[string]any{
			"tag": "dns-local", "type": "local",
		},
		buildUserDNS("dns-domestic", domestic, ""),
	}
	if er := enterpriseResolver("dns-remote", config.SelectedServerID); er != nil {
		dnsServers = append(dnsServers, er)
	} else {
		dnsServers = append(dnsServers, buildUserDNS("dns-remote", foreign, selectedServerTag))
	}

	for k := range host.ProbePoolPorts {
		dnsServers = append(dnsServers, map[string]any{
			"tag": "dns-probe-exit-" + itoa(k), "type": "https",
			"server": "223.5.5.5", "server_port": 443, "path": "/dns-query",
			"detour": "probe-selector-" + itoa(k),
		})
	}

	if host.ProbeProxyPort > 0 {
		dnsServers = append(dnsServers, map[string]any{
			"tag": "dns-probe-exit-proxy", "type": "https",
			"server": "223.5.5.5", "server_port": 443, "path": "/dns-query",
			"detour": selectedServerTag,
		})
	}

	if host.RaceServerPort > 0 && resolveNodeAheadEnabled(config) {
		dnsServers = append(dnsServers, map[string]any{
			"tag": dnsNodeRaceTag, "type": "udp", "server": "127.0.0.1", "server_port": host.RaceServerPort,
		})
	}

	// P6 局域网网关邻居解析（仅 linux/darwin）。
	if isSourceDeviceMatchSupported(host.Platform) && config.TunConfig != nil {
		seen := map[string]bool{}
		neighborDomains := []string{}
		for _, d := range config.TunConfig.NeighborDomains {
			nd := normalizeNeighborDomain(d)
			if nd != "" && !seen[nd] {
				seen[nd] = true
				neighborDomains = append(neighborDomains, nd)
			}
		}
		if len(neighborDomains) > 0 {
			for _, s := range dnsServers {
				if m, ok := s.(map[string]any); ok && m["tag"] == "dns-local" {
					m["neighbor_domain"] = strsToAnys(neighborDomains)
					host.log("info", `local DNS 邻居解析后缀: `+strings.Join(neighborDomains, ", "))
				}
			}
		}
	}

	if enableFakeIP {
		fakeipServer := map[string]any{
			"tag":         "fakeip",
			"type":        "fakeip",
			"inet4_range": fakeipInet4Range,
		}
		if config.EnableIPv6 {
			fakeipServer["inet6_range"] = fakeipInet6Range
		}
		dnsServers = append(dnsServers, fakeipServer)
	}

	if lanResolver != "" {
		dnsServers = append(dnsServers, map[string]any{
			"tag": "dns-lan", "type": "udp", "server": lanResolver, "server_port": 53,
		})
	}

	winLoopRisk := host.Platform == "win32" && config.ProxyModeType == "tun"
	internalResolverTag := "dns-local"
	if lanResolver != "" {
		internalResolverTag = "dns-lan"
	} else if winLoopRisk {
		internalResolverTag = "dns-domestic"
	}
	bankResolverTag := "dns-local"
	if winLoopRisk {
		bankResolverTag = "dns-domestic"
	}

	dnsConfig := map[string]any{
		"servers":  dnsServers,
		"rules":    []any{},
		"final":    "dns-domestic",
		"strategy": "ipv4_only",
	}
	if config.EnableIPv6 {
		dnsConfig["strategy"] = "prefer_ipv4"
	}
	if !enableFakeIP {
		dnsConfig["reverse_mapping"] = true
	}
	if userDNS.optimisticCache {
		dnsConfig["optimistic"] = true
	}
	if userDNS.dnsTimeoutMs != nil && *userDNS.dnsTimeoutMs > 0 && !math.IsNaN(*userDNS.dnsTimeoutMs) && !math.IsInf(*userDNS.dnsTimeoutMs, 0) {
		dnsConfig["timeout"] = fmt.Sprintf("%dms", int64(math.Round(*userDNS.dnsTimeoutMs)))
	}

	dnsRules := []any{}

	// directExitDnsRules：直连去向域名解析（split-horizon 内网修复三元组）。
	directExitDNSRules := func(matcher map[string]any, withQueryType bool) []any {
		out := []any{}
		merge := func(base map[string]any) map[string]any {
			m := map[string]any{}
			for k, v := range matcher {
				m[k] = v
			}
			for k, v := range base {
				m[k] = v
			}
			if withQueryType {
				m["query_type"] = []any{"A", "AAAA"}
			}
			return m
		}
		if lanResolver == "" {
			out = append(out, merge(map[string]any{
				"server": getDomesticResolverTag(config, "dns-domestic"),
			}))
			return out
		}
		out = append(out, merge(map[string]any{
			"action": "evaluate", "server": "dns-lan", "timeout": "2s",
		}))
		out = append(out, map[string]any{
			"match_response": true,
			"ip_cidr":        strsToAnys(directPrivateAnswerCIDRs),
			"action":         "respond",
		})
		out = append(out, merge(map[string]any{
			"server": getDomesticResolverTag(config, "dns-domestic"),
		}))
		return out
	}

	// rule1：全部节点域名（address + tlsSettings.serverName，滤 IP 字面量）真实解析。
	nodeDomainSet := map[string]bool{}
	nodeDomains := []string{}
	for _, s := range config.Servers {
		for _, d := range []string{s.Address, tlsServerName(s)} {
			if d != "" && !nodeDomainSet[d] {
				nodeDomainSet[d] = true
				nodeDomains = append(nodeDomains, d)
			}
		}
	}
	filtered := []string{}
	for _, d := range nodeDomains {
		if d != "" && !isIpv4Host(d) && !isIpv6Host(d) {
			filtered = append(filtered, d)
		}
	}
	if len(filtered) > 0 {
		host.log("info", fmt.Sprintf("DNS rule1 节点域名规则: %d 个域名", len(filtered)))
		suffixes := []any{}
		for _, d := range filtered {
			suffixes = append(suffixes, d, "."+d)
		}
		dnsRules = append(dnsRules, map[string]any{
			"domain":        strsToAnys(filtered),
			"domain_suffix": suffixes,
			"server":        getNodeResolverTag(config, "rule"),
		})
	}

	// bootstrap 域名（含用户自定义 DoH 域名）。
	bootstrapDomains := []string{"doh.pub", "dns.google", "cloudflare-dns.com", "one.one.one.one"}
	if domestic.IsDomain {
		bootstrapDomains = append(bootstrapDomains, domestic.Server)
	}
	if foreign.IsDomain {
		bootstrapDomains = append(bootstrapDomains, foreign.Server)
	}
	dnsRules = append(dnsRules, map[string]any{
		"domain": strsToAnys(core.Dedupe(bootstrapDomains)),
		"server": "dns-bootstrap",
	})

	// mDNS/内网反查/银行域名。
	if internalResolverTag == "dns-local" && bankResolverTag == "dns-local" {
		suffixes := append([]string{".local"}, internalDNSSuffixes...)
		suffixes = append(suffixes, domesticBankAndStockDomains...)
		dnsRules = append(dnsRules, map[string]any{
			"domain_suffix": strsToAnys(suffixes),
			"server":        "dns-local",
		})
	} else {
		dnsRules = append(dnsRules, map[string]any{
			"domain_suffix": []any{".local"},
			"server":        "dns-local",
		})
		dnsRules = append(dnsRules, map[string]any{
			"domain_suffix": strsToAnys(domesticBankAndStockDomains),
			"server":        bankResolverTag,
		})
		dnsRules = append(dnsRules, map[string]any{
			"domain_suffix": strsToAnys(internalDNSSuffixes),
			"server":        internalResolverTag,
		})
	}

	// region 派生量（fakeip 影子规则 / fake-ip-filter / 出口影子 / R1 共用）。
	fakeipRegion := effectiveRegionRouting(config)
	fakeipSplitActive := proxyMode == "smart" && fakeipRegion.Enabled
	fakeipLocalGeo := []string{}
	if enableFakeIP {
		for _, tag := range localRegionGeo(fakeipRegion).geosite {
			if host.validSRS(joinPath(host.runtimeRulesDir(), builtinFileName(tag))) {
				fakeipLocalGeo = append(fakeipLocalGeo, tag)
			}
		}
	}
	fakeipLocalResolver := getDomesticResolverTag(config, "dns-domestic")
	if fakeipRegion.Reverse {
		fakeipLocalResolver = "dns-remote"
	}
	fakeipFallthroughResolver := "dns-remote"
	if fakeipSplitActive && fakeipRegion.Reverse {
		fakeipFallthroughResolver = "dns-domestic"
	}

	pushAutomaticCountryDNS := func() {
		if !fakeipSplitActive || !fakeipRegion.Automatic {
			return
		}
		geo := localRegionGeo(fakeipRegion).geoip
		if len(geo) == 0 {
			return
		}
		tag := geo[0]
		if tag == "" || !host.validSRS(joinPath(host.runtimeRulesDir(), tag+".srs")) {
			return
		}
		dnsRules = append(dnsRules,
			map[string]any{
				"query_type": []any{"A", "AAAA"},
				"action":     "evaluate",
				"server":     getDomesticResolverTag(config, "dns-domestic"),
				"timeout":    "2s",
			},
			map[string]any{
				"match_response": true,
				"rule_set":       tag,
				"action":         "respond",
			},
		)
	}

	// fake-ip-filter 默认清单。
	fakeIPFilterEnabled := config.FakeIPFilter == nil || *config.FakeIPFilter
	if enableFakeIP && fakeIPFilterEnabled {
		if config.FakeIPFilterList == nil {
			dnsRules = append(dnsRules, map[string]any{
				"domain": strsToAnys(fakeipFilterCaptiveDomains),
				"server": internalResolverTag,
			})
			ntpSuffixes := []any{}
			for _, d := range fakeipFilterNtpSuffixes {
				ntpSuffixes = append(ntpSuffixes, strsToAnys(withDotPrefix(d))...)
			}
			dnsRules = append(dnsRules, map[string]any{
				"domain_suffix":  ntpSuffixes,
				"domain_keyword": strsToAnys(fakeipFilterNtpStunKeywords),
				"server":         "dns-domestic",
			})
		} else {
			captiveSet := map[string]bool{}
			for _, d := range fakeipFilterCaptiveDomains {
				captiveSet[d] = true
			}
			captive := []string{}
			others := []string{}
			for _, d := range config.FakeIPFilterList {
				if captiveSet[d] {
					captive = append(captive, d)
				} else {
					others = append(others, d)
				}
			}
			if len(captive) > 0 {
				dnsRules = append(dnsRules, map[string]any{
					"domain": strsToAnys(captive),
					"server": internalResolverTag,
				})
			}
			if len(others) > 0 {
				otherSuffixes := []any{}
				for _, d := range others {
					otherSuffixes = append(otherSuffixes, strsToAnys(withDotPrefix(d))...)
				}
				if proxyMode == "direct" {
					dnsRules = append(dnsRules, map[string]any{
						"domain_suffix": otherSuffixes,
						"server":        "dns-domestic",
					})
				} else {
					if fakeipSplitActive && len(fakeipLocalGeo) > 0 {
						dnsRules = append(dnsRules, map[string]any{
							"domain_suffix": otherSuffixes,
							"rule_set":      ruleSetValue(fakeipLocalGeo),
							"server":        fakeipLocalResolver,
						})
					}
					dnsRules = append(dnsRules, map[string]any{
						"domain_suffix": otherSuffixes,
						"server":        fakeipFallthroughResolver,
					})
				}
			}
			dnsRules = append(dnsRules, map[string]any{
				"domain_keyword": strsToAnys(fakeipFilterNtpStunKeywords),
				"server":         "dns-domestic",
			})
		}
	}

	// bypassFakeIP 分桶。
	dnsCustomRules := effectiveCustomRules(config)
	if len(dnsCustomRules) > 0 && enableFakeIP {
		type bucket struct {
			domains  []string
			suffixes []string
			keywords []string
			dnsTags  []string
		}
		viaProxy := &bucket{}
		viaDirect := &bucket{}
		externalize := proxyMode != "direct"
		for _, rule := range dnsCustomRules {
			if !rule.Enabled || !rule.BypassFakeIP {
				continue
			}
			b := viaDirect
			if rule.Action == "proxy" {
				b = viaProxy
			}
			if externalize {
				plan := planCustomRule(rule)
				if plan.kind != "inline" && plan.dnsRules != nil {
					base := customRuleFileBase(rule.ID)
					if host.customRuleFileExists(base + ".dns.json") {
						tag := base + "-dns"
						found := false
						for _, t := range b.dnsTags {
							if t == tag {
								found = true
							}
						}
						if !found {
							b.dnsTags = append(b.dnsTags, tag)
						}
						continue
					}
				}
			}
			for _, cond := range core.RuleConditions(rule) {
				vals := trimVals(cond.Values)
				if len(vals) == 0 {
					continue
				}
				switch cond.Type {
				case "domain":
					b.domains = append(b.domains, vals...)
				case "domainSuffix":
					for _, d := range vals {
						b.suffixes = append(b.suffixes, strings.TrimPrefix(d, "*."))
					}
				case "domainKeyword":
					b.keywords = append(b.keywords, vals...)
				}
			}
		}
		pushBypassBucket := func(b *bucket, server string) {
			if len(b.domains) > 0 || len(b.suffixes) > 0 || len(b.keywords) > 0 {
				m := map[string]any{"server": server}
				if len(b.domains) > 0 {
					m["domain"] = strsToAnys(b.domains)
				}
				if len(b.suffixes) > 0 {
					m["domain_suffix"] = flatDotPrefix(b.suffixes)
				}
				if len(b.keywords) > 0 {
					m["domain_keyword"] = strsToAnys(b.keywords)
				}
				dnsRules = append(dnsRules, m)
			}
			if len(b.dnsTags) > 0 {
				dnsRules = append(dnsRules, map[string]any{
					"rule_set": strsToAnys(b.dnsTags),
					"server":   server,
				})
			}
		}
		pushBypassBucket(viaProxy, "dns-remote")
		pushBypassBucket(viaDirect, "dns-bootstrap")
	}

	// #347 出口影子规则。
	projectedRuleIDs := map[string]bool{}
	pushDirectExitShadowRules := func() {
		directDomains := []string{}
		directSuffixes := []string{}
		directKeywords := []string{}
		for _, rule := range dnsCustomRules {
			if !rule.Enabled || rule.Action != "direct" {
				continue
			}
			if projectedRuleIDs[rule.ID] {
				continue
			}
			for _, cond := range core.RuleConditions(rule) {
				vals := trimVals(cond.Values)
				if len(vals) == 0 {
					continue
				}
				switch cond.Type {
				case "domain":
					directDomains = append(directDomains, vals...)
				case "domainSuffix":
					for _, d := range vals {
						directSuffixes = append(directSuffixes, strings.TrimPrefix(d, "*."))
					}
				case "domainKeyword":
					directKeywords = append(directKeywords, vals...)
				}
			}
		}
		if len(directDomains) > 0 || len(directSuffixes) > 0 || len(directKeywords) > 0 {
			matcher := map[string]any{}
			if len(directDomains) > 0 {
				matcher["domain"] = strsToAnys(directDomains)
			}
			if len(directSuffixes) > 0 {
				matcher["domain_suffix"] = flatDotPrefix(directSuffixes)
			}
			if len(directKeywords) > 0 {
				matcher["domain_keyword"] = strsToAnys(directKeywords)
			}
			dnsRules = append(dnsRules, directExitDNSRules(matcher, true)...)
		}
	}

	// 用户自定义规则 DNS 投影。
	hasUserRuleDNSProjection := false
	for _, rule := range dnsCustomRules {
		if len(rule.Applications) > 0 || rule.Type == "processPathRegex" {
			hasUserRuleDNSProjection = true
			break
		}
	}
	userRuleDNSQueryTypes := map[string]bool{
		"domain": true, "domainSuffix": true, "domainKeyword": true, "domainRegex": true,
		"processName": true, "processPath": true, "processPathRegex": true,
	}
	dnsServerHasTag := func(tag string) bool {
		for _, s := range dnsServers {
			if m, ok := s.(map[string]any); ok && m["tag"] == tag {
				return true
			}
		}
		return false
	}
	emitCustomRuleDNSRules := func(part string, withQueryType bool) {
		for _, rule := range dnsCustomRules {
			if !rule.Enabled {
				continue
			}
			if part != "all" {
				if part == "block" && rule.Action != "block" {
					continue
				}
				if part == "routed" && rule.Action == "block" {
					continue
				}
			}
			conditions := core.RuleConditions(rule)
			bad := false
			for _, c := range conditions {
				if !userRuleDNSQueryTypes[c.Type] {
					bad = true
					break
				}
			}
			if bad {
				continue
			}
			matchers := []map[string]any{}
			allOK := len(conditions) > 0
			for _, c := range conditions {
				f := core.CondMatcherFields(c)
				if f == nil {
					allOK = false
					break
				}
				matchers = append(matchers, f)
			}
			if !allOK {
				continue
			}
			var matcher map[string]any
			if len(matchers) == 1 {
				matcher = matchers[0]
			} else {
				mode := "or"
				if rule.CombineMode != nil {
					mode = *rule.CombineMode
				}
				rs := []any{}
				for _, m := range matchers {
					rs = append(rs, m)
				}
				matcher = map[string]any{"type": "logical", "mode": mode, "rules": rs}
			}
			if part == "block" {
				entry := map[string]any{}
				for k, v := range matcher {
					entry[k] = v
				}
				entry["action"] = "reject"
				dnsRules = append(dnsRules, entry)
				continue
			}
			if rule.Action == "direct" {
				dnsRules = append(dnsRules, directExitDNSRules(matcher, withQueryType)...)
				projectedRuleIDs[rule.ID] = true
				continue
			}
			server := "dns-rule-" + rule.ID
			if rule.Action == "proxy" && !dnsServerHasTag(server) {
				dnsServers = append(dnsServers, buildUserDNS(server, foreign, "rule-sel-"+rule.ID))
			}
			entry := map[string]any{}
			for k, v := range matcher {
				entry[k] = v
			}
			if withQueryType {
				entry["query_type"] = []any{"A", "AAAA"}
			}
			entry["server"] = server
			dnsRules = append(dnsRules, entry)
			projectedRuleIDs[rule.ID] = true
		}
	}
	if hasUserRuleDNSProjection {
		if enableFakeIP {
			emitCustomRuleDNSRules("block", false)
		} else {
			emitCustomRuleDNSRules("all", false)
		}
	}

	// 应用分流 DNS 规则。
	for _, rule := range effectiveAppRules(config) {
		if !rule.Enabled {
			continue
		}
		preset := getAppPreset(rule.AppID, config.CustomAppPresets)
		if preset == nil {
			continue
		}
		matchers := applicationProcessMatchers(preset)
		if len(matchers) == 0 {
			continue
		}
		if rule.Action == "direct" {
			for _, matcher := range matchers {
				dnsRules = append(dnsRules, directExitDNSRules(matcher, false)...)
			}
			continue
		}
		server := "dns-app-" + rule.AppID
		if rule.Action == "proxy" && !dnsServerHasTag(server) {
			erp := enterpriseResolver(server, ruleEnterpriseTarget(rule, config))
			if erp != nil {
				dnsServers = append(dnsServers, erp)
			} else {
				dnsServers = append(dnsServers, buildUserDNS(server, foreign, "rule-sel-app-"+rule.AppID))
			}
		}
		for _, matcher := range matchers {
			entry := map[string]any{}
			for k, v := range matcher {
				entry[k] = v
			}
			if rule.Action == "block" {
				entry["action"] = "reject"
			} else {
				entry["server"] = server
			}
			dnsRules = append(dnsRules, entry)
		}
	}

	// enterprise 资源名镜像（smart 模式）。
	if proxyMode == "smart" {
		resolvers := map[string]string{}
		for _, node := range config.Servers {
			port := 0
			if node.EnterpriseSettings != nil {
				port = node.EnterpriseSettings.DNSPort
			}
			if port < 1 || port > 65535 {
				continue
			}
			tag := "dns-enterprise-" + node.ID
			dnsServers = append(dnsServers, map[string]any{
				"tag": tag, "type": "udp", "server": "127.0.0.1", "server_port": port,
			})
			resolvers[node.ID] = tag
		}
		if len(resolvers) > 0 {
			for _, rule := range effectiveCustomRules(config) {
				if !rule.Enabled || len(ruleConditionsRaw(rule)) > 1 {
					continue
				}
				var key string
				switch rule.Type {
				case "domain":
					key = "domain"
				case "domainSuffix":
					key = "domain_suffix"
				}
				if key == "" || len(rule.Values) == 0 {
					continue
				}
				resolver := "dns-remote"
				if rule.Action == "direct" {
					resolver = "dns-domestic"
				} else {
					target := ""
					if rule.TargetServerID != nil {
						target = *rule.TargetServerID
					} else if config.SelectedServerID != nil {
						target = *config.SelectedServerID
					}
					if r, ok := resolvers[target]; ok {
						resolver = r
					}
				}
				entry := map[string]any{key: strsToAnys(rule.Values)}
				if rule.Action == "block" {
					entry["action"] = "reject"
				} else {
					entry["server"] = resolver
				}
				dnsRules = append(dnsRules, entry)
			}
		}
	}

	// smart/global 模式 DNS 规则主体。
	if proxyMode == "smart" || proxyMode == "global" {
		if enableFakeIP {
			dnsRules = append(dnsRules, map[string]any{
				"query_type":  []any{"A", "AAAA"},
				"server":      "fakeip",
				"rewrite_ttl": fakeipRewriteTTL,
			})
			if hasUserRuleDNSProjection {
				emitCustomRuleDNSRules("routed", true)
			}
			if resolveAhead {
				pushDirectExitShadowRules()
			}
			pushAutomaticCountryDNS()
			if fakeipSplitActive && len(fakeipLocalGeo) > 0 {
				dnsRules = append(dnsRules, map[string]any{
					"query_type": []any{"A", "AAAA"},
					"rule_set":   ruleSetValue(fakeipLocalGeo),
					"server":     fakeipLocalResolver,
				})
			}
			dnsRules = append(dnsRules, map[string]any{
				"query_type": []any{"A", "AAAA"},
				"server":     fakeipFallthroughResolver,
			})
		} else {
			if proxyMode == "smart" {
				region := effectiveRegionRouting(config)
				localGeo := []string{}
				for _, tag := range localRegionGeo(region).geosite {
					if host.validSRS(joinPath(host.runtimeRulesDir(), builtinFileName(tag))) {
						localGeo = append(localGeo, tag)
					}
				}
				localResolver := getDomesticResolverTag(config, "dns-domestic")
				if region.Reverse {
					localResolver = "dns-remote"
				}
				fallthroughResolver := "dns-remote"
				if region.Reverse {
					fallthroughResolver = "dns-domestic"
				}
				if resolveAhead {
					pushDirectExitShadowRules()
				}
				pushAutomaticCountryDNS()
				if len(localGeo) > 0 {
					dnsRules = append(dnsRules, map[string]any{
						"rule_set": ruleSetValue(localGeo),
						"server":   localResolver,
					})
				}
				dnsRules = append(dnsRules, map[string]any{
					"server": fallthroughResolver,
				})
				if region.Enabled && region.Reverse {
					dnsConfig["final"] = "dns-remote"
				}
			} else {
				dnsRules = append(dnsRules, map[string]any{
					"query_type": []any{"A", "AAAA"},
					"server":     "dns-remote",
				})
			}
		}
	}

	// P4b tailnet 按名解析。
	emittedTags := map[string]bool{}
	for _, e := range pendingEndpoints {
		if m, ok := e.(map[string]any); ok {
			if t, ok := m["tag"].(string); ok {
				emittedTags[t] = true
			}
		}
	}
	var tsResolveNode *ServerConfig
	tsCandidates := []ServerConfig{}
	for _, s := range config.Servers {
		if strings.ToLower(s.Protocol) == "tailscale" && s.TailscaleSettings != nil &&
			s.TailscaleSettings.ResolveByName && emittedTags[idToTagMap[s.ID]] {
			tsCandidates = append(tsCandidates, s)
		}
	}
	if len(tsCandidates) > 0 {
		tsResolveNode = &tsCandidates[0]
		if config.SelectedServerID != nil {
			for i := range tsCandidates {
				if tsCandidates[i].ID == *config.SelectedServerID {
					tsResolveNode = &tsCandidates[i]
					break
				}
			}
		}
	}
	if tsResolveNode != nil {
		epTag := idToTagMap[tsResolveNode.ID]
		if epTag != "" {
			server := map[string]any{
				"tag":                  tsNameDNSTag,
				"type":                 "tailscale",
				"endpoint":             epTag,
				"accept_search_domain": true,
			}
			if tsResolveNode.TailscaleSettings.AcceptDefaultResolvers {
				server["accept_default_resolvers"] = true
			}
			dnsServers = append(dnsServers, server)
			preferred := map[string]any{
				"preferred_by": []any{tsNameDNSTag},
				"action":       "route",
				"server":       tsNameDNSTag,
			}
			dnsRules = append([]any{preferred}, dnsRules...)
			host.log("info", `Tailscale 按名解析已启用：tailnet 名 → `+tsNameDNSTag+`(endpoint=`+epTag+`)`)
		} else {
			host.log("warn", "Tailscale 按名解析已开启，但未能定位选中节点的 endpoint tag，已跳过")
		}
	}

	// §15 探测池 inbound 键控规则（unshift 最前）。
	if len(host.ProbePoolPorts) > 0 {
		probeRules := []any{}
		for k := range host.ProbePoolPorts {
			probeRules = append(probeRules, map[string]any{
				"inbound":       []any{"probe-in-" + itoa(k)},
				"query_type":    []any{"A", "AAAA"},
				"action":        "route",
				"server":        "dns-probe-exit-" + itoa(k),
				"disable_cache": true,
			})
		}
		dnsRules = append(probeRules, dnsRules...)
	}

	if host.ProbeProxyPort > 0 {
		dnsRules = append([]any{map[string]any{
			"inbound":       []any{"probe-proxy-in"},
			"query_type":    []any{"A", "AAAA"},
			"action":        "route",
			"server":        "dns-probe-exit-proxy",
			"disable_cache": true,
		}}, dnsRules...)
	}

	dnsConfig["servers"] = dnsServers
	dnsConfig["rules"] = dnsRules
	return dnsConfig
}

// ruleSetValue：单 tag → 标量字符串（保 cn 逐字节）；多 tag → 数组。
func ruleSetValue(tags []string) any {
	if len(tags) == 1 {
		return tags[0]
	}
	return strsToAnys(tags)
}

func tlsServerName(s ServerConfig) string {
	if s.TLSSettings != nil && s.TLSSettings.ServerName != nil {
		return *s.TLSSettings.ServerName
	}
	return ""
}

func resolveNodeAheadEnabled(config *UserConfig) bool {
	if config.DNSConfig != nil && config.DNSConfig.ResolveNodeDomainsAhead != nil {
		return *config.DNSConfig.ResolveNodeDomainsAhead
	}
	return true
}

// ruleEnterpriseTarget：app rule 的 enterpriseResolver 目标（targetServerId ?? selectedServerId）。
func ruleEnterpriseTarget(rule AppRule, config *UserConfig) *string {
	if rule.TargetServerID != nil {
		return rule.TargetServerID
	}
	return config.SelectedServerID
}

// ruleConditionsRaw：单条件快捷判定用（enterprise 镜像逻辑需 legacy 单条件形态）。
func ruleConditionsRaw(rule Rule) []RuleCondition {
	return core.RuleConditions(rule)
}

// usesFakeIPDesktop：RUNTIME_POLICY.fakeIp 恒 true（桌面端运行时策略，legacy 字段不覆盖）。
func usesFakeIPDesktop(config *UserConfig) bool {
	return true
}

func builtinFileName(tag string) string {
	switch tag {
	case "geosite-cn":
		return "geosite-cn.srs"
	case "geosite-geolocation-!cn":
		return "geosite-geolocation-!cn.srs"
	case "geoip-cn":
		return "geoip-cn.srs"
	case "geosite-private":
		return "geosite-private.srs"
	}
	return tag + ".srs"
}
