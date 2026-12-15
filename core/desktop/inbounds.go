package desktop

// singbox-inbounds-builder.ts 直译：buildInbounds（mixed/探针/更新入站 + TUN inbound 平台相关装配）。

import (
	"strings"
)

const defaultMixedPort = 7890
const controlledTunDNSIP = "8.8.8.8"

// localProxyPort：mixedPort >0 用之；否则回退 httpPort；再否则 7890。
func localProxyPort(config *UserConfig) int {
	if config.MixedPort > 0 {
		return config.MixedPort
	}
	if config.HTTPPort > 0 {
		return config.HTTPPort
	}
	return defaultMixedPort
}

func controlAPIPort(config *UserConfig) int {
	if config.ControlPort > 0 {
		return config.ControlPort
	}
	return 9090
}

// buildInbounds：generateInbounds 直译。resolvedIps 可 nil（snapshot 路径无预解析）。
func buildInbounds(config *UserConfig, resolvedIps map[string]string, host *Host) []any {
	inbounds := []any{}
	modeType := strings.ToLower(config.ProxyModeType)
	if modeType == "" {
		modeType = "systemproxy"
	}

	listenAddr := "127.0.0.1"
	if config.AllowLan {
		listenAddr = "::"
	}

	// mixed inbound（HTTP+SOCKS 同口）。
	inbounds = append(inbounds, map[string]any{
		"type":        "mixed",
		"tag":         "mixed-in",
		"listen":      listenAddr,
		"listen_port": localProxyPort(config),
	})

	// 出口 IP 探针 inbound。
	if host.ProbeDirectPort > 0 && host.ProbeProxyPort > 0 {
		inbounds = append(inbounds,
			map[string]any{
				"type": "mixed", "tag": "probe-direct-in", "listen": "127.0.0.1", "listen_port": host.ProbeDirectPort,
			},
			map[string]any{
				"type": "http", "tag": "probe-proxy-in", "listen": "127.0.0.1", "listen_port": host.ProbeProxyPort,
			},
		)
	}

	// 探测池 inbound。
	for k, port := range host.ProbePoolPorts {
		inbounds = append(inbounds, map[string]any{
			"type": "http", "tag": "probe-in-" + itoa(k), "listen": "127.0.0.1", "listen_port": port,
		})
	}

	// 更新链路 inbound。
	if host.UpdateInPort > 0 {
		inbounds = append(inbounds, map[string]any{
			"type": "socks", "tag": "update-in", "listen": "127.0.0.1", "listen_port": host.UpdateInPort,
		})
	}

	// TUN inbound。
	if modeType == "tun" {
		shouldBypassLAN := config.BypassLAN == nil || *config.BypassLAN
		fakeipRanges := []string{}
		if usesFakeIp(config) && host.Platform != "linux" {
			fakeipRanges = append(fakeipRanges, fakeipInet4Range)
			if config.EnableIPv6 {
				fakeipRanges = append(fakeipRanges, fakeipInet6Range)
			}
		}
		engagedMeshCidrs := meshForcedRouteCidrs(meshForceRoutedServers(
			config.Servers,
			config.SelectedServerID,
			collectRuleTargetedServerIDs(effectiveCustomRules(config), effectiveAppRules(config)),
		))

		var excludeAddr []string
		if host.Platform == "win32" && shouldBypassLAN {
			bypassCidrs := bypassLanCidrs(effectiveBypassLan(config))
			win := computeWinBypassExclude(bypassCidrs, engagedMeshCidrs, host.OwnLanCidrs, fakeipRanges)
			excludeAddr = win.exclude
			if len(win.carvedMeshCidrs) > 0 {
				host.log("info", "Windows bypassLAN 排除表已为组网段开洞")
			}
			if len(win.meshSkippedOwnLan) > 0 {
				host.log("warn", "Windows：组网段与保护段重叠，未开洞")
			}
			// W2：被排除段内的非直连自定义规则架空告警。
			overridableRuleCidrs := []string{}
			for _, r := range effectiveCustomRules(config) {
				if r.Enabled && r.Action != "direct" {
					overridableRuleCidrs = append(overridableRuleCidrs, ruleIpCidrs(r)...)
				}
			}
			stillExcluded := []string{}
			for _, rc := range overridableRuleCidrs {
				if cidrOverlapsAny(rc, win.exclude) {
					stillExcluded = append(stillExcluded, rc)
				}
			}
			if len(stillExcluded) > 0 {
				conflict := []string{}
				for _, b := range bypassCidrs {
					for _, f := range win.exclude {
						if cidrContains(b, f) && cidrOverlapsAny(f, stillExcluded) {
							conflict = append(conflict, b)
							break
						}
					}
				}
				if len(conflict) > 0 {
					host.log("warn", "Windows：「绕过局域网」清单条目与非直连自定义规则段重叠")
				}
			}
		} else if host.Platform == "linux" {
			excludeAddr = []string{}
		} else {
			excludeAddr = []string{"127.0.0.0/8", "::1/128"}
		}

		// Windows 额外排除核心 DNS IP。
		if host.Platform == "win32" {
			merged := append(append([]string{}, bootstrapDirectDNSIPs...), controlledTunDNSIP)
			for _, ip := range dedupe(merged) {
				excludeAddr = append(excludeAddr, ip+"/32")
			}
			if customDNS := getCustomDomesticDnsEndpoint(config); customDNS != nil {
				if cidr := hostToExcludeCidr(customDNS.IP); cidr != "" {
					excludeAddr = append(excludeAddr, cidr)
				}
			}
		}

		// 节点 IP 排除（非 linux）。
		if host.Platform != "linux" {
			allServerIDs := []string{}
			seenIDs := map[string]bool{}
			if config.SelectedServerID != nil {
				allServerIDs = append(allServerIDs, *config.SelectedServerID)
				seenIDs[*config.SelectedServerID] = true
			}
			for _, r := range effectiveAppRules(config) {
				if r.TargetServerID != nil && !seenIDs[*r.TargetServerID] {
					seenIDs[*r.TargetServerID] = true
					allServerIDs = append(allServerIDs, *r.TargetServerID)
				}
			}
			for _, serverID := range allServerIDs {
				if serverID == "" {
					continue
				}
				server := findServer(config.Servers, serverID)
				if server == nil || server.Address == "" {
					continue
				}
				if isIpv4Host(server.Address) || isIpv6Host(server.Address) {
					if cidr := hostToExcludeCidr(server.Address); cidr != "" {
						excludeAddr = append(excludeAddr, cidr)
					}
				} else if resolvedIps != nil {
					if ip, ok := resolvedIps[serverID]; ok && ip != "" {
						if cidr := hostToExcludeCidr(ip); cidr != "" {
							excludeAddr = append(excludeAddr, cidr)
						}
					}
				}
			}
		}

		// 「连入来源排除」。
		var userInboundCidrs []string
		if config.TunConfig != nil {
			userInboundCidrs = config.TunConfig.InboundExcludeCidrs
		}
		if len(userInboundCidrs) > 0 && host.Platform == "linux" {
			host.log("warn", "Linux：服务端回包已由内核策略路由天然保护，「连入来源排除」不生效且会重新触发路由表分解引入回归，已忽略声明段。")
		} else if len(userInboundCidrs) > 0 {
			ownLan := []string{}
			if host.Platform == "darwin" {
				ownLan = host.OwnLanCidrs
			}
			userExclude := computeUserTunExclude(host.Platform, userInboundCidrs, engagedMeshCidrs, fakeipRanges, ownLan)
			excludeAddr = append(excludeAddr, userExclude.extra...)
			if userExclude.droppedInvalid > 0 {
				host.log("warn", "「连入来源排除」剔除非法/过宽网段")
			}
			if len(userExclude.droppedMeshOverlap) > 0 {
				host.log("warn", "「连入来源排除」与生效组网路由段重叠，已跳过排除")
			}
			if len(userExclude.droppedOwnLanMac) > 0 {
				host.log("warn", "macOS：「连入来源排除」与本机物理 LAN 相交，已跳过")
			}
			overridableRuleCidrs := []string{}
			for _, r := range effectiveCustomRules(config) {
				if r.Enabled && r.Action != "direct" {
					overridableRuleCidrs = append(overridableRuleCidrs, ruleIpCidrs(r)...)
				}
			}
			if len(overridableRuleCidrs) > 0 {
				conflict := []string{}
				for _, c := range userExclude.extra {
					if cidrOverlapsAny(c, overridableRuleCidrs) {
						conflict = append(conflict, c)
					}
				}
				if len(conflict) > 0 {
					host.log("warn", "「连入来源排除」与非直连自定义规则段重叠")
				}
			}
		}

		// Linux 加法态组网段与本机接口网段重叠告警。
		if host.Platform == "linux" && len(engagedMeshCidrs) > 0 {
			meshOwnLanOverlap := []string{}
			for _, m := range engagedMeshCidrs {
				if cidrOverlapsAny(m, host.OwnLanCidrs) {
					meshOwnLanOverlap = append(meshOwnLanOverlap, m)
				}
			}
			if len(meshOwnLanOverlap) > 0 {
				host.log("warn", "Linux：组网段与本机接口网段重叠")
			}
		}

		// TUN 地址（平台前缀 + inet4/inet6）。
		tunPrefix := "/16"
		if host.Platform == "darwin" {
			tunPrefix = "/30"
		}
		tunAddress := []any{}
		inet4 := ""
		if config.TunConfig != nil {
			inet4 = config.TunConfig.Inet4Address
		}
		if inet4 != "" {
			tunAddress = append(tunAddress, inet4)
		} else if host.TunInet4Address != "" {
			tunAddress = append(tunAddress, host.TunInet4Address+tunPrefix)
		} else {
			tunAddress = append(tunAddress, "172.19.0.1"+tunPrefix)
		}
		if config.EnableIPv6 {
			inet6 := ""
			if config.TunConfig != nil {
				inet6 = config.TunConfig.Inet6Address
			}
			if inet6 == "" {
				inet6 = "fdfe:dcba:9876::1/126"
			}
			tunAddress = append(tunAddress, inet6)
		}

		userStack := ""
		var userMtu any
		autoRoute := true
		strictRoute := true
		if config.TunConfig != nil {
			userStack = config.TunConfig.Stack
			userMtu = config.TunConfig.MTU
			if config.TunConfig.AutoRoute != nil {
				autoRoute = *config.TunConfig.AutoRoute
			}
			if config.TunConfig.StrictRoute != nil {
				strictRoute = *config.TunConfig.StrictRoute
			}
		}
		effectiveStack := resolveTunStack(userStack, host.Platform)
		effectiveMtu := resolveTunMtu(userMtu, host.Platform, effectiveStack)

		tunInbound := map[string]any{
			"type":         "tun",
			"tag":          "tun-in",
			"address":      tunAddress,
			"mtu":          effectiveMtu,
			"auto_route":   autoRoute,
			"strict_route": strictRoute,
			"stack":        effectiveStack,
		}
		if len(excludeAddr) > 0 {
			tunInbound["route_exclude_address"] = strsToAnys(excludeAddr)
		}

		if host.Platform == "win32" {
			tunInbound["interface_name"] = resolveWinTunInterfaceName(config)
		}

		// P6 MAC 过滤（仅 linux + autoRoute）。
		macMode := ""
		if config.TunConfig != nil {
			macMode = config.TunConfig.MacFilterMode
		}
		if macMode != "" && isTunMacFilterSupported(host.Platform) && autoRoute {
			macs := []string{}
			if config.TunConfig != nil {
				for _, m := range config.TunConfig.MacFilterList {
					if t := strings.TrimSpace(m); isValidMacAddress(t) {
						macs = append(macs, t)
					}
				}
			}
			if len(macs) > 0 {
				tunInbound["auto_redirect"] = true
				if macMode == "exclude" {
					tunInbound["exclude_mac_address"] = strsToAnys(macs)
				} else {
					tunInbound["include_mac_address"] = strsToAnys(macs)
				}
			}
		}

		// macOS http_proxy 平台配置。
		if host.Platform == "darwin" {
			tunInbound["platform"] = map[string]any{
				"http_proxy": map[string]any{
					"enabled":     true,
					"server":      "127.0.0.1",
					"server_port": localProxyPort(config),
				},
			}
		}

		inbounds = append(inbounds, tunInbound)
	}

	return inbounds
}
