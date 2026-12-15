package core

// 跨子包共享的出口面：core/desktop（桌面配置生成链）复用根包已移植的 shared 纯函数。
// 纯新增包装，不改任何既有实现；函数体与被包装者一一对应，语义单一真值仍在原文件。

// ParsedDNSServerInfo：parsedDNSServer 的跨包可读投影（字段一一对应）。
type ParsedDNSServerInfo struct {
	Type     string // https | tls | udp
	Server   string
	Port     int
	Path     string // 仅 https，默认 /dns-query
	IsDomain bool
}

// ParseDNSServerSpec：shared/dns.ts parseDnsServerSpec（根包 dns.go 的直译版）跨包入口。
func ParseDNSServerSpec(spec string) *ParsedDNSServerInfo {
	p := parseDNSServerSpec(spec)
	if p == nil {
		return nil
	}
	return &ParsedDNSServerInfo{
		Type:     p.typ,
		Server:   p.server,
		Port:     p.port,
		Path:     p.path,
		IsDomain: p.isDomain,
	}
}

// BuildProxyOutbound：shared/singbox-proxy-outbound.ts 直译版跨包入口。
func BuildProxyOutbound(server ServerConfig, idToTag map[string]string, nodeResolver any, bridges map[string]CoreBridge, host OutboundHost) (map[string]any, error) {
	return buildProxyOutbound(server, idToTag, nodeResolver, bridges, host)
}

// BuildWireGuardEndpoint：shared/singbox-endpoints.ts 直译版跨包入口。
func BuildWireGuardEndpoint(server ServerConfig, tag string, domainResolverTag any, platform string) (map[string]any, error) {
	return buildWireGuardEndpoint(server, tag, domainResolverTag, platform)
}

// BuildTailscaleEndpoint：shared/singbox-endpoints.ts 直译版跨包入口。
func BuildTailscaleEndpoint(server ServerConfig, tag, stateDir, platform string) map[string]any {
	return buildTailscaleEndpoint(server, tag, stateDir, platform)
}

// ---- endpoint-routes.ts 谓词 ----

func EndpointForcedRouteCIDRs(server ServerConfig) []string { return endpointForcedRouteCIDRs(server) }
func MeshUsesSystemInterface(server ServerConfig) bool      { return meshUsesSystemInterface(server) }
func MeshNodeCarriesFullTunnel(server ServerConfig) bool    { return meshNodeCarriesFullTunnel(server) }
func MeshAllowsInternet(server ServerConfig) bool           { return meshAllowsInternet(server) }
func IsWarpServer(server ServerConfig) bool                 { return isWarpServer(server) }
func WireguardPeerAllowedIPs(server ServerConfig) []string  { return wireguardPeerAllowedIPs(server) }
func StripCatchAll(cidrs []string) []string                 { return stripCatchAll(cidrs) }

// CompatibilityEngine：core-capabilities.ts 直译版跨包入口。
func CompatibilityEngine(server ServerConfig) string { return compatibilityEngine(server) }

// ---- rules.ts / rule-compilation.ts ----

func RuleConditions(rule Rule) []RuleCondition             { return ruleConditions(rule) }
func CondMatcherFields(cond RuleCondition) map[string]any  { return condMatcherFields(cond) }
func ParsePortValues(values []string) ([]int, []string)    { return parsePortValues(values) }

// ---- util.go / ip.ts / duration.ts / tls-spoof.ts ----

func Dedupe(items []string) []string          { return dedupe(items) }
func DedupeTrim(items []string) []string      { return dedupeTrim(items) }
func IsIpv4(host string) bool                 { return isIpv4(host) }
func IsIPLiteral(host string) bool            { return isIPLiteral(host) }
func IsIpv6Literal(host string) bool          { return isIpv6Literal(host) }
func StripBrackets(host string) string        { return stripBrackets(host) }
func NormalizeDuration(v any) (string, bool)  { return normalizeDuration(v) }
func ValidateTLSSpoof(spoofSNI, method *string, arch string, protocol, serverSNI *string) bool {
	return validateTLSSpoof(spoofSNI, method, arch, protocol, serverSNI)
}
