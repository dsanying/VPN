package orchestrator

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"

	core "github.com/dsanying/shadowvpn-core"
)

const directServerID = "__direct__"

func isDirectSelection(id string) bool { return id == directServerID }

// stableStringify：TS ProxyManager.stableStringify——对象键排序、数组顺序保留、缺失键天然缺席。
// 必须手写数字规范化：ParseConfig 用 json.Number 保留词形，而 JS JSON.parse/stringify 会先压成
// float64（1 与 1.0、1e3 与 1000 在 TS 中严格等价）。Go encoding/json 直接输出词形会造成假差异。
func stableStringify(v any) string {
	var b strings.Builder
	appendStableJSON(&b, v)
	return b.String()
}

func appendStableJSON(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case json.Number:
		appendJSONNumber(b, x.String())
	case float64:
		appendJSONNumber(b, strconv.FormatFloat(x, 'g', -1, 64))
	case float32:
		appendJSONNumber(b, strconv.FormatFloat(float64(x), 'g', -1, 32))
	case int:
		appendJSONNumber(b, strconv.Itoa(x))
	case int64:
		appendJSONNumber(b, strconv.FormatInt(x, 10))
	case string:
		encoded, _ := json.Marshal(x)
		b.Write(encoded)
	case []any:
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			appendStableJSON(b, item)
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			key, _ := json.Marshal(k)
			b.Write(key)
			b.WriteByte(':')
			appendStableJSON(b, x[k])
		}
		b.WriteByte('}')
	default:
		encoded, err := json.Marshal(x)
		if err != nil {
			b.WriteString("null")
		} else {
			b.Write(encoded)
		}
	}
}

func appendJSONNumber(b *strings.Builder, lexical string) {
	f, err := strconv.ParseFloat(lexical, 64)
	if err != nil && f != math.Inf(1) && f != math.Inf(-1) {
		b.WriteString(lexical)
		return
	}
	// JS JSON.stringify：非有限数序列化为 null；-0 序列化为 0。
	if math.IsInf(f, 0) || math.IsNaN(f) {
		b.WriteString("null")
		return
	}
	if f == 0 {
		f = 0
	}
	// Go 的指数零填充（1e-07）与 JS（1e-7）表面不同，但作为等价键只需要稳定且单射；
	// 真正重要的是先经 float64 抹去原始词形差异。
	b.WriteString(strconv.FormatFloat(f, 'g', -1, 64))
}

func objectAt(m map[string]any, key string) (map[string]any, bool) {
	v, ok := m[key]
	if !ok {
		return nil, false
	}
	obj, ok := v.(map[string]any)
	return obj, ok
}

func arrayAt(m map[string]any, key string) []any {
	v, ok := m[key].([]any)
	if !ok {
		return nil
	}
	return v
}

