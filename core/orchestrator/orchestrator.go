package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Options 注入编排的全部宿主能力。进程、端口、PID、健康检查在这里没有位置——Kernel 是嵌入式实例。
type Options struct {
	Builder          Builder
	Kernel           Kernel
	CheckConfig      CheckFunc
	RuleFileSyncer   RuleFileSyncer
	RuleFilePreparer CustomRuleFilePreparer // 空时若 RuleFileSyncer 同实现则复用

	Logger  func(level, message string)
	Emitter func(Event)
	Now     func() time.Time

	// TailscaleStateExists 判定指定节点是否已有持久交互登录会话（TS tailscaleStateExists）。
	// 宿主注入文件系统事实；nil 按「不存在」处理（失败安全，与 TS catch→false 同义）。
	TailscaleStateExists func(serverID string) bool

	// ReassertAttempts/ReassertRetryDelay：压过 cache_file 旧 selector 的 best-effort 校正。
	// 零值取 TS 语义（10 次、短间隔）；测试可显式置 1/0。
	ReassertAttempts   int
	ReassertRetryDelay time.Duration
}

type Orchestrator struct {
	opts Options

	mu sync.Mutex

	running   bool
	startedAt time.Time
	lastError string
	current   *Config

	runningServersFingerprint map[string]string
	idToTag                   map[string]string
	ruleTargetMap             map[string]RuleTarget
	invalidNodes              map[string]InvalidNodeInfo
	customRuleFilesDegraded   bool
	refFixAttempted           bool
	pendingEvents             []Event
	fallbackEngaged           bool
	fallbackServerID          string
}

func New(opts Options) *Orchestrator {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ReassertAttempts == 0 {
		opts.ReassertAttempts = 10
	}
	if opts.ReassertRetryDelay == 0 {
		opts.ReassertRetryDelay = 300 * time.Millisecond
	}
	return &Orchestrator{
		opts:         opts,
		invalidNodes: map[string]InvalidNodeInfo{},
	}
}

func (o *Orchestrator) log(level, message string) {
	if o.opts.Logger != nil {
		o.opts.Logger(level, message)
	}
}

// emit 只在持锁路径排队；公共方法解锁后统一 deliver。宿主 listener 因而可以安全回读
// Status/PendingNodeChanges，不会因 Go mutex 与同步事件回调重入而死锁。
func (o *Orchestrator) emit(t EventType, payload any) {
	o.pendingEvents = append(o.pendingEvents, Event{Type: t, Payload: payload})
}

func (o *Orchestrator) drainEventsLocked() []Event {
	if len(o.pendingEvents) == 0 {
		return nil
	}
	out := append([]Event(nil), o.pendingEvents...)
	o.pendingEvents = o.pendingEvents[:0]
	return out
}

func (o *Orchestrator) deliver(events []Event) {
	if o.opts.Emitter == nil {
		return
	}
	for _, ev := range events {
		o.opts.Emitter(ev)
	}
}

func parseInput(input any) (*Config, error) { return ParseConfig(input) }

