package core

// speedtest_behavior_test.go — 注入 fake transport 的执行路径行为测试：
// 超时预算 / 错误传播 / 槽位绑定与补位顺序——黄金语料无法覆盖的并发语义面。
// （对齐 TS speed-test-main-core/concurrency 的行为断言，Go 真并发复刻。）

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

type behaviorProbe struct {
	poolPorts []int
	mu        sync.Mutex
	selected  map[int]string
	inFlight  map[int]bool // 槽位在飞（measure 登记/注销）——select 撞在飞即冲突
	events    []string
}

func newBehaviorProbe(ports ...int) *behaviorProbe {
	return &behaviorProbe{
		poolPorts: ports,
		selected:  map[int]string{},
		inFlight:  map[int]bool{},
	}
}

func (p *behaviorProbe) Available() bool  { return true }
func (p *behaviorProbe) IsRunning() bool  { return true }
func (p *behaviorProbe) PoolPorts() []int { return p.poolPorts }
func (p *behaviorProbe) SelectSlot(_ context.Context, k int, tag string) error {
	p.mu.Lock()
	if p.inFlight[k] {
		p.events = append(p.events, "SLOT-CONFLICT-"+tag)
	}
	p.selected[k] = tag
	p.events = append(p.events, "sel-"+itoa(k)+"-"+tag)
	p.mu.Unlock()
	return nil
}
func (p *behaviorProbe) TagOf(id string) string     { return "tag-" + id }
func (p *behaviorProbe) HasTag(id string) bool      { return true }
func (p *behaviorProbe) TsNodeReady(id string) bool { return true }
func (p *behaviorProbe) IsDirty(ServerConfig) bool  { return false }

func behaviorNodes(ids ...string) []SpeedTestNode {
	nodes := make([]SpeedTestNode, len(ids))
	for i, id := range ids {
		nodes[i] = NodeFromConfig(ServerConfig{
			ID: id, Name: strings.ToUpper(id), Protocol: "vless", Address: id + ".ex.com", Port: 443, UUID: new("u"),
		})
	}
	return nodes
}

// 慢节点只占本槽：另一槽继续测后续节点且槽位不串（同槽测完才重定向）。
func TestMainCoreSlowNodeOnlyOccupiesOwnSlot(t *testing.T) {
	probe := newBehaviorProbe(100, 101)
	releaseSlow := make(chan struct{})
	svc := NewSpeedTestService(nil, nil)
	svc.GetMainCoreProbe = func() MainCoreProbe { return probe }

	transport := &measureFuncTransport{fn: func(port int) TunnelMeasure {
		probe.mu.Lock()
		k := port - 100
		tag := probe.selected[k]
		if probe.inFlight[k] {
			t.Errorf("port %d 测量启动时槽位已在飞", port)
		}
		probe.inFlight[k] = true
		probe.mu.Unlock()
		defer func() {
			probe.mu.Lock()
			delete(probe.inFlight, k)
			probe.mu.Unlock()
		}()
		if tag == "tag-s1" {
			<-releaseSlow // s1 慢占 slot0
		}
		probe.mu.Lock()
		// 测量期间槽位绑定必须仍指向本节点（不串）。
		current := probe.selected[k]
		probe.mu.Unlock()
		if current != tag {
			t.Errorf("槽位串味：port %d 测量期绑定 %q（开始 %q）", port, current, tag)
		}
		return TunnelMeasure{OK: true, Latency: port}
	}}
	svc.Transport = transport

	finished := []string{}
	var finMu sync.Mutex
	s4done := make(chan struct{})
	go func() {
		result := svc.TestAllServers(context.Background(), behaviorNodes("s1", "s2", "s3", "s4"),
			func(id string, latency *int) {
				finMu.Lock()
				finished = append(finished, id)
				finMu.Unlock()
				if id == "s4" {
					close(s4done)
				}
			}, nil, nil).Wait()
		// s1 在 release 前 completion——wait 整体收口断言
		if result.Results[0].Latency == nil {
			t.Error("s1 应有结果")
		}
	}()
	// s2/s3/s4 经 slot1 全部完成，不等 s1
	select {
	case <-s4done:
	case <-time.After(3 * time.Second):
		t.Fatal("s4 未在 s1 慢占期间完成——补位失效")
	}
	finMu.Lock()
	for _, id := range []string{"s2", "s3", "s4"} {
		found := false
		for _, f := range finished {
			if f == id {
				found = true
			}
		}
		if !found {
			t.Errorf("%s 未完成于 s1 释放前", id)
		}
	}
	finMu.Unlock()
	close(releaseSlow)
	time.Sleep(100 * time.Millisecond)
	probe.mu.Lock()
	for _, ev := range probe.events {
		if strings.HasPrefix(ev, "SLOT-CONFLICT") {
			t.Errorf("槽位冲突: %s", ev)
		}
	}
	probe.mu.Unlock()
}

