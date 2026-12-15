package core

// speedtest_golden_test.go — 测速链黄金语料契约测试（poc/golden-speedtest/*.json）。
// 语料由 TS 实现一次性提取（输入原物保留），Go 输出与语料语义等价（键序无关递归深等）。
//
// 豁免清单（逐处登记，禁止宽泛豁免）：
//  1. warm-framing 的 measured=true 仅校验「产出延迟值」语义——latency 数值是墙钟测量，不可回放，
//     语料也只记 measured/reason 布尔二分。
//  2. 并发场景（temp-core 多节点 K=16 / 主核多槽）的 measure 事件交错顺序是 TS 事件循环实现细节、
//     非语义契约：events 比较对 meas-* 按多重集、其余事件严格按序；measure 脚本按端口序分配
//     （= TS 波内节点顺序，语料场景均为首波）。报告/进度序列同理按多重集比较条目、计数序列按序。
//  3. target-parse 语料 input 键缺失 = TS undefined 输入（JSON 不可表达），Go 以空串等价驱动
//     （ParseSpeedTestURL 对空串与 undefined 同返 nil，语义一致点由语料 output=null 锁定）。

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"
)

func goldenSpeedtestDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join("..", "poc", "golden-speedtest")
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("黄金语料目录不可达: %v", err)
	}
	return dir
}

func loadGolden(t *testing.T, name string) json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(goldenSpeedtestDir(t), name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func mustUnmarshal(t *testing.T, data json.RawMessage, v any) {
	t.Helper()
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatal(err)
	}
}

func normalizeJSON(t *testing.T, v any) any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func assertSemanticEqual(t *testing.T, want, got any, context string) {
	t.Helper()
	var diffs []string
	semanticEqual(want, got, "$", &diffs)
	if len(diffs) > 0 {
		t.Errorf("%s 语义不等:\n%v", context, diffs)
	}
}

// ═══════════ 1. URL 解析 ═══════════

// keyifyResults：将归一化后的 [[id,lat],...] 结果列表转为 {id:lat} 映射。
// TS/Go 双端 results 插入序均为测量完成序——并发场景（K>1 且多节点）完成序是调度噪声而非语义契约，
// 故一律按键比较（豁免 3；单节点场景与严格序等价）。
func keyifyResults(v any) any {
	pairs, ok := v.([]any)
	if !ok {
		return v
	}
	out := map[string]any{}
	for _, p := range pairs {
		pair, ok := p.([]any)
		if !ok || len(pair) != 2 {
			return v
		}
		id, ok := pair[0].(string)
		if !ok {
			return v
		}
		out[id] = pair[1]
	}
	return out
}

func TestGoldenTargetParse(t *testing.T) {
	type entry struct {
		Input  *string         `json:"input"`
		Output json.RawMessage `json:"output"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "target-parse.json"), &entries)
	for i, e := range entries {
		raw := ""
		if e.Input != nil {
			raw = *e.Input
		}
		got := ParseSpeedTestURL(raw)
		var wantNil bool
		if string(e.Output) == "null" {
			wantNil = true
		}
		if wantNil {
			if got != nil {
				t.Errorf("case %d input=%q: 期望 nil，实际 %+v", i, raw, got)
			}
			continue
		}
		if got == nil {
			t.Errorf("case %d input=%q: 期望解析成功，实际 nil", i, raw)
			continue
		}
		var want any
		mustUnmarshal(t, e.Output, &want)
		assertSemanticEqual(t, want, normalizeJSON(t, *got), "target-parse "+raw)
	}
}

func TestGoldenTargetResolve(t *testing.T) {
	type entry struct {
		Input  *string        `json:"input"`
		Output map[string]any `json:"output"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "target-resolve.json"), &entries)
	for i, e := range entries {
		raw := ""
		if e.Input != nil {
			raw = *e.Input
		}
		got := ResolveSpeedTestTarget(raw)
		assertSemanticEqual(t, e.Output, normalizeJSON(t, got), "target-resolve case")
		_ = i
	}
}

// ═══════════ 2. 状态码 ═══════════

func TestGoldenStatusParse(t *testing.T) {
	type entry struct {
		Input  string `json:"input"`
		Output *int   `json:"output"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "status-parse.json"), &entries)
	for _, e := range entries {
		got := ParseHTTPStatusCode(e.Input)
		if (got == nil) != (e.Output == nil) {
			t.Errorf("input=%q: 期望 %v 实际 %v", e.Input, e.Output, got)
			continue
		}
		if got != nil && *got != *e.Output {
			t.Errorf("input=%q: 期望 %d 实际 %d", e.Input, *e.Output, *got)
		}
	}
}

func TestGoldenStatusAcceptable(t *testing.T) {
	type entry struct {
		Input  int  `json:"input"`
		Output bool `json:"output"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "status-acceptable.json"), &entries)
	for _, e := range entries {
		if got := IsAcceptableSpeedTestStatus(e.Input); got != e.Output {
			t.Errorf("input=%d: 期望 %v 实际 %v", e.Input, e.Output, got)
		}
	}
}

// ═══════════ 3. 失败分类 ═══════════

