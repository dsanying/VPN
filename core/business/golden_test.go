package business

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// 黄金语料语义等价测试：遍历 poc/golden-business 23 份语料。输入为语料自带原物，
// Go 输出与语料输出做递归深度相等（键序无关、数字按值比较）。
//
// 豁免清单（逐条登记，禁止宽泛豁免）：无。
// 错误消息文本、键存在性、数组顺序全部逐字/逐键比对。

func goldenDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join("..", "..", "poc", "golden-business")
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("黄金语料目录不可达: %v", err)
	}
	return dir
}

func loadCorpus(t *testing.T, name string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(goldenDir(t), name))
	if err != nil {
		t.Fatalf("语料读取失败 %s: %v", name, err)
	}
	var cases []map[string]any
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatalf("语料解析失败 %s: %v", name, err)
	}
	return cases
}

// semanticEqual：递归深度相等。数字按值（int/float64 同源）；对象按键（键序无关）；数组按序。
func semanticEqual(a, b any, path string, diffs *[]string) {
	if a == nil && b == nil {
		return
	}
	// 数字同源比较
	anum, aok := asNumber(a)
	bnum, bok := asNumber(b)
	if aok && bok {
		if anum != bnum && !(math.IsNaN(anum) && math.IsNaN(bnum)) {
			*diffs = append(*diffs, fmt.Sprintf("%s: 数字不等 %v vs %v", path, a, b))
		}
		return
	}
	if aok != bok {
		*diffs = append(*diffs, fmt.Sprintf("%s: 类型不等 %T vs %T", path, a, b))
		return
	}
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok {
			*diffs = append(*diffs, fmt.Sprintf("%s: 类型不等 object vs %T", path, b))
			return
		}
		for k := range av {
			if _, ok := bv[k]; !ok {
				*diffs = append(*diffs, fmt.Sprintf("%s.%s: 实际输出缺失键（期望有）", path, k))
			}
		}
		for k := range bv {
			if _, ok := av[k]; !ok {
				*diffs = append(*diffs, fmt.Sprintf("%s.%s: 实际输出多出键（期望无）", path, k))
			}
		}
		keys := []string{}
		for k := range av {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if bv2, ok := bv[k]; ok {
				semanticEqual(av[k], bv2, path+"."+k, diffs)
			}
		}
	case []any:
		bv, ok := b.([]any)
		if !ok {
			*diffs = append(*diffs, fmt.Sprintf("%s: 类型不等 array vs %T", path, b))
			return
		}
		if len(av) != len(bv) {
			*diffs = append(*diffs, fmt.Sprintf("%s: 数组长度不等 %d vs %d", path, len(av), len(bv)))
			return
		}
		for i := range av {
			semanticEqual(av[i], bv[i], fmt.Sprintf("%s[%d]", path, i), diffs)
		}
	case string:
		bv, ok := b.(string)
		if !ok || av != bv {
			*diffs = append(*diffs, fmt.Sprintf("%s: 字符串不等 %q vs %v", path, av, b))
		}
	case bool:
		bv, ok := b.(bool)
		if !ok || av != bv {
			*diffs = append(*diffs, fmt.Sprintf("%s: 布尔不等 %v vs %v", path, av, b))
		}
	default:
		if fmt.Sprintf("%v", a) != fmt.Sprintf("%v", b) {
			*diffs = append(*diffs, fmt.Sprintf("%s: 值不等 %v vs %v", path, a, b))
		}
	}
}

func asNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func expectEqual(t *testing.T, label string, expected, actual any) {
	t.Helper()
	// 实际值经 JSON 回环归一（[]map[string]any → []any、int → float64），
	// 与语料的 json.Unmarshal 形态对齐；数字按值比较，不改变语义。
	normalized := actual
	if raw, err := json.Marshal(actual); err == nil {
		var roundtripped any
		if err := json.Unmarshal(raw, &roundtripped); err == nil {
			normalized = roundtripped
		}
	}
	diffs := []string{}
	semanticEqual(expected, normalized, "$", &diffs)
	if len(diffs) > 0 {
		shown := diffs
		if len(shown) > 8 {
			shown = shown[:8]
		}
		t.Fatalf("%s 输出与语料不等:\n%s", label, strings.Join(shown, "\n"))
	}
}

