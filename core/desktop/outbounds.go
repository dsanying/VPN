package desktop

// singbox-outbound-builder.ts 直译：buildOutbounds（节点出站 + selector + rule-sel +
// direct + shadow-tls 后处理 + detour 死引用预校验）+ generateRuleSelectors。

import (
	"errors"
	"fmt"
	"strings"

	core "github.com/dsanying/shadowvpn-core"
)

type pendingRuleSelector struct {
	RuleKey        string
	SelectorTag    string
	MemberTag      string
	TargetServerID *string
}

type outboundsResult struct {
	outbounds            []any
	pendingEndpoints     []any
	pendingRuleSelectors []pendingRuleSelector
}

// isNodeUsable：naive 需 libcronet（host 注入事实）。
func isNodeUsable(server ServerConfig, host *Host) bool {
	if strings.ToLower(server.Protocol) == "naive" && !host.HasCronetLib {
		return false
	}
	return true
}

// prunedSelectorDefault：rule-sel 回 proxy-selector（嵌套）；proxy-selector 落剩余首节点；空 → ""。
func prunedSelectorDefault(tag string, remainingOutbounds []string) string {
	if strings.HasPrefix(tag, "rule-sel-") {
		return "proxy-selector"
	}
	if len(remainingOutbounds) > 0 {
		return remainingOutbounds[0]
	}
	return ""
}

func meshUsesSystemInterfaceServer(server ServerConfig) bool {
	return core.MeshUsesSystemInterface(server)
}

// generateRuleSelectors：所有 proxy 规则（custom + app）各建独立 selector（anti-drift 热切换）。
func generateRuleSelectors(
	config *UserConfig,
	idToTagMap map[string]string,
	nodeTags []string,
	outbounds []any,
	pending []pendingRuleSelector,
) ([]any, []pendingRuleSelector) {
	existingTags := map[string]bool{}
	for _, o := range outbounds {
		if m, ok := o.(map[string]any); ok {
			if t, ok := m["tag"].(string); ok {
				existingTags[t] = true
			}
		}
	}
	interrupt := config.InterruptConnectionsOnSwitch
	pending = pending[:0]

	emit := func(ruleKey string, selectorTag string, targetServerID *string) {
		tag := selectorTag
		n := 1
		for existingTags[tag] {
			tag = selectorTag + " (" + itoa(n) + ")"
			n++
		}
		existingTags[tag] = true
		var targetTag string
		if targetServerID != nil {
			targetTag = idToTagMap[*targetServerID]
		}
		defaultTag := "proxy-selector"
		if targetTag != "" && strInSlice(targetTag, nodeTags) {
			defaultTag = targetTag
		}
		members := append(append([]any{}, strsToAnys(nodeTags)...), "proxy-selector")
		outbounds = append(outbounds, map[string]any{
			"type":                        "selector",
			"tag":                         tag,
			"outbounds":                   members,
			"default":                     defaultTag,
			"interrupt_exist_connections": interrupt,
		})
		pending = append(pending, pendingRuleSelector{
			RuleKey:        ruleKey,
			SelectorTag:    tag,
			MemberTag:      defaultTag,
			TargetServerID: targetServerID,
		})
	}

	for _, rule := range effectiveCustomRules(config) {
		if !rule.Enabled || rule.Action != "proxy" {
			continue
		}
		emit("custom:"+rule.ID, "rule-sel-"+rule.ID, rule.TargetServerID)
	}
	for _, appRule := range effectiveAppRules(config) {
		if !appRule.Enabled || appRule.Action != "proxy" {
			continue
		}
		emit("app:"+appRule.AppID, "rule-sel-app-"+appRule.AppID, appRule.TargetServerID)
	}
	return outbounds, pending
}

