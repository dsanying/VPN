package business

import (
	"context"
	"errors"
	"sync"

	"github.com/dsanying/shadowvpn-core/config"
)

// ---- service-runtime.ts 移植：渲染端订阅/读取前装配真实可移植服务 ----
//
// 编排面（本文件的业务逻辑）：
//  - 核心状态变化 → 连接流 stateChanged + 网络身份变化 → 网站/出口缓存失效刷新；
//  - 配置变化 → 网站失效 + 传输身份变化 → 出口检测刷新；
//  - 网络切换（宿主推送）→ 出口检测刷新 + smart 模式下重应用配置；
//  - coreEvent 内核日志批 → 脱敏持久化 + 广播；
//  - 启动时读已存测量 → dueMeasurementScope 入队（开页面绝不发起网络探测）；
//  - 后台维护：更新检查 + autoUpdate!==false 订阅同步 + 出口/网站刷新。
//
// 编译/探测配置构造（android-core-config / android-node-probe-config）属配置编译模块，
// 以函数注入——本层只编排。

// RuntimeHooks：服务装配的注入面。
type RuntimeHooks struct {
	// CompileCoreConfig：saved 配置 + 宿主事实 → sing-box 配置 JSON（smart 模式国家规则集准备含在内）。
	CompileCoreConfig func(ctx context.Context, saved map[string]any) (string, error)
	// CompileProbeConfig：单节点拨号探测配置（buildAndroidNodeProbeConfig 等价）。
	CompileProbeConfig func(ctx context.Context, node map[string]any, saved map[string]any) (config, tag string, err error)
	// GenerateURL / ImportParse：导出链/导入解析模块（可空 → 宿主能力缺失）。
	GenerateURL func(server map[string]any) (string, error)
	ImportParse func(text string) (any, error)
	// Emit：事件广播出口（渲染端订阅层）。
	Emit func(channel string, data any)
	// Now：时钟注入（测试可冻结）。
	Now func() int64
}

// stateDocumentStore：revision 跟踪的宿主状态文档存取（androidConfigRepository 等价）。
type stateDocumentStore struct {
	host      NativeHost
	mu        sync.Mutex
	revisions map[string]string
}

func (s *stateDocumentStore) ReadDocument(name string) (string, bool, error) {
	content, found, revision, err := s.host.ReadState(context.Background(), name)
	if err != nil {
		return "", false, err
	}
	s.mu.Lock()
	if s.revisions == nil {
		s.revisions = map[string]string{}
	}
	s.revisions[name] = revision
	s.mu.Unlock()
	return content, found, nil
}

func (s *stateDocumentStore) WriteDocument(name, content string) error {
	s.mu.Lock()
	expected, known := s.revisions[name]
	s.mu.Unlock()
	if !known || expected == "" {
		// 引擎重建/并发写入后该文档 revision 未知：以服务端当前值为乐观并发起点
		// （TS androidConfigRepository 重建时同语义）。revision 必须按文档隔离，
		// 否则写 logs/measurements 会污染 config CAS 的 expectedRevision。
		_, _, current, err := s.host.ReadState(context.Background(), name)
		if err != nil {
			return err
		}
		expected = current
	}
	revision, err := s.host.WriteState(context.Background(), name, content, expected)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.revisions == nil {
		s.revisions = map[string]string{}
	}
	s.revisions[name] = revision
	s.mu.Unlock()
	return nil
}

// ServiceRuntime：装配产物。
type ServiceRuntime struct {
	Service       *ClientService
	Config        *config.ConfigRepository
	Core          *CoreController
	Subscriptions *SubscriptionManager
	Links         *SubscriptionMeasurements
	Nodes         *NodeMeasurements
	Refresh       *RefreshCoordinator
	Logs          *LogRepository
	Websites      *WebsiteMeasurements
	IPs           *IPInfoService
	Updates       *ReleaseChecks
	Live          *LiveStreams
	Backups       *config.PortableBackups
	Capabilities  *HostCapabilities

	maintenance *MaintenanceCycle
	host        NativeHost
	hooks       RuntimeHooks
	store       *stateDocumentStore

	mu         sync.Mutex
	closed     bool
	closers    []func()
	detachFns  []NativeListenerHandle
	reportHook func(operation string)
}

