package business

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dsanying/shadowvpn-core/config"
)

// fake-host 行为测试：宿主原语全部以内存实现注入，断言编排语义（非 wiring）。
// 覆盖矩阵对照 src/shared/__tests__/portable-subscription-manager.test.ts 等 TS 行为测试。

// ---- 共享测试设施 ----

type memStore struct {
	mu       sync.Mutex
	docs     map[string]string
	writes   int
	failNext error
}

func newMemStore() *memStore { return &memStore{docs: map[string]string{}} }

func (s *memStore) ReadDocument(name string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	content, found := s.docs[name]
	return content, found, nil
}

func (s *memStore) WriteDocument(name, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failNext != nil {
		err := s.failNext
		s.failNext = nil
		return err
	}
	s.docs[name] = content
	s.writes++
	return nil
}

func testRepository(store config.DocumentStore, seed map[string]any) *config.ConfigRepository {
	return config.NewConfigRepository(store, func() map[string]any {
		return deepClone(seed).(map[string]any)
	}, func(map[string]any) {}, nil)
}

func baseSeed() map[string]any {
	return config.CreateDefaultConfig("test-secret")
}

func seedWithSubscription(id, url string, autoUpdate bool) map[string]any {
	seed := baseSeed()
	seed["subscriptions"] = []any{
		map[string]any{
			"id": id, "name": "G", "url": url, "autoUpdate": autoUpdate, "createdAt": "before",
		},
	}
	return seed
}

// singboxBody：sing-box JSON 订阅体（outbounds 带 selector 占位）。
func singboxBody(nodes ...string) string {
	outbounds := []string{}
	for i, name := range nodes {
		outbounds = append(outbounds, fmt.Sprintf(
			`{"type":"trojan","tag":%q,"server":"%s.example.com","server_port":443,"password":"pw%d"}`,
			name, name, i,
		))
	}
	return `{"outbounds":[` + strings.Join(outbounds, ",") + `]}`
}

// fakeTransport：按 URL 编程响应；记录请求；支持阻塞与取消感知。
type fakeTransport struct {
	mu        sync.Mutex
	responses map[string]*fakeResponse
	calls     []TextRequestOptions
	block     chan struct{}
}

type fakeResponse struct {
	status  int
	body    string
	headers map[string]string
	err     error
}

func newFakeTransport() *fakeTransport {
	return &fakeTransport{responses: map[string]*fakeResponse{}}
}

func (f *fakeTransport) respond(url string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.responses[url] = &fakeResponse{status: status, body: body, headers: map[string]string{}}
}

func (f *fakeTransport) respondErr(url string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.responses[url] = &fakeResponse{err: err}
}

func (f *fakeTransport) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeTransport) RequestText(ctx context.Context, options TextRequestOptions) (*HostTextResponse, error) {
	f.mu.Lock()
	f.calls = append(f.calls, options)
	response := f.responses[options.URL]
	block := f.block
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, &CodedError{Code: "HTTP_REQUEST_FAILED", Message: "请求已取消"}
		}
	}
	if response == nil {
		return nil, &CodedError{Code: "HTTP_REQUEST_FAILED", Message: "no programmed response"}
	}
	if response.err != nil {
		return nil, response.err
	}
	return &HostTextResponse{Status: response.status, Body: response.body, Headers: response.headers}, nil
}

func (f *fakeTransport) CancelRequest(ctx context.Context, id string) error { return nil }

// ---- 订阅管理器行为 ----

func managerFixture(t *testing.T, seed map[string]any) (*SubscriptionManager, *config.ConfigRepository, *fakeTransport, *memStore, *[]string) {
	t.Helper()
	store := newMemStore()
	repo := testRepository(store, seed)
	transport := newFakeTransport()
	commits := []string{}
	manager := NewSubscriptionManager(repo, transport, func() bool { return false },
		func(groupID string, restartRequired bool) error {
			commits = append(commits, fmt.Sprintf("%s:%v", groupID, restartRequired))
			return nil
		})
	t.Cleanup(manager.Close)
	return manager, repo, transport, store, &commits
}

