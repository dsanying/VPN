package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/dsanying/shadowvpn-core/orchestrator"
	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/trafficcontrol"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/experimental/cachefile"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/logger"
	"github.com/sagernet/sing/service"

	"github.com/gofrs/uuid/v5"
)

// EmbeddedKernel 是 orchestrator.Kernel 的 sing-box 库内嵌实现。
// Start 先完整建成新实例再接替旧实例；固定监听端口通过 reuse_addr 允许毫秒级并存。
type EmbeddedKernel struct {
	mu      sync.RWMutex
	current *embeddedInstance
	cache   *embeddedCache
}

var (
	_ orchestrator.Kernel            = (*EmbeddedKernel)(nil)
	_ orchestrator.SelectorControl   = (*EmbeddedKernel)(nil)
	_ orchestrator.ConnectionControl = (*EmbeddedKernel)(nil)
)

type embeddedInstance struct {
	box         *box.Box
	tracker     *trafficcontrol.Manager
	ownsTracker bool
	cache       *embeddedCache
}

type embeddedCache struct {
	key     string
	service *cachefile.CacheFile
	scope   *adapter.Scope // 数据库关闭挂在 scope 清理链（1.14.3 起无独立 Close）
	refs    int
}

type embeddedCacheSpec struct {
	key     string
	options option.CacheFileOptions
}

func NewEmbeddedKernel() *EmbeddedKernel {
	return &EmbeddedKernel{}
}

// Start 消费已生成的 sing-box 配置。输入不会被改写；热替换失败时旧实例保持运行。
func (k *EmbeddedKernel) Start(ctx context.Context, config map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg, err := cloneGeneratedConfig(config)
	if err != nil {
		return err
	}
	enableListenReuse(cfg)

	k.mu.Lock()
	defer k.mu.Unlock()
	inst, err := k.newInstanceLocked(cfg)
	if err != nil {
		return err
	}
	if err := inst.box.Start(); err != nil {
		// box.Start 失败时已自行关闭半成品；这里只释放本实例额外持有的共享 cache 引用。
		k.releaseCacheLocked(inst.cache)
		return fmt.Errorf("内核启动失败: %w", err)
	}
	prev := k.current
	k.current = inst
	k.cache = inst.cache
	if prev != nil {
		prev.box.Close()
		k.releaseCacheLocked(prev.cache)
	}
	return nil
}

// closeInstance 关闭内核实例。1.14.3 的 listener Close 在存在已处理过入站连接时
// 会以 "use of closed network connection" 报重复关闭（上游 close 顺序噪音，连接
// 处理路径与关闭路径对同一 listener 的竞争），功能无损；剥出该类错误，其余照常返回。
func (k *EmbeddedKernel) closeInstance(inst *embeddedInstance) error {
	err := inst.box.Close()
	if err != nil && strings.Contains(err.Error(), "use of closed network connection") {
		return nil
	}
	return err
}

// Stop 停止当前实例；无实例时为 no-op。
func (k *EmbeddedKernel) Stop(context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	inst := k.current
	k.current = nil
	if inst == nil {
		return nil
	}
	err := k.closeInstance(inst)
	k.releaseCacheLocked(inst.cache)
	return err
}

// Running 报告当前是否有已接管实例。
func (k *EmbeddedKernel) Running() bool {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.current != nil
}

// SelectOutbound 直接调用 selector outbound 的库内 SelectOutbound。
// 1.14 的 adapter.OutboundGroup 只暴露 Now/All；写方法在 concrete selector 上。
func (k *EmbeddedKernel) SelectOutbound(ctx context.Context, selectorTag, memberTag string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	inst := k.instance()
	if inst == nil {
		return errors.New("内核未运行")
	}
	outbound, loaded := inst.box.Outbound().Outbound(selectorTag)
	if !loaded {
		return fmt.Errorf("selector 不存在: %s", selectorTag)
	}
	selector, ok := outbound.(interface{ SelectOutbound(string) bool })
	if !ok {
		return fmt.Errorf("出站不是 selector: %s", selectorTag)
	}
	if !selector.SelectOutbound(memberTag) {
		return fmt.Errorf("selector %s 不存在成员: %s", selectorTag, memberTag)
	}
	return nil
}

// Connections 返回流量跟踪器中的活动连接（与 clash API /connections 同一数据源）。
func (k *EmbeddedKernel) Connections(ctx context.Context) ([]orchestrator.Connection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	inst := k.instance()
	if inst == nil {
		return nil, errors.New("内核未运行")
	}
	metadataList := inst.tracker.Connections()
	out := make([]orchestrator.Connection, 0, len(metadataList))
	for _, metadata := range metadataList {
		if metadata == nil || metadata.OutboundType == C.TypeDNS {
			continue
		}
		closedAt := int64(0)
		if !metadata.ClosedAt.IsZero() {
			closedAt = metadata.ClosedAt.UnixMilli()
		}
		out = append(out, orchestrator.Connection{
			ID:        metadata.ID.String(),
			ChainList: append([]string(nil), metadata.Chain...),
			ClosedAt:  closedAt,
		})
	}
	return out, nil
}