func invalidList(m map[string]InvalidNodeInfo) []InvalidNodeInfo {
	out := make([]InvalidNodeInfo, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Start 生成配置、跑启动门禁、启动嵌入式内核，并把 selector 校正回用户配置。
func (o *Orchestrator) Start(ctx context.Context, input any) (*Outcome, error) {
	cfg, err := parseInput(input)
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	err = o.startLocked(ctx, cfg)
	events := o.drainEventsLocked()
	invalid := invalidList(o.invalidNodes)
	o.mu.Unlock()
	o.deliver(events)
	if err != nil {
		return nil, err
	}
	return &Outcome{Decision: DecisionStarted, InvalidNodes: invalid}, nil
}

// startLocked 是 start/restart 共用腿。调用方必须持锁。
func (o *Orchestrator) startLocked(ctx context.Context, cfg *Config) error {
	if o.opts.Builder == nil {
		return errors.New("orchestrator: Builder 未注入")
	}
	if o.opts.Kernel == nil {
		return errors.New("orchestrator: Kernel 未注入")
	}
	o.refFixAttempted = false
	o.invalidNodes = map[string]InvalidNodeInfo{}

	// 外化规则文件必须先落盘/清孤儿，再生成配置：生成器据「文件是否存在」决定 local rule_set
	// 还是 inline 降级。TS writeCustomRuleFiles 不阻断 start；此处同样只留痕。
	preparer := o.opts.RuleFilePreparer
	if preparer == nil {
		preparer, _ = o.opts.RuleFileSyncer.(CustomRuleFilePreparer)
	}
	if preparer != nil {
		if err := preparer.PrepareCustomRuleFiles(ctx, cfg); err != nil {
			o.log("warn", "落盘外化规则文件失败（生成器将按缺文件 inline 降级）: "+err.Error())
		}
	}

	res, err := o.buildAndGate(ctx, cfg)
	if err != nil {
		o.lastError = err.Error()
		return err
	}
	// TS 在 check 门禁收尾即推送（空数组也推，清除上次标灰）；不等待内核 start 成功。
	o.emit(EventInvalidNodes, invalidList(o.invalidNodes))

	for {
		err = o.opts.Kernel.Start(ctx, res.Config)
		if err == nil {
			break
		}
		match := dependencyNotFoundRe.FindStringSubmatch(err.Error())
		if match == nil || o.refFixAttempted {
			o.lastError = err.Error()
			return err
		}
		o.refFixAttempted = true
		fixed, fixErr := o.rebuildForDependencyFix(ctx, cfg)
		if fixErr != nil {
			o.log("warn", "启动 gate 引用修正失败（将按现有配置重试）: "+fixErr.Error())
		} else {
			state := o.newPruneState(fixed)
			if pruneErr := state.pruneTagsClosure(fixed.Config, cfg, map[string]bool{match[1]: true}, "detour"); pruneErr != nil {
				o.log("warn", "启动 gate 引用修正失败（将按现有配置重试）: "+pruneErr.Error())
			} else {
				res = fixed
				o.emit(EventInvalidNodes, invalidList(o.invalidNodes))
			}
		}
		// 回到循环再试一次；refFixAttempted 单次闸保证第二次 dependency 不再修。
		// 修正本身失败不终断 start（TS onRetry catch 语义）：仍用原配置完成这次受闸重试。
	}

	o.running = true
	o.startedAt = o.opts.Now()
	o.lastError = ""
	o.current = cfg.Clone()
	o.runningServersFingerprint = computeServersFingerprint(cfg)
	o.idToTag = cloneStringMap(res.IDToTagMap)
	o.ruleTargetMap = cloneRuleTargetMap(res.RuleTargetMap)
	o.customRuleFilesDegraded = res.CustomRuleFilesDegraded

	o.reassertSelectorsLocked(ctx, cfg)
	o.emit(EventStarted, o.statusLocked())
	o.emit(EventUnlockInvalidate, nil)
	return nil
}

func cloneStringMap(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneRuleTargetMap(in map[string]RuleTarget) map[string]RuleTarget {
	out := map[string]RuleTarget{}
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (o *Orchestrator) newPruneState(res *BuildResult) *pruneState {
	return &pruneState{
		idToTag:      res.IDToTagMap,
		invalidNodes: o.invalidNodes,
		log:          o.log,
	}
}

func (o *Orchestrator) buildAndGate(ctx context.Context, cfg *Config) (*BuildResult, error) {
	res, err := o.opts.Builder.Build(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if res == nil || res.Config == nil {
		return nil, errors.New("orchestrator: Builder 返回空配置")
	}
	if res.IDToTagMap == nil {
		res.IDToTagMap = map[string]string{}
	}
	if res.RuleTargetMap == nil {
		res.RuleTargetMap = map[string]RuleTarget{}
	}
	for _, invalid := range res.InvalidNodes {
		o.invalidNodes[invalid.ID] = invalid
		delete(res.IDToTagMap, invalid.ID)
	}
	state := o.newPruneState(res)
	if _, err := state.checkAndPruneConfig(ctx, o.opts.CheckConfig, res.Config, cfg); err != nil {
		return nil, err
	}
	return res, nil
}

// rebuildForDependencyFix 对应 run 阶段备用腿的 generateSingBoxConfig：不 rerun check；
// 但须把此前门禁已剔除的节点继续排除，避免坏节点回流重撞 FATAL。
func (o *Orchestrator) rebuildForDependencyFix(ctx context.Context, cfg *Config) (*BuildResult, error) {
	res, err := o.opts.Builder.Build(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if res == nil || res.Config == nil {
		return nil, errors.New("orchestrator: Builder 返回空配置")
	}
	if res.IDToTagMap == nil {
		res.IDToTagMap = map[string]string{}
	}
	if res.RuleTargetMap == nil {
		res.RuleTargetMap = map[string]RuleTarget{}
	}
	// 先剥掉既有 invalid 节点。只 seed 仍在生成物里的 tag；生成期预校验已经删掉的无需再剪。
	seeds := map[string]bool{}
	present := map[string]bool{}
	for _, ob := range configObjectsList(res.Config, "outbounds") {
		present[outboundTag(ob)] = true
	}
	for _, ep := range configObjectsList(res.Config, "endpoints") {
		present[outboundTag(ep)] = true
	}
	for _, invalid := range o.invalidNodes {
		if invalid.Tag != "" && present[invalid.Tag] {
			seeds[invalid.Tag] = true
		}
	}
	if len(seeds) > 0 {
		state := o.newPruneState(res)
		if err := state.pruneTagsClosure(res.Config, cfg, seeds, "check"); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// Stop 停止内核并清运行基准；currentConfig 保留为用户意图（与 TS 相同）。
func (o *Orchestrator) Stop(ctx context.Context) error {
	o.mu.Lock()
	var err error
	if o.opts.Kernel != nil {
		err = o.opts.Kernel.Stop(ctx)
	}
	if err != nil {
		o.lastError = err.Error()
	} else {
		o.running = false
		o.startedAt = time.Time{}
		o.runningServersFingerprint = nil
		o.idToTag = nil
		o.ruleTargetMap = nil
		o.customRuleFilesDegraded = false
		if o.fallbackEngaged || o.fallbackServerID != "" {
			o.fallbackEngaged = false
			o.fallbackServerID = ""
			o.emit(EventMeshLoginFallback, map[string]any{"engaged": false})
		}
		o.emit(EventStopped, nil)
	}
	events := o.drainEventsLocked()
	o.mu.Unlock()
	o.deliver(events)
	return err
}

// ApplyConfig 对应 TS switchMode 的决策语义；区别是嵌入式热替换足够快，本实现立即执行 restart，
// 不保留 1.5s 进程重启去抖。并发调用由 mutex 串行化，因而不会发生 lifecycle 空窗丢更新。
func (o *Orchestrator) ApplyConfig(ctx context.Context, input any) (*Outcome, error) {
	next, err := parseInput(input)
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	outcome, err := o.applyConfigLocked(ctx, next)
	events := o.drainEventsLocked()
	o.mu.Unlock()
	o.deliver(events)
	return outcome, err
}

// applyConfigLocked 是 ApplyConfig 的持锁本体；调用方必须持锁。
func (o *Orchestrator) applyConfigLocked(ctx context.Context, next *Config) (*Outcome, error) {
	if !o.running {
		o.current = next.Clone()
		return &Outcome{Decision: DecisionNotRunning}, nil
	}
	old := o.current
	if old != nil && stableStringify(old.Raw) == stableStringify(next.Raw) {
		o.current = next.Clone()
		return &Outcome{Decision: DecisionNoop}, nil
	}

	ruleValuesChanged := old == nil || customRuleFilesKey(old) != customRuleFilesKey(next)
	plan := planHotSwitch(old, next, o.idToTag, o.ruleTargetMap, o.runningServersFingerprint, o.fallbackEngaged)
	if plan.Kind != "none" {
		outcome, hotErr := o.tryHotSwitchLocked(ctx, next, plan, ruleValuesChanged)
		if hotErr == nil {
			return outcome, nil
		}
		o.log("warn", "热切换失败，退回整核热替换: "+hotErr.Error())
	}

	if !plan.MustRestart && old != nil &&
		jsonValueEqual(old.Raw, "selectedServerId", next.Raw, "selectedServerId") &&
		configGenerationNorm(old, nil) == configGenerationNorm(next, nil) {
		if err := o.applyNonRestartableValuesLocked(ctx, next, ruleValuesChanged); err != nil {
			o.log("warn", "外化规则值同步失败，退回整核热替换: "+err.Error())
		} else {
			o.current = next.Clone()
			return &Outcome{Decision: DecisionNoop}, nil
		}
	}

	restartOnNodeChange, _ := boolAt(next.Raw, "restartOnNodeChange")
	if !plan.MustRestart && !restartOnNodeChange && old != nil && canSkipRestartForAddedUnreferenced(old, next) {
		if err := o.applyNonRestartableValuesLocked(ctx, next, ruleValuesChanged); err != nil {
			o.log("warn", "外化规则值同步失败，退回整核热替换: "+err.Error())
		} else {
			o.log("info", "仅新增/编辑/删除未引用节点，免重启应用（被选中或下次启动时生效）")
			o.current = next.Clone()
			return &Outcome{Decision: DecisionDeferred, Deferred: true}, nil
		}
	}

	if err := o.startLocked(ctx, next); err != nil {
		return &Outcome{Decision: DecisionRestarted, Restarted: true}, err
	}
	return &Outcome{Decision: DecisionRestarted, Restarted: true, InvalidNodes: invalidList(o.invalidNodes)}, nil
}

func (o *Orchestrator) applyNonRestartableValuesLocked(ctx context.Context, next *Config, changed bool) error {
	if !changed {
		return nil
	}
	if o.customRuleFilesDegraded {
		return errors.New("外化规则文件处于降级态")
	}
	if o.opts.RuleFileSyncer == nil {
		return errors.New("RuleFileSyncer 未注入")
	}
	return o.opts.RuleFileSyncer.SyncCustomRuleFiles(ctx, next)
}

func (o *Orchestrator) tryHotSwitchLocked(
	ctx context.Context,
	next *Config,
	plan HotSwitchPlan,
	ruleValuesChanged bool,
) (*Outcome, error) {
	control, ok := o.opts.Kernel.(SelectorControl)
	if !ok {
		return nil, errors.New("管理 API selector 面不可用")
	}
	// 切换前快照匹配 id：sing-box selector 的 interrupt_exist_connections 切换时
	// 已关掉经旧成员的存量连接，此时显式 close 是幂等 no-op、重查则漏统计；
	// clash API 场景连接仍在，切换后显式关。两侧语义统一由下述两段合并。
	beforeIDs := map[string]string{}
	if conns, ok := control.(ConnectionControl); ok {
		if beforeConns, err := conns.Connections(ctx); err == nil {
			for _, conn := range beforeConns {
				if conn.ID == "" || conn.ClosedAt > 0 {
					continue
				}
				if ConnectionMatchesSwitchedPairs(conn.ChainList, interruptedPairs(plan.Puts)) {
					beforeIDs[conn.ID] = conn.ID
				}
			}
		}
	}
	for _, put := range plan.Puts {
		if put.MemberTag == "" {
			return nil, fmt.Errorf("热切换成员为空（%s）", put.SelectorTag)
		}
		if err := control.SelectOutbound(ctx, put.SelectorTag, put.MemberTag); err != nil {
			return nil, fmt.Errorf("管理 API 热切换 %s 失败: %w", put.SelectorTag, err)
		}
		o.log("info", fmt.Sprintf("已热切换 %s → %s（管理 API，无重启）", put.SelectorTag, put.MemberTag))
	}

	if err := o.applyNonRestartableValuesLocked(ctx, next, ruleValuesChanged); err != nil {
		// TS 在热切成功后仍会安排重启重落盘；嵌入式下同义地立即热替换。
		if restartErr := o.startLocked(ctx, next); restartErr != nil {
			return nil, restartErr
		}
		return &Outcome{Decision: DecisionRestarted, Restarted: true, InvalidNodes: invalidList(o.invalidNodes)}, nil
	}
	o.current = next.Clone()
	closed := o.closeOldNodeConnectionsAfterHotSwitch(ctx, next, plan.Puts, beforeIDs)
	o.emit(EventUnlockInvalidate, nil)
	if plan.Kind == "global" || plan.Kind == "both" {
		accountBased := false
		if sel := serverByID(next, selectedServerID(next)); sel != nil {
			protocol, _ := stringAt(sel, "protocol")
			accountBased = strings.ToLower(protocol) == "tailscale"
		}
		o.emit(EventNodeHotSwitched, map[string]any{"accountBased": accountBased})
	}
	decision := DecisionHotSwitchRules
	if plan.Kind == "global" {
		decision = DecisionHotSwitchGlobal
	} else if plan.Kind == "both" {
		decision = DecisionHotSwitchBoth
	}
	return &Outcome{Decision: decision, Puts: append([]SelectorPut(nil), plan.Puts...), ClosedConnections: closed}, nil
}

// ApplyConfigForcingRestart：手动订阅更新语义。嵌入式实现立即热替换；未运行则仅更新缓存配置。
func (o *Orchestrator) ApplyConfigForcingRestart(ctx context.Context, input any) (string, error) {
	next, err := parseInput(input)
	if err != nil {
		return "", err
	}
	o.mu.Lock()
	o.current = next.Clone()
	status := "applied"
	if !o.running {
		status = "skipped"
	} else if err = o.startLocked(ctx, next); err != nil {
		status = ""
	}
	events := o.drainEventsLocked()
	o.mu.Unlock()
	o.deliver(events)
	if err != nil {
		return "", err
	}
	return status, nil
}

func (o *Orchestrator) reassertSelectorsLocked(ctx context.Context, cfg *Config) {
	control, ok := o.opts.Kernel.(SelectorControl)
	if !ok {
		return
	}
	targetID := selectedServerID(cfg)
	tag := resolveGlobalExitTag(targetID, o.idToTag)
	if tag == "" {
		if targetID != "" {
			o.log("warn", "selector 校正放弃：选中节点 "+targetID+" 不在运行核 tag 映射")
		}
	} else {
		attempts := o.opts.ReassertAttempts
		if attempts <= 0 {
			attempts = 1
		}
		wantDirect := targetID != "" && o.meshLoginFallbackEligible(cfg) &&
			(o.opts.TailscaleStateExists == nil || !o.opts.TailscaleStateExists(targetID))
		memberTag := tag
		if wantDirect {
			memberTag = "direct"
		}
		for i := 0; i < attempts; i++ {
			if err := control.SelectOutbound(ctx, "proxy-selector", memberTag); err == nil {
				if wantDirect {
					o.markLoginFallbackEngagedLocked(cfg, targetID)
				}
				break
			}
			if i+1 < attempts && o.opts.ReassertRetryDelay > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(o.opts.ReassertRetryDelay):
				}
			}
		}
	}

	// rule-sel：只 reassert 显式 targetServerId；无 target 的嵌套 default 跟全局，无需写。
	putRule := func(ruleKey, target string) {
		if target == "" {
			return
		}
		entry, ok := o.ruleTargetMap[ruleKey]
		if !ok {
			return
		}
		memberTag := o.idToTag[target]
		if memberTag == "" {
			return
		}
		if err := control.SelectOutbound(ctx, entry.SelectorTag, memberTag); err != nil {
			o.log("warn", "Tailscale selector 切换失败（"+memberTag+"）: "+err.Error())
		}
	}
	for _, rv := range arrayAt(cfg.Raw, "customRules") {
		rule, ok := rv.(map[string]any)
		if !ok {
			continue
		}
		enabled, _ := boolAt(rule, "enabled")
		action, _ := stringAt(rule, "action")
		if !enabled || action != "proxy" {
			continue
		}
		id, _ := stringAt(rule, "id")
		target, _ := stringAt(rule, "targetServerId")
		putRule("custom:"+id, target)
	}
	for _, rv := range arrayAt(cfg.Raw, "appRules") {
		rule, ok := rv.(map[string]any)
		if !ok {
			continue
		}
		enabled, _ := boolAt(rule, "enabled")
		action, _ := stringAt(rule, "action")
		if !enabled || action != "proxy" {
			continue
		}
		id, _ := stringAt(rule, "appId")
		target, _ := stringAt(rule, "targetServerId")
		putRule("app:"+id, target)
	}
}

// meshLoginFallbackEligible：TS loginFallbackEligible 直译。只判配置层资格；tunnelReady 恒 false，
// 动态 Running/NeedsLogin 由 ReconcileLoginFallback 的 backendState 输入决定。
func (o *Orchestrator) meshLoginFallbackEligible(cfg *Config) bool {
	if cfg == nil {
		return false
	}
	if disabled, ok := boolAt(cfg.Raw, "meshLoginFallbackDirect"); ok && !disabled {
		return false
	}
	if proxyMode(cfg) == "direct" || meshSelectedExitFallsBackToDirect(cfg) {
		return false
	}
	sel := serverByID(cfg, selectedServerID(cfg))
	if sel == nil {
		return false
	}
	protocol, _ := stringAt(sel, "protocol")
	if strings.ToLower(protocol) != "tailscale" {
		return false
	}
	settings, _ := objectAt(sel, "tailscaleSettings")
	authKey, _ := stringAt(settings, "authKey")
	return strings.TrimSpace(authKey) == ""
}

func (o *Orchestrator) markLoginFallbackEngagedLocked(cfg *Config, serverID string) {
	if o.fallbackEngaged && o.fallbackServerID == serverID {
		return
	}
	first := !o.fallbackEngaged
	o.fallbackEngaged = true
	o.fallbackServerID = serverID
	if first {
		name := serverID
		if sel := serverByID(cfg, serverID); sel != nil {
			if n, ok := stringAt(sel, "name"); ok && n != "" {
				name = n
			}
		}
		o.log("info", "组网出口「"+name+"」尚未登录，登录期默认路由让位直连")
		o.emit(EventMeshLoginFallback, map[string]any{"engaged": true, "serverName": name})
		o.emit(EventUnlockInvalidate, nil)
	}
}

// IsLoginFallbackEngaged 暴露让位态（TS isLoginFallbackEngaged），供出口伴测/探测层拦截。
func (o *Orchestrator) IsLoginFallbackEngaged() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.fallbackEngaged
}

// ReconcileLoginFallback：TS reconcileLoginFallback 的同步嵌入式等价。宿主在 Tailscale STATUS 帧、
// 健康检查或非重启配置应用后驱动；backendState 为空/过渡态时维持现状。PUT 成功才翻 flag，
// 杜绝 flag 与 selector 脱节。
func (o *Orchestrator) ReconcileLoginFallback(ctx context.Context, backendState string) error {
	o.mu.Lock()
	var err error
	if o.running && o.current != nil {
		err = o.reconcileLoginFallbackLocked(ctx, backendState)
	}
	events := o.drainEventsLocked()
	o.mu.Unlock()
	o.deliver(events)
	return err
}

func (o *Orchestrator) reconcileLoginFallbackLocked(ctx context.Context, backendState string) error {
	cfg := o.current
	selID := selectedServerID(cfg)
	eligible := selID != "" && o.meshLoginFallbackEligible(cfg)
	control, hasControl := o.opts.Kernel.(SelectorControl)
	if eligible && backendState == "NeedsLogin" {
		if !hasControl {
			return nil
		}
		if err := control.SelectOutbound(ctx, "proxy-selector", "direct"); err != nil {
			o.log("warn", "管理 API 热切换 proxy-selector 失败: "+err.Error())
			return nil // TS hotSwitchSelector 吞错返 false；下帧对账重试
		}
		o.markLoginFallbackEngagedLocked(cfg, selID)
		return nil
	}
	if !o.fallbackEngaged || (eligible && backendState != "Running") {
		return nil
	}
	engagedID := o.fallbackServerID
	if engagedID != "" && engagedID == selID {
		tag := resolveGlobalExitTag(engagedID, o.idToTag)
		if tag != "" && hasControl {
			if err := control.SelectOutbound(ctx, "proxy-selector", tag); err != nil {
				o.log("warn", "管理 API 热切换 proxy-selector 失败: "+err.Error())
				return nil
			}
		} else if tag == "" {
			o.log("warn", "组网出口让位撤销：找不到出口 tag（"+engagedID+"），跳过 selector 切回")
		}
		name := engagedID
		if sel := serverByID(cfg, engagedID); sel != nil {
			if n, ok := stringAt(sel, "name"); ok && n != "" {
				name = n
			}
		}
		o.fallbackEngaged = false
		o.fallbackServerID = ""
		o.log("info", "组网出口「"+name+"」让位撤销，默认路由切回该出口")
		o.emit(EventMeshLoginFallback, map[string]any{"engaged": false, "serverName": name})
		o.emit(EventUnlockInvalidate, nil)
		return nil
	}
	o.fallbackEngaged = false
	o.fallbackServerID = ""
	o.emit(EventMeshLoginFallback, map[string]any{"engaged": false})
	return nil
}

// interruptedPairs：切换对（老成员 ≠ 新成员）。
func interruptedPairs(puts []SelectorPut) []SwitchedMemberPair {
	pairs := []SwitchedMemberPair{}
	for _, put := range puts {
		if put.OldMemberTag != "" && put.OldMemberTag != put.MemberTag {
			pairs = append(pairs, SwitchedMemberPair{SelectorTag: put.SelectorTag, OldMemberTag: put.OldMemberTag})
		}
	}
	return pairs
}

func (o *Orchestrator) closeOldNodeConnectionsAfterHotSwitch(ctx context.Context, cfg *Config, puts []SelectorPut, beforeIDs map[string]string) int {
	interrupt, _ := boolAt(cfg.Raw, "interruptConnectionsOnSwitch")
	if !interrupt {
		return 0
	}
	pairs := interruptedPairs(puts)
	if len(pairs) == 0 {
		return 0
	}
	control, ok := o.opts.Kernel.(ConnectionControl)
	if !ok {
		o.log("warn", "切换节点断连：管理 API 客户端未就绪，跳过")
		return 0
	}
	connections, err := control.Connections(ctx)
	if err != nil {
		o.log("warn", "切换节点断连：连接列表读取失败，跳过: "+err.Error())
		return 0
	}
	closed := 0
	for _, conn := range connections {
		if conn.ID == "" || conn.ClosedAt > 0 {
			continue
		}
		if ConnectionMatchesSwitchedPairs(conn.ChainList, pairs) {
			if err := control.CloseConnection(ctx, conn.ID); err == nil {
				closed++
				delete(beforeIDs, conn.ID) // 已显式关：不再按快照补计。
			}
		}
	}
	// 嵌入式场景：selector interrupt 已关掉的连接重查时 ClosedAt>0 被跳过，
	// 按快照补计剩余未显式关的 id。
	closed += len(beforeIDs)
	o.log("info", fmt.Sprintf("切换节点断连：关旧成员存量连接 %d 条", closed))
	return closed
}

// Connections 暴露当前内核连接表（clash API 连接统计的嵌入式等价面）。未运行或内核无管理面时报错。
func (o *Orchestrator) Connections(ctx context.Context) ([]Connection, error) {
	o.mu.Lock()
	running := o.running
	kernel := o.opts.Kernel
	o.mu.Unlock()
	if !running {
		return nil, errors.New("内核未运行")
	}
	control, ok := kernel.(ConnectionControl)
	if !ok {
		return nil, errors.New("管理 API 连接面不可用")
	}
	return control.Connections(ctx)
}

// CloseConnection：id 非空关单条；空字符串关全部。返回 TS 兼容的 ok/status 形状。
func (o *Orchestrator) CloseConnection(ctx context.Context, id string) (bool, int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	control, ok := o.opts.Kernel.(ConnectionControl)
	if !ok {
		return false, 0
	}
	var err error
	if id != "" {
		err = control.CloseConnection(ctx, id)
	} else {
		err = control.CloseAllConnections(ctx)
	}
	if err != nil {
		return false, 0
	}
	return true, 200
}

// Status：运行状态快照。嵌入式内核无 PID；uptime 由注入时钟计算。
func (o *Orchestrator) Status() Status {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.statusLocked()
}

func (o *Orchestrator) statusLocked() Status {
	if !o.running {
		return Status{Running: false, Error: o.lastError}
	}
	st := Status{Running: true, StartTime: o.startedAt, Error: o.lastError}
	if !o.startedAt.IsZero() {
		st.UptimeSeconds = int64(o.opts.Now().Sub(o.startedAt).Seconds())
	}
	if o.current != nil {
		if sel := serverByID(o.current, selectedServerID(o.current)); sel != nil {
			st.CurrentServer = deepCopyMap(sel)
		}
	}
	return st
}

// PendingNodeChanges：相对运行核指纹快照的未引用 added/modified 差集。
func (o *Orchestrator) PendingNodeChanges(input any) (PendingNodeChanges, error) {
	cfg, err := parseInput(input)
	if err != nil {
		return PendingNodeChanges{}, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.running || o.runningServersFingerprint == nil {
		return PendingNodeChanges{Added: []string{}, Modified: []string{}}, nil
	}
	ref := referencedServerIDs(cfg)
	out := PendingNodeChanges{Added: []string{}, Modified: []string{}}
	for _, server := range serverObjects(cfg) {
		id := serverID(server)
		if id == "" || ref[id] {
			continue
		}
		fp, exists := o.runningServersFingerprint[id]
		if !exists {
			out.Added = append(out.Added, id)
		} else if fp != serverFingerprint(server) {
			out.Modified = append(out.Modified, id)
		}
	}
	return out, nil
}

// IsServerDirty：节点参数与运行核快照不一致（planHotSwitch 的 dirty 闸门同一判据）。
func (o *Orchestrator) IsServerDirty(id string, input any) (bool, error) {
	cfg, err := parseInput(input)
	if err != nil {
		return false, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return serverIsDirty(id, cfg, o.runningServersFingerprint), nil
}
