package config

import (
	"errors"
)

// ---- server-normalize.ts / config-portability.ts 移植 ----

// NormalizeNewServer：新建自建节点唯一规范化实现。
// 强制重生成 id、剥 subscriptionId/providerName、补时间戳、IsServerComplete 门控。
func NormalizeNewServer(source map[string]any, now string) (map[string]any, error) {
	node := cloneMap(source)
	node["id"] = randomUUID()
	delete(node, "subscriptionId")
	delete(node, "providerName")
	if _, present := source["createdAt"]; !present || source["createdAt"] == nil {
		node["createdAt"] = now
	} else {
		node["createdAt"] = source["createdAt"]
	}
	node["updatedAt"] = now
	if !IsServerComplete(node) {
		return nil, errors.New("Incomplete node configuration")
	}
	return node, nil
}

func isProcessRuleType(t string) bool {
	return t == "processName" || t == "processPath" || t == "processPathRegex"
}

// RuleHasProcessCondition：规则是否含进程匹配条件（跨平台导入禁用判定）。
func RuleHasProcessCondition(rule map[string]any) bool {
	rt, _ := rule["type"].(string)
	if isProcessRuleType(rt) {
		return true
	}
	conds, _ := rule["conditions"].([]any)
	for _, c := range conds {
		if m, ok := asMap(c); ok {
			ct, _ := m["type"].(string)
			if isProcessRuleType(ct) {
				return true
			}
		}
	}
	return false
}
