package desktop

// ProxyManager.generateSingBoxConfig 装配直译（纯配置生成部分——无进程编排/热重启/文件系统副作用）。
// 输入 UserConfig + Host（显式宿主事实），输出完整配置文档 + idToTagMap + ruleTargetMap。

import (
	"errors"
	"strings"
)

// GenerateResult：generateSingBoxConfig 的三件产出（config 文档 + 两映射——hotSwitch/clash_api 回读载体）。
type GenerateResult struct {
	Config        map[string]any
	IDToTagMap    map[string]string
	RuleTargetMap map[string]RuleTarget
	// CustomRuleFilesDegraded：外化自定义规则文件未落盘、已降级 inline（TS customRuleFilesDegraded 实例态）。
	CustomRuleFilesDegraded bool
}

type RuleTarget struct {
	SelectorTag string `json:"selectorTag"`
	MemberTag   string `json:"memberTag"`
}

// withRaceOff：race server 未就绪（raceServerPort=0）时强制 resolveNodeDomainsAhead=false。
func withRaceOff(config *UserConfig) *UserConfig {
	cp := *config
	dns := DNSConfig{}
	if config.DNSConfig != nil {
		dns = *config.DNSConfig
	}
	off := false
	dns.ResolveNodeDomainsAhead = &off
	cp.DNSConfig = &dns
	return &cp
}

// buildLogConfig：singbox-log-builder.ts 直译。
func buildLogConfig(config *UserConfig, host *Host) map[string]any {
	logConfig := map[string]any{
		"level":     "info", // RUNTIME_POLICY.logLevel
		"timestamp": true,
	}
	if config.DisableLogFile {
		logConfig["disabled"] = true
		return logConfig
	}
	isTunMode := strings.ToLower(config.ProxyModeType) == "tun"
	writesLogToFile := isTunMode &&
		(host.Platform == "darwin" || host.Platform == "win32" || host.Platform == "linux")
	if writesLogToFile {
		logConfig["output"] = host.singboxLogPath()
	}
	return logConfig
}

// fixRouteDeadReferences：指向不存在出站的 route 规则统一改写 proxy-selector。
func fixRouteDeadReferences(singboxConfig map[string]any) {
	validTags := map[string]bool{}
	for _, o := range configList(singboxConfig, "outbounds") {
		if m, ok := o.(map[string]any); ok {
			if t, ok := m["tag"].(string); ok && t != "" {
				validTags[t] = true
			}
		}
	}
	for _, e := range configList(singboxConfig, "endpoints") {
		if m, ok := e.(map[string]any); ok {
			if t, ok := m["tag"].(string); ok && t != "" {
				validTags[t] = true
			}
		}
	}
	route, _ := singboxConfig["route"].(map[string]any)
	if route == nil {
		return
	}
	for _, rAny := range configList(route, "rules") {
		rule, ok := rAny.(map[string]any)
		if !ok {
			continue
		}
		action, _ := rule["action"].(string)
		outbound, _ := rule["outbound"].(string)
		if action == "route" && outbound != "" && !validTags[outbound] {
			rule["outbound"] = "proxy-selector"
		}
	}
}

func configList(m map[string]any, key string) []any {
	if list, ok := m[key].([]any); ok {
		return list
	}
	return nil
}

