package config

import (
	"strings"
)

// ---- direct-selection.ts ----

// DirectServerID 全局节点选择「直连」哨兵。
const DirectServerID = "__direct__"

func isDirectSelection(selected any) bool {
	s, ok := selected.(string)
	return ok && s == DirectServerID
}

// ---- endpoint-routes.ts 移植（校验/完备性所需的子集）----

func isAccountBasedProtocol(protocol string) bool {
	return strings.ToLower(protocol) == "tailscale"
}

var catchAllSet = map[string]bool{"0.0.0.0/0": true, "::/0": true}

var fullTunnelCIDRs = []string{"0.0.0.0/0", "::/0"}

func stripCatchAll(cidrs []string) []string {
	out := make([]string, 0, len(cidrs))
	for _, c := range cidrs {
		if !catchAllSet[strings.TrimSpace(c)] {
			out = append(out, c)
		}
	}
	return out
}

const tailnetCGNAT = "100.64.0.0/10"
const tailnetULAv6 = "fd7a:115c:a1e0::/48"

func strSliceField(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	arr, ok := m[key].([]any)
	if !ok {
		return nil
	}
	return anyListToStrings(arr)
}

func serverSubMap(server map[string]any, key string) map[string]any {
	sub, _ := asMap(server[key])
	return sub
}

func protocolOf(server map[string]any) string {
	p, _ := server["protocol"].(string)
	return strings.ToLower(p)
}

// endpointForcedRouteCIDRs：该 endpoint 节点应被强制路由到自身 tag 的具体 CIDR。
func endpointForcedRouteCIDRs(server map[string]any) []string {
	p := protocolOf(server)
	var raw []string
	if p == "wireguard" {
		raw = stripCatchAll(strSliceField(serverSubMap(server, "wireguardSettings"), "allowedIPs"))
	} else if p == "tailscale" {
		raw = append([]string{tailnetCGNAT, tailnetULAv6},
			stripCatchAll(strSliceField(serverSubMap(server, "tailscaleSettings"), "routes"))...)
	} else {
		return []string{}
	}
	// dedupeTrim
	trimmed := make([]string, 0, len(raw))
	for _, s := range raw {
		t := strings.TrimSpace(s)
		if t != "" {
			trimmed = append(trimmed, t)
		}
	}
	return dedupeStrings(trimmed)
}

// meshAllowsInternet：组网节点是否允许作外网出口。缺省 true。
func meshAllowsInternet(server map[string]any) bool {
	p := protocolOf(server)
	if p == "wireguard" {
		wg := serverSubMap(server, "wireguardSettings")
		if wg == nil {
			return true
		}
		v, ok := wg["allowInternet"]
		if !ok {
			return true
		}
		return v != false
	}
	if p == "tailscale" {
		ts := serverSubMap(server, "tailscaleSettings")
		if ts == nil {
			return false
		}
		exit, _ := ts["exitNode"].(string)
		return strings.TrimSpace(exit) != ""
	}
	return true
}

func meshNodeCarriesFullTunnel(server map[string]any) bool {
	return meshAllowsInternet(server)
}

// wireguardPeerAllowedIPs：Layer A cryptokey routing 段；空 → nil（空 allowed_ips=FATAL）。
func wireguardPeerAllowedIPs(server map[string]any) []string {
	specific := endpointForcedRouteCIDRs(server)
	if meshNodeCarriesFullTunnel(server) {
		return dedupeStrings(append(append([]string{}, specific...), fullTunnelCIDRs...))
	}
	if len(specific) > 0 {
		return specific
	}
	return nil
}

func isMeshNodeUnroutable(server map[string]any) bool {
	if protocolOf(server) == "wireguard" {
		return wireguardPeerAllowedIPs(server) == nil
	}
	return false
}

// ---- server-completeness.ts 移植 ----

// AllProtocols 受支持协议权威清单。
var AllProtocols = []string{
	"vless",
	"vmess",
	"trojan",
	"hysteria2",
	"shadowsocks",
	"anytls",
	"tuic",
	"naive",
	"snell",
	"socks",
	"http",
	"ssh",
	"wireguard",
	"tailscale",
	"custom",
	"enterprise",
}

func isKnownProtocol(p string) bool {
	for _, proto := range AllProtocols {
		if proto == p {
			return true
		}
	}
	return false
}

func nonEmptyStr(v any) bool {
	s, ok := v.(string)
	return ok && strings.TrimSpace(s) != ""
}

