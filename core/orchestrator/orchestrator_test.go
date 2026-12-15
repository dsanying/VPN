package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeKernel struct {
	calls       []string
	startErrors []error
	starts      int
	selectError error
	connections []Connection
	closed      []string
	stopErr     error
}

func (f *fakeKernel) record(s string) { f.calls = append(f.calls, s) }

func (f *fakeKernel) Start(_ context.Context, _ map[string]any) error {
	f.starts++
	f.record("start")
	if len(f.startErrors) > 0 {
		err := f.startErrors[0]
		f.startErrors = f.startErrors[1:]
		return err
	}
	return nil
}

func (f *fakeKernel) Stop(context.Context) error {
	f.record("stop")
	return f.stopErr
}

func (f *fakeKernel) SelectOutbound(_ context.Context, selectorTag, memberTag string) error {
	f.record("select:" + selectorTag + ":" + memberTag)
	return f.selectError
}

func (f *fakeKernel) Connections(context.Context) ([]Connection, error) {
	f.record("connections")
	return append([]Connection(nil), f.connections...), nil
}

func (f *fakeKernel) CloseConnection(_ context.Context, id string) error {
	f.record("close:" + id)
	f.closed = append(f.closed, id)
	return nil
}

func (f *fakeKernel) CloseAllConnections(context.Context) error {
	f.record("close-all")
	return nil
}

type fakeBuilder struct {
	calls atomic.Int32
	build func(config *Config) (*BuildResult, error)
}

func simpleBuilderResult(cfg *Config) (*BuildResult, error) {
	return simpleBuildResult(cfg), nil
}

func (b *fakeBuilder) Build(_ context.Context, config *Config) (*BuildResult, error) {
	b.calls.Add(1)
	return b.build(config)
}

func simpleBuildResult(cfg *Config) *BuildResult {
	idToTag := map[string]string{}
	members := []any{}
	outbounds := []any{}
	for _, server := range serverObjects(cfg) {
		id := serverID(server)
		if id == "" {
			continue
		}
		tag := "tag-" + id
		idToTag[id] = tag
		outbounds = append(outbounds, map[string]any{"type": "shadowsocks", "tag": tag})
		members = append(members, tag)
	}
	if len(members) == 0 {
		members = append(members, "direct")
	}
	outbounds = append(outbounds,
		map[string]any{
			"type": "selector", "tag": "proxy-selector", "outbounds": members, "default": members[0],
		},
		map[string]any{"type": "direct", "tag": "direct"},
		map[string]any{"type": "block", "tag": "block"},
	)
	ruleTargets := map[string]RuleTarget{}
	for _, rv := range arrayAt(cfg.Raw, "customRules") {
		rule, ok := rv.(map[string]any)
		if !ok {
			continue
		}
		enabled, _ := boolAt(rule, "enabled")
		action, _ := stringAt(rule, "action")
		id, _ := stringAt(rule, "id")
		if !enabled || action != "proxy" || id == "" {
			continue
		}
		member := "proxy-selector"
		if target, _ := stringAt(rule, "targetServerId"); target != "" && idToTag[target] != "" {
			member = idToTag[target]
		}
		ruleTargets["custom:"+id] = RuleTarget{SelectorTag: "rule-sel-" + id, MemberTag: member}
	}
	for _, rv := range arrayAt(cfg.Raw, "appRules") {
		rule, ok := rv.(map[string]any)
		if !ok {
			continue
		}
		enabled, _ := boolAt(rule, "enabled")
		action, _ := stringAt(rule, "action")
		id, _ := stringAt(rule, "appId")
		if !enabled || action != "proxy" || id == "" {
			continue
		}
		member := "proxy-selector"
		if target, _ := stringAt(rule, "targetServerId"); target != "" && idToTag[target] != "" {
			member = idToTag[target]
		}
		ruleTargets["app:"+id] = RuleTarget{SelectorTag: "rule-sel-app-" + id, MemberTag: member}
	}
	return &BuildResult{
		Config: map[string]any{
			"log": map[string]any{}, "inbounds": []any{}, "outbounds": outbounds,
			"route": map[string]any{"rules": []any{}},
		},
		IDToTagMap:    idToTag,
		RuleTargetMap: ruleTargets,
	}
}

