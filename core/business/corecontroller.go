package business

import (
	"context"
	"errors"
	"regexp"
	"sync"

	"github.com/dsanying/shadowvpn-core/config"
)

// ---- portable-core-controller.ts 移植：命令以原生操作结果落定，无确认计时器/轮询 ----

var digestRe = regexp.MustCompile(`^[a-f0-9]{64}$`)

// CoreController：VPN 核心启停/应用编排。compile 由宿主注入（android-core-config 编译）。
type CoreController struct {
	repository *config.ConfigRepository
	native     CorePort
	compile    func(ctx context.Context, config map[string]any) (string, error)

	mu            sync.Mutex
	state         CoreStatus
	listeners     map[int]func(*CoreStatus)
	nextListener  int
	detach        func()
	initialized   bool
	initializing  bool
	initErr       error
	revision      int
	closed        bool
	appliedConfig string
	appliedNodes  map[string]string
}

func NewCoreController(
	repository *config.ConfigRepository,
	native CorePort,
	compile func(ctx context.Context, config map[string]any) (string, error),
) *CoreController {
	return &CoreController{
		repository:   repository,
		native:       native,
		compile:      compile,
		state:        CoreStatus{},
		listeners:    map[int]func(*CoreStatus){},
		appliedNodes: map[string]string{},
	}
}

func (c *CoreController) Snapshot() CoreStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// Subscribe：注册状态监听；返回取消函数。
func (c *CoreController) Subscribe(listener func(*CoreStatus)) func() {
	c.mu.Lock()
	id := c.nextListener
	c.nextListener++
	c.listeners[id] = listener
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		delete(c.listeners, id)
		c.mu.Unlock()
	}
}

// adoptReceipt：严格形状校验（64 位 hex 摘要 + 节点表）；非法拒收。
func adoptReceiptShape(receipt *AppliedReceipt) bool {
	if receipt == nil || !digestRe.MatchString(receipt.ConfigDigest) || receipt.Nodes == nil {
		return false
	}
	for id, digest := range receipt.Nodes {
		if len(id) == 0 || len(id) > 256 || !digestRe.MatchString(digest) {
			return false
		}
	}
	return true
}

// publish：状态落定（native 推送或命令结果）。非运行态清空应用快照。
func (c *CoreController) publishLocked(status *CoreStatus) {
	if c.closed {
		return
	}
	c.revision++
	c.state = *status
	if !status.Running {
		c.appliedConfig = ""
		c.appliedNodes = map[string]string{}
	} else if status.AppliedReceipt != nil {
		// 原生完成快照原子携带回执（含外部重载）。
		if adoptReceiptShape(status.AppliedReceipt) {
			c.appliedConfig = status.AppliedReceipt.ConfigDigest
			c.appliedNodes = map[string]string{}
			for id, digest := range status.AppliedReceipt.Nodes {
				c.appliedNodes[id] = digest
			}
		} else {
			c.appliedConfig = ""
			c.appliedNodes = map[string]string{}
		}
	}
	listeners := make([]func(*CoreStatus), 0, len(c.listeners))
	for _, l := range c.listeners {
		listeners = append(listeners, l)
	}
	snapshot := c.state
	// 监听回调不持锁（视图失败不能破坏原生命令）；Go 无 try 隔离必要——panic 由宿主层面约束。
	go func() {
		for _, l := range listeners {
			l(&snapshot)
		}
	}()
}

// Initialize：订阅原生状态推送 + 首读状态 + 运行中无应用快照时取回执。
func (c *CoreController) Initialize(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.initializeLocked(ctx)
}

// initializeLocked：调用方必须持有 c.mu（命令串行链天然满足；初始化期间原生调用
// 在同一串行面内，与 TS promise 链语义等价）。
func (c *CoreController) initializeLocked(ctx context.Context) error {
	if c.closed {
		return errors.New("Core controller is closed")
	}
	if c.initialized {
		return nil
	}
	detach, err := c.native.SubscribeStatus(ctx, func(status *CoreStatus) {
		// 宿主监听回调可能同步触发（java bridge 在订阅线程直接回调），
		// 而本函数持有 c.mu——同步进入 publishLocked 会自死锁。
		// TS 原语义经 promise 链异步派发；这里以 goroutine 等价异步化。
		go func(status *CoreStatus) {
			c.mu.Lock()
			c.publishLocked(status)
			c.mu.Unlock()
		}(status)
	})
	if err != nil {
		return err
	}
	if c.closed {
		detach()
		return errors.New("Core controller is closed")
	}
	c.detach = detach
	revision := c.revision

	status, err := c.native.Status(ctx)
	if err != nil {
		if c.detach != nil {
			c.detach()
			c.detach = nil
		}
		return err
	}
	if revision == c.revision && !c.closed {
		c.publishLocked(status)
	}
	receiptRevision := c.revision

	if c.state.Running && c.appliedConfig == "" {
		if receipt, err := c.native.AppliedReceipt(ctx); err == nil && receipt != nil {
			if !c.closed && c.state.Running && receiptRevision == c.revision {
				if adoptReceiptShape(receipt) {
					c.appliedConfig = receipt.ConfigDigest
					c.appliedNodes = map[string]string{}
					for id, digest := range receipt.Nodes {
						c.appliedNodes[id] = digest
					}
				}
			}
		}
	}
	c.initialized = true
	return nil
}

