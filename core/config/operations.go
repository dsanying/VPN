package config

import (
	"errors"
	"fmt"
	"sync"
)

// ---- portable-config-operations.ts 移植：先改持久配置，再分发作用域内依赖工作 ----

// PortableConfigEffects 宿主机副作用接口。
type PortableConfigEffects interface {
	Saved(previous, next map[string]any) error
	RemoveServer(server map[string]any) error
	RemoveSubscription(id string)
}

type PortableConfigOperations struct {
	mu         sync.Mutex
	repository *ConfigRepository
	effects    PortableConfigEffects
}

func NewPortableConfigOperations(repository *ConfigRepository, effects PortableConfigEffects) *PortableConfigOperations {
	return &PortableConfigOperations{repository: repository, effects: effects}
}

// change：TS promise 串行链 → mutex 等价。cleanup 在持久化成功后、effects.Saved 之前执行。
func (o *PortableConfigOperations) change(
	mutation func(config map[string]any) (any, error),
	cleanup func(previous, next map[string]any) error,
) (any, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	previous, err := o.repository.Read()
	if err != nil {
		return nil, err
	}
	var value any
	next, err := o.repository.Update(func(draft map[string]any) (map[string]any, error) {
		v, merr := mutation(draft)
		if merr != nil {
			return nil, merr
		}
		value = v
		return nil, nil
	})
	if err != nil {
		return nil, err
	}
	if cleanup != nil {
		if err := cleanup(previous, next); err != nil {
			return nil, err
		}
	}
	if !deepEqual(previous, next) {
		if err := o.effects.Saved(previous, next); err != nil {
			return nil, err
		}
	}
	return value, nil
}

// Save：全量替换配置。
func (o *PortableConfigOperations) Save(config map[string]any) error {
	_, err := o.change(func(draft map[string]any) (any, error) {
		for k := range draft {
			delete(draft, k)
		}
		for k, v := range cloneMap(config) {
			draft[k] = v
		}
		return nil, nil
	}, nil)
	return err
}

var reservedKeys = map[string]bool{"__proto__": true, "constructor": true, "prototype": true}

// SetValue：单键写入；保留键拒绝。
func (o *PortableConfigOperations) SetValue(key string, value any) error {
	if reservedKeys[key] {
		return errors.New("Invalid configuration key")
	}
	_, err := o.change(func(draft map[string]any) (any, error) {
		draft[key] = deepClone(value)
		return nil, nil
	}, nil)
	return err
}

// AddServers：批量导入节点——新身份、剥外来归属。
func (o *PortableConfigOperations) AddServers(servers []map[string]any) ([]map[string]any, error) {
	if len(servers) == 0 {
		return []map[string]any{}, nil
	}
	v, err := o.change(func(draft map[string]any) (any, error) {
		now := nowISO()
		added := make([]map[string]any, 0, len(servers))
		for _, source := range servers {
			node, nerr := NormalizeNewServer(source, now)
			if nerr != nil {
				return nil, nerr
			}
			added = append(added, node)
		}
		arr, _ := draft["servers"].([]any)
		for _, node := range added {
			arr = append(arr, node)
		}
		draft["servers"] = arr
		return added, nil
	}, nil)
	if err != nil {
		return nil, err
	}
	return v.([]map[string]any), nil
}

// UpdateServer：编辑节点；不完整节点拒绝。subscriptionId/createdAt 以库存为准。
func (o *PortableConfigOperations) UpdateServer(server map[string]any) error {
	if !IsServerComplete(server) {
		return errors.New("Incomplete node configuration")
	}
	_, err := o.change(func(draft map[string]any) (any, error) {
		servers, _ := draft["servers"].([]any)
		index := -1
		for i, srv := range servers {
			if m, ok := asMap(srv); ok && m["id"] == server["id"] {
				index = i
				break
			}
		}
		if index < 0 {
			return nil, errors.New("Node not found")
		}
		previous := servers[index].(map[string]any)
		next := cloneMap(server)
		if v, ok := previous["subscriptionId"]; ok {
			next["subscriptionId"] = v
		} else {
			delete(next, "subscriptionId")
		}
		next["createdAt"] = previous["createdAt"]
		next["updatedAt"] = nowISO()
		servers[index] = next
		draft["servers"] = servers
		return nil, nil
	}, nil)
	return err
}

