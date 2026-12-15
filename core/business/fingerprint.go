package business

import (
	"strings"
)

// ---- subscription-reconciliation.ts 移植（map 文档模型） ----
//
// 节点稳定指纹：协议 + 地址 + 端口 + 凭据 + 传输维度。刻意排除显示名 name 与本地
// 自定义 detour——订阅方常改名/调顺序，用 name 做键会把同一物理节点误判为「删旧增新」，
// 导致 id 抖动、selectedServerId 丢失、本地编辑被清。

// jsOrChain：JS `a || b || c` 字符串链（空串/缺失为假）。
func jsOrChain(values ...any) string {
	for _, v := range values {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func nestedString(m map[string]any, keys ...string) any {
	var current any = m
	for _, key := range keys {
		mm, ok := asMap(current)
		if !ok {
			return nil
		}
		current = mm[key]
	}
	return current
}

func firstIndex(v any) any {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	return arr[0]
}

// ServerFingerprint：serverFingerprint 的 map 版。与 core/subscription.ServerFingerprint
// （typed 版）同一语义源；两侧黄金语料互锁。
func ServerFingerprint(server map[string]any) string {
	cred := jsOrChain(
		server["uuid"],
		server["password"],
		nestedString(server, "shadowsocksSettings", "password"),
		server["username"],
		nestedString(server, "sshSettings", "password"),
		nestedString(server, "wireguardSettings", "peerPublicKey"),
	)

	var native map[string]any
	engine := ""
	if compat, ok := nestedMap(server, "compatibilitySettings"); ok && compat != nil {
		if ob, ok2 := asMap(compat["outbound"]); ok2 {
			native = ob
		}
		engine = asStr(compat["engine"])
	}
	nativeCred := ""
	if native != nil {
		// native.password || native.uuid || settings.vnext[0].users[0].id || settings.servers[0].password
		nativeCred = jsOrChain(native["password"], native["uuid"])
		if nativeCred == "" {
			if v0raw := firstIndex(nestedString(native, "settings", "vnext")); v0raw != nil {
				if v0, ok := asMap(v0raw); ok {
					if u0raw := firstIndex(v0["users"]); u0raw != nil {
						if u0, ok := asMap(u0raw); ok {
							nativeCred = asStr(u0["id"])
						}
					}
				}
			}
			if nativeCred == "" {
				if s0raw := firstIndex(nestedString(native, "settings", "servers")); s0raw != nil {
					if s0, ok := asMap(s0raw); ok {
						nativeCred = asStr(s0["password"])
					}
				}
			}
		}
	}
	protocol := protocolOfRaw(server)
	if native != nil {
		t := jsOrChain(native["type"], native["protocol"])
		protocol = engine + ":" + t
	}
	network := ""
	if native != nil {
		if ss, ok := asMap(native["streamSettings"]); ok {
			network = asStr(ss["network"])
		}
	}
	if network == "" {
		network = jsOrChain(server["network"])
	}
	if network == "" {
		network = "tcp"
	}
	finalCred := cred
	if nativeCred != "" {
		finalCred = nativeCred
	}
	return strings.ToLower(protocol) + "|" + asStr(server["address"]) + "|" +
		formatJSNumber(asNum(server["port"])) + "|" + finalCred + "|" + strings.ToLower(network)
}

func protocolOfRaw(server map[string]any) string {
	// TS 指纹不做 lowercase 前置归一——`.toLowerCase()` 作用于拼接产物整体；此处取原文。
	s, _ := server["protocol"].(string)
	return s
}

// ReconcileResult：reconcileServers 返回面。
type ReconcileResult struct {
	Servers        []map[string]any
	Added          int
	Updated        int
	Deleted        int
	DeletedIDs     map[string]bool
	ContentChanged bool
}

// ReconcileServers：订阅节点对账。命中指纹 → 原地更新（保留旧 id/createdAt，其余字段
// 以订阅最新值为准）；仅新有 → 新增；仅旧有 → 删除。同指纹桶按出现顺序成对匹配。
func ReconcileServers(oldServers, fetchedServers []map[string]any, now string) ReconcileResult {
	oldBuckets := map[string][]map[string]any{}
	bucketOrder := []string{}
	for _, s := range oldServers {
		key := ServerFingerprint(s)
		if _, ok := oldBuckets[key]; !ok {
			bucketOrder = append(bucketOrder, key)
		}
		oldBuckets[key] = append(oldBuckets[key], s)
	}

	kept := make([]map[string]any, 0, len(fetchedServers))
	added, updated := 0, 0
	anyContentChanged := false
	for _, ns := range fetchedServers {
		key := ServerFingerprint(ns)
		bucket := oldBuckets[key]
		var old map[string]any
		if len(bucket) > 0 {
			old = bucket[0]
			oldBuckets[key] = bucket[1:]
		}
		if old != nil {
			same := contentKeyJSON(ns) == contentKeyJSON(old)
			if !same {
				anyContentChanged = true
			}
			merged := cloneMap(ns)
			merged["id"] = old["id"]
			if v, ok := old["createdAt"]; ok {
				merged["createdAt"] = v
			} else {
				delete(merged, "createdAt")
			}
			if same {
				if v, ok := old["updatedAt"]; ok {
					merged["updatedAt"] = v
				} else {
					delete(merged, "updatedAt")
				}
			} else {
				merged["updatedAt"] = now
			}
			kept = append(kept, merged)
			updated++
		} else {
			kept = append(kept, ns)
			added++
		}
	}

	var leftover []map[string]any
	for _, key := range bucketOrder {
		leftover = append(leftover, oldBuckets[key]...)
	}
	deletedIDs := map[string]bool{}
	for _, s := range leftover {
		deletedIDs[asStr(s["id"])] = true
	}
	return ReconcileResult{
		Servers:        kept,
		Added:          added,
		Updated:        updated,
		Deleted:        len(leftover),
		DeletedIDs:     deletedIDs,
		ContentChanged: added > 0 || len(leftover) > 0 || anyContentChanged,
	}
}

// LeftoverToKeep：partial 失败时的 merge-only leftover（provider 级精确）。
// 只保留「失败 provider 名下」的被删旧节点；providerName 缺失（迁移前存量/内联
// proxies/非 Clash 订阅）→ 保守保留。failedProviders 缺失/空 → 全部保守保留。
func LeftoverToKeep(oldServers []map[string]any, deletedIDs map[string]bool, failedProviders []string) []map[string]any {
	var failed map[string]bool
	if len(failedProviders) > 0 {
		failed = map[string]bool{}
		for _, name := range failedProviders {
			failed[name] = true
		}
	}
	out := []map[string]any{}
	for _, s := range oldServers {
		if !deletedIDs[asStr(s["id"])] {
			continue
		}
		// failed===null（失败名未知）‖ providerName 缺失/null（无归属信息）‖ 命中失败 provider → 保留。
		if failed == nil {
			out = append(out, s)
			continue
		}
		provider, isStr := s["providerName"].(string)
		if !isStr {
			out = append(out, s)
			continue
		}
		if failed[provider] {
			out = append(out, s)
		}
	}
	return out
}
