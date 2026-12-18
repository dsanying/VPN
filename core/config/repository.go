package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
)

// ---- config-repository.ts 移植：串行化变更、持久化成功后才发布 ----

// DocumentStore 配置文档存取。TS 侧 read 返回 string|null——Go 用 found 区分「无文档」。
type DocumentStore interface {
	ReadDocument(name string) (content string, found bool, err error)
	WriteDocument(name, content string) error
}

// ErrorCoder：携带错误码的错误（CONFIG_WRITE_CONFLICT 等）。
type ErrorCoder interface {
	error
	ErrorCode() string
}

func errorCode(err error) string {
	var coder ErrorCoder
	if errors.As(err, &coder) {
		return coder.ErrorCode()
	}
	return ""
}

func deepEqual(a, b any) bool {
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for k, x := range av {
			y, ok := bv[k]
			if !ok || !deepEqual(x, y) {
				return false
			}
		}
		return true
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !deepEqual(av[i], bv[i]) {
				return false
			}
		}
		return true
	default:
		return a == b
	}
}

// ConfigRepository：TS ConfigRepository 的 Go 等价（promise 串行链 → mutex 串行，语义等价：
// 任一时刻至多一个 load/update 在执行，失败不破坏后续操作）。
type ConfigRepository struct {
	mu           sync.Mutex
	store        DocumentStore
	initialize   func() map[string]any
	migrate      func(config map[string]any)
	hostPolicy   func(config map[string]any)
	current      map[string]any
	listeners    map[int]func(config map[string]any)
	nextListener int
}

func NewConfigRepository(
	store DocumentStore,
	initialize func() map[string]any,
	migrate func(config map[string]any),
	hostPolicy func(config map[string]any),
) *ConfigRepository {
	// migrate/hostPolicy 允许缺省：移动端/测试不迁移旧配置，但 Update 路径
	// 也会调用 migrate——nil 会导致每次配置写入 panic。
	if migrate == nil {
		migrate = func(map[string]any) {}
	}
	if hostPolicy == nil {
		hostPolicy = func(map[string]any) {}
	}
	return &ConfigRepository{
		store:      store,
		initialize: initialize,
		migrate:    migrate,
		hostPolicy: hostPolicy,
		listeners:  map[int]func(config map[string]any){},
	}
}

func (r *ConfigRepository) validate(config map[string]any) error {
	if config == nil {
		return errors.New("Invalid stored configuration")
	}
	servers, serversOK := config["servers"].([]any)
	_, rulesOK := config["customRules"].([]any)
	if !serversOK || !rulesOK {
		return errors.New("Invalid stored configuration")
	}
	ids := make([]string, 0, len(servers))
	for _, srv := range servers {
		if m, ok := asMap(srv); ok {
			id, _ := m["id"].(string)
			ids = append(ids, id)
		} else {
			ids = append(ids, "")
		}
	}
	seen := map[string]bool{}
	dup := false
	for _, id := range ids {
		if id == "" || seen[id] {
			dup = true
			break
		}
		seen[id] = true
	}
	// TS：任一 id 非 string/空串，或集合大小不等（重复）→ 同一错误
	if dup {
		return errors.New("Invalid or duplicate server identity")
	}
	sel, selPresent := config["selectedServerId"]
	selIsNull := selPresent && sel == nil
	if !selIsNull && !isDirectSelection(sel) {
		selStr, isStr := sel.(string)
		if !isStr || !seen[selStr] {
			return errors.New("Selected server does not exist")
		}
	}
	mode, _ := config["proxyMode"].(string)
	if mode != "global" && mode != "smart" && mode != "direct" {
		return errors.New("Invalid routing mode")
	}
	return nil
}

func (r *ConfigRepository) persist(config map[string]any) error {
	document := map[string]any{"schema": float64(1), "value": config}
	raw, err := json.Marshal(document)
	if err != nil {
		return err
	}
	return r.store.WriteDocument("config", string(raw))
}

// 调用方须持锁。
func (r *ConfigRepository) load() (map[string]any, error) {
	if r.current != nil {
		return r.current, nil
	}
	content, found, err := r.store.ReadDocument("config")
	if err != nil {
		return nil, err
	}
	var config map[string]any
	if !found {
		config = r.initialize()
	} else {
		var document any
		if err := json.Unmarshal([]byte(content), &document); err != nil {
			return nil, err
		}
		docMap, ok := document.(map[string]any)
		if !ok || docMap["schema"] != float64(1) {
			return nil, errors.New("Unsupported configuration schema")
		}
		value, ok := docMap["value"].(map[string]any)
		if !ok {
			// TS 不校验 value 形态，直接交 this.validate → 'Invalid stored configuration'
			return nil, errors.New("Invalid stored configuration")
		}
		config = value
		if err := r.validate(config); err != nil {
			return nil, err
		}
	}
	before := deepClone(config)
	if r.migrate != nil {
		r.migrate(config)
	}
	if err := ValidateUserConfig(config, noopLog); err != nil {
		return nil, err
	}
	r.hostPolicy(config)
	if err := r.validate(config); err != nil {
		return nil, err
	}
	if !found || !deepEqual(config, before) {
		if err := r.persist(config); err != nil {
			return nil, err
		}
	}
	r.current = cloneMap(config)
	return r.current, nil
}

// Read：读取当前配置（深拷贝）。
func (r *ConfigRepository) Read() (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	config, err := r.load()
	if err != nil {
		return nil, err
	}
	return cloneMap(config), nil
}

// Update：mutation 原地变更 draft；返回替代 map 则以替代者为准（TS mutation 返回值 ?? draft）。
// mutation 返回 error 等价 TS mutation throw：校验/持久化全程跳过、什么都不写盘。
// 持久化成功后才发布 listeners；写冲突（CONFIG_WRITE_CONFLICT）作废旧缓存。
func (r *ConfigRepository) Update(mutation func(draft map[string]any) (map[string]any, error)) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	base, err := r.load()
	if err != nil {
		return nil, err
	}
	draft := cloneMap(base)
	next, merr := mutation(draft)
	if merr != nil {
		return nil, merr
	}
	if next != nil {
		draft = next
	}
	if err := r.validate(draft); err != nil {
		return nil, err
	}
	r.migrate(draft)
	if err := ValidateUserConfig(draft, noopLog); err != nil {
		return nil, err
	}
	r.hostPolicy(draft)
	if err := r.validate(draft); err != nil {
		return nil, err
	}
	if err := r.persist(draft); err != nil {
		if errorCode(err) == "CONFIG_WRITE_CONFLICT" {
			r.current = nil
		}
		return nil, err
	}
	r.current = cloneMap(draft)
	for _, listener := range r.listeners {
		func() {
			defer func() { _ = recover() }()
			listener(cloneMap(draft))
		}()
	}
	return cloneMap(draft), nil
}

// Subscribe：注册变更监听；返回取消函数。
func (r *ConfigRepository) Subscribe(listener func(config map[string]any)) func() {
	r.mu.Lock()
	id := r.nextListener
	r.nextListener++
	r.listeners[id] = listener
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.listeners, id)
		r.mu.Unlock()
	}
}

var _ = fmt.Sprintf
