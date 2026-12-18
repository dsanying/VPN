package business

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/dsanying/shadowvpn-core/config"
)

// ---- portable-client-service.ts 移植：可移植宿主的统一业务分发器 ----
// 线信封与桌面契约一致（通道名同 ipc-channels.ts）。

// IPC 通道名（src/shared/ipc-channels.ts 逐字）。
const (
	ChannelEnterpriseGet             = "enterprise:get"
	ChannelProxyStart                = "proxy:start"
	ChannelProxyStop                 = "proxy:stop"
	ChannelProxyGetStatus            = "proxy:getStatus"
	ChannelProxyRestart              = "proxy:restart"
	ChannelProxyGetPendingChanges    = "proxy:getPendingChanges"
	ChannelProxyApplyPending         = "proxy:applyPendingChanges"
	ChannelConfigGet                 = "config:get"
	ChannelConfigSave                = "config:save"
	ChannelConfigUpdateMode          = "config:updateMode"
	ChannelConfigSetValue            = "config:setValue"
	ChannelServerSwitch              = "server:switch"
	ChannelServerGenerateURL         = "server:generateUrl"
	ChannelServerAdd                 = "server:add"
	ChannelServerAddBulk             = "server:addBulk"
	ChannelLocalImportParse          = "localImport:parse"
	ChannelServerUpdate              = "server:update"
	ChannelServerDelete              = "server:delete"
	ChannelServerDeleteBatch         = "server:deleteBatch"
	ChannelServerGetAll              = "server:getAll"
	ChannelServerMeasurements        = "server:measurements"
	ChannelServerSpeedTest           = "server:speedTest"
	ChannelSubscriptionAdd           = "subscription:add"
	ChannelSubscriptionUpdate        = "subscription:update"
	ChannelSubscriptionDelete        = "subscription:delete"
	ChannelSubscriptionUpdateServers = "subscription:updateServers"
	ChannelSubscriptionMeasurements  = "subscription:measurements"
	ChannelSubscriptionConnectivity  = "subscription:connectivity"
	ChannelSubscriptionPreview       = "subscription:preview"
	ChannelSubscriptionReorder       = "subscription:reorder"
	ChannelGroupReorder              = "group:reorder"
	ChannelNodeGroupAdd              = "nodeGroup:add"
	ChannelNodeGroupRename           = "nodeGroup:rename"
	ChannelNodeGroupDelete           = "nodeGroup:delete"
	ChannelRulesGetAll               = "rules:getAll"
	ChannelRulesAdd                  = "rules:add"
	ChannelRulesUpdate               = "rules:update"
	ChannelRulesDelete               = "rules:delete"
	ChannelRulesReorder              = "rules:reorder"
	ChannelLogsGet                   = "logs:get"
	ChannelLogsClear                 = "logs:clear"
	ChannelStatsSubscribe            = "stats:subscribe"
	ChannelStatsUnsubscribe          = "stats:unsubscribe"
	ChannelConnectionsClose          = "connections:close"
	ChannelConnectionsCloseAll       = "connections:closeAll"
	ChannelIPInfoGet                 = "ipinfo:get"
	ChannelUnlockRun                 = "unlock:run"
	ChannelUnlockGet                 = "unlock:get"
	ChannelSystemListApplications    = "system:listApplications"
	ChannelVersionGetInfo            = "version:getInfo"
	ChannelUpdateCheck               = "update:check"
	ChannelUpdateInstall             = "update:install"
	ChannelSystemVPNSettings         = "system:vpnSettings"
	ChannelPermissionsStatus         = "permissions:status"
	ChannelPermissionsRequestVPN     = "permissions:requestVpn"
	ChannelPermissionsOpenSettings   = "permissions:openSettings"
	ChannelShellOpenExternal         = "shell:openExternal"
	ChannelBackupExport              = "backup:export"
	ChannelBackupImportPick          = "backup:importPick"
	ChannelBackupImportApply         = "backup:importApply"
	ChannelBackupGetInfo             = "backup:getInfo"
	ChannelDiagnosticExport          = "diagnostic:export"

	EventProxyStarted              = "event:proxyStarted"
	EventProxyStopped              = "event:proxyStopped"
	EventProxyError                = "event:proxyError"
	EventConfigChanged             = "event:configChanged"
	EventLogReceivedBatch          = "event:logReceivedBatch"
	EventStatsUpdated              = "event:statsUpdated"
	EventConnectionsAggregate      = "event:connectionsAggregate"
	EventConnectionsDetail         = "event:connectionsDetail"
	EventIPInfoUpdated             = "event:ipInfoUpdated"
	EventUnlockUpdated             = "event:unlockUpdated"
	EventSpeedTestDetails          = "event:speedTestDetails"
	EventSpeedTestResult           = "event:speedTestResult"
	EventSpeedTestProgress         = "event:speedTestProgress"
	EventSubscriptionMeasurements  = "event:subscriptionMeasurements"
	EventSubscriptionProbeProgress = "event:subscriptionProbeProgress"
	EventUpdateProgress            = "update:progress"
)