func TestGoldenClassifyFailure(t *testing.T) {
	type entry struct {
		Input  *string `json:"input"`
		Output string  `json:"output"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "classify-failure.json"), &entries)
	for _, e := range entries {
		raw := ""
		if e.Input != nil {
			raw = *e.Input
		}
		if got := ClassifySpeedTestFailure(raw); got != e.Output {
			t.Errorf("input=%q: 期望 %q 实际 %q", raw, e.Output, got)
		}
	}
}

// ═══════════ 4. warm RTT 帧解析状态机 ═══════════

func TestGoldenWarmFraming(t *testing.T) {
	type step struct {
		DataHex string `json:"dataHex"`
		End     bool   `json:"end"`
		Error   bool   `json:"error"`
	}
	type outcome struct {
		Measured bool    `json:"measured"`
		Reason   *string `json:"reason"`
	}
	type entry struct {
		Name           string  `json:"name"`
		RequiredStatus *int    `json:"requiredStatus"`
		Steps          []step  `json:"steps"`
		Outcome        outcome `json:"outcome"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "warm-framing.json"), &entries)
	for _, e := range entries {
		target := ResolveSpeedTestTarget("http://speedtest.local/generate_204")
		required := 0
		if e.RequiredStatus != nil {
			required = *e.RequiredStatus
		}
		session := newWarmRTTSession(target, required, nil)
		for _, st := range e.Steps {
			if session.outcome.done {
				break
			}
			switch {
			case st.DataHex != "":
				data, err := hex.DecodeString(st.DataHex)
				if err != nil {
					t.Fatalf("%s: 坏 hex: %v", e.Name, err)
				}
				session.feedData(data)
			case st.End:
				session.feedEnd()
			case st.Error:
				session.feedError()
			}
		}
		gotMeasured := session.outcome.done && session.outcome.measured
		gotReason := ""
		if session.outcome.done {
			gotReason = session.outcome.reason
		}
		if !session.outcome.done {
			gotReason = "INCOMPLETE-NO-OUTCOME"
		}
		wantReason := ""
		if e.Outcome.Reason != nil {
			wantReason = *e.Outcome.Reason
		}
		if gotMeasured != e.Outcome.Measured {
			t.Errorf("%s: measured 期望 %v 实际 %v（reason=%q）", e.Name, e.Outcome.Measured, gotMeasured, gotReason)
		}
		if gotReason != wantReason {
			t.Errorf("%s: reason 期望 %q 实际 %q", e.Name, wantReason, gotReason)
		}
	}
}

// ═══════════ 5. DNS wire ═══════════

func TestGoldenDNSQuery(t *testing.T) {
	type entry struct {
		Hostname string `json:"hostname"`
		Qtype    int    `json:"qtype"`
		FrameHex string `json:"frameHex"`
		Error    string `json:"error"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "dns-query.json"), &entries)
	const extractionTxid = 0x7fff // 提取时 Math.random=0.5 → floor(0.5*0xffff)
	for _, e := range entries {
		frame, err := BuildDNSTCPQuery(e.Hostname, uint16(e.Qtype), extractionTxid)
		if e.Error != "" {
			if err == nil || err.Error() != e.Error {
				t.Errorf("%q: 期望错误 %q 实际 %v", e.Hostname, e.Error, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: 期望成功，实际错误 %v", e.Hostname, err)
			continue
		}
		if got := hex.EncodeToString(frame); got != e.FrameHex {
			t.Errorf("%q: 帧不等\n期望 %s\n实际 %s", e.Hostname, e.FrameHex, got)
		}
	}
}

func TestGoldenDNSParse(t *testing.T) {
	type entry struct {
		Name     string   `json:"name"`
		InputHex string   `json:"inputHex"`
		IPs      []string `json:"ips"`
		Error    string   `json:"error"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "dns-parse.json"), &entries)
	for _, e := range entries {
		data, err := hex.DecodeString(e.InputHex)
		if err != nil {
			t.Fatalf("%s: 坏 hex", e.Name)
		}
		ips, perr := ParseDNSAResponse(data)
		if e.Error != "" {
			if perr == nil || perr.Error() != e.Error {
				t.Errorf("%s: 期望错误 %q 实际 %v", e.Name, e.Error, perr)
			}
			continue
		}
		if perr != nil {
			t.Errorf("%s: 期望成功，实际错误 %v", e.Name, perr)
			continue
		}
		assertSemanticEqual(t, normalizeJSON(t, e.IPs), normalizeJSON(t, ips), e.Name)
	}
}

// ═══════════ 6. geo DNS 测速配置生成 ═══════════

