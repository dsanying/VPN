package mobile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dsanying/shadowvpn-core/business"
)

// fakeBridge：内存原语桥。覆盖状态存取、能力、文档、内核控制（真实 Android
// 上由 NativeClientPrimitives + VpnService 实现）与错误传播。
type fakeBridge struct {
	mu               sync.Mutex
	methods          map[string]int
	store            map[string]string
	rev              int
	fail             string
	lastExpectedNull bool

	running        bool
	startTime      int64
	lastError      string
	receipt        *business.AppliedReceipt
	lastConfig     string
	lastNodes      map[string]string
	startErr       error
	checkConfigErr error

	connectionOwner bool
	country         string

	lastCloseID    any
	lastCloseIDSet bool
	exportName     string
	exportContent  string

	requestTextGate     chan struct{}
	requestTextFinished chan struct{}
}

func (f *fakeBridge) Invoke(method string, request string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.methods[method]++
	if f.fail == method {
		return "", errors.New("桥接注入失败: " + method)
	}
	switch method {
	case "readState":
		var req struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal([]byte(request), &req)
		content, found := f.store[req.Name]
		// 对齐 Android NativeClientPrimitives.readState 实际形状：
		// 不存在时 content/revision 为 null（旧宿主不带 found，验证 Go 侧兼容）。
		var contentValue any
		revision := any(nil)
		if found {
			contentValue = content
			revision = "r" + itoa(f.rev+1)
		}
		f.rev++
		return mustJSON(map[string]any{
			"content": contentValue, "revision": revision,
		}), nil
	case "writeState":
		var req struct {
			Name             string  `json:"name"`
			Content          string  `json:"content"`
			ExpectedRevision *string `json:"expectedRevision"`
		}
		_ = json.Unmarshal([]byte(request), &req)
		f.lastExpectedNull = req.ExpectedRevision == nil
		f.store[req.Name] = req.Content
		f.rev++
		return mustJSON(map[string]any{"revision": "r" + itoa(f.rev)}), nil
	case "deleteState":
		var req struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal([]byte(request), &req)
		delete(f.store, req.Name)
		return "null", nil
	case "capabilities":
		return mustJSON(business.HostCapabilities{
			Platform: "android", VPN: true, ConnectionOwner: f.connectionOwner,
		}), nil
	case "clientInfo":
		return mustJSON(business.ClientInfo{
			AppVersion: "9.9.9-test", AppName: "暗影VPN", Platform: "android", Arch: "arm64", OSVersion: "34",
		}), nil
	case "coreVersion":
		return mustJSON(map[string]any{"version": "1.14.2-test"}), nil
	case "coreEnvironment":
		return mustJSON(map[string]any{"stateDirectory": "/data/test/core", "version": "1.14.2-test"}), nil
	case "networkContext":
		return mustJSON(map[string]any{"identity": "wifi-home"}), nil
	case "checkConfig":
		if f.checkConfigErr != nil {
			return "", f.checkConfigErr
		}
		return "null", nil
	case "status":
		return mustJSON(f.statusValue()), nil
	case "start":
		var req struct {
			Config string            `json:"config"`
			Nodes  map[string]string `json:"nodes"`
		}
		_ = json.Unmarshal([]byte(request), &req)
		if f.startErr != nil {
			f.lastError = f.startErr.Error()
			return "", f.startErr
		}
		if strings.TrimSpace(req.Config) == "" {
			f.lastError = "缺少有效内核配置"
			return "", errors.New(f.lastError)
		}
		sum := sha256.Sum256([]byte(req.Config))
		f.lastConfig = req.Config
		f.lastNodes = req.Nodes
		f.running = true
		f.startTime = 1700000000000
		f.lastError = ""
		f.receipt = &business.AppliedReceipt{ConfigDigest: hex.EncodeToString(sum[:]), Nodes: req.Nodes}
		return mustJSON(f.statusValue()), nil
	case "stop":
		f.running = false
		f.receipt = nil
		f.lastError = ""
		return mustJSON(f.statusValue()), nil
	case "appliedReceipt":
		if f.running && f.receipt != nil {
			return mustJSON(f.receipt), nil
		}
		return "null", nil
	case "requestText":
		if f.requestTextGate != nil {
			gate := f.requestTextGate
			f.mu.Unlock()
			<-gate
			f.mu.Lock()
		}
		body := "ip=203.0.113.10\n"
		if f.country != "" {
			body += "loc=" + f.country + "\n"
		}
		if f.requestTextFinished != nil {
			select {
			case f.requestTextFinished <- struct{}{}:
			default:
			}
		}
		return mustJSON(map[string]any{"status": 200, "body": body}), nil
	case "listApplications":
		return mustJSON(map[string]any{"applications": []any{map[string]any{
			"id": "com.example.app", "name": "Example", "packageName": "com.example.app",
			"path": "android-package:com.example.app", "processPaths": []any{"android-package:com.example.app"},
			"processPathRegex": []any{}, "coverage": "package",
			"iconDataUrl": "data:image/png;base64,AA==",
		}}}), nil
	case "preparedSoftwareUpdate":
		if f.country == "no-update" {
			return mustJSON(map[string]any{"update": nil}), nil
		}
		return mustJSON(map[string]any{"update": map[string]any{"version": "0.5.0", "verified": true}}), nil
	case "measureNode":
		return mustJSON(map[string]any{
			"latency": 42, "testedAt": 1700000000000, "status": 204, "body": "",
			"detail": map[string]any{
				"entry":       map[string]any{"status": "ok", "latencyMs": 12},
				"proxyTarget": "https://example.com/generate_204",
				"proxyReason": "connectivity-check",
			},
		}), nil
	case "prepareCountryRuleSet":
		var req struct {
			Country string `json:"country"`
			Force   bool   `json:"force"`
		}
		_ = json.Unmarshal([]byte(request), &req)
		if req.Country == "" {
			return "", errors.New("region required")
		}
		return mustJSON(map[string]any{
			"tag":    "geoip-" + req.Country,
			"path":   "/data/test/rules/geoip-" + strings.ToLower(req.Country) + ".srs",
			"format": "binary",
		}), nil
	case "requestVpnPermission":
		return mustJSON(map[string]any{"authorized": true}), nil
	case "closeConnections":
		var req map[string]any
		_ = json.Unmarshal([]byte(request), &req)
		f.lastCloseID, f.lastCloseIDSet = req["id"], true
		return "null", nil
	case "exportDocument":
		var req struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		}
		_ = json.Unmarshal([]byte(request), &req)
		f.exportName, f.exportContent = req.Name, req.Content
		return mustJSON(map[string]any{"canceled": false}), nil
	case "importDocument":
		return mustJSON(map[string]any{"canceled": true}), nil
	default:
		return "null", nil
	}
}