// GenerateSingBoxConfig：纯配置生成装配。与 TS 同序：outbounds → dns/inbounds/route → experimental
// → compat dialPorts → endpoints → services → fixRouteDeadReferences → 映射回填。
//
// 返回 error 对应 TS throw（'Selected server not found' / naive 不可用 / 无可用出站 / 选中节点 detour 死引用）。
func GenerateSingBoxConfig(config *UserConfig, resolvedIps map[string]string, host *Host) (*GenerateResult, error) {
	// race server 未就绪 → 强制 race off（cfg 供 outbounds/dns；route/inbounds/log 用原 config）。
	cfg := config
	if host.RaceServerPort <= 0 {
		cfg = withRaceOff(config)
	}

	isDirect := isDirectSelection(config.SelectedServerID)
	var selectedServer *ServerConfig
	if !isDirect {
		if config.SelectedServerID != nil {
			selectedServer = findServer(config.Servers, *config.SelectedServerID)
		}
		if selectedServer == nil {
			return nil, errors.New("Selected server not found")
		}
		if !isNodeUsable(*selectedServer, host) {
			return nil, errors.New(naiveUnavailableReason(*selectedServer, host))
		}
	}

	idToTagMap := buildIdToTagMap(config.Servers)

	gateInvalidNodes := map[string]InvalidNodeInfo{}
	outRes, err := buildOutbounds(selectedServer, cfg, idToTagMap, host, gateInvalidNodes)
	if err != nil {
		return nil, err
	}
	pendingEndpoints := outRes.pendingEndpoints
	pendingRuleSelectors := outRes.pendingRuleSelectors

	singboxConfig := map[string]any{}
	singboxConfig["log"] = buildLogConfig(config, host)
	singboxConfig["dns"] = buildDnsConfig(cfg, "proxy-selector", idToTagMap, host, pendingEndpoints)
	singboxConfig["inbounds"] = buildInbounds(config, resolvedIps, host)
	singboxConfig["outbounds"] = outRes.outbounds

	degraded := false
	routeCfg := buildRouteConfig(config, idToTagMap, host, pendingEndpoints, func() { degraded = true })
	singboxConfig["route"] = routeCfg

	singboxConfig["experimental"] = map[string]any{
		"cache_file": map[string]any{
			"enabled":      true,
			"path":         host.cachePath(),
			"cache_id":     "shadowvpn-dns-v2",
			"store_fakeip": true,
			"store_dns":    true,
		},
	}

	// 兼容性内核桥 dial 入站（compat-dial-<id> + route unshift）。
	for _, id := range sortedKeys(host.CompatDialPorts) {
		port := host.CompatDialPorts[id]
		server := findServer(config.Servers, id)
		var target string
		if server != nil && server.Detour != nil {
			target = idToTagMap[*server.Detour]
		}
		if target == "" {
			return nil, errors.New("Compatibility proxy chain target missing")
		}
		tag := "compat-dial-" + id
		singboxConfig["inbounds"] = append(singboxConfig["inbounds"].([]any), map[string]any{
			"type": "mixed", "tag": tag, "listen": "127.0.0.1", "listen_port": port,
		})
		rules := configList(routeCfg, "rules")
		routeCfg["rules"] = append([]any{map[string]any{
			"inbound": []any{tag}, "action": "route", "outbound": target,
		}}, rules...)
	}

	// endpoints 顶层注入。
	if len(pendingEndpoints) > 0 {
		singboxConfig["endpoints"] = pendingEndpoints
	}

	// sing-box 1.14 管理 API services 注入。
	if host.hasManagementAPI() {
		service := map[string]any{
			"type":        "api",
			"listen":      "127.0.0.1",
			"listen_port": host.TailscaleAPIPort,
		}
		if config.ClashAPISecret != "" {
			service["secret"] = config.ClashAPISecret
		}
		if config.SingboxDashboard {
			detour := "direct"
			if f, ok := routeCfg["final"].(string); ok && f != "" {
				detour = f
			}
			httpClient := map[string]any{"detour": detour}
			dashboard := map[string]any{"enabled": true, "http_client": httpClient}
			if host.DashboardServeDir != "" {
				dashboard["path"] = host.DashboardServeDir
			}
			service["dashboard"] = dashboard
		}
		singboxConfig["services"] = []any{service}
	}

	fixRouteDeadReferences(singboxConfig)

	// gate 剔除节点从 idToTagMap 删除（防热切换复活幽灵 tag）。
	for id := range gateInvalidNodes {
		delete(idToTagMap, id)
	}

	// ruleTargetMap 回填：仅保留仍存在于 outbounds 的 rule-sel selector。
	liveSelectorTags := map[string]bool{}
	for _, o := range configList(singboxConfig, "outbounds") {
		if m, ok := o.(map[string]any); ok {
			if m["type"] == "selector" {
				if t, ok := m["tag"].(string); ok {
					liveSelectorTags[t] = true
				}
			}
		}
	}
	ruleTargetMap := map[string]RuleTarget{}
	for _, r := range pendingRuleSelectors {
		if liveSelectorTags[r.SelectorTag] {
			ruleTargetMap[r.RuleKey] = RuleTarget{SelectorTag: r.SelectorTag, MemberTag: r.MemberTag}
		}
	}

	return &GenerateResult{
		Config:                  singboxConfig,
		IDToTagMap:              idToTagMap,
		RuleTargetMap:           ruleTargetMap,
		CustomRuleFilesDegraded: degraded,
	}, nil
}

// naiveUnavailableReason：按平台区分文案（copy-failed 状态是 ResourceManager 实例态——host 未注入，按 no-lib 处理）。
func naiveUnavailableReason(server ServerConfig, host *Host) string {
	if host.Platform == "darwin" {
		return `选中的节点「` + server.Name + `」是 NaiveProxy，但当前 macOS 核心未内置 cronet（暂无官方预编译库）。请选择其它协议的节点。`
	}
	return `选中的节点「` + server.Name + `」是 NaiveProxy，但未找到 libcronet 核心库。请选择其它协议的节点。`
}

func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	// 稳定序（TS Map 插入序——host 注入方负责有序构造；此处排序确定性优先）。
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}
