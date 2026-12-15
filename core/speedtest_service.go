package core

// speedtest_service.go — SpeedTestService 编排层移植：
// 覆盖感知并发编排（testAllServers coalescing）/ 分流（doTestAllServers）/ 兜底测量语义
// （measureWithFallback）/ 并发上限工作池（runWithLimit）。
//
// 网络执行经 Transport 接口注入——语义铁律与 TS 同源：经代理完成真实请求（CONNECT 隧道 +
// 两次 GET warm RTT），TCP 端口连通不能冒充代理可用，TLS 校验绝不关闭。
//
// 并发模型：TS 单线程事件循环的检查点语义在 Go 以 mutex 保护共享态 + 同序检查点复刻；
// 单槽（K=1）时序与 TS 严格一致，多槽并发交错本就非确定（两侧皆然）。

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
)

// SpeedTestMeasureTimeoutMs：单节点测速总超时（覆盖冷建连+两次 GET）。
const SpeedTestMeasureTimeoutMs = 8000

// SpeedTestDNSProbeTimeoutMs：endpoint 失败后的结构化 DNS 探测超时。
const SpeedTestDNSProbeTimeoutMs = 1500

// TunnelMeasure：measureViaTunnel 产出。OK=false 即 TS latency=null（真实失败/超时，Reason 带因）。
type TunnelMeasure struct {
	OK      bool
	Latency int
	Reason  string
}

// Transport：网络执行接缝。实现必须经 proxyPort 的 HTTP 代理 CONNECT 隧道发真实请求
// （https 目标在隧道上做**校验证书**的 TLS 握手），同一条隧道两次 GET、只计第二次 warm RTT。
type Transport interface {
	MeasureViaTunnel(ctx context.Context, proxyPort int, timeout time.Duration, target SpeedTestTarget, requiredStatus int) TunnelMeasure
}

// DNSProber：可选接缝——endpoint 失败诊断的穿隧道 DNS A 查询（dns-exit 诊断路径）。
type DNSProber interface {
	QueryDNSAOverTCP(ctx context.Context, proxyPort int, hostname string, timeout time.Duration) ([]string, error)
}

// ExitDetector：可选接缝——出口区域伴测（regionDetection 开启才调用）。
type ExitDetector interface {
	DetectExit(ctx context.Context, proxyPort int) *NodeRegionObservation
}

// NodeRegionObservation：出口/网关区域观测。
type NodeRegionObservation struct {
	Reason      string `json:"reason,omitempty"`
	IP          string `json:"ip"`
	CountryCode string `json:"countryCode,omitempty"`
	MeasuredAt  int64  `json:"measuredAt"`
	Provider    string `json:"provider"`
}

// MainCoreProbe：§15 主核测速探测池句柄（call-time 取值，与 TS interface 逐成员对应）。
type MainCoreProbe interface {
	Available() bool
	IsRunning() bool
	PoolPorts() []int
	SelectSlot(ctx context.Context, k int, tag string) error
	TagOf(id string) string
	HasTag(id string) bool
	TsNodeReady(id string) bool
	IsDirty(server ServerConfig) bool
}

// SpeedTestNode：待测节点——类型化视图 + 原始 JSON（measurementFingerprint 保真源）。
type SpeedTestNode struct {
	Config ServerConfig
	Raw    map[string]any
}

// NodeFromRaw：原始 JSON 对象构造节点（fingerprint 保真路径）。
func NodeFromRaw(raw map[string]any) SpeedTestNode {
	cfg := serverConfigFromRaw(raw)
	return SpeedTestNode{Config: cfg, Raw: raw}
}

// NodeFromConfig：类型化构造（Go 原生路径）——Raw 由 marshal 推导（缺失/零值语义见 types.go 注释）。
func NodeFromConfig(cfg ServerConfig) SpeedTestNode {
	return SpeedTestNode{Config: cfg, Raw: serverConfigToRaw(cfg)}
}

func (n SpeedTestNode) fingerprint(target *string) string {
	if n.Raw != nil {
		return MeasurementFingerprint(n.Raw, target)
	}
	return MeasurementFingerprint(serverConfigToRaw(n.Config), target)
}