func (f *fakeBridge) statusValue() map[string]any {
	out := map[string]any{"running": f.running, "busy": false}
	if f.running {
		out["startTime"] = f.startTime
	}
	if f.lastError != "" {
		out["error"] = f.lastError
	}
	if f.receipt != nil {
		out["appliedReceipt"] = f.receipt
	}
	return out
}

func (f *fakeBridge) Listen(event string, listener EventListener) int64 {
	return 0
}

func (f *fakeBridge) calls(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.methods[method]
}

func mustJSON(value any) string {
	out, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(out)
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	digits := ""
	for v > 0 {
		digits = string(rune('0'+v%10)) + digits
		v /= 10
	}
	return digits
}

func newTestService(t *testing.T) (*Service, *fakeBridge) {
	t.Helper()
	InstallSecret = "test-secret"
	stateDirectory = "/data/test/core"
	bridge := &fakeBridge{store: map[string]string{}, methods: map[string]int{}, connectionOwner: true}
	service, err := New(bridge)
	if err != nil {
		t.Fatalf("装配失败: %v", err)
	}
	t.Cleanup(func() { stateDirectory = ""; InstallSecret = "" })
	return service, bridge
}

func TestNewAssemblesRuntimeWithoutTouchingKernel(t *testing.T) {
	service, bridge := newTestService(t)
	if service.rt == nil || service.rt.Config == nil {
		t.Fatal("运行时未装配")
	}
	if bridge.calls("capabilities") != 1 {
		t.Fatalf("装配应恰好读取一次能力, got %d", bridge.calls("capabilities"))
	}
	if bridge.calls("start") != 0 || bridge.calls("stop") != 0 {
		t.Fatal("装配不得启停内核")
	}
}