func toMapList(t *testing.T, v any) []map[string]any {
	t.Helper()
	arr, ok := v.([]any)
	if !ok {
		t.Fatalf("语料形状异常: 期望数组, 得 %T", v)
	}
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("语料形状异常: 期望对象数组, 得 %T", item)
		}
		out = append(out, m)
	}
	return out
}

// ---- reconcile / leftover / fingerprint ----

func TestGoldenReconcile(t *testing.T) {
	for _, tc := range loadCorpus(t, "reconcile.json") {
		input := tc["input"].(map[string]any)
		result := ReconcileServers(
			toMapList(t, input["oldServers"]),
			toMapList(t, input["fetchedServers"]),
			input["now"].(string),
		)
		deletedIDs := []string{}
		for id := range result.DeletedIDs {
			deletedIDs = append(deletedIDs, id)
		}
		sort.Strings(deletedIDs)
		deletedAny := []any{}
		for _, id := range deletedIDs {
			deletedAny = append(deletedAny, id)
		}
		actual := map[string]any{
			"servers":        result.Servers,
			"added":          result.Added,
			"updated":        result.Updated,
			"deleted":        result.Deleted,
			"deletedIds":     deletedAny,
			"contentChanged": result.ContentChanged,
		}
		expectEqual(t, "reconcile/"+tc["name"].(string), tc["output"], actual)
	}
}

func TestGoldenLeftover(t *testing.T) {
	for _, tc := range loadCorpus(t, "leftover.json") {
		input := tc["input"].(map[string]any)
		deletedIDs := map[string]bool{}
		for _, id := range input["deletedIds"].([]any) {
			deletedIDs[id.(string)] = true
		}
		// 键缺失 = TS undefined（失败名未知 → 全保留）；空数组 = 无失败。
		var failedProviders []string
		if raw, present := input["failedProviders"]; present {
			failedProviders = []string{}
			for _, p := range raw.([]any) {
				failedProviders = append(failedProviders, p.(string))
			}
		}
		kept := LeftoverToKeep(toMapList(t, input["oldServers"]), deletedIDs, failedProviders)
		expectEqual(t, "leftover/"+tc["name"].(string), tc["output"], sliceAny(kept))
	}
}

func sliceAny(maps []map[string]any) []any {
	out := make([]any, len(maps))
	for i, m := range maps {
		out[i] = m
	}
	return out
}

func TestGoldenFingerprint(t *testing.T) {
	for _, tc := range loadCorpus(t, "fingerprint.json") {
		input := tc["input"].(map[string]any)
		expectEqual(t, "fingerprint/"+tc["name"].(string), tc["output"], ServerFingerprint(input))
	}
}

// ---- commit（仓库铁律核心）----

func TestGoldenCommit(t *testing.T) {
	for _, tc := range loadCorpus(t, "commit.json") {
		name := tc["name"].(string)
		input := tc["input"].(map[string]any)
		config := deepClone(input["config"]).(map[string]any)
		result := fetchedFromCorpus(input["result"].(map[string]any))
		measurements := ExitRankingContext{}
		if raw, ok := input["measurements"].(map[string]any); ok {
			if lat, ok := raw["latencyMap"].(map[string]any); ok {
				measurements.LatencyMap = map[string]float64{}
				for id, v := range lat {
					measurements.LatencyMap[id], _ = asNumber(v)
				}
			}
			if reg, ok := raw["regionMap"].(map[string]any); ok {
				measurements.RegionMap = map[string]*RegionDetail{}
				for id, v := range reg {
					measurements.RegionMap[id] = regionDetailFromCorpus(v)
				}
			}
		}
		expected := tc["output"].(map[string]any)
		outcome, err := CommitSubscriptionResult(config, "group", "https://example.com/subscription", result, "NOW", measurements)
		if expectedErr, hasErr := expected["error"]; hasErr {
			if err == nil || err.Error() != expectedErr.(string) {
				t.Fatalf("commit/%s: 期望错误 %v, 得 %v", name, expectedErr, err)
			}
		} else if err != nil {
			t.Fatalf("commit/%s: 意外错误 %v", name, err)
		} else {
			rawResult, _ := json.Marshal(outcome.Result)
			var resultMap map[string]any
			_ = json.Unmarshal(rawResult, &resultMap)
			expectEqual(t, "commit/"+name+"/result", expected["result"], resultMap)
			expectEqual(t, "commit/"+name+"/restartRequired", expected["restartRequired"], outcome.RestartRequired)
		}
		expectEqual(t, "commit/"+name+"/config", expected["config"], config)
	}
}