var _ = errors.New

// nativeCorePort：NativeHost → CorePort 适配（statusChanged 监听订阅）。
type nativeCorePort struct {
	host NativeHost
}

func (p *nativeCorePort) Status(ctx context.Context) (*CoreStatus, error) {
	return p.host.Status(ctx)
}
func (p *nativeCorePort) CheckConfig(ctx context.Context, config string) error {
	return p.host.CheckConfig(ctx, config)
}
func (p *nativeCorePort) Start(ctx context.Context, config string, nodes map[string]string) (*CoreStatus, error) {
	return p.host.Start(ctx, config, nodes)
}
func (p *nativeCorePort) AppliedReceipt(ctx context.Context) (*AppliedReceipt, error) {
	return p.host.AppliedReceipt(ctx)
}
func (p *nativeCorePort) Stop(ctx context.Context) (*CoreStatus, error) {
	return p.host.Stop(ctx)
}
func (p *nativeCorePort) SubscribeStatus(ctx context.Context, listener func(status *CoreStatus)) (func(), error) {
	handle, err := p.host.AddListener(ctx, "statusChanged", func(data any) {
		if status, ok := data.(*CoreStatus); ok {
			listener(status)
			return
		}
		if m, ok := data.(map[string]any); ok {
			listener(coreStatusFromMap(m))
		}
	})
	if err != nil {
		return nil, err
	}
	return func() { _ = handle.Remove() }, nil
}

func coreStatusFromMap(m map[string]any) *CoreStatus {
	status := &CoreStatus{
		Running: asBool(m["running"]),
		Busy:    asBool(m["busy"]),
	}
	if v, ok := m["startTime"].(float64); ok {
		status.StartTime = int64(v)
	}
	if v, ok := m["uptime"].(float64); ok {
		status.Uptime = int64(v)
	}
	if v, ok := m["error"].(string); ok {
		status.Error = v
	}
	if raw, ok := m["appliedReceipt"].(map[string]any); ok {
		receipt := &AppliedReceipt{ConfigDigest: asStr(raw["configDigest"]), Nodes: map[string]string{}}
		if nodes, ok := raw["nodes"].(map[string]any); ok {
			for id, digest := range nodes {
				receipt.Nodes[id] = asStr(digest)
			}
		}
		status.AppliedReceipt = receipt
	}
	return status
}

