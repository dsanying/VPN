package business

import (
	"sync"

	"github.com/dsanying/shadowvpn-core/config"
)

// ---- portable-refresh-coordinator.ts 移植：配置依赖调度，独立于界面与宿主周期唤醒 ----

// RefreshPorts：作用域内依赖工作的宿主端口。
type RefreshPorts struct {
	Sync         func(id string) error
	Connectivity func(id string) error
	Measure      func(ids []string) error
	ApplySaved   func() error
	Cleanup      func() error
	Error        func(operation string, err error)
}

// pendingScope：TS Set 语义——插入去重且保留首见顺序（跨组串行同步顺序可观察）。
type pendingScope struct {
	all           bool
	groups        map[string]bool
	groupsOrder   []string
	sync          map[string]bool
	syncOrder     []string
	nodes         map[string]bool
	nodesOrder    []string
	subscriptions map[string]bool
	subsOrder     []string
	apply         bool
}

func emptyPendingScope() pendingScope {
	return pendingScope{
		groups:        map[string]bool{},
		sync:          map[string]bool{},
		nodes:         map[string]bool{},
		subscriptions: map[string]bool{},
	}
}

func (p *pendingScope) add(set map[string]bool, order *[]string, id string) {
	if !set[id] {
		set[id] = true
		*order = append(*order, id)
	}
}

func (p *pendingScope) addGroup(id string)        { p.add(p.groups, &p.groupsOrder, id) }
func (p *pendingScope) addSync(id string)         { p.add(p.sync, &p.syncOrder, id) }
func (p *pendingScope) addNode(id string)         { p.add(p.nodes, &p.nodesOrder, id) }
func (p *pendingScope) addSubscription(id string) { p.add(p.subscriptions, &p.subsOrder, id) }

// RefreshCoordinator：durable 保存后排队；绝不在订阅提交回调内等待 drain。
type RefreshCoordinator struct {
	config *config.ConfigRepository
	ports  RefreshPorts

	mu        sync.Mutex
	pending   pendingScope
	draining  bool
	drainDone chan struct{}
	syncing   map[string]bool
	closed    bool
}

func NewRefreshCoordinator(repository *config.ConfigRepository, ports RefreshPorts) *RefreshCoordinator {
	// 端口 nil 归一为 no-op：装配缺失不退化为 panic（TS 接口全必传，此处等价兜底）。
	noop := func() error { return nil }
	if ports.Sync == nil {
		ports.Sync = func(string) error { return nil }
	}
	if ports.Connectivity == nil {
		ports.Connectivity = func(string) error { return nil }
	}
	if ports.Measure == nil {
		ports.Measure = func([]string) error { return nil }
	}
	if ports.Cleanup == nil {
		ports.Cleanup = noop
	}
	if ports.ApplySaved == nil {
		ports.ApplySaved = noop
	}
	return &RefreshCoordinator{
		config:  repository,
		ports:   ports,
		pending: emptyPendingScope(),
		syncing: map[string]bool{},
	}
}

// Saved：durable 保存后按 diff 入队。
func (c *RefreshCoordinator) Saved(previous, next map[string]any) {
	c.requestInternal(ChangedMeasurementScope(PortableMeasurementSnapshot(previous), PortableMeasurementSnapshot(next)), true)
}

// SubscriptionCommitted：提交后排队；在飞批次已含该组时只追加 apply 标记。
func (c *RefreshCoordinator) SubscriptionCommitted(id string, restartRequired bool) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if c.syncing[id] {
		// 活跃批次在同步后读取归属，已含该组。
		c.pending.apply = c.pending.apply || restartRequired
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	c.requestInternal(MeasurementRefreshScope{GroupIDs: []string{id}, SubscriptionIDs: []string{id}}, restartRequired)
}

// Request：显式入队一个作用域。
func (c *RefreshCoordinator) Request(scope MeasurementRefreshScope, apply bool) {
	c.requestInternal(scope, apply)
}

func (c *RefreshCoordinator) requestInternal(scope MeasurementRefreshScope, apply bool) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.pending.all = c.pending.all || scope.All
	c.pending.apply = c.pending.apply || apply
	for _, id := range scope.GroupIDs {
		c.pending.addGroup(id)
	}
	for _, id := range scope.SyncGroupIDs {
		c.pending.addSync(id)
	}
	for _, id := range scope.NodeIDs {
		c.pending.addNode(id)
	}
	for _, id := range scope.SubscriptionIDs {
		c.pending.addSubscription(id)
	}
	if !c.draining {
		c.draining = true
		c.drainDone = make(chan struct{})
		done := c.drainDone
		go func() {
			c.drain()
			c.mu.Lock()
			c.draining = false
			c.mu.Unlock()
			close(done)
		}()
	}
	c.mu.Unlock()
}

