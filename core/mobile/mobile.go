// Package mobile 是 android gomobile 门面：Go 业务内核替代 JS 引擎的第一块垫层。
//
// 架构定位（rewrite/go-core）：
//   - 业务编排全部在 Go（business.ServiceRuntime）；宿主原语（存储/权限/VPN 服务/
//     网络事件/列表/更新安装/内核启停）经 HostBridge 的 JSON 桥委托给宿主实现。
//   - 内核控制面（start/stop/status/receipt/check）必须经宿主桥：Android 的真实 TUN
//     只能由 VpnService + libbox CommandServer 建立（core/runtime 会在进程内把 tun
//     替换为 localhost mixed，不能用于真机 VPN）。桌面壳在自己的桥里提供进程内实现。
//   - 桥以字符串 JSON 往返，规避 gomobile 复杂类型绑定的两值返回/命名约束；
//     错误经 error 返回，Java 侧统一 NativeCall.Failure(code,message) 形态。
//
// 该包由宿主测试（host_test.go）覆盖装配与状态机；真机验收走既有 instrumented 套件。
package mobile

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/dsanying/shadowvpn-core"
	"github.com/dsanying/shadowvpn-core/business"
	"github.com/dsanying/shadowvpn-core/config"
)

// InstallSecret：安装级随机密钥（clash api secret）。由 java 壳首次启动注入并持久化。
var InstallSecret = ""

// App：gomobile 直调入口。gobind 跳过多值返回/上下文/结构体方法，本类型以
// 单字符串进出包装 Service 全部方法面（载荷 JSON，错误以 error 返回——
// gobind 会映射为 Java Exception）。
type App struct {
	// S：底层 Service。导出以便宿主层（libbox overlay 桥）直接构造。
	S *Service
}

// NewApp：装配入口（等价 New）。
func NewApp(bridge HostBridge) (*App, error) {
	s, err := New(bridge)
	if err != nil {
		return nil, err
	}
	return &App{S: s}, nil
}

// Runtime：业务运行时引用（wails 桌面同款）。
func (a *App) Runtime() *business.ServiceRuntime { return a.S.Runtime() }

// ---- gomobile 直调方法面（全部 string 进出） ----