// APIResponse：invoke 线信封。
type APIResponse struct {
	Success bool   `json:"success"`
	Data    any    `json:"data,omitempty"`
	Error   string `json:"error,omitempty"`
	Code    string `json:"code,omitempty"`
}

// ClientPorts：客户端服务端口集。原生操作显式供给；不可用命令绝不伪造成功。
type ClientPorts struct {
	Config           *config.ConfigRepository
	Operations       *config.PortableConfigOperations
	Core             *CoreController
	Subscriptions    *SubscriptionManager
	Links            *SubscriptionMeasurements
	Preview          func(url string) SubscriptionPreviewResult
	Applications     func(ctx context.Context) ([]InstalledApplication, error)
	NodeMeasurements func() (any, error)
	SpeedTest        func(ids []string) (any, error)
	Version          func(ctx context.Context) (any, error)
	Logs             func() ([]LogEntry, error)
	ClearLogs        func(ctx context.Context) error
	RecordOperation  func(entry LogEntry) error
	// GenerateURL / ImportParse：导出链/导入解析由各自模块注入（未注入 → 宿主能力缺失）。
	GenerateURL func(server map[string]any) (string, error)
	ImportParse func(text string) (any, error)
	// Commands：原生命令表（更新/备份/权限/诊断等），键 = IPC 通道名。
	Commands map[string]func(ctx context.Context, args any) (any, error)
	// Emit：事件广播到宿主（渲染端订阅层）。ClientService.emit（configChanged/
	// proxyStarted/Stopped/proxyError）必须同时投递到这里，否则宿主永远收不到。
	Emit func(channel string, data any)
}

// ClientService：业务分发器。
type ClientService struct {
	ports ClientPorts

	mu           sync.Mutex
	listeners    map[string]map[int]func(data any)
	nextListener int
	detach       []func()
	initialized  bool
	closed       bool
}

func NewClientService(ports ClientPorts) *ClientService {
	return &ClientService{
		ports:     ports,
		listeners: map[string]map[int]func(data any){},
	}
}

// Initialize：订阅配置/核心事件桥 + 首读 + 核心初始化。
func (s *ClientService) Initialize(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("Client service is closed")
	}
	if s.initialized {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	offConfig := s.ports.Config.Subscribe(func(cfg map[string]any) {
		s.emit(EventConfigChanged, map[string]any{"newValue": cfg})
	})
	var previous CoreStatus
	if snap := s.ports.Core.Snapshot(); true {
		previous = snap
	}
	offCore := s.ports.Core.Subscribe(func(status *CoreStatus) {
		if status.Error != "" && status.Error != previous.Error {
			s.emit(EventProxyError, map[string]any{"message": status.Error})
		}
		if status.Running != previous.Running {
			if status.Running {
				s.emit(EventProxyStarted, map[string]any{})
			} else {
				s.emit(EventProxyStopped, map[string]any{})
			}
		}
		previous = *status
	})
	if _, err := s.ports.Config.Read(); err != nil {
		offConfig()
		offCore()
		return err
	}
	if err := s.ports.Core.Initialize(ctx); err != nil {
		offConfig()
		offCore()
		return err
	}
	s.mu.Lock()
	s.detach = append(s.detach, offConfig, offCore)
	s.initialized = true
	s.mu.Unlock()
	return nil
}

