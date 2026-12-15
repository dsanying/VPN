package config

import (
	"errors"
	"fmt"
	"strings"
)

var _ = fmt.Sprintf

// ---- node-group-operations.ts 移植：节点组与订阅排序唯一实现。原地变更。----

func nodeGroupList(config map[string]any) []any {
	groups, _ := config["nodeGroups"].([]any)
	return groups
}

// ValidateNodeGroupName：空名/纯空白拒绝；trim 后大小写不敏感判重（excludeID 排除自身）。
func ValidateNodeGroupName(config map[string]any, name any, excludeID string) (string, error) {
	s, ok := name.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", errors.New("节点组名称不能为空")
	}
	trimmed := strings.TrimSpace(s)
	for _, g := range nodeGroupList(config) {
		m, ok := asMap(g)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		gname, _ := m["name"].(string)
		if id != excludeID && strings.EqualFold(strings.TrimSpace(gname), trimmed) {
			return "", fmt.Errorf("节点组名称已存在: %s", trimmed)
		}
	}
	return trimmed, nil
}

// AddNodeGroup：新建组追加尾部并返回。
func AddNodeGroup(config map[string]any, name any) (map[string]any, error) {
	if _, ok := config["nodeGroups"].([]any); !ok {
		config["nodeGroups"] = []any{}
	}
	// 先校验再加组（校验读现有组列表判重）
	validated, err := ValidateNodeGroupName(config, name, "")
	if err != nil {
		return nil, err
	}
	group := map[string]any{
		"id":        "grp-" + randomUUID(),
		"name":      validated,
		"createdAt": nowISO(),
	}
	config["nodeGroups"] = append(config["nodeGroups"].([]any), group)
	return group, nil
}

// RenameNodeGroup：重命名；id 非字符串或组不存在抛错。
func RenameNodeGroup(config map[string]any, id, name any) error {
	idStr, ok := id.(string)
	if !ok {
		return errors.New("Invalid node group id")
	}
	for _, g := range nodeGroupList(config) {
		m, ok := asMap(g)
		if !ok {
			continue
		}
		if m["id"] == idStr {
			validated, err := ValidateNodeGroupName(config, name, idStr)
			if err != nil {
				return err
			}
			m["name"] = validated
			return nil
		}
	}
	return fmt.Errorf("节点组不存在: %s", idStr)
}

// DeleteNodeGroup：删组不删节点——组内节点 groupId 清除。
func DeleteNodeGroup(config map[string]any, id any) error {
	idStr, ok := id.(string)
	if !ok {
		return errors.New("Invalid node group id")
	}
	groups := nodeGroupList(config)
	index := -1
	for i, g := range groups {
		if m, ok := asMap(g); ok && m["id"] == idStr {
			index = i
			break
		}
	}
	if index < 0 {
		return fmt.Errorf("节点组不存在: %s", idStr)
	}
	kept := make([]any, 0, len(groups)-1)
	kept = append(kept, groups[:index]...)
	kept = append(kept, groups[index+1:]...)
	config["nodeGroups"] = kept
	if servers, ok := config["servers"].([]any); ok {
		for _, srv := range servers {
			if m, ok := asMap(srv); ok && m["groupId"] == idStr {
				delete(m, "groupId")
			}
		}
	}
	return nil
}

// ReorderSubscriptionGroups：混合 id 拆分重排；未知忽略、缺失追加尾部。返回是否有实际变化。
func ReorderSubscriptionGroups(config map[string]any, orderedIDs any) (bool, error) {
	ids, ok := orderedIDs.([]any)
	if !ok {
		return false, errors.New("Invalid subscription order")
	}
	idStrs := make([]string, 0, len(ids))
	for _, x := range ids {
		s, ok := x.(string)
		if !ok {
			return false, errors.New("Invalid subscription order")
		}
		idStrs = append(idStrs, s)
	}
	// TS 按对象引用比较「是否同序」；Go 无对象身份——重排仅是既有条目的置换，
	// 故以 id 序列是否变化等价判定（id 在集合内唯一；重复 id 属退化数据，不覆盖）。
	reorder := func(items []any) ([]any, bool) {
		if len(items) == 0 {
			return items, false
		}
		byID := map[string]any{}
		for _, item := range items {
			if m, ok := asMap(item); ok {
				if id, ok := m["id"].(string); ok {
					byID[id] = item
				}
			}
		}
		reordered := make([]any, 0, len(items))
		included := map[string]bool{}
		for _, id := range idStrs {
			if item, ok := byID[id]; ok {
				reordered = append(reordered, item)
				included[id] = true
			}
		}
		for _, item := range items {
			id := ""
			if m, ok := asMap(item); ok {
				id, _ = m["id"].(string)
			}
			if !included[id] {
				reordered = append(reordered, item)
			}
		}
		idSeq := func(list []any) []string {
			out := make([]string, len(list))
			for i, item := range list {
				if m, ok := asMap(item); ok {
					out[i], _ = m["id"].(string)
				}
			}
			return out
		}
		before, after := idSeq(items), idSeq(reordered)
		changed := false
		if len(before) != len(after) {
			changed = true
		} else {
			for i := range before {
				if before[i] != after[i] {
					changed = true
					break
				}
			}
		}
		if changed {
			return reordered, true
		}
		return items, false
	}
	subs, _ := config["subscriptions"].([]any)
	groups, _ := config["nodeGroups"].([]any)
	nextSubs, subsChanged := reorder(subs)
	nextGroups, groupsChanged := reorder(groups)
	if !subsChanged && !groupsChanged {
		return false, nil
	}
	if subsChanged {
		config["subscriptions"] = nextSubs
	}
	if groupsChanged {
		config["nodeGroups"] = nextGroups
	}
	return true, nil
}