// Idle：等待当前 drain 轮完成（含 drain 期间新入队的级联）。
func (c *RefreshCoordinator) Idle() {
	for {
		c.mu.Lock()
		if !c.draining {
			c.mu.Unlock()
			return
		}
		done := c.drainDone
		c.mu.Unlock()
		<-done
	}
}

func (c *RefreshCoordinator) hasPendingLocked() bool {
	p := c.pending
	return p.all || p.apply || len(p.groups)+len(p.sync)+len(p.nodes)+len(p.subscriptions) > 0
}

func (c *RefreshCoordinator) safely(operation string, action func() error) {
	if err := action(); err != nil {
		if c.ports.Error != nil {
			c.ports.Error(operation, err)
		}
	}
}

func (c *RefreshCoordinator) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *RefreshCoordinator) drain() {
	for !c.isClosed() {
		c.mu.Lock()
		if !c.hasPendingLocked() {
			c.mu.Unlock()
			return
		}
		scope := c.pending
		c.pending = emptyPendingScope()
		c.mu.Unlock()

		before, err := c.config.Read()
		if err != nil {
			if c.ports.Error != nil {
				c.ports.Error("refresh", err)
			}
			return
		}
		groups := map[string]bool{}
		for _, sub := range subscriptionList(before) {
			groups[asStr(sub["id"])] = true
		}
		var syncIDs []string
		if scope.all {
			for _, sub := range subscriptionList(before) {
				syncIDs = append(syncIDs, asStr(sub["id"]))
			}
		} else {
			for _, id := range scope.syncOrder {
				if groups[id] {
					syncIDs = append(syncIDs, id)
				}
			}
		}
		// 有界串行拉取防 provider 突发；每次成功拉取先于其组探测。
		aborted := false
		for _, id := range syncIDs {
			if c.isClosed() {
				return
			}
			c.mu.Lock()
			c.syncing[id] = true
			c.mu.Unlock()
			scope.addGroup(id)
			scope.addSubscription(id)
			c.safely("subscription:"+id, func() error { return c.ports.Sync(id) })
			c.mu.Lock()
			delete(c.syncing, id)
			c.mu.Unlock()
			if c.isClosed() {
				aborted = true
				break
			}
		}
		if aborted || c.isClosed() {
			return
		}

		saved, err := c.config.Read()
		if err != nil {
			if c.ports.Error != nil {
				c.ports.Error("refresh", err)
			}
			return
		}
		validGroups := map[string]bool{}
		for _, sub := range subscriptionList(saved) {
			validGroups[asStr(sub["id"])] = true
		}
		var nodes []string
		for _, node := range serverList(saved) {
			id := asStr(node["id"])
			subscriptionID := asStr(node["subscriptionId"])
			if scope.all || scope.nodes[id] || (subscriptionID != "" && scope.groups[subscriptionID]) {
				nodes = append(nodes, id)
			}
		}
		var links []string
		if scope.all {
			for _, sub := range subscriptionList(saved) {
				links = append(links, asStr(sub["id"]))
			}
		} else {
			for _, id := range scope.subsOrder {
				if validGroups[id] {
					links = append(links, id)
				}
			}
		}
		c.safely("cleanup", func() error { return c.ports.Cleanup() })
		c.mu.Lock()
		apply := scope.apply || c.pending.apply
		if apply {
			c.pending.apply = false
		}
		c.mu.Unlock()
		if apply {
			c.safely("apply", func() error { return c.ports.ApplySaved() })
		}
		// 连通性检查与独立节点探测可重叠；各探测实现自有界。
		measureDone := make(chan struct{})
		go func() {
			defer close(measureDone)
			if len(nodes) > 0 {
				c.safely("measure", func() error { return c.ports.Measure(nodes) })
			}
		}()
		for _, id := range links {
			if c.isClosed() {
				break
			}
			c.safely("connectivity:"+id, func() error { return c.ports.Connectivity(id) })
		}
		<-measureDone
	}
}

// Close：停止调度并清空待办。
func (c *RefreshCoordinator) Close() {
	c.mu.Lock()
	c.closed = true
	c.pending = emptyPendingScope()
	c.mu.Unlock()
}