// SpeedTestOutcome：completed=入参全部有结果（含真实 -1）；interrupted=有节点缺席（绝不写假 -1）。
type SpeedTestOutcome string

const (
	SpeedTestOutcomeCompleted   SpeedTestOutcome = "completed"
	SpeedTestOutcomeInterrupted SpeedTestOutcome = "interrupted"
)

// SpeedTestSkipped：起测即知「本核不可测」的波前缺席节点。
type SpeedTestSkipped struct {
	NotInPool  []string `json:"notInPool"`
	TsNotReady []string `json:"tsNotReady"`
}

// SpeedTestResultEntry：有序结果条目（TS Map 插入序语义）。Latency=nil 即 TS null（真实失败）。
type SpeedTestResultEntry struct {
	ID      string
	Latency *int
}

// SpeedTestRunResult：doTestAllServers 收口。
type SpeedTestRunResult struct {
	Results []SpeedTestResultEntry
	Outcome SpeedTestOutcome
	Skipped SpeedTestSkipped
}

func (r SpeedTestRunResult) latencyOf(id string) (*int, bool) {
	for _, e := range r.Results {
		if e.ID == id {
			return e.Latency, true
		}
	}
	return nil, false
}

// orderedResults：TS Map<string, number|null> 保序等价物。TS 单线程无需锁；Go worker 真并发须互斥。
type orderedResults struct {
	mu      sync.Mutex
	entries []SpeedTestResultEntry
	index   map[string]int
}

func newOrderedResults() *orderedResults {
	return &orderedResults{index: map[string]int{}}
}

func (o *orderedResults) set(id string, latency *int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if i, ok := o.index[id]; ok {
		o.entries[i].Latency = latency
		return
	}
	o.index[id] = len(o.entries)
	o.entries = append(o.entries, SpeedTestResultEntry{ID: id, Latency: latency})
}

func (o *orderedResults) has(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, ok := o.index[id]
	return ok
}

func (o *orderedResults) get(id string) (*int, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if i, ok := o.index[id]; ok {
		return o.entries[i].Latency, true
	}
	return nil, false
}

// snapshot：完成后导出（调用方须保证无并发写入——run 收口后）。
func (o *orderedResults) snapshot() []SpeedTestResultEntry {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]SpeedTestResultEntry, len(o.entries))
	copy(out, o.entries)
	return out
}

// SpeedTestFailureDiagnostic：失败诊断条目。
type SpeedTestFailureDiagnostic struct {
	ServerID   string `json:"serverId"`
	ServerName string `json:"serverName,omitempty"`
	Tag        string `json:"tag,omitempty"`
	Reason     string `json:"reason"`
}

// SpeedTestLogger：宿主日志接缝。
type SpeedTestLogger interface {
	AddLog(level, message, source string)
	LogLevel() string
}

type nopSpeedTestLogger struct{}

func (nopSpeedTestLogger) AddLog(_, _, _ string) {}
func (nopSpeedTestLogger) LogLevel() string      { return "info" }

// SpeedTestService：测速编排器。接缝注入：
//   - Transport（必）：经代理测单节点 warm RTT；
//   - BuildOutbound（可）：完整出站构造器（TS ProxyManager.buildSpeedTestOutbound），
//     nil → legacy hysteria2/tuic 构造器（其余协议不可测）；
//   - MainCoreProbe 取值器（可）：主核池就绪 → 主核路径，否则临时核；
//   - CoreGeneration 取值器（可，缺省恒 0 = 永不超代，回归安全）；
//   - TempCoreHost（临时核路径必）：进程生命周期接缝。
type SpeedTestService struct {
	Transport         Transport
	Logger            SpeedTestLogger
	BuildOutbound     func(server ServerConfig, tag string) (map[string]any, error)
	GetMainCoreProbe  func() MainCoreProbe
	GetCoreGeneration func() int
	TempCore          TempCoreHost
	ExitDetect        ExitDetector                                        // nil = 区域检测关闭（TS regionDetection=false）
	DNSProbe          DNSProber                                           // nil = 无 endpoint DNS 诊断
	DialDiagnostic    func(coreOutput string, server ServerConfig) string // nil = 无 enrich

	// executor 接缝（黄金回放替换 doTestAllServers 全体；生产恒为 nil → 真实实现）。
	executor func(ctx context.Context, nodes []SpeedTestNode, onResult func(string, *int), onProgress func(int, int, int), testURL *string) SpeedTestRunResult

	mu                   sync.Mutex
	currentTest          *runHandle
	currentTestIDs       map[string]string
	measuredTargets      map[int]measuredTarget
	nodeMeasurements     map[string]*nodeMeasurement
	measurementListeners []func(id string, value nodeMeasurement)
	lastDiagnostics      *SpeedTestDiagnosticSnapshot
}

