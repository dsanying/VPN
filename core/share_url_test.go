package core

import (
	"strings"
	"testing"

	"github.com/dsanying/shadowvpn-core/subscription"
)

func parseGeneratedShareURL(t *testing.T, raw string) *subscription.ServerConfig {
	t.Helper()
	server, err := subscription.ParseShareURL(raw, func(string, string) {})
	if err != nil {
		t.Fatalf("生成的分享链接无法回读: %v (%s)", err, raw)
	}
	return server
}

func TestGenerateShareURLRoundTrip(t *testing.T) {
	cases := []struct {
		name   string
		server map[string]any
		check  func(t *testing.T, server *subscription.ServerConfig, raw string)
	}{
		{
			name: "vless-ws-tls",
			server: map[string]any{
				"id": "n1", "name": "Example VLESS", "protocol": "vless", "address": "example.com", "port": 443,
				"uuid": "00000000-0000-4000-8000-000000000001", "encryption": "none", "flow": "xtls-rprx-vision",
				"network": "ws", "security": "tls",
				"tlsSettings": map[string]any{"serverName": "example.com", "allowInsecure": true, "alpn": []any{"h2", "http/1.1"}},
				"wsSettings":  map[string]any{"path": "/ws", "headers": map[string]any{"Host": "cdn.example.com"}},
			},
			check: func(t *testing.T, server *subscription.ServerConfig, raw string) {
				if server.Protocol != "vless" || server.Address != "example.com" || server.Port != 443 {
					t.Fatalf("vless 基础字段不符: %+v (%s)", server, raw)
				}
				if server.UUID == nil || *server.UUID != "00000000-0000-4000-8000-000000000001" {
					t.Fatalf("vless uuid 丢失: %+v", server)
				}
				if server.TLSSettings == nil || server.TLSSettings.ServerName == nil || *server.TLSSettings.ServerName != "example.com" {
					t.Fatalf("vless tls 丢失: %+v", server)
				}
				if server.WSSettings == nil || server.WSSettings.Path == nil || *server.WSSettings.Path != "/ws" {
					t.Fatalf("vless ws 丢失: %+v", server)
				}
			},
		},
		{
			name: "trojan-tls",
			server: map[string]any{
				"id": "n2", "name": "Example Trojan", "protocol": "trojan", "address": "example.com", "port": 443,
				"password": "fictional-password", "security": "tls", "tlsSettings": map[string]any{"serverName": "example.com"},
			},
			check: func(t *testing.T, server *subscription.ServerConfig, raw string) {
				if server.Protocol != "trojan" || server.Password == nil || *server.Password != "fictional-password" {
					t.Fatalf("trojan 回读不符: %+v (%s)", server, raw)
				}
			},
		},
		{
			name: "shadowsocks",
			server: map[string]any{
				"id": "n3", "name": "Example SS", "protocol": "shadowsocks", "address": "example.com", "port": 8388,
				"shadowsocksSettings": map[string]any{"method": "aes-128-gcm", "password": "fictional-password"},
			},
			check: func(t *testing.T, server *subscription.ServerConfig, raw string) {
				if server.Protocol != "shadowsocks" || server.ShadowsocksSettings == nil ||
					server.ShadowsocksSettings.Method != "aes-128-gcm" || server.ShadowsocksSettings.Password != "fictional-password" {
					t.Fatalf("shadowsocks 回读不符: %+v (%s)", server, raw)
				}
			},
		},
		{
			name: "vmess-ws-tls",
			server: map[string]any{
				"id": "n4", "name": "Example VMess", "protocol": "vmess", "address": "example.com", "port": 443,
				"uuid": "00000000-0000-4000-8000-000000000001", "alterId": 0, "vmessSecurity": "auto",
				"network": "ws", "security": "tls",
				"tlsSettings": map[string]any{"serverName": "example.com", "fingerprint": "chrome"},
				"wsSettings":  map[string]any{"path": "/ws", "headers": map[string]any{"Host": "cdn.example.com"}},
			},
			check: func(t *testing.T, server *subscription.ServerConfig, raw string) {
				if server.Protocol != "vmess" || server.WSSettings == nil || server.WSSettings.Path == nil || *server.WSSettings.Path != "/ws" {
					t.Fatalf("vmess 回读不符: %+v (%s)", server, raw)
				}
				if server.TLSSettings == nil || server.TLSSettings.ServerName == nil || *server.TLSSettings.ServerName != "example.com" {
					t.Fatalf("vmess tls 丢失: %+v", server)
				}
			},
		},
		{
			name: "hysteria2",
			server: map[string]any{
				"id": "n5", "name": "Example HY2", "protocol": "hysteria2", "address": "example.com", "port": 443,
				"password": "fictional-password", "security": "tls",
				"tlsSettings":       map[string]any{"serverName": "example.com", "allowInsecure": true},
				"hysteria2Settings": map[string]any{"upMbps": 10, "downMbps": 50, "obfs": map[string]any{"type": "salamander", "password": "obfs-secret"}},
			},
			check: func(t *testing.T, server *subscription.ServerConfig, raw string) {
				if server.Protocol != "hysteria2" || server.Hysteria2Settings == nil || server.Hysteria2Settings.Obfs == nil {
					t.Fatalf("hysteria2 回读不符: %+v (%s)", server, raw)
				}
				if server.Hysteria2Settings.Obfs.Password != "obfs-secret" {
					t.Fatalf("hysteria2 obfs 丢失: %+v", server.Hysteria2Settings.Obfs)
				}
			},
		},
		{
			name: "tuic",
			server: map[string]any{
				"id": "n6", "name": "Example TUIC", "protocol": "tuic", "address": "example.com", "port": 443,
				"uuid": "00000000-0000-4000-8000-000000000001", "password": "fictional-password",
				"security": "tls", "tlsSettings": map[string]any{"serverName": "example.com"},
				"tuicSettings": map[string]any{"congestionControl": "bbr", "udpRelayMode": "native", "zeroRttHandshake": false},
			},
			check: func(t *testing.T, server *subscription.ServerConfig, raw string) {
				if server.Protocol != "tuic" || server.TuicSettings == nil || server.TuicSettings.CongestionControl == nil ||
					*server.TuicSettings.CongestionControl != "bbr" {
					t.Fatalf("tuic 回读不符: %+v (%s)", server, raw)
				}
				if server.TuicSettings.ZeroRTTHandshake == nil || *server.TuicSettings.ZeroRTTHandshake {
					t.Fatalf("tuic zeroRtt 显式 false 丢失: %+v", server.TuicSettings)
				}
			},
		},
		{
			name: "snell",
			server: map[string]any{
				"id": "n7", "name": "Example Snell", "protocol": "snell", "address": "example.com", "port": 443,
				"password":      "fictional-psk",
				"snellSettings": map[string]any{"version": 4, "obfsMode": "http", "obfsHost": "obfs.example.com"},
			},
			check: func(t *testing.T, server *subscription.ServerConfig, raw string) {
				if server.Protocol != "snell" || server.SnellSettings == nil || server.SnellSettings.ObfsMode == nil ||
					*server.SnellSettings.ObfsMode != "http" {
					t.Fatalf("snell 回读不符: %+v (%s)", server, raw)
				}
			},
		},
		{
			name: "anytls",
			server: map[string]any{
				"id": "n8", "name": "Example AnyTLS", "protocol": "anytls", "address": "example.com", "port": 443,
				"password": "fictional-password", "security": "tls", "tlsSettings": map[string]any{"serverName": "example.com"},
				"anyTlsSettings": map[string]any{"minIdleSession": 30},
			},
			check: func(t *testing.T, server *subscription.ServerConfig, raw string) {
				if server.Protocol != "anytls" || server.AnyTLSSettings == nil || server.AnyTLSSettings.MinIdleSession == nil ||
					*server.AnyTLSSettings.MinIdleSession != 30 {
					t.Fatalf("anytls 回读不符: %+v (%s)", server, raw)
				}
			},
		},
		{
			name: "wireguard",
			server: map[string]any{
				"id": "n9", "name": "Example WG", "protocol": "wireguard", "address": "example.com", "port": 51820,
				"wireguardSettings": map[string]any{
					"privateKey": "fictional-private-key", "peerPublicKey": "fictional-peer-key",
					"localAddress": []any{"10.0.0.2/32"}, "allowedIPs": []any{"0.0.0.0/0"}, "mtu": 1408, "persistentKeepalive": 25,
				},
			},
			check: func(t *testing.T, server *subscription.ServerConfig, raw string) {
				if server.Protocol != "wireguard" || server.WireGuardSettings == nil ||
					server.WireGuardSettings.PeerPublicKey != "fictional-peer-key" || server.WireGuardSettings.MTU == nil {
					t.Fatalf("wireguard 回读不符: %+v (%s)", server, raw)
				}
			},
		},
		{
			name: "socks5",
			server: map[string]any{
				"id": "n10", "name": "Example Socks", "protocol": "socks", "address": "example.com", "port": 1080,
				"username": "user", "password": "fictional-password",
			},
			check: func(t *testing.T, server *subscription.ServerConfig, raw string) {
				if server.Protocol != "socks" || server.Port != 1080 {
					t.Fatalf("socks 回读不符: %+v (%s)", server, raw)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := GenerateShareURL(tc.server)
			if err != nil {
				t.Fatalf("生成分享链接失败: %v", err)
			}
			parsed := parseGeneratedShareURL(t, raw)
			tc.check(t, parsed, raw)
		})
	}
}

func TestGenerateShareURLRejectsIncompleteAndUnsupported(t *testing.T) {
	if _, err := GenerateShareURL(map[string]any{"protocol": "fictional"}); err == nil || !strings.Contains(err.Error(), "不支持的协议") {
		t.Fatalf("未知协议必须明确报错: %v", err)
	}
	if _, err := GenerateShareURL(map[string]any{"protocol": "shadowsocks", "address": "example.com", "port": 8388}); err == nil {
		t.Fatal("缺少 shadowsocks 设置必须报错")
	}
	if _, err := GenerateShareURL(map[string]any{
		"protocol": "wireguard", "address": "example.com", "port": 51820,
		"wireguardSettings": map[string]any{"privateKey": "k", "peerPublicKey": "p", "localAddress": []any{"10.0.0.2/32"}},
	}); err != nil {
		t.Fatalf("合法 WireGuard 不应报错: %v", err)
	}
}
