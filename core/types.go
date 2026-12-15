package core

// UserConfig / ServerConfig 的 Go 表达：与 TS src/shared/types.ts 中配置生成所消费的字段一一对应。
// 原则：「字段缺失 vs 零值」用指针精确表达（TS optional 的 undefined 语义），直接影响 sing-box 输出形状。

type UserConfig struct {
	Servers           []ServerConfig    `json:"servers"`
	SelectedServerID  *string           `json:"selectedServerId"`
	ProxyMode         string            `json:"proxyMode"` // global | smart | direct
	DNSConfig         *DNSConfig        `json:"dnsConfig"`
	EnableIPv6        bool              `json:"enableIPv6"`
	AllowLan          bool              `json:"allowLan"`
	MixedPort         int               `json:"mixedPort"`
	HTTPPort          int               `json:"httpPort"`
	ControlPort       int               `json:"controlPort"`
	ClashAPISecret    string            `json:"clashApiSecret"`
	CustomRules       []Rule            `json:"customRules"`
	AppRules          []AppRule         `json:"appRules"`
	AppRoutingEnabled bool              `json:"appRoutingEnabled"`
	CustomAppPresets  []CustomAppPreset `json:"customAppPresets"`
}

type DNSConfig struct {
	DomesticDNS string `json:"domesticDns"`
	ForeignDNS  string `json:"foreignDns"`
}

type ServerConfig struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Address  string `json:"address"`
	Port     int    `json:"port"`

	Detour *string `json:"detour"`

	SubscriptionID *string `json:"subscriptionId"`

	UUID           *string `json:"uuid"`
	Encryption     *string `json:"encryption"`
	Flow           *string `json:"flow"`
	PacketEncoding *string `json:"packetEncoding"`
	Password       *string `json:"password"`
	Username       *string `json:"username"`
	AlterID        *int    `json:"alterId"`
	VmessSecurity  *string `json:"vmessSecurity"`

	Network  *string `json:"network"`
	Security *string `json:"security"`

	NaiveSettings       *NaiveSettings       `json:"naiveSettings"`
	Hysteria2Settings   *Hysteria2Settings   `json:"hysteria2Settings"`
	TuicSettings        *TuicSettings        `json:"tuicSettings"`
	WireGuardSettings   *WireGuardSettings   `json:"wireguardSettings"`
	TailscaleSettings   *TailscaleSettings   `json:"tailscaleSettings"`
	CustomSettings      *CustomSettings      `json:"customSettings"`
	AnyTLSSettings      *AnyTLSSettings      `json:"anyTlsSettings"`
	MultiplexSettings   *MultiplexSettings   `json:"multiplexSettings"`
	ShadowsocksSettings *ShadowsocksSettings `json:"shadowsocksSettings"`
	SnellSettings       *SnellSettings       `json:"snellSettings"`
	SSHSettings         *SSHSettings         `json:"sshSettings"`
	ShadowTLSSettings   *ShadowTLSSettings   `json:"shadowTlsSettings"`
	TLSSettings         *TLSSettings         `json:"tlsSettings"`
	RealitySettings     *RealitySettings     `json:"realitySettings"`
	WSSettings          *WebSocketSettings   `json:"wsSettings"`
	GRPCSettings        *GrpcSettings        `json:"grpcSettings"`
	HTTPSettings        *HTTPSettings        `json:"httpSettings"`
	XHTTPSettings       map[string]any       `json:"xhttpSettings"`

	CompatibilitySettings *CompatibilitySettings `json:"compatibilitySettings"`

	// enterpriseSettings：企业节点凭据元数据（桌面链 DNS 侧 dnsPort 消费；安卓不消费）。
	EnterpriseSettings *EnterpriseSettings `json:"enterpriseSettings"`
}

type CompatibilitySettings struct {
	Engine   string         `json:"engine"` // xray | mihomo
	Outbound map[string]any `json:"outbound"`
}

// EnterpriseSettings：shared/types.ts enterpriseSettings 的直译（client 协议枚举用字符串）。
type EnterpriseSettings struct {
	ProfileID string `json:"profileId"`
	Gateway   string `json:"gateway"`
	Client    string `json:"client"`
	DNSPort   int    `json:"dnsPort"`
}