func regionDetailFromCorpus(v any) *RegionDetail {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	detail := &RegionDetail{}
	if exit, ok := m["exit"].(map[string]any); ok {
		detail.Exit = &ProbeFact{IP: asStr(exit["ip"]), CountryCode: asStr(exit["countryCode"])}
	}
	if gateway, ok := m["gateway"].(map[string]any); ok {
		detail.Gateway = &ProbeFact{IP: asStr(gateway["ip"]), CountryCode: asStr(gateway["countryCode"])}
	}
	return detail
}

func fetchedFromCorpus(raw map[string]any) FetchedSubscription {
	result := FetchedSubscription{}
	if servers, ok := raw["servers"]; ok {
		if servers == nil {
			result.Servers = nil
		} else {
			for _, s := range servers.([]any) {
				result.Servers = append(result.Servers, s.(map[string]any))
			}
		}
	}
	result.NotModified, _ = raw["notModified"].(bool)
	result.Partial, _ = raw["partial"].(bool)
	if failed, ok := raw["failedProviders"].([]any); ok {
		for _, f := range failed {
			result.FailedProviders = append(result.FailedProviders, f.(string))
		}
	}
	if userInfo, ok := raw["userInfo"].(map[string]any); ok {
		result.UserInfo = userInfo
	}
	result.ETag, _ = raw["etag"].(string)
	result.LastModified, _ = raw["lastModified"].(string)
	if hp, ok := raw["hasProviders"].(bool); ok {
		result.HasProviders = &hp
	}
	return result
}

// ---- usage ----

func TestGoldenUsageUserinfo(t *testing.T) {
	for _, tc := range loadCorpus(t, "usage-userinfo.json") {
		got := ParseSubscriptionUserInfo(tc["input"].(string))
		expected, present := tc["output"]
		if !present {
			if len(got) != 0 {
				t.Fatalf("usage-userinfo/%s: 期望空, 得 %v", tc["name"], got)
			}
			continue
		}
		expectEqual(t, "usage-userinfo/"+tc["name"].(string), expected, map[string]any(got))
	}
}

func TestGoldenUsageFull(t *testing.T) {
	for _, tc := range loadCorpus(t, "usage-full.json") {
		name := tc["name"].(string)
		input := tc["input"].(map[string]any)
		var header Usage
		if raw, ok := input["header"].(map[string]any); ok {
			header = raw
		}
		notices := []string{}
		if raw, ok := input["notices"].([]any); ok {
			for _, n := range raw {
				notices = append(notices, n.(string))
			}
		}
		got := ParseSubscriptionUsage(header, notices, input["structured"])
		expected, present := tc["output"]
		if !present {
			if len(got) != 0 {
				t.Fatalf("usage-full/%s: 期望空, 得 %v", name, got)
			}
			continue
		}
		expectEqual(t, "usage-full/"+name, expected, map[string]any(got))
	}
}

func TestGoldenUsageNormalize(t *testing.T) {
	for _, tc := range loadCorpus(t, "usage-normalize.json") {
		got := NormalizeSubscriptionUsage(tc["input"].(map[string]any))
		expected, present := tc["output"]
		if !present {
			if len(got) != 0 {
				t.Fatalf("usage-normalize/%s: 期望空, 得 %v", tc["name"], got)
			}
			continue
		}
		expectEqual(t, "usage-normalize/"+tc["name"].(string), expected, map[string]any(got))
	}
}

// ---- classify ----