func strInSlice(s string, list []string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

type outboundsDeps struct {
	systemInterfaceAvailable bool
}

// buildOutbounds：generateOutbounds 直译。gateInvalidNodes 就地改（剔除记录）。
func buildOutbounds(
	selectedServer *ServerConfig,
	config *UserConfig,
	idToTagMap map[string]string,
	host *Host,
	gateInvalidNodes map[string]InvalidNodeInfo,
) (outboundsResult, error) {
	res := outboundsResult{
		outbounds:            []any{},
		pendingEndpoints:     []any{},
		pendingRuleSelectors: []pendingRuleSelector{},
	}
	outbounds := res.outbounds
	nodeTags := []string{}
	systemWgCount := 0

	if config != nil {
		for _, server := range config.Servers {
			tag := idToTagMap[server.ID]
			if tag == "" {
				tag = "proxy-" + server.ID
			}
			if strInSlice(tag, nodeTags) {
				continue
			}
			if !isNodeUsable(server, host) {
				host.log("warn", `跳过不可用节点「`+server.Name+`」：NaiveProxy 缺少 libcronet 核心库`)
				continue
			}
			if _, gated := gateInvalidNodes[server.ID]; gated {
				continue
			}
			// systemInterfaceAvailable：TS 装配内联计算（cfg.proxyModeType === 'tun' 严格小写 + 平台支持）。
			systemInterfaceAvailable := config.ProxyModeType == "tun" && meshSystemSupportedOnPlatform(host.Platform)
			downgradeMeshToGvisor := core.MeshUsesSystemInterface(server) && !systemInterfaceAvailable
			if downgradeMeshToGvisor {
				host.log("info", `组网节点「`+server.Name+`」：当前非 TUN 模式，按 gVisor（用户态栈）发射（System 内核接口需 TUN + 提权 helper）`)
			}

			// WireGuard：endpoint。
			if strings.ToLower(server.Protocol) == "wireguard" {
				if isMeshNodeUnroutable(server) {
					host.log("warn", `跳过组网节点「`+server.Name+`」：已关闭外网访问且无可路由网段（无外网访问权限）`)
					continue
				}
				ep, err := core.BuildWireGuardEndpoint(server, tag, getNodeDialDomainResolver(config), host.Platform)
				if err != nil {
					host.log("warn", `生成 WireGuard endpoint 失败，已跳过: `+server.Name+` (`+err.Error()+`)`)
					continue
				}
				if downgradeMeshToGvisor {
					ep["system"] = false
					delete(ep, "name")
				} else if _, hasName := ep["name"]; hasName {
					if systemWgCount > 0 {
						ep["name"] = "shadowvpn-wg-" + itoa(systemWgCount)
					}
					systemWgCount++
				}
				res.pendingEndpoints = append(res.pendingEndpoints, ep)
				nodeTags = append(nodeTags, tag)
				if !core.MeshNodeCarriesFullTunnel(server) {
					host.log("warn", `组网节点「`+server.Name+`」已关闭外网访问：仅路由其指定网段，不承载默认出网流量`)
				}
				continue
			}

			// Tailscale：endpoint（always-emit）。
			if strings.ToLower(server.Protocol) == "tailscale" {
				directory := host.tailscaleStateDir(server.ID)
				ep := core.BuildTailscaleEndpoint(server, tag, directory, host.Platform)
				if downgradeMeshToGvisor {
					ep["system_interface"] = false
					delete(ep, "system_interface_name")
				}
				res.pendingEndpoints = append(res.pendingEndpoints, ep)
				nodeTags = append(nodeTags, tag)
				continue
			}

			// 自定义协议 endpoint 类型 → endpoints[]。
			if strings.ToLower(server.Protocol) == "custom" && server.CustomSettings != nil && server.CustomSettings.IsEndpoint {
				ep := map[string]any{}
				for k, v := range server.CustomSettings.Outbound {
					if k == "detour" {
						continue
					}
					ep[k] = v
				}
				ep["tag"] = tag
				res.pendingEndpoints = append(res.pendingEndpoints, ep)
				nodeTags = append(nodeTags, tag)
				continue
			}

			// 普通 outbound。
			ob, err := core.BuildProxyOutbound(server, idToTagMap, getNodeDialDomainResolver(config), host.Bridges, core.OutboundHost{
				Platform: host.Platform,
				Arch:     host.Arch,
			})
			if err != nil {
				host.log("warn", `生成节点出站失败，已跳过: `+server.Name+` (`+err.Error()+`)`)
				continue
			}
			ob["tag"] = tag
			if core.CompatibilityEngine(server) == "" && server.Detour != nil && *server.Detour != "" &&
				serverExists(config.Servers, *server.Detour) {
				// 环检测。
				seen := map[string]bool{server.ID: true}
				cur := *server.Detour
				looped := false
				for cur != "" {
					if seen[cur] {
						looped = true
						break
					}
					seen[cur] = true
					cur = detourOf(config.Servers, cur)
				}
				if looped {
					host.log("warn", `检测到代理链成环，已跳过 detour: `+server.Name)
				} else {
					detourSrv := findServer(config.Servers, *server.Detour)
					if detourSrv != nil && isEndpointProtocol(detourSrv.Protocol) {
						host.log("warn", `endpoint 节点（WireGuard/Tailscale）不支持作为前置代理(detour)目标，已忽略「`+server.Name+`」的代理链`)
					} else {
						ob["detour"] = idToTagMap[*server.Detour]
					}
				}
			}
			outbounds = append(outbounds, ob)
			nodeTags = append(nodeTags, tag)
		}

		// 全局 TLS 分片（PR-6）：TCP-TLS 节点出站切分 ClientHello（跳过 hy2/tuic/naive）。
		if config.TLSFragment {
			for _, o := range outbounds {
				ob, ok := o.(map[string]any)
				if !ok {
					continue
				}
				tls, hasTLS := ob["tls"].(map[string]any)
				typ, _ := ob["type"].(string)
				if hasTLS && tls != nil && typ != "hysteria2" && typ != "tuic" && typ != "naive" {
					tls["fragment"] = true
				}
			}
		}

		// proxy-selector。
		isDirect := isDirectSelection(config.SelectedServerID)
		if len(nodeTags) == 0 && !isDirect {
			return res, errors.New("没有可用的代理节点出站（所有节点配置生成失败）")
		}
		selectedServerTag := resolveGlobalExitTag(config.SelectedServerID, idToTagMap)
		if selectedServerTag == "" {
			selectedServerTag = "proxy"
		}
		def := nodeTags[0]
		if isDirect {
			def = "direct"
		} else if strInSlice(selectedServerTag, nodeTags) {
			def = selectedServerTag
		}
		members := append(append([]any{}, strsToAnys(nodeTags)...), "direct")
		outbounds = append(outbounds, map[string]any{
			"type":                        "selector",
			"tag":                         "proxy-selector",
			"outbounds":                   members,
			"default":                     def,
			"interrupt_exist_connections": config.InterruptConnectionsOnSwitch,
		})

		// rule-sel（仅 smart）。
		if proxyModeLower(config) == "smart" {
			var pending []pendingRuleSelector
			outbounds, pending = generateRuleSelectors(config, idToTagMap, nodeTags, outbounds, res.pendingRuleSelectors)
			res.pendingRuleSelectors = pending
		}
	} else if selectedServer != nil {
		ob, err := core.BuildProxyOutbound(*selectedServer, idToTagMap, getNodeDialDomainResolver(config), nil, core.OutboundHost{
			Platform: host.Platform,
			Arch:     host.Arch,
		})
		if err == nil {
			outbounds = append(outbounds, ob)
		}
	}

	// direct 出站。
	outbounds = append(outbounds, map[string]any{
		"type":            "direct",
		"tag":             "direct",
		"domain_resolver": getDomesticResolverTag(config, "dns-bootstrap"),
	})

	// §15 探测池 selector：K 个 probe-selector-k（独立于 config 分支恒发射）。
	for k := range host.ProbePoolPorts {
		members := append(append([]any{}, strsToAnys(nodeTags)...), "direct")
		outbounds = append(outbounds, map[string]any{
			"type":                        "selector",
			"tag":                         "probe-selector-" + itoa(k),
			"outbounds":                   members,
			"default":                     "direct",
			"interrupt_exist_connections": true,
		})
	}

	// Shadow-TLS 后处理：为每个 shadowTlsSettings 节点插入外层 stls-out-<id>。
	stlsOutbounds := []any{}
	if config != nil {
		for _, o := range outbounds {
			ob, ok := o.(map[string]any)
			if !ok {
				continue
			}
			obTag, _ := ob["tag"].(string)
			var srv *ServerConfig
			for i := range config.Servers {
				if idToTagMap[config.Servers[i].ID] == obTag {
					srv = &config.Servers[i]
					break
				}
			}
			if srv == nil || srv.ShadowTLSSettings == nil {
				continue
			}
			stlsTag := "stls-out-" + srv.ID
			stlsPort := srv.Port
			if srv.ShadowTLSSettings.Port != nil && *srv.ShadowTLSSettings.Port != 0 {
				stlsPort = *srv.ShadowTLSSettings.Port
			}
			tls := map[string]any{
				"enabled": true,
				"utls": map[string]any{
					"enabled":     true,
					"fingerprint": "chrome",
				},
			}
			if srv.ShadowTLSSettings.Fingerprint != nil && *srv.ShadowTLSSettings.Fingerprint != "" {
				tls["utls"].(map[string]any)["fingerprint"] = *srv.ShadowTLSSettings.Fingerprint
			}
			if srv.ShadowTLSSettings.SNI != "" {
				tls["server_name"] = srv.ShadowTLSSettings.SNI
			}
			stlsOutbound := map[string]any{
				"type":        "shadowtls",
				"tag":         stlsTag,
				"server":      srv.Address,
				"server_port": stlsPort,
				"version":     3,
				"password":    srv.ShadowTLSSettings.Password,
				"tls":         tls,
			}
			stlsOutbounds = append(stlsOutbounds, stlsOutbound)
			ob["detour"] = stlsTag
		}
	}
	outbounds = append(outbounds, stlsOutbounds...)

	// detour 引用预校验：剔除引用不存在 tag 的引用方（不删 detour 字段）。
	if config != nil {
		tagToServerID := func(tag string) string {
			if strings.HasPrefix(tag, "stls-out-") {
				return strings.TrimPrefix(tag, "stls-out-")
			}
			for id, t := range idToTagMap {
				if t == tag {
					return id
				}
			}
			return ""
		}
		var selectedTag string
		if selectedServer != nil {
			selectedTag = idToTagMap[selectedServer.ID]
		}
		mutated := false

		for {
			validTags := map[string]bool{}
			for _, o := range outbounds {
				if m, ok := o.(map[string]any); ok {
					if t, ok := m["tag"].(string); ok {
						validTags[t] = true
					}
				}
			}
			deadIdx := -1
			var dead map[string]any
			for i, o := range outbounds {
				m, ok := o.(map[string]any)
				if !ok {
					continue
				}
				detour, hasDetour := m["detour"].(string)
				mtag, _ := m["tag"].(string)
				if hasDetour && detour != "" && !validTags[detour] && mtag != "proxy-selector" {
					deadIdx = i
					dead = m
					break
				}
			}
			if dead == nil {
				break
			}
			deadTag, _ := dead["tag"].(string)
			if deadTag == selectedTag && selectedTag != "" {
				return res, fmt.Errorf("选中节点「%s」的代理链依赖的前置节点不存在，无法启动，请更换节点后重试", deadTag)
			}
			outbounds = append(outbounds[:deadIdx], outbounds[deadIdx+1:]...)
			for _, o := range outbounds {
				m, ok := o.(map[string]any)
				if !ok {
					continue
				}
				typ, _ := m["type"].(string)
				members, isArr := m["outbounds"].([]any)
				if typ != "selector" || !isArr {
					continue
				}
				kept := []any{}
				for _, t := range members {
					if ts, ok := t.(string); ok && ts == deadTag {
						continue
					}
					kept = append(kept, t)
				}
				m["outbounds"] = kept
				if d, ok := m["default"].(string); ok && d == deadTag {
					mtag, _ := m["tag"].(string)
					if nd := prunedSelectorDefault(mtag, anysToStrs(kept)); nd != "" {
						m["default"] = nd
					} else {
						delete(m, "default") // TS undefined → JSON 键省略
					}
				}
			}
			sid := tagToServerID(deadTag)
			if sid != "" {
				delete(idToTagMap, sid)
				if _, has := gateInvalidNodes[sid]; !has {
					gateInvalidNodes[sid] = InvalidNodeInfo{
						ID:     sid,
						Tag:    deadTag,
						Reason: "代理链依赖的前置节点不存在（detour 引用无效）",
					}
				}
			}
			host.log("warn", `启动前配置校验：节点「`+deadTag+`」的 detour 引用无效，已剔除`)
			mutated = true
		}

		if mutated {
			for _, o := range outbounds {
				if m, ok := o.(map[string]any); ok {
					if m["tag"] == "proxy-selector" {
						if members, ok := m["outbounds"].([]any); ok && len(members) == 0 {
							return res, errors.New("没有可用的代理节点出站（节点代理链依赖无效）")
						}
					}
				}
			}
			// rule-sel 剔空 → 删该 selector outbound。
			for i := len(outbounds) - 1; i >= 0; i-- {
				m, ok := outbounds[i].(map[string]any)
				if !ok {
					continue
				}
				typ, _ := m["type"].(string)
				mtag, _ := m["tag"].(string)
				members, isArr := m["outbounds"].([]any)
				if typ == "selector" && mtag != "proxy-selector" && strings.HasPrefix(mtag, "rule-sel") &&
					isArr && len(members) == 0 {
					outbounds = append(outbounds[:i], outbounds[i+1:]...)
				}
			}
		}
	}

	res.outbounds = outbounds
	return res, nil
}

func anysToStrs(in []any) []string {
	out := []string{}
	for _, x := range in {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func serverExists(servers []ServerConfig, id string) bool {
	return findServer(servers, id) != nil
}

func findServer(servers []ServerConfig, id string) *ServerConfig {
	for i := range servers {
		if servers[i].ID == id {
			return &servers[i]
		}
	}
	return nil
}

func detourOf(servers []ServerConfig, id string) string {
	s := findServer(servers, id)
	if s == nil || s.Detour == nil {
		return ""
	}
	return *s.Detour
}