// CreateServiceRuntime：装配真实可移植服务（createMobileServiceRuntime 等价）。
// initializeConfig/migrate/hostPolicy 为配置仓储构造三件套（见 core/config）。
func CreateServiceRuntime(
	ctx context.Context,
	native NativeHost,
	hooks RuntimeHooks,
	initializeConfig func() map[string]any,
	migrate func(map[string]any),
	hostPolicy func(map[string]any),
) (*ServiceRuntime, error) {
	if hooks.Now == nil {
		hooks.Now = nowMillis
	}
	store := &stateDocumentStore{host: native}
	repository := config.NewConfigRepository(store, initializeConfig, migrate, hostPolicy)
	capabilities, err := native.Capabilities(ctx)
	if err != nil {
		return nil, err
	}

	rt := &ServiceRuntime{
		host:         native,
		hooks:        hooks,
		store:        store,
		maintenance:  NewMaintenanceCycle(store, hooks.Now),
		Capabilities: capabilities,
		Config:       repository,
	}

	emit := func(channel string, data any) {
		if hooks.Emit != nil {
			hooks.Emit(channel, data)
		}
	}

	// 核心控制器。
	core := NewCoreController(repository, &nativeCorePort{host: native}, func(ctx context.Context, saved map[string]any) (string, error) {
		return hooks.CompileCoreConfig(ctx, saved)
	})
	rt.Core = core

	// 日志仓储与操作失败汇报。
	logs, err := NewLogRepository(store, 1000)
	if err != nil {
		return nil, err
	}
	rt.Logs = logs
	report := func(operation string) {
		entry := LogEntry{
			"timestamp": isoNow(),
			"level":     "error",
			"source":    "移动客户端",
			"message":   operation + "失败",
		}
		if entries, err := logs.Append([]LogEntry{entry}); err == nil {
			emit(EventLogReceivedBatch, entries)
		}
		// 后台应用配置失败必须用户可见（proxyError 通道渲染端已 toast）。
		if operation == "apply" {
			emit(EventProxyError, map[string]any{"message": "新配置应用失败:运行中的连接仍使用旧配置,请重连"})
		}
	}
	rt.reportHook = report

	// 订阅连通性测量。
	links := NewSubscriptionMeasurements(repository, store, native,
		func(records map[string]*SubscriptionConnectivity) { emit(EventSubscriptionMeasurements, records) },
		func(value ProbeProgress) { emit(EventSubscriptionProbeProgress, value) })
	rt.Links = links

	// 节点测量：探测经宿主 measureNode（穿过确切节点的真实请求）。
	nodes, err := NewNodeMeasurements(repository, store, &nativeNodeProbe{host: native, hooks: hooks, repository: repository}, NodeMeasurementEvents{
		Progress: func(value NodeProbeProgress) { emit(EventSpeedTestProgress, value) },
		Result: func(serverID string, value *NodeObservation) {
			emit(EventSpeedTestResult, map[string]any{"serverId": serverID, "latency": value.Latency})
			emit(EventSpeedTestDetails, map[string]any{"serverId": serverID, "detail": value.Detail})
		},
	}, 4)
	if err != nil {
		return nil, err
	}
	rt.Nodes = nodes

	// 订阅同步编排；afterCommit → 刷新协调（绝不等待 drain）。
	subscriptions := NewSubscriptionManager(repository, native,
		func() bool { return core.Snapshot().Running },
		nil) // afterCommit 在 refresh 装配后回填
	rt.Subscriptions = subscriptions

	// 配置操作副作用。
	operations := config.NewPortableConfigOperations(repository, &runtimeConfigEffects{
		nodes:         nodes,
		links:         links,
		subscriptions: subscriptions,
		rt:            rt,
	})
	rt.Backups = config.NewPortableBackups(repository, operations, backupDocumentHost{native: native})

	// 刷新协调器。
	refresh := NewRefreshCoordinator(repository, RefreshPorts{
		Sync: func(id string) error {
			_, err := subscriptions.Sync(id)
			return err
		},
		Connectivity: func(id string) error {
			_, err := links.Check(id)
			return err
		},
		Measure: func(ids []string) error {
			_, err := nodes.Test(ids)
			return err
		},
		ApplySaved: func() error {
			_, err := core.ApplySaved(ctx)
			return err
		},
		Cleanup: func() error {
			if _, err := nodes.Read(); err != nil {
				return err
			}
			_, err := links.Read()
			return err
		},
		Error: func(operation string, err error) {
			report(operation)
		},
	})
	rt.Refresh = refresh
	subscriptions.SetAfterCommit(func(groupID string, restartRequired bool) error {
		refresh.SubscriptionCommitted(groupID, restartRequired)
		return nil
	})

	// 实时流。
	live := NewLiveStreams(LivePorts{
		Subscribe: func(topics []string) error {
			return native.SubscribeCoreEvents(ctx, topics)
		},
		Emit: emit,
		Running: func() bool {
			return core.Snapshot().Running
		},
		Applications: func() ([]InstalledApplication, error) {
			return native.ListApplications(ctx)
		},
	})
	rt.Live = live

	// 出口信息。
	ips := NewIPInfoService(store, &runtimeIPInfoHost{rt: rt, native: native, hooks: hooks, repository: repository, core: core}, func(value IPInfoSnapshot) {
		emit(EventIPInfoUpdated, value)
	})
	rt.IPs = ips

	// 网站解锁检测。
	websites := NewWebsiteMeasurements(store, native,
		func(ctx context.Context) (WebsiteNetworkContext, error) {
			state := core.Snapshot()
			saved, err := repository.Read()
			if err != nil {
				return WebsiteNetworkContext{}, err
			}
			identity, err := native.NetworkContext(ctx)
			if err != nil {
				return WebsiteNetworkContext{}, err
			}
			identityHash := sha256Hex(canonicalJSON([]any{
				state.Running,
				startTimeOrNil(state.StartTime),
				saved["proxyMode"],
				saved["selectedServerId"],
				saved["servers"],
				saved["customRules"],
				saved["dnsConfig"],
				saved["enableIPv6"],
				saved["mixedPort"],
				saved["allowLan"],
				identity,
			}))
			route := "direct"
			if state.Running {
				route = "routed"
			}
			return WebsiteNetworkContext{Identity: identityHash, Route: route}, nil
		},
		func(snapshot UnlockSnapshot) { emit(EventUnlockUpdated, snapshot) })
	rt.Websites = websites

	// 更新检查。
	updates := NewReleaseChecks(ReleasePorts{
		Store: store,
		Read: func(ctx context.Context, rawURL, accept string) (*ReleaseResponse, error) {
			// 发布元数据读取复用订阅请求策略（自动路径 + 可重试换路）。
			type outcome struct {
				response *HostTextResponse
				err      error
			}
			result, err := RequestSubscription("auto", func() bool { return true }, func(proxy bool) (*HostTextResponse, error) {
				route := "direct"
				if proxy {
					route = "current"
				}
				return NewHostTextRequester(native).Request(ctx, rawURL, route, "ShadowVPN", false)
			}, IsRetryableHostTextError)
			if err != nil {
				var zero outcome
				_ = zero
				return nil, err
			}
			return &ReleaseResponse{Status: result.Status, Body: result.Body}, nil
		},
		Version: func(ctx context.Context) (string, string, error) {
			info, err := native.ClientInfo(ctx)
			if err != nil {
				return "", "", err
			}
			return info.AppVersion, info.SingBoxVersion, nil
		},
		Prepare: func(ctx context.Context, options SoftwareUpdateOptions) (string, bool, error) {
			return native.PrepareSoftwareUpdate(ctx, options)
		},
		Install: func(ctx context.Context) (bool, bool, error) {
			return native.InstallSoftwareUpdate(ctx)
		},
		Restored: func(ctx context.Context) (string, bool, bool, error) {
			return native.PreparedSoftwareUpdate(ctx)
		},
		Changed: func(snapshot UpdateSnapshot) {
			emit(EventUpdateProgress, map[string]any{"globalUpdates": snapshot})
		},
	})
	rt.Updates = updates

	// 客户端服务与命令表。
	service := NewClientService(ClientPorts{
		Config:           repository,
		Operations:       operations,
		Core:             core,
		Subscriptions:    subscriptions,
		Links:            links,
		Preview:          func(url string) SubscriptionPreviewResult { return subscriptions.Preview(url) },
		Applications:     func(ctx context.Context) ([]InstalledApplication, error) { return native.ListApplications(ctx) },
		NodeMeasurements: func() (any, error) { return nodes.Read() },
		SpeedTest:        func(ids []string) (any, error) { return nodes.Test(ids) },
		Version:          func(ctx context.Context) (any, error) { return native.ClientInfo(ctx) },
		Logs:             func() ([]LogEntry, error) { return logs.Read() },
		ClearLogs: func(ctx context.Context) error {
			if err := native.ClearLogs(ctx); err != nil {
				return err
			}
			return logs.Clear()
		},
		RecordOperation: func(entry LogEntry) error {
			_, err := logs.Append([]LogEntry{entry})
			return err
		},
		GenerateURL: hooks.GenerateURL,
		ImportParse: hooks.ImportParse,
		Commands:    rt.buildCommands(native, updates, live, ips, websites, rt.Backups),
		Emit:        emit,
	})
	rt.Service = service

	// 状态/配置订阅链：失效与刷新编排。
	var networkIdentity string
	{
		state := core.Snapshot()
		networkIdentity = canonicalJSON([]any{state.Running, startTimeOrNil(state.StartTime)})
	}
	offState := core.Subscribe(func(state *CoreStatus) {
		live.StateChanged()
		next := canonicalJSON([]any{state.Running, startTimeOrNil(state.StartTime)})
		if next != networkIdentity {
			networkIdentity = next
			websites.Invalidate()
			// TS: void ips.refresh().catch(() => report('出口检测')) —— 监听器内不得同步
			// 发起网络探测（会阻塞核心状态发布/配置持久化锁，Android 切节点即卡死）。
			go func() {
				if err := ips.Refresh(context.Background()); err != nil {
					report("出口检测")
				}
			}()
		}
	})
	var ipConfigIdentity string
	offConfig := repository.Subscribe(func(saved map[string]any) {
		websites.Invalidate()
		next := canonicalJSON([]any{
			saved["selectedServerId"], saved["servers"], saved["dnsConfig"], saved["enableIPv6"],
		})
		if ipConfigIdentity != "" && next != ipConfigIdentity {
			go func() {
				if err := ips.Refresh(context.Background()); err != nil {
					report("出口检测")
				}
			}()
		}
		ipConfigIdentity = next
	})
	rt.closers = append(rt.closers, offState, offConfig)

	// 初始化：服务初始化 + 已存测量水合 + due 作用域入队 + 原生监听。
	if err := service.Initialize(ctx); err != nil {
		rt.closePartial()
		return nil, err
	}
	initial, err := repository.Read()
	if err != nil {
		rt.closePartial()
		return nil, err
	}
	savedNodes, err := nodes.Read()
	if err != nil {
		rt.closePartial()
		return nil, err
	}
	savedLinks, err := links.Read()
	if err != nil {
		rt.closePartial()
		return nil, err
	}
	if _, err := logs.Read(); err != nil {
		rt.closePartial()
		return nil, err
	}
	// 已存结果在此对账；开页面绝不发起网络探测。
	refresh.Request(DueMeasurementScope(initial, savedNodes, savedLinks, hooks.Now()), false)

	// coreEvent：内核日志批 → 脱敏持久化 + 广播；其余主题 → 实时流。
	coreEvents, err := native.AddListener(ctx, "coreEvent", func(data any) {
		rt.mu.Lock()
		closed := rt.closed
		rt.mu.Unlock()
		if closed {
			return
		}
		event, ok := data.(map[string]any)
		if !ok {
			return
		}
		topic := asStr(event["topic"])
		live.Event(topic, event["data"])
		if topic != "logs" {
			return
		}
		items, ok := event["data"].([]any)
		if !ok {
			return
		}
		levels := []string{"fatal", "fatal", "error", "warn", "info", "debug", "debug"}
		timestamp := isoNow()
		entries := []LogEntry{}
		for _, raw := range items {
			m, ok := asMap(raw)
			if !ok {
				continue
			}
			levelNum, isNum := m["level"].(float64)
			message, isStr := m["message"].(string)
			if !isNum || !isStr || levelNum != float64(int64(levelNum)) {
				continue
			}
			level := "debug"
			if int(levelNum) >= 0 && int(levelNum) < len(levels) {
				level = levels[int(levelNum)]
			}
			entries = append(entries, LogEntry{
				"timestamp": timestamp,
				"level":     level,
				"source":    "内核",
				"message":   message,
			})
		}
		if len(entries) > 0 {
			if saved, err := logs.Append(entries); err == nil {
				emit(EventLogReceivedBatch, saved)
			} else {
				report("日志保存")
			}
		}
	})
	if err != nil {
		rt.closePartial()
		return nil, err
	}
	rt.detachFns = append(rt.detachFns, coreEvents)

	// 网络切换：出口检测刷新 + smart 模式重应用。
	previousNetwork, err := native.NetworkContext(ctx)
	if err != nil {
		rt.closePartial()
		return nil, err
	}
	networkListener, err := native.AddListener(ctx, "networkChanged", func(data any) {
		rt.mu.Lock()
		closed := rt.closed
		rt.mu.Unlock()
		if closed {
			return
		}
		m, ok := data.(map[string]any)
		if !ok {
			return
		}
		identity := asStr(m["identity"])
		if identity == "" || identity == previousNetwork {
			return
		}
		previousNetwork = identity
		if err := ips.Refresh(context.Background()); err != nil {
			report("网络切换")
			return
		}
		state := rt.Core.Snapshot()
		if state.Running {
			if saved, err := repository.Read(); err == nil && asStr(saved["proxyMode"]) == "smart" {
				if _, err := rt.Core.ApplySaved(context.Background()); err != nil {
					report("网络切换")
				}
			}
		}
	})
	if err != nil {
		rt.closePartial()
		return nil, err
	}
	rt.detachFns = append(rt.detachFns, networkListener)

	if err := native.SubscribeCoreEvents(ctx, []string{"logs"}); err != nil {
		rt.closePartial()
		return nil, err
	}
	go func() {
		if _, err := ips.EnsureCurrent(context.Background()); err != nil {
			report("出口检测")
		}
	}()
	go func() {
		if _, err := websites.EnsureCurrent(context.Background()); err != nil {
			report("网站检测")
		}
	}()
	return rt, nil
}