// 16 槽全部参与测量；80 个双目标超时任务全部完成；并发上限 16。
func TestMainCoreAllSlotsParticipate(t *testing.T) {
	ports := make([]int, 16)
	for i := range 16 {
		ports[i] = 100 + i
	}
	probe := newBehaviorProbe(ports...)
	svc := NewSpeedTestService(nil, nil)
	svc.GetMainCoreProbe = func() MainCoreProbe { return probe }

	var mu sync.Mutex
	active := map[int]bool{}
	maxActive := 0
	measureCount := 0
	usedPorts := map[int]bool{}
	transport := &measureFuncTransport{fn: func(port int) TunnelMeasure {
		mu.Lock()
		active[port] = true
		usedPorts[port] = true
		measureCount++
		if len(active) > maxActive {
			maxActive = len(active)
		}
		mu.Unlock()
		time.Sleep(5 * time.Millisecond) // 模拟 measure 耗时（双目标预算内）
		mu.Lock()
		delete(active, port)
		mu.Unlock()
		return TunnelMeasure{OK: false, Reason: "timeout"}
	}}
	svc.Transport = transport

	ids := make([]string, 80)
	for i := range 80 {
		ids[i] = "s" + itoa(i)
	}
	result := svc.TestAllServers(context.Background(), behaviorNodes(ids...), nil, nil, nil).Wait()
	if len(result.Results) != 80 {
		t.Fatalf("结果数 %d != 80", len(result.Results))
	}
	for _, e := range result.Results {
		if e.Latency != nil {
			t.Errorf("%s 应为真实超时 nil，实际 %d", e.ID, *e.Latency)
		}
	}
	// 双目标兜底：每节点主目标 + 兜底 = 2 次 measure
	if measureCount != 160 {
		t.Errorf("measureCount %d != 160（双目标兜底）", measureCount)
	}
	if len(usedPorts) != 16 {
		t.Errorf("参与槽数 %d != 16", len(usedPorts))
	}
	if maxActive > 16 {
		t.Errorf("并发 %d 超上限 16", maxActive)
	}
	if maxActive < 2 {
		t.Errorf("未并发（maxActive=%d）", maxActive)
	}
}

// 兜底语义：主目标失败 → 备用目标用**独立全额超时**再测一次（主目标超时不耗尽备用预算）；
// 自定义 testUrl 语义是「测到该服务的延迟」→ 绝不兜底。
func TestFallbackTimeoutBudgetIndependent(t *testing.T) {
	type call struct {
		host    string
		timeout time.Duration
	}
	var mu sync.Mutex
	calls := []call{}
	transport := &recordingTransport{fn: func(port int, timeout time.Duration, target SpeedTestTarget) TunnelMeasure {
		mu.Lock()
		calls = append(calls, call{target.Host, timeout})
		mu.Unlock()
		return TunnelMeasure{OK: false, Reason: "timeout"}
	}}
	svc := NewSpeedTestService(transport, nil)
	target := ResolveSpeedTestTarget("")
	svc.measureWithFallback(context.Background(), 5555, 8*time.Second, target, nil)
	mu.Lock()
	if len(calls) != 2 {
		t.Fatalf("默认目标失败应有兜底第二次调用，实际 %d", len(calls))
	}
	for i, c := range calls {
		if c.timeout != 8*time.Second {
			t.Errorf("调用 %d 超时预算 %v != 8s（主目标超时不应耗尽备用预算）", i, c.timeout)
		}
	}
	if calls[0].host != "www.gstatic.com" || calls[1].host != "cp.cloudflare.com" {
		t.Errorf("兜底目标错误: %v", calls)
	}
	mu.Unlock()

	// 自定义目标：绝不兜底
	mu.Lock()
	calls = nil
	mu.Unlock()
	custom := ResolveSpeedTestTarget("https://example.com/generate_204")
	svc.measureWithFallback(context.Background(), 5556, 8*time.Second, custom, nil)
	mu.Lock()
	if len(calls) != 1 {
		t.Errorf("自定义目标不应兜底，实际调用 %d 次", len(calls))
	}
	mu.Unlock()
}

type recordingTransport struct {
	fn func(port int, timeout time.Duration, target SpeedTestTarget) TunnelMeasure
}

func (f *recordingTransport) MeasureViaTunnel(_ context.Context, port int, timeout time.Duration, target SpeedTestTarget, _ int) TunnelMeasure {
	return f.fn(port, timeout, target)
}

