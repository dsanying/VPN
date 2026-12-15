package subscription

import "encoding/json"

// ServerConfig 的 Go 表达：镜像 TS src/shared/types.ts 中订阅解析链产出的字段。
// 原则与 core 包一致：「字段缺失 vs 零值」用指针精确表达（TS optional 的 undefined 语义），
// 键的存在性直接影响黄金语义的逐键深等。
// 数值一律 float64（TS number 语义；JSON 往返后语义无差）。

// Map 是输出构造的核心载体：TS 侧是逐键条件写入的对象字面量，键序/键存在性即语义。
// 为保留这一语义同时不失类型安全，解析器内部用 typed struct，序列化经 JSON tag + omitempty。

type ServerConfig struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Protocol       string  `json:"protocol"`
	Address        string  `json:"address"`
	Port           float64 `json:"port"`
	SubscriptionID *string `json:"subscriptionId,omitempty"`
	ProviderName   *string `json:"providerName,omitempty"`
	CreatedAt      *string `json:"createdAt,omitempty"`
	UpdatedAt      *string `json:"updatedAt,omitempty"`

	UUID           *string  `json:"uuid,omitempty"`
	Encryption     *string  `json:"encryption,omitempty"`
	Flow           *string  `json:"flow,omitempty"`
	PacketEncoding *string  `json:"packetEncoding,omitempty"`
	Password       *string  `json:"password,omitempty"`
	Username       *string  `json:"username,omitempty"`
	AlterID        *float64 `json:"alterId,omitempty"`
	VmessSecurity  *string  `json:"vmessSecurity,omitempty"`

	Network  *string `json:"network,omitempty"`
	Security *string `json:"security,omitempty"`

	TLSSettings         *TLSSettings         `json:"tlsSettings,omitempty"`
	RealitySettings     *RealitySettings     `json:"realitySettings,omitempty"`
	WSSettings          *WebSocketSettings   `json:"wsSettings,omitempty"`
	GRPCSettings        *GrpcSettings        `json:"grpcSettings,omitempty"`
	HTTPSettings        *HTTPSettings        `json:"httpSettings,omitempty"`
	XHTTPSettings       map[string]any       `json:"xhttpSettings,omitempty"`
	MultiplexSettings   *MultiplexSettings   `json:"multiplexSettings,omitempty"`
	Hysteria2Settings   *Hysteria2Settings   `json:"hysteria2Settings,omitempty"`
	TuicSettings        *TuicSettings        `json:"tuicSettings,omitempty"`
	AnyTLSSettings      *AnyTLSSettings      `json:"anyTlsSettings,omitempty"`
	NaiveSettings       *NaiveSettings       `json:"naiveSettings,omitempty"`
	ShadowsocksSettings *ShadowsocksSettings `json:"shadowsocksSettings,omitempty"`
	SnellSettings       *SnellSettings       `json:"snellSettings,omitempty"`
	SSHSettings         *SSHSettings         `json:"sshSettings,omitempty"`
	ShadowTLSSettings   *ShadowTLSSettings   `json:"shadowTlsSettings,omitempty"`
	WireGuardSettings   *WireGuardSettings   `json:"wireguardSettings,omitempty"`

	CompatibilitySettings *CompatibilitySettings `json:"compatibilitySettings,omitempty"`
}

// MarshalJSON：omitempty 对空 map 会误丢键——xhttpSettings:{}（空对象）在 TS 输出里是真实存在的键，
// 与「键缺失」语义不同。自定义序列化：先按 tag 走，再补回非 nil 的 xhttpSettings。
func (s ServerConfig) MarshalJSON() ([]byte, error) {
	type alias ServerConfig
	raw, err := json.Marshal(alias(s))
	if err != nil {
		return nil, err
	}
	if s.XHTTPSettings != nil {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		m["xhttpSettings"] = s.XHTTPSettings
		return json.Marshal(m)
	}
	return raw, nil
}

type CompatibilitySettings struct {
	Engine   string         `json:"engine"`
	Outbound map[string]any `json:"outbound"`
}

type TLSSettings struct {
	ServerName    *string  `json:"serverName,omitempty"`
	AllowInsecure *bool    `json:"allowInsecure,omitempty"`
	Alpn          []string `json:"alpn,omitempty"`
	Fingerprint   *string  `json:"fingerprint,omitempty"`
	ECH           *bool    `json:"ech,omitempty"`
	Fragment      *bool    `json:"fragment,omitempty"`
}

type RealitySettings struct {
	PublicKey string  `json:"publicKey"`
	ShortID   *string `json:"shortId,omitempty"`
}

