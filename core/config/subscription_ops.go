package config

import (
	"errors"
	"net/url"
	"strings"
)

// ---- subscription-operations.ts 移植：订阅校验与级联删除唯一实现。原地变更。----

// ValidateSubscriptionSource：http(s)、不带内嵌凭据、名称非空白。非法抛 'Invalid subscription'。
func ValidateSubscriptionSource(source map[string]any) error {
	name, _ := source["name"].(string)
	if strings.TrimSpace(name) == "" {
		return errors.New("Invalid subscription")
	}
	rawURL, _ := source["url"].(string)
	u, err := url.Parse(rawURL)
	// JS new URL() 要求绝对 URL（含 scheme）；Go url.Parse 容忍相对路径 → scheme 缺失一并拒绝。
	if err != nil || u.Scheme == "" {
		return errors.New("Invalid subscription")
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.User != nil {
		// url.User 存在即含 username（u.Username() 空串但带 @ 时 JS 侧 username 亦为空串——
		// 对齐：JS `url.username || url.password` 为空串均 falsy → 放行。故此处按 username/password 判。
		if scheme != "http" && scheme != "https" {
			return errors.New("Invalid subscription")
		}
	}
	if scheme != "http" && scheme != "https" {
		return errors.New("Invalid subscription")
	}
	if u.User != nil {
		username := u.User.Username()
		password, hasPassword := u.User.Password()
		if username != "" || (hasPassword && password != "") {
			return errors.New("Invalid subscription")
		}
	}
	return nil
}

// DisableRulesTargeting：指向已删节点的规则禁用并清除目标。
func DisableRulesTargeting(config map[string]any, removedNodeIDs map[string]bool) {
	for _, key := range []string{"customRules", "appRules"} {
		rules, _ := config[key].([]any)
		for _, r := range rules {
			rule, ok := asMap(r)
			if !ok {
				continue
			}
			target, _ := rule["targetServerId"].(string)
			if target != "" && removedNodeIDs[target] {
				rule["enabled"] = false
				delete(rule, "targetServerId")
			}
		}
	}
}

// RemoveSubscriptionCascade：删除订阅级联变更。返回被移除节点 id 集。
func RemoveSubscriptionCascade(config map[string]any, subscriptionID string) (map[string]bool, error) {
	subs, _ := config["subscriptions"].([]any)
	found := false
	for _, s := range subs {
		if m, ok := asMap(s); ok && m["id"] == subscriptionID {
			found = true
			break
		}
	}
	if !found {
		return nil, errors.New("Subscription not found")
	}
	removed := map[string]bool{}
	servers, _ := config["servers"].([]any)
	for _, srv := range servers {
		if m, ok := asMap(srv); ok {
			if m["subscriptionId"] == subscriptionID {
				if id, ok := m["id"].(string); ok {
					removed[id] = true
				}
			}
		}
	}
	keptSubs := make([]any, 0, len(subs))
	for _, s := range subs {
		if m, ok := asMap(s); ok && m["id"] == subscriptionID {
			continue
		}
		keptSubs = append(keptSubs, s)
	}
	config["subscriptions"] = keptSubs
	keptServers := make([]any, 0, len(servers))
	for _, srv := range servers {
		if m, ok := asMap(srv); ok {
			if id, ok := m["id"].(string); ok && removed[id] {
				continue
			}
		}
		keptServers = append(keptServers, srv)
	}
	config["servers"] = keptServers
	if sel, ok := config["selectedServerId"].(string); ok && sel != "" && removed[sel] {
		config["selectedServerId"] = DirectServerID
	}
	DisableRulesTargeting(config, removed)
	return removed, nil
}

// MergeSubscriptionUpdate：createdAt 以库存为准；URL 变化清条件更新凭据。
func MergeSubscriptionUpdate(stored, incoming map[string]any) (map[string]any, error) {
	if err := ValidateSubscriptionSource(incoming); err != nil {
		return nil, err
	}
	next := cloneMap(incoming)
	next["createdAt"] = stored["createdAt"]
	if next["url"] != stored["url"] {
		delete(next, "etag")
		delete(next, "lastModified")
	}
	return next, nil
}