type measuredTarget struct {
	Target    string
	Reason    string
	HasReason bool
}

type nodeMeasurement struct {
	Target    string
	Reason    string
	HasTarget bool
	HasReason bool
	Exit      *NodeRegionObservation
}

// SpeedTestDiagnosticSnapshot：测速诊断快照。
type SpeedTestDiagnosticSnapshot struct {
	Target           SpeedTestTarget
	Total            int
	Usable           int
	Failures         []SpeedTestFailureDiagnostic
	ResolvedIPProbes []SpeedTestResolvedIPDiagnostic
}

// SpeedTestResolvedIPDiagnostic：endpoint 目标解析诊断。
type SpeedTestResolvedIPDiagnostic struct {
	ServerID     string   `json:"serverId"`
	ServerName   string   `json:"serverName,omitempty"`
	Tag          string   `json:"tag,omitempty"`
	TargetHost   string   `json:"targetHost"`
	ResolverPath string   `json:"resolverPath"`
	ResolvedIPs  []string `json:"resolvedIps"`
	Error        string   `json:"error,omitempty"`
}

func NewSpeedTestService(transport Transport, logger SpeedTestLogger) *SpeedTestService {
	if logger == nil {
		logger = nopSpeedTestLogger{}
	}
	return &SpeedTestService{
		Transport:        transport,
		Logger:           logger,
		measuredTargets:  map[int]measuredTarget{},
		nodeMeasurements: map[string]*nodeMeasurement{},
	}
}

// RunFuture：TS Promise 等价物——TestAllServers 同步完成编排决策后立即返回，Wait 收口。
type RunFuture struct {
	done   chan struct{}
	result SpeedTestRunResult
}

func (f *RunFuture) Wait() SpeedTestRunResult {
	<-f.done
	return f.result
}

type runHandle struct {
	future *RunFuture
}

func (s *SpeedTestService) coreGeneration() int {
	if s.GetCoreGeneration == nil {
		return 0
	}
	return s.GetCoreGeneration()
}

func (s *SpeedTestService) IsTesting() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentTest != nil
}

// OnNodeMeasurement：订阅节点测量发布（exit/target/reason）。
func (s *SpeedTestService) OnNodeMeasurement(listener func(string, nodeMeasurement)) func() {
	s.mu.Lock()
	s.measurementListeners = append(s.measurementListeners, listener)
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for i, l := range s.measurementListeners {
			if &l == &listener {
				s.measurementListeners = append(s.measurementListeners[:i], s.measurementListeners[i+1:]...)
				return
			}
		}
	}
}

func (s *SpeedTestService) publishMeasurement(id string) {
	s.mu.Lock()
	value := s.nodeMeasurements[id]
	listeners := append([]func(string, nodeMeasurement){}, s.measurementListeners...)
	s.mu.Unlock()
	if value == nil {
		return
	}
	for _, l := range listeners {
		func() {
			defer func() { _ = recover() }()
			l(id, *value)
		}()
	}
}