type TLSSettings struct {
	ServerName    *string  `json:"serverName"`
	AllowInsecure bool     `json:"allowInsecure"`
	Alpn          []string `json:"alpn"`
	Fingerprint   *string  `json:"fingerprint"`
	ECH           bool     `json:"ech"`
	ECHConfig     *string  `json:"echConfig"`
	Fragment      bool     `json:"fragment"`
	Engine        *string  `json:"engine"`
	SpoofSNI      *string  `json:"spoofSni"`
	SpoofMethod   *string  `json:"spoofMethod"`
}

type RealitySettings struct {
	PublicKey string  `json:"publicKey"`
	ShortID   *string `json:"shortId"`
}

type WebSocketSettings struct {
	Path                *string           `json:"path"`
	Headers             map[string]string `json:"headers"`
	MaxEarlyData        *int              `json:"maxEarlyData"`
	EarlyDataHeaderName *string           `json:"earlyDataHeaderName"`
}

type GrpcSettings struct {
	ServiceName *string `json:"serviceName"`
	MultiMode   bool    `json:"multiMode"`
}

type HTTPSettings struct {
	Host    []string            `json:"host"`
	Path    *string             `json:"path"`
	Method  *string             `json:"method"`
	Headers map[string][]string `json:"headers"`
}

type Hysteria2ObfsSettings struct {
	Type          *string `json:"type"`
	Password      *string `json:"password"`
	MinPacketSize *int    `json:"minPacketSize"`
	MaxPacketSize *int    `json:"maxPacketSize"`
}

type Hysteria2Settings struct {
	UpMbps              int                    `json:"upMbps"`
	DownMbps            int                    `json:"downMbps"`
	Obfs                *Hysteria2ObfsSettings `json:"obfs"`
	Network             *string                `json:"network"`
	ServerPorts         *string                `json:"serverPorts"`
	HopInterval         *string                `json:"hopInterval"`
	BBRProfile          *string                `json:"bbrProfile"`
	DisableChromeParrot bool                   `json:"disableChromeParrot"`
}

type SnellSettings struct {
	Version  int     `json:"version"`
	ObfsMode *string `json:"obfsMode"`
	ObfsHost *string `json:"obfsHost"`
	Mode     *string `json:"mode"`
	Reuse    bool    `json:"reuse"`
	Network  *string `json:"network"`
	Userkey  *string `json:"userkey"`
}

type MultiplexSettings struct {
	Enabled        bool    `json:"enabled"`
	Protocol       *string `json:"protocol"`
	MaxConnections int     `json:"maxConnections"`
	MinStreams     int     `json:"minStreams"`
	Padding        bool    `json:"padding"`
}

type TuicSettings struct {
	CongestionControl *string `json:"congestionControl"`
	UDPRelayMode      *string `json:"udpRelayMode"`
	ZeroRTTHandshake  *bool   `json:"zeroRttHandshake"`
	Heartbeat         any     `json:"heartbeat"` // string 或毫秒整数（normalizeDuration 收敛）
}

type NaiveSettings struct {
	UseHTTP3 bool `json:"useHttp3"`
}

type ShadowsocksSettings struct {
	Method        string  `json:"method"`
	Password      string  `json:"password"`
	Plugin        *string `json:"plugin"`
	PluginOptions *string `json:"pluginOptions"`
}

type AnyTLSSettings struct {
	IdleSessionCheckInterval any  `json:"idleSessionCheckInterval"` // string 或毫秒整数
	IdleSessionTimeout       any  `json:"idleSessionTimeout"`
	MinIdleSession           *int `json:"minIdleSession"`
}

type SSHSettings struct {
	User                 *string  `json:"user"`
	Password             *string  `json:"password"`
	PrivateKey           *string  `json:"privateKey"`
	PrivateKeyPath       *string  `json:"privateKeyPath"`
	PrivateKeyPassphrase *string  `json:"privateKeyPassphrase"`
	HostKey              []string `json:"hostKey"`
	HostKeyAlgorithms    []string `json:"hostKeyAlgorithms"`
	ClientVersion        *string  `json:"clientVersion"`
	Cipher               []string `json:"cipher"`
	Mac                  []string `json:"mac"`
	KexAlgorithm         []string `json:"kexAlgorithm"`
}

type ShadowTLSSettings struct {
	Password    string  `json:"password"`
	SNI         string  `json:"sni"`
	Fingerprint *string `json:"fingerprint"`
	Port        *int    `json:"port"`
}