func TestStateDocumentRoundTripWithRevision(t *testing.T) {
	service, _ := newTestService(t)
	ctx := context.Background()
	_, found, revision, err := service.ReadState(ctx, "documents/app")
	if err != nil || found {
		t.Fatalf("首次读应未命中, found=%v err=%v", found, err)
	}
	newRevision, err := service.WriteState(ctx, "documents/app", "{\"servers\":[]}", revision)
	if err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if newRevision == "" {
		t.Fatal("写入必须返回 revision")
	}
	content, found, revision2, err := service.ReadState(ctx, "documents/app")
	if err != nil || !found || content != "{\"servers\":[]}" || revision2 == revision {
		t.Fatalf("回读不符: found=%v content=%q", found, content)
	}
	if err := service.DeleteState(ctx, "documents/app"); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, found, _, _ := service.ReadState(ctx, "documents/app"); found {
		t.Fatal("删除后不得再命中")
	}
}

// 回归：内核控制面必须经宿主桥（Android = NativeClientPrimitives + VpnService），
// 不能在 Go 进程内自造 tun（core/runtime 的进程内实现只把 tun 换成 localhost mixed，
// 真机无法建立 VPN）。此前 mobile.go 绕过桥直控 runtime，导致真机启动即失败。
func TestKernelControlRoutesThroughBridge(t *testing.T) {
	service, bridge := newTestService(t)
	ctx := context.Background()
	configJSON := "{\"inbounds\":[]}"
	if err := service.CheckConfig(ctx, configJSON); err != nil {
		t.Fatalf("配置校验经桥失败: %v", err)
	}
	if bridge.calls("checkConfig") != 1 {
		t.Fatalf("checkConfig 未经桥, got %d", bridge.calls("checkConfig"))
	}
	bridge.checkConfigErr = errors.New("内核配置无效：缺少有效内核配置")
	if err := service.CheckConfig(ctx, "{}"); err == nil || !strings.Contains(err.Error(), "缺少有效内核配置") {
		t.Fatalf("校验错误未透传: %v", err)
	}
	bridge.checkConfigErr = nil

	nodes := map[string]string{"n1": strings.Repeat("a", 64)}
	status, err := service.Start(ctx, configJSON, nodes)
	if err != nil {
		t.Fatalf("启动经桥失败: %v", err)
	}
	if !status.Running || status.StartTime != 1700000000000 {
		t.Fatalf("启动状态不符: %+v", status)
	}
	if bridge.calls("start") != 1 || bridge.lastConfig != configJSON || bridge.lastNodes["n1"] != nodes["n1"] {
		t.Fatalf("start 未把 config/nodes 透传给宿主: calls=%d", bridge.calls("start"))
	}
	if status.AppliedReceipt == nil {
		t.Fatal("启动状态应携带宿主 receipt")
	}

	current, err := service.Status(ctx)
	if err != nil || !current.Running {
		t.Fatalf("status 未读取宿主状态: %+v err=%v", current, err)
	}
	receipt, err := service.AppliedReceipt(ctx)
	if err != nil || receipt == nil {
		t.Fatalf("appliedReceipt 读取失败: %v", err)
	}
	sum := sha256.Sum256([]byte(configJSON))
	if receipt.ConfigDigest != hex.EncodeToString(sum[:]) || receipt.Nodes["n1"] != nodes["n1"] {
		t.Fatalf("receipt 不符: %+v", receipt)
	}

	stopped, err := service.Stop(ctx)
	if err != nil || stopped.Running {
		t.Fatalf("停止失败: %+v err=%v", stopped, err)
	}
	if bridge.calls("stop") != 1 {
		t.Fatalf("stop 未经桥, got %d", bridge.calls("stop"))
	}
	if receipt, err := service.AppliedReceipt(ctx); err != nil || receipt != nil {
		t.Fatalf("停止后 receipt 应清空: %+v err=%v", receipt, err)
	}

	bridge.startErr = errors.New("未获得VPN授权")
	if _, err := service.Start(ctx, configJSON, nodes); err == nil || !strings.Contains(err.Error(), "未获得VPN授权") {
		t.Fatalf("启动错误未透传: %v", err)
	}
}

