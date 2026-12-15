package core

// speedtest_outbound.go — SpeedTestService.buildOutbound 移植（legacy 构造器，仅 hysteria2/tuic；
// 其他协议 → nil，须由完整构造器 ProxyManager.buildSpeedTestOutbound 注入）。
// 语义契约：poc/golden-speedtest/legacy-outbound.json。

// BuildSpeedTestLegacyOutbound：hysteria2/tuic 的测速出站构造；其余协议 nil。
func BuildSpeedTestLegacyOutbound(server ServerConfig, tag string) map[string]any {
	protocol := lowerASCII(server.Protocol)
	if protocol != "hysteria2" && protocol != "tuic" {
		return nil
	}

	outbound := map[string]any{
		"type":        protocol,
		"tag":         tag,
		"server":      server.Address,
		"server_port": server.Port,
	}

	if protocol == "hysteria2" {
		if server.Password != nil {
			outbound["password"] = *server.Password
		}
		if h := server.Hysteria2Settings; h != nil {
			if h.UpMbps != 0 {
				outbound["up_mbps"] = h.UpMbps
			}
			if h.DownMbps != 0 {
				outbound["down_mbps"] = h.DownMbps
			}
			if h.Obfs != nil && h.Obfs.Type != nil && *h.Obfs.Type != "" &&
				h.Obfs.Password != nil && *h.Obfs.Password != "" {
				outbound["obfs"] = map[string]any{
					"type":     *h.Obfs.Type,
					"password": *h.Obfs.Password,
				}
			}
			if h.Network != nil && *h.Network != "" {
				outbound["network"] = *h.Network
			}
		}
	}

	if protocol == "tuic" {
		if server.UUID != nil {
			outbound["uuid"] = *server.UUID
		}
		if server.Password != nil {
			outbound["password"] = *server.Password
		}
		if t := server.TuicSettings; t != nil {
			if t.CongestionControl != nil && *t.CongestionControl != "" {
				outbound["congestion_control"] = *t.CongestionControl
			}
			if t.UDPRelayMode != nil && *t.UDPRelayMode != "" {
				outbound["udp_relay_mode"] = *t.UDPRelayMode
			}
			if t.ZeroRTTHandshake != nil {
				outbound["zero_rtt_handshake"] = *t.ZeroRTTHandshake
			}
			// heartbeat 经 normalizeDuration 收敛：裸毫秒整数/数字串补 ms，带单位透传。
			if heartbeat, ok := normalizeDuration(t.Heartbeat); ok {
				outbound["heartbeat"] = heartbeat
			}
		}
	}

	// TLS（hysteria2/tuic 强制开启）。
	serverName := server.Address
	allowInsecure := false
	if server.TLSSettings != nil {
		if server.TLSSettings.ServerName != nil && *server.TLSSettings.ServerName != "" {
			serverName = *server.TLSSettings.ServerName
		}
		allowInsecure = server.TLSSettings.AllowInsecure
	}
	tls := map[string]any{
		"enabled":     true,
		"server_name": serverName,
		"insecure":    allowInsecure,
	}
	// TS `if (server.tlsSettings?.alpn)` 为真值检查：空数组亦真值 → 非 nil 即下发（含空数组）。
	if server.TLSSettings != nil && server.TLSSettings.Alpn != nil {
		tls["alpn"] = server.TLSSettings.Alpn
	}
	outbound["tls"] = tls

	return outbound
}
