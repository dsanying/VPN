package core

import (
	"errors"
	"regexp"
	"strings"
)

// CoreBridge：compatibility engine（xray/mihomo）的本地桥接 socks 入口。
type CoreBridge struct {
	Port     int
	Username string
	Password string
}

// compatibilityEngine：节点是否需外挂兼容内核（core-capabilities.ts）。
func compatibilityEngine(server ServerConfig) string {
	if server.CompatibilitySettings != nil {
		return server.CompatibilitySettings.Engine
	}
	network := ""
	if server.Network != nil {
		network = *server.Network
	}
	if network == "xhttp" {
		return "xray"
	}
	if strings.ToLower(server.Protocol) == "vless" && server.Encryption != nil && *server.Encryption != "" && *server.Encryption != "none" {
		return "xray"
	}
	return ""
}

func isQuicManagedTLS(protocol string) bool {
	p := strings.ToLower(protocol)
	return p == "hysteria2" || p == "tuic"
}

func shouldEmitTLSEngine(engine string, platform string) bool {
	return (engine == "windows" && platform == "win32") || (engine == "apple" && platform == "darwin")
}

func buildBridgeOutbound(tag string, bridge CoreBridge) map[string]any {
	return map[string]any{
		"type":        "socks",
		"tag":         tag,
		"server":      "127.0.0.1",
		"server_port": bridge.Port,
		"version":     "5",
		"username":    bridge.Username,
		"password":    bridge.Password,
	}
}

type OutboundHost struct {
	Platform string
	Arch     string
}