func TestFirstSeedWriteSendsNullExpectedRevision(t *testing.T) {
	// java CAS: expectedRevision null = 文档尚不存在；空串与 null 比较失败。
	// 引擎重建后首写必须把空 revision 映射为 null。
	service, bridge := newTestService(t)
	ctx := context.Background()
	bridge.store["config"] = "" // 占位: 模拟「revision 未知但文档可能不存在」
	delete(bridge.store, "config")
	revision, err := service.WriteState(ctx, "config", "{}", "")
	if err != nil {
		t.Fatalf("首写失败: %v", err)
	}
	if revision == "" || !bridge.lastExpectedNull {
		t.Fatalf("首写必须映射 expectedRevision=null, got null=%v revision=%q", bridge.lastExpectedNull, revision)
	}
}

func TestBridgePayloadShapesMatchAndroidPrimitives(t *testing.T) {
	service, bridge := newTestService(t)
	ctx := context.Background()

	apps, err := service.ListApplications(ctx)
	if err != nil || len(apps) != 1 {
		t.Fatalf("解析 applications 包装失败: %+v err=%v", apps, err)
	}
	if apps[0].ID != "com.example.app" || apps[0].Name != "Example" || apps[0].Coverage != "package" ||
		apps[0].PackageName == nil || *apps[0].PackageName != "com.example.app" ||
		apps[0].IconDataURL == nil || len(apps[0].ProcessPaths) != 1 {
		t.Fatalf("应用字段不完整: %+v", apps[0])
	}

	version, verified, found, err := service.PreparedSoftwareUpdate(ctx)
	if err != nil || !found || !verified || version != "0.5.0" {
		t.Fatalf("解析 preparedSoftwareUpdate 包装失败: version=%q verified=%v found=%v err=%v", version, verified, found, err)
	}
	bridge.country = "no-update"
	if _, _, found, err := service.PreparedSoftwareUpdate(ctx); err != nil || found {
		t.Fatalf("update=null 应返回 found=false: found=%v err=%v", found, err)
	}
	bridge.country = ""

	result, err := service.MeasureNode(ctx, business.MeasureNodeOptions{
		ID: "probe-1", Config: "{}", Tag: "node-1", Target: "https://example.com", Address: "example.com", Port: 443,
	})
	if err != nil || result == nil || result.Detail == nil || result.Detail.Entry == nil {
		t.Fatalf("节点检测结果解析失败: %+v err=%v", result, err)
	}
	if result.Detail.Entry.LatencyMS != 12 || result.Detail.ProxyTarget != "https://example.com/generate_204" ||
		result.Detail.ProxyReason != "connectivity-check" || result.Status != 204 {
		t.Fatalf("节点检测详情丢字段: %+v", result.Detail)
	}
}

func TestBridgeErrorPropagatesVerbatim(t *testing.T) {
	service, bridge := newTestService(t)
	bridge.fail = "capabilities"
	// capabilities 已在装配期读过；此处在业务调途上再读必须传播原文错误。
	if _, err := service.Capabilities(context.Background()); err == nil || !strings.Contains(err.Error(), "桥接注入失败") {
		t.Fatalf("错误未透传: %v", err)
	}
}