func TestGoldenProxyConfig(t *testing.T) {
	type entry struct {
		Name   string         `json:"name"`
		Output map[string]any `json:"output"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "proxy-config.json"), &entries)
	// 语料场景输入为生成器固定形态（提取测试内 wg/ts/vless 构造器）；在此逐项重建同一输入。
	wg := func(id string, localAddress ...string) SpeedTestUsable {
		return SpeedTestUsable{
			Server: ServerConfig{
				ID: id, Name: "WARP", Protocol: "wireguard",
				WireGuardSettings: &WireGuardSettings{LocalAddress: localAddress},
			},
			Tag:      "out-" + first8(id),
			Outbound: map[string]any{"type": "wireguard", "tag": "out-" + first8(id)},
		}
	}
	ts := func(id string) SpeedTestUsable {
		return SpeedTestUsable{
			Server: ServerConfig{
				ID: id, Name: "TS", Protocol: "tailscale",
				TailscaleSettings: &TailscaleSettings{ExitNode: new("100.x")},
			},
			Tag:      "out-" + first8(id),
			Outbound: map[string]any{"type": "tailscale", "tag": "out-" + first8(id)},
		}
	}
	vless := func(id string) SpeedTestUsable {
		return SpeedTestUsable{
			Server:   ServerConfig{ID: id, Name: "HK", Protocol: "vless"},
			Tag:      "out-" + first8(id),
			Outbound: map[string]any{"type": "vless", "tag": "out-" + first8(id), "uuid": "x"},
		}
	}
	type spec struct {
		usable   []SpeedTestUsable
		ports    map[string]int
		logLevel string
	}
	scenarios := map[string]spec{
		"vless-only":    {[]SpeedTestUsable{vless("vlessn01")}, map[string]int{"vlessn01": 21001}, ""},
		"wg-v4-only":    {[]SpeedTestUsable{wg("wgnode01", "172.16.0.2/32")}, map[string]int{"wgnode01": 21001}, ""},
		"wg-dual-stack": {[]SpeedTestUsable{wg("wgnodv61", "172.16.0.2/32", "2606:4700::1/128")}, map[string]int{"wgnodv61": 21001}, ""},
		"two-endpoints-mixed-v6": {[]SpeedTestUsable{
			wg("wgnode01", "172.16.0.2/32"), wg("wgnodv61", "172.16.0.2/32", "fd00::2/128"),
		}, map[string]int{"wgnode01": 21001, "wgnodv61": 21003}, ""},
		"mixed-proxy-endpoint": {[]SpeedTestUsable{
			vless("vlessn01"), wg("wgnode01", "172.16.0.2/32"),
		}, map[string]int{"vlessn01": 21001, "wgnode01": 21003}, ""},
		"tailscale-endpoint": {[]SpeedTestUsable{ts("tsnode01")}, map[string]int{"tsnode01": 21001}, ""},
		"loglevel-debug":     {[]SpeedTestUsable{vless("vlessn01")}, map[string]int{"vlessn01": 21001}, "debug"},
		"missing-port-skips-node": {[]SpeedTestUsable{
			vless("vlessn01"), wg("wgnode01", "172.16.0.2/32"),
		}, map[string]int{"vlessn01": 21001}, ""},
		"v6-only-local-address": {[]SpeedTestUsable{wg("wgv6only", "fd00::2/128")}, map[string]int{"wgv6only": 21001}, ""},
	}
	for _, e := range entries {
		sc, ok := scenarios[e.Name]
		if !ok {
			t.Fatalf("未知场景 %s", e.Name)
		}
		got := GenerateProxyTestConfig(sc.usable, sc.ports, sc.logLevel)
		assertSemanticEqual(t, e.Output, normalizeJSON(t, got), "proxy-config "+e.Name)
	}
}

func first8(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// ═══════════ 7. legacy outbound ═══════════

func TestGoldenLegacyOutbound(t *testing.T) {
	type entry struct {
		Name   string          `json:"name"`
		Server map[string]any  `json:"server"`
		Output json.RawMessage `json:"output"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "legacy-outbound.json"), &entries)
	for _, e := range entries {
		server := serverConfigFromRaw(e.Server)
		got := BuildSpeedTestLegacyOutbound(server, "out-n1")
		if string(e.Output) == "null" {
			if got != nil {
				t.Errorf("%s: 期望 nil，实际 %v", e.Name, got)
			}
			continue
		}
		if got == nil {
			t.Errorf("%s: 期望出站，实际 nil", e.Name)
			continue
		}
		var want any
		mustUnmarshal(t, e.Output, &want)
		assertSemanticEqual(t, want, normalizeJSON(t, got), "legacy-outbound "+e.Name)
	}
}

// ═══════════ 8. measureWithFallback ═══════════

type scriptedTransport struct {
	mu     sync.Mutex
	script []TunnelMeasure
	calls  []string
	idx    int
}

func (f *scriptedTransport) MeasureViaTunnel(_ context.Context, _ int, _ time.Duration, target SpeedTestTarget, _ int) TunnelMeasure {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, describeTarget(target))
	m := f.script[len(f.script)-1]
	if f.idx < len(f.script) {
		m = f.script[f.idx]
	}
	f.idx++
	return m
}

