package business

import (
	"time"
)

// ---- background-refresh.ts + measurement-refresh-scope.ts 移植 ----

// BackgroundRefreshMs：更新与后台测量的统一时钟（6 小时）。
const BackgroundRefreshMs = 6 * 60 * 60 * 1000

// MeasurementCoalesceMs：刚初始化的结果已满足同时发生的全局刷新。
const MeasurementCoalesceMs = 60 * 1000

// ObservationIsFresh：已存观测的共享寿命（与结果/宿主无关）。observedAt 为 ms 时间戳或 ISO 字符串。
func ObservationIsFresh(observedAt any, now int64) bool {
	var t float64
	switch v := observedAt.(type) {
	case float64:
		t = v
	case int64:
		t = float64(v)
	case int:
		t = float64(v)
	case string:
		parsed, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return false
		}
		t = float64(parsed.UnixMilli())
	case nil:
		return false
	default:
		return false
	}
	if now == 0 {
		now = nowMillis()
	}
	return t >= 0 && t <= float64(now) && float64(now)-t < BackgroundRefreshMs
}

// MeasurementRefreshScope：一次刷新请求的作用域。
type MeasurementRefreshScope struct {
	All             bool
	GroupIDs        []string
	SyncGroupIDs    []string
	NodeIDs         []string
	SubscriptionIDs []string
}

// MeasurementConfigSnapshot：共享依赖输入（哈希落持久是宿主存储关切）。
type MeasurementConfigSnapshot struct {
	Target        string
	Nodes         map[string]struct{ Fingerprint, Group string }
	Subscriptions map[string]struct{ Fingerprint, Updated, Source string }
}

// PortableMeasurementSnapshot：从配置文档提取测量身份快照。
func PortableMeasurementSnapshot(config map[string]any) MeasurementConfigSnapshot {
	snapshot := MeasurementConfigSnapshot{
		Target:        DefaultSpeedTestTarget,
		Nodes:         map[string]struct{ Fingerprint, Group string }{},
		Subscriptions: map[string]struct{ Fingerprint, Updated, Source string }{},
	}
	for _, node := range serverList(config) {
		snapshot.Nodes[asStr(node["id"])] = struct{ Fingerprint, Group string }{
			Fingerprint: NodeMeasurementIdentity(node, DefaultSpeedTestTarget),
			Group:       asStr(node["subscriptionId"]),
		}
	}
	for _, sub := range subscriptionList(config) {
		snapshot.Subscriptions[asStr(sub["id"])] = struct{ Fingerprint, Updated, Source string }{
			Fingerprint: SubscriptionMeasurementIdentity(sub),
			Updated:     asStr(sub["lastUpdated"]),
			Source:      canonicalJSON([]any{sub["name"]}),
		}
	}
	return snapshot
}

// ChangedMeasurementScope：两份快照 diff → 刷新作用域。
func ChangedMeasurementScope(previous, next MeasurementConfigSnapshot) MeasurementRefreshScope {
	groups := map[string]bool{}
	nodes := map[string]bool{}
	subscriptions := map[string]bool{}
	sync := map[string]bool{}

	for id, sub := range next.Subscriptions {
		old, present := previous.Subscriptions[id]
		if !present || old.Fingerprint != sub.Fingerprint || old.Source != sub.Source {
			sync[id] = true
			groups[id] = true
			subscriptions[id] = true
		}
		// 完成的同步即是新鲜观测请求（含 304/同内容）。
		if !present || old.Fingerprint != sub.Fingerprint || old.Updated != sub.Updated {
			groups[id] = true
			subscriptions[id] = true
		}
	}
	for id, node := range next.Nodes {
		old, present := previous.Nodes[id]
		if !present || old.Fingerprint != node.Fingerprint || old.Group != node.Group {
			nodes[id] = true
			// 归属变化影响整组；纯传输编辑只影响单点。
			if !present || old.Group != node.Group {
				if node.Group != "" {
					groups[node.Group] = true
				}
				if present && old.Group != "" {
					groups[old.Group] = true
				}
			}
		}
	}
	for id, node := range previous.Nodes {
		if _, stillPresent := next.Nodes[id]; !stillPresent && node.Group != "" {
			if _, groupExists := next.Subscriptions[node.Group]; groupExists {
				groups[node.Group] = true
			}
		}
	}
	for id := range groups {
		if _, exists := next.Subscriptions[id]; exists {
			subscriptions[id] = true
		}
	}
	keys := func(m map[string]bool) []string {
		out := []string{}
		for k := range m {
			out = append(out, k)
		}
		return out
	}
	return MeasurementRefreshScope{
		All:             previous.Target != next.Target,
		GroupIDs:        keys(groups),
		SyncGroupIDs:    keys(sync),
		NodeIDs:         keys(nodes),
		SubscriptionIDs: keys(subscriptions),
	}
}

// DueMeasurementScope：身份对账后选出过期/缺失的观测。
func DueMeasurementScope(
	config map[string]any,
	nodes map[string]*NodeObservation,
	subscriptions map[string]*SubscriptionConnectivity,
	now int64,
) MeasurementRefreshScope {
	if now == 0 {
		now = nowMillis()
	}
	scope := MeasurementRefreshScope{NodeIDs: []string{}, SubscriptionIDs: []string{}}
	for _, node := range serverList(config) {
		id := asStr(node["id"])
		observation := nodes[id]
		fresh := false
		recheck := false
		if observation != nil {
			fresh = ObservationIsFresh(float64(observation.TestedAt), now)
			if observation.Detail != nil && observation.Detail.Entry != nil && observation.Detail.Entry.Reason == "ENTRY_RECHECK_REQUIRED" {
				recheck = true
			}
		}
		if !fresh || recheck {
			scope.NodeIDs = append(scope.NodeIDs, id)
		}
	}
	for _, sub := range subscriptionList(config) {
		id := asStr(sub["id"])
		var checkedAt any
		if connectivity := subscriptions[id]; connectivity != nil {
			checkedAt = connectivity.CheckedAt
		}
		if !ObservationIsFresh(checkedAt, now) {
			scope.SubscriptionIDs = append(scope.SubscriptionIDs, id)
		}
	}
	return scope
}