func smartConfig() map[string]any {
	return map[string]any{
		"proxyMode":        "smart",
		"selectedServerId": "n1",
		"servers": []any{map[string]any{
			"id": "n1", "name": "Example", "protocol": "shadowsocks",
			"address": "example.com", "port": 443,
			"shadowsocksSettings": map[string]any{"method": "aes-128-gcm", "password": "fictional-password"},
		}},
		"appRules":    []any{},
		"customRules": []any{},
	}
}

func TestCompileProbeConfigBuildsDialOnlyConfig(t *testing.T) {
	service, _ := newTestService(t)
	saved := smartConfig()
	node := saved["servers"].([]any)[0].(map[string]any)
	raw, tag, err := service.compileProbeConfig(context.Background(), node, saved)
	if err != nil {
		t.Fatalf("探测配置生成失败: %v", err)
	}
	if tag != "node-n1" {
		t.Fatalf("探测 tag 不符: %q", tag)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("探测配置非合法 JSON: %v", err)
	}
	if _, present := parsed["inbounds"]; present {
		t.Fatal("探测配置不得包含 inbounds")
	}
	if _, present := parsed["services"]; present {
		t.Fatal("探测配置不得包含 services")
	}
	route, _ := parsed["route"].(map[string]any)
	if rules, ok := route["rules"].([]any); !ok || len(rules) != 0 {
		t.Fatalf("探测配置 route.rules 必须为空: %#v", route["rules"])
	}
	foundNode := false
	if outbounds, ok := parsed["outbounds"].([]any); ok {
		for _, ob := range outbounds {
			if m, ok := ob.(map[string]any); ok && m["tag"] == "node-n1" {
				foundNode = true
			}
		}
	}
	if !foundNode {
		t.Fatalf("探测配置缺少节点出站: %s", raw)
	}
}

