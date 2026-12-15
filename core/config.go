package core

import (
	"errors"
	"regexp"
	"strings"
)

// AndroidCoreHost：宿主显式事实（无 Node/文件系统/进程查找）。
type AndroidCoreHost struct {
	// 原生 app 拥有的绝对目录，绝不接受导入配置里的路径。
	StateDirectory string
	Bridges        map[string]CoreBridge
	// 宿主验证过的区域数据；smart 路由不能静默缺失。
	LocalRegionRuleSet *LocalRegionRuleSet
	ApplicationRouting bool
}

type LocalRegionRuleSet struct {
	Tag    string
	Path   string
	Format string // binary | source
}

const directServerID = "__direct__"

func isDirectSelection(selectedServerID *string) bool {
	return selectedServerID != nil && *selectedServerID == directServerID
}

func localProxyPort(config *UserConfig) int {
	if config.MixedPort > 0 {
		return config.MixedPort
	}
	if config.HTTPPort > 0 {
		return config.HTTPPort
	}
	return 7890
}

func controlAPIPort(config *UserConfig) int {
	if config.ControlPort > 0 {
		return config.ControlPort
	}
	return 9090
}

// serverDetourChain：精确依赖闭包；缺失引用与环绝不变成直连。
func serverDetourChain(node ServerConfig, servers []ServerConfig) ([]ServerConfig, error) {
	byID := map[string]ServerConfig{}
	for _, s := range servers {
		byID[s.ID] = s
	}
	chain := []ServerConfig{}
	visited := map[string]bool{}
	current := &node
	for current != nil {
		if visited[current.ID] {
			return nil, errors.New("Proxy chain contains a cycle")
		}
		visited[current.ID] = true
		chain = append(chain, *current)
		if current.Detour == nil || *current.Detour == "" {
			break
		}
		next, ok := byID[*current.Detour]
		if !ok {
			return nil, errors.New("Proxy chain target does not exist")
		}
		current = &next
	}
	return chain, nil
}

