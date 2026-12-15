package business

import (
	"strings"
)

// ---- server-completeness.ts + endpoint-routes.ts 组网谓词子集的移植（map 文档模型） ----
// 仅移植业务编排消费的面：兜底出口可用性（isViableFallbackExit 链路）。
// 配置文档中节点为 map[string]any；JS 的 || 链与 ?. 短路按 Go 显式实现。

var knownProtocols = map[string]bool{
	"vless": true, "vmess": true, "trojan": true, "hysteria2": true, "shadowsocks": true,
	"anytls": true, "tuic": true, "naive": true, "snell": true, "socks": true,
	"http": true, "ssh": true, "wireguard": true, "tailscale": true, "custom": true,
	"enterprise": true,
}

func protocolOf(server map[string]any) string {
	p, _ := server["protocol"].(string)
	return strings.ToLower(p)
}

func isEndpointProtocol(protocol string) bool {
	p := strings.ToLower(protocol)
	return p == "wireguard" || p == "tailscale"
}

func isAccountBasedProtocol(protocol string) bool {
	return strings.ToLower(protocol) == "tailscale"
}

func nestedMap(m map[string]any, key string) (map[string]any, bool) {
	v, ok := m[key]
	if !ok {
		return nil, false
	}
	return asMap(v)
}

