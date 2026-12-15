package core

// speedtest_tempcore.go — SpeedTestService.testServersViaProxy 移植（临时核路径编排）。
// 语义契约：poc/golden-speedtest/temp-core.json。
//
// 进程生命周期经 TempCoreHost 注入（生产实现=os/exec sing-box，见 speedtest_host.go）。
// 关键语义（与 TS 同源）：
//   - 出站构造不可用（nil）→ unusable；构造异常 → outbound-invalid；两者即时报 null，不进临时核。
//   - isolate 二分隔离：一颗坏节点不拖垮整批（check 失败的批次递归对半，单节点批 → outbound-invalid）。
//   - 临时核未就绪 → 整批 core-not-ready；超代（gen 跃迁）→ 不写假 -1、finally 仍杀核。
//   - 异常路径：非超代 → 未测节点记 exception(-1)；超代 → interrupted、缺席。

import (
	"context"
	"sync"
	"time"
)

// TempCoreHost：临时 sing-box 进程生命周期接缝（生产实现见 host 文件）。
type TempCoreHost interface {
	// FindFreePorts：同时绑定再释放 count 个回环端口（TS findFreePorts 语义）。
	FindFreePorts(count int) ([]int, error)
	// CheckProbeConfig：`sing-box check`；ok=false=配置被拒；err=校验不可用（中断整批）。
	CheckProbeConfig(config map[string]any) (ok bool, err error)
	// StartProbe：写配置并启动临时核进程。
	StartProbe(config map[string]any) (ProbeProcess, error)
	// WaitPortReady：TCP 轮询端口可连（仅就绪信号，**不**作为代理可用证据）。
	WaitPortReady(port int, timeout time.Duration) bool
}

// ProbeProcess：临时核进程句柄。
type ProbeProcess interface {
	// Exited：进程已异常退出（error/exit 事件）。
	Exited() bool
	// Output：收集的 stderr+stdout 合并且 trim（尾部 64K 环形）。
	Output() string
	// Stop：SIGTERM，2s 未退 SIGKILL（stopProbeProcess 语义——不让出 single-flight 槽给残留会话）。
	Stop() error
}

