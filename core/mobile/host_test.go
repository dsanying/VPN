package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/dsanying/shadowvpn-core/business"
	"github.com/dsanying/shadowvpn-core/runtime"
)

// fakeBridge：内存原语桥。行为覆盖状态存取、能力、文档与错误传播。
type fakeBridge struct {
	mu               sync.Mutex
	methods          map[string]int
	store            map[string]string
	rev              int
	fail             string
	lastExpectedNull bool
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
		revision := any("r" + itoa(f.rev+1))
		if !found {
			revision = nil // 对齐 java: 文档不存在时 revision 为 null
		}
		f.rev++
		return mustJSON(map[string]any{
			"content": content, "found": found, "revision": revision,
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
			Platform: "android", VPN: true, ConnectionOwner: true,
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
	default:
		return "null", nil
	}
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
	bridge := &fakeBridge{store: map[string]string{}, methods: map[string]int{}}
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
	if runtime.Running() {
		t.Fatal("装配不得启动内核")
	}
	if bridge.calls("capabilities") != 1 {
		t.Fatalf("装配应恰好读取一次能力, got %d", bridge.calls("capabilities"))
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

func TestKernelControlInProcessWithoutBridge(t *testing.T) {
	service, bridge := newTestService(t)
	ctx := context.Background()
	// 配置校验完全进程内，不经桥。
	if err := service.CheckConfig(ctx, "not-json"); err == nil {
		t.Fatal("非法配置必须报错")
	}
	if err := service.CheckConfig(ctx, "{}"); err == nil {
		t.Fatal("空配置必须报错")
	}
	// Start 失败路径：错误必须回写状态且不残留监听。
	if _, err := service.Start(ctx, "{}", nil); err == nil {
		t.Fatal("空配置启动必须失败")
	}
	status, err := service.Status(ctx)
	if err != nil {
		t.Fatalf("状态读取失败: %v", err)
	}
	if status.Running || status.Error == "" {
		t.Fatalf("失败后状态不符: running=%v error=%q", status.Running, status.Error)
	}
	if bridge.calls("start") != 0 || bridge.calls("stop") != 0 {
		t.Fatal("内核控制面不得跨桥")
	}
	// 停止未运行内核：应幂等成功。
	if _, err := service.Stop(ctx); err != nil {
		t.Fatalf("空闲停止应幂等成功: %v", err)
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

func TestBridgeErrorPropagatesVerbatim(t *testing.T) {
	service, bridge := newTestService(t)
	bridge.fail = "capabilities"
	// capabilities 已在装配期读过；此处在业务调途上再读必须传播原文错误。
	if _, err := service.Capabilities(context.Background()); err == nil || !strings.Contains(err.Error(), "桥接注入失败") {
		t.Fatalf("错误未透传: %v", err)
	}
}