// startSaved：串行操作内读最新配置，绝不用陈旧草稿。
func (c *CoreController) startSaved(ctx context.Context, onlyIfChanged bool) (*CoreStatus, error) {
	saved, err := c.repository.Read()
	if err != nil {
		return nil, err
	}
	compiled, err := c.compile(ctx, saved)
	if err != nil {
		return nil, err
	}
	digest := sha256Hex(compiled)
	if onlyIfChanged && c.state.Running && c.state.Error == "" && c.appliedConfig == digest {
		snapshot := c.state
		return &snapshot, nil
	}
	nodes := map[string]string{}
	for _, node := range serverList(saved) {
		nodes[asStr(node["id"])] = sha256Hex(NodeMeasurementIdentity(node, ""))
	}
	if err := c.native.CheckConfig(ctx, compiled); err != nil {
		return nil, err
	}
	status, err := c.native.Start(ctx, compiled, nodes)
	if err != nil {
		return nil, err
	}
	c.publishLocked(status)
	if !status.Running || status.Busy || status.Error != "" {
		message := status.Error
		if message == "" {
			message = "VPN did not start"
		}
		return nil, errors.New(message)
	}
	c.appliedConfig = digest
	c.appliedNodes = nodes
	snapshot := c.state
	return &snapshot, nil
}

// command：串行化操作（TS promise 链 → mutex）。
func (c *CoreController) command(ctx context.Context, action func() (*CoreStatus, error)) (*CoreStatus, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.initializeLocked(ctx); err != nil {
		return nil, err
	}
	if c.closed {
		return nil, errors.New("Core controller is closed")
	}
	return action()
}

func (c *CoreController) Start(ctx context.Context) (*CoreStatus, error) {
	return c.command(ctx, func() (*CoreStatus, error) {
		return c.startSaved(ctx, false)
	})
}

func (c *CoreController) Stop(ctx context.Context) (*CoreStatus, error) {
	return c.command(ctx, func() (*CoreStatus, error) {
		status, err := c.native.Stop(ctx)
		if err != nil {
			return nil, err
		}
		c.publishLocked(status)
		if status.Running || status.Busy || status.Error != "" {
			message := status.Error
			if message == "" {
				message = "VPN did not stop"
			}
			return nil, errors.New(message)
		}
		snapshot := c.state
		return &snapshot, nil
	})
}

// ApplySaved：运行中应用最新配置（仅变化时重启）；未运行直接落定。
func (c *CoreController) ApplySaved(ctx context.Context) (*CoreStatus, error) {
	return c.command(ctx, func() (*CoreStatus, error) {
		if c.state.Running {
			return c.startSaved(ctx, true)
		}
		snapshot := c.state
		return &snapshot, nil
	})
}

// PendingNodeChanges：运行中节点的 added/modified（按传输指纹对比应用快照）。
func (c *CoreController) PendingNodeChanges() (added, modified []string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	added = []string{}
	modified = []string{}
	if !c.state.Running || c.appliedConfig == "" {
		return added, modified, nil
	}
	saved, err := c.repository.Read()
	if err != nil {
		return nil, nil, err
	}
	for _, node := range serverList(saved) {
		id := asStr(node["id"])
		previous, present := c.appliedNodes[id]
		if !present {
			added = append(added, id)
		} else if previous != sha256Hex(NodeMeasurementIdentity(node, "")) {
			modified = append(modified, id)
		}
	}
	return added, modified, nil
}

// Close：解注册并清空监听。
func (c *CoreController) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.detach != nil {
		c.detach()
		c.detach = nil
	}
	c.listeners = map[int]func(*CoreStatus){}
}