func dedupeTrimList(list []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(list))
	for _, s := range list {
		t := strings.TrimSpace(s)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

var catchAllCidrs = map[string]bool{"0.0.0.0/0": true, "::/0": true}

func stripCatchAll(cidrs []string) []string {
	out := make([]string, 0, len(cidrs))
	for _, c := range cidrs {
		if !catchAllCidrs[strings.TrimSpace(c)] {
			out = append(out, c)
		}
	}
	return out
}

// endpointForcedRouteCidrs：WG=allowedIPs 去 catch-all；TS=tailnet 段 + routes 去 catch-all。
func endpointForcedRouteCidrs(server map[string]any) []string {
	p := protocolOf(server)
	var raw []string
	if p == "wireguard" {
		wg, _ := nestedMap(server, "wireguardSettings")
		raw = stripCatchAll(stringList(wg["allowedIPs"]))
	} else if p == "tailscale" {
		ts, _ := nestedMap(server, "tailscaleSettings")
		raw = append([]string{"100.64.0.0/10", "fd7a:115c:a1e0::/48"}, stripCatchAll(stringList(ts["routes"]))...)
	} else {
		return nil
	}
	return dedupeTrimList(raw)
}

// meshAllowsInternet：WG allowInternet!==false；TS 由 exitNode 派生；非组网恒 true。
func meshAllowsInternet(server map[string]any) bool {
	p := protocolOf(server)
	if p == "wireguard" {
		wg, _ := nestedMap(server, "wireguardSettings")
		v, present := wg["allowInternet"]
		return !(present && v == false)
	}
	if p == "tailscale" {
		ts, _ := nestedMap(server, "tailscaleSettings")
		return jsTrimNonEmpty(ts["exitNode"])
	}
	return true
}

// meshNodeCarriesFullTunnel = meshAllowsInternet。
func meshNodeCarriesFullTunnel(server map[string]any) bool {
	return meshAllowsInternet(server)
}

// wireguardPeerAllowedIps：全隧道 → specific ∪ {0/0,::/0}；off/空 → specific（空 nil）。
func wireguardPeerAllowedIps(server map[string]any) []string {
	specific := endpointForcedRouteCidrs(server)
	if meshNodeCarriesFullTunnel(server) {
		return dedupeStrings(append(append([]string{}, specific...), "0.0.0.0/0", "::/0"))
	}
	if len(specific) > 0 {
		return specific
	}
	return nil
}

func isMeshNodeUnroutable(server map[string]any) bool {
	if protocolOf(server) == "wireguard" {
		return wireguardPeerAllowedIps(server) == nil
	}
	return false
}

// isValidCustomOutbound：对象且含非空字符串 type。
func isValidCustomOutbound(outbound any) bool {
	m, ok := asMap(outbound)
	if !ok {
		return false
	}
	return jsTrimNonEmpty(m["type"])
}

// protocolRequirementError：缺失协议必填项的英文错误；齐备返回空串。
func protocolRequirementError(server map[string]any) string {
	if compat, ok := nestedMap(server, "compatibilitySettings"); ok && compat != nil {
		engine := asStr(compat["engine"])
		outbound, isObj := nestedMap(compat, "outbound")
		key := "type"
		if engine == "xray" {
			key = "protocol"
		}
		if (engine == "xray" || engine == "mihomo") && isObj && jsTrimNonEmpty(outbound[key]) {
			return ""
		}
		return "Invalid native core node"
	}
	switch protocolOf(server) {
	case "vless":
		if jsTrimNonEmpty(server["uuid"]) {
			return ""
		}
		return "VLESS server requires uuid"
	case "vmess":
		if jsTrimNonEmpty(server["uuid"]) {
			return ""
		}
		return "VMess server requires uuid"
	case "trojan":
		if jsTrimNonEmpty(server["password"]) {
			return ""
		}
		return "Trojan server requires password"
	case "hysteria2":
		if jsTrimNonEmpty(server["password"]) {
			return ""
		}
		return "Hysteria2 server requires password"
	case "anytls":
		if jsTrimNonEmpty(server["password"]) {
			return ""
		}
		return "AnyTLS server requires password"
	case "tuic":
		if jsTrimNonEmpty(server["uuid"]) && jsTrimNonEmpty(server["password"]) {
			return ""
		}
		return "TUIC server requires uuid and password"
	case "naive":
		if jsTrimNonEmpty(server["username"]) && jsTrimNonEmpty(server["password"]) {
			return ""
		}
		return "Naive server requires username and password"
	case "snell":
		snell, _ := nestedMap(server, "snellSettings")
		version := asNum(snell["version"])
		if jsTrimNonEmpty(server["password"]) && (version == 4 || version == 6) {
			return ""
		}
		return "Snell server requires psk and version (4 or 6)"
	case "shadowsocks":
		ss, _ := nestedMap(server, "shadowsocksSettings")
		if jsTrimNonEmpty(ss["method"]) && jsTrimNonEmpty(ss["password"]) {
			return ""
		}
		return "Shadowsocks server requires encryption method and password"
	case "wireguard":
		wg, _ := nestedMap(server, "wireguardSettings")
		local, _ := wg["localAddress"].([]any)
		if jsTrimNonEmpty(wg["privateKey"]) && jsTrimNonEmpty(wg["peerPublicKey"]) && len(local) > 0 {
			return ""
		}
		return "WireGuard server requires privateKey, peerPublicKey and localAddress"
	case "socks", "http", "ssh":
		return ""
	case "enterprise":
		es, ok := nestedMap(server, "enterpriseSettings")
		if ok && jsTruthyStr(es["profileId"]) && es["gateway"] != nil && es["client"] != nil {
			return ""
		}
		return "Enterprise node requires a stored gateway identity"
	case "tailscale":
		return ""
	case "custom":
		cs, _ := nestedMap(server, "customSettings")
		if isValidCustomOutbound(cs["outbound"]) {
			return ""
		}
		return "Custom protocol requires a JSON outbound object with a \"type\" field"
	default:
		p := protocolOf(server)
		if p == "" {
			p = "(empty)"
		}
		return "Unsupported protocol: " + p
	}
}

// isServerComplete：存在 + address/port 合法 + 协议必填齐备 + 协议受支持。
func isServerComplete(server map[string]any) bool {
	if server == nil {
		return false
	}
	p := protocolOf(server)
	if !knownProtocols[p] {
		return false
	}
	if !isAccountBasedProtocol(p) && p != "custom" {
		if !jsTrimNonEmpty(server["address"]) {
			return false
		}
		port := asNum(server["port"])
		if port != float64(int64(port)) || port < 1 || port > 65535 {
			return false
		}
	}
	if isMeshNodeUnroutable(server) {
		return false
	}
	return protocolRequirementError(server) == ""
}
