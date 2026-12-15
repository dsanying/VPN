package business

import (
	"errors"
)

// ---- subscription-commit.ts 移植：durable 草稿内事务；宿主在成功后持久化发布 ----
//
// 仓库铁律：partial 失败必须保留原节点（merge-only 语义）——失败 provider 名下与
// 无归属旧节点经 LeftoverToKeep 回收，绝不让上游临时故障穿仓清空节点。

// FetchedSubscription：一次订阅拉取+解析的结果面。
type FetchedSubscription struct {
	Servers         []map[string]any // nil = 非数组（TS !Array.isArray → 抛错）
	NotModified     bool
	Partial         bool
	FailedProviders []string
	UserInfo        map[string]any
	ETag            string
	LastModified    string
	HasProviders    *bool // nil = TS undefined（键不落盘）
}

// SubscriptionCommitResult：提交结果（IPC 面）。
type SubscriptionCommitResult struct {
	Success        bool           `json:"success"`
	AddedServers   int            `json:"addedServers"`
	UpdatedServers int            `json:"updatedServers"`
	DeletedServers int            `json:"deletedServers"`
	Unchanged      bool           `json:"unchanged,omitempty"`
	UserInfo       map[string]any `json:"userInfo,omitempty"`
	Error          string         `json:"error,omitempty"`
}

// CommitOutcome：committed 结果 + 是否需要重启应用新配置。
type CommitOutcome struct {
	Result          SubscriptionCommitResult
	RestartRequired bool
}

func unchangedCommitResult() SubscriptionCommitResult {
	return SubscriptionCommitResult{Success: true, Unchanged: true}
}

// CommitSubscriptionResult：在 config 草稿上原地事务。now 为 ISO 时间戳。
// measurements 提供重选上下文（无测量 → 列表序兜底）。
func CommitSubscriptionResult(
	config map[string]any,
	sourceID, sourceURL string,
	result FetchedSubscription,
	now string,
	measurements ExitRankingContext,
) (CommitOutcome, error) {
	subscription := findSubscription(config, sourceID)
	if subscription == nil || asStr(subscription["url"]) != sourceURL {
		return CommitOutcome{}, errors.New("Subscription changed during synchronization")
	}
	if result.NotModified {
		subscription["lastUpdated"] = now
		if result.ETag != "" {
			subscription["etag"] = result.ETag
		}
		if result.LastModified != "" {
			subscription["lastModified"] = result.LastModified
		}
		// 304 也可能携带新 subscription-userinfo（服务器计量独立于正文）→ 一并回写。
		if result.UserInfo != nil {
			subscription["userInfo"] = result.UserInfo
		}
		delete(subscription, "lastSyncError")
		return CommitOutcome{Result: unchangedCommitResult(), RestartRequired: false}, nil
	}
	if result.Servers == nil || (len(result.Servers) == 0 && !result.Partial) {
		return CommitOutcome{}, errors.New("Subscription contains no usable nodes")
	}

	var oldServers []map[string]any
	for _, server := range serverList(config) {
		if asStr(server["subscriptionId"]) == sourceID {
			oldServers = append(oldServers, server)
		}
	}
	delta := ReconcileServers(oldServers, result.Servers, now)

	if delta.ContentChanged || result.Partial {
		var recovered []map[string]any
		if result.Partial {
			recovered = LeftoverToKeep(oldServers, delta.DeletedIDs, result.FailedProviders)
		}
		kept := append(append([]map[string]any{}, delta.Servers...), recovered...)
		// 本订阅节点整体替换：非本订阅节点在前，新对账结果 + 回收节点在后。
		rebuilt := make([]any, 0, len(serverList(config))+len(kept))
		for _, server := range serverList(config) {
			if asStr(server["subscriptionId"]) != sourceID {
				rebuilt = append(rebuilt, server)
			}
		}
		for _, server := range kept {
			rebuilt = append(rebuilt, server)
		}
		config["servers"] = rebuilt

		// 选中出口被删且未回收 → 统一出口重选：同订阅 > 同地区 > 最低延迟 > 列表序；
		// 空候选 → DIRECT 哨兵（显式可见直连，非静默泄漏）。
		selected := asStr(config["selectedServerId"])
		if selected != "" && delta.DeletedIDs[selected] && findServer(config, selected) == nil {
			context := measurements
			context.PreviousSubscriptionID = sourceID
			context.HasPreviousSubscription = true
			if context.RegionMap != nil {
				context.PreviousRegionCode = NodeRegionCode(context.RegionMap[selected])
			}
			fallback := PickViableFallbackExit(serverList(config), context)
			if fallback == "" {
				fallback = DirectServerID
			}
			config["selectedServerId"] = fallback
		}
		subscription["lastUpdated"] = now
		if result.UserInfo != nil {
			subscription["userInfo"] = result.UserInfo
		}
		// 退役验证器清除：无条件赋值语义——空值即撤键（TS 赋 undefined 经 JSON 持久化消失）。
		if result.ETag != "" {
			subscription["etag"] = result.ETag
		} else {
			delete(subscription, "etag")
		}
		if result.LastModified != "" {
			subscription["lastModified"] = result.LastModified
		} else {
			delete(subscription, "lastModified")
		}
		// hasProviders：undefined 不落盘（JSON 语义）；布尔值（含 false）落盘。
		if result.HasProviders != nil {
			subscription["hasProviders"] = *result.HasProviders
		} else {
			delete(subscription, "hasProviders")
		}
		delete(subscription, "lastSyncError")
		return CommitOutcome{
			Result: SubscriptionCommitResult{
				Success:        true,
				AddedServers:   delta.Added,
				UpdatedServers: delta.Updated,
				DeletedServers: delta.Deleted - len(recovered),
				UserInfo:       result.UserInfo,
			},
			RestartRequired: delta.ContentChanged && !result.Partial,
		}, nil
	}

	subscription["lastUpdated"] = now
	if result.UserInfo != nil {
		subscription["userInfo"] = result.UserInfo
	}
	if result.ETag != "" {
		subscription["etag"] = result.ETag
	} else {
		delete(subscription, "etag")
	}
	if result.LastModified != "" {
		subscription["lastModified"] = result.LastModified
	} else {
		delete(subscription, "lastModified")
	}
	if result.HasProviders != nil {
		subscription["hasProviders"] = *result.HasProviders
	} else {
		delete(subscription, "hasProviders")
	}
	delete(subscription, "lastSyncError")
	return CommitOutcome{Result: unchangedCommitResult(), RestartRequired: false}, nil
}
