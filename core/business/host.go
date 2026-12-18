package business

import "context"

// ---- host.go：NativeBridge 原语的 Go interface 抽象 ----
// 对照 web/src/mobile/native-contract.ts（ShadowVpnNative）方法面。
// 全部宿主交互经此处接口注入；fake-host 行为测试实现同一接口。

// CodedError 携带宿主错误码（HTTP_REQUEST_FAILED / HTTP_TIMEOUT / HTTP_TLS_FAILED /
// HTTP_ROUTE_UNAVAILABLE / CONFIG_WRITE_CONFLICT 等）。
type CodedError struct {
	Code    string
	Message string
	Cause   error
}

func (e *CodedError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}
func (e *CodedError) Unwrap() error { return e.Cause }

// HostErrorCode 提取错误链上的宿主错误码。
func HostErrorCode(err error) string {
	for err != nil {
		if coded, ok := err.(*CodedError); ok {
			return coded.Code
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return ""
		}
		err = u.Unwrap()
	}
	return ""
}

// HostTextResponse：host-text-request.ts 同名契约。
type HostTextResponse struct {
	Status  int
	Body    string
	Headers map[string]string
}

// HostTextTransport：文本请求原语（订阅/连通性/出口检测/更新检查共用）。
type HostTextTransport interface {
	RequestText(ctx context.Context, options TextRequestOptions) (*HostTextResponse, error)
	CancelRequest(ctx context.Context, id string) error
}

type TextRequestOptions struct {
	ID          string
	URL         string
	Route       string // 'direct' | 'current'
	UserAgent   string
	HeadersOnly bool
}

// NativeListenerHandle：宿主监听句柄。
type NativeListenerHandle interface {
	Remove() error
}

// AppliedReceipt：内核应用回执（配置摘要 + 各节点传输指纹摘要）。
type AppliedReceipt struct {
	ConfigDigest string            `json:"configDigest"`
	Nodes        map[string]string `json:"nodes"`
}

// CoreStatus：内核/VPN 状态（NativeVpnStatus / PortableCoreStatus）。
type CoreStatus struct {
	Running        bool            `json:"running"`
	Busy           bool            `json:"busy"`
	StartTime      int64           `json:"startTime,omitempty"`
	Uptime         int64           `json:"uptime,omitempty"`
	Error          string          `json:"error,omitempty"`
	AppliedReceipt *AppliedReceipt `json:"appliedReceipt,omitempty"`
}

// CorePort：VPN 控制原语（PortableCorePort + native-contract 内核段）。
type CorePort interface {
	Status(ctx context.Context) (*CoreStatus, error)
	CheckConfig(ctx context.Context, config string) error
	Start(ctx context.Context, config string, nodes map[string]string) (*CoreStatus, error)
	// AppliedReceipt 可选能力：nil 返回表示宿主不提供。
	AppliedReceipt(ctx context.Context) (*AppliedReceipt, error)
	Stop(ctx context.Context) (*CoreStatus, error)
	// SubscribeStatus 注册状态推送；返回解注册函数（native addListener('statusChanged')）。
	SubscribeStatus(ctx context.Context, listener func(status *CoreStatus)) (func(), error)
}

// HostCapabilities：native capabilities() 快照。
type HostCapabilities struct {
	Platform                string `json:"platform"` // 'android'
	VPN                     bool   `json:"vpn"`
	ConnectionOwner         bool   `json:"connectionOwner"`
	SystemProxy             bool   `json:"systemProxy"`
	DesktopLoginAutostart   bool   `json:"desktopLoginAutostart"`
	ExternalCoreReplacement bool   `json:"externalCoreReplacement"`
}

// PermissionState：platform-permissions 快照。
type PermissionState struct {
	VPN             bool `json:"vpn"`
	Notifications   bool `json:"notifications"`
	InstallPackages bool `json:"installPackages"`
	Battery         bool `json:"battery"`
}

type ClientInfo struct {
	AppVersion     string `json:"appVersion"`
	AppName        string `json:"appName"`
	SingBoxVersion string `json:"singBoxVersion"`
	Platform       string `json:"platform"`
	Arch           string `json:"arch"`
	OSVersion      string `json:"osVersion"`
	BuildDate      string `json:"buildDate"`
	Copyright      string `json:"copyright"`
	RepositoryURL  string `json:"repositoryUrl"`
}

// InstalledApplication：与 TS InstalledApplication 对齐（Android 应用列表/应用分流共用）。
type InstalledApplication struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Path             string   `json:"path"`
	ProcessPaths     []string `json:"processPaths"`
	ProcessPathRegex []string `json:"processPathRegex"`
	Coverage         string   `json:"coverage"`
	PackageName      *string  `json:"packageName,omitempty"`
	IconDataURL      *string  `json:"iconDataUrl,omitempty"`
}