type WarpDevice struct {
	DeviceID string `json:"deviceId"`
	Token    string `json:"token"`
}

type WireGuardSettings struct {
	PrivateKey          string      `json:"privateKey"`
	LocalAddress        []string    `json:"localAddress"`
	PeerPublicKey       string      `json:"peerPublicKey"`
	PreSharedKey        *string     `json:"preSharedKey"`
	AllowedIPs          []string    `json:"allowedIPs"`
	AllowInternet       *bool       `json:"allowInternet"`
	AlwaysRouteSubnets  *bool       `json:"alwaysRouteSubnets"`
	PersistentKeepalive int         `json:"persistentKeepalive"`
	Reserved            []int       `json:"reserved"`
	MTU                 int         `json:"mtu"`
	ReverseMesh         bool        `json:"reverseMesh"`
	WarpDevice          *WarpDevice `json:"warpDevice"`
}

type TailscaleSettings struct {
	AuthKey                *string  `json:"authKey"`
	AllowInternet          *bool    `json:"allowInternet"`
	AlwaysRouteSubnets     *bool    `json:"alwaysRouteSubnets"`
	ExitNode               *string  `json:"exitNode"`
	ExitNodeAllowLANAccess bool     `json:"exitNodeAllowLanAccess"`
	AcceptRoutes           bool     `json:"acceptRoutes"`
	Routes                 []string `json:"routes"`
	ControlURL             *string  `json:"controlUrl"`
	Hostname               *string  `json:"hostname"`
	Ephemeral              bool     `json:"ephemeral"`
	AdvertiseRoutes        []string `json:"advertiseRoutes"`
	ReverseMesh            bool     `json:"reverseMesh"`
	AdvertiseTags          []string `json:"advertiseTags"`
	SSHServer              bool     `json:"sshServer"`
	RelayServerPort        int      `json:"relayServerPort"`
	ResolveByName          bool     `json:"resolveByName"`
	AcceptDefaultResolvers bool     `json:"acceptDefaultResolvers"`
}

type CustomSettings struct {
	Outbound   map[string]any `json:"outbound"`
	IsEndpoint bool           `json:"isEndpoint"`
	SecretKeys []string       `json:"secretKeys"`
}

// ---- 路由规则 ----

type RuleCondition struct {
	Type   string   `json:"type"`
	Values []string `json:"values"`
}

type InstalledApplication struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Path             string   `json:"path"`
	ProcessPaths     []string `json:"processPaths"`
	ProcessPathRegex []string `json:"processPathRegex"`
	Coverage         string   `json:"coverage"` // bundle | executable | package | unsupported
	PackageName      *string  `json:"packageName"`
	IconDataURL      *string  `json:"iconDataUrl"`
}

type Rule struct {
	Applications   []InstalledApplication `json:"applications"`
	ID             string                 `json:"id"`
	Type           string                 `json:"type"`
	Values         []string               `json:"values"`
	Conditions     []RuleCondition        `json:"conditions"`
	CombineMode    *string                `json:"combineMode"` // and | or
	Action         string                 `json:"action"`      // proxy | direct | block
	Enabled        bool                   `json:"enabled"`
	BypassFakeIP   bool                   `json:"bypassFakeIP"`
	TargetServerID *string                `json:"targetServerId"`
	Remarks        *string                `json:"remarks"`
	TLSSpoof       *string                `json:"tlsSpoof"`
	TLSSpoofMethod *string                `json:"tlsSpoofMethod"`
	// 旧版单应用字段（仅存量配置/备份；unifiedUserRules 归一化消费）
	Application *InstalledApplication `json:"application"`
}

type AppRule struct {
	AppID          string  `json:"appId"`
	Action         string  `json:"action"`
	Enabled        bool    `json:"enabled"`
	TargetServerID *string `json:"targetServerId"`
}

type CustomAppPreset struct {
	ID                   string                `json:"id"`
	Name                 string                `json:"name"`
	Emoji                string                `json:"emoji"`
	IconURL              *string               `json:"iconUrl"`
	GeositeTags          []string              `json:"geositeTags"`
	GeoipTags            []string              `json:"geoipTags"`
	ProcessNames         []string              `json:"processNames"`
	ProcessPaths         []string              `json:"processPaths"`
	ProcessPathRegex     []string              `json:"processPathRegex"`
	InstalledApplication *InstalledApplication `json:"installedApplication"`
	Category             *string               `json:"category"`
}
