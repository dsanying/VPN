// Package desktop 桌面端 sing-box 配置生成链的 Go 移植（TS src/main/services/singbox-*-builder.ts
// + singbox-config-helpers.ts + singbox-custom-rules.ts + generateSingBoxConfig 装配）。
// 纯配置生成：输入 UserConfig + 显式宿主事实（Host），输出完整 sing-box 配置 JSON 文档
// （map[string]any 树）。无进程编排/热重启/文件系统副作用——所有宿主事实由调用方注入。
package desktop

import (
	"regexp"
	"strconv"

	core "github.com/dsanying/shadowvpn-core"
)

// 节点/规则类型复用根包（shared/types.ts 的 Go 表达，经安卓链黄金测试验证）。
type (
	ServerConfig    = core.ServerConfig
	Rule            = core.Rule
	RuleCondition   = core.RuleCondition
	AppRule         = core.AppRule
	CustomAppPreset = core.CustomAppPreset
	CoreBridge      = core.CoreBridge
	InvalidNodeInfo struct {
		ID     string
		Tag    string
		Reason string
	}
)

// UserConfig：桌面端配置生成所消费的字段全集。TS optional（undefined 语义）且影响输出形状的
// 字段用指针/nil-able 表达「缺失 vs 零值」。
type UserConfig struct {
	Servers          []ServerConfig `json:"servers"`
	SelectedServerID *string        `json:"selectedServerId"`
	ProxyMode        string         `json:"proxyMode"`     // smart | global | direct
	ProxyModeType    string         `json:"proxyModeType"` // systemProxy | tun
	EnableIPv6       bool           `json:"enableIPv6"`
	AllowLan         bool           `json:"allowLan"`
	SocksPort        int            `json:"socksPort"`
	HTTPPort         int            `json:"httpPort"`
	MixedPort        int            `json:"mixedPort"`
	ControlPort      int            `json:"controlPort"`
	LogLevel         string         `json:"logLevel"`
	ClashAPISecret   string         `json:"clashApiSecret"`
	DisableLogFile   bool           `json:"disableLogFile"`
	SingboxDashboard bool           `json:"singboxDashboard"`

	DNSConfig     *DNSConfig     `json:"dnsConfig"`
	TunConfig     *TunConfig     `json:"tunConfig"`
	RegionRouting *RegionRouting `json:"regionRouting"`

	CustomRules       []Rule            `json:"customRules"`
	AppRules          []AppRule         `json:"appRules"`
	AppRoutingEnabled bool              `json:"appRoutingEnabled"`
	CustomAppPresets  []CustomAppPreset `json:"customAppPresets"`
	BypassProcesses   []string          `json:"bypassProcesses"`

	// 缺失 vs false 语义敏感（TS !== false / === false 判定），用指针。
	BypassLAN        *bool    `json:"bypassLAN"`
	BypassLANList    []string `json:"bypassLANList"`
	FakeIPFilter     *bool    `json:"fakeIpFilter"`
	FakeIPFilterList []string `json:"fakeIpFilterList"` // nil=未编辑（默认清单）；非 nil（含空数组）=用户编辑过
	BlockBrowserDoh  *bool    `json:"blockBrowserDoh"`
	BrowserDohList   []string `json:"browserDohList"`

	WebRTCLeakProtection         string `json:"webrtcLeakProtection"` // off | proxy | block
	ResolveDestination           bool   `json:"resolveDestination"`
	InterruptConnectionsOnSwitch bool   `json:"interruptConnectionsOnSwitch"`
	TLSFragment                  bool   `json:"tlsFragment"`
}

type DNSConfig struct {
	DomesticDNS             string   `json:"domesticDns"`
	ForeignDNS              string   `json:"foreignDns"`
	NodeDomainResolver      string   `json:"nodeDomainResolver"` // deprecated legacy: auto | dnspod | system
	ResolveNodeDomainsAhead *bool    `json:"resolveNodeDomainsAhead"`
	NodeResolverPool        []string `json:"nodeResolverPool"`
	NodeResolverSingle      string   `json:"nodeResolverSingle"`
	OptimisticCache         bool     `json:"optimisticCache"`
	DNSTimeoutMs            *float64 `json:"dnsTimeoutMs"`
}