func startTimeOrNil(startTime int64) any {
	if startTime == 0 {
		return nil
	}
	return float64(startTime)
}

// runtimeConfigEffects：配置操作副作用（portable-config-operations effects 的 runtime 接线）。
type runtimeConfigEffects struct {
	nodes         *NodeMeasurements
	links         *SubscriptionMeasurements
	subscriptions *SubscriptionManager
	rt            *ServiceRuntime
}

func (e *runtimeConfigEffects) Saved(previous, next map[string]any) error {
	e.rt.Refresh.Saved(previous, next)
	return nil
}

func (e *runtimeConfigEffects) RemoveServer(server map[string]any) error {
	_, err := e.nodes.Read()
	return err
}

func (e *runtimeConfigEffects) RemoveSubscription(id string) {
	e.subscriptions.Cancel(id)
	e.links.Cancel(id)
}

// nativeNodeProbe：单节点真实请求探测（铁律：经代理真实请求，独立于选中出口）。
type nativeNodeProbe struct {
	host       NativeHost
	hooks      RuntimeHooks
	repository *config.ConfigRepository
}

func (p *nativeNodeProbe) Measure(ctx context.Context, node map[string]any, target string) (*NodeObservation, error) {
	if err := ctx.Err(); err != nil {
		return nil, ErrAborted
	}
	saved, err := p.repository.Read()
	if err != nil {
		return nil, err
	}
	compiled, tag, err := p.hooks.CompileProbeConfig(ctx, node, saved)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, ErrAborted
	}
	id := randomUUID()
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = p.host.CancelProbe(context.Background(), id)
		case <-done:
		}
	}()
	defer close(done)
	result, err := p.host.MeasureNode(ctx, MeasureNodeOptions{
		ID:      id,
		Config:  compiled,
		Tag:     tag,
		Target:  target,
		Address: asStr(node["address"]),
		Port:    asNum(node["port"]),
	})
	if ctx.Err() != nil {
		return nil, ErrAborted
	}
	if err != nil {
		return nil, err
	}
	return &result.NodeObservation, nil
}