// CloseConnection 关闭单条连接。与 clash API 相同，未知/非法 id 是 no-op。
func (k *EmbeddedKernel) CloseConnection(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	inst := k.instance()
	if inst == nil {
		return errors.New("内核未运行")
	}
	target := inst.tracker.Connection(uuid.FromStringOrNil(id))
	if target == nil {
		return nil
	}
	return target.Close()
}

// CloseAllConnections 关闭全部活动连接并重置网络栈（clash API DELETE /connections 语义）。
func (k *EmbeddedKernel) CloseAllConnections(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	inst := k.instance()
	if inst == nil {
		return errors.New("内核未运行")
	}
	inst.tracker.CloseAllConnections()
	inst.box.Network().ResetNetwork(ctx)
	return nil
}

func (k *EmbeddedKernel) instance() *embeddedInstance {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.current
}

func (k *EmbeddedKernel) newInstanceLocked(cfg map[string]any) (*embeddedInstance, error) {
	cacheSpec := detachSharedCacheFile(cfg)
	cache, err := k.acquireCacheLocked(cacheSpec)
	if err != nil {
		return nil, err
	}
	base := context.Background()
	if cache != nil {
		base = service.ContextWith[adapter.CacheFile](base, cache.service)
	}
	inst, instCtx, err := instantiateWithContext(base, cfg)
	if err != nil {
		k.releaseCacheLocked(cache)
		return nil, err
	}

	tracker := service.PtrFromContext[trafficcontrol.Manager](instCtx)
	ownsTracker := false
	if tracker == nil {
		// 无 API service / clash API 时 box 不会建 traffic manager；库内追加一个等价 tracker。
		tracker = trafficcontrol.NewManager(inst.Outbound())
		inst.Router().AppendTracker(tracker)
		// 1.14.3 起生命周期由 service 树托管（box.Close 级联），无独立 Close。
		service.MustRegisterPtr(instCtx, tracker)
		ownsTracker = true
	}
	return &embeddedInstance{box: inst, tracker: tracker, ownsTracker: ownsTracker, cache: cache}, nil
}

func (k *EmbeddedKernel) acquireCacheLocked(spec *embeddedCacheSpec) (*embeddedCache, error) {
	if spec == nil {
		return nil, nil
	}
	if k.cache != nil && k.cache.key == spec.key {
		k.cache.refs++
		return k.cache, nil
	}
	service := cachefile.New(context.Background(), logger.NOP(), spec.options)
	// 1.14.3: CacheFile 的数据库关闭挂在 Scope 清理链上；独立实例用自有 scope。
	scope := adapter.NewScope(context.Background(), logger.NOP())
	if err := service.Start(adapter.StartStateInitialize, scope); err != nil {
		return nil, fmt.Errorf("cache_file 启动失败: %w", err)
	}
	if err := service.Start(adapter.StartStateStart, scope); err != nil {
		scope.Close()
		return nil, fmt.Errorf("cache_file 启动失败: %w", err)
	}
	return &embeddedCache{key: spec.key, service: service, scope: scope, refs: 1}, nil
}

func (k *EmbeddedKernel) releaseCacheLocked(cache *embeddedCache) {
	if cache == nil {
		return
	}
	cache.refs--
	if cache.refs > 0 {
		return
	}
	cache.scope.Close()
	if k.cache == cache {
		k.cache = nil
	}
}

// detachSharedCacheFile 把 cache_file 从 box 私有生命周期改成 EmbeddedKernel 共享生命周期。
// 否则 bbolt 文件锁会让「新实例先启动、旧实例后关闭」在同一 cache.db 上必然失败。
func detachSharedCacheFile(cfg map[string]any) *embeddedCacheSpec {
	experimental, ok := cfg["experimental"].(map[string]any)
	if !ok {
		return nil
	}
	raw, ok := experimental["cache_file"].(map[string]any)
	if !ok {
		return nil
	}
	enabled, _ := raw["enabled"].(bool)
	if !enabled {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var options option.CacheFileOptions
	if err := json.Unmarshal(data, &options); err != nil {
		return nil
	}
	delete(experimental, "cache_file")
	return &embeddedCacheSpec{key: string(data), options: options}
}

func enableListenReuse(cfg map[string]any) {
	// 固定端口的新旧实例在接管瞬间并存；reuse_addr 是让第二次 bind 成立的 sing-box 原生机制。
	for _, key := range []string{"inbounds", "services"} {
		items, ok := cfg[key].([]any)
		if !ok {
			continue
		}
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if _, hasPort := m["listen_port"]; hasPort {
				m["reuse_addr"] = true
			}
		}
	}
}