func newHarness(t *testing.T) (*Orchestrator, *fakeKernel, *fakeBuilder, *[]Event) {
	t.Helper()
	kernel := &fakeKernel{}
	builder := &fakeBuilder{build: simpleBuilderResult}
	events := &[]Event{}
	syncer := RuleFileSyncerFunc(func(context.Context, *Config) error { return nil })
	orch := New(Options{
		Builder: builder, Kernel: kernel, RuleFileSyncer: syncer,
		Emitter:          func(ev Event) { *events = append(*events, ev) },
		ReassertAttempts: 1,
	})
	return orch, kernel, builder, events
}

func baseRuntimeConfig(target string, interrupt bool) map[string]any {
	servers := []any{testServer("A", "1.1.1.1", nil), testServer("B", "2.2.2.2", nil)}
	return testConfig(servers, map[string]any{
		"selectedServerId": target, "interruptConnectionsOnSwitch": interrupt,
	})
}

func startHarness(t *testing.T, orch *Orchestrator, raw map[string]any) {
	t.Helper()
	if _, err := orch.Start(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
}

func TestStartReassertsSelectorsAndExposesStatus(t *testing.T) {
	orch, kernel, _, events := newHarness(t)
	rule := extRule("r1", "B", []any{"x.com"})
	app := map[string]any{"appId": "app1", "action": "proxy", "enabled": true, "targetServerId": "A"}
	raw := testConfig([]any{testServer("A", "1", nil), testServer("B", "2", nil)}, map[string]any{
		"selectedServerId": "B", "customRules": []any{rule}, "appRules": []any{app},
	})
	outcome, err := orch.Start(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Decision != DecisionStarted || kernel.starts != 1 {
		t.Fatalf("outcome=%+v starts=%d", outcome, kernel.starts)
	}
	want := []string{"start", "select:proxy-selector:tag-B", "select:rule-sel-r1:tag-B", "select:rule-sel-app-app1:tag-A"}
	if !reflect.DeepEqual(kernel.calls, want) {
		t.Fatalf("calls=%v want %v", kernel.calls, want)
	}
	st := orch.Status()
	if !st.Running || st.CurrentServer["id"] != "B" {
		t.Fatalf("status=%+v", st)
	}
	var sawStarted, sawInvalid, sawUnlock bool
	for _, ev := range *events {
		sawStarted = sawStarted || ev.Type == EventStarted
		sawInvalid = sawInvalid || ev.Type == EventInvalidNodes
		sawUnlock = sawUnlock || ev.Type == EventUnlockInvalidate
	}
	if !sawStarted || !sawInvalid || !sawUnlock {
		t.Fatalf("events=%v", *events)
	}
}

func TestDependencyNotFoundRepairRunsOnce(t *testing.T) {
	t.Run("repair then success", func(t *testing.T) {
		orch, kernel, builder, _ := newHarness(t)
		kernel.startErrors = []error{
			errors.New("FATAL start service: dependency[tag-Z] not found for outbound[0]"),
			nil,
		}
		raw := baseRuntimeConfig("A", false)
		if _, err := orch.Start(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
		if kernel.starts != 2 || builder.calls.Load() != 2 {
			t.Fatalf("starts=%d builds=%d", kernel.starts, builder.calls.Load())
		}
		if got := countCalls(kernel.calls, "start"); got != 2 {
			t.Fatalf("calls=%v", kernel.calls)
		}
	})

	t.Run("second dependency is terminal", func(t *testing.T) {
		orch, kernel, builder, _ := newHarness(t)
		kernel.startErrors = []error{
			errors.New("dependency[tag-Z] not found"),
			errors.New("dependency[tag-Z] not found"),
		}
		_, err := orch.Start(context.Background(), baseRuntimeConfig("A", false))
		if err == nil || !strings.Contains(err.Error(), "dependency[tag-Z]") {
			t.Fatalf("err=%v", err)
		}
		if kernel.starts != 2 || builder.calls.Load() != 2 {
			t.Fatalf("starts=%d builds=%d", kernel.starts, builder.calls.Load())
		}
	})

	t.Run("ordinary start error does not regenerate", func(t *testing.T) {
		orch, kernel, builder, _ := newHarness(t)
		kernel.startErrors = []error{errors.New("some transient start failure")}
		_, err := orch.Start(context.Background(), baseRuntimeConfig("A", false))
		if err == nil || kernel.starts != 1 || builder.calls.Load() != 1 {
			t.Fatalf("err=%v starts=%d builds=%d", err, kernel.starts, builder.calls.Load())
		}
	})
}

func countCalls(calls []string, prefix string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func resetKernelObservation(k *fakeKernel) {
	k.calls = nil
	k.closed = nil
}

func TestApplyConfigDecisionSequences(t *testing.T) {
	t.Run("not running only updates config", func(t *testing.T) {
		orch, kernel, _, _ := newHarness(t)
		outcome, err := orch.ApplyConfig(context.Background(), baseRuntimeConfig("A", false))
		if err != nil || outcome.Decision != DecisionNotRunning || kernel.starts != 0 {
			t.Fatalf("outcome=%+v err=%v starts=%d", outcome, err, kernel.starts)
		}
	})

	t.Run("byte equal config no-op", func(t *testing.T) {
		orch, kernel, _, _ := newHarness(t)
		raw := baseRuntimeConfig("A", false)
		startHarness(t, orch, raw)
		resetKernelObservation(kernel)
		starts := kernel.starts
		outcome, err := orch.ApplyConfig(context.Background(), raw)
		if err != nil || outcome.Decision != DecisionNoop || kernel.starts != starts || len(kernel.calls) != 0 {
			t.Fatalf("outcome=%+v err=%v starts=%d calls=%v", outcome, err, kernel.starts, kernel.calls)
		}
	})

	t.Run("global hot switch no restart precise close", func(t *testing.T) {
		orch, kernel, _, events := newHarness(t)
		startHarness(t, orch, baseRuntimeConfig("A", true))
		resetKernelObservation(kernel)
		starts := kernel.starts
		kernel.connections = []Connection{
			{ID: "a", ChainList: []string{"tag-A", "proxy-selector"}},
			{ID: "b", ChainList: []string{"tag-A", "proxy-selector", "rule-sel-r1"}},
			{ID: "c", ChainList: []string{"tag-A", "rule-sel-r1"}},
			{ID: "d", ChainList: []string{"tag-B", "proxy-selector"}},
			{ID: "dead", ChainList: []string{"tag-A", "proxy-selector"}, ClosedAt: 1},
		}
		next := baseRuntimeConfig("B", true)
		outcome, err := orch.ApplyConfig(context.Background(), next)
		if err != nil {
			t.Fatal(err)
		}
		if outcome.Decision != DecisionHotSwitchGlobal || kernel.starts != starts {
			t.Fatalf("outcome=%+v starts=%d", outcome, kernel.starts)
		}
		if !reflect.DeepEqual(kernel.closed, []string{"a", "b"}) {
			t.Fatalf("closed=%v calls=%v", kernel.closed, kernel.calls)
		}
		if outcome.ClosedConnections != 2 {
			t.Fatalf("outcome=%+v", outcome)
		}
		var hot bool
		for _, ev := range *events {
			hot = hot || ev.Type == EventNodeHotSwitched
		}
		if !hot {
			t.Fatalf("events=%v", *events)
		}
	})

	t.Run("rule target hot switch", func(t *testing.T) {
		orch, kernel, _, _ := newHarness(t)
		oldRaw := testConfig([]any{testServer("A", "1", nil), testServer("B", "2", nil)}, map[string]any{
			"selectedServerId": "A", "customRules": []any{extRule("r1", "A", []any{"x"})},
		})
		startHarness(t, orch, oldRaw)
		resetKernelObservation(kernel)
		starts := kernel.starts
		newRaw := testConfig([]any{testServer("A", "1", nil), testServer("B", "2", nil)}, map[string]any{
			"selectedServerId": "A", "customRules": []any{extRule("r1", "B", []any{"x"})},
		})
		outcome, err := orch.ApplyConfig(context.Background(), newRaw)
		if err != nil || outcome.Decision != DecisionHotSwitchRules || kernel.starts != starts {
			t.Fatalf("outcome=%+v err=%v starts=%d", outcome, err, kernel.starts)
		}
		if !containsString(kernel.calls, "select:rule-sel-r1:tag-B") {
			t.Fatalf("calls=%v", kernel.calls)
		}
	})

	t.Run("selector write failure falls back to hot replacement", func(t *testing.T) {
		orch, kernel, _, _ := newHarness(t)
		startHarness(t, orch, baseRuntimeConfig("A", false))
		starts := kernel.starts
		kernel.selectError = errors.New("grpc fail")
		outcome, err := orch.ApplyConfig(context.Background(), baseRuntimeConfig("B", false))
		if err != nil {
			t.Fatal(err)
		}
		if outcome.Decision != DecisionRestarted || kernel.starts != starts+1 {
			t.Fatalf("outcome=%+v starts=%d", outcome, kernel.starts)
		}
	})

	t.Run("added unreferenced defers", func(t *testing.T) {
		orch, kernel, _, _ := newHarness(t)
		startHarness(t, orch, baseRuntimeConfig("A", false))
		starts := kernel.starts
		next := baseRuntimeConfig("A", false)
		next["servers"] = append(next["servers"].([]any), testServer("Z", "9.9.9.9", nil))
		outcome, err := orch.ApplyConfig(context.Background(), next)
		if err != nil || outcome.Decision != DecisionDeferred || kernel.starts != starts {
			t.Fatalf("outcome=%+v err=%v starts=%d", outcome, err, kernel.starts)
		}
	})

	t.Run("restartOnNodeChange bypasses defer", func(t *testing.T) {
		orch, kernel, _, _ := newHarness(t)
		raw := baseRuntimeConfig("A", false)
		raw["restartOnNodeChange"] = true
		startHarness(t, orch, raw)
		starts := kernel.starts
		next := deepCopyMap(raw)
		next["servers"] = append(next["servers"].([]any), testServer("Z", "9", nil))
		outcome, err := orch.ApplyConfig(context.Background(), next)
		if err != nil || outcome.Decision != DecisionRestarted || kernel.starts != starts+1 {
			t.Fatalf("outcome=%+v err=%v starts=%d", outcome, err, kernel.starts)
		}
	})

	t.Run("host-only change no-op even degraded", func(t *testing.T) {
		orch, kernel, builder, _ := newHarness(t)
		builder.build = func(cfg *Config) (*BuildResult, error) {
			res := simpleBuildResult(cfg)
			res.CustomRuleFilesDegraded = true
			return res, nil
		}
		raw := baseRuntimeConfig("A", false)
		startHarness(t, orch, raw)
		starts := kernel.starts
		next := deepCopyMap(raw)
		next["uiTheme"] = "dark"
		outcome, err := orch.ApplyConfig(context.Background(), next)
		if err != nil || outcome.Decision != DecisionNoop || kernel.starts != starts {
			t.Fatalf("outcome=%+v err=%v starts=%d", outcome, err, kernel.starts)
		}
	})

	t.Run("structural change hot replaces", func(t *testing.T) {
		orch, kernel, _, _ := newHarness(t)
		raw := baseRuntimeConfig("A", false)
		startHarness(t, orch, raw)
		starts := kernel.starts
		next := deepCopyMap(raw)
		next["enableIPv6"] = true
		outcome, err := orch.ApplyConfig(context.Background(), next)
		if err != nil || outcome.Decision != DecisionRestarted || kernel.starts != starts+1 {
			t.Fatalf("outcome=%+v err=%v starts=%d", outcome, err, kernel.starts)
		}
	})
}

func TestApplyConfigDirtyGateSequences(t *testing.T) {
	mk := func(addr, selected string, ruleTarget any) map[string]any {
		servers := []any{testServer("A", "1", nil), testServer("Z", addr, nil)}
		return testConfig(servers, map[string]any{
			"selectedServerId": selected,
			"customRules":      []any{extRule("r1", ruleTarget, []any{"x"})},
		})
	}

	t.Run("edit unreferenced then select dirty restarts", func(t *testing.T) {
		orch, kernel, _, _ := newHarness(t)
		startHarness(t, orch, mk("9.9.9.9", "A", nil))
		starts := kernel.starts
		outcome, err := orch.ApplyConfig(context.Background(), mk("5.5.5.5", "A", nil))
		if err != nil || outcome.Decision != DecisionDeferred || kernel.starts != starts {
			t.Fatalf("first outcome=%+v err=%v starts=%d", outcome, err, kernel.starts)
		}
		outcome, err = orch.ApplyConfig(context.Background(), mk("5.5.5.5", "Z", nil))
		if err != nil || outcome.Decision != DecisionRestarted || kernel.starts != starts+1 {
			t.Fatalf("second outcome=%+v err=%v starts=%d", outcome, err, kernel.starts)
		}
	})

	t.Run("rule target dirty must not be swallowed", func(t *testing.T) {
		orch, kernel, _, _ := newHarness(t)
		startHarness(t, orch, mk("9.9.9.9", "A", "A"))
		starts := kernel.starts
		outcome, err := orch.ApplyConfig(context.Background(), mk("5.5.5.5", "A", "A"))
		if err != nil || outcome.Decision != DecisionDeferred {
			t.Fatalf("first outcome=%+v err=%v", outcome, err)
		}
		outcome, err = orch.ApplyConfig(context.Background(), mk("5.5.5.5", "A", "Z"))
		if err != nil || outcome.Decision != DecisionRestarted || kernel.starts != starts+1 {
			t.Fatalf("second outcome=%+v err=%v starts=%d", outcome, err, kernel.starts)
		}
	})
}

func TestExternalRuleValueSyncPaths(t *testing.T) {
	mk := func(value string) map[string]any {
		return testConfig([]any{testServer("A", "1", nil), testServer("B", "2", nil)}, map[string]any{
			"selectedServerId": "A", "customRules": []any{extRule("r1", "A", []any{value})},
		})
	}
	t.Run("value change uses syncer without restart", func(t *testing.T) {
		orch, kernel, _, _ := newHarness(t)
		startHarness(t, orch, mk("a.com"))
		starts := kernel.starts
		outcome, err := orch.ApplyConfig(context.Background(), mk("b.com"))
		if err != nil || outcome.Decision != DecisionNoop || kernel.starts != starts {
			t.Fatalf("outcome=%+v err=%v starts=%d", outcome, err, kernel.starts)
		}
	})
	t.Run("missing syncer conservatively hot replaces", func(t *testing.T) {
		kernel := &fakeKernel{}
		builder := &fakeBuilder{build: simpleBuilderResult}
		orch := New(Options{Builder: builder, Kernel: kernel, ReassertAttempts: 1})
		startHarness(t, orch, mk("a.com"))
		starts := kernel.starts
		outcome, err := orch.ApplyConfig(context.Background(), mk("b.com"))
		if err != nil || outcome.Decision != DecisionRestarted || kernel.starts != starts+1 {
			t.Fatalf("outcome=%+v err=%v starts=%d", outcome, err, kernel.starts)
		}
	})
	t.Run("degraded file state hot replaces on value change", func(t *testing.T) {
		kernel := &fakeKernel{}
		builder := &fakeBuilder{build: func(cfg *Config) (*BuildResult, error) {
			res := simpleBuildResult(cfg)
			res.CustomRuleFilesDegraded = true
			return res, nil
		}}
		orch := New(Options{Builder: builder, Kernel: kernel, ReassertAttempts: 1})
		startHarness(t, orch, mk("a.com"))
		starts := kernel.starts
		outcome, err := orch.ApplyConfig(context.Background(), mk("b.com"))
		if err != nil || outcome.Decision != DecisionRestarted || kernel.starts != starts+1 {
			t.Fatalf("outcome=%+v err=%v starts=%d", outcome, err, kernel.starts)
		}
	})
}

func TestForceRestartAndPendingDiff(t *testing.T) {
	orch, kernel, _, _ := newHarness(t)
	raw := testConfig([]any{testServer("A", "1", nil), testServer("Z", "9", nil)}, map[string]any{"selectedServerId": "A"})

	t.Run("force skipped when stopped", func(t *testing.T) {
		got, err := orch.ApplyConfigForcingRestart(context.Background(), raw)
		if err != nil || got != "skipped" || kernel.starts != 0 {
			t.Fatalf("got=%q err=%v starts=%d", got, err, kernel.starts)
		}
	})

	startHarness(t, orch, raw)
	starts := kernel.starts
	next := deepCopyMap(raw)
	next["servers"] = append(next["servers"].([]any), testServer("N", "2", nil))
	got, err := orch.ApplyConfigForcingRestart(context.Background(), next)
	if err != nil || got != "applied" || kernel.starts != starts+1 {
		t.Fatalf("got=%q err=%v starts=%d", got, err, kernel.starts)
	}

	// 手动构造差集输入：相对运行核快照改未引用 Z、加未引用 M、改选中 A（剔除）、删除不入差集。
	changed := testConfig([]any{
		testServer("A", "changed", nil), testServer("Z", "5", nil), testServer("N", "2", nil), testServer("M", "3", nil),
	}, map[string]any{"selectedServerId": "A"})
	diff, err := orch.PendingNodeChanges(changed)
	if err != nil {
		t.Fatal(err)
	}
	// force restart 后快照已含 N；A 被引用剔除；Z 是未引用修改；M 是未引用新增。
	if !reflect.DeepEqual(diff.Added, []string{"M"}) || !reflect.DeepEqual(diff.Modified, []string{"Z"}) {
		t.Fatalf("diff=%+v", diff)
	}

	if err := orch.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	diff, err = orch.PendingNodeChanges(changed)
	if err != nil || len(diff.Added) != 0 || len(diff.Modified) != 0 {
		t.Fatalf("stopped diff=%+v err=%v", diff, err)
	}
	if orch.Status().Running {
		t.Fatal("status still running after stop")
	}
}

func TestTailscaleLoginFallbackEngageAndDisengage(t *testing.T) {
	tsNode := map[string]any{
		"id": "ts", "name": "TS Exit", "protocol": "tailscale", "address": "",
		"tailscaleSettings": map[string]any{"allowInternet": true, "exitNode": "peer1"},
	}
	raw := testConfig([]any{tsNode}, map[string]any{"selectedServerId": "ts"})
	kernel := &fakeKernel{}
	builder := &fakeBuilder{build: simpleBuilderResult}
	orch := New(Options{
		Builder: builder, Kernel: kernel, ReassertAttempts: 1,
		TailscaleStateExists: func(string) bool { return false },
	})
	startHarness(t, orch, raw)
	if !orch.IsLoginFallbackEngaged() {
		t.Fatal("unauthenticated tailscale startup must pre-engage direct fallback")
	}
	if len(kernel.calls) < 2 || kernel.calls[1] != "select:proxy-selector:direct" {
		t.Fatalf("calls=%v", kernel.calls)
	}
	if err := orch.ReconcileLoginFallback(context.Background(), "Running"); err != nil {
		t.Fatal(err)
	}
	if orch.IsLoginFallbackEngaged() {
		t.Fatal("Running backend must disengage fallback")
	}
	last := kernel.calls[len(kernel.calls)-1]
	if last != "select:proxy-selector:tag-ts" {
		t.Fatalf("disengage select=%q calls=%v", last, kernel.calls)
	}
}

func TestEventListenerCanReenterStatus(t *testing.T) {
	kernel := &fakeKernel{}
	builder := &fakeBuilder{build: simpleBuilderResult}
	var orch *Orchestrator
	reentered := false
	orch = New(Options{
		Builder: builder, Kernel: kernel, ReassertAttempts: 1,
		Emitter: func(ev Event) {
			if ev.Type == EventStarted {
				reentered = orch.Status().Running
			}
		},
	})
	done := make(chan struct{})
	go func() {
		startHarness(t, orch, baseRuntimeConfig("A", false))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("event listener re-entering Status deadlocked")
	}
	if !reentered {
		t.Fatal("listener did not observe running status")
	}
}

func TestCloseConnectionFacade(t *testing.T) {
	orch, kernel, _, _ := newHarness(t)
	startHarness(t, orch, baseRuntimeConfig("A", false))
	resetKernelObservation(kernel)
	ok, status := orch.CloseConnection(context.Background(), "conn-1")
	if !ok || status != 200 || !containsString(kernel.calls, "close:conn-1") {
		t.Fatalf("ok=%v status=%d calls=%v", ok, status, kernel.calls)
	}
	ok, status = orch.CloseConnection(context.Background(), "")
	if !ok || status != 200 || !containsString(kernel.calls, "close-all") {
		t.Fatalf("ok=%v status=%d calls=%v", ok, status, kernel.calls)
	}
}

func TestStartValidationGateIntegration(t *testing.T) {
	kernel := &fakeKernel{}
	builder := &fakeBuilder{build: simpleBuilderResult}
	checker, _ := checkerOf(fail("outbounds[1].method: bad"), ok())
	events := []EventType{}
	orch := New(Options{
		Builder: builder, Kernel: kernel, ReassertAttempts: 1,
		CheckConfig: checker,
		Emitter:     func(ev Event) { events = append(events, ev.Type) },
	})
	raw := testConfig([]any{testServer("A", "1", nil), testServer("B", "2", nil)}, map[string]any{"selectedServerId": "A"})
	outcome, err := orch.Start(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if kernel.starts != 1 || len(outcome.InvalidNodes) != 1 || outcome.InvalidNodes[0].ID != "B" {
		t.Fatalf("outcome=%+v starts=%d", outcome, kernel.starts)
	}
	if len(events) < 2 || events[0] != EventInvalidNodes || events[1] != EventStarted {
		t.Fatalf("invalid-node event must precede started: %v", events)
	}
}

func ExampleOrchestrator() {
	kernel := &fakeKernel{}
	builder := &fakeBuilder{build: simpleBuilderResult}
	orch := New(Options{Builder: builder, Kernel: kernel, ReassertAttempts: 1, ReassertRetryDelay: time.Nanosecond})
	_, _ = orch.Start(context.Background(), map[string]any{
		"servers":          []any{map[string]any{"id": "a", "name": "A", "protocol": "shadowsocks"}},
		"selectedServerId": "a",
	})
	fmt.Println(orch.Status().Running)
	// Output: true
}