// runtimeIPInfoHost：出口检测宿主（identity 含配置/状态/网络身份；trace 直连走宿主、代理经节点探测）。
type runtimeIPInfoHost struct {
	rt         *ServiceRuntime
	native     NativeHost
	hooks      RuntimeHooks
	repository *config.ConfigRepository
	core       *CoreController
}

func (h *runtimeIPInfoHost) Identity(ctx context.Context) (string, bool, error) {
	saved, err := h.repository.Read()
	if err != nil {
		return "", false, err
	}
	state := h.core.Snapshot()
	networkIdentity, err := h.native.NetworkContext(ctx)
	if err != nil {
		return "", false, err
	}
	key := sha256Hex(canonicalJSON([]any{
		saved["selectedServerId"],
		saved["servers"],
		saved["dnsConfig"],
		saved["enableIPv6"],
		state.Running,
		startTimeOrNil(state.StartTime),
		networkIdentity,
	}))
	selected := asStr(saved["selectedServerId"])
	proxy := state.Running && selected != "" && !isDirectSelection(selected)
	return key, proxy, nil
}

func (h *runtimeIPInfoHost) Trace(ctx context.Context, route, target string) (int, string, error) {
	if route == "direct" {
		response, err := NewHostTextRequester(h.native).Request(ctx, target, "direct", "ShadowVPN", false)
		if err != nil {
			return 0, "", err
		}
		return response.Status, response.Body, nil
	}
	// 代理路径：经选中节点真实请求（与铁律一致——绝不伪造出口事实）。
	saved, err := h.repository.Read()
	if err != nil {
		return 0, "", err
	}
	node := findServer(saved, asStr(saved["selectedServerId"]))
	if node == nil {
		return 0, "", errors.New("未选择有效出口")
	}
	compiled, tag, err := h.hooks.CompileProbeConfig(ctx, node, saved)
	if err != nil {
		return 0, "", err
	}
	environment, version, err := h.native.CoreEnvironment(ctx)
	_ = environment
	_ = version
	if err != nil {
		return 0, "", err
	}
	id := randomUUID()
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = h.native.CancelProbe(context.Background(), id)
		case <-done:
		}
	}()
	defer close(done)
	result, err := h.native.MeasureNode(ctx, MeasureNodeOptions{
		ID:      id,
		Config:  compiled,
		Tag:     tag,
		Target:  target,
		Address: asStr(node["address"]),
		Port:    asNum(node["port"]),
	})
	if err != nil {
		return 0, "", err
	}
	if ctx.Err() != nil {
		return 0, "", ErrAborted
	}
	return result.Status, result.Body, nil
}