func (a *App) Invoke(channel string, payload string) (string, error) {
	var args any
	if payload != "" && payload != "null" {
		if err := json.Unmarshal([]byte(payload), &args); err != nil {
			return "", fmt.Errorf("载荷不是合法 JSON: %w", err)
		}
	}
	resp := a.S.rt.Service.Invoke(context.Background(), channel, args)
	out, err := json.Marshal(resp)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func (a *App) Status() (string, error) {
	status, err := a.S.Status(context.Background())
	if err != nil {
		return "", err
	}
	return marshalJSON(status)
}

func (a *App) Start(configJSON, nodesJSON string) (string, error) {
	var nodes map[string]string
	if nodesJSON != "" && nodesJSON != "null" {
		if err := json.Unmarshal([]byte(nodesJSON), &nodes); err != nil {
			return "", fmt.Errorf("nodes 不是合法 JSON: %w", err)
		}
	}
	status, err := a.S.Start(context.Background(), configJSON, nodes)
	if err != nil {
		return "", err
	}
	return marshalJSON(status)
}

func (a *App) Stop() (string, error) {
	status, err := a.S.Stop(context.Background())
	if err != nil {
		return "", err
	}
	return marshalJSON(status)
}

func (a *App) CheckConfig(configJSON string) error {
	return a.S.CheckConfig(context.Background(), configJSON)
}

func (a *App) ReadState(name string) (string, error) {
	content, found, revision, err := a.S.ReadState(context.Background(), name)
	if err != nil {
		return "", err
	}
	return marshalJSON(map[string]any{"content": content, "found": found, "revision": revision})
}

func (a *App) WriteState(name, content, expectedRevision string) (string, error) {
	revision, err := a.S.WriteState(context.Background(), name, content, expectedRevision)
	if err != nil {
		return "", err
	}
	return marshalJSON(map[string]any{"revision": revision})
}

func (a *App) DeleteState(name string) error {
	return a.S.DeleteState(context.Background(), name)
}

func (a *App) Capabilities() (string, error) {
	value, err := a.S.Capabilities(context.Background())
	if err != nil {
		return "", err
	}
	return marshalJSON(value)
}

func (a *App) Initialize() error {
	return a.S.rt.Service.Initialize(context.Background())
}

// ReleaseView：释放某视图持有的实时流订阅（视图关闭/重连时调用）。
func (a *App) ReleaseView(owner string) error {
	if a.S == nil || a.S.rt == nil || a.S.rt.Live == nil {
		return nil
	}
	return a.S.rt.Live.ReleaseOwner(owner)
}

// Maintain：后台维护入口（WorkManager 六小时周期调用；TS maintain 语义）。
// 返回 {"nextAttemptAt": 毫秒时间戳}——与 TS runMaintenance 的 runDue 返回一致。
func (a *App) Maintain() (string, error) {
	next, err := a.S.rt.RunMaintenance(context.Background())
	if err != nil {
		return "", err
	}
	return marshalJSON(map[string]any{"nextAttemptAt": next})
}

func marshalJSON(value any) (string, error) {
	out, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// HostBridge：java 侧实现的原语桥。方法面 = NativeClientPrimitives 的 IPC 方法名
// （含内核控制面 start/stop/status/checkConfig/appliedReceipt——Android 侧由
// VpnService 承接真实 TUN）。gomobile 绑定友好（全 string 进出）。
// EventListener：java 侧事件回调实现（gomobile 绑定友好：接口而非函数类型）。
type EventListener interface {
	OnEvent(payload string)
}

type HostBridge interface {
	// Invoke：按 method 分发到 java 原语；request 为 {"data": ...} 形参载荷，
	// 返回值为原语成功值 JSON（错误经 error 通道）。
	Invoke(method string, request string) (string, error)
	// Listen：订阅 java 事件（statusChanged/networkChanged/coreEvent）。
	// 返回 0 表示成功，非 0 为错误码文本。
	Listen(event string, listener EventListener) int64
}

// listenerFn：gomobile 跨语言回调入口（Service 持有，Go 侧再分发）。
type listenerFn func(payload string)

// Service：移动端业务门面。实现 business.NativeHost 并装配 business.ServiceRuntime。
type Service struct {
	bridge HostBridge
	rt     *business.ServiceRuntime
}

// New：以 java 原语桥装配业务运行时（不启动内核）。
func New(bridge HostBridge) (*Service, error) {
	return NewWithEmit(bridge, nil)
}

// NewWithEmit：同 New，附加事件广播钩子（wails 桌面壳推送 event:* 通道用）。
func NewWithEmit(bridge HostBridge, emit func(channel string, data any)) (*Service, error) {
	s := &Service{bridge: bridge}
	rt, err := business.CreateServiceRuntime(
		context.Background(),
		s,
		business.RuntimeHooks{
			CompileCoreConfig:  s.compileCoreConfig,
			CompileProbeConfig: s.compileProbeConfig,
			ImportParse:        business.ParseLocalImport,
			GenerateURL:        core.GenerateShareURL,
			Emit:               emit,
		},
		defaultInitializeConfig,
		nil, nil,
	)
	if err != nil {
		return nil, err
	}
	s.rt = rt
	return s, nil
}

// Runtime：暴露装配产物（订阅/测速/日志等服务的 Go 直调入口，wails 桌面复用）。
func (s *Service) Runtime() *business.ServiceRuntime { return s.rt }

// ---- NativeHost：内核控制面（经宿主桥；Android VpnService / 桌面进程内 runtime 由宿主实现） ----

func decodeCoreStatus(out json.RawMessage) (*business.CoreStatus, error) {
	var status business.CoreStatus
	if err := json.Unmarshal(out, &status); err != nil {
		return nil, err
	}
	return &status, nil
}

func (s *Service) Status(ctx context.Context) (*business.CoreStatus, error) {
	out, err := s.invoke("status", nil)
	if err != nil {
		return nil, err
	}
	return decodeCoreStatus(out)
}

func (s *Service) CheckConfig(ctx context.Context, configJSON string) error {
	_, err := s.invoke("checkConfig", map[string]any{"config": configJSON})
	return err
}

func (s *Service) Start(ctx context.Context, configJSON string, nodes map[string]string) (*business.CoreStatus, error) {
	out, err := s.invoke("start", map[string]any{"config": configJSON, "nodes": nodes})
	if err != nil {
		return nil, err
	}
	return decodeCoreStatus(out)
}

func (s *Service) Stop(ctx context.Context) (*business.CoreStatus, error) {
	out, err := s.invoke("stop", nil)
	if err != nil {
		return nil, err
	}
	return decodeCoreStatus(out)
}

func (s *Service) AppliedReceipt(ctx context.Context) (*business.AppliedReceipt, error) {
	out, err := s.invoke("appliedReceipt", nil)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 || strings.TrimSpace(string(out)) == "null" {
		return nil, nil
	}
	var receipt business.AppliedReceipt
	if err := json.Unmarshal(out, &receipt); err != nil {
		return nil, err
	}
	return &receipt, nil
}

// ---- NativeHost：状态文档存取（java 原语 readState/writeState/deleteState） ----

func (s *Service) ReadState(ctx context.Context, name string) (string, bool, string, error) {
	out, err := s.invoke("readState", map[string]any{"name": name})
	if err != nil {
		return "", false, "", err
	}
	// Android 原语契约返回 {content, revision}，不存在时两者为 null（无 found 字段）。
	// 显式 found 存在时以其为准；否则由 content 是否为 null 判定存在性。
	var value struct {
		Content  *string `json:"content"`
		Found    *bool   `json:"found"`
		Revision *string `json:"revision"`
	}
	if err := json.Unmarshal(out, &value); err != nil {
		return "", false, "", err
	}
	content, revision := "", ""
	if value.Content != nil {
		content = *value.Content
	}
	if value.Revision != nil {
		revision = *value.Revision
	}
	found := value.Content != nil
	if value.Found != nil {
		found = *value.Found
	}
	return content, found, revision, nil
}

func (s *Service) WriteState(ctx context.Context, name, content, expectedRevision string) (string, error) {
	// java CAS 语义: 期望 revision 为 null 表示「文档尚不存在」；空串会与 null
	// 比较失败（首次种子写入）。gomobile string 无法传 null，空串在此映射 null。
	var expected any
	if expectedRevision != "" {
		expected = expectedRevision
	}
	out, err := s.invoke("writeState", map[string]any{
		"name": name, "content": content, "expectedRevision": expected,
	})
	if err != nil {
		return "", err
	}
	var value struct {
		Revision string `json:"revision"`
	}
	if err := json.Unmarshal(out, &value); err != nil {
		return "", err
	}
	return value.Revision, nil
}

func (s *Service) DeleteState(ctx context.Context, name string) error {
	_, err := s.invoke("deleteState", map[string]any{"name": name})
	return err
}

// ---- NativeHost：其余原语面（java 桥；Go 化时逐个迁出） ----

func (s *Service) Capabilities(ctx context.Context) (*business.HostCapabilities, error) {
	out, err := s.invoke("capabilities", nil)
	if err != nil {
		return nil, err
	}
	var value business.HostCapabilities
	if err := json.Unmarshal(out, &value); err != nil {
		return nil, err
	}
	return &value, nil
}

func (s *Service) ClientInfo(ctx context.Context) (*business.ClientInfo, error) {
	out, err := s.invoke("clientInfo", nil)
	if err != nil {
		return nil, err
	}
	var value business.ClientInfo
	if err := json.Unmarshal(out, &value); err != nil {
		return nil, err
	}
	return &value, nil
}

func (s *Service) CoreVersion(ctx context.Context) (string, error) {
	out, err := s.invoke("coreVersion", nil)
	if err != nil {
		return "", err
	}
	var value struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(out, &value); err != nil {
		return "", err
	}
	return value.Version, nil
}

func (s *Service) CoreEnvironment(ctx context.Context) (string, string, error) {
	out, err := s.invoke("coreEnvironment", nil)
	if err != nil {
		return "", "", err
	}
	var value struct {
		StateDirectory string `json:"stateDirectory"`
		Version        string `json:"version"`
	}
	if err := json.Unmarshal(out, &value); err != nil {
		return "", "", err
	}
	return value.StateDirectory, value.Version, nil
}

func (s *Service) MeasureNode(ctx context.Context, options business.MeasureNodeOptions) (*business.MeasureNodeResult, error) {
	payload, err := json.Marshal(map[string]any{
		"id": options.ID, "config": options.Config, "tag": options.Tag,
		"target": options.Target, "address": options.Address, "port": options.Port,
	})
	if err != nil {
		return nil, err
	}
	out, err := s.invoke("measureNode", json.RawMessage(payload))
	if err != nil {
		return nil, err
	}
	var result business.MeasureNodeResult
	if err := json.Unmarshal(out, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *Service) CancelProbe(ctx context.Context, id string) error {
	_, err := s.invoke("cancelProbe", map[string]any{"id": id})
	return err
}

func (s *Service) RequestText(ctx context.Context, options business.TextRequestOptions) (*business.HostTextResponse, error) {
	payload, err := json.Marshal(map[string]any{
		"id": options.ID, "url": options.URL, "route": options.Route,
		"userAgent": options.UserAgent, "headersOnly": options.HeadersOnly,
	})
	if err != nil {
		return nil, err
	}
	out, err := s.invoke("requestText", json.RawMessage(payload))
	if err != nil {
		return nil, err
	}
	var result business.HostTextResponse
	if err := json.Unmarshal(out, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *Service) CancelRequest(ctx context.Context, id string) error {
	_, err := s.invoke("cancelRequest", map[string]any{"id": id})
	return err
}
func (s *Service) SubscribeCoreEvents(ctx context.Context, topics []string) error {
	_, err := s.invoke("subscribeCoreEvents", map[string]any{"topics": topics})
	return err
}

func (s *Service) AddListener(ctx context.Context, event string, listener func(data any)) (business.NativeListenerHandle, error) {
	handle := &listenerHandle{}
	wrapped := listenerFn(func(payload string) {
		if handle.removed.Load() {
			return
		}
		var data any
		if err := json.Unmarshal([]byte(payload), &data); err != nil {
			return
		}
		listener(data)
	})
	// 传指针：gobind 代理以 go 值为 map key，含 func 字段的 struct 值不可哈希会 panic。
	if code := s.bridge.Listen(event, &callback{fn: wrapped}); code != 0 {
		return nil, fmt.Errorf("事件订阅失败: %d", code)
	}
	return handle, nil
}

// callback：listenerFn → EventListener 适配。
type callback struct{ fn listenerFn }

func (c callback) OnEvent(payload string) { c.fn(payload) }

type listenerHandle struct {
	removed atomic.Bool
}

func (h *listenerHandle) Remove() error {
	h.removed.Store(true)
	return nil
}

// ---- 工具 ----

func (s *Service) invoke(method string, data any) (json.RawMessage, error) {
	request := "null"
	if data != nil {
		encoded, err := json.Marshal(data)
		if err != nil {
			return nil, err
		}
		request = string(encoded)
	}
	out, err := s.bridge.Invoke(method, request)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(out) == "" {
		out = "null"
	}
	return json.RawMessage(out), nil
}

// serviceCapabilities：装配期读取的能力快照；缺失时经桥补读。
func (s *Service) serviceCapabilities(ctx context.Context) (*business.HostCapabilities, error) {
	if s.rt != nil && s.rt.Capabilities != nil {
		return s.rt.Capabilities, nil
	}
	return s.Capabilities(ctx)
}

// compileProbeConfig：单节点拨号探测配置（buildAndroidNodeProbeConfig 等价）。
func (s *Service) compileProbeConfig(ctx context.Context, node map[string]any, saved map[string]any) (string, string, error) {
	host := core.AndroidCoreHost{StateDirectory: stateDirectory}
	caps, err := s.serviceCapabilities(ctx)
	if err != nil {
		return "", "", err
	}
	if caps != nil {
		host.ApplicationRouting = caps.ConnectionOwner
	}
	return core.BuildAndroidNodeProbeConfig(node, saved, host)
}

// compileCoreConfig：saved 配置 → sing-box 配置 JSON（android-core-config 等价）。
// 宿主事实与 TS prepareHost 对齐：applicationRouting 来自能力位，smart 模式必须
// 先确认地区并准备区域规则集（无法确认地区时明确失败，不默认任何国家）。
func (s *Service) compileCoreConfig(ctx context.Context, saved map[string]any) (string, error) {
	encoded, err := json.Marshal(saved)
	if err != nil {
		return "", err
	}
	var config core.UserConfig
	if err := json.Unmarshal(encoded, &config); err != nil {
		return "", err
	}
	host := core.AndroidCoreHost{StateDirectory: stateDirectory}
	caps, err := s.serviceCapabilities(ctx)
	if err != nil {
		return "", err
	}
	if caps != nil {
		host.ApplicationRouting = caps.ConnectionOwner
	}
	if config.ProxyMode == "smart" {
		country, err := s.directCountryCode(ctx)
		if err != nil {
			return "", err
		}
		if country == "" {
			return "", errors.New("无法确认当前网络地区，请检查网络后重试")
		}
		out, err := s.invoke("prepareCountryRuleSet", map[string]any{"country": country, "force": false})
		if err != nil {
			return "", err
		}
		var rule struct {
			Tag    string `json:"tag"`
			Path   string `json:"path"`
			Format string `json:"format"`
		}
		if err := json.Unmarshal(out, &rule); err != nil {
			return "", err
		}
		host.LocalRegionRuleSet = &core.LocalRegionRuleSet{Tag: rule.Tag, Path: rule.Path, Format: rule.Format}
	}
	generated, err := core.BuildAndroidCoreConfig(&config, host)
	if err != nil {
		return "", err
	}
	out, err := json.Marshal(generated)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// directCountryCode：直连出口地区码（TS ips.ensureCurrent 地区来源等价）。
// 不能经 business.IPInfoService.EnsureCurrent：其 Identity 回调调用
// CoreController.Snapshot 获取 core 锁，而本函数在 startSaved 持锁路径内被调用。
func (s *Service) directCountryCode(ctx context.Context) (string, error) {
	for _, target := range []string{
		"https://cloudflare.com/cdn-cgi/trace",
		"https://www.cloudflare.com/cdn-cgi/trace",
	} {
		resp, err := s.RequestText(ctx, business.TextRequestOptions{
			ID:          "country-" + randomRequestID(),
			URL:         target,
			Route:       "direct",
			UserAgent:   "ShadowVPN",
			HeadersOnly: false,
		})
		if err != nil {
			continue
		}
		if resp == nil || resp.Status < 200 || resp.Status >= 300 {
			continue
		}
		if info := business.ParseIPTrace(resp.Body); info != nil && info.CountryCode != "" {
			return info.CountryCode, nil
		}
	}
	return "", nil
}

func randomRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

var _ business.NativeHost = (*Service)(nil)

// stateDirectory：内核状态目录。由 Android 壳在装配前注入（app 私有目录）。
var stateDirectory = ""

// SetStateDirectory：注入内核状态目录（gomobile 入口，java 启动序列调用）。
func SetStateDirectory(dir string) { stateDirectory = dir }

// defaultInitializeConfig：安装种子配置（与 TS createDefaultConfig 同源语义）。
// 密钥语义对齐 TS（web/src/mobile/config-repository.ts）：首次种子随机生成，
// 随 config 持久化固化；InstallSecret 为空时就地生成一次，不独立持久化。
func defaultInitializeConfig() map[string]any {
	secret := InstallSecret
	if secret == "" {
		secret = randomHexSecret()
	}
	return config.CreateDefaultConfig(secret)
}

func randomHexSecret() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// ---- 原语透传面（java 桥逐方法镜像；Go 化时迁移出桥） ----

func (s *Service) ClearLogs(ctx context.Context) error {
	_, err := s.invoke("clearLogs", nil)
	return err
}

func (s *Service) CloseConnections(ctx context.Context, id string) error {
	// Android closeConnections：id=null 表示关闭全部；空串会被 Java 校验拒绝。
	var value any
	if strings.TrimSpace(id) != "" {
		value = id
	}
	_, err := s.invoke("closeConnections", map[string]any{"id": value})
	return err
}

func (s *Service) ExportDocument(ctx context.Context, name, content string) (bool, error) {
	out, err := s.invoke("exportDocument", map[string]any{"name": name, "content": content})
	if err != nil {
		return false, err
	}
	var value struct {
		Canceled bool `json:"canceled"`
	}
	if err := json.Unmarshal(out, &value); err != nil {
		return false, err
	}
	return value.Canceled, nil
}

func (s *Service) ImportDocument(ctx context.Context) (bool, string, error) {
	out, err := s.invoke("importDocument", nil)
	if err != nil {
		return false, "", err
	}
	var value struct {
		Canceled bool   `json:"canceled"`
		Content  string `json:"content"`
	}
	if err := json.Unmarshal(out, &value); err != nil {
		return false, "", err
	}
	return value.Canceled, value.Content, nil
}

func (s *Service) InstallSoftwareUpdate(ctx context.Context) (bool, bool, error) {
	out, err := s.invoke("installSoftwareUpdate", nil)
	if err != nil {
		return false, false, err
	}
	var value struct {
		InstallationRequested bool `json:"installationRequested"`
		PermissionRequired    bool `json:"permissionRequired"`
	}
	if err := json.Unmarshal(out, &value); err != nil {
		return false, false, err
	}
	return value.InstallationRequested, value.PermissionRequired, nil
}

func (s *Service) ListApplications(ctx context.Context) ([]business.InstalledApplication, error) {
	out, err := s.invoke("listApplications", nil)
	if err != nil {
		return nil, err
	}
	// Android 原语返回 {applications: [...]}（TS native-contract 同形）。
	var value struct {
		Applications []business.InstalledApplication `json:"applications"`
	}
	if err := json.Unmarshal(out, &value); err != nil {
		return nil, err
	}
	return value.Applications, nil
}

func (s *Service) NetworkContext(ctx context.Context) (string, error) {
	out, err := s.invoke("networkContext", nil)
	if err != nil {
		return "", err
	}
	var value struct {
		Identity string `json:"identity"`
	}
	if err := json.Unmarshal(out, &value); err != nil {
		return "", err
	}
	return value.Identity, nil
}

func (s *Service) OpenExternal(ctx context.Context, url string) error {
	_, err := s.invoke("openExternal", map[string]any{"url": url})
	return err
}

func (s *Service) OpenPermissionSettings(ctx context.Context, kind string) error {
	_, err := s.invoke("openPermissionSettings", map[string]any{"kind": kind})
	return err
}

func (s *Service) OpenVPNSettings(ctx context.Context) error {
	_, err := s.invoke("openVpnSettings", nil)
	return err
}

func (s *Service) Permissions(ctx context.Context) (*business.PermissionState, error) {
	out, err := s.invoke("permissions", nil)
	if err != nil {
		return nil, err
	}
	var value business.PermissionState
	if err := json.Unmarshal(out, &value); err != nil {
		return nil, err
	}
	return &value, nil
}

func (s *Service) PrepareCountryRuleSet(ctx context.Context, country string, force bool) (string, string, error) {
	out, err := s.invoke("prepareCountryRuleSet", map[string]any{"country": country, "force": force})
	if err != nil {
		return "", "", err
	}
	var value struct {
		Tag  string `json:"tag"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal(out, &value); err != nil {
		return "", "", err
	}
	return value.Tag, value.Path, nil
}

func (s *Service) PrepareSoftwareUpdate(ctx context.Context, options business.SoftwareUpdateOptions) (string, bool, error) {
	payload, err := json.Marshal(map[string]any{
		"url": options.URL, "version": options.Version, "digest": options.Digest,
		"candidates": options.Candidates,
	})
	if err != nil {
		return "", false, err
	}
	out, err := s.invoke("prepareSoftwareUpdate", json.RawMessage(payload))
	if err != nil {
		return "", false, err
	}
	var value struct {
		Version  string `json:"version"`
		Verified bool   `json:"verified"`
	}
	if err := json.Unmarshal(out, &value); err != nil {
		return "", false, err
	}
	return value.Version, value.Verified, nil
}

func (s *Service) PreparedSoftwareUpdate(ctx context.Context) (string, bool, bool, error) {
	out, err := s.invoke("preparedSoftwareUpdate", nil)
	if err != nil {
		return "", false, false, err
	}
	// Android 原语返回 {update: {version, verified} | null}（TS native-contract 同形）。
	var value struct {
		Update *struct {
			Version  string `json:"version"`
			Verified bool   `json:"verified"`
		} `json:"update"`
	}
	if err := json.Unmarshal(out, &value); err != nil {
		return "", false, false, err
	}
	if value.Update == nil {
		return "", false, false, nil
	}
	return value.Update.Version, value.Update.Verified, true, nil
}

func (s *Service) RequestVPNPermission(ctx context.Context) (bool, error) {
	out, err := s.invoke("requestVpnPermission", nil)
	if err != nil {
		return false, err
	}
	var value struct {
		Authorized bool `json:"authorized"`
	}
	if err := json.Unmarshal(out, &value); err != nil {
		return false, err
	}
	return value.Authorized, nil
}