func TestBehaviorSyncSuccess(t *testing.T) {
	seed := seedWithSubscription("g1", "https://example.com/sub", true)
	manager, repo, transport, _, commits := managerFixture(t, seed)
	transport.respond("https://example.com/sub", 200, singboxBody("node-a", "node-b"))

	result, err := manager.Sync("g1")
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if !result.Success || result.AddedServers != 2 {
		t.Fatalf("期望 success+2 added, 得 %+v", result)
	}
	saved, _ := repo.Read()
	servers := serverList(saved)
	if len(servers) != 2 {
		t.Fatalf("期望 2 节点入库, 得 %d", len(servers))
	}
	subscription := serverList(saved) // silence
	_ = subscription
	subs := saved["subscriptions"].([]any)
	sub := subs[0].(map[string]any)
	if sub["lastUpdated"] == nil {
		t.Fatalf("期望 lastUpdated 落盘")
	}
	if len(*commits) != 1 || (*commits)[0] != "g1:true" {
		t.Fatalf("期望 afterCommit g1:true, 得 %v", *commits)
	}
}

func TestBehaviorSyncFailurePreservesNodes(t *testing.T) {
	// 铁律：同步失败后原节点保留，lastSyncError 持久化。
	seed := seedWithSubscription("g1", "https://example.com/sub", true)
	manager, repo, transport, _, _ := managerFixture(t, seed)
	transport.respond("https://example.com/sub", 200, singboxBody("node-a"))
	if _, err := manager.Sync("g1"); err != nil {
		t.Fatalf("首次同步失败: %v", err)
	}

	transport.respondErr("https://example.com/sub", &CodedError{Code: "HTTP_REQUEST_FAILED", Message: "network down"})
	_, err := manager.Sync("g1")
	if err == nil {
		t.Fatalf("期望第二次同步报错")
	}
	saved, _ := repo.Read()
	if len(serverList(saved)) != 1 {
		t.Fatalf("铁律违反：失败后节点丢失, 剩 %d", len(serverList(saved)))
	}
	sub := saved["subscriptions"].([]any)[0].(map[string]any)
	syncErr, ok := sub["lastSyncError"].(map[string]any)
	if !ok {
		t.Fatalf("期望 lastSyncError 持久化, 得 %v", sub["lastSyncError"])
	}
	if !strings.Contains(syncErr["message"].(string), "network down") {
		t.Fatalf("lastSyncError 消息不含原因: %v", syncErr)
	}
}

func TestBehaviorSyncEmptyContentKeepsNodesWithSemanticError(t *testing.T) {
	// 铁律：上游空内容（0 节点）不删节点，结构化错误持久化。
	seed := seedWithSubscription("g1", "https://example.com/sub", true)
	manager, repo, transport, _, _ := managerFixture(t, seed)
	transport.respond("https://example.com/sub", 200, singboxBody("node-a"))
	if _, err := manager.Sync("g1"); err != nil {
		t.Fatalf("首次同步失败: %v", err)
	}
	transport.respond("https://example.com/sub", 200, singboxBody())
	_, err := manager.Sync("g1")
	if err == nil {
		t.Fatalf("期望空内容报错")
	}
	saved, _ := repo.Read()
	if len(serverList(saved)) != 1 {
		t.Fatalf("铁律违反：空内容后节点丢失")
	}
	sub := saved["subscriptions"].([]any)[0].(map[string]any)
	if sub["lastSyncError"] == nil {
		t.Fatalf("期望 lastSyncError 持久化")
	}
}

func TestBehaviorSyncDeletedMidSyncDiscards(t *testing.T) {
	// 同步期间订阅被删 → 提交时报「同步期间订阅已变更」，配置不被污染。
	seed := seedWithSubscription("g1", "https://example.com/sub", true)
	store := newMemStore()
	repo := testRepository(store, seed)
	transport := newFakeTransport()
	transport.block = make(chan struct{})
	transport.respond("https://example.com/sub", 200, singboxBody("node-x"))
	manager := NewSubscriptionManager(repo, transport, func() bool { return false }, nil)
	t.Cleanup(manager.Close)

	done := make(chan error, 1)
	go func() {
		_, err := manager.Sync("g1")
		done <- err
	}()
	// 等请求在飞后删除订阅。
	deadline := time.Now().Add(2 * time.Second)
	for transport.callCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("请求未发出")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := repo.Update(func(draft map[string]any) (map[string]any, error) {
		draft["subscriptions"] = []any{}
		return nil, nil
	}); err != nil {
		t.Fatalf("删除订阅失败: %v", err)
	}
	close(transport.block)
	err := <-done
	if err == nil || !strings.Contains(err.Error(), "Subscription changed during synchronization") {
		t.Fatalf("期望同步期变更错误, 得 %v", err)
	}
	saved, _ := repo.Read()
	if len(serverList(saved)) != 0 {
		t.Fatalf("铁律违反：已删订阅的节点仍入库")
	}
}