var (
	androidPackageNameRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*(?:\.[a-zA-Z][a-zA-Z0-9_]*)+$`)
	meshStateIDRe        = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
)

func tagFor(server ServerConfig) string { return "node-" + server.ID }

// BuildAndroidCoreConfig 直译 android-core-config.ts buildAndroidCoreConfig。
// 返回 map[string]any（sing-box 配置 JSON 的对象形态）；错误与 TS throw 逐字同文。
func BuildAndroidCoreConfig(config *UserConfig, host AndroidCoreHost) (map[string]any, error) {
	if !strings.HasPrefix(host.StateDirectory, "/") || strings.Contains(host.StateDirectory, "..") {
		return nil, errors.New("Invalid native state directory")
	}
	ids := map[string]bool{}
	tags := map[string]string{}
	for _, server := range config.Servers {
		if server.ID == "" || ids[server.ID] {
			return nil, errors.New("Invalid or duplicate server identity")
		}
		ids[server.ID] = true
		tags[server.ID] = tagFor(server)
	}

	var selected string
	hasSelected := false
	if isDirectSelection(config.SelectedServerID) {
		selected = "direct"
		hasSelected = true
	} else if config.SelectedServerID != nil && *config.SelectedServerID != "" {
		selected = tags[*config.SelectedServerID]
		hasSelected = selected != ""
	}
	// TS: config.selectedServerId ? tags.get(...) : undefined —— 选中未知节点 → undefined（同未选）。
	if config.ProxyMode != "direct" && !hasSelected {
		return nil, errors.New("A valid exit must be selected")
	}

	// 仅当前选择或启用规则用到的出口属于本隧道。
	activeIDs := map[string]bool{}
	requireExit := func(id string) error {
		var server *ServerConfig
		for i := range config.Servers {
			if config.Servers[i].ID == id {
				server = &config.Servers[i]
				break
			}
		}
		if server == nil {
			return errors.New("Rule target does not exist")
		}
		chain, err := serverDetourChain(*server, config.Servers)
		if err != nil {
			return err
		}
		for _, dep := range chain {
			activeIDs[dep.ID] = true
		}
		return nil
	}
	if config.ProxyMode != "direct" {
		if selected != "direct" && config.SelectedServerID != nil && *config.SelectedServerID != "" {
			if err := requireExit(*config.SelectedServerID); err != nil {
				return nil, err
			}
		}
		for _, rule := range unifiedUserRules(config) {
			if rule.Enabled && rule.Action == "proxy" && rule.TargetServerID != nil && *rule.TargetServerID != "" &&
				planCustomRule(rule).kind != "ext-skip" {
				if err := requireExit(*rule.TargetServerID); err != nil {
					return nil, err
				}
			}
		}
	}

	activeServers := []ServerConfig{}
	for _, server := range config.Servers {
		if activeIDs[server.ID] {
			activeServers = append(activeServers, server)
		}
	}

	endpoints := []any{}
	outbounds := []any{map[string]any{"type": "direct", "tag": "direct"}}
	for _, server := range activeServers {
		if meshUsesSystemInterface(server) {
			return nil, errors.New("Android cannot create privileged mesh system interfaces")
		}
		protocol := strings.ToLower(server.Protocol)
		if protocol == "wireguard" {
			ep, err := buildWireGuardEndpoint(server, tags[server.ID], "dns-native", "android")
			if err != nil {
				return nil, err
			}
			endpoints = append(endpoints, ep)
		} else if protocol == "tailscale" {
			if !meshStateIDRe.MatchString(server.ID) {
				return nil, errors.New("Invalid mesh state identity")
			}
			endpoints = append(endpoints, buildTailscaleEndpoint(
				server, tags[server.ID], host.StateDirectory+"/tailscale-"+server.ID, "android"))
		} else {
			if compatibilityEngine(server) != "" {
				if _, ok := host.Bridges[server.ID]; !ok {
					return nil, errors.New("Compatibility engine is unavailable for " + server.Protocol)
				}
			}
			ob, err := buildProxyOutbound(
				server, tags,
				map[string]any{"server": "dns-native", "strategy": "prefer_ipv4"},
				host.Bridges,
				OutboundHost{Platform: "android", Arch: "arm64"},
			)
			if err != nil {
				return nil, err
			}
			outbounds = append(outbounds, ob)
		}
	}

	// detour 前置链闭包回填
	for _, server := range activeServers {
		if server.Detour == nil || *server.Detour == "" {
			continue
		}
		if _, ok := host.Bridges[server.ID]; ok {
			return nil, errors.New("Android compatibility engine cannot apply this proxy chain")
		}
		detourTag := tags[*server.Detour]
		applied := false
		for _, ob := range outbounds {
			if m, ok := ob.(map[string]any); ok && m["tag"] == tags[server.ID] {
				m["detour"] = detourTag
				applied = true
				break
			}
		}
		if !applied {
			var endpoint map[string]any
			for _, ep := range endpoints {
				if m, ok := ep.(map[string]any); ok && m["tag"] == tags[server.ID] {
					endpoint = m
					break
				}
			}
			if endpoint == nil || endpoint["type"] != "wireguard" {
				return nil, errors.New("Android endpoint cannot apply this proxy chain")
			}
			endpoint["detour"] = detourTag
		}
	}

	if config.ProxyMode != "direct" && hasSelected && selected != "direct" {
		members := []string{}
		for _, server := range activeServers {
			members = append(members, tags[server.ID])
		}
		members = append(members, "direct")
		outbounds = append(outbounds, map[string]any{
			"type":      "selector",
			"tag":       "proxy-selector",
			"outbounds": members,
			"default":   selected,
		})
	}

	final := "proxy-selector"
	if config.ProxyMode == "direct" || selected == "direct" {
		final = "direct"
	}

	rules := []any{
		map[string]any{"action": "sniff"},
		map[string]any{"protocol": "dns", "action": "hijack-dns"},
		map[string]any{"ip_is_private": true, "action": "route", "outbound": "direct"},
	}

	if config.ProxyMode != "direct" {
		for _, rule := range unifiedUserRules(config) {
			if !rule.Enabled {
				continue
			}
			// TS 用 ?? 而非长度判定：显式空数组 [] 不回落单条件镜像。
			conditions := rule.Conditions
			if conditions == nil {
				conditions = []RuleCondition{{Type: rule.Type, Values: rule.Values}}
			}
			// 多应用规则仅当全部应用同属 Android 包名时映射为原生 package 规则
			applications := rule.Applications
			packageApps := []InstalledApplication{}
			if len(applications) > 0 {
				allPackage := true
				for _, app := range applications {
					if app.Coverage != "package" {
						allPackage = false
						break
					}
				}
				if allPackage {
					packageApps = applications
				}
			}
			packageNameList := []string{}
			seenPkg := map[string]bool{}
			for _, app := range packageApps {
				if app.PackageName != nil && androidPackageNameRe.MatchString(*app.PackageName) && !seenPkg[*app.PackageName] {
					seenPkg[*app.PackageName] = true
					packageNameList = append(packageNameList, *app.PackageName)
				}
			}
			packageValues := map[string]bool{}
			if len(packageNameList) > 0 {
				for _, app := range packageApps {
					for _, v := range applicationRuleValues(app) {
						packageValues[v] = true
					}
				}
			}
			// 任一应用包名缺失/非法 → 整体否决原生映射
			allPackagesValid := len(packageApps) > 0 &&
				len(packageNameList) == func() int {
					names := map[string]bool{}
					for _, app := range packageApps {
						if app.PackageName != nil {
							names[*app.PackageName] = true
						} else {
							// TS Set 含 undefined 一项；多个缺失折叠为一，与空串区分
							names["\x00undefined"] = true
						}
					}
					return len(names)
				}()
			nativePackageRule := allPackagesValid &&
				hasConditionType(conditions, "processPathRegex") &&
				everyConditionOfType(conditions, "processPathRegex", func(c RuleCondition) bool {
					if len(c.Values) == 0 {
						return false
					}
					for _, v := range c.Values {
						if !packageValues[v] {
							return false
						}
					}
					return true
				})
			if nativePackageRule && !host.ApplicationRouting {
				return nil, errors.New("Android application ownership is unavailable on this device")
			}
			desktopTypes := map[string]bool{
				"processName": true, "processPath": true, "processPathRegex": true,
				"sourceMac": true, "sourceHostname": true,
			}
			for _, cond := range conditions {
				if desktopTypes[cond.Type] && !(cond.Type == "processPathRegex" && nativePackageRule) {
					return nil, errors.New("Desktop process or device rules require Android application mapping")
				}
			}
			if rule.TLSSpoof != nil && *rule.TLSSpoof != "" || rule.TLSSpoofMethod != nil && *rule.TLSSpoofMethod != "" {
				return nil, errors.New("Android arm64 cannot apply TLS spoofing rules")
			}
			plan := planCustomRule(rule)
			if plan.kind == "ext-skip" {
				continue
			}
			if plan.kind != "ext" {
				return nil, errors.New("Unsupported rule must be mapped before starting Android VPN")
			}
			var outbound string
			if rule.Action == "direct" {
				outbound = "direct"
			} else if rule.TargetServerID != nil && *rule.TargetServerID != "" {
				outbound = tags[*rule.TargetServerID]
			} else {
				outbound = final
			}
			if rule.Action == "proxy" && outbound == "" {
				return nil, errors.New("Rule target does not exist")
			}

			var androidMatcher func(matcher map[string]any) (map[string]any, error)
			androidMatcher = func(matcher map[string]any) (map[string]any, error) {
				paths, hasPaths := matcher["process_path_regex"]
				nested, hasNested := matcher["rules"]
				rest := map[string]any{}
				for k, v := range matcher {
					if k == "process_path_regex" || k == "rules" {
						continue
					}
					rest[k] = v
				}
				if hasPaths && paths != nil && !nativePackageRule {
					return nil, errors.New("Desktop application matcher is unavailable on Android")
				}
				if hasPaths && paths != nil {
					rest["package_name"] = packageNameList
				}
				if hasNested {
					if nestedList, ok := nested.([]map[string]any); ok {
						mapped := make([]map[string]any, len(nestedList))
						for i, child := range nestedList {
							m, err := androidMatcher(child)
							if err != nil {
								return nil, err
							}
							mapped[i] = m
						}
						rest["rules"] = mapped
					}
				}
				return rest, nil
			}

			for _, matcher := range plan.fileRules {
				m, err := androidMatcher(matcher)
				if err != nil {
					return nil, err
				}
				if rule.Action == "block" {
					m["action"] = "reject"
				} else {
					m["action"] = "route"
					m["outbound"] = outbound
				}
				rules = append(rules, m)
			}
		}
	}

	if config.ProxyMode == "smart" {
		if host.LocalRegionRuleSet == nil {
			return nil, errors.New("Smart routing data is not ready")
		}
		rules = append(rules, map[string]any{
			"rule_set": host.LocalRegionRuleSet.Tag, "action": "route", "outbound": "direct",
		})
	}

	// dnsEndpoint：detour=='direct' 时省略 detour——sing-box 拒绝指向空 direct 出站的 detour，
	// 省略时 DNS 默认直连拨号，语义等价。
	dnsEndpoint := func(value string, tag, detour string) (map[string]any, error) {
		parsed := parseDNSServerSpec(value)
		if parsed == nil {
			return nil, errors.New("Invalid configured DNS endpoint")
		}
		server := map[string]any{
			"type":        parsed.typ,
			"tag":         tag,
			"server":      parsed.server,
			"server_port": parsed.port,
		}
		if parsed.path != "" {
			server["path"] = parsed.path
		}
		if parsed.isDomain {
			server["domain_resolver"] = "dns-native"
		}
		if detour != "direct" {
			server["detour"] = detour
		}
		return server, nil
	}

	domesticDNS := defaultDNSDirect
	if config.DNSConfig != nil && config.DNSConfig.DomesticDNS != "" {
		domesticDNS = config.DNSConfig.DomesticDNS
	}
	foreignDNS := defaultDNSProxy
	if config.DNSConfig != nil && config.DNSConfig.ForeignDNS != "" {
		foreignDNS = config.DNSConfig.ForeignDNS
	}
	dnsDirect, err := dnsEndpoint(domesticDNS, "dns-direct", "direct")
	if err != nil {
		return nil, err
	}
	dnsProxy, err := dnsEndpoint(foreignDNS, "dns-proxy", final)
	if err != nil {
		return nil, err
	}

	dnsFinal := "dns-proxy"
	if final == "direct" {
		dnsFinal = "dns-direct"
	}
	strategy := "ipv4_only"
	if config.EnableIPv6 {
		strategy = "prefer_ipv4"
	}

	listen := "127.0.0.1"
	if config.AllowLan {
		listen = "0.0.0.0"
	}

	route := map[string]any{
		"auto_detect_interface":   true,
		"default_domain_resolver": "dns-native",
		"final":                   final,
		"rules":                   rules,
	}
	if host.LocalRegionRuleSet != nil && config.ProxyMode == "smart" {
		route["rule_set"] = []any{map[string]any{
			"type":   "local",
			"tag":    host.LocalRegionRuleSet.Tag,
			"path":   host.LocalRegionRuleSet.Path,
			"format": host.LocalRegionRuleSet.Format,
		}}
	}

	out := map[string]any{
		"log": map[string]any{"level": "info", "timestamp": true},
		"dns": map[string]any{
			"servers":         []any{map[string]any{"type": "local", "tag": "dns-native"}, dnsDirect, dnsProxy},
			"final":           dnsFinal,
			"strategy":        strategy,
			"reverse_mapping": true,
		},
		"inbounds": []any{
			map[string]any{
				"type":         "tun",
				"tag":          "tun-in",
				"address":      []string{"172.19.0.1/30", "fdfe:dcba:9876::1/126"},
				"mtu":          1500,
				"stack":        "mixed",
				"auto_route":   true,
				"strict_route": true,
			},
			map[string]any{
				"type":        "mixed",
				"tag":         "mixed-in",
				"listen":      listen,
				"listen_port": localProxyPort(config),
			},
		},
		"outbounds": outbounds,
		"route":     route,
		"services": []any{
			map[string]any{
				"type":        "api",
				"listen":      "127.0.0.1",
				"listen_port": controlAPIPort(config),
				"secret":      config.ClashAPISecret,
			},
		},
	}
	if len(endpoints) > 0 {
		out["endpoints"] = endpoints
	}
	return out, nil
}

func hasConditionType(conditions []RuleCondition, typ string) bool {
	for _, c := range conditions {
		if c.Type == typ {
			return true
		}
	}
	return false
}

func everyConditionOfType(conditions []RuleCondition, typ string, pred func(RuleCondition) bool) bool {
	for _, c := range conditions {
		if c.Type == typ && !pred(c) {
			return false
		}
	}
	return true
}