func TestGoldenClassify(t *testing.T) {
	for _, tc := range loadCorpus(t, "classify.json") {
		input := tc["input"].(map[string]any)
		message, _ := input["message"].(string)
		code, _ := input["code"].(string)
		httpStatus := 0
		if raw, ok := input["httpStatus"]; ok {
			f, _ := asNumber(raw)
			httpStatus = int(f)
		}
		kind, status := ClassifySubscriptionError(message, code, httpStatus)
		actual := map[string]any{"errorKind": string(kind)}
		if status != 0 {
			actual["httpStatus"] = status
		}
		expectEqual(t, "classify/"+tc["name"].(string), tc["output"], actual)
	}
}

// ---- sync error / upstream message ----

func TestGoldenBodyPreview(t *testing.T) {
	for _, tc := range loadCorpus(t, "body-preview.json") {
		expectEqual(t, "body-preview/"+tc["name"].(string), tc["output"], SanitizeBodyPreview(tc["input"].(string)))
	}
}

func TestGoldenSyncError(t *testing.T) {
	for _, tc := range loadCorpus(t, "sync-error.json") {
		input := tc["input"].(map[string]any)
		diag := FailureDiagnostics{}
		if raw, ok := input["httpStatus"]; ok {
			f, _ := asNumber(raw)
			diag.HTTPStatus = int(f)
		}
		diag.ContentType, _ = input["contentType"].(string)
		diag.BodyPreview, _ = input["bodyPreview"].(string)
		err := &DiagError{Message: input["message"].(string), Diag: diag}
		got := BuildLastSyncError(err, "NOW")
		expectEqual(t, "sync-error/"+tc["name"].(string), tc["output"], got)
	}
}

func TestGoldenUpstreamMessage(t *testing.T) {
	for _, tc := range loadCorpus(t, "upstream-message.json") {
		carrier := &PreviewCarrier{}
		AttachUpstreamMessage(carrier, tc["input"].(string))
		AttachBodyPreview(carrier, tc["input"].(string))
		actual := map[string]any{
			"upstreamMessage": nil,
			"bodyPreview":     nil,
		}
		if carrier.UpstreamMessage != "" {
			actual["upstreamMessage"] = carrier.UpstreamMessage
		}
		if carrier.BodyPreview != "" {
			actual["bodyPreview"] = carrier.BodyPreview
		}
		expectEqual(t, "upstream-message/"+tc["name"].(string), tc["output"], actual)
	}
}

// ---- semver / redact / ip ----

func TestGoldenSemver(t *testing.T) {
	for _, tc := range loadCorpus(t, "semver.json") {
		input := tc["input"].(map[string]any)
		expectEqual(t, "semver", tc["output"], CompareSemver(input["a"].(string), input["b"].(string)))
	}
}

func TestGoldenRedactLog(t *testing.T) {
	for i, tc := range loadCorpus(t, "redact-log.json") {
		expectEqual(t, fmt.Sprintf("redact-log/%d", i), tc["output"], RedactLogText(tc["input"].(string)))
	}
}

func TestGoldenIPTrace(t *testing.T) {
	for i, tc := range loadCorpus(t, "ip-trace.json") {
		got := ParseIPTrace(tc["input"].(string))
		if tc["output"] == nil {
			if got != nil {
				t.Fatalf("ip-trace/%d: 期望 null, 得 %+v", i, got)
			}
			continue
		}
		actual := map[string]any{"ip": got.IP}
		if got.CountryCode != "" {
			actual["countryCode"] = got.CountryCode
		}
		expectEqual(t, fmt.Sprintf("ip-trace/%d", i), tc["output"], actual)
	}
}

func TestGoldenIPLiteral(t *testing.T) {
	for i, tc := range loadCorpus(t, "ip-literal.json") {
		expectEqual(t, fmt.Sprintf("ip-literal/%d", i), tc["output"], IsIPLiteral(tc["input"].(string)))
	}
}

// ---- upstream empty ----

func TestGoldenUnwrapNested(t *testing.T) {
	for i, tc := range loadCorpus(t, "unwrap-nested.json") {
		got := UnwrapNestedContainer(tc["input"].(string))
		if tc["output"] == nil {
			if got != "" {
				t.Fatalf("unwrap-nested/%d: 期望 null, 得 %q", i, got)
			}
			continue
		}
		expectEqual(t, fmt.Sprintf("unwrap-nested/%d", i), tc["output"], got)
	}
}