// isValidCustomOutbound：对象且含非空字符串 type。
func isValidCustomOutbound(outbound any) bool {
	m, ok := asMap(outbound)
	if !ok {
		return false
	}
	t, ok := m["type"].(string)
	return ok && strings.TrimSpace(t) != ""
}

// ProtocolRequirementError：缺失协议必填项的英文错误；齐备返回 ""。
// TS 返回 null 表示齐备——Go 用 "" 同样语义（错误文本恒非空）。
func ProtocolRequirementError(server map[string]any) string {
	if compat, ok := asMap(server["compatibilitySettings"]); ok {
		engine, _ := compat["engine"].(string)
		outbound := compat["outbound"]
		om, isObj := asMap(outbound)
		key := "type"
		if engine == "xray" {
			key = "protocol"
		}
		if (engine == "xray" || engine == "mihomo") && isObj {
			if t, ok := om[key].(string); ok && strings.TrimSpace(t) != "" {
				return ""
			}
		}
		return "Invalid native core node"
	}
	switch protocolOf(server) {
	case "vless":
		if nonEmptyStr(server["uuid"]) {
			return ""
		}
		return "VLESS server requires uuid"
	case "vmess":
		if nonEmptyStr(server["uuid"]) {
			return ""
		}
		return "VMess server requires uuid"
	case "trojan":
		if nonEmptyStr(server["password"]) {
			return ""
		}
		return "Trojan server requires password"
	case "hysteria2":
		if nonEmptyStr(server["password"]) {
			return ""
		}
		return "Hysteria2 server requires password"
	case "anytls":
		if nonEmptyStr(server["password"]) {
			return ""
		}
		return "AnyTLS server requires password"
	case "tuic":
		if nonEmptyStr(server["uuid"]) && nonEmptyStr(server["password"]) {
			return ""
		}
		return "TUIC server requires uuid and password"
	case "naive":
		if nonEmptyStr(server["username"]) && nonEmptyStr(server["password"]) {
			return ""
		}
		return "Naive server requires username and password"
	case "snell":
		snell := serverSubMap(server, "snellSettings")
		version := float64(-1)
		if snell != nil {
			version = asNum(snell["version"])
		}
		if nonEmptyStr(server["password"]) && (version == 4 || version == 6) {
			return ""
		}
		return "Snell server requires psk and version (4 or 6)"
	case "shadowsocks":
		ss := serverSubMap(server, "shadowsocksSettings")
		if ss != nil && nonEmptyStr(ss["method"]) && nonEmptyStr(ss["password"]) {
			return ""
		}
		return "Shadowsocks server requires encryption method and password"
	case "wireguard":
		wg := serverSubMap(server, "wireguardSettings")
		if wg != nil && nonEmptyStr(wg["privateKey"]) && nonEmptyStr(wg["peerPublicKey"]) {
			if la, ok := wg["localAddress"].([]any); ok && len(la) > 0 {
				return ""
			}
		}
		return "WireGuard server requires privateKey, peerPublicKey and localAddress"
	case "socks", "http", "ssh":
		return ""
	case "enterprise":
		es := serverSubMap(server, "enterpriseSettings")
		if es != nil && truthy(es["profileId"]) && truthy(es["gateway"]) && truthy(es["client"]) {
			return ""
		}
		return "Enterprise node requires a stored gateway identity"
	case "tailscale":
		return ""
	case "custom":
		cs := serverSubMap(server, "customSettings")
		if cs != nil && isValidCustomOutbound(cs["outbound"]) {
			return ""
		}
		return `Custom protocol requires a JSON outbound object with a "type" field`
	default:
		p := protocolOf(server)
		if p == "" {
			p = "(empty)"
		}
		return "Unsupported protocol: " + p
	}
}

// IsServerComplete：节点配置齐备可启动代理。
func IsServerComplete(server map[string]any) bool {
	if server == nil {
		return false
	}
	p := protocolOf(server)
	if !isKnownProtocol(p) {
		return false
	}
	if !isAccountBasedProtocol(p) && p != "custom" {
		addr, _ := server["address"].(string)
		if strings.TrimSpace(addr) == "" {
			return false
		}
		port, ok := server["port"].(float64)
		if !ok || !isInteger(port) || port < 1 || port > 65535 {
			return false
		}
	}
	if isMeshNodeUnroutable(server) {
		return false
	}
	return ProtocolRequirementError(server) == ""
}