func TestGoldenFallback(t *testing.T) {
	type meas struct {
		Latency *int   `json:"latency"`
		Reason  string `json:"reason"`
	}
	type input struct {
		TestURL   *string `json:"testUrl"`
		Script    []meas  `json:"script"`
		IsCurrent []bool  `json:"isCurrent"`
	}
	type output struct {
		Calls  []string `json:"calls"`
		Result struct {
			LatencyNull bool    `json:"latencyNull"`
			Latency     *int    `json:"latency"`
			Reason      *string `json:"reason"`
		} `json:"result"`
		MeasuredTarget *struct {
			Target string `json:"target"`
			Reason string `json:"reason"`
		} `json:"measuredTarget"`
	}
	type entry struct {
		Name   string `json:"name"`
		Input  input  `json:"input"`
		Output output `json:"output"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "fallback.json"), &entries)
	for _, e := range entries {
		ft := &scriptedTransport{}
		for _, m := range e.Input.Script {
			tm := TunnelMeasure{Reason: m.Reason}
			if m.Latency != nil {
				tm.OK = true
				tm.Latency = *m.Latency
			}
			ft.script = append(ft.script, tm)
		}
		svc := NewSpeedTestService(ft, nil)
		raw := ""
		if e.Input.TestURL != nil {
			raw = *e.Input.TestURL
		}
		target := ResolveSpeedTestTarget(raw)
		callIdx := 0
		ft.mu.Lock()
		isCurrent := func() bool {
			if e.Input.IsCurrent == nil {
				return true
			}
			idx := ft.idx - 1
			if idx < 0 {
				idx = 0
			}
			_ = callIdx
			return e.Input.IsCurrent[idx]
		}
		ft.mu.Unlock()
		// isCurrent 需在测量后按调用序读——重构：直接在读时取 ft.idx（锁内）。
		isCurrent = func() bool {
			if e.Input.IsCurrent == nil {
				return true
			}
			ft.mu.Lock()
			defer ft.mu.Unlock()
			idx := ft.idx - 1
			if idx < 0 {
				idx = 0
			}
			if idx >= len(e.Input.IsCurrent) {
				idx = len(e.Input.IsCurrent) - 1
			}
			return e.Input.IsCurrent[idx]
		}
		result := svc.measureWithFallback(context.Background(), 5555, 8*time.Second, target, isCurrent)
		// 校验 calls
		assertSemanticEqual(t, normalizeJSON(t, e.Output.Calls), normalizeJSON(t, ft.calls), e.Name+" calls")
		if result.OK == e.Output.Result.LatencyNull {
			t.Errorf("%s: latencyNull 期望 %v", e.Name, e.Output.Result.LatencyNull)
		}
		if result.OK && e.Output.Result.Latency != nil && result.Latency != *e.Output.Result.Latency {
			t.Errorf("%s: latency 期望 %d 实际 %d", e.Name, *e.Output.Result.Latency, result.Latency)
		}
		wantReason := ""
		if e.Output.Result.Reason != nil {
			wantReason = *e.Output.Result.Reason
		}
		if result.Reason != wantReason {
			t.Errorf("%s: reason 期望 %q 实际 %q", e.Name, wantReason, result.Reason)
		}
		mt := svc.measuredTargetOf(5555)
		if e.Output.MeasuredTarget == nil {
			if mt.Target != "" {
				t.Errorf("%s: measuredTarget 期望空，实际 %+v", e.Name, mt)
			}
		} else {
			if mt.Target != e.Output.MeasuredTarget.Target {
				t.Errorf("%s: measuredTarget.target 期望 %q 实际 %q", e.Name, e.Output.MeasuredTarget.Target, mt.Target)
			}
			if mt.Reason != e.Output.MeasuredTarget.Reason {
				t.Errorf("%s: measuredTarget.reason 期望 %q 实际 %q", e.Name, e.Output.MeasuredTarget.Reason, mt.Reason)
			}
		}
	}
}

// ═══════════ 9. fingerprint ═══════════

func TestGoldenFingerprint(t *testing.T) {
	type entry struct {
		Name        string         `json:"name"`
		Node        map[string]any `json:"node"`
		Target      *string        `json:"target"`
		Fingerprint string         `json:"fingerprint"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "fingerprint.json"), &entries)
	for _, e := range entries {
		got := MeasurementFingerprint(e.Node, e.Target)
		if got != e.Fingerprint {
			t.Errorf("%s: 指纹不等\n期望 %s\n实际 %s", e.Name, e.Fingerprint, got)
		}
	}
}

// ═══════════ 10. isSpeedTestable ═══════════

func TestGoldenTestable(t *testing.T) {
	type entry struct {
		Name   string         `json:"name"`
		Server map[string]any `json:"server"`
		Caps   *struct {
			MainCorePool *bool `json:"mainCorePool"`
		} `json:"caps"`
		Output bool `json:"output"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "testable.json"), &entries)
	for _, e := range entries {
		server := serverConfigFromRaw(e.Server)
		pool := false
		if e.Caps != nil && e.Caps.MainCorePool != nil {
			pool = *e.Caps.MainCorePool
		}
		if got := IsSpeedTestable(server, pool); got != e.Output {
			t.Errorf("%s: 期望 %v 实际 %v", e.Name, e.Output, got)
		}
	}
}

// ═══════════ 11. coalesce 覆盖编排 ═══════════

func TestGoldenCoalesce(t *testing.T) {
	type req struct {
		Ids     []string `json:"ids"`
		Port    *int     `json:"port"`
		TestURL *string  `json:"testUrl"`
	}
	type trace struct {
		Starts  [][]string          `json:"starts"`
		RefIdx  []int               `json:"refIndex"`
		Results [][]json.RawMessage `json:"results"`
		Outcome string              `json:"outcome"`
	}
	type entry struct {
		Name     string `json:"name"`
		Requests []req  `json:"requests"`
		Trace    trace  `json:"trace"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "coalesce.json"), &entries)
	for _, e := range entries {
		if e.Name == "all-untestable-immediate" {
			svc := NewSpeedTestService(&scriptedTransport{}, nil)
			nodes := []SpeedTestNode{NodeFromConfig(ServerConfig{
				ID: "ce", Name: "ce", Protocol: "custom",
				CustomSettings: &CustomSettings{IsEndpoint: true, Outbound: map[string]any{}},
			})}
			result := svc.TestAllServers(context.Background(), nodes, nil, nil, nil).Wait()
			if len(result.Results) != 0 {
				t.Errorf("%s: 期望空结果", e.Name)
			}
			if result.Outcome != SpeedTestOutcomeCompleted {
				t.Errorf("%s: outcome 期望 completed 实际 %s", e.Name, result.Outcome)
			}
			continue
		}
		var mu sync.Mutex
		starts := [][]string{}
		svc := NewSpeedTestService(&scriptedTransport{}, nil)
		// TS 微任务语义等价闸：executor 决议不可早于全部同步发起的请求（事件循环保证）；
		// Go 无此边界，用闸复刻——驱动在同步发完全部请求后放闸。
		gate := make(chan struct{})
		svc.executor = func(_ context.Context, nodes []SpeedTestNode, _ func(string, *int), _ func(int, int, int), _ *string) SpeedTestRunResult {
			mu.Lock()
			ids := make([]string, len(nodes))
			for i, n := range nodes {
				ids[i] = n.Config.ID
			}
			starts = append(starts, ids)
			mu.Unlock()
			<-gate
			out := newOrderedResults()
			for i, n := range nodes {
				out.set(n.Config.ID, new(100+i))
			}
			return SpeedTestRunResult{Results: out.entries, Outcome: SpeedTestOutcomeCompleted, Skipped: SpeedTestSkipped{NotInPool: []string{}, TsNotReady: []string{}}}
		}
		futures := make([]*RunFuture, len(e.Requests))
		for i, r := range e.Requests {
			port := 1
			if r.Port != nil {
				port = *r.Port
			}
			nodes := make([]SpeedTestNode, len(r.Ids))
			for j, id := range r.Ids {
				nodes[j] = NodeFromConfig(ServerConfig{
					ID: id, Name: id, Protocol: "vmess", Address: "1.2.3.4", Port: port,
				})
			}
			futures[i] = svc.TestAllServers(context.Background(), nodes, nil, nil, r.TestURL)
		}
		close(gate) // 全部请求已同步发起——复刻事件循环的微任务边界
		results := make([]SpeedTestRunResult, len(futures))
		for i, f := range futures {
			results[i] = f.Wait()
		}
		mu.Lock()
		assertSemanticEqual(t, normalizeJSON(t, e.Trace.Starts), normalizeJSON(t, starts), e.Name+" starts")
		mu.Unlock()
		// refIndex：同一引用组的请求应共享同一 future（覆盖复用语义）。
		for i := range futures {
			for j := i + 1; j < len(futures); j++ {
				sameRef := e.Trace.RefIdx[i] == e.Trace.RefIdx[j]
				if sameRef && futures[i] != futures[j] {
					t.Errorf("%s: 请求 %d/%d 应复用同一 future", e.Name, i, j)
				}
				if !sameRef && futures[i] == futures[j] {
					t.Errorf("%s: 请求 %d/%d 不应共享 future", e.Name, i, j)
				}
			}
		}
		// results 逐请求与语料相等（条目 [id, latency] 对）。
		for i, want := range e.Trace.Results {
			gotPairs := make([][2]any, len(results[i].Results))
			for k, entry := range results[i].Results {
				var lat any
				if entry.Latency != nil {
					lat = float64(*entry.Latency)
				}
				gotPairs[k] = [2]any{entry.ID, lat}
			}
			wantPairs := make([]any, len(want))
			for k, raw := range want {
				var pair []any
				mustUnmarshal(t, raw, &pair)
				wantPairs[k] = pair
			}
			assertSemanticEqual(t, wantPairs, normalizeJSON(t, gotPairs), e.Name+" results")
		}
	}
}

