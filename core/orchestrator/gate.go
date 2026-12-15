package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var checkOutboundIndexRe = regexp.MustCompile(`\boutbounds?\[(\d+)\]`)
var checkEndpointIndexRe = regexp.MustCompile(`\bendpoints?\[(\d+)\]`)
var dependencyNotFoundRe = regexp.MustCompile(`(?i)dependency\[(.+?)\] not found`)

// ParseCheckOutboundIndex：sing-box check stderr 中 outbounds[N]/outbound[N] 下标。
func ParseCheckOutboundIndex(stderr string) (int, bool) {
	m := checkOutboundIndexRe.FindStringSubmatch(stderr)
	if m == nil {
		return 0, false
	}
	var n int
	if _, err := fmt.Sscanf(m[1], "%d", &n); err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// ParseCheckEndpointIndex：endpoints[N]/endpoint[N] 下标（自定义 endpoint 不兼容 type 的 gate 入口）。
func ParseCheckEndpointIndex(stderr string) (int, bool) {
	m := checkEndpointIndexRe.FindStringSubmatch(stderr)
	if m == nil {
		return 0, false
	}
	var n int
	if _, err := fmt.Sscanf(m[1], "%d", &n); err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// PrunedSelectorDefault：rule-sel-* 回 proxy-selector（跟全局）；其它 group 落剩余首成员。
func PrunedSelectorDefault(tag string, remaining []string) string {
	if strings.HasPrefix(tag, "rule-sel-") {
		return "proxy-selector"
	}
	if len(remaining) == 0 {
		return ""
	}
	return remaining[0]
}

func configObjectsList(parent map[string]any, key string) []map[string]any {
	arr, _ := parent[key].([]any)
	out := make([]map[string]any, 0, len(arr))
	for _, v := range arr {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func writeObjectsList(parent map[string]any, key string, objects []map[string]any) {
	arr := make([]any, len(objects))
	for i, m := range objects {
		arr[i] = m
	}
	parent[key] = arr
}

func outboundTag(o map[string]any) string {
	s, _ := o["tag"].(string)
	return s
}

func outboundType(o map[string]any) string {
	s, _ := o["type"].(string)
	return s
}

func stringMembers(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func membersAny(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

type pruneState struct {
	idToTag      map[string]string
	invalidNodes map[string]InvalidNodeInfo
	log          func(level, message string)
}

func (s *pruneState) tagToServerID(tag string) string {
	if strings.HasPrefix(tag, "stls-out-") {
		return strings.TrimPrefix(tag, "stls-out-")
	}
	for id, t := range s.idToTag {
		if t == tag {
			return id
		}
	}
	return ""
}

func (s *pruneState) logf(level, message string) {
	if s.log != nil {
		s.log(level, message)
	}
}

// pruneTagsClosure：TS ProxyManager.pruneTagsClosure。
// ① shadow-tls 配对 + detour 引用方 BFS 级联；② 删除 outbound/endpoint；③ selector 成员/default 修正；
// ④ route 死引用回 proxy-selector；⑤ idToTag/gateInvalidNodes 对账。
func (s *pruneState) pruneTagsClosure(
	singboxConfig map[string]any,
	config *Config,
	seedTags map[string]bool,
	origin string, // check | detour
) error {
	outbounds := configObjectsList(singboxConfig, "outbounds")
	toRemove := map[string]bool{}
	queue := make([]string, 0, len(seedTags))
	for t := range seedTags {
		queue = append(queue, t)
	}
	for len(queue) > 0 {
		tag := queue[0]
		queue = queue[1:]
		if toRemove[tag] {
			continue
		}
		toRemove[tag] = true

		sid := s.tagToServerID(tag)
		if sid != "" {
			stlsTag := "stls-out-" + sid
			exists := false
			for _, ob := range outbounds {
				if outboundTag(ob) == stlsTag {
					exists = true
					break
				}
			}
			if exists && !toRemove[stlsTag] {
				queue = append(queue, stlsTag)
			}
		}
		for _, ob := range outbounds {
			detour, _ := ob["detour"].(string)
			if detour != "" && toRemove[detour] && !toRemove[outboundTag(ob)] {
				queue = append(queue, outboundTag(ob))
			}
		}
	}

	var selectedTag string
	if id := selectedServerID(config); id != "" && s.idToTag != nil {
		selectedTag = s.idToTag[id]
	}
	if selectedTag != "" && toRemove[selectedTag] {
		return fmt.Errorf("选中节点「%s」配置无效或其代理链依赖无效节点，请更换节点后重试", selectedTag)
	}

	keptOutbounds := make([]map[string]any, 0, len(outbounds))
	for _, ob := range outbounds {
		if !toRemove[outboundTag(ob)] {
			keptOutbounds = append(keptOutbounds, ob)
		}
	}
	writeObjectsList(singboxConfig, "outbounds", keptOutbounds)

	if endpoints := configObjectsList(singboxConfig, "endpoints"); len(endpoints) > 0 {
		keptEndpoints := make([]map[string]any, 0, len(endpoints))
		for _, ep := range endpoints {
			if !toRemove[outboundTag(ep)] {
				keptEndpoints = append(keptEndpoints, ep)
			}
		}
		writeObjectsList(singboxConfig, "endpoints", keptEndpoints)
	}

	for _, ob := range configObjectsList(singboxConfig, "outbounds") {
		typ := outboundType(ob)
		if typ != "selector" && typ != "urltest" {
			continue
		}
		members := stringMembers(ob["outbounds"])
		if members == nil {
			continue
		}
		kept := make([]string, 0, len(members))
		for _, member := range members {
			if !toRemove[member] {
				kept = append(kept, member)
			}
		}
		ob["outbounds"] = membersAny(kept)
		tag := outboundTag(ob)
		if tag == "proxy-selector" && len(kept) == 0 {
			return errors.New("没有可用的代理节点出站（全部节点未通过启动前配置校验）")
		}
		if def, ok := ob["default"].(string); ok && toRemove[def] {
			if next := PrunedSelectorDefault(tag, kept); next != "" {
				ob["default"] = next
			} else {
				delete(ob, "default")
			}
		}
	}

	fixRouteDeadReferences(singboxConfig)

	for tag := range toRemove {
		sid := s.tagToServerID(tag)
		if sid != "" {
			delete(s.idToTag, sid)
			if _, exists := s.invalidNodes[sid]; !exists {
				reason := "所依赖的节点被剔除（级联）"
				if origin == "detour" {
					reason = "代理链依赖的前置节点无效（detour 引用不存在）"
				} else if seedTags[tag] {
					reason = "配置无法通过 sing-box 校验"
				}
				s.invalidNodes[sid] = InvalidNodeInfo{ID: sid, Tag: tag, Reason: reason}
			}
		}
		s.logf("warn", "启动前配置校验已剔除非法出站「"+tag+"」")
	}
	return nil
}

// fixRouteDeadReferences：route action=route 的 outbound 死引用统一改写 proxy-selector。
func fixRouteDeadReferences(singboxConfig map[string]any) {
	valid := map[string]bool{}
	for _, ob := range configObjectsList(singboxConfig, "outbounds") {
		if tag := outboundTag(ob); tag != "" {
			valid[tag] = true
		}
	}
	for _, ep := range configObjectsList(singboxConfig, "endpoints") {
		if tag := outboundTag(ep); tag != "" {
			valid[tag] = true
		}
	}
	route, ok := singboxConfig["route"].(map[string]any)
	if !ok {
		return
	}
	for _, rule := range configObjectsList(route, "rules") {
		action, _ := rule["action"].(string)
		outbound, _ := rule["outbound"].(string)
		if action == "route" && outbound != "" && !valid[outbound] {
			rule["outbound"] = "proxy-selector"
		}
	}
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	line = strings.TrimSpace(line)
	if line != "" {
		return line
	}
	return strings.TrimSpace(s)
}

// checkAndPruneConfig：启动前校验门禁。就地剪 singboxConfig；FailOpen 校验器故障不阻断。
func (s *pruneState) checkAndPruneConfig(
	ctx context.Context,
	checker CheckFunc,
	singboxConfig map[string]any,
	config *Config,
) (pruned int, err error) {
	if checker == nil {
		return 0, nil
	}
	maxPrunes := len(serverObjects(config))
	if maxPrunes > 50 {
		maxPrunes = 50
	}
	for {
		stderr, failOpen, checkErr := checker(ctx, singboxConfig)
		if checkErr == nil {
			break
		}
		if failOpen {
			s.logf("warn", "启动前配置校验跳过（核心不可执行/校验超时），按现有配置直接启动")
			break
		}
		if stderr == "" {
			stderr = checkErr.Error()
		}
		line := firstLine(stderr)
		if pruned >= maxPrunes {
			return pruned, fmt.Errorf("配置校验失败：已剔除 %d 个非法节点仍无法通过校验（%s）", pruned, line)
		}

		obIdx, hasOb := ParseCheckOutboundIndex(stderr)
		epIdx, hasEp := 0, false
		if !hasOb {
			epIdx, hasEp = ParseCheckEndpointIndex(stderr)
		}
		var flagged map[string]any
		if hasOb {
			outbounds := configObjectsList(singboxConfig, "outbounds")
			if obIdx >= 0 && obIdx < len(outbounds) {
				flagged = outbounds[obIdx]
			}
		} else if hasEp {
			endpoints := configObjectsList(singboxConfig, "endpoints")
			if epIdx >= 0 && epIdx < len(endpoints) {
				flagged = endpoints[epIdx]
			}
		}
		if flagged == nil {
			return pruned, fmt.Errorf("配置校验失败：%s", line)
		}
		typ := outboundType(flagged)
		tag := outboundTag(flagged)
		nonNode := typ == "selector" || typ == "urltest" || typ == "direct" || typ == "block" ||
			tag == "proxy-selector" || tag == "probe-direct-in" || tag == "probe-proxy-in"
		if nonNode {
			return pruned, fmt.Errorf("配置校验失败：%s", line)
		}
		serverID := s.tagToServerID(tag)
		if serverID == "" {
			return pruned, fmt.Errorf("配置校验失败：%s", line)
		}
		if serverID == selectedServerID(config) {
			return pruned, fmt.Errorf("选中节点「%s」配置无效，无法启动，请更换节点后重试", tag)
		}
		if err := s.pruneTagsClosure(singboxConfig, config, map[string]bool{tag: true}, "check"); err != nil {
			return pruned, err
		}
		pruned++
	}
	if pruned > 0 {
		s.logf("warn", fmt.Sprintf("启动前配置校验剔除了 %d 个非法节点，已用剩余节点启动", pruned))
	}
	return pruned, nil
}