func TestAndroidDispatchShapesAndBackups(t *testing.T) {
	service, bridge := newTestService(t)
	ctx := context.Background()
	engine := service.Runtime().Service
	if err := engine.Initialize(ctx); err != nil {
		t.Fatalf("初始化失败: %v", err)
	}
	response := engine.Invoke(ctx, "permissions:requestVpn", nil)
	if !response.Success {
		t.Fatalf("请求VPN授权失败: %+v", response)
	}
	data, _ := response.Data.(map[string]any)
	if authorized, _ := data["authorized"].(bool); !authorized {
		t.Fatalf("permissions:requestVpn 必须返回 {authorized}: %#v", response.Data)
	}

	if err := service.CloseConnections(ctx, ""); err != nil {
		t.Fatalf("关闭全部连接失败: %v", err)
	}
	if !bridge.lastCloseIDSet || bridge.lastCloseID != nil {
		t.Fatalf("closeAll 必须传 id=null: %#v", bridge.lastCloseID)
	}

	response = engine.Invoke(ctx, "backup:export", map[string]any{"categories": []any{}})
	if !response.Success {
		t.Fatalf("备份导出失败: %+v", response)
	}
	exportedRaw, _ := json.Marshal(response.Data)
	var exported map[string]any
	if err := json.Unmarshal(exportedRaw, &exported); err != nil {
		t.Fatalf("备份导出结果非 JSON: %v", err)
	}
	if success, _ := exported["success"].(bool); !success {
		t.Fatalf("备份导出结果不符: %#v", response.Data)
	}
	if !strings.HasPrefix(bridge.exportName, "shadowvpn-backup-") || !json.Valid([]byte(bridge.exportContent)) {
		t.Fatalf("备份文档名/内容不符: name=%q", bridge.exportName)
	}

	response = engine.Invoke(ctx, "backup:getInfo", nil)
	if !response.Success {
		t.Fatalf("备份信息读取失败: %+v", response)
	}
	info, _ := response.Data.(map[string]any)
	if _, ok := info["serverCount"]; !ok {
		t.Fatalf("备份信息缺少 serverCount: %#v", response.Data)
	}

	response = engine.Invoke(ctx, "localImport:parse", map[string]any{
		"text": "https://example.com/subscription\nvless://00000000-0000-4000-8000-000000000001@example.com:443?encryption=none&security=tls&sni=example.com&type=ws&path=%2Fws#Example\n",
	})
	if !response.Success {
		t.Fatalf("本地导入失败: %+v", response)
	}
	imported, _ := response.Data.(map[string]any)
	if imported["format"] != "links" {
		t.Fatalf("本地导入格式不符: %#v", imported)
	}
	if subs, _ := imported["subscriptions"].([]map[string]any); len(subs) != 1 || subs[0]["name"] != "example.com" {
		t.Fatalf("本地导入订阅识别不符: %#v", imported["subscriptions"])
	}
	nodes, _ := imported["nodes"].([]map[string]any)
	if len(nodes) != 1 || nodes[0]["protocol"] != "vless" || nodes[0]["address"] != "example.com" {
		t.Fatalf("本地导入节点不符: %#v", imported["nodes"])
	}

	response = engine.Invoke(ctx, "server:generateUrl", map[string]any{"server": map[string]any{
		"id": "n1", "name": "Example", "protocol": "vless", "address": "example.com", "port": 443,
		"uuid": "00000000-0000-4000-8000-000000000001", "security": "tls",
		"tlsSettings": map[string]any{"serverName": "example.com"},
	}})
	if !response.Success {
		t.Fatalf("生成分享链接失败: %+v", response)
	}
	shareURL, _ := response.Data.(string)
	if !strings.HasPrefix(shareURL, "vless://") {
		t.Fatalf("分享链接形态不符: %#v", response.Data)
	}

	response = engine.Invoke(ctx, "diagnostic:export", nil)
	if !response.Success {
		t.Fatalf("诊断导出失败: %+v", response)
	}
	diagnosticRaw, _ := json.Marshal(response.Data)
	var diagnostic map[string]any
	if err := json.Unmarshal(diagnosticRaw, &diagnostic); err != nil || diagnostic["success"] != true {
		t.Fatalf("诊断导出结果不符: %#v", response.Data)
	}
	if !strings.HasPrefix(bridge.exportName, "shadowvpn-diagnostic-") ||
		!strings.HasSuffix(bridge.exportName, ".md") {
		t.Fatalf("诊断文档名不符: %q", bridge.exportName)
	}
	if !strings.Contains(bridge.exportContent, "诊断报告") || strings.Contains(bridge.exportContent, InstallSecret) {
		t.Fatalf("诊断报告内容/脱敏不符: %q", bridge.exportContent[:min(200, len(bridge.exportContent))])
	}
}

func TestCompileSmartConfigUsesHostFacts(t *testing.T) {
	service, bridge := newTestService(t)
	bridge.country = "US"
	saved := smartConfig()
	out, err := service.compileCoreConfig(context.Background(), saved)
	if err != nil {
		t.Fatalf("smart 配置生成失败: %v", err)
	}
	if bridge.calls("requestText") == 0 || bridge.calls("prepareCountryRuleSet") != 1 {
		t.Fatalf("smart 模式未通过宿主确认地区并准备规则集: target=%d ruleset=%d",
			bridge.calls("requestText"), bridge.calls("prepareCountryRuleSet"))
	}
	if !strings.Contains(out, "geoip-US") || !strings.Contains(out, "/data/test/rules/geoip-us.srs") {
		t.Fatalf("生成配置缺少地区规则集: %s", out)
	}

	// 无法确认地区：明确失败，不默认任何国家。
	bridge.country = ""
	if _, err := service.compileCoreConfig(context.Background(), saved); err == nil || !strings.Contains(err.Error(), "无法确认当前网络地区") {
		t.Fatalf("地区未知必须失败: %v", err)
	}
}