func strOrNil(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// buildProxyOutbound 直译 singbox-proxy-outbound.ts。
// nodeResolverTag：dns-native 结构形态 {server, strategy}（android 调用方恒传结构化）。
func buildProxyOutbound(server ServerConfig, idToTag map[string]string, nodeResolver any, bridges map[string]CoreBridge, host OutboundHost) (map[string]any, error) {
	tag := idToTag[server.ID]
	if tag == "" {
		tag = "proxy-" + server.ID
	}

	if compatibilityEngine(server) != "" {
		bridge, ok := bridges[server.ID]
		if !ok {
			return nil, errors.New("Compatibility core is not ready")
		}
		return buildBridgeOutbound(tag, bridge), nil
	}

	protocol := strings.ToLower(server.Protocol)
	tlsProtocols := map[string]bool{"trojan": true, "anytls": true, "hysteria2": true, "tuic": true}

	// 自定义协议（raw-JSON 透传）：原样下发、强制覆盖 tag、剥离 detour。
	if protocol == "custom" {
		out := map[string]any{}
		if server.CustomSettings != nil {
			for k, v := range server.CustomSettings.Outbound {
				if k == "detour" {
					continue
				}
				out[k] = v
			}
		}
		out["tag"] = tag
		return out, nil
	}

	outbound := map[string]any{
		"type":            protocol,
		"tag":             tag,
		"server":          server.Address,
		"server_port":     server.Port,
		"domain_resolver": nodeResolver,
	}

	// vless/vmess UDP 封装：默认 xudp；显式空串则省略。
	packetEncoding := "xudp"
	if server.PacketEncoding != nil {
		packetEncoding = *server.PacketEncoding
	}

	switch protocol {
	case "vless":
		if server.UUID != nil {
			outbound["uuid"] = *server.UUID
		}
		if server.Flow != nil && *server.Flow != "" {
			outbound["flow"] = *server.Flow
		}
		if packetEncoding != "" {
			outbound["packet_encoding"] = packetEncoding
		}
	case "vmess":
		if server.UUID != nil {
			outbound["uuid"] = *server.UUID
		}
		sec := "auto"
		if server.VmessSecurity != nil && *server.VmessSecurity != "" {
			sec = *server.VmessSecurity
		}
		outbound["security"] = sec
		alterID := 0
		if server.AlterID != nil {
			alterID = *server.AlterID
		}
		outbound["alter_id"] = alterID
		if packetEncoding != "" {
			outbound["packet_encoding"] = packetEncoding
		}
	case "trojan":
		if server.Password != nil {
			outbound["password"] = *server.Password
		}
	case "hysteria2":
		if server.Password != nil {
			outbound["password"] = *server.Password
		}
		if s := server.Hysteria2Settings; s != nil {
			// TS 为 truthy 判定：非零即下发（含负数，脏输入由 sing-box check 拒）
			if s.UpMbps != 0 {
				outbound["up_mbps"] = s.UpMbps
			}
			if s.DownMbps != 0 {
				outbound["down_mbps"] = s.DownMbps
			}
			if obfs := s.Obfs; obfs != nil && obfs.Type != nil && *obfs.Type != "" && obfs.Password != nil && *obfs.Password != "" {
				o := map[string]any{"type": *obfs.Type, "password": *obfs.Password}
				if *obfs.Type == "gecko" {
					if obfs.MinPacketSize != nil && *obfs.MinPacketSize > 0 {
						o["min_packet_size"] = *obfs.MinPacketSize
					}
					if obfs.MaxPacketSize != nil && *obfs.MaxPacketSize > 0 {
						o["max_packet_size"] = *obfs.MaxPacketSize
					}
				}
				outbound["obfs"] = o
			}
			if s.BBRProfile != nil && *s.BBRProfile != "" {
				outbound["bbr_profile"] = *s.BBRProfile
			}
			if s.DisableChromeParrot {
				outbound["disable_chrome_parrot"] = true
			}
			if s.Network != nil && *s.Network != "" {
				outbound["network"] = *s.Network
			}
		}
	case "snell":
		s := server.SnellSettings
		if s != nil {
			outbound["version"] = s.Version
		}
		if server.Password != nil {
			outbound["psk"] = *server.Password
		}
		if s != nil {
			if s.Userkey != nil && *s.Userkey != "" {
				outbound["userkey"] = *s.Userkey
			}
			if s.Reuse {
				outbound["reuse"] = true
			}
			if s.Network != nil && *s.Network != "" {
				outbound["network"] = *s.Network
			}
			if s.Version == 4 {
				if s.ObfsMode != nil && *s.ObfsMode != "" && *s.ObfsMode != "none" {
					outbound["obfs_mode"] = *s.ObfsMode
					host := "bing.com"
					if s.ObfsHost != nil && *s.ObfsHost != "" {
						host = *s.ObfsHost
					}
					outbound["obfs_host"] = host
				}
			} else if s.Version == 6 {
				if s.Mode != nil && *s.Mode != "" && *s.Mode != "default" {
					outbound["mode"] = *s.Mode
				}
			}
		}
	case "anytls":
		if server.Password != nil {
			outbound["password"] = *server.Password
		}
		if s := server.AnyTLSSettings; s != nil {
			if v, ok := normalizeDuration(s.IdleSessionCheckInterval); ok {
				outbound["idle_session_check_interval"] = v
			}
			if v, ok := normalizeDuration(s.IdleSessionTimeout); ok {
				outbound["idle_session_timeout"] = v
			}
			if s.MinIdleSession != nil {
				outbound["min_idle_session"] = *s.MinIdleSession
			}
		}
	case "shadowsocks":
		if server.ShadowsocksSettings == nil {
			return nil, errors.New("Shadowsocks server " + server.Name + " missing settings")
		}
		outbound["method"] = server.ShadowsocksSettings.Method
		outbound["password"] = server.ShadowsocksSettings.Password
		if server.ShadowsocksSettings.Plugin != nil && *server.ShadowsocksSettings.Plugin != "" {
			outbound["plugin"] = *server.ShadowsocksSettings.Plugin
			if server.ShadowsocksSettings.PluginOptions != nil {
				outbound["plugin_opts"] = *server.ShadowsocksSettings.PluginOptions
			}
		}
	case "tuic":
		if server.UUID != nil {
			outbound["uuid"] = *server.UUID
		}
		if server.Password != nil {
			outbound["password"] = *server.Password
		}
		if s := server.TuicSettings; s != nil {
			if s.CongestionControl != nil && *s.CongestionControl != "" {
				outbound["congestion_control"] = *s.CongestionControl
			}
			if s.UDPRelayMode != nil && *s.UDPRelayMode != "" {
				outbound["udp_relay_mode"] = *s.UDPRelayMode
			}
			if s.ZeroRTTHandshake != nil {
				outbound["zero_rtt_handshake"] = *s.ZeroRTTHandshake
			}
			if v, ok := normalizeDuration(s.Heartbeat); ok {
				outbound["heartbeat"] = v
			}
		}
	case "naive":
		if server.Username != nil {
			outbound["username"] = *server.Username
		}
		if server.Password != nil {
			outbound["password"] = *server.Password
		}
		serverName := server.Address
		if server.TLSSettings != nil && server.TLSSettings.ServerName != nil && *server.TLSSettings.ServerName != "" {
			serverName = *server.TLSSettings.ServerName
		}
		outbound["tls"] = map[string]any{"enabled": true, "server_name": serverName}
		if server.NaiveSettings != nil && server.NaiveSettings.UseHTTP3 {
			outbound["quic"] = true
		}
	case "socks":
		if server.Username != nil && *server.Username != "" {
			outbound["username"] = *server.Username
		}
		if server.Password != nil && *server.Password != "" {
			outbound["password"] = *server.Password
		}
		outbound["version"] = "5"
	case "http":
		if server.Username != nil && *server.Username != "" {
			outbound["username"] = *server.Username
		}
		if server.Password != nil && *server.Password != "" {
			outbound["password"] = *server.Password
		}
		if server.HTTPSettings != nil {
			if server.HTTPSettings.Headers != nil {
				transport := map[string]any{"type": "http"}
				transport["headers"] = server.HTTPSettings.Headers
				if server.HTTPSettings.Path != nil {
					transport["path"] = *server.HTTPSettings.Path
				}
				outbound["transport"] = transport
			} else if server.HTTPSettings.Path != nil {
				outbound["transport"] = map[string]any{"type": "http", "path": *server.HTTPSettings.Path}
			}
		}
	case "ssh":
		ssh := server.SSHSettings
		if ssh != nil {
			if ssh.User != nil {
				outbound["user"] = *ssh.User
			}
			if ssh.Password != nil {
				outbound["password"] = *ssh.Password
			}
			if ssh.PrivateKey != nil {
				outbound["private_key"] = *ssh.PrivateKey
			}
			if ssh.PrivateKeyPath != nil {
				outbound["private_key_path"] = *ssh.PrivateKeyPath
			}
			if ssh.PrivateKeyPassphrase != nil {
				outbound["private_key_passphrase"] = *ssh.PrivateKeyPassphrase
			}
			if len(ssh.HostKey) > 0 {
				outbound["host_key"] = ssh.HostKey
			}
			if len(ssh.HostKeyAlgorithms) > 0 {
				outbound["host_key_algorithms"] = ssh.HostKeyAlgorithms
			}
			if ssh.ClientVersion != nil {
				outbound["client_version"] = *ssh.ClientVersion
			}
			if len(ssh.Cipher) > 0 {
				outbound["cipher"] = ssh.Cipher
			}
			if len(ssh.Mac) > 0 {
				outbound["mac"] = ssh.Mac
			}
			if len(ssh.KexAlgorithm) > 0 {
				outbound["kex_algorithm"] = ssh.KexAlgorithm
			}
		}
		// SSH outbound 不需要 TLS 与传输层，直接返回
		return outbound, nil
	}

	// TLS 配置（非 naive）
	_, isTLSProto := tlsProtocols[protocol]
	if protocol != "naive" && ((server.Security != nil && *server.Security == "tls") || server.TLSSettings != nil || isTLSProto) {
		var finalAlpn []string
		if server.TLSSettings != nil && server.TLSSettings.Alpn != nil {
			finalAlpn = server.TLSSettings.Alpn
		} else if protocol == "trojan" {
			finalAlpn = []string{"http/1.1"}
		}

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
		if finalAlpn != nil {
			tls["alpn"] = finalAlpn
		}
		outbound["tls"] = tls

		// TLS 栈引擎（仅 TCP-TLS 协议 + 平台匹配）
		if server.TLSSettings != nil && server.TLSSettings.Engine != nil &&
			!isQuicManagedTLS(protocol) && shouldEmitTLSEngine(*server.TLSSettings.Engine, host.Platform) {
			tls["engine"] = *server.TLSSettings.Engine
		}

		// uTLS 指纹：vless/anytls 默认 chrome，其余默认 none；QUIC 协议不支持
		var fingerprint string
		if server.TLSSettings != nil && server.TLSSettings.Fingerprint != nil {
			fingerprint = *server.TLSSettings.Fingerprint
		}
		finalFingerprint := fingerprint
		if finalFingerprint == "" {
			if protocol == "vless" || protocol == "anytls" {
				finalFingerprint = "chrome"
			} else {
				finalFingerprint = "none"
			}
		}
		if !isQuicManagedTLS(protocol) && finalFingerprint != "none" {
			tls["utls"] = map[string]any{"enabled": true, "fingerprint": finalFingerprint}
		}
	}

	// reality 覆盖整段 tls（security=reality 且 realitySettings 存在时）
	if server.Security != nil && *server.Security == "reality" && server.RealitySettings != nil {
		tls := map[string]any{
			"enabled":  true,
			"insecure": false,
			"utls":     map[string]any{"enabled": true, "fingerprint": "chrome"},
			"reality": map[string]any{
				"enabled":    true,
				"public_key": server.RealitySettings.PublicKey,
				"short_id":   "",
			},
		}
		if server.TLSSettings != nil {
			if server.TLSSettings.ServerName != nil && *server.TLSSettings.ServerName != "" {
				tls["server_name"] = *server.TLSSettings.ServerName
			}
			tls["insecure"] = server.TLSSettings.AllowInsecure
			if server.TLSSettings.Fingerprint != nil && *server.TLSSettings.Fingerprint != "" {
				tls["utls"] = map[string]any{"enabled": true, "fingerprint": *server.TLSSettings.Fingerprint}
			}
		}
		if server.RealitySettings.ShortID != nil {
			tls["reality"].(map[string]any)["short_id"] = *server.RealitySettings.ShortID
		}
		outbound["tls"] = tls
	}

	// 传输层
	network := ""
	if server.Network != nil {
		network = *server.Network
	}
	if protocol != "hysteria2" && protocol != "anytls" && protocol != "naive" && network != "" && network != "tcp" {
		transport, err := generateTransportConfig(server)
		if err != nil {
			return nil, err
		}
		if transport != nil {
			outbound["transport"] = transport
		}
	}

	// 抗封增强统一后处理
	applyAntiCensorshipOptions(outbound, server, host)

	return outbound, nil
}

func generateTransportConfig(server ServerConfig) (map[string]any, error) {
	network := ""
	if server.Network != nil {
		network = *server.Network
	}
	if network == "ws" && server.WSSettings != nil {
		path := "/"
		if server.WSSettings.Path != nil {
			path = *server.WSSettings.Path
		}
		ed := parseWsEarlyData(path)
		t := map[string]any{"type": "ws", "path": ed.path}
		if server.WSSettings.Headers != nil {
			t["headers"] = server.WSSettings.Headers
		}
		if ed.maxEarlyData != nil {
			t["max_early_data"] = *ed.maxEarlyData
		} else if server.WSSettings.MaxEarlyData != nil {
			t["max_early_data"] = *server.WSSettings.MaxEarlyData
		}
		if ed.earlyDataHeaderName != nil {
			t["early_data_header_name"] = *ed.earlyDataHeaderName
		} else if server.WSSettings.EarlyDataHeaderName != nil {
			t["early_data_header_name"] = *server.WSSettings.EarlyDataHeaderName
		}
		return t, nil
	}
	if network == "grpc" && server.GRPCSettings != nil {
		serviceName := ""
		if server.GRPCSettings.ServiceName != nil {
			serviceName = *server.GRPCSettings.ServiceName
		}
		return map[string]any{"type": "grpc", "service_name": serviceName}, nil
	}
	if network == "http" || network == "h2" {
		t := map[string]any{"type": "http", "path": "/"}
		if server.HTTPSettings != nil {
			if server.HTTPSettings.Host != nil {
				t["host"] = server.HTTPSettings.Host
			}
			if server.HTTPSettings.Path != nil && *server.HTTPSettings.Path != "" {
				t["path"] = *server.HTTPSettings.Path
			}
			if server.HTTPSettings.Method != nil {
				t["method"] = *server.HTTPSettings.Method
			}
			if server.HTTPSettings.Headers != nil {
				t["headers"] = server.HTTPSettings.Headers
			}
		}
		return t, nil
	}
	if network == "httpupgrade" {
		t := map[string]any{"type": "httpupgrade", "path": "/"}
		if server.WSSettings != nil {
			if server.WSSettings.Path != nil && *server.WSSettings.Path != "" {
				t["path"] = *server.WSSettings.Path
			}
			if server.WSSettings.Headers != nil {
				if h, ok := server.WSSettings.Headers["Host"]; ok && h != "" {
					t["host"] = h
				}
			}
		}
		if _, ok := t["host"]; !ok && server.TLSSettings != nil && server.TLSSettings.ServerName != nil && *server.TLSSettings.ServerName != "" {
			t["host"] = *server.TLSSettings.ServerName
		}
		return t, nil
	}
	if network != "" && network != "tcp" {
		return nil, errors.New("Unsupported transport: " + network)
	}
	return nil, nil
}

var echLineSplitRe = regexp.MustCompile(`\r?\n`)

func applyAntiCensorshipOptions(outbound map[string]any, server ServerConfig, host OutboundHost) {
	protocol := strings.ToLower(server.Protocol)
	fragmentUnsupported := isQuicManagedTLS(protocol) || protocol == "naive"

	tls, hasTLS := outbound["tls"].(map[string]any)
	if hasTLS && server.TLSSettings != nil {
		// ECH
		if server.TLSSettings.ECH {
			echLines := []string{}
			if server.TLSSettings.ECHConfig != nil {
				for _, line := range echLineSplitRe.Split(*server.TLSSettings.ECHConfig, -1) {
					if t := strings.TrimSpace(line); t != "" {
						echLines = append(echLines, t)
					}
				}
			}
			if len(echLines) > 0 {
				tls["ech"] = map[string]any{"enabled": true, "config": echLines}
			} else {
				tls["ech"] = map[string]any{"enabled": true}
			}
		}
		// fragment
		if server.TLSSettings.Fragment && !fragmentUnsupported {
			tls["fragment"] = true
		}
		// TLS spoof（android=arm64 → validateTLSSpoof arch 门控恒否，不下发）
		realSNI, _ := tls["server_name"].(string)
		if validateTLSSpoof(server.TLSSettings.SpoofSNI, server.TLSSettings.SpoofMethod, host.Arch, &protocol, &realSNI) {
			tls["spoof"] = strings.TrimSpace(*server.TLSSettings.SpoofSNI)
			tls["spoof_method"] = *server.TLSSettings.SpoofMethod
		}
	}

	// Multiplex（vision flow 不兼容跳过）
	mux := server.MultiplexSettings
	hasVisionFlow := server.Flow != nil && strings.Contains(strings.ToLower(*server.Flow), "vision")
	muxProto := map[string]bool{"vless": true, "trojan": true, "vmess": true, "shadowsocks": true}
	if mux != nil && mux.Enabled && muxProto[protocol] && !hasVisionFlow {
		protocolName := "h2mux"
		if mux.Protocol != nil && *mux.Protocol != "" {
			protocolName = *mux.Protocol
		}
		m := map[string]any{"enabled": true, "protocol": protocolName}
		if mux.MaxConnections != 0 {
			m["max_connections"] = mux.MaxConnections
		}
		if mux.MinStreams != 0 {
			m["min_streams"] = mux.MinStreams
		}
		if mux.Padding {
			m["padding"] = true
		}
		outbound["multiplex"] = m
	}

	// Hysteria2 端口跳跃
	if protocol == "hysteria2" && server.Hysteria2Settings != nil && server.Hysteria2Settings.ServerPorts != nil && *server.Hysteria2Settings.ServerPorts != "" {
		ports := []string{}
		for _, p := range strings.Split(*server.Hysteria2Settings.ServerPorts, ",") {
			if t := strings.TrimSpace(p); t != "" {
				ports = append(ports, t)
			}
		}
		if len(ports) > 0 {
			outbound["server_ports"] = ports
			if server.Hysteria2Settings.HopInterval != nil && *server.Hysteria2Settings.HopInterval != "" {
				outbound["hop_interval"] = *server.Hysteria2Settings.HopInterval
			}
		}
	}
}