// TestAllServers：覆盖感知并发编排（§16.1/§16.2 同源语义）：
//   - 永久不可测节点（isSpeedTestable 恒真 caps 过滤）在入队前剔除；
//   - 在飞测速覆盖本次请求（id+fingerprint 全等）→ 复用同一次，零重跑；
//   - 未覆盖 → 串行链在在飞测速之后（永不并发双临时核，各自用自身集合完整测到）。
func (s *SpeedTestService) TestAllServers(
	ctx context.Context,
	nodes []SpeedTestNode,
	onResult func(string, *int),
	onProgress func(int, int, int),
	testURL *string,
) *RunFuture {
	testable := make([]SpeedTestNode, 0, len(nodes))
	for _, n := range nodes {
		if IsSpeedTestable(n.Config, true) {
			testable = append(testable, n)
		}
	}
	future := &RunFuture{done: make(chan struct{})}
	if len(testable) == 0 {
		future.result = SpeedTestRunResult{
			Results: nil,
			Outcome: SpeedTestOutcomeCompleted,
			Skipped: SpeedTestSkipped{NotInPool: []string{}, TsNotReady: []string{}},
		}
		close(future.done)
		return future
	}
	requestIDs := make(map[string]string, len(testable))
	for _, n := range testable {
		requestIDs[n.Config.ID] = n.fingerprint(testURL)
	}

	s.mu.Lock()
	inFlight := s.currentTest
	covered := false
	if inFlight != nil && s.currentTestIDs != nil {
		covered = true
		for id, fp := range requestIDs {
			if cur, ok := s.currentTestIDs[id]; !ok || cur != fp {
				covered = false
				break
			}
		}
	}
	if covered {
		// 覆盖态：复用同一次测速——返回同一 future（TS 同一 Promise 引用语义）。
		f := inFlight.future
		s.mu.Unlock()
		return f
	}
	handle := &runHandle{future: future}
	s.currentTest = handle
	s.currentTestIDs = requestIDs
	s.mu.Unlock()

	go func() {
		if inFlight != nil {
			inFlight.future.Wait() // 串行链：永不并发双临时核
		}
		var result SpeedTestRunResult
		if s.executor != nil {
			result = s.executor(ctx, testable, onResult, onProgress, testURL)
		} else {
			result = s.doTestAllServers(ctx, testable, onResult, onProgress, testURL)
		}
		s.mu.Lock()
		if s.currentTest == handle {
			s.currentTest = nil
			s.currentTestIDs = nil
		}
		s.mu.Unlock()
		future.result = result
		close(future.done)
	}()
	return future
}

// runCtx：一次测速运行的可变上下文（outcome/skipped 就地填充，goroutine 间 mutex 保护）。
type runCtx struct {
	mu      sync.Mutex
	outcome SpeedTestOutcome
	skipped SpeedTestSkipped
}

func newRunCtx() *runCtx {
	return &runCtx{
		outcome: SpeedTestOutcomeCompleted,
		skipped: SpeedTestSkipped{NotInPool: []string{}, TsNotReady: []string{}},
	}
}

func (r *runCtx) interrupt() {
	r.mu.Lock()
	r.outcome = SpeedTestOutcomeInterrupted
	r.mu.Unlock()
}

func (r *runCtx) skipNotInPool(id string) {
	r.mu.Lock()
	r.skipped.NotInPool = append(r.skipped.NotInPool, id)
	r.mu.Unlock()
}

func (r *runCtx) skipTsNotReady(id string) {
	r.mu.Lock()
	r.skipped.TsNotReady = append(r.skipped.TsNotReady, id)
	r.mu.Unlock()
}

func (r *runCtx) snapshot() (SpeedTestOutcome, SpeedTestSkipped) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.outcome, SpeedTestSkipped{
		NotInPool:  append([]string{}, r.skipped.NotInPool...),
		TsNotReady: append([]string{}, r.skipped.TsNotReady...),
	}
}