// On：注册事件监听；返回取消函数。
func (s *ClientService) On(channel string, listener func(data any)) func() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return func() {}
	}
	set := s.listeners[channel]
	if set == nil {
		set = map[int]func(data any){}
	}
	id := s.nextListener
	s.nextListener++
	set[id] = listener
	s.listeners[channel] = set
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(set, id)
		if len(set) == 0 {
			delete(s.listeners, channel)
		}
		s.mu.Unlock()
	}
}

// Emit：广播（视图失败不影响已提交工作——Go 侧监听应无 panic，同 TS try 隔离语义）。
// 同时投递宿主 Emit 端口：configChanged / proxyStarted / proxyStopped / proxyError
// 这些 ClientService 事件此前只进了本进程 listeners，宿主桥完全收不到。
func (s *ClientService) Emit(channel string, data any) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	set := s.listeners[channel]
	listeners := make([]func(data any), 0, len(set))
	for _, l := range set {
		listeners = append(listeners, l)
	}
	s.mu.Unlock()
	for _, l := range listeners {
		l(deepClone(data))
	}
	if s.ports.Emit != nil {
		s.ports.Emit(channel, deepClone(data))
	}
}

func (s *ClientService) emit(channel string, data any) {
	s.Emit(channel, data)
}

var readOnlyChannelRe = func() func(string) bool {
	return func(channel string) bool {
		lower := strings.ToLower(channel)
		for _, marker := range []string{":get", ":read", ":is", ":has", ":stateexists", ":measurements"} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
		return false
	}
}()

// Invoke：业务调用——操作日志记录（只读通道仅记失败）。
func (s *ClientService) Invoke(ctx context.Context, channel string, args any) APIResponse {
	traceID := strings.ReplaceAll(randomUUID(), "-", "")
	started := nowMillis()
	readOnly := readOnlyChannelRe(channel)
	record := func(phase, message string) {
		if readOnly && phase != "failure" {
			return
		}
		if s.ports.RecordOperation == nil {
			return
		}
		level := "info"
		if phase == "failure" {
			level = "error"
		}
		_ = s.ports.RecordOperation(LogEntry{
			"timestamp":  isoNow(),
			"level":      level,
			"source":     "Operation",
			"message":    "operation=" + channel + "; phase=" + phase + "; " + message,
			"traceId":    traceID,
			"operation":  channel,
			"phase":      phase,
			"durationMs": float64(nowMillis() - started),
		})
	}
	record("start", "")
	if err := s.Initialize(ctx); err != nil {
		record("failure", err.Error())
		return APIResponse{Success: false, Error: err.Error(), Code: channelErrorCode(channel)}
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		record("failure", "Client service is closed")
		return APIResponse{Success: false, Error: "Client service is closed", Code: channelErrorCode(channel)}
	}
	data, err := s.dispatch(ctx, channel, args)
	if err != nil {
		message := err.Error()
		record("failure", message)
		code := HostErrorCode(err)
		if code == "" {
			code = channelErrorCode(channel)
		}
		return APIResponse{Success: false, Error: message, Code: code}
	}
	failed := false
	if m, ok := data.(map[string]any); ok {
		if success, present := m["success"].(bool); present && !success {
			failed = true
		}
		if errVal, present := m["error"]; present && errVal != nil && errVal != "" {
			failed = true
		}
	}
	if failed {
		record("failure", "")
	} else {
		record("success", "")
	}
	return APIResponse{Success: true, Data: data}
}

// channelErrorCode：通道 → 错误码兜底（ipc-channels channelErrorCode 近似——按域归类）。
func channelErrorCode(channel string) string {
	switch {
	case strings.HasPrefix(channel, "config:"):
		return "CONFIG_OPERATION_FAILED"
	case strings.HasPrefix(channel, "server:") || strings.HasPrefix(channel, "localImport:"):
		return "SERVER_OPERATION_FAILED"
	case strings.HasPrefix(channel, "subscription:") || strings.HasPrefix(channel, "group:") || strings.HasPrefix(channel, "nodeGroup:"):
		return "SUBSCRIPTION_OPERATION_FAILED"
	case strings.HasPrefix(channel, "rules:"):
		return "RULES_OPERATION_FAILED"
	case strings.HasPrefix(channel, "proxy:"):
		return "PROXY_OPERATION_FAILED"
	case strings.HasPrefix(channel, "backup:"):
		return "BACKUP_OPERATION_FAILED"
	case strings.HasPrefix(channel, "update:"):
		return "UPDATE_OPERATION_FAILED"
	case strings.HasPrefix(channel, "stats:") || strings.HasPrefix(channel, "connections:"):
		return "STATS_OPERATION_FAILED"
	default:
		return "OPERATION_FAILED"
	}
}