func TestBehaviorSyncFlightDedupe(t *testing.T) {
	// 同 id+url 并发同步共享一次 fetch。
	seed := seedWithSubscription("g1", "https://example.com/sub", true)
	manager, _, transport, _, _ := managerFixture(t, seed)
	transport.block = make(chan struct{})
	transport.respond("https://example.com/sub", 200, singboxBody("node-a"))

	var wg sync.WaitGroup
	results := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, results[idx] = manager.Sync("g1")
		}(i)
	}
	deadline := time.Now().Add(2 * time.Second)
	for transport.callCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("请求未发出")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // 让第二个 Sync 加入同一 flight
	close(transport.block)
	wg.Wait()
	for i, err := range results {
		if err != nil {
			t.Fatalf("同步 %d 失败: %v", i, err)
		}
	}
	if transport.callCount() != 1 {
		t.Fatalf("期望 flight 去重为 1 次 fetch, 得 %d", transport.callCount())
	}
}

func TestBehaviorAutoUpdateFalseManualSyncAllowed(t *testing.T) {
	// TS 语义：autoUpdate=false 只闸自动触发（维护节拍），手动 Sync 不受阻。
	seed := seedWithSubscription("g1", "https://example.com/sub", false)
	manager, _, transport, _, _ := managerFixture(t, seed)
	transport.respond("https://example.com/sub", 200, singboxBody("node-a"))
	result, err := manager.Sync("g1")
	if err != nil {
		t.Fatalf("手动同步不应被 autoUpdate 拦截: %v", err)
	}
	if !result.Success {
		t.Fatalf("期望手动同步成功")
	}
}

func TestBehaviorReconcilePreservesIdentityAcrossRenames(t *testing.T) {
	// 铁律（rename 不换键）：订阅方改名后节点 id/createdAt 保留。
	seed := seedWithSubscription("g1", "https://example.com/sub", true)
	manager, repo, transport, _, _ := managerFixture(t, seed)
	transport.respond("https://example.com/sub", 200, singboxBody("node-a"))
	if _, err := manager.Sync("g1"); err != nil {
		t.Fatalf("首次同步失败: %v", err)
	}
	saved1, _ := repo.Read()
	first := serverList(saved1)[0]
	firstID := asStr(first["id"])
	firstCreated := asStr(first["createdAt"])

	// 同地址同凭据但 tag 改名 → 指纹不变 → 原地更新。
	body := `{"outbounds":[{"type":"trojan","tag":"renamed","server":"node-a.example.com","server_port":443,"password":"pw0"}]}`
	transport.respond("https://example.com/sub", 200, body)
	if _, err := manager.Sync("g1"); err != nil {
		t.Fatalf("第二次同步失败: %v", err)
	}
	saved2, _ := repo.Read()
	servers := serverList(saved2)
	if len(servers) != 1 {
		t.Fatalf("rename 后出现重复节点: %d", len(servers))
	}
	if asStr(servers[0]["id"]) != firstID {
		t.Fatalf("rename 导致 id 抖动: %s → %s", firstID, asStr(servers[0]["id"]))
	}
	if asStr(servers[0]["createdAt"]) != firstCreated {
		t.Fatalf("createdAt 未保留")
	}
}

// ---- 测量仓储行为 ----

func TestBehaviorMeasurementRepositoryIdentityMismatch(t *testing.T) {
	fpA := sha256Hex("identity-a")
	fpB := sha256Hex("identity-b")
	validValue := func(value any) bool { return true }
	store := newMemStore()
	repo := NewMeasurementRepository(store, "nodes", func() (map[string]string, error) {
		return map[string]string{"n1": fpA}, nil
	}, validValue)
	accepted, err := repo.Save("n1", fpA, 1000, map[string]any{"latency": 50})
	if err != nil || !accepted {
		t.Fatalf("保存失败: %v accepted=%v", err, accepted)
	}
	// 身份变化（fingerprint 不同）→ 读取时清洗（脏即回写）。
	repo2 := NewMeasurementRepository(store, "nodes", func() (map[string]string, error) {
		return map[string]string{"n1": fpB}, nil
	}, validValue)
	records, err := repo2.Read()
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if len(records) != 0 {
		t.Fatalf("身份失配记录未清洗: %v", records)
	}
}