// doTestAllServers：分流——主核池可用走主核，否则临时核（buildOutboundFn 注入时先做 TS 漂移剔除）。
func (s *SpeedTestService) doTestAllServers(
	ctx context.Context,
	nodes []SpeedTestNode,
	onResult func(string, *int),
	onProgress func(int, int, int),
	testURL *string,
) SpeedTestRunResult {
	for _, n := range nodes {
		s.mu.Lock()
		delete(s.nodeMeasurements, n.Config.ID)
		s.mu.Unlock()
	}
	gen0 := s.coreGeneration()
	rc := newRunCtx()

	var probe MainCoreProbe
	if s.GetMainCoreProbe != nil {
		probe = s.GetMainCoreProbe()
	}
	if probe != nil && probe.Available() && probe.IsRunning() {
		s.Logger.AddLog("info", "开始测速: "+itoa(len(nodes))+" 个节点（经主核探测池，"+itoa(len(probe.PoolPorts()))+" 槽）", "SpeedTest")
		results := s.testServersViaMainCore(ctx, probe, nodes, gen0, rc, onResult, onProgress, testURL)
		ok := 0
		for _, e := range results.entries {
			if e.Latency != nil {
				ok++
			}
		}
		outcome, skipped := rc.snapshot()
		if outcome == SpeedTestOutcomeInterrupted {
			s.Logger.AddLog("info", "测速中断：已测 "+itoa(ok)+"/"+itoa(len(nodes))+"（核生命周期跃迁，未测节点保留原值）", "SpeedTest")
		} else {
			s.Logger.AddLog("info", "测速完成：成功 "+itoa(ok)+"/"+itoa(len(nodes)), "SpeedTest")
		}
		return SpeedTestRunResult{Results: results.entries, Outcome: outcome, Skipped: skipped}
	}

	if s.BuildOutbound != nil {
		// §16.1 漂移防护：TS-exit 仅主核路径可测；落临时核路径按其口径剔入 tsNotReady。
		tempServers := make([]SpeedTestNode, 0, len(nodes))
		inTemp := map[string]bool{}
		for _, n := range nodes {
			if IsSpeedTestable(n.Config, false) {
				tempServers = append(tempServers, n)
				inTemp[n.Config.ID] = true
			}
		}
		for _, n := range nodes {
			if !inTemp[n.Config.ID] {
				rc.skipTsNotReady(n.Config.ID)
			}
		}
		s.Logger.AddLog("info", "开始测速: "+itoa(len(tempServers))+" 个节点（经代理 urltest）", "SpeedTest")
		results := s.testServersViaProxy(ctx, tempServers, gen0, rc, onResult, onProgress, testURL)
		ok := 0
		for _, e := range results.entries {
			if e.Latency != nil {
				ok++
			}
		}
		outcome, skipped := rc.snapshot()
		if outcome == SpeedTestOutcomeInterrupted {
			s.Logger.AddLog("info", "测速中断：已测 "+itoa(ok)+"/"+itoa(len(tempServers)), "SpeedTest")
		} else {
			s.Logger.AddLog("info", "测速完成：成功 "+itoa(ok)+"/"+itoa(len(tempServers)), "SpeedTest")
		}
		return SpeedTestRunResult{Results: results.entries, Outcome: outcome, Skipped: skipped}
	}

	results := s.testServersViaProxy(ctx, nodes, gen0, rc, onResult, onProgress, testURL)
	outcome, skipped := rc.snapshot()
	return SpeedTestRunResult{Results: results.entries, Outcome: outcome, Skipped: skipped}
}

// measureWithFallback：默认目标失败时以独立 HTTPS 源兜底——仅默认 gstatic 目标生效
// （自定义 testUrl 的语义是「测到该服务的延迟」，兜底会测出与它无关的延迟）。
// 每个检测目标拥有独立超时；主目标超时不耗尽备用预算。
func (s *SpeedTestService) measureWithFallback(
	ctx context.Context,
	proxyPort int,
	timeout time.Duration,
	target SpeedTestTarget,
	isCurrent func() bool,
) TunnelMeasure {
	if isCurrent == nil {
		isCurrent = func() bool { return true }
	}
	s.mu.Lock()
	delete(s.measuredTargets, proxyPort)
	s.mu.Unlock()
	first := s.Transport.MeasureViaTunnel(ctx, proxyPort, timeout, target, 0)
	s.setMeasuredTarget(proxyPort, measuredTarget{Target: describeTarget(target), Reason: first.Reason, HasReason: first.Reason != ""})
	if first.OK || !isCurrent() ||
		!target.HTTPS || target.Port != 443 ||
		target.Host != "www.gstatic.com" || target.Path != "/generate_204" {
		return first
	}
	fallback := s.Transport.MeasureViaTunnel(ctx, proxyPort, timeout, ResolveSpeedTestTarget(FallbackSpeedTestURL), 0)
	s.setMeasuredTarget(proxyPort, measuredTarget{Target: FallbackSpeedTestURL, Reason: fallback.Reason, HasReason: fallback.Reason != ""})
	if fallback.OK {
		return fallback
	}
	firstReason := first.Reason
	if firstReason == "" {
		firstReason = "failed"
	}
	fallbackReason := fallback.Reason
	if fallbackReason == "" {
		fallbackReason = "failed"
	}
	reason := firstReason + "; fallback:" + fallbackReason
	s.setMeasuredTarget(proxyPort, measuredTarget{Target: FallbackSpeedTestURL, Reason: reason, HasReason: true})
	return TunnelMeasure{OK: false, Reason: reason}
}