// buildCommands：原生命令表（service-runtime commands Map 等价）。
type backupDocumentHost struct{ native NativeHost }

func (h backupDocumentHost) ExportDocument(name, content string) (bool, error) {
	return h.native.ExportDocument(context.Background(), name, content)
}

func (h backupDocumentHost) ImportDocument() (bool, string, error) {
	return h.native.ImportDocument(context.Background())
}

func (h backupDocumentHost) ClientInfo() (string, string, error) {
	info, err := h.native.ClientInfo(context.Background())
	if err != nil {
		return "", "", err
	}
	return info.AppVersion, info.Platform, nil
}

func backupCategoriesFromArgs(args any) ([]string, error) {
	m, _ := args.(map[string]any)
	raw, present := m["categories"]
	if !present || raw == nil {
		return nil, nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, errors.New("无效备份分类")
	}
	out := make([]string, 0, len(arr))
	for _, value := range arr {
		text, ok := value.(string)
		if !ok {
			return nil, errors.New("无效备份分类")
		}
		out = append(out, text)
	}
	return out, nil
}

func (rt *ServiceRuntime) buildCommands(
	native NativeHost,
	updates *ReleaseChecks,
	live *LiveStreams,
	ips *IPInfoService,
	websites *WebsiteMeasurements,
	backups *config.PortableBackups,
) map[string]func(ctx context.Context, args any) (any, error) {
	input := func(args any) map[string]any {
		m, _ := args.(map[string]any)
		if m == nil {
			m = map[string]any{}
		}
		return m
	}
	return map[string]func(ctx context.Context, args any) (any, error){
		ChannelUpdateCheck: func(ctx context.Context, args any) (any, error) {
			if asBool(input(args)["statusOnly"]) {
				return updates.SavedStatus(ctx)
			}
			return updates.Check(ctx)
		},
		ChannelUpdateInstall: func(ctx context.Context, args any) (any, error) {
			return updates.Install(ctx, asStr(input(args)["kind"]))
		},
		ChannelStatsSubscribe: func(ctx context.Context, args any) (any, error) {
			in := input(args)
			owner := asStr(in["viewOwner"])
			return nil, live.Subscription(asStr(in["topic"]), true, owner)
		},
		ChannelStatsUnsubscribe: func(ctx context.Context, args any) (any, error) {
			in := input(args)
			owner := asStr(in["viewOwner"])
			return nil, live.Subscription(asStr(in["topic"]), false, owner)
		},
		ChannelConnectionsClose: func(ctx context.Context, args any) (any, error) {
			return nil, native.CloseConnections(ctx, asStr(input(args)["id"]))
		},
		ChannelConnectionsCloseAll: func(ctx context.Context, args any) (any, error) {
			return nil, native.CloseConnections(ctx, "")
		},
		ChannelShellOpenExternal: func(ctx context.Context, args any) (any, error) {
			url, _ := args.(string)
			return nil, native.OpenExternal(ctx, url)
		},
		ChannelSystemVPNSettings: func(ctx context.Context, args any) (any, error) {
			return nil, native.OpenVPNSettings(ctx)
		},
		ChannelPermissionsStatus: func(ctx context.Context, args any) (any, error) {
			return native.Permissions(ctx)
		},
		ChannelPermissionsRequestVPN: func(ctx context.Context, args any) (any, error) {
			authorized, err := native.RequestVPNPermission(ctx)
			if err != nil {
				return nil, err
			}
			return map[string]any{"authorized": authorized}, nil
		},
		ChannelPermissionsOpenSettings: func(ctx context.Context, args any) (any, error) {
			return nil, native.OpenPermissionSettings(ctx, asStr(input(args)["kind"]))
		},
		ChannelIPInfoGet: func(ctx context.Context, args any) (any, error) {
			if asBool(input(args)["force"]) {
				if err := ips.Refresh(ctx); err != nil {
					return nil, err
				}
			}
			return ips.Read()
		},
		ChannelUnlockGet: func(ctx context.Context, args any) (any, error) {
			return websites.Read(ctx)
		},
		ChannelUnlockRun: func(ctx context.Context, args any) (any, error) {
			return websites.Run(ctx)
		},
		ChannelBackupExport: func(ctx context.Context, args any) (any, error) {
			categories, err := backupCategoriesFromArgs(args)
			if err != nil {
				return nil, err
			}
			return backups.Export(categories)
		},
		ChannelBackupImportPick: func(ctx context.Context, args any) (any, error) {
			return backups.Pick()
		},
		ChannelBackupImportApply: func(ctx context.Context, args any) (any, error) {
			in := input(args)
			return backups.Apply(asStr(in["filePath"]), in["categories"])
		},
		ChannelBackupGetInfo: func(ctx context.Context, args any) (any, error) {
			return backups.Info()
		},
		ChannelDiagnosticExport: func(ctx context.Context, args any) (any, error) {
			return rt.exportDiagnostics(ctx, native)
		},
	}
}

