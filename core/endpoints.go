package core

import (
	"errors"
	"strings"
)

// ---- warp.ts / endpoint-routes.ts 的组网谓词 ----

const warpEndpointDomain = "cloudflareclient.com"

func isWarpServer(server ServerConfig) bool {
	if strings.ToLower(server.Protocol) != "wireguard" {
		return false
	}
	if server.WireGuardSettings != nil && server.WireGuardSettings.WarpDevice != nil {
		return true
	}
	return strings.Contains(strings.ToLower(server.Address), warpEndpointDomain)
}

var fullTunnelCIDRs = []string{"0.0.0.0/0", "::/0"}

func isCatchAll(c string) bool {
	t := strings.TrimSpace(c)
	return t == "0.0.0.0/0" || t == "::/0"
}

func stripCatchAll(cidrs []string) []string {
	out := []string{}
	for _, c := range cidrs {
		if !isCatchAll(c) {
			out = append(out, c)
		}
	}
	return out
}

const (
	tailnetCGNAT   = "100.64.0.0/10"
	tailnetULAv6   = "fd7a:115c:a1e0::/48"
	tsSystemIfName = "shadowvpn-ts"
	wgSystemIfName = "shadowvpn-wg"
)

func endpointForcedRouteCIDRs(server ServerConfig) []string {
	p := strings.ToLower(server.Protocol)
	var raw []string
	switch p {
	case "wireguard":
		if server.WireGuardSettings != nil {
			raw = stripCatchAll(server.WireGuardSettings.AllowedIPs)
		}
	case "tailscale":
		raw = []string{tailnetCGNAT, tailnetULAv6}
		if server.TailscaleSettings != nil {
			raw = append(raw, stripCatchAll(server.TailscaleSettings.Routes)...)
		}
	default:
		return []string{}
	}
	return dedupeTrim(raw)
}

// meshAllowsInternet：缺省 true；Tailscale 由 exit_node 派生。
func meshAllowsInternet(server ServerConfig) bool {
	p := strings.ToLower(server.Protocol)
	if p == "wireguard" {
		if server.WireGuardSettings != nil && server.WireGuardSettings.AllowInternet != nil {
			return *server.WireGuardSettings.AllowInternet
		}
		return true
	}
	if p == "tailscale" {
		return server.TailscaleSettings != nil && server.TailscaleSettings.ExitNode != nil &&
			strings.TrimSpace(*server.TailscaleSettings.ExitNode) != ""
	}
	return true
}

func meshNodeCarriesFullTunnel(server ServerConfig) bool { return meshAllowsInternet(server) }

// meshUsesSystemInterface：reverseMesh=true 且非 WARP（WG）。
func meshUsesSystemInterface(server ServerConfig) bool {
	p := strings.ToLower(server.Protocol)
	if p == "wireguard" {
		if isWarpServer(server) {
			return false
		}
		return server.WireGuardSettings != nil && server.WireGuardSettings.ReverseMesh
	}
	if p == "tailscale" {
		return server.TailscaleSettings != nil && server.TailscaleSettings.ReverseMesh
	}
	return false
}

// wireguardPeerAllowedIps：allowInternet=on → specific ∪ {0/0,::/0}；off → specific（空 → nil）。
func wireguardPeerAllowedIPs(server ServerConfig) []string {
	specific := endpointForcedRouteCIDRs(server)
	if meshNodeCarriesFullTunnel(server) {
		return dedupe(append(append([]string{}, specific...), fullTunnelCIDRs...))
	}
	if len(specific) > 0 {
		return specific
	}
	return nil
}

// ---- singbox-endpoints.ts ----