type WebSocketSettings struct {
	Path                *string           `json:"path,omitempty"`
	Headers             map[string]string `json:"headers,omitempty"`
	MaxEarlyData        *float64          `json:"maxEarlyData,omitempty"`
	EarlyDataHeaderName *string           `json:"earlyDataHeaderName,omitempty"`
}

type GrpcSettings struct {
	ServiceName *string `json:"serviceName,omitempty"`
	MultiMode   *bool   `json:"multiMode,omitempty"`
}

type HTTPSettings struct {
	Host    []string            `json:"host,omitempty"`
	Path    *string             `json:"path,omitempty"`
	Method  *string             `json:"method,omitempty"`
	Headers map[string][]string `json:"headers,omitempty"`
}

type MultiplexSettings struct {
	Enabled        bool     `json:"enabled"`
	Protocol       string   `json:"protocol"`
	MaxConnections *float64 `json:"maxConnections,omitempty"`
	MinStreams     *float64 `json:"minStreams,omitempty"`
	Padding        *bool    `json:"padding,omitempty"`
}

type Hysteria2ObfsSettings struct {
	Type     string `json:"type"`
	Password string `json:"password"`
}

type Hysteria2Settings struct {
	UpMbps              *float64               `json:"upMbps,omitempty"`
	DownMbps            *float64               `json:"downMbps,omitempty"`
	Obfs                *Hysteria2ObfsSettings `json:"obfs,omitempty"`
	Network             *string                `json:"network,omitempty"`
	ServerPorts         *string                `json:"serverPorts,omitempty"`
	HopInterval         *string                `json:"hopInterval,omitempty"`
	DisableChromeParrot *bool                  `json:"disableChromeParrot,omitempty"`
}

type TuicSettings struct {
	CongestionControl *string `json:"congestionControl,omitempty"`
	UDPRelayMode      *string `json:"udpRelayMode,omitempty"`
	ZeroRTTHandshake  *bool   `json:"zeroRttHandshake,omitempty"`
	Heartbeat         *string `json:"heartbeat,omitempty"`
}

type AnyTLSSettings struct {
	IdleSessionCheckInterval *string  `json:"idleSessionCheckInterval,omitempty"`
	IdleSessionTimeout       *string  `json:"idleSessionTimeout,omitempty"`
	MinIdleSession           *float64 `json:"minIdleSession,omitempty"`
}

type NaiveSettings struct {
	UseHTTP3 bool `json:"useHttp3"`
}

type ShadowsocksSettings struct {
	Method        string  `json:"method"`
	Password      string  `json:"password"`
	Plugin        *string `json:"plugin,omitempty"`
	PluginOptions *string `json:"pluginOptions,omitempty"`
}

type SnellSettings struct {
	Version  float64 `json:"version"`
	ObfsMode *string `json:"obfsMode,omitempty"`
	ObfsHost *string `json:"obfsHost,omitempty"`
	Mode     *string `json:"mode,omitempty"`
	Reuse    *bool   `json:"reuse,omitempty"`
	Network  *string `json:"network,omitempty"`
	Userkey  *string `json:"userkey,omitempty"`
}

type SSHSettings struct {
	User                 *string  `json:"user,omitempty"`
	Password             *string  `json:"password,omitempty"`
	PrivateKey           *string  `json:"privateKey,omitempty"`
	PrivateKeyPassphrase *string  `json:"privateKeyPassphrase,omitempty"`
	HostKey              []string `json:"hostKey,omitempty"`
	HostKeyAlgorithms    []string `json:"hostKeyAlgorithms,omitempty"`
	ClientVersion        *string  `json:"clientVersion,omitempty"`
	Cipher               []string `json:"cipher,omitempty"`
	Mac                  []string `json:"mac,omitempty"`
	KexAlgorithm         []string `json:"kexAlgorithm,omitempty"`
}

type ShadowTLSSettings struct {
	Password    string   `json:"password"`
	SNI         string   `json:"sni"`
	Fingerprint string   `json:"fingerprint"`
	Port        *float64 `json:"port,omitempty"`
}

type WireGuardSettings struct {
	PrivateKey          string    `json:"privateKey"`
	LocalAddress        []string  `json:"localAddress"`
	PeerPublicKey       string    `json:"peerPublicKey"`
	PreSharedKey        *string   `json:"preSharedKey,omitempty"`
	AllowedIPs          []string  `json:"allowedIPs,omitempty"`
	Reserved            []float64 `json:"reserved,omitempty"`
	MTU                 *float64  `json:"mtu,omitempty"`
	PersistentKeepalive *float64  `json:"persistentKeepalive,omitempty"`
}