func errHostCapability() error {
	return &CodedError{Code: "HOST_CAPABILITY_UNAVAILABLE", Message: "当前平台尚未提供此操作"}
}

// dispatch：通道分发。
func (s *ClientService) dispatch(ctx context.Context, channel string, args any) (any, error) {
	input, _ := args.(map[string]any)
	if input == nil {
		input = map[string]any{}
	}
	cfg := s.ports.Config
	ops := s.ports.Operations

	switch channel {
	case ChannelEnterpriseGet:
		return map[string]any{
			"profiles":  []any{},
			"session":   map[string]any{"state": "idle"},
			"supported": false,
		}, nil
	case ChannelConfigGet:
		return cfg.Read()
	case ChannelConfigSave:
		doc, _ := args.(map[string]any)
		return nil, ops.Save(doc)
	case ChannelConfigSetValue:
		return nil, ops.SetValue(asStr(input["key"]), input["value"])
	case ChannelConfigUpdateMode:
		return nil, ops.SetValue("proxyMode", input["mode"])
	case ChannelServerGetAll:
		saved, err := cfg.Read()
		if err != nil {
			return nil, err
		}
		return saved["servers"], nil
	case ChannelServerAdd:
		server, _ := args.(map[string]any)
		added, err := ops.AddServers([]map[string]any{server})
		if err != nil {
			return nil, err
		}
		if len(added) == 0 {
			return nil, errors.New("No server added")
		}
		return added[0], nil
	case ChannelServerAddBulk:
		var servers []map[string]any
		if arr, ok := input["servers"].([]any); ok {
			for _, raw := range arr {
				if m, ok := asMap(raw); ok {
					servers = append(servers, m)
				}
			}
		}
		added, err := ops.AddServers(servers)
		if err != nil {
			return nil, err
		}
		return map[string]any{"added": float64(len(added))}, nil
	case ChannelServerUpdate:
		server, _ := args.(map[string]any)
		return nil, ops.UpdateServer(server)
	case ChannelServerDelete:
		_, err := ops.DeleteServers([]string{asStr(input["serverId"])}, input["fallbackSelectedId"])
		return nil, err
	case ChannelServerDeleteBatch:
		var ids []string
		if arr, ok := input["serverIds"].([]any); ok {
			for _, raw := range arr {
				ids = append(ids, asStr(raw))
			}
		}
		return ops.DeleteServers(ids, input["fallbackSelectedId"])
	case ChannelServerSwitch:
		return nil, ops.SwitchServer(asStr(input["serverId"]))
	case ChannelServerMeasurements:
		return s.ports.NodeMeasurements()
	case ChannelServerSpeedTest:
		var ids []string
		if arr, ok := input["serverIds"].([]any); ok {
			for _, raw := range arr {
				ids = append(ids, asStr(raw))
			}
		} else if input["serverIds"] == nil {
			ids = nil
		}
		return s.ports.SpeedTest(ids)
	case ChannelSubscriptionAdd:
		// 契约与桌面一致：客户端发送 { subscription } 包装。
		sub, _ := input["subscription"].(map[string]any)
		return ops.AddSubscription(sub)
	case ChannelSubscriptionUpdate:
		sub, _ := input["subscription"].(map[string]any)
		return nil, ops.UpdateSubscription(sub)
	case ChannelSubscriptionDelete:
		return nil, ops.DeleteSubscription(asStr(input["subscriptionId"]))
	case ChannelSubscriptionUpdateServers:
		return s.ports.Subscriptions.Sync(asStr(input["subscriptionId"]))
	case ChannelSubscriptionConnectivity:
		return s.ports.Links.Check(asStr(input["subscriptionId"]))
	case ChannelSubscriptionMeasurements:
		return s.ports.Links.Read()
	case ChannelSubscriptionPreview:
		return s.ports.Preview(asStr(input["url"])), nil
	case ChannelLocalImportParse:
		if s.ports.ImportParse == nil {
			return nil, errHostCapability()
		}
		return s.ports.ImportParse(asStr(input["text"]))
	case ChannelRulesGetAll:
		saved, err := cfg.Read()
		if err != nil {
			return nil, err
		}
		return saved["customRules"], nil
	case ChannelRulesAdd:
		rule, _ := args.(map[string]any)
		return ops.AddRule(rule)
	case ChannelRulesUpdate:
		rule, _ := args.(map[string]any)
		return nil, ops.UpdateRule(rule)
	case ChannelRulesDelete:
		return nil, ops.DeleteRule(asStr(input["ruleId"]))
	case ChannelRulesReorder:
		return nil, ops.ReorderRules(stringList(input["orderedIds"]))
	case ChannelSubscriptionReorder, ChannelGroupReorder:
		return nil, ops.ReorderGroups(input["orderedIds"])
	case ChannelNodeGroupAdd:
		return ops.AddGroup(input["name"])
	case ChannelNodeGroupRename:
		return nil, ops.RenameGroup(input["id"], input["name"])
	case ChannelNodeGroupDelete:
		return nil, ops.DeleteGroup(input["id"])
	case ChannelServerGenerateURL:
		if s.ports.GenerateURL == nil {
			return nil, errHostCapability()
		}
		server, _ := input["server"].(map[string]any)
		return s.ports.GenerateURL(server)
	case ChannelProxyStart:
		_, err := s.ports.Core.Start(ctx)
		return nil, err
	case ChannelProxyStop:
		_, err := s.ports.Core.Stop(ctx)
		return nil, err
	case ChannelProxyRestart:
		_, err := s.ports.Core.ApplySaved(ctx)
		return nil, err
	case ChannelProxyGetPendingChanges:
		added, modified, err := s.ports.Core.PendingNodeChanges()
		if err != nil {
			return nil, err
		}
		return map[string]any{"added": added, "modified": modified}, nil
	case ChannelProxyApplyPending:
		_, err := s.ports.Core.ApplySaved(ctx)
		return nil, err
	case ChannelProxyGetStatus:
		state := s.ports.Core.Snapshot()
		saved, err := cfg.Read()
		if err != nil {
			return nil, err
		}
		out := map[string]any{
			"running": state.Running,
			"busy":    state.Busy,
		}
		if state.StartTime != 0 {
			out["startTime"] = isoTime(time.UnixMilli(state.StartTime))
		}
		if state.Uptime != 0 {
			out["uptime"] = state.Uptime
		}
		if state.Error != "" {
			out["error"] = state.Error
		}
		if state.AppliedReceipt != nil {
			out["appliedReceipt"] = state.AppliedReceipt
		}
		if selected := asStr(saved["selectedServerId"]); selected != "" {
			if server := findServer(saved, selected); server != nil {
				out["currentServer"] = server
			}
		}
		return out, nil
	case ChannelVersionGetInfo:
		return s.ports.Version(ctx)
	case ChannelSystemListApplications:
		return s.ports.Applications(ctx)
	case ChannelLogsGet:
		return s.ports.Logs()
	case ChannelLogsClear:
		return nil, s.ports.ClearLogs(ctx)
	default:
		if operation, ok := s.ports.Commands[channel]; ok {
			return operation(ctx, args)
		}
		return nil, errHostCapability()
	}
}

// Close：解绑并关闭下游。
func (s *ClientService) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	detach := s.detach
	s.detach = nil
	s.listeners = map[string]map[int]func(data any){}
	s.mu.Unlock()
	for _, off := range detach {
		off()
	}
	if s.ports.Subscriptions != nil {
		s.ports.Subscriptions.Close()
	}
	if s.ports.Links != nil {
		s.ports.Links.Close()
	}
	if s.ports.Core != nil {
		s.ports.Core.Close()
	}
}