func (s *SpeedTestService) setMeasuredTarget(port int, mt measuredTarget) {
	s.mu.Lock()
	s.measuredTargets[port] = mt
	s.mu.Unlock()
}

func (s *SpeedTestService) measuredTargetOf(port int) measuredTarget {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.measuredTargets[port]
}

func (s *SpeedTestService) setNodeMeasurement(id string, mt measuredTarget, exit *NodeRegionObservation) {
	s.mu.Lock()
	s.nodeMeasurements[id] = &nodeMeasurement{
		Target: mt.Target, HasTarget: mt.Target != "",
		Reason: mt.Reason, HasReason: mt.HasReason,
		Exit: exit,
	}
	s.mu.Unlock()
}

// GetNodeMeasurement：节点测量（target/reason/exit）。
func (s *SpeedTestService) GetNodeMeasurement(id string) (nodeMeasurement, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.nodeMeasurements[id]
	if !ok {
		return nodeMeasurement{}, false
	}
	return *m, true
}

// runWithLimit：固定大小 worker 池——完成即补位；任一 worker 出错即停发新项、收完在飞后重抛。
func runWithLimit(ctx context.Context, count int, limit int, fn func(ctx context.Context, i int, workerIndex int) error) error {
	if count == 0 {
		return nil
	}
	workers := limit
	if count < limit {
		workers = count
	}
	var mu sync.Mutex
	idx := workers // 首轮预分配之后续从共享计数器领取
	failed := false
	var firstErr error
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(workerIndex int) {
			defer wg.Done()
			// TS 语义：worker 首轮按创建序同步领取 item k（async 函数体首 await 前同步执行），
			// 其后完成即补位。预分配复刻首轮确定性——否则 fast-fail 会让后启动 worker 空手退出。
			next := workerIndex
			for {
				first := next >= 0
				if !first {
					mu.Lock()
					if failed || idx >= count {
						mu.Unlock()
						return
					}
					next = idx
					idx++
					mu.Unlock()
				}
				i := next
				next = -1
				if err := fn(ctx, i, workerIndex); err != nil {
					mu.Lock()
					if !failed {
						failed = true
						firstErr = err
					}
					mu.Unlock()
					return
				}
			}
		}(w)
	}
	wg.Wait()
	return firstErr
}

// failTracker：失败原因计数 + 诊断条目 + 末尾分布日志（reason×n 按计数降序，稳定序）。
type failTracker struct {
	mu       sync.Mutex
	reasons  map[string]int
	order    []string
	failures []SpeedTestFailureDiagnostic
}

func newFailTracker() *failTracker {
	return &failTracker{reasons: map[string]int{}}
}

func (f *failTracker) noteNodeFail(reason string, server ServerConfig, tag string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.reasons[reason]; !ok {
		f.order = append(f.order, reason)
	}
	f.reasons[reason]++
	entry := SpeedTestFailureDiagnostic{ServerID: server.ID, ServerName: server.Name, Tag: tag, Reason: reason}
	f.failures = append(f.failures, entry)
}

func (f *failTracker) distribution() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.order) == 0 {
		return ""
	}
	type kv struct {
		reason string
		n      int
	}
	pairs := make([]kv, 0, len(f.order))
	for _, r := range f.order {
		pairs = append(pairs, kv{r, f.reasons[r]})
	}
	// TS Array.prototype.sort 稳定：计数相等保持插入序。
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].n > pairs[j].n })
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = p.reason + "×" + itoa(p.n)
	}
	return strings.Join(parts, "，")
}

func (f *failTracker) snapshotFailures() []SpeedTestFailureDiagnostic {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SpeedTestFailureDiagnostic{}, f.failures...)
}

func (f *failTracker) updateFailureReason(serverID, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.failures {
		if f.failures[i].ServerID == serverID {
			f.failures[i].Reason = reason
			return
		}
	}
}