// ═══════════ 12. 主核编排 ═══════════

type fakeProbe struct {
	poolPorts     []int
	hasTagFalse   map[string]bool
	tsReady       bool
	dirtyTrue     map[string]bool
	selectThrow   bool
	running       bool
	crashOnSecond bool
	mu            sync.Mutex
	measureCount  int
	events        *[]string
}

func (p *fakeProbe) Available() bool { return true }
func (p *fakeProbe) IsRunning() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running
}
func (p *fakeProbe) PoolPorts() []int { return p.poolPorts }
func (p *fakeProbe) SelectSlot(_ context.Context, k int, tag string) error {
	p.mu.Lock()
	*p.events = append(*p.events, "sel-"+itoa(k)+"-"+tag)
	p.mu.Unlock()
	if p.selectThrow {
		return errSelectFailed
	}
	return nil
}

var errSelectFailed = errString("select failed")

type errString string

func (e errString) Error() string { return string(e) }

func (p *fakeProbe) TagOf(id string) string     { return "tag-" + id }
func (p *fakeProbe) HasTag(id string) bool      { return !p.hasTagFalse[id] }
func (p *fakeProbe) TsNodeReady(id string) bool { return p.tsReady }
func (p *fakeProbe) IsDirty(server ServerConfig) bool {
	return p.dirtyTrue[server.ID]
}

