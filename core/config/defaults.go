package config

import (
	"crypto/rand"
	"fmt"
	"time"
)

// ---- 运行时助手：UUID / ISO 时间戳（crypto.randomUUID / new Date().toISOString 等价）----

func randomUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func nowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

// ---- config-defaults.ts 移植 ----

// 默认 DNS 端点（dns.ts DEFAULT_DNS_ENDPOINTS）。
const (
	defaultDirectDNS = "https://doh.pub/dns-query"
	defaultProxyDNS  = "https://dns.google/dns-query"
)

// CreateDefaultConfig：一次安装的种子配置，与宿主机存储/加密提供者无关。
func CreateDefaultConfig(installationSecret string) map[string]any {
	return map[string]any{
		"subscriptions":    []any{},
		"servers":          []any{},
		"selectedServerId": nil,
		"proxyMode":        "global",
		"proxyModeType":    "tun", // 只使用 TUN，不写系统代理设置
		"tunConfig": map[string]any{
			"mtu":         "auto",
			"stack":       "auto",
			"autoRoute":   true,
			"strictRoute": true,
		},
		"tunStackMigrated":             true,
		"tunMtuMigrated":               true,
		"customRules":                  []any{},
		"autoStart":                    false,
		"silentStart":                  false,
		"autoConnect":                  false,
		"minimizeToTray":               true,
		"autoLightweightMode":          false,
		"hardwareAcceleration":         true,
		"windowEffects":                true,
		"desktopNotifications":         true,
		"rememberWindowSize":           true,
		"interruptConnectionsOnSwitch": true,
		"enableIPv6":                   false,
		"autoPrivacyMode":              false,
		"dnsConfig": map[string]any{
			"domesticDns":          defaultDirectDNS,
			"foreignDns":           defaultProxyDNS,
			"nodeResolverPool":     []any{"ali", "dnspod"},
			"nodeResolverSingle":   "ali",
			"nodeResolverMigrated": true,
		},
		"customRuleSets":    []any{},
		"appRules":          []any{},
		"appRulesSeeded":    true,
		"appRoutingEnabled": false,
		"fakeIpFilter":      true,
		"singboxDashboard":  true,
		"mixedPort":         float64(7890),
		"controlPort":       float64(9090),
		"disableLogFile":    false,
		"clashApiSecret":    installationSecret,
		"uiTheme":           "system",
		"language":          "auto",
	}
}
