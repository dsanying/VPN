package core

// speedtest_config.go — SpeedTestService.generateProxyTestConfig 移植（geo DNS 测速配置生成）。
// 语义契约：poc/golden-speedtest/proxy-config.json。
//
// 关键不变量（与 TS 注释同源）：
//   - 代理出站目标域名 ATYP=domain 透传出口远程解析，严禁 sniff/本地解析目标。
//   - 端点（WG/TS，L3）目标必本地解析 → inbound 键控 dns.rule 定向穿隧道 223.5.5.5（AliDNS ECS
//     按出口地理返 IP）；纯 v4 localAddress 前置 AAAA predefined 空 NOERROR 抑制（顺序有牙：
//     抑制恒在同 inbound 的 route catch-all 之前）；恒不下发顶层 dns.strategy。
//   - 节点 server 地址解析走 dns-direct（local，当前网络 DNS），不写系统 DNS。

// SpeedTestUsable：一个可测节点及其预构造出站（endpoint 协议进 endpoints[]，其余进 outbounds[]）。
type SpeedTestUsable struct {
	Server   ServerConfig
	Tag      string
	Outbound map[string]any
}

// isEndpointProtocol：wireguard/tailscale 顶层 endpoints[] 协议（单一真值同源）。
func isEndpointProtocol(protocol string) bool {
	p := lowerASCII(protocol)
	return p == "wireguard" || p == "tailscale"
}

// GenerateProxyTestConfig：logLevel 取宿生日志级别（debug → 测速核同提级，否则 warn）。
func GenerateProxyTestConfig(usable []SpeedTestUsable, serverPortMap map[string]int, logLevel string) map[string]any {
	inbounds := []any{}
	outbounds := []any{}
	endpoints := []any{}
	routeRules := []any{}
	dnsServers := []any{
		map[string]any{"tag": "dns-direct", "type": "local"},
	}
	dnsRules := []any{}

	for _, u := range usable {
		port, ok := serverPortMap[u.Server.ID]
		if !ok || port == 0 {
			continue
		}
		id8 := u.Server.ID
		inboundTag := "http-in-" + id8
		inbounds = append(inbounds, map[string]any{
			"type": "http", "tag": inboundTag, "listen": "127.0.0.1", "listen_port": port,
		})
		routeRules = append(routeRules, map[string]any{
			"inbound": []string{inboundTag}, "action": "route", "outbound": u.Tag,
		})
		outboundType, _ := u.Outbound["type"].(string)
		if isEndpointProtocol(outboundType) {
			endpoints = append(endpoints, u.Outbound)
			exitDNSTag := "dns-exit-" + id8
			dnsServers = append(dnsServers, map[string]any{
				"tag": exitDNSTag, "type": "udp", "server": "223.5.5.5", "server_port": 53,
				"detour": u.Tag, // 查询穿本端点隧道 → AliDNS 按出口地理(ECS)返 IP
			})
			// 族别偏好：WG localAddress 含 v6 → 内核默认并发 A/AAAA 且 v4 排前（不下发任何东西）；
			// 纯 v4 → AAAA 前置 predefined 空 NOERROR（等价旧 ipv4_only）。
			hasV6 := false
			if u.Server.WireGuardSettings != nil {
				for _, a := range u.Server.WireGuardSettings.LocalAddress {
					if containsByte(a, ':') {
						hasV6 = true
						break
					}
				}
			}
			if !hasV6 {
				dnsRules = append(dnsRules, map[string]any{
					"inbound": []string{inboundTag}, "query_type": []string{"AAAA"},
					"action": "predefined", "rcode": "NOERROR",
				})
			}
			dnsRules = append(dnsRules, map[string]any{
				"inbound": []string{inboundTag}, "action": "route",
				"server": exitDNSTag, "disable_cache": true,
			})
		} else {
			outbounds = append(outbounds, u.Outbound)
		}
	}

	outbounds = append(outbounds, map[string]any{"type": "direct", "tag": "direct"})

	dns := map[string]any{"servers": dnsServers}
	if len(dnsRules) > 0 {
		dns["rules"] = dnsRules
	}
	level := "warn"
	if logLevel == "debug" {
		level = "debug"
	}
	config := map[string]any{
		"log":       map[string]any{"level": level},
		"dns":       dns,
		"inbounds":  inbounds,
		"outbounds": outbounds,
		"route": map[string]any{
			"rules":                   routeRules,
			"auto_detect_interface":   true,
			"default_domain_resolver": "dns-direct",
		},
	}
	if len(endpoints) > 0 {
		config["endpoints"] = endpoints
	}
	return config
}

func containsByte(s string, c byte) bool {
	return indexByteStr(s, c) >= 0
}