// NodeObservation：一次经节点真实请求得到的测量（portable-node-measurements）。
// Latency -1 = 超时/失败语义由 detail.entry.status 区分。
type NodeObservation struct {
	Latency  float64          `json:"latency"`
	TestedAt int64            `json:"testedAt"`
	Detail   *NodeProbeDetail `json:"detail"`
}

// NodeProbeDetail：speed-test.ts NodeProbeDetails 的最小业务面。
// Entry.Status ∈ ok/failed/timeout/unavailable/unsupported；Reason 可携带 ENTRY_RECHECK_REQUIRED。
type NodeProbeDetail struct {
	Availability string      `json:"availability,omitempty"`
	Entry        *ProbeEntry `json:"entry,omitempty"`
	Exit         *ProbeFact  `json:"exit,omitempty"`
	Gateway      *ProbeFact  `json:"gateway,omitempty"`
	ProxyTarget  string      `json:"proxyTarget,omitempty"`
	ProxyReason  string      `json:"proxyReason,omitempty"`
}

type ProbeEntry struct {
	Status    string  `json:"status"`
	LatencyMS float64 `json:"latencyMs,omitempty"`
	Reason    string  `json:"reason,omitempty"`
}

type ProbeFact struct {
	Reason      string `json:"reason,omitempty"`
	IP          string `json:"ip"`
	CountryCode string `json:"countryCode,omitempty"`
	MeasuredAt  int64  `json:"measuredAt,omitempty"`
	Provider    string `json:"provider,omitempty"`
}

// MeasureNodeResult：native measureNode 返回（测量 + 可选正文/状态码，出口检测复用）。
type MeasureNodeResult struct {
	NodeObservation
	Body   string `json:"body,omitempty"`
	Status int    `json:"status,omitempty"`
}

// NativeHost：ShadowVpnNative 全方法面的 Go interface（HostTextTransport 之外的部分）。
// 编排层按需取子接口注入；实现方（Android bridge / fake host）一次实现全集。
type NativeHost interface {
	HostTextTransport

	Capabilities(ctx context.Context) (*HostCapabilities, error)
	ExportDocument(ctx context.Context, name, content string) (canceled bool, err error)
	ImportDocument(ctx context.Context) (canceled bool, content string, err error)
	OpenVPNSettings(ctx context.Context) error
	Permissions(ctx context.Context) (*PermissionState, error)
	RequestVPNPermission(ctx context.Context) (authorized bool, err error)
	OpenPermissionSettings(ctx context.Context, kind string) error
	OpenExternal(ctx context.Context, url string) error
	PrepareCountryRuleSet(ctx context.Context, country string, force bool) (tag, path string, err error)
	NetworkContext(ctx context.Context) (identity string, err error)
	ListApplications(ctx context.Context) ([]InstalledApplication, error)
	MeasureNode(ctx context.Context, options MeasureNodeOptions) (*MeasureNodeResult, error)
	CancelProbe(ctx context.Context, id string) error
	ClientInfo(ctx context.Context) (*ClientInfo, error)
	CloseConnections(ctx context.Context, id string) error
	PrepareSoftwareUpdate(ctx context.Context, options SoftwareUpdateOptions) (version string, verified bool, err error)
	InstallSoftwareUpdate(ctx context.Context) (installationRequested, permissionRequired bool, err error)
	PreparedSoftwareUpdate(ctx context.Context) (version string, verified bool, found bool, err error)
	ClearLogs(ctx context.Context) error
	CoreVersion(ctx context.Context) (string, error)
	CoreEnvironment(ctx context.Context) (stateDirectory, version string, err error)

	// 内核控制：与 CorePort 同形，宿主一个实现同时满足两者。
	Status(ctx context.Context) (*CoreStatus, error)
	CheckConfig(ctx context.Context, config string) error
	Start(ctx context.Context, config string, nodes map[string]string) (*CoreStatus, error)
	AppliedReceipt(ctx context.Context) (*AppliedReceipt, error)
	Stop(ctx context.Context) (*CoreStatus, error)

	// 状态文档存取（readState/writeState/deleteState；revision 支撑乐观并发）。
	ReadState(ctx context.Context, name string) (content string, found bool, revision string, err error)
	WriteState(ctx context.Context, name, content, expectedRevision string) (revision string, err error)
	DeleteState(ctx context.Context, name string) error

	SubscribeCoreEvents(ctx context.Context, topics []string) error
	// AddListener：event ∈ statusChanged/networkChanged/coreEvent；回调数据按事件类型。
	AddListener(ctx context.Context, event string, listener func(data any)) (NativeListenerHandle, error)
}

type MeasureNodeOptions struct {
	ID      string
	Config  string
	Tag     string
	Target  string
	Address string
	Port    float64
}

type SoftwareUpdateOptions struct {
	URL        string
	Version    string
	Digest     string
	Candidates []string
}
