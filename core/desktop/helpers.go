package desktop

// singbox-config-helpers.ts 直译：config-gen 共享纯 helper。

import (
	"strings"

	core "github.com/dsanying/shadowvpn-core"
)

// 内置出站/inbound 保留 tag（撞名致 sing-box tag 冲突 FATAL，去重时预占）。
var reservedOutboundTags = []string{
	"proxy-selector",
	"direct",
	"block",
	"direct-loopback",
	"probe-direct-in",
	"probe-proxy-in",
}

// buildIdToTagMap：serverId → 唯一 tag（=节点显示名，撞名/撞保留 tag 追加 (n)）。
func buildIdToTagMap(servers []ServerConfig) map[string]string {
	idToTagMap := map[string]string{}
	usedTags := map[string]bool{}
	for _, t := range reservedOutboundTags {
		usedTags[t] = true
	}
	for _, s := range servers {
		baseTag := strings.TrimSpace(s.Name)
		if baseTag == "" {
			baseTag = "未命名节点"
		}
		tag := baseTag
		count := 1
		for usedTags[tag] {
			tag = baseTag + " (" + itoa(count) + ")"
			count++
		}
		usedTags[tag] = true
		idToTagMap[s.ID] = tag
	}
	return idToTagMap
}

// 国内常见网银 U盾插件及本地证券/炒股软件的专属域名（DNS 与 route 共用单一真值）。
var domesticBankAndStockDomains = []string{
	".microdone.cn",
	".icbc.com.cn",
	".boc.cn",
	".ccb.com",
	".abchina.com",
	".abchina.com.cn",
	".bankcomm.com",
	".cmbchina.com",
	".psbc.com",
	".spdb.com.cn",
	".cebbank.com",
	".citicbank.com",
	".pingan.com",
	".cib.com.cn",
	".hxb.com.cn",
	".cmbc.com.cn",
	".hzbank.com.cn",
	".10jqka.com.cn",
	".thsi.cn",
	".eastmoney.com",
	".1234567.com.cn",
	".gw.com.cn",
	".tdx.com.cn",
}

func isIpv4Host(host string) bool { return core.IsIpv4(host) }
func isIpv6Host(host string) bool { return core.IsIpv6Literal(host) }

// stripHostBrackets：仅当两端配对方括号时脱。
func stripHostBrackets(host string) string {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return host[1 : len(host)-1]
	}
	return host
}

// hostToExcludeCidr：IP 字面量 host → 单 IP 排除 CIDR；非 IP/空/畸形 → ""。
func hostToExcludeCidr(host string) string {
	bare := stripHostBrackets(host)
	if isIpv6Host(bare) {
		return bare + "/128"
	}
	if isIpv4Host(bare) {
		return bare + "/32"
	}
	return ""
}

// effectiveSingleResolverId：优先新模型 nodeResolverSingle；缺失回退 legacy 档位映射。
func effectiveSingleResolverId(dns *DNSConfig) string {
	if dns != nil && dns.NodeResolverSingle != "" {
		return dns.NodeResolverSingle
	}
	legacy := "auto"
	if dns != nil && dns.NodeDomainResolver != "" {
		legacy = dns.NodeDomainResolver
	}
	switch legacy {
	case "dnspod":
		return "dnspod"
	case "system":
		return "system"
	}
	return "ali"
}

const dnsNodeRaceTag = "dns-node-race"

// isNodeRaceOn：race on 当且仅当 resolveNodeDomainsAhead!==false。
func isNodeRaceOn(config *UserConfig) bool {
	return config == nil || config.DNSConfig == nil || config.DNSConfig.ResolveNodeDomainsAhead == nil ||
		*config.DNSConfig.ResolveNodeDomainsAhead
}

// getNodeResolverTag：节点域名解析器 → DNS server tag（dial/rule 两上下文）。
func getNodeResolverTag(config *UserConfig, ctx string) string {
	if isNodeRaceOn(config) {
		return dnsNodeRaceTag
	}
	single := effectiveSingleResolverId(config.DNSConfig)
	if single == "dnspod" {
		return "dns-node"
	}
	if single == "system" {
		if ctx == "rule" && config.ProxyModeType == "tun" {
			return "dns-node" // INV-1
		}
		return "dns-local"
	}
	if ctx == "dial" {
		return "dns-bootstrap"
	}
	return "dns-domestic"
}

// getNodeDialDomainResolver：dial 侧 domain_resolver 下发形态——enableIPv6 关 → 结构化
// {server, strategy:'prefer_ipv4'}（解锁 AAAA-only 节点）；开 → 字符串（零变化）。
func getNodeDialDomainResolver(config *UserConfig) any {
	tag := getNodeResolverTag(config, "dial")
	if config.EnableIPv6 {
		return tag
	}
	return map[string]any{"server": tag, "strategy": "prefer_ipv4"}
}