// DeleteServers：删除节点；选中兜底 direct/回退、悬空规则禁用、副作用清理。
func (o *PortableConfigOperations) DeleteServers(ids []string, fallback any) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	removed := map[string]bool{}
	for _, id := range ids {
		removed[id] = true
	}
	v, err := o.change(func(draft map[string]any) (any, error) {
		servers, _ := draft["servers"].([]any)
		count := 0
		for _, srv := range servers {
			if m, ok := asMap(srv); ok {
				if id, ok := m["id"].(string); ok && removed[id] {
					count++
				}
			}
		}
		if count != len(removed) {
			return nil, errors.New("Node not found")
		}
		kept := make([]any, 0, len(servers)-count)
		for _, srv := range servers {
			if m, ok := asMap(srv); ok {
				if id, ok := m["id"].(string); ok && removed[id] {
					continue
				}
			}
			kept = append(kept, srv)
		}
		draft["servers"] = kept
		if sel, ok := draft["selectedServerId"].(string); ok && sel != "" && removed[sel] {
			fallbackStr, fbIsStr := fallback.(string)
			fallbackExists := false
			if fbIsStr {
				for _, srv := range kept {
					if m, ok := asMap(srv); ok && m["id"] == fallbackStr {
						fallbackExists = true
						break
					}
				}
			}
			if fallbackExists {
				draft["selectedServerId"] = fallbackStr
			} else {
				draft["selectedServerId"] = DirectServerID
			}
		}
		DisableRulesTargeting(draft, removed)
		return count, nil
	}, func(previous, next map[string]any) error {
		servers, _ := previous["servers"].([]any)
		for _, srv := range servers {
			if m, ok := asMap(srv); ok {
				if id, ok := m["id"].(string); ok && removed[id] {
					if err := o.effects.RemoveServer(m); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return v.(int), nil
}

// SwitchServer：切换选中节点。
func (o *PortableConfigOperations) SwitchServer(id string) error {
	_, err := o.change(func(draft map[string]any) (any, error) {
		if id != DirectServerID {
			found := false
			servers, _ := draft["servers"].([]any)
			for _, srv := range servers {
				if m, ok := asMap(srv); ok && m["id"] == id {
					found = true
					break
				}
			}
			if !found {
				return nil, errors.New("Node not found")
			}
		}
		draft["selectedServerId"] = id
		return nil, nil
	}, nil)
	return err
}

// AddSubscription：新增订阅。
func (o *PortableConfigOperations) AddSubscription(source map[string]any) (map[string]any, error) {
	v, err := o.change(func(draft map[string]any) (any, error) {
		if err := ValidateSubscriptionSource(source); err != nil {
			return nil, err
		}
		sub := cloneMap(source)
		sub["id"] = randomUUID()
		sub["createdAt"] = nowISO()
		subs, ok := draft["subscriptions"].([]any)
		if !ok {
			subs = []any{}
		}
		draft["subscriptions"] = append(subs, sub)
		return sub, nil
	}, nil)
	if err != nil {
		return nil, err
	}
	return v.(map[string]any), nil
}

// UpdateSubscription：更新订阅。
func (o *PortableConfigOperations) UpdateSubscription(source map[string]any) error {
	_, err := o.change(func(draft map[string]any) (any, error) {
		subs, _ := draft["subscriptions"].([]any)
		index := -1
		for i, s := range subs {
			if m, ok := asMap(s); ok && m["id"] == source["id"] {
				index = i
				break
			}
		}
		if index < 0 {
			return nil, errors.New("Subscription not found")
		}
		merged, merr := MergeSubscriptionUpdate(subs[index].(map[string]any), source)
		if merr != nil {
			return nil, merr
		}
		subs[index] = merged
		draft["subscriptions"] = subs
		return nil, nil
	}, nil)
	return err
}

// DeleteSubscription：删除订阅（含级联）。
func (o *PortableConfigOperations) DeleteSubscription(id string) error {
	o.mu.Lock()
	// TS：先读配置确认存在（在 change 串行之外前置一次读）——Go 合并进串行段，语义一致：
	// 同一互斥下「前置读」与「change 内读」观察到的配置相同（无并发写入窗口）。
	config, err := o.repository.Read()
	if err != nil {
		o.mu.Unlock()
		return err
	}
	found := false
	if subs, ok := config["subscriptions"].([]any); ok {
		for _, s := range subs {
			if m, ok := asMap(s); ok && m["id"] == id {
				found = true
				break
			}
		}
	}
	o.mu.Unlock()
	if !found {
		return errors.New("Subscription not found")
	}
	o.effects.RemoveSubscription(id)
	var cascadeRemoved map[string]bool
	_, err = o.change(func(draft map[string]any) (any, error) {
		subs, _ := draft["subscriptions"].([]any)
		exists := false
		for _, s := range subs {
			if m, ok := asMap(s); ok && m["id"] == id {
				exists = true
				break
			}
		}
		if !exists {
			return nil, errors.New("Subscription not found")
		}
		removed, rerr := RemoveSubscriptionCascade(draft, id)
		if rerr != nil {
			return nil, rerr
		}
		cascadeRemoved = removed
		return nil, nil
	}, func(previous, next map[string]any) error {
		servers, _ := previous["servers"].([]any)
		for _, srv := range servers {
			if m, ok := asMap(srv); ok && m["subscriptionId"] == id {
				if err := o.effects.RemoveServer(m); err != nil {
					return err
				}
			}
		}
		return nil
	})
	_ = cascadeRemoved
	return err
}

// AddRule：新增自定义规则。
func (o *PortableConfigOperations) AddRule(source map[string]any) (map[string]any, error) {
	v, err := o.change(func(draft map[string]any) (any, error) {
		rule := cloneMap(source)
		rule["id"] = randomUUID()
		if !ValidateRule(rule) {
			return nil, errors.New("Invalid routing rule")
		}
		rules, _ := draft["customRules"].([]any)
		draft["customRules"] = append(rules, rule)
		return rule, nil
	}, nil)
	if err != nil {
		return nil, err
	}
	return v.(map[string]any), nil
}

// UpdateRule：更新规则。
func (o *PortableConfigOperations) UpdateRule(rule map[string]any) error {
	if !ValidateRule(rule) {
		return errors.New("Invalid routing rule")
	}
	_, err := o.change(func(draft map[string]any) (any, error) {
		rules, _ := draft["customRules"].([]any)
		index := -1
		for i, r := range rules {
			if m, ok := asMap(r); ok && m["id"] == rule["id"] {
				index = i
				break
			}
		}
		if index < 0 {
			return nil, errors.New("Rule not found")
		}
		rules[index] = cloneMap(rule)
		draft["customRules"] = rules
		return nil, nil
	}, nil)
	return err
}

// DeleteRule：删除规则。
func (o *PortableConfigOperations) DeleteRule(id string) error {
	_, err := o.change(func(draft map[string]any) (any, error) {
		rules, _ := draft["customRules"].([]any)
		index := -1
		for i, r := range rules {
			if m, ok := asMap(r); ok && m["id"] == id {
				index = i
				break
			}
		}
		if index < 0 {
			return nil, errors.New("Rule not found")
		}
		kept := make([]any, 0, len(rules)-1)
		kept = append(kept, rules[:index]...)
		kept = append(kept, rules[index+1:]...)
		draft["customRules"] = kept
		return nil, nil
	}, nil)
	return err
}

// ReorderRules：重排规则——须恰好包含每条现存规则一次。
func (o *PortableConfigOperations) ReorderRules(ids []string) error {
	_, err := o.change(func(draft map[string]any) (any, error) {
		rules, _ := draft["customRules"].([]any)
		byID := map[string]any{}
		for _, r := range rules {
			if m, ok := asMap(r); ok {
				if id, ok := m["id"].(string); ok {
					byID[id] = r
				}
			}
		}
		seen := map[string]bool{}
		invalid := len(ids) != len(byID)
		for _, id := range ids {
			if seen[id] {
				invalid = true
				break
			}
			seen[id] = true
			if _, ok := byID[id]; !ok {
				invalid = true
				break
			}
		}
		if invalid {
			return nil, errors.New("Rule order must contain every existing rule exactly once")
		}
		reordered := make([]any, 0, len(ids))
		for _, id := range ids {
			reordered = append(reordered, byID[id])
		}
		draft["customRules"] = reordered
		return nil, nil
	}, nil)
	return err
}

// AddGroup：新建节点组。
func (o *PortableConfigOperations) AddGroup(name any) (map[string]any, error) {
	v, err := o.change(func(draft map[string]any) (any, error) {
		return AddNodeGroup(draft, name)
	}, nil)
	if err != nil {
		return nil, err
	}
	return v.(map[string]any), nil
}

func (o *PortableConfigOperations) RenameGroup(id, name any) error {
	_, err := o.change(func(draft map[string]any) (any, error) {
		return nil, RenameNodeGroup(draft, id, name)
	}, nil)
	return err
}

func (o *PortableConfigOperations) DeleteGroup(id any) error {
	_, err := o.change(func(draft map[string]any) (any, error) {
		return nil, DeleteNodeGroup(draft, id)
	}, nil)
	return err
}

// ReorderGroups：订阅/自定义组混合排序；无变化时 JSON 比对天然跳过 Saved 广播。
func (o *PortableConfigOperations) ReorderGroups(orderedIDs any) error {
	_, err := o.change(func(draft map[string]any) (any, error) {
		_, rerr := ReorderSubscriptionGroups(draft, orderedIDs)
		return nil, rerr
	}, nil)
	return err
}

var _ = fmt.Sprintf