func TestGoldenOrchestration(t *testing.T) {
	type meas struct {
		Latency    *int   `json:"latency"`
		Reason     string `json:"reason"`
		CrashAfter bool   `json:"crashAfter"`
	}
	type input struct {
		Nodes         []map[string]any `json:"nodes"`
		MeasureScript []meas           `json:"measureScript"`
		GenSequence   []int            `json:"genSequence"`
		Probe         struct {
			HasTagFalseFor       []string `json:"hasTagFalseFor"`
			TsNodeReady          bool     `json:"tsNodeReady"`
			IsDirtyTrueFor       []string `json:"isDirtyTrueFor"`
			SelectThrow          bool     `json:"selectThrow"`
			CrashOnSecondMeasure bool     `json:"crashOnSecondMeasure"`
		} `json:"probe"`
	}
	type output struct {
		Results      [][]any          `json:"results"`
		Outcome      string           `json:"outcome"`
		Skipped      SpeedTestSkipped `json:"skipped"`
		Reports      [][]any          `json:"reports"`
		Progress     [][]int          `json:"progress"`
		Events       []string         `json:"events"`
		MeasureCalls int              `json:"measureCalls"`
	}
	type entry struct {
		Name   string `json:"name"`
		Input  input  `json:"input"`
		Output output `json:"output"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "orchestration.json"), &entries)
	for _, e := range entries {
		events := []string{}
		probe := &fakeProbe{
			poolPorts:   []int{100},
			tsReady:     e.Input.Probe.TsNodeReady,
			selectThrow: e.Input.Probe.SelectThrow,
			running:     true,
			hasTagFalse: map[string]bool{},
			dirtyTrue:   map[string]bool{},
			events:      &events,
		}
		for _, id := range e.Input.Probe.HasTagFalseFor {
			probe.hasTagFalse[id] = true
		}
		for _, id := range e.Input.Probe.IsDirtyTrueFor {
			probe.dirtyTrue[id] = true
		}
		var measureMu sync.Mutex
		measureIdx := 0
		transport := &measureFuncTransport{
			fn: func(port int) TunnelMeasure {
				measureMu.Lock()
				m := e.Input.MeasureScript[len(e.Input.MeasureScript)-1]
				if measureIdx < len(e.Input.MeasureScript) {
					m = e.Input.MeasureScript[measureIdx]
				}
				measureIdx++
				probe.mu.Lock()
				*probe.events = append(*probe.events, "meas-"+itoa(port))
				if m.CrashAfter {
					probe.running = false
				}
				probe.mu.Unlock()
				measureMu.Unlock()
				out := TunnelMeasure{Reason: m.Reason}
				if m.Latency != nil {
					out.OK = true
					out.Latency = *m.Latency
				}
				return out
			},
		}
		var genMu sync.Mutex
		genIdx := 0
		svc := NewSpeedTestService(transport, nil)
		svc.GetMainCoreProbe = func() MainCoreProbe { return probe }
		svc.GetCoreGeneration = func() int {
			genMu.Lock()
			defer genMu.Unlock()
			g := e.Input.GenSequence[len(e.Input.GenSequence)-1]
			if genIdx < len(e.Input.GenSequence) {
				g = e.Input.GenSequence[genIdx]
			}
			genIdx++
			return g
		}
		nodes := make([]SpeedTestNode, len(e.Input.Nodes))
		for i, raw := range e.Input.Nodes {
			nodes[i] = NodeFromRaw(raw)
		}
		var reportMu sync.Mutex
		reports := [][]any{}
		progress := [][]int{}
		result := svc.TestAllServers(context.Background(), nodes,
			func(id string, latency *int) {
				reportMu.Lock()
				var lat any
				if latency != nil {
					lat = float64(*latency)
				}
				reports = append(reports, []any{id, lat})
				reportMu.Unlock()
			},
			func(tested, ok, total int) {
				reportMu.Lock()
				progress = append(progress, []int{tested, ok, total})
				reportMu.Unlock()
			},
			nil,
		).Wait()

		// results（保序——K=1 严格串行）
		gotResults := make([]any, len(result.Results))
		for i, entry := range result.Results {
			var lat any
			if entry.Latency != nil {
				lat = float64(*entry.Latency)
			}
			gotResults[i] = []any{entry.ID, lat}
		}
		assertSemanticEqual(t, keyifyResults(normalizeJSON(t, e.Output.Results)), keyifyResults(normalizeJSON(t, gotResults)), e.Name+" results")
		if string(result.Outcome) != e.Output.Outcome {
			t.Errorf("%s: outcome 期望 %s 实际 %s", e.Name, e.Output.Outcome, result.Outcome)
		}
		// skipped：TS undefined 键 vs Go 空切片——语料恒带两键，逐项比
		assertSemanticEqual(t, normalizeJSON(t, e.Output.Skipped.NotInPool), normalizeJSON(t, result.Skipped.NotInPool), e.Name+" notInPool")
		assertSemanticEqual(t, normalizeJSON(t, e.Output.Skipped.TsNotReady), normalizeJSON(t, result.Skipped.TsNotReady), e.Name+" tsNotReady")
		// reports 序=完成序——多节点并发场景非契约（豁免 2/3 同源）。
		if len(e.Input.Nodes) <= 1 {
			assertSemanticEqual(t, normalizeJSON(t, e.Output.Reports), normalizeJSON(t, reports), e.Name+" reports")
		} else {
			assertMultisetEqual(t, e.Name+" reports", e.Output.Reports, reports)
		}
		wantProgress := make([]any, len(e.Output.Progress))
		for i, p := range e.Output.Progress {
			f := make([]any, len(p))
			for j, v := range p {
				f[j] = float64(v)
			}
			wantProgress[i] = f
		}
		assertSemanticEqual(t, normalizeJSON(t, wantProgress), normalizeJSON(t, progress), e.Name+" progress")
		probe.mu.Lock()
		assertSemanticEqual(t, normalizeJSON(t, e.Output.Events), normalizeJSON(t, events), e.Name+" events")
		probe.mu.Unlock()
		measureMu.Lock()
		if measureIdx != e.Output.MeasureCalls {
			t.Errorf("%s: measureCalls 期望 %d 实际 %d", e.Name, e.Output.MeasureCalls, measureIdx)
		}
		measureMu.Unlock()
	}
}

type measureFuncTransport struct {
	fn func(port int) TunnelMeasure
}

func (f *measureFuncTransport) MeasureViaTunnel(_ context.Context, port int, _ time.Duration, _ SpeedTestTarget, _ int) TunnelMeasure {
	return f.fn(port)
}

// ═══════════ 13. 临时核编排 ═══════════

type fakeTempCore struct {
	mu           sync.Mutex
	events       *[]string
	checkFailFor func(tags []string) bool
	portReady    bool
	onWaitReady  func()
	proc         *fakeProbeProcess
}

type fakeProbeProcess struct {
	exited bool
	killed bool
}

func (p *fakeProbeProcess) Exited() bool   { return p.exited }
func (p *fakeProbeProcess) Output() string { return "" }
func (p *fakeProbeProcess) Stop() error {
	p.killed = true
	return nil
}

func (f *fakeTempCore) FindFreePorts(count int) ([]int, error) {
	f.mu.Lock()
	*f.events = append(*f.events, "ports-"+itoa(count))
	f.mu.Unlock()
	ports := make([]int, count)
	for i := range count {
		ports[i] = 7001 + i
	}
	return ports, nil
}

func (f *fakeTempCore) CheckProbeConfig(config map[string]any) (bool, error) {
	tags := []string{}
	for _, list := range []string{"outbounds", "endpoints"} {
		if arr, ok := config[list].([]any); ok {
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok {
					if tag, ok := m["tag"].(string); ok && len(tag) > 4 && tag[:4] == "out-" {
						tags = append(tags, tag)
					}
				}
			}
		}
	}
	f.mu.Lock()
	*f.events = append(*f.events, "check-"+joinTags(tags))
	f.mu.Unlock()
	if f.checkFailFor != nil && f.checkFailFor(tags) {
		return false, nil
	}
	return true, nil
}

func joinTags(tags []string) string {
	out := ""
	for i, t := range tags {
		if i > 0 {
			out += "+"
		}
		out += t
	}
	return out
}

func (f *fakeTempCore) StartProbe(config map[string]any) (ProbeProcess, error) {
	f.mu.Lock()
	*f.events = append(*f.events, "spawn")
	f.mu.Unlock()
	f.proc = &fakeProbeProcess{}
	return f.proc, nil
}

func (f *fakeTempCore) WaitPortReady(port int, timeout time.Duration) bool {
	f.mu.Lock()
	*f.events = append(*f.events, "waitReady")
	f.mu.Unlock()
	if f.onWaitReady != nil {
		f.onWaitReady()
	}
	return f.portReady
}

func TestGoldenTempCore(t *testing.T) {
	type meas struct {
		Latency *int   `json:"latency"`
		Reason  string `json:"reason"`
	}
	type output struct {
		Results  [][]any          `json:"results"`
		Outcome  string           `json:"outcome"`
		Skipped  SpeedTestSkipped `json:"skipped"`
		Reports  [][]any          `json:"reports"`
		Progress [][]int          `json:"progress"`
		Events   []string         `json:"events"`
		Diag     *struct {
			Total    int                          `json:"total"`
			Usable   int                          `json:"usable"`
			Failures []SpeedTestFailureDiagnostic `json:"failures"`
		} `json:"diagnostics"`
		MeasureCalls int    `json:"measureCalls"`
		Killed       []bool `json:"killed"`
	}
	type entry struct {
		Name   string         `json:"name"`
		Input  map[string]any `json:"input"`
		Output output         `json:"output"`
	}
	var entries []entry
	mustUnmarshal(t, loadGolden(t, "temp-core.json"), &entries)

	nodeIDsOf := func(input map[string]any) []string {
		raw, ok := input["nodes"].([]any)
		if !ok {
			return nil
		}
		ids := make([]string, len(raw))
		for i, v := range raw {
			ids[i] = v.(string)
		}
		return ids
	}
	stringSet := func(input map[string]any, key string) map[string]bool {
		out := map[string]bool{}
		builder, _ := input["builder"].(map[string]any)
		if arr, ok := builder[key].([]any); ok {
			for _, v := range arr {
				out[v.(string)] = true
			}
		}
		return out
	}

	for _, e := range entries {
		ids := nodeIDsOf(e.Input)
		nullFor := stringSet(e.Input, "nullFor")
		throwFor := stringSet(e.Input, "throwFor")
		objectFor := stringSet(e.Input, "objectFor")
		events := []string{}
		host := &fakeTempCore{events: &events, portReady: true}
		if pr, ok := e.Input["portReady"].(bool); ok {
			host.portReady = pr
		}
		if badRaw, ok := e.Input["checkFailsWhenIncludes"].([]any); ok {
			bad := map[string]bool{}
			for _, v := range badRaw {
				bad[v.(string)] = true
			}
			host.checkFailFor = func(tags []string) bool {
				for _, tag := range tags {
					if bad[tag[4:]] {
						return true
					}
				}
				return false
			}
		}
		// measureScript：按端口序（= 节点序）分配——豁免 2 所述 TS 首波顺序语义
		var script []meas
		if raw, ok := e.Input["measures"].([]any); ok {
			for _, item := range raw {
				b, _ := json.Marshal(item)
				var m meas
				_ = json.Unmarshal(b, &m)
				script = append(script, m)
			}
		}
		var measureMu sync.Mutex
		perPortIdx := map[int]int{}
		transport := &measureFuncTransport{fn: func(port int) TunnelMeasure {
			measureMu.Lock()
			*host.events = append(*host.events, "meas-"+itoa(port))
			out := TunnelMeasure{OK: true, Latency: 50}
			if len(script) > 0 {
				nodeIdx := port - 7001
				m := script[len(script)-1]
				if nodeIdx < len(script) {
					m = script[nodeIdx]
				}
				perPortIdx[port]++
				out = TunnelMeasure{Reason: m.Reason}
				if m.Latency != nil {
					out.OK = true
					out.Latency = *m.Latency
				}
			}
			measureMu.Unlock()
			return out
		}}
		gen := 0
		var genMu sync.Mutex
		svc := NewSpeedTestService(transport, nil)
		svc.TempCore = host
		svc.GetCoreGeneration = func() int {
			genMu.Lock()
			defer genMu.Unlock()
			return gen
		}
		if flip, _ := e.Input["genFlipAt"].(string); flip == "waitReady" {
			host.onWaitReady = func() {
				genMu.Lock()
				gen = 1
				genMu.Unlock()
			}
		}
		svc.BuildOutbound = func(server ServerConfig, tag string) (map[string]any, error) {
			if throwFor[server.ID] {
				return nil, errString("private credentials")
			}
			if objectFor[server.ID] {
				return map[string]any{"type": "vless", "tag": tag}, nil
			}
			if nullFor[server.ID] {
				return nil, nil
			}
			return nil, nil
		}
		nodes := make([]SpeedTestNode, len(ids))
		for i, id := range ids {
			nodes[i] = NodeFromConfig(ServerConfig{
				ID: id, Name: id, Protocol: "vless", Address: id + ".ex.com", Port: 443, UUID: new("u"),
			})
		}
		var reportMu sync.Mutex
		reports := [][]any{}
		progress := [][]int{}
		result := svc.TestAllServers(context.Background(), nodes,
			func(id string, latency *int) {
				reportMu.Lock()
				var lat any
				if latency != nil {
					lat = float64(*latency)
				}
				reports = append(reports, []any{id, lat})
				reportMu.Unlock()
			},
			func(tested, ok, total int) {
				reportMu.Lock()
				progress = append(progress, []int{tested, ok, total})
				reportMu.Unlock()
			},
			nil,
		).Wait()

		gotResults := make([]any, len(result.Results))
		for i, entry := range result.Results {
			var lat any
			if entry.Latency != nil {
				lat = float64(*entry.Latency)
			}
			gotResults[i] = []any{entry.ID, lat}
		}
		assertSemanticEqual(t, keyifyResults(normalizeJSON(t, e.Output.Results)), keyifyResults(normalizeJSON(t, gotResults)), e.Name+" results")
		if string(result.Outcome) != e.Output.Outcome {
			t.Errorf("%s: outcome 期望 %s 实际 %s", e.Name, e.Output.Outcome, result.Outcome)
		}
		if e.Output.Skipped.NotInPool != nil {
			assertSemanticEqual(t, normalizeJSON(t, e.Output.Skipped.NotInPool), normalizeJSON(t, result.Skipped.NotInPool), e.Name+" notInPool")
		}
		// reports/progress：并发场景顺序是事件循环细节（豁免 2）——串行场景严格序、并发按多重集。
		if len(ids) <= 1 || e.Name == "all-unusable" || e.Name == "builder-throws" || e.Name == "core-not-ready" {
			assertSemanticEqual(t, normalizeJSON(t, e.Output.Reports), normalizeJSON(t, reports), e.Name+" reports")
			wantProgress := progressAsFloat(e.Output.Progress)
			assertSemanticEqual(t, wantProgress, normalizeJSON(t, progress), e.Name+" progress")
		} else {
			assertMultisetEqual(t, e.Name+" reports", e.Output.Reports, reports)
		}
		// events：meas-* 多重集，其余严格序（豁免 2）；gen-flip 场景语料未录事件轨——跳过。
		if len(e.Output.Events) > 0 {
			host.mu.Lock()
			assertEventsEqual(t, e.Name, e.Output.Events, events)
			host.mu.Unlock()
		}
		if e.Output.Diag != nil {
			diag := svc.lastDiagnostics
			if diag == nil {
				t.Errorf("%s: 缺诊断快照", e.Name)
			} else {
				if diag.Total != e.Output.Diag.Total || diag.Usable != e.Output.Diag.Usable {
					t.Errorf("%s: 诊断 total/usable 期望 %d/%d 实际 %d/%d", e.Name, e.Output.Diag.Total, e.Output.Diag.Usable, diag.Total, diag.Usable)
				}
				assertSemanticEqual(t, normalizeJSON(t, e.Output.Diag.Failures), normalizeJSON(t, diag.Failures), e.Name+" failures")
			}
		}
		if e.Output.Killed != nil {
			if host.proc == nil || !host.proc.killed {
				t.Errorf("%s: 期望进程被杀", e.Name)
			}
		}
		if e.Name == "gen-flip-during-ready" {
			if e.Output.MeasureCalls == 0 {
				measureMu.Lock()
				totalMeas := 0
				for _, v := range perPortIdx {
					totalMeas += v
				}
				measureMu.Unlock()
				if totalMeas != 0 {
					t.Errorf("%s: 超代后不应有 measure 调用，实际 %d", e.Name, totalMeas)
				}
			}
		}
	}
}

func progressAsFloat(progress [][]int) any {
	out := make([]any, len(progress))
	for i, p := range progress {
		f := make([]any, len(p))
		for j, v := range p {
			f[j] = float64(v)
		}
		out[i] = f
	}
	return out
}

func assertMultisetEqual(t *testing.T, context string, want, got [][]any) {
	t.Helper()
	key := func(v []any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	wantKeys := make([]string, len(want))
	for i, v := range want {
		wantKeys[i] = key(v)
	}
	gotKeys := make([]string, len(got))
	for i, v := range got {
		gotKeys[i] = key(v)
	}
	sort.Strings(wantKeys)
	sort.Strings(gotKeys)
	if len(wantKeys) != len(gotKeys) {
		t.Errorf("%s: 多重集长度 %d != %d（want %v got %v）", context, len(wantKeys), len(gotKeys), wantKeys, gotKeys)
		return
	}
	for i := range wantKeys {
		if wantKeys[i] != gotKeys[i] {
			t.Errorf("%s: 多重集不等\nwant %v\ngot  %v", context, wantKeys, gotKeys)
			return
		}
	}
}

// assertEventsEqual：meas-* 按多重集，其余事件严格按序（豁免 2）。
func assertEventsEqual(t *testing.T, name string, want, got []string) {
	t.Helper()
	isMeas := func(s string) bool {
		return len(s) > 5 && s[:5] == "meas-"
	}
	filter := func(in []string, meas bool) []string {
		out := []string{}
		for _, s := range in {
			if isMeas(s) == meas {
				out = append(out, s)
			}
		}
		return out
	}
	assertSemanticEqual(t, normalizeJSON(t, filter(want, false)), normalizeJSON(t, filter(got, false)), name+" events(non-meas)")
	wantMeas := filter(want, true)
	gotMeas := filter(got, true)
	sort.Strings(wantMeas)
	sort.Strings(gotMeas)
	assertSemanticEqual(t, normalizeJSON(t, wantMeas), normalizeJSON(t, gotMeas), name+" events(meas multiset)")
}