// RunMaintenance：宿主唤醒驱动（绝不是页面读取/版本按钮）。
func (rt *ServiceRuntime) RunMaintenance(ctx context.Context) (int64, error) {
	rt.mu.Lock()
	closed := rt.closed
	rt.mu.Unlock()
	if closed {
		return 0, errors.New("Mobile service is closed")
	}
	return rt.maintenance.RunDue(ctx, func(ctx context.Context) error {
		// 更新检查无配置依赖。刷新须先完成组归属替换，网络观测才用新保存配置。
		_, updateErr := rt.Updates.Check(ctx)
		saved, err := rt.Config.Read()
		if err != nil {
			return err
		}
		// autoUpdate===false 的订阅跳过自动同步（用户显式关闭）。
		autoSyncIDs := []string{}
		for _, sub := range subscriptionList(saved) {
			if disabled, present := sub["autoUpdate"].(bool); present && !disabled {
				continue
			}
			autoSyncIDs = append(autoSyncIDs, asStr(sub["id"]))
		}
		if len(autoSyncIDs) > 0 {
			rt.Refresh.Request(MeasurementRefreshScope{
				GroupIDs:        autoSyncIDs,
				SyncGroupIDs:    autoSyncIDs,
				SubscriptionIDs: autoSyncIDs,
			}, false)
		}
		rt.Refresh.Idle()
		rt.mu.Lock()
		if rt.closed {
			rt.mu.Unlock()
			return errors.New("Mobile service is closed")
		}
		rt.mu.Unlock()
		if err := rt.IPs.Refresh(ctx); err != nil {
			rt.reportHook("后台维护")
		}
		if _, err := rt.Websites.Run(ctx); err != nil {
			rt.reportHook("后台维护")
		}
		if updateErr != nil {
			rt.reportHook("后台维护")
		}
		return nil
	}, func() bool {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return !rt.closed
	})
}

// Close：关闭装配（监听器/服务/下游）。
func (rt *ServiceRuntime) Close() {
	rt.mu.Lock()
	if rt.closed {
		rt.mu.Unlock()
		return
	}
	rt.closed = true
	rt.mu.Unlock()
	rt.closePartial()
}

func (rt *ServiceRuntime) closePartial() {
	rt.mu.Lock()
	closed := true
	rt.closed = closed
	closers := rt.closers
	detach := rt.detachFns
	rt.closers = nil
	rt.detachFns = nil
	rt.mu.Unlock()
	rt.Refresh.Close()
	rt.Updates.Close()
	if rt.Backups != nil {
		rt.Backups.Close()
	}
	rt.Nodes.Close()
	if rt.Service != nil {
		rt.Service.Close()
	}
	for _, handle := range detach {
		_ = handle.Remove()
	}
	for _, off := range closers {
		off()
	}
	if rt.Websites != nil {
		rt.Websites.Close()
	}
	if rt.IPs != nil {
		rt.IPs.Close()
	}
	if rt.Live != nil {
		_ = rt.Live.Close()
	}
}