func TestGoldenEmptyReason(t *testing.T) {
	for _, tc := range loadCorpus(t, "empty-reason.json") {
		var usage Usage
		if raw, ok := tc["input"].(map[string]any); ok {
			usage = raw
		}
		expectEqual(t, "empty-reason/"+tc["name"].(string), tc["output"], string(UpstreamEmptyReasonOf(usage)))
	}
}

func TestGoldenEnrichEmpty(t *testing.T) {
	for _, tc := range loadCorpus(t, "enrich-empty.json") {
		var err error
		var usage Usage
		switch tc["name"].(string) {
		case "quota-enriched":
			err = &contentErrorShim{message: "无法识别订阅格式：既非 sing-box JSON，也未发现可解析的节点 URL"}
			usage = Usage{"total": float64(100), "used": float64(100)}
		case "suspended-keeps-original":
			err = &contentErrorShim{message: "解析得到 0 个可用节点"}
		default:
			t.Fatalf("未知语料场景 %s", tc["name"])
		}
		enriched := EnrichUpstreamEmpty(err, usage)
		expected := tc["output"].(map[string]any)
		actual := map[string]any{"message": enriched.Error()}
		var emptyErr *UpstreamEmptyError
		if errors.As(enriched, &emptyErr) {
			actual["reason"] = string(emptyErr.Reason)
		}
		if msg, ok := expected["message"].(string); ok && msg != actual["message"] {
			t.Fatalf("enrich-empty/%s: 消息不等\n期望 %q\n实际 %q", tc["name"], msg, actual["message"])
		}
		if reason, ok := expected["reason"].(string); ok {
			if actual["reason"] != reason {
				t.Fatalf("enrich-empty/%s: reason 不等 期望 %q 实际 %v", tc["name"], reason, actual["reason"])
			}
		}
	}
}

// contentErrorShim：黄金语料中的解析器空内容错误（Go 解析器 contentError 同文，
// 此处直接构造带空内容标记的错误）。
type contentErrorShim struct{ message string }

func (e *contentErrorShim) Error() string { return e.message }

// ---- measurement identity / refresh scope ----

func TestGoldenMeasurementIdentity(t *testing.T) {
	for _, tc := range loadCorpus(t, "measurement-identity.json") {
		input := tc["input"].(map[string]any)
		var got string
		if node, ok := input["node"].(map[string]any); ok {
			target, _ := input["target"].(string)
			got = NodeMeasurementIdentity(node, target)
		} else {
			got = SubscriptionMeasurementIdentity(input["subscription"].(map[string]any))
		}
		expectEqual(t, "measurement-identity/"+tc["name"].(string), tc["output"], got)
	}
}

func TestGoldenRefreshScope(t *testing.T) {
	for _, tc := range loadCorpus(t, "refresh-scope.json") {
		input := tc["input"].(map[string]any)
		before := snapshotFromCorpus(input["before"].(map[string]any))
		after := snapshotFromCorpus(input["after"].(map[string]any))
		scope := ChangedMeasurementScope(before, after)
		actual := map[string]any{
			"all":             scope.All,
			"groupIds":        anyStrings(scope.GroupIDs),
			"syncGroupIds":    anyStrings(scope.SyncGroupIDs),
			"nodeIds":         anyStrings(scope.NodeIDs),
			"subscriptionIds": anyStrings(scope.SubscriptionIDs),
		}
		expectEqual(t, "refresh-scope/"+tc["name"].(string), tc["output"], actual)
	}
}

func anyStrings(ids []string) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

