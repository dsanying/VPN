// Package orchestrator 移植 ProxyManager 的「业务编排」语义：配置变更决策、启动前坏配置门禁、
// dependency 修复重试、selector 热切换与精准断连。它不管进程——内核由嵌入式的 Kernel 托管。
//
// 输入配置保留为 JSON 对象（map[string]any），而不是强类型 struct：TS 侧的 undefined/缺失键
// 会影响 stableStringify 等价判定，map 是唯一不丢失该语义的表达。
package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Config 是一份用户配置的规范化 JSON 对象视图。ParseConfig 会深拷贝输入，之后不会被调用方意外改写。
type Config struct {
	Raw map[string]any
}

// ParseConfig 接受 map[string]any、[]byte JSON、string JSON，或任意可 JSON 序列化的 struct。
// 经 JSON round-trip 规范化（键序交给 encoding/json 的稳定 map 序；类型落到 JSON 类型域）。
func ParseConfig(input any) (*Config, error) {
	if c, ok := input.(*Config); ok {
		if c == nil {
			return nil, errors.New("nil config")
		}
		return &Config{Raw: deepCopyMap(c.Raw)}, nil
	}
	var data []byte
	var err error
	switch v := input.(type) {
	case []byte:
		data = append([]byte(nil), v...)
	case string:
		data = []byte(v)
	case map[string]any:
		data, err = json.Marshal(v)
	default:
		data, err = json.Marshal(input)
	}
	if err != nil {
		return nil, fmt.Errorf("用户配置序列化失败: %w", err)
	}
	var raw any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("用户配置解析失败: %w", err)
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("用户配置必须是 JSON 对象")
	}
	return &Config{Raw: m}, nil
}

func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	b, err := json.Marshal(m)
	if err != nil {
		// ParseConfig 已保证 JSON 类型域；这里理论不可达。保守返回空拷贝也不允许共享原 map。
		return map[string]any{}
	}
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return map[string]any{}
	}
	return out
}

// Clone 返回深拷贝。
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	return &Config{Raw: deepCopyMap(c.Raw)}
}

// InvalidNodeInfo：启动门禁剔除节点（会话态；reason 与 TS 文案保持一致）。
type InvalidNodeInfo struct {
	ID     string `json:"id"`
	Tag    string `json:"tag"`
	Reason string `json:"reason"`
}

// RuleTarget：启动生成侧 rule-sel 映射。
type RuleTarget struct {
	SelectorTag string `json:"selectorTag"`
	MemberTag   string `json:"memberTag"`
}

// BuildResult 是配置生成层（desktop/generator）的编排所需产出。
type BuildResult struct {
	Config        map[string]any
	IDToTagMap    map[string]string
	RuleTargetMap map[string]RuleTarget
	// InvalidNodes 是生成期 detour 死引用预校验等已剔除节点；与 check 门禁合并曝光。
	InvalidNodes []InvalidNodeInfo
	// CustomRuleFilesDegraded 表示外化规则文件未落盘、配置已 inline 降级。
	CustomRuleFilesDegraded bool
}

// Builder 由宿主注入（desktop.GenerateSingBoxConfig 的适配器或测试桩）。
type Builder interface {
	Build(ctx context.Context, config *Config) (*BuildResult, error)
}

type BuilderFunc func(ctx context.Context, config *Config) (*BuildResult, error)

func (f BuilderFunc) Build(ctx context.Context, config *Config) (*BuildResult, error) {
	return f(ctx, config)
}

// CheckFunc：启动前配置校验。err=nil 表示通过；FailOpen=true 表示校验器自身不可用/超时，
// 门禁跳过但不阻断启动。stderr 为空时用 err.Error()。
type CheckFunc func(ctx context.Context, config map[string]any) (stderr string, failOpen bool, err error)

// Kernel 是嵌入式内核宿主的最小接口。Start 应具有 runtime.Start 的热替换语义：
// 新实例未成功前不得破坏旧实例；成功后原子接管。
type Kernel interface {
	Start(ctx context.Context, config map[string]any) error
	Stop(ctx context.Context) error
}

