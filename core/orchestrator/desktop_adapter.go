package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/dsanying/shadowvpn-core/desktop"
)

// DesktopHostFactory 解析一次启动所需的显式宿主事实（端口、平台、资源路径等）。
// 返回的 Host 可以按 config 每次重建；orchestrator 不拥有也不缓存这些事实。
type DesktopHostFactory func(ctx context.Context, config *Config) (*desktop.Host, error)

// DesktopResolvedIPsFactory 是可选的节点域名预解析结果提供者。
type DesktopResolvedIPsFactory func(ctx context.Context, config *Config) (map[string]string, error)

// NewDesktopBuilder 把 desktop.GenerateSingBoxConfig 适配为编排 Builder。
//
// 注意：desktop 生成器目前只回传 idToTag/ruleTargetMap，不显式回传生成期 detour 预校验的
// InvalidNodeInfo。本适配器用「servers 中的 id 已从 result.IDToTagMap 消失」恢复该集合；
// 剪枝级联仍会由 orchestrator 的启动 check 门禁继续补齐。
func NewDesktopBuilder(
	hostFor DesktopHostFactory,
	resolvedIPsFor DesktopResolvedIPsFactory,
) Builder {
	return BuilderFunc(func(ctx context.Context, config *Config) (*BuildResult, error) {
		if hostFor == nil {
			return nil, fmt.Errorf("desktop host factory 未注入")
		}
		host, err := hostFor(ctx, config)
		if err != nil {
			return nil, err
		}
		if host == nil {
			return nil, fmt.Errorf("desktop host factory 返回 nil")
		}
		var desktopConfig desktop.UserConfig
		raw, err := json.Marshal(config.Raw)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &desktopConfig); err != nil {
			return nil, fmt.Errorf("desktop 用户配置解码失败: %w", err)
		}
		resolved := map[string]string{}
		if resolvedIPsFor != nil {
			resolved, err = resolvedIPsFor(ctx, config)
			if err != nil {
				return nil, err
			}
		}
		generated, err := desktop.GenerateSingBoxConfig(&desktopConfig, resolved, host)
		if err != nil {
			return nil, err
		}
		invalid := []InvalidNodeInfo{}
		predictedTags := inferDesktopServerTags(config)
		for _, server := range serverObjects(config) {
			id := serverID(server)
			if id == "" {
				continue
			}
			if _, exists := generated.IDToTagMap[id]; !exists {
				invalid = append(invalid, InvalidNodeInfo{
					ID:     id,
					Tag:    predictedTags[id],
					Reason: "代理链依赖的前置节点不存在（detour 引用无效）",
				})
			}
		}
		return &BuildResult{
			Config:                  generated.Config,
			IDToTagMap:              generated.IDToTagMap,
			RuleTargetMap:           convertDesktopRuleTargets(generated.RuleTargetMap),
			InvalidNodes:            invalid,
			CustomRuleFilesDegraded: generated.CustomRuleFilesDegraded,
		}, nil
	})
}

// inferDesktopServerTags 复算 desktop.buildIdToTagMap 的确定性 tag（显示名 + 撞名 (n)）。
// GenerateResult 不暴露生成期 invalidNodeInfo；detour 清理会把 id 从 IDToTagMap 删除，
// 适配器靠「预测 tag + 存活 id 差集」恢复准确事件面。
func inferDesktopServerTags(config *Config) map[string]string {
	reserved := []string{"proxy-selector", "direct", "block", "direct-loopback", "probe-direct-in", "probe-proxy-in"}
	used := map[string]bool{}
	for _, tag := range reserved {
		used[tag] = true
	}
	out := map[string]string{}
	for _, server := range serverObjects(config) {
		base, _ := stringAt(server, "name")
		base = strings.TrimSpace(base)
		if base == "" {
			base = "未命名节点"
		}
		tag := base
		for count := 1; used[tag]; count++ {
			tag = fmt.Sprintf("%s (%d)", base, count)
		}
		used[tag] = true
		out[serverID(server)] = tag
	}
	return out
}

func convertDesktopRuleTargets(in map[string]desktop.RuleTarget) map[string]RuleTarget {
	out := map[string]RuleTarget{}
	for k, v := range in {
		out[k] = RuleTarget{SelectorTag: v.SelectorTag, MemberTag: v.MemberTag}
	}
	return out
}