// 错误传播：失败原因进 results(null)/failures 诊断/失败分布日志（reason×n 按计数降序）。
func TestFailureReasonPropagationAndDistribution(t *testing.T) {
	probe := newBehaviorProbe(100)
	svc := NewSpeedTestService(nil, nil)
	svc.GetMainCoreProbe = func() MainCoreProbe { return probe }
	reasons := map[string]string{"s1": "timeout", "s2": "http-403", "s3": "timeout"}
	transport := &measureFuncTransport{fn: func(port int) TunnelMeasure {
		probe.mu.Lock()
		tag := probe.selected[port-100]
		probe.mu.Unlock()
		id := strings.TrimPrefix(tag, "tag-")
		return TunnelMeasure{OK: false, Reason: reasons[id]}
	}}
	svc.Transport = transport
	logger := &captureLogger{}
	svc.Logger = logger
	result := svc.TestAllServers(context.Background(), behaviorNodes("s1", "s2", "s3"), nil, nil, nil).Wait()
	for _, e := range result.Results {
		if e.Latency != nil {
			t.Errorf("%s 应为 null", e.ID)
		}
	}
	diag := svc.lastDiagnostics
	if diag == nil {
		t.Fatal("缺诊断快照")
	}
	gotReasons := map[string]string{}
	for _, f := range diag.Failures {
		gotReasons[f.ServerID] = f.Reason
	}
	for id, want := range reasons {
		// timeout 主目标失败会触发兜底，合并原因形如 'timeout; fallback:timeout'
		if !strings.HasPrefix(gotReasons[id], want) {
			t.Errorf("%s 失败原因 %q 前缀不符 %q", id, gotReasons[id], want)
		}
	}
	// 分布日志：timeout×2 在前（计数降序），http 类合并形态
	found := ""
	for _, line := range logger.lines {
		if strings.Contains(line, "测速失败原因分布") {
			found = line
		}
	}
	if found == "" {
		t.Fatal("缺失败分布日志")
	}
	timeoutIdx := strings.Index(found, "timeout; fallback:timeout×2")
	httpIdx := strings.Index(found, "http-403; fallback:http-403×1")
	if timeoutIdx < 0 || httpIdx < 0 || timeoutIdx > httpIdx {
		t.Errorf("分布日志排序错误: %q", found)
	}
}

type captureLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *captureLogger) AddLog(level, message, source string) {
	l.mu.Lock()
	l.lines = append(l.lines, message)
	l.mu.Unlock()
}
func (l *captureLogger) LogLevel() string { return "info" }

// runWithLimit：worker 出错停发新项、收完在飞、错误重抛。
func TestRunWithLimitErrorPropagation(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	visited := []int{}
	var mu sync.Mutex
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithLimit(context.Background(), 3, 2, func(_ context.Context, i int, _ int) error {
			mu.Lock()
			visited = append(visited, i)
			mu.Unlock()
			if i == 0 {
				return errString("worker failed")
			}
			close(started)
			<-release
			return nil
		})
	}()
	<-started
	// item0 失败已发生、item1 在飞——不得提前收口（同槽还有在飞请求不能重用）。
	select {
	case err := <-errCh:
		t.Fatalf("在飞未收完即返回: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	mu.Lock()
	if len(visited) != 2 {
		t.Errorf("失败前应只启动前两项，实际 %v", visited)
	}
	mu.Unlock()
	close(release)
	if err := <-errCh; err == nil || err.Error() != "worker failed" {
		t.Errorf("期望重抛 worker failed，实际 %v", err)
	}
}

// 真实失败（null）+ gen 不变 → 照常记 null（下游 -1）；与超代缺席分流——诚实性根基。
func TestRealFailureRecordedVsSupersedeAbsent(t *testing.T) {
	probe := newBehaviorProbe(100)
	svc := NewSpeedTestService(nil, nil)
	svc.GetMainCoreProbe = func() MainCoreProbe { return probe }
	svc.GetCoreGeneration = func() int { return 5 } // 恒 5——不超代
	svc.Transport = &measureFuncTransport{fn: func(port int) TunnelMeasure {
		return TunnelMeasure{OK: false, Reason: "timeout"}
	}}
	result := svc.TestAllServers(context.Background(), behaviorNodes("s1"), nil, nil, nil).Wait()
	lat, present := result.latencyOf("s1")
	if !present {
		t.Fatal("s1 应有条目（真实失败记 null，非缺席）")
	}
	if lat != nil {
		t.Errorf("s1 应为 null，实际 %d", *lat)
	}
	if result.Outcome != SpeedTestOutcomeCompleted {
		t.Errorf("outcome 应 completed，实际 %s", result.Outcome)
	}
}