// SelectorControl 是 sing-box 1.14 管理 API 的 selector 面。
type SelectorControl interface {
	SelectOutbound(ctx context.Context, selectorTag, memberTag string) error
}

// Connection 是管理 API 连接表的一帧（编排只消费这些字段）。
type Connection struct {
	ID        string   `json:"id"`
	ChainList []string `json:"chainList"`
	ClosedAt  int64    `json:"closedAt"`
}

// ConnectionControl 是管理 API 的连接面。
type ConnectionControl interface {
	Connections(ctx context.Context) ([]Connection, error)
	CloseConnection(ctx context.Context, id string) error
	CloseAllConnections(ctx context.Context) error
}

// RuleFileSyncer 同步外化规则文件的值（原子重写，内核 fswatch 热加载）。
// 未注入时值变更保守走整核热替换，绝不静默丢值。
type RuleFileSyncer interface {
	SyncCustomRuleFiles(ctx context.Context, config *Config) error
}

// CustomRuleFilePreparer 是启动期外化文件落盘 + 孤儿清扫面（TS writeCustomRuleFiles）。
// 它必须先于 Builder 执行：生成器根据文件是否存在选择 local rule_set 或 inline 降级。
type CustomRuleFilePreparer interface {
	PrepareCustomRuleFiles(ctx context.Context, config *Config) error
}

type RuleFileSyncerFunc func(ctx context.Context, config *Config) error

func (f RuleFileSyncerFunc) SyncCustomRuleFiles(ctx context.Context, config *Config) error {
	return f(ctx, config)
}

// EventType 是编排事件面。payload 保持小而结构化，宿主自行桥接 IPC/通知。
type EventType string

const (
	EventStarted           EventType = "started"
	EventStopped           EventType = "stopped"
	EventError             EventType = "error"
	EventInvalidNodes      EventType = "invalid-nodes"
	EventNodeHotSwitched   EventType = "node-hot-switched"
	EventUnlockInvalidate  EventType = "unlock-invalidate"
	EventMeshLoginFallback EventType = "mesh-login-fallback"
)

type Event struct {
	Type    EventType
	Payload any
}

// Status：嵌入式版本不再有 PID。Running/StartTime/Uptime/CurrentServer 保持 TS 语义。
type Status struct {
	Running       bool           `json:"running"`
	StartTime     time.Time      `json:"startTime,omitempty"`
	UptimeSeconds int64          `json:"uptime,omitempty"`
	Error         string         `json:"error,omitempty"`
	CurrentServer map[string]any `json:"currentServer,omitempty"`
}

// Decision 是 ApplyConfig 的决策输出。
type Decision string

const (
	DecisionStarted          Decision = "started"
	DecisionStopped          Decision = "stopped"
	DecisionNotRunning       Decision = "not-running"
	DecisionNoop             Decision = "noop"
	DecisionHotSwitchGlobal  Decision = "hot-switch-global"
	DecisionHotSwitchRules   Decision = "hot-switch-rules"
	DecisionHotSwitchBoth    Decision = "hot-switch-both"
	DecisionDeferred         Decision = "deferred-unreferenced"
	DecisionRestarted        Decision = "restarted"
	DecisionRestartScheduled Decision = "restart-scheduled" // 保留给需要外部去抖的宿主；本实现默认立即热替换
)

// SelectorPut 是一次管理 API selector 写。
type SelectorPut struct {
	SelectorTag  string `json:"selectorTag"`
	MemberTag    string `json:"memberTag"`
	OldMemberTag string `json:"oldMemberTag,omitempty"`
}

// Outcome 是每次编排调用的可观测结果。
type Outcome struct {
	Decision          Decision          `json:"decision"`
	Puts              []SelectorPut     `json:"puts,omitempty"`
	InvalidNodes      []InvalidNodeInfo `json:"invalidNodes,omitempty"`
	ClosedConnections int               `json:"closedConnections,omitempty"`
	Restarted         bool              `json:"restarted,omitempty"`
	Deferred          bool              `json:"deferred,omitempty"`
}

// PendingNodeChanges：待应用差集（只含未引用 added/modified；removed 按 TS F-2 删除）。
type PendingNodeChanges struct {
	Added    []string `json:"added"`
	Modified []string `json:"modified"`
}