func buildWireGuardEndpoint(server ServerConfig, tag string, domainResolverTag any, platform string) (map[string]any, error) {
	s := server.WireGuardSettings
	if s == nil || s.PrivateKey == "" || s.PeerPublicKey == "" || len(s.LocalAddress) == 0 {
		return nil, errors.New("WireGuard 配置缺少 privateKey/peerPublicKey/localAddress")
	}
	allowedIPs := wireguardPeerAllowedIPs(server)
	if allowedIPs == nil {
		return nil, errors.New("WireGuard 节点无可路由网段（关外网 或 system 内核接口 且无具体段）：空 allowed_ips 会致 sing-box FATAL")
	}
	ep := map[string]any{
		"type": "wireguard",
		"tag":  tag,
	}
	// 域名 server 才需 domain_resolver（IP 字面量直拨）
	if domainResolverTag != nil && !isIPLiteral(server.Address) {
		ep["domain_resolver"] = domainResolverTag
	}
	usesSystem := meshUsesSystemInterface(server)
	ep["system"] = usesSystem
	if usesSystem && platform != "darwin" {
		ep["name"] = wgSystemIfName
	}
	mtu := 1408
	if s.MTU > 0 {
		mtu = s.MTU
	}
	ep["mtu"] = mtu
	ep["address"] = s.LocalAddress
	ep["private_key"] = s.PrivateKey

	peer := map[string]any{
		"address":     server.Address,
		"port":        server.Port,
		"public_key":  s.PeerPublicKey,
		"allowed_ips": allowedIPs,
	}
	if s.PreSharedKey != nil && *s.PreSharedKey != "" {
		peer["pre_shared_key"] = *s.PreSharedKey
	}
	keepalive := 25
	if s.PersistentKeepalive > 0 {
		keepalive = s.PersistentKeepalive
	}
	peer["persistent_keepalive_interval"] = keepalive
	if len(s.Reserved) == 3 {
		peer["reserved"] = s.Reserved
	}
	ep["peers"] = []any{peer}
	return ep, nil
}

// trimNonEmpty：trim + 去空但【不去重】（与 TS advertiseRoutes/advertiseTags 的 map/filter 一致）。
func trimNonEmpty(list []string) []string {
	out := []string{}
	for _, s := range list {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func buildTailscaleEndpoint(server ServerConfig, tag, stateDir, platform string) map[string]any {
	ts := server.TailscaleSettings
	ep := map[string]any{"type": "tailscale", "tag": tag, "state_directory": stateDir}
	if ts == nil {
		return ep
	}
	if ts.AuthKey != nil && strings.TrimSpace(*ts.AuthKey) != "" {
		ep["auth_key"] = strings.TrimSpace(*ts.AuthKey)
	}
	if ts.ControlURL != nil && strings.TrimSpace(*ts.ControlURL) != "" {
		ep["control_url"] = strings.TrimSpace(*ts.ControlURL)
	}
	if ts.Hostname != nil && strings.TrimSpace(*ts.Hostname) != "" {
		ep["hostname"] = strings.TrimSpace(*ts.Hostname)
	}
	// exit_node 仅在节点承载全隧道时下发
	if meshNodeCarriesFullTunnel(server) && ts.ExitNode != nil && strings.TrimSpace(*ts.ExitNode) != "" {
		ep["exit_node"] = strings.TrimSpace(*ts.ExitNode)
		if ts.ExitNodeAllowLANAccess {
			ep["exit_node_allow_lan_access"] = true
		}
	}
	if ts.AcceptRoutes {
		ep["accept_routes"] = true
	}
	if ts.Ephemeral {
		ep["ephemeral"] = true
	}
	if adv := trimNonEmpty(ts.AdvertiseRoutes); len(adv) > 0 {
		ep["advertise_routes"] = adv
	}
	if advTags := trimNonEmpty(ts.AdvertiseTags); len(advTags) > 0 {
		ep["advertise_tags"] = advTags
	}
	if ts.SSHServer {
		ep["ssh_server"] = true
	}
	if ts.RelayServerPort > 0 {
		ep["relay_server_port"] = ts.RelayServerPort
	}
	if meshUsesSystemInterface(server) {
		ep["system_interface"] = true
		if platform != "darwin" {
			ep["system_interface_name"] = tsSystemIfName
		}
	}
	return ep
}