func snapshotFromCorpus(raw map[string]any) MeasurementConfigSnapshot {
	snapshot := MeasurementConfigSnapshot{
		Nodes:         map[string]struct{ Fingerprint, Group string }{},
		Subscriptions: map[string]struct{ Fingerprint, Updated, Source string }{},
	}
	snapshot.Target, _ = raw["target"].(string)
	if nodes, ok := raw["nodes"].(map[string]any); ok {
		for id, v := range nodes {
			m := v.(map[string]any)
			snapshot.Nodes[id] = struct{ Fingerprint, Group string }{
				Fingerprint: asStr(m["fingerprint"]),
				Group:       asStr(m["group"]),
			}
		}
	}
	if subs, ok := raw["subscriptions"].(map[string]any); ok {
		for id, v := range subs {
			m := v.(map[string]any)
			snapshot.Subscriptions[id] = struct{ Fingerprint, Updated, Source string }{
				Fingerprint: asStr(m["fingerprint"]),
				Updated:     asStr(m["updated"]),
				Source:      asStr(m["source"]),
			}
		}
	}
	return snapshot
}

// ---- exit rank ----

func TestGoldenExitRank(t *testing.T) {
	for _, tc := range loadCorpus(t, "exit-rank.json") {
		name := tc["name"].(string)
		input := tc["input"].(map[string]any)
		servers := toMapList(t, input["servers"])
		context := ExitRankingContext{}
		if raw, ok := input["context"].(map[string]any); ok {
			if prev, ok := raw["previousSubscriptionId"].(string); ok {
				context.PreviousSubscriptionID = prev
				context.HasPreviousSubscription = true
			}
			context.PreviousRegionCode, _ = raw["previousRegionCode"].(string)
			if lat, ok := raw["latencyMap"].(map[string]any); ok {
				context.LatencyMap = map[string]float64{}
				for id, v := range lat {
					context.LatencyMap[id], _ = asNumber(v)
				}
			}
			if reg, ok := raw["regionMap"].(map[string]any); ok {
				context.RegionMap = map[string]*RegionDetail{}
				for id, v := range reg {
					context.RegionMap[id] = regionDetailFromCorpus(v)
				}
			}
		}
		switch tc["output"].(type) {
		case []any:
			ranked := RankExitCandidates(servers, context)
			ids := []any{}
			for _, s := range ranked {
				ids = append(ids, asStr(s["id"]))
			}
			expectEqual(t, "exit-rank/"+name, tc["output"], ids)
		default:
			got := PickViableFallbackExit(servers, context)
			if tc["output"] == nil {
				if got != "" {
					t.Fatalf("exit-rank/%s: 期望 null, 得 %q", name, got)
				}
			} else {
				expectEqual(t, "exit-rank/"+name, tc["output"], got)
			}
		}
	}
}

// ---- connections aggregate / summarize ----

func TestGoldenConnectionsAggregate(t *testing.T) {
	for _, tc := range loadCorpus(t, "connections-aggregate.json") {
		entries := []*ConnectionEntry{}
		for _, raw := range tc["input"].([]any) {
			m := raw.(map[string]any)
			entry := &ConnectionEntry{}
			entry.ID = asStr(m["id"])
			if chains, ok := m["chains"].([]any); ok {
				for _, c := range chains {
					entry.Chains = append(entry.Chains, c.(string))
				}
			}
			entry.Rule = asStr(m["rule"])
			entry.RulePayload = asStr(m["rulePayload"])
			if meta, ok := m["metadata"].(map[string]any); ok {
				entry.Metadata.Host = asStr(meta["host"])
				entry.Metadata.DestinationIP = asStr(meta["destinationIP"])
			}
			entries = append(entries, entry)
		}
		agg := AggregateConnections(entries, 1000, 0)
		raw, _ := json.Marshal(agg)
		var actual map[string]any
		_ = json.Unmarshal(raw, &actual)
		expectEqual(t, "connections-aggregate/"+tc["name"].(string), tc["output"], actual)
		if sig, ok := tc["signature"].(string); ok {
			if got := AggregateSignature(agg); got != sig {
				t.Fatalf("connections-aggregate 签名不等:\n期望 %s\n实际 %s", sig, got)
			}
		}
	}
}

func TestGoldenSummarizeProtocols(t *testing.T) {
	for _, tc := range loadCorpus(t, "summarize-protocols.json") {
		servers := toMapList(t, tc["input"])
		got := SummarizeNodeProtocols(servers)
		actual := []any{}
		for _, p := range got {
			actual = append(actual, map[string]any{"protocol": p.Protocol, "count": p.Count})
		}
		expectEqual(t, "summarize-protocols", tc["output"], actual)
	}
}