func stringAt(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func boolAt(m map[string]any, key string) (bool, bool) {
	v, ok := m[key]
	if !ok {
		return false, false
	}
	b, ok := v.(bool)
	return b, ok
}

func jsonValueEqual(a map[string]any, ak string, b map[string]any, bk string) bool {
	av, ap := a[ak]
	bv, bp := b[bk]
	if ap != bp {
		return false
	}
	if !ap {
		return true
	}
	return stableStringify(av) == stableStringify(bv)
}

func selectedServerID(c *Config) string {
	if c == nil {
		return ""
	}
	s, _ := stringAt(c.Raw, "selectedServerId")
	return s
}

func proxyMode(c *Config) string {
	if c == nil {
		return "smart"
	}
	if s, ok := stringAt(c.Raw, "proxyMode"); ok && s != "" {
		return strings.ToLower(s)
	}
	return "smart"
}

func serverObjects(c *Config) []map[string]any {
	if c == nil {
		return nil
	}
	arr := arrayAt(c.Raw, "servers")
	out := make([]map[string]any, 0, len(arr))
	for _, v := range arr {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func serverID(server map[string]any) string {
	s, _ := stringAt(server, "id")
	return s
}

func serverByID(c *Config, id string) map[string]any {
	for _, s := range serverObjects(c) {
		if serverID(s) == id {
			return s
		}
	}
	return nil
}

func decodeServer(server map[string]any) core.ServerConfig {
	var out core.ServerConfig
	b, err := json.Marshal(server)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(b, &out)
	return out
}

// serverFingerprint：TS serverFingerprint——剔除 updatedAt/createdAt/providerName，保留其它全部键
// （含未来新增字段与 groupId），键序不敏感。
func serverFingerprint(server map[string]any) string {
	cp := deepCopyMap(server)
	delete(cp, "updatedAt")
	delete(cp, "createdAt")
	delete(cp, "providerName")
	return stableStringify(cp)
}

func computeServersFingerprint(c *Config) map[string]string {
	out := map[string]string{}
	for _, s := range serverObjects(c) {
		id := serverID(s)
		if id != "" {
			out[id] = serverFingerprint(s)
		}
	}
	return out
}

var retiredRuntimeKeys = []string{
	"autoCheckUpdate", "autoUpdateCore", "mainSessionViaProxy", "autoUpdateSubscriptionOnStart",
	"subscriptionUpdateIntervalHours", "blockQuic", "speedTestUrl", "logLevel", "diagnosticCapture",
	"helperPromptDismissed", "helperDisabledPromptDismissed", "helperUpgradePromptDismissed",
}

var retiredDNSKeys = []string{"enableFakeIp", "fakeIpToggleMigrated", "fakeIpTunAutoEnable"}

var generationIrrelevantKeys = []string{
	"autoStart", "silentStart", "autoConnect", "minimizeToTray", "autoLightweightMode",
	"desktopNotifications", "rememberWindowSize", "windowBounds", "autoSwitchNode",
	"restrictCoreUpdateToCompatibleMinor", "uiTheme", "tunStackMigrated", "tunMtuMigrated",
	"appRulesSeeded", "forceTun", "selectedServerId", "ghProxyPrefix", "subscriptions",
	"meshLoginFallbackDirect", "restartOnNodeChange", "language", "hardwareAcceleration", "windowEffects",
}

func trimValues(values any) []string {
	arr, ok := values.([]any)
	if !ok {
		return nil
	}
	out := []string{}
	for _, v := range arr {
		if s, ok := v.(string); ok {
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

func effectiveRuleConditions(rule map[string]any) []core.RuleCondition {
	if arr := arrayAt(rule, "conditions"); len(arr) > 0 {
		out := []core.RuleCondition{}
		for _, v := range arr {
			m, ok := v.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := stringAt(m, "type")
			out = append(out, core.RuleCondition{Type: typ, Values: trimValues(m["values"])})
		}
		return out
	}
	typ, _ := stringAt(rule, "type")
	return []core.RuleCondition{{Type: typ, Values: trimValues(rule["values"])}}
}

var externalConditionTypes = map[string]bool{
	"domain": true, "domainSuffix": true, "domainKeyword": true, "domainRegex": true,
	"ipCidr": true, "sourceIpCidr": true, "port": true, "sourcePort": true,
	"processName": true, "processPath": true, "processPathRegex": true,
}

// customRuleIsInline：planCustomRule 的 inline 判定。外化/ext-skip 在 norm 投影中同族处理。
func customRuleIsInline(rule map[string]any) bool {
	for _, c := range effectiveRuleConditions(rule) {
		if !externalConditionTypes[c.Type] {
			return true
		}
	}
	return false
}

func copyRuleForInlineProjection(rule map[string]any) map[string]any {
	cp := deepCopyMap(rule)
	delete(cp, "remarks")
	delete(cp, "targetServerId")
	return cp
}

func projectExternalRule(rule map[string]any) map[string]any {
	out := map[string]any{
		"__ext":          json.Number("1"),
		"targetServerId": nil,
		"bypassFakeIP":   false,
	}
	if id, ok := stringAt(rule, "id"); ok {
		out["id"] = id
	}
	if action, ok := stringAt(rule, "action"); ok {
		out["action"] = action
	}
	if cm, ok := rule["combineMode"]; ok {
		out["combineMode"] = cm
	} else {
		out["combineMode"] = nil
	}
	if bypass, ok := boolAt(rule, "bypassFakeIP"); ok {
		out["bypassFakeIP"] = bypass
	}
	conds := []any{}
	for _, c := range effectiveRuleConditions(rule) {
		conds = append(conds, map[string]any{
			"t":  c.Type,
			"ok": core.CondMatcherFields(c) != nil,
		})
	}
	out["conds"] = conds
	return out
}

func projectAppRule(rule map[string]any) map[string]any {
	out := map[string]any{"targetServerId": nil}
	if id, ok := stringAt(rule, "appId"); ok {
		out["appId"] = id
	}
	if action, ok := stringAt(rule, "action"); ok {
		out["action"] = action
	}
	if enabled, ok := boolAt(rule, "enabled"); ok {
		out["enabled"] = enabled
	}
	return out
}

// configGenerationNorm：TS configGenerationNorm。serverIDs!=nil 时 servers 先过滤到该引用集；
// 空集表示只比较非节点字段。返回稳定 JSON 串。
func configGenerationNorm(c *Config, serverIDs map[string]bool) string {
	if c == nil {
		return "null"
	}
	cp := deepCopyMap(c.Raw)
	for _, k := range retiredRuntimeKeys {
		delete(cp, k) // clearRetiredRuntimeSettings：彻底删除
	}
	for _, k := range generationIrrelevantKeys {
		cp[k] = nil // TS 投影显式置 null（键形是契约；undefined 输入也归一为 null）
	}
	if dns, ok := objectAt(cp, "dnsConfig"); ok {
		dns = deepCopyMap(dns)
		for _, k := range retiredDNSKeys {
			delete(dns, k)
		}
		dns["nodeResolverMigrated"] = nil
		cp["dnsConfig"] = dns
	}

	userRoutingActive := proxyMode(c) == "smart"
	custom := []any{}
	if userRoutingActive {
		for _, rv := range arrayAt(cp, "customRules") {
			rule, ok := rv.(map[string]any)
			if !ok {
				continue
			}
			enabled, _ := boolAt(rule, "enabled")
			if !enabled {
				continue
			}
			if customRuleIsInline(rule) {
				custom = append(custom, copyRuleForInlineProjection(rule))
			} else {
				custom = append(custom, projectExternalRule(rule))
			}
		}
	}
	cp["customRules"] = custom

	apps := []any{}
	if userRoutingActive {
		for _, rv := range arrayAt(cp, "appRules") {
			if rule, ok := rv.(map[string]any); ok {
				apps = append(apps, projectAppRule(rule))
			}
		}
	}
	cp["appRules"] = apps

	servers := serverObjects(&Config{Raw: cp})
	filtered := make([]map[string]any, 0, len(servers))
	for _, s := range servers {
		if serverIDs == nil || serverIDs[serverID(s)] {
			filtered = append(filtered, s)
		}
	}
	sort.SliceStable(filtered, func(i, j int) bool { return serverID(filtered[i]) < serverID(filtered[j]) })
	fps := make([]any, 0, len(filtered))
	for _, s := range filtered {
		fps = append(fps, serverFingerprint(s))
	}
	cp["servers"] = fps
	return stableStringify(cp)
}

// ConfigGenerationNorm 导出给宿主/测试做生成等价判定；nil serverIDs 表示全量节点。
func ConfigGenerationNorm(c *Config, serverIDs map[string]bool) string {
	return configGenerationNorm(c, serverIDs)
}

// customEndpointCarriesTraffic：递归扫描 custom endpoint raw JSON 的承载流量语义键。
func customEndpointCarriesTraffic(raw any) bool {
	keys := map[string]bool{
		"system": true, "system_interface": true, "allowed_ips": true,
		"routes": true, "route_address": true, "route_exclude_address": true,
		"accept_routes": true, "advertise_routes": true, "exit_node": true,
	}
	var walk func(v any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				if walk(e) {
					return true
				}
			}
		case map[string]any:
			for k, e := range x {
				if keys[k] || walk(e) {
					return true
				}
			}
		}
		return false
	}
	return walk(raw)
}

// referencedServerIDs：选中/启用规则目标 + detour 传递闭包 + 保守 endpoint/custom endpoint。
func referencedServerIDs(c *Config) map[string]bool {
	out := map[string]bool{}
	if c == nil {
		return out
	}
	byID := map[string]map[string]any{}
	for _, s := range serverObjects(c) {
		byID[serverID(s)] = s
	}
	stack := []string{}
	seed := func(id string) {
		if id != "" && !isDirectSelection(id) {
			stack = append(stack, id)
		}
	}
	seed(selectedServerID(c))
	for _, rv := range arrayAt(c.Raw, "customRules") {
		rule, ok := rv.(map[string]any)
		if !ok {
			continue
		}
		if enabled, _ := boolAt(rule, "enabled"); enabled {
			if target, _ := stringAt(rule, "targetServerId"); target != "" {
				seed(target)
			}
		}
	}
	for _, rv := range arrayAt(c.Raw, "appRules") {
		rule, ok := rv.(map[string]any)
		if !ok {
			continue
		}
		if enabled, _ := boolAt(rule, "enabled"); enabled {
			if target, _ := stringAt(rule, "targetServerId"); target != "" {
				seed(target)
			}
		}
	}
	for _, s := range serverObjects(c) {
		protocol, _ := stringAt(s, "protocol")
		p := strings.ToLower(protocol)
		if p == "wireguard" || p == "tailscale" {
			seed(serverID(s))
			continue
		}
		if custom, ok := objectAt(s, "customSettings"); ok {
			if isEndpoint, _ := boolAt(custom, "isEndpoint"); isEndpoint && customEndpointCarriesTraffic(custom["outbound"]) {
				seed(serverID(s))
			}
		}
	}
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if out[id] {
			continue
		}
		out[id] = true
		s := byID[id]
		if s == nil {
			continue
		}
		if detour, _ := stringAt(s, "detour"); detour != "" {
			if byID[detour] != nil {
				stack = append(stack, detour)
			}
		}
	}
	return out
}

// ReferencedServerIDs 导出引用闭包（订阅同步与待应用差集共用同一真值）。
func ReferencedServerIDs(c *Config) map[string]bool { return referencedServerIDs(c) }

// canSkipRestartForAddedUnreferenced：非对称 defer 安全模型。
func canSkipRestartForAddedUnreferenced(oldCfg, nextCfg *Config) bool {
	if !jsonValueEqual(oldCfg.Raw, "selectedServerId", nextCfg.Raw, "selectedServerId") {
		return false
	}
	empty := map[string]bool{}
	if configGenerationNorm(oldCfg, empty) != configGenerationNorm(nextCfg, empty) {
		return false
	}
	oldByID := map[string]map[string]any{}
	for _, s := range serverObjects(oldCfg) {
		oldByID[serverID(s)] = s
	}
	newByID := map[string]map[string]any{}
	for _, s := range serverObjects(nextCfg) {
		newByID[serverID(s)] = s
	}
	refOld := referencedServerIDs(oldCfg)
	refNext := referencedServerIDs(nextCfg)
	for _, s := range serverObjects(oldCfg) {
		id := serverID(s)
		if !refOld[id] && !refNext[id] {
			continue
		}
		n := newByID[id]
		if n == nil || serverFingerprint(n) != serverFingerprint(s) {
			return false
		}
	}
	for _, s := range serverObjects(nextCfg) {
		id := serverID(s)
		if oldByID[id] == nil && refNext[id] {
			return false
		}
	}
	return true
}

// CanSkipRestartForAddedUnreferenced 导出该纯判据，名保留 TS 来源（现语义含未引用删/改 defer）。
func CanSkipRestartForAddedUnreferenced(oldCfg, nextCfg *Config) bool {
	return canSkipRestartForAddedUnreferenced(oldCfg, nextCfg)
}