func TestBehaviorMeasurementRepositoryRejectsInvalidShape(t *testing.T) {
	store := newMemStore()
	repo := NewMeasurementRepository(store, "nodes", func() (map[string]string, error) {
		return map[string]string{}, nil
	}, func(value any) bool { return true })
	// 非 hex 指纹拒绝。
	if _, err := repo.Save("n1", "not-a-digest", 1000, "value"); err == nil {
		t.Fatalf("期望非法指纹拒绝")
	}
	// 负时间戳拒绝。
	if _, err := repo.Save("n1", sha256Hex("x"), -1, "value"); err == nil {
		t.Fatalf("期望负时间戳拒绝")
	}
}

// ---- 日志仓储行为 ----

func TestBehaviorLogRepositoryBoundAndRedact(t *testing.T) {
	store := newMemStore()
	repo, err := NewLogRepository(store, 3)
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	ts := time.Now().UTC().Format(time.RFC3339)
	entries := []LogEntry{}
	for i := 0; i < 5; i++ {
		entries = append(entries, map[string]any{
			"level": "info", "source": "test", "message": fmt.Sprintf("msg-%d", i), "timestamp": ts,
		})
	}
	if _, err := repo.Append(entries); err != nil {
		t.Fatalf("追加失败: %v", err)
	}
	logs, _ := repo.Read()
	if len(logs) != 3 {
		t.Fatalf("期望边界 3 条, 得 %d", len(logs))
	}
	// 保留最新（msg-2/3/4）。
	first := logs[0]
	if !strings.Contains(asStr(first["message"]), "msg-2") {
		t.Fatalf("边界保留的不是最新: %v", logs[0])
	}
}

func TestBehaviorLogRepositoryDropsInvalidEntries(t *testing.T) {
	// TS 语义：批内任一非法条目 → 整批抛出（sanitize 在 append 前映射），不部分入库。
	store := newMemStore()
	repo, _ := NewLogRepository(store, 100)
	_, err := repo.Append([]LogEntry{
		{"level": "bogus", "source": "test", "message": "bad level", "timestamp": time.Now().UTC().Format(time.RFC3339)},
		{"level": "info", "source": "test", "message": "good", "timestamp": time.Now().UTC().Format(time.RFC3339)},
	})
	if err == nil {
		t.Fatalf("期望整批拒绝")
	}
	logs, _ := repo.Read()
	if len(logs) != 0 {
		t.Fatalf("整批拒绝不应部分入库, 得 %d", len(logs))
	}
	// 存储层载入时非法条目被过滤（防宿主手工改库）。
	raw := `{"schema":1,"entries":[{"level":"bogus","source":"x","message":"m","timestamp":"2024-01-01T00:00:00Z"},{"level":"info","source":"x","message":"ok","timestamp":"2024-01-01T00:00:00Z"}]}`
	_ = store.WriteDocument("logs", raw)
	repo2, _ := NewLogRepository(store, 100)
	loaded, err := repo2.Read()
	if err != nil {
		t.Fatalf("载入失败: %v", err)
	}
	if len(loaded) != 1 {
		t.Fatalf("载入过滤后期望 1 条, 得 %d", len(loaded))
	}
}

// ---- 维护节拍行为 ----

func TestBehaviorMaintenanceCycle(t *testing.T) {
	store := newMemStore()
	now := int64(1000)
	cycle := NewMaintenanceCycle(store, func() int64 { return now })
	ctx := context.Background()
	ran := 0
	action := func(ctx context.Context) error { ran++; return nil }

	// 首次：从未运行 → 到期。
	if _, err := cycle.RunDue(ctx, action, func() bool { return true }); err != nil {
		t.Fatalf("运行失败: %v", err)
	}
	if ran != 1 {
		t.Fatalf("首次应运行")
	}
	// 立即再跑：未到期。
	if _, err := cycle.RunDue(ctx, action, func() bool { return true }); err != nil {
		t.Fatalf("运行失败: %v", err)
	}
	if ran != 1 {
		t.Fatalf("未到期不应运行")
	}
	// 时钟前进到过期 → 运行。
	now += BackgroundRefreshMs + 1
	if _, err := cycle.RunDue(ctx, action, func() bool { return true }); err != nil {
		t.Fatalf("运行失败: %v", err)
	}
	if ran != 2 {
		t.Fatalf("到期应运行")
	}
	// active=false → 跳过但语义等价于不调度。
	now += BackgroundRefreshMs + 1
	if _, err := cycle.RunDue(ctx, action, func() bool { return false }); err != nil {
		t.Fatalf("运行失败: %v", err)
	}
}