func (s *SpeedTestService) testServersViaProxy(
	ctx context.Context,
	nodes []SpeedTestNode,
	gen0 int,
	rc *runCtx,
	onResult func(string, *int),
	onProgress func(int, int, int),
	testURL *string,
) *orderedResults {
	results := newOrderedResults()
	var progressMu sync.Mutex
	tested := 0
	okCount := 0
	total := len(nodes)
	report := func(id string, latency *int) {
		if onResult != nil {
			onResult(id, latency)
		}
		progressMu.Lock()
		tested++
		if latency != nil {
			okCount++
		}
		t, o, tt := tested, okCount, total
		progressMu.Unlock()
		if onProgress != nil {
			onProgress(t, o, tt)
		}
	}
	tracker := newFailTracker()
	var probesMu sync.Mutex
	var probeWg sync.WaitGroup
	resolvedIPProbes := []SpeedTestResolvedIPDiagnostic{}

	var target SpeedTestTarget
	if testURL != nil {
		target = ResolveSpeedTestTarget(*testURL)
	} else {
		target = ResolveSpeedTestTarget("")
	}

	// 临时核路径的 noteNodeFail 同步写 nodeMeasurements（target 缺省回填端点描述、reason 记录）——
	// 与主核路径不同源（TS 两路径的 noteNodeFail 本就不同构）。
	noteNodeFail := func(reason string, server ServerConfig, tag string) {
		tracker.noteNodeFail(reason, server, tag)
		s.mu.Lock()
		m := s.nodeMeasurements[server.ID]
		if m == nil {
			m = &nodeMeasurement{}
			s.nodeMeasurements[server.ID] = m
		}
		if !m.HasTarget {
			m.Target = describeTarget(target)
			m.HasTarget = true
		}
		m.Reason = reason
		m.HasReason = true
		s.mu.Unlock()
	}

	getOutbound := s.BuildOutbound
	if getOutbound == nil {
		getOutbound = func(server ServerConfig, tag string) (map[string]any, error) {
			return BuildSpeedTestLegacyOutbound(server, tag), nil
		}
	}

	type usableEntry struct {
		node     SpeedTestNode
		tag      string
		outbound map[string]any
	}
	usable := []usableEntry{}

	defer func() {
		// finally：诊断快照 + 失败分布（normal/not-ready/catch 路径都经此）。
		probesMu.Lock()
		probesCopy := append([]SpeedTestResolvedIPDiagnostic{}, resolvedIPProbes...)
		probesMu.Unlock()
		s.mu.Lock()
		s.lastDiagnostics = &SpeedTestDiagnosticSnapshot{
			Target:           target,
			Total:            total,
			Usable:           len(usable),
			Failures:         tracker.snapshotFailures(),
			ResolvedIPProbes: probesCopy,
		}
		s.mu.Unlock()
		if dist := tracker.distribution(); dist != "" {
			s.Logger.AddLog("info", "测速失败原因分布："+dist, "SpeedTest")
		}
	}()

	if s.coreGeneration() != gen0 {
		rc.interrupt()
		return results
	}
	// 构造各节点出站；不可用/异常 → 直接 null，不进临时核（避免预初始化 FATAL 拖垮整批）。
	for _, n := range nodes {
		tag := "out-" + n.Config.ID
		ob, err := getOutbound(n.Config, tag)
		if err != nil {
			results.set(n.Config.ID, nil)
			noteNodeFail("outbound-invalid", n.Config, tag)
			report(n.Config.ID, nil)
			continue
		}
		if ob != nil {
			usable = append(usable, usableEntry{node: n, tag: tag, outbound: ob})
		} else {
			results.set(n.Config.ID, nil)
			noteNodeFail("unusable", n.Config, tag)
			report(n.Config.ID, nil)
		}
	}
	if len(usable) == 0 {
		return results
	}
	if s.TempCore == nil {
		// 无宿主接缝：与「核未就绪」同口径——整批 core-not-ready（绝不伪造可用）。
		for _, u := range usable {
			results.set(u.node.Config.ID, nil)
			noteNodeFail("core-not-ready", u.node.Config, u.tag)
			report(u.node.Config.ID, nil)
		}
		return results
	}

	ports, err := s.TempCore.FindFreePorts(len(usable))
	if err != nil {
		s.Logger.AddLog("error", "测速异常: "+err.Error(), "SpeedTest")
		for _, u := range usable {
			results.set(u.node.Config.ID, nil)
			noteNodeFail("exception", u.node.Config, u.tag)
			report(u.node.Config.ID, nil)
		}
		return results
	}
	serverPortMap := map[string]int{}
	for i, u := range usable {
		serverPortMap[u.node.Config.ID] = ports[i]
	}
	makeConfig := func(batch []usableEntry) map[string]any {
		su := make([]SpeedTestUsable, len(batch))
		for i, u := range batch {
			su[i] = SpeedTestUsable{Server: u.node.Config, Tag: u.tag, Outbound: u.outbound}
		}
		return GenerateProxyTestConfig(su, serverPortMap, s.Logger.LogLevel())
	}

	// 一颗畸形原生节点不得阻止其他订阅被测：check 失败的批次二分隔离。
	var isolate func(batch []usableEntry) ([]usableEntry, error)
	isolate = func(batch []usableEntry) ([]usableEntry, error) {
		if s.coreGeneration() != gen0 {
			return []usableEntry{}, nil
		}
		ok, err := s.TempCore.CheckProbeConfig(makeConfig(batch))
		if err != nil {
			return nil, err
		}
		if ok {
			return batch, nil
		}
		if len(batch) == 1 {
			node := batch[0]
			results.set(node.node.Config.ID, nil)
			noteNodeFail("outbound-invalid", node.node.Config, node.tag)
			report(node.node.Config.ID, nil)
			return []usableEntry{}, nil
		}
		middle := len(batch) / 2
		left, err := isolate(batch[:middle])
		if err != nil {
			return nil, err
		}
		right, err := isolate(batch[middle:])
		if err != nil {
			return nil, err
		}
		return append(left, right...), nil
	}
	valid, isoErr := isolate(usable)
	if isoErr != nil {
		s.Logger.AddLog("error", "测速异常: "+isoErr.Error(), "SpeedTest")
		if s.coreGeneration() != gen0 {
			rc.interrupt()
		} else {
			for _, u := range usable {
				if !results.has(u.node.Config.ID) {
					results.set(u.node.Config.ID, nil)
					noteNodeFail("exception", u.node.Config, u.tag)
					report(u.node.Config.ID, nil)
				}
			}
		}
		return results
	}
	if s.coreGeneration() != gen0 {
		rc.interrupt()
		return results
	}
	usable = valid
	if len(usable) == 0 {
		return results
	}
	config := makeConfig(usable)
	proc, err := s.TempCore.StartProbe(config)
	if err != nil {
		s.Logger.AddLog("error", "测速异常: "+err.Error(), "SpeedTest")
		for _, u := range usable {
			results.set(u.node.Config.ID, nil)
			noteNodeFail("exception", u.node.Config, u.tag)
			report(u.node.Config.ID, nil)
		}
		return results
	}
	defer func() {
		// dial 诊断富化（接缝可选）：coreOutput 非空且节点失败时把 node-dial 码并入 reason。
		if s.DialDiagnostic != nil {
			coreOutput := proc.Output()
			for _, u := range usable {
				if lat, ok := results.get(u.node.Config.ID); ok && lat != nil {
					continue
				}
				code := s.DialDiagnostic(coreOutput, u.node.Config)
				if code == "" {
					continue
				}
				s.mu.Lock()
				m := s.nodeMeasurements[u.node.Config.ID]
				if m != nil {
					base := m.Reason
					if base == "" {
						base = "unknown"
					}
					m.Reason = "node-dial:" + code + "; " + base
					m.HasReason = true
					tracker.updateFailureReason(u.node.Config.ID, m.Reason)
				}
				s.mu.Unlock()
			}
		}
		_ = proc.Stop()
	}()

	ready := s.TempCore.WaitPortReady(serverPortMap[usable[0].node.Config.ID], 10*time.Second)
	if s.coreGeneration() != gen0 {
		rc.interrupt()
		return results
	}
	if !ready || proc.Exited() {
		s.Logger.AddLog("warn", "sing-box 测速进程未就绪", "SpeedTest")
		for _, u := range usable {
			results.set(u.node.Config.ID, nil)
			noteNodeFail("core-not-ready", u.node.Config, u.tag)
			report(u.node.Config.ID, nil)
		}
		return results
	}

	// 测速：每节点经各自 HTTP 代理一条 CONNECT 隧道两次 GET、只计第二次（warm RTT）。
	runErr := runWithLimit(ctx, len(usable), SpeedTestConcurrency, func(ctx context.Context, i int, _ int) error {
		u := usable[i]
		if s.coreGeneration() != gen0 {
			rc.interrupt()
			return nil
		}
		port := serverPortMap[u.node.Config.ID]
		measure := s.measureWithFallback(ctx, port, time.Duration(SpeedTestMeasureTimeoutMs)*time.Millisecond, target, func() bool {
			return s.coreGeneration() == gen0
		})
		if s.coreGeneration() != gen0 {
			rc.interrupt()
			return nil
		}
		mt := s.measuredTargetOf(port)
		s.setNodeMeasurement(u.node.Config.ID, mt, nil)
		var latency *int
		if measure.OK {
			latency = new(measure.Latency)
		}
		results.set(u.node.Config.ID, latency)
		if latency != nil {
			report(u.node.Config.ID, latency)
		}
		var exit *NodeRegionObservation
		if latency != nil && s.ExitDetect != nil {
			exit = s.ExitDetect.DetectExit(ctx, port)
		}
		if s.ExitDetect != nil && s.coreGeneration() != gen0 {
			rc.interrupt()
			return nil
		}
		s.setNodeMeasurement(u.node.Config.ID, mt, exit)
		s.publishMeasurement(u.node.Config.ID)
		if latency == nil {
			reason := measure.Reason
			if reason == "" {
				reason = "unknown"
			}
			noteNodeFail(reason, u.node.Config, u.tag)
			report(u.node.Config.ID, nil)
			// TS 语义：诊断并发收集（不占槽），runWithLimit 收口后统一汇合。
			if isEndpointProtocol(outboundTypeOf(u.outbound)) && s.DNSProbe != nil {
				probeWg.Add(1)
				go func() {
					defer probeWg.Done()
					probeResult := s.probeEndpointTargetResolvedIPs(ctx, port, u.node.Config, u.tag, target.Host)
					probesMu.Lock()
					resolvedIPProbes = append(resolvedIPProbes, probeResult)
					probesMu.Unlock()
				}()
			}
			return nil
		}
		return nil
	})
	probeWg.Wait()
	if runErr != nil {
		s.Logger.AddLog("error", "测速异常: "+runErr.Error(), "SpeedTest")
		if s.coreGeneration() != gen0 {
			rc.interrupt()
		} else {
			for _, u := range usable {
				if !results.has(u.node.Config.ID) {
					results.set(u.node.Config.ID, nil)
					noteNodeFail("exception", u.node.Config, u.tag)
					report(u.node.Config.ID, nil)
				}
			}
		}
	}
	return results
}

func outboundTypeOf(outbound map[string]any) string {
	t, _ := outbound["type"].(string)
	return t
}
