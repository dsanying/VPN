package core

// speedtest_maincore.go — SpeedTestService.testServersViaMainCore 移植（§15 主核探测池编排）。
// 语义契约：poc/golden-speedtest/orchestration.json。
//
// 关键语义（与 TS 同源）：
//   - 波前 gate：非池成员（not-in-pool）/ dirty（已编辑未生效）/ TS 未就绪 → 缺席（绝不写假 -1），
//     notInPool/tsNotReady 入 skipped；缺席≠中断（outcome 恒 completed）。
//   - 超代（§15.11）：gen 跃迁**或** !probe.IsRunning()（覆盖自发崩溃）→ 停发新波、丢在飞结果、
//     未测节点缺席、outcome=interrupted；gen 不变且核运行时的 measure null 是真实失败，照常记。
//   - K 槽绑定：worker k 恒用 poolPorts[k]，同槽测完（含诊断）再 selectOutbound 重定向。

import (
	"context"
	"sync"
	"time"
)

func (s *SpeedTestService) testServersViaMainCore(
	ctx context.Context,
	probe MainCoreProbe,
	nodes []SpeedTestNode,
	gen0 int,
	rc *runCtx,
	onResult func(string, *int),
	onProgress func(int, int, int),
	testURL *string,
) *orderedResults {
	results := newOrderedResults()
	poolPorts := probe.PoolPorts()
	K := len(poolPorts)
	if K > SpeedTestConcurrency {
		K = SpeedTestConcurrency
	}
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
	resolvedIPProbes := []SpeedTestResolvedIPDiagnostic{}

	// 波前预筛「本核不可测」→ 缺席（不 select/measure/report、绝不写假 -1）。
	poolTestable := make([]SpeedTestNode, 0, len(nodes))
	for _, n := range nodes {
		if !probe.HasTag(n.Config.ID) {
			rc.skipNotInPool(n.Config.ID)
			tracker.noteNodeFail("not-in-pool", n.Config, "")
			continue
		}
		if probe.IsDirty(n.Config) {
			tracker.noteNodeFail("dirty-pending", n.Config, "")
			continue
		}
		if lowerASCII(n.Config.Protocol) == "tailscale" && !probe.TsNodeReady(n.Config.ID) {
			rc.skipTsNotReady(n.Config.ID)
			tracker.noteNodeFail("ts-not-ready", n.Config, probe.TagOf(n.Config.ID))
			continue
		}
		poolTestable = append(poolTestable, n)
	}
	progressMu.Lock()
	total = len(poolTestable) // 进度分母=实际测量节点数（缺席节点已剔）
	progressMu.Unlock()

	var target SpeedTestTarget
	if testURL != nil {
		target = ResolveSpeedTestTarget(*testURL)
	} else {
		target = ResolveSpeedTestTarget("")
	}

	// §15.11 F1：超代 = gen 跃迁 或 核已不在运行（覆盖自发崩溃）。
	superseded := func() bool {
		return s.coreGeneration() != gen0 || !probe.IsRunning()
	}

	runErr := runWithLimit(ctx, len(poolTestable), K, func(ctx context.Context, i int, k int) error {
		node := poolTestable[i]
		if superseded() {
			rc.interrupt()
			return nil
		}
		tag := probe.TagOf(node.Config.ID)
		selected := false
		if err := probe.SelectSlot(ctx, k, tag); err == nil {
			selected = true
		}
		// 核生命周期检查后再决定是否是真实选择失败。
		if superseded() {
			rc.interrupt()
			return nil
		}
		if !selected {
			results.set(node.Config.ID, nil)
			tracker.noteNodeFail("select-failed", node.Config, tag)
			report(node.Config.ID, nil)
			return nil
		}
		port := poolPorts[k]
		measure := s.measureWithFallback(ctx, port, time.Duration(SpeedTestMeasureTimeoutMs)*time.Millisecond, target, func() bool {
			return !superseded()
		})
		if superseded() {
			rc.interrupt()
			return nil
		}
		mt := s.measuredTargetOf(port)
		s.setNodeMeasurement(node.Config.ID, mt, nil)
		var latency *int
		if measure.OK {
			latency = new(measure.Latency)
		}
		results.set(node.Config.ID, latency)
		if latency != nil {
			report(node.Config.ID, latency)
		}
		var exit *NodeRegionObservation
		if latency != nil && s.ExitDetect != nil {
			exit = s.ExitDetect.DetectExit(ctx, port)
		}
		// TS 同源怪异点：此检查用 getCoreGeneration() 而非 superseded()（不含 isRunning）。
		if s.ExitDetect != nil && s.coreGeneration() != gen0 {
			rc.interrupt()
			return nil
		}
		s.setNodeMeasurement(node.Config.ID, mt, exit)
		s.publishMeasurement(node.Config.ID)
		if latency == nil {
			reason := measure.Reason
			if reason == "" {
				reason = "unknown"
			}
			tracker.noteNodeFail(reason, node.Config, tag)
			report(node.Config.ID, nil)
			// 诊断仍占用本槽；不能在 DNS 请求完成前把同一端口改指另一个节点。
			if isEndpointProtocol(node.Config.Protocol) && s.DNSProbe != nil {
				probeResult := s.probeEndpointTargetResolvedIPs(ctx, port, node.Config, tag, target.Host)
				probesMu.Lock()
				resolvedIPProbes = append(resolvedIPProbes, probeResult)
				probesMu.Unlock()
			}
			return nil
		}
		return nil
	})
	if runErr != nil {
		s.Logger.AddLog("error", "主核测速异常: "+runErr.Error(), "SpeedTest")
	}
	// §15.11：仅非超代时把未测节点记 exception(-1)；超代下标 interrupted、绝不写假 -1。
	if runErr != nil {
		if !superseded() {
			for _, n := range poolTestable {
				if !results.has(n.Config.ID) {
					results.set(n.Config.ID, nil)
					tracker.noteNodeFail("exception", n.Config, probe.TagOf(n.Config.ID))
					report(n.Config.ID, nil)
				}
			}
		} else {
			rc.interrupt()
		}
	}
	probesMu.Lock()
	probesCopy := append([]SpeedTestResolvedIPDiagnostic{}, resolvedIPProbes...)
	probesMu.Unlock()
	s.mu.Lock()
	s.lastDiagnostics = &SpeedTestDiagnosticSnapshot{
		Target:           target,
		Total:            total,
		Usable:           len(poolTestable),
		Failures:         tracker.snapshotFailures(),
		ResolvedIPProbes: probesCopy,
	}
	s.mu.Unlock()
	if dist := tracker.distribution(); dist != "" {
		s.Logger.AddLog("info", "测速失败原因分布："+dist, "SpeedTest")
	}
	return results
}

// probeEndpointTargetResolvedIPs：endpoint 失败后的穿隧道 DNS 解析诊断。
func (s *SpeedTestService) probeEndpointTargetResolvedIPs(
	ctx context.Context,
	proxyPort int,
	server ServerConfig,
	tag string,
	targetHost string,
) SpeedTestResolvedIPDiagnostic {
	resolverPath := "dns-exit-" + server.ID + " tcp/53 probe"
	out := SpeedTestResolvedIPDiagnostic{
		ServerID: server.ID, ServerName: server.Name, Tag: tag,
		TargetHost: targetHost, ResolverPath: resolverPath,
	}
	if isIPLiteral(targetHost) {
		out.ResolvedIPs = []string{targetHost}
		return out
	}
	ips, err := s.DNSProbe.QueryDNSAOverTCP(ctx, proxyPort, targetHost, time.Duration(SpeedTestDNSProbeTimeoutMs)*time.Millisecond)
	if err != nil {
		out.ResolvedIPs = []string{}
		out.Error = err.Error()
		return out
	}
	out.ResolvedIPs = ips
	if len(ips) == 0 {
		out.Error = "no-a-record"
	}
	return out
}