// getDomesticResolverTag：race on → dns-node-race；off → fallback。
func getDomesticResolverTag(config *UserConfig, fallback string) string {
	if isNodeRaceOn(config) {
		return dnsNodeRaceTag
	}
	return fallback
}

// effectiveCustomRules：自定义路由规则仅 smart 模式生效。
func effectiveCustomRules(config *UserConfig) []Rule {
	if proxyModeLower(config) != "smart" {
		return []Rule{}
	}
	if config.CustomRules == nil {
		return []Rule{}
	}
	return config.CustomRules
}

// effectiveAppRules：appRoutingEnabled!==true → 空；非 smart → 空。
func effectiveAppRules(config *UserConfig) []AppRule {
	if !config.AppRoutingEnabled {
		return []AppRule{}
	}
	if proxyModeLower(config) != "smart" {
		return []AppRule{}
	}
	if config.AppRules == nil {
		return []AppRule{}
	}
	return config.AppRules
}

// getCustomDomesticDnsEndpoint：用户自定义国内 DNS 若为 IP 型 → {ip, port}；否则 nil。
func getCustomDomesticDnsEndpoint(config *UserConfig) *struct {
	IP   string
	Port int
} {
	spec := ""
	if config.DNSConfig != nil {
		spec = config.DNSConfig.DomesticDNS
	}
	p := core.ParseDNSServerSpec(spec)
	if p != nil && !p.IsDomain {
		return &struct {
			IP   string
			Port int
		}{p.Server, p.Port}
	}
	return nil
}

// 内置 geo 规则集单一真值表（builtin-geo-rulesets.ts；tag 与运行时文件名）。
type builtinGeoRuleSet struct {
	tag      string
	fileName string
}

var builtinGeoRuleSets = []builtinGeoRuleSet{
	{tag: "geosite-cn", fileName: "geosite-cn.srs"},
	{tag: "geosite-geolocation-!cn", fileName: "geosite-geolocation-!cn.srs"},
	{tag: "geoip-cn", fileName: "geoip-cn.srs"},
	{tag: "geosite-private", fileName: "geosite-private.srs"},
}

func findBuiltinGeo(tag string) *builtinGeoRuleSet {
	for i := range builtinGeoRuleSets {
		if builtinGeoRuleSets[i].tag == tag {
			return &builtinGeoRuleSets[i]
		}
	}
	return nil
}

// getLocalGeoRuleSets：按 routingDataNeeds 过滤的内置 geo 集。
func getLocalGeoRuleSets(config *UserConfig) []builtinGeoRuleSet {
	tags := routingDataNeeds(config)
	out := []builtinGeoRuleSet{}
	for _, b := range builtinGeoRuleSets {
		if tags[b.tag] {
			out = append(out, b)
		}
	}
	return out
}

// applyRuleSetPrune：fail-closed 剪掉引用不可达 rule_set tag 的路由规则及定义（就地改 route）。
// 返回被丢弃的 rule_set tag。rules 为 route 规则树（map[string]any 切片）。
func applyRuleSetPrune(route map[string]any, unreachable map[string]bool) []string {
	if len(unreachable) == 0 || route == nil {
		return []string{}
	}
	dropped := []string{}
	if rsAny, ok := route["rule_set"].([]any); ok {
		kept := []any{}
		for _, item := range rsAny {
			if m, ok := item.(map[string]any); ok {
				if tag, ok := m["tag"].(string); ok && unreachable[tag] {
					dropped = append(dropped, tag)
					continue
				}
			}
			kept = append(kept, item)
		}
		route["rule_set"] = kept
	}
	var pruneRules func(rules []any) []any
	pruneRules = func(rules []any) []any {
		out := []any{}
		for _, item := range rules {
			rule, ok := item.(map[string]any)
			if !ok {
				out = append(out, item)
				continue
			}
			if subs, ok := rule["rules"].([]any); ok {
				before := len(subs)
				pruned := pruneRules(subs)
				rule["rules"] = pruned
				typ, _ := rule["type"].(string)
				mode, _ := rule["mode"].(string)
				if typ == "logical" && len(pruned) == 0 {
					continue
				}
				if typ == "logical" && mode == "and" && len(pruned) < before {
					continue
				}
			}
			switch rs := rule["rule_set"].(type) {
			case string:
				if unreachable[rs] {
					continue
				}
			case []any:
				kept := []any{}
				for _, t := range rs {
					if ts, ok := t.(string); ok && unreachable[ts] {
						continue
					}
					kept = append(kept, t)
				}
				if len(kept) == 0 {
					continue
				}
				if len(kept) != len(rs) {
					rule["rule_set"] = kept
				}
			}
			out = append(out, rule)
		}
		return out
	}
	if rules, ok := route["rules"].([]any); ok {
		route["rules"] = pruneRules(rules)
	}
	return dropped
}