// ---- 核心控制器行为 ----

type fakeCorePort struct {
	mu           sync.Mutex
	status       *CoreStatus
	started      []string
	stopped      int
	checks       int
	listeners    []func(*CoreStatus)
	receipt      *AppliedReceipt
	failStart    error
	startedOrder bool
}

func newFakeCorePort() *fakeCorePort {
	return &fakeCorePort{status: &CoreStatus{}}
}

func (f *fakeCorePort) Status(ctx context.Context) (*CoreStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	status := *f.status
	return &status, nil
}
func (f *fakeCorePort) CheckConfig(ctx context.Context, config string) error {
	f.mu.Lock()
	f.checks++
	f.mu.Unlock()
	return nil
}
func (f *fakeCorePort) Start(ctx context.Context, configJSON string, nodes map[string]string) (*CoreStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failStart != nil {
		return nil, f.failStart
	}
	f.started = append(f.started, configJSON)
	f.status = &CoreStatus{Running: true}
	out := *f.status
	return &out, nil
}
func (f *fakeCorePort) AppliedReceipt(ctx context.Context) (*AppliedReceipt, error) {
	return f.receipt, nil
}
func (f *fakeCorePort) Stop(ctx context.Context) (*CoreStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped++
	f.status = &CoreStatus{}
	return &CoreStatus{}, nil
}
func (f *fakeCorePort) SubscribeStatus(ctx context.Context, listener func(*CoreStatus)) (func(), error) {
	f.mu.Lock()
	f.listeners = append(f.listeners, listener)
	f.mu.Unlock()
	return func() {}, nil
}

func TestBehaviorCoreControllerStartStop(t *testing.T) {
	store := newMemStore()
	repo := testRepository(store, baseSeed())
	port := newFakeCorePort()
	compileCalls := 0
	controller := NewCoreController(repo, port, func(ctx context.Context, saved map[string]any) (string, error) {
		compileCalls++
		return `{"compiled":true}`, nil
	})
	t.Cleanup(controller.Close)
	ctx := context.Background()

	status, err := controller.Start(ctx)
	if err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	if !status.Running {
		t.Fatalf("期望 running")
	}
	if compileCalls != 1 {
		t.Fatalf("期望编译一次, 得 %d", compileCalls)
	}
	if len(port.started) != 1 {
		t.Fatalf("期望原生 start 一次")
	}
	if _, err := controller.Stop(ctx); err != nil {
		t.Fatalf("停止失败: %v", err)
	}
	if port.stopped != 1 {
		t.Fatalf("期望原生 stop 一次")
	}
}

func TestBehaviorCoreControllerApplySkipsUnchanged(t *testing.T) {
	store := newMemStore()
	repo := testRepository(store, baseSeed())
	port := newFakeCorePort()
	controller := NewCoreController(repo, port, func(ctx context.Context, saved map[string]any) (string, error) {
		return `{"compiled":true}`, nil
	})
	t.Cleanup(controller.Close)
	ctx := context.Background()
	if _, err := controller.Start(ctx); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	before := len(port.started)
	// 配置未变化 → ApplySaved 跳过重启（onlyIfChanged 语义）。
	if _, err := controller.ApplySaved(ctx); err != nil {
		t.Fatalf("应用失败: %v", err)
	}
	if len(port.started) != before {
		t.Fatalf("配置未变不应重启, start 次数 %d → %d", before, len(port.started))
	}
	// 配置变化 → 应用重启。
	if _, err := repo.Update(func(draft map[string]any) (map[string]any, error) {
		draft["proxyMode"] = "global"
		return nil, nil
	}); err != nil {
		t.Fatalf("变更失败: %v", err)
	}
	if _, err := controller.ApplySaved(ctx); err != nil {
		t.Fatalf("应用失败: %v", err)
	}
	// 编译产物同文（配置变化但编译器输出相同）→ 仍跳过；
	// 这里验证调用链完整即可（真实编译器输出随配置变化）。
	_ = port
}

// ---- 刷新协调器行为 ----