func TestCompileConfigHonorsApplicationRoutingCapability(t *testing.T) {
	saved := smartConfig()
	saved["customRules"] = []any{map[string]any{
		"id": "rule-app", "type": "processPathRegex", "values": []any{"com.example.app"},
		"action": "direct", "enabled": true,
		"applications": []any{map[string]any{
			"id": "app-1", "name": "Example", "path": "", "processPaths": []any{},
			"processPathRegex": []any{"com.example.app"}, "coverage": "package", "packageName": "com.example.app",
		}},
	}}

	service, bridge := newTestService(t)
	bridge.country = "US"
	out, err := service.compileCoreConfig(context.Background(), saved)
	if err != nil {
		t.Fatalf("应用规则在 ConnectionOwner 能力下应生成: %v", err)
	}
	if !strings.Contains(out, "package_name") {
		t.Fatalf("生成配置缺少包名规则: %s", out)
	}

	deniedBridge := &fakeBridge{store: map[string]string{}, methods: map[string]int{}, connectionOwner: false, country: "US"}
	denied, err := New(deniedBridge)
	if err != nil {
		t.Fatalf("装配失败: %v", err)
	}
	t.Cleanup(func() { stateDirectory = ""; InstallSecret = "" })
	if _, err := denied.compileCoreConfig(context.Background(), saved); err == nil || !strings.Contains(err.Error(), "Android application ownership") {
		t.Fatalf("缺失应用归属能力时不得生成包名规则: %v", err)
	}
}

// 回归：ClientService.emit（configChanged/proxyStarted/Stopped/Error）必须同时
// 投递宿主 Emit（此前只进进程内 listeners，Android/Wails 宿主桥完全收不到）。
func TestConfigChangeDoesNotBlockOnIPInfoRefresh(t *testing.T) {
	service, bridge := newTestService(t)
	ctx := context.Background()
	engine := service.Runtime().Service
	if err := engine.Initialize(ctx); err != nil {
		t.Fatalf("初始化失败: %v", err)
	}
	added := engine.Invoke(ctx, "server:add", map[string]any{
		"name": "Example", "protocol": "shadowsocks", "address": "example.com", "port": float64(8388),
		"shadowsocksSettings": map[string]any{"method": "aes-128-gcm", "password": "fictional-password"},
	})
	if !added.Success {
		t.Fatalf("新增节点失败: %+v", added)
	}
	serverID := added.Data.(map[string]any)["id"].(string)
	bridge.requestTextGate = make(chan struct{})
	bridge.requestTextFinished = make(chan struct{}, 1)
	done := make(chan business.APIResponse, 1)
	go func() {
		done <- engine.Invoke(ctx, "server:switch", map[string]any{"serverId": serverID})
	}()
	select {
	case response := <-done:
		if !response.Success {
			t.Fatalf("切换节点失败: %+v", response)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server:switch 被出口检测同步刷新阻塞")
	}
	close(bridge.requestTextGate)
	select {
	case <-bridge.requestTextFinished:
	case <-time.After(2 * time.Second):
		t.Fatal("出口检测刷新未在后台执行")
	}
}

func TestClientServiceEventsReachHostEmit(t *testing.T) {
	InstallSecret = "test-secret"
	stateDirectory = "/data/test/core"
	bridge := &fakeBridge{store: map[string]string{}, methods: map[string]int{}, connectionOwner: true}
	var mu sync.Mutex
	channels := []string{}
	service, err := NewWithEmit(bridge, func(channel string, data any) {
		mu.Lock()
		channels = append(channels, channel)
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("装配失败: %v", err)
	}
	t.Cleanup(func() { stateDirectory = ""; InstallSecret = "" })
	ctx := context.Background()
	if err := service.Runtime().Service.Initialize(ctx); err != nil {
		t.Fatalf("初始化失败: %v", err)
	}
	response := service.Runtime().Service.Invoke(ctx, "config:updateMode", map[string]any{"mode": "direct"})
	if !response.Success {
		t.Fatalf("更新模式失败: %+v", response)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, channel := range channels {
		if channel == business.EventConfigChanged {
			return
		}
	}
	t.Fatalf("configChanged 未投递宿主 emit: %v", channels)
}