type TunConfig struct {
	MTU                 any      `json:"mtu"` // 'auto' 或数值
	Stack               string   `json:"stack"`
	AutoRoute           *bool    `json:"autoRoute"`
	StrictRoute         *bool    `json:"strictRoute"`
	InterfaceName       string   `json:"interfaceName"`
	Inet4Address        string   `json:"inet4Address"`
	Inet6Address        string   `json:"inet6Address"`
	MacFilterMode       string   `json:"macFilterMode"`
	MacFilterList       []string `json:"macFilterList"`
	NeighborDomains     []string `json:"neighborDomains"`
	InboundExcludeCidrs []string `json:"inboundExcludeCidrs"`
}

type RegionRouting struct {
	Automatic bool   `json:"automatic"`
	Enabled   bool   `json:"enabled"`
	Region    string `json:"region"`
	Reverse   bool   `json:"reverse"`
}

// Host：配置生成的全部宿主事实（TS 侧 process.platform/arch、fs 探测、实例态端口、资源路径）。
// 零默认值魔法——调用方显式注入；黄金测试按语料 input.host 回放。
type Host struct {
	Platform string // linux | darwin | win32
	Arch     string // x64 | arm64 | ...

	CoreVersion string // 语义化内核版本（hasManagementApi 门控）

	// 路径锚点（'/' 分隔；黄金语料经 normalizeSep 归一）。
	UserDataDir    string // cache.db/singbox.log/rules/tailscale 的父目录
	CustomRulesDir string // 外化自定义规则文件目录

	// 实例态（每次 start 分配/探测；null 语义用 0/空表达）。
	LanResolverForDNS string // 空 = 无 LAN 解析器
	RaceServerPort    int    // 0 = race 未就绪
	RaceUpstreamIps   []string
	ProbeDirectPort   int
	ProbeProxyPort    int
	ProbePoolPorts    []int
	UpdateInPort      int
	TailscaleAPIPort  int
	TunInet4Address   string // 空 = 未预检（回落平台默认）

	OwnLanCidrs  []string // 本机非回环接口网段（macOS guard / Windows carve）
	HasCronetLib bool     // naive 节点可用性

	// CompatDialPorts：兼容性内核桥（xray/mihomo）节点的本地 dial 端口（serverID→port）。
	// 缺省空（snapshot/preflight 路径恒空）。
	CompatDialPorts map[string]int

	// DashboardServeDir：sing-box 官方面板 serve 目录（resolveDashboardServeDir 宿主解析结果）。
	// 空 = path 省略（核回落联网下载兜底）。仅 singboxDashboard 开时消费。
	DashboardServeDir string

	// 文件系统事实（黄金语料：isValidSrsFile 恒 true / 外化文件按 customRuleFilesPresent）。
	ValidSRSFile    func(path string) bool
	CustomRuleFiles map[string]bool // 已落盘的外化文件名（custom-rule-<id>.json / .dns.json）

	// 兼容性内核桥（xray/mihomo 外挂节点的本地 socks 入口）。缺省空。
	Bridges map[string]CoreBridge

	// 日志回调（TS logToManager）；nil 丢弃。
	Log func(level, message string)
}

func (h *Host) log(level, message string) {
	if h != nil && h.Log != nil {
		h.Log(level, message)
	}
}

// hasManagementApi：coreVersionAtLeast(1.14)——services 注入门控。
func (h *Host) hasManagementAPI() bool {
	return coreVersionAtLeast(h.CoreVersion, 1, 14)
}

var majorMinorRe = regexp.MustCompile(`^v?(\d+)\.(\d+)`)

// encodeMajorMinor：shared/version.ts——`^v?(\d+)\.(\d+)` → major*1000+minor；不可解析 → false（NaN 语义）。
func encodeMajorMinor(version string) (int, bool) {
	m := majorMinorRe.FindStringSubmatch(version)
	if m == nil {
		return 0, false
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	return maj*1000 + min, true
}

// coreVersionAtLeast：shared/version.ts 直译（fallback=true——不可解析按现代版本处理）。
func coreVersionAtLeast(version string, major, minor int) bool {
	v, ok := encodeMajorMinor(version)
	if !ok {
		return true
	}
	return v >= major*1000+minor
}