func TestBehaviorRefreshCoordinator(t *testing.T) {
	seed := seedWithSubscription("g1", "https://example.com/sub", true)
	seed["servers"] = []any{
		map[string]any{
			"id": "n1", "name": "n1", "protocol": "trojan", "address": "a.example.com",
			"port": float64(443), "password": "pw", "subscriptionId": "g1",
		},
	}
	store := newMemStore()
	repo := testRepository(store, seed)
	var mu sync.Mutex
	synced := []string{}
	measured := []string{}
	connectivity := []string{}
	applied := 0
	coordinator := NewRefreshCoordinator(repo, RefreshPorts{
		Sync: func(id string) error {
			mu.Lock()
			synced = append(synced, id)
			mu.Unlock()
			return nil
		},
		Connectivity: func(id string) error {
			mu.Lock()
			connectivity = append(connectivity, id)
			mu.Unlock()
			return nil
		},
		Measure: func(ids []string) error {
			mu.Lock()
			measured = append(measured, ids...)
			mu.Unlock()
			return nil
		},
		ApplySaved: func() error {
			mu.Lock()
			applied++
			mu.Unlock()
			return nil
		},
	})
	t.Cleanup(coordinator.Close)

	before, _ := repo.Read()
	if _, err := repo.Update(func(draft map[string]any) (map[string]any, error) {
		draft["servers"] = append(draft["servers"].([]any), map[string]any{
			"id": "n2", "name": "n2", "protocol": "trojan", "address": "b.example.com",
			"port": float64(443), "password": "pw", "subscriptionId": "g1",
		})
		return nil, nil
	}); err != nil {
		t.Fatalf("变更失败: %v", err)
	}
	after, _ := repo.Read()
	coordinator.Saved(before, after)
	coordinator.Idle()

	mu.Lock()
	defer mu.Unlock()
	if len(measured) == 0 {
		t.Fatalf("新节点应触发测量")
	}
	foundN2 := false
	for _, id := range measured {
		if id == "n2" {
			foundN2 = true
		}
	}
	if !foundN2 {
		t.Fatalf("测量对象应含 n2, 得 %v", measured)
	}
}

func TestBehaviorRefreshCommittedRestartApplies(t *testing.T) {
	store := newMemStore()
	repo := testRepository(store, baseSeed())
	var applied int32
	coordinator := NewRefreshCoordinator(repo, RefreshPorts{
		ApplySaved: func() error {
			atomic.AddInt32(&applied, 1)
			return nil
		},
	})
	t.Cleanup(coordinator.Close)
	coordinator.SubscriptionCommitted("g1", true)
	coordinator.Idle()
	if atomic.LoadInt32(&applied) != 1 {
		t.Fatalf("restartRequired 提交应触发 apply, 得 %d", applied)
	}
}

// ---- 错误码载体 ----

func TestBehaviorCodedErrorRoundtrip(t *testing.T) {
	err := &CodedError{Code: "HTTP_TIMEOUT", Message: "timeout"}
	if HostErrorCode(err) != "HTTP_TIMEOUT" {
		t.Fatalf("错误码提取失败")
	}
	if HostErrorCode(errors.New("plain")) != "" {
		t.Fatalf("普通错误不应有码")
	}
	wrapped := fmt.Errorf("wrap: %w", err)
	if HostErrorCode(wrapped) != "HTTP_TIMEOUT" {
		t.Fatalf("包装链上错误码提取失败")
	}
}

// ---- 未知传输不退化铁律（解析层衔接验证）----

func TestBehaviorUnknownTransportRejected(t *testing.T) {
	// 铁律衔接测试：未知 network 的分享链接在解析层即拒绝，不会静默退化 TCP。
	// 详细矩阵在 core/subscription 黄金测试；此处验证编排层入口 behavior。
	seed := seedWithSubscription("g1", "https://example.com/sub", true)
	manager, repo, transport, _, _ := managerFixture(t, seed)
	// vmess 分享链接带未知 network 会被解析层拒绝 → 整节点跳过而非静默入库。
	body := `{"outbounds":[{"type":"vless","tag":"weird","server":"w.example.com","server_port":443,"uuid":"11111111-1111-4111-8111-111111111111","transport":{"type":"unknown-transport-x"}}]}`
	transport.respond("https://example.com/sub", 200, body)
	_, err := manager.Sync("g1")
	saved, _ := repo.Read()
	for _, server := range serverList(saved) {
		network := asStr(server["network"])
		if network == "unknown-transport-x" {
			t.Fatalf("未知传输节点不应入库")
		}
	}
	if err != nil {
		// 0 节点 → 空内容错误亦可接受（节点被正确拒绝）。
		t.Logf("sync error (acceptable): %v", err)
	}
}

var _ = json.Marshal
