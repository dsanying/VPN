package business

import (
	"context"
	"encoding/json"
	"net"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ---- 诊断导出（portable-diagnostics.ts 等价，Android 结构事实 + 脱敏日志） ----

type diagnosticIdentifier struct {
	value       string
	placeholder string
}

func looksLikeIPAddress(value string) bool {
	return net.ParseIP(strings.TrimSpace(value)) != nil || strings.Contains(value, ":")
}

// collectNodeIdentifiers：收集节点域名/IP/名称，报告末尾统一替换为占位符，防止节点身份入报告。
func collectNodeIdentifiers(config map[string]any) []diagnosticIdentifier {
	out := []diagnosticIdentifier{}
	seen := map[string]bool{}
	domainN, ipN, nameN := 0, 0, 0
	add := func(raw any, nameKind bool) {
		text, ok := raw.(string)
		if !ok {
			return
		}
		value := strings.TrimSpace(text)
		if value == "" || (nameKind && len(value) < 4) {
			return
		}
		key := strings.ToLower(value)
		if seen[key] {
			return
		}
		seen[key] = true
		var placeholder string
		if nameKind {
			nameN++
			placeholder = "<node-" + itoaSmall(nameN) + ">"
		} else if looksLikeIPAddress(value) {
			ipN++
			placeholder = "<ip-" + itoaSmall(ipN) + ">"
		} else {
			domainN++
			placeholder = "<domain-" + itoaSmall(domainN) + ">"
		}
		out = append(out, diagnosticIdentifier{value: value, placeholder: placeholder})
	}
	var walkHosts func(value any)
	walkHosts = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			for key, child := range v {
				normalized := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(key))
				if normalized == "host" || normalized == "hostname" || normalized == "server" ||
					normalized == "sni" || normalized == "servername" || normalized == "address" || normalized == "exitnode" {
					if text, ok := child.(string); ok {
						add(text, false)
					}
				}
				walkHosts(child)
			}
		case []any:
			for _, child := range v {
				walkHosts(child)
			}
		}
	}
	if servers, ok := config["servers"].([]any); ok {
		for _, raw := range servers {
			server, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			add(server["address"], false)
			if tls, ok := server["tlsSettings"].(map[string]any); ok {
				add(tls["serverName"], false)
			}
			if ws, ok := server["wsSettings"].(map[string]any); ok {
				if headers, ok := ws["headers"].(map[string]any); ok {
					for key, value := range headers {
						if strings.EqualFold(key, "host") {
							add(value, false)
						}
					}
				}
			}
			if httpSettings, ok := server["httpSettings"].(map[string]any); ok {
				if headers, ok := httpSettings["headers"].(map[string]any); ok {
					for key, value := range headers {
						if strings.EqualFold(key, "host") {
							switch hv := value.(type) {
							case string:
								add(hv, false)
							case []any:
								for _, item := range hv {
									add(item, false)
								}
							}
						}
					}
				}
				if hosts, ok := httpSettings["host"].([]any); ok {
					for _, item := range hosts {
						add(item, false)
					}
				}
			}
			if shadowTLS, ok := server["shadowTlsSettings"].(map[string]any); ok {
				add(shadowTLS["sni"], false)
			}
			if tailscale, ok := server["tailscaleSettings"].(map[string]any); ok {
				add(tailscale["hostname"], false)
				add(tailscale["exitNode"], false)
			}
			for _, key := range []string{"customSettings", "compatibilitySettings", "xhttpSettings"} {
				if nested, ok := server[key].(map[string]any); ok {
					if key == "customSettings" || key == "compatibilitySettings" {
						if outbound, ok := nested["outbound"]; ok {
							walkHosts(outbound)
						}
					} else {
						walkHosts(nested)
					}
				}
			}
			add(server["name"], true)
		}
	}
	return out
}

func itoaSmall(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

func isIdentifierByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '.' || b == '-'
}

// redactNodeIdentifiers：长值优先、大小写不敏感、边界锚定替换（与 TS redactIdentifiers 同口径）。
func redactNodeIdentifiers(text string, identifiers []diagnosticIdentifier) string {
	if text == "" || len(identifiers) == 0 {
		return text
	}
	sorted := append([]diagnosticIdentifier(nil), identifiers...)
	sort.SliceStable(sorted, func(i, j int) bool { return len(sorted[i].value) > len(sorted[j].value) })
	alternatives := make([]string, 0, len(sorted))
	placeholders := map[string]string{}
	for _, item := range sorted {
		alternatives = append(alternatives, regexp.QuoteMeta(item.value))
		placeholders[strings.ToLower(item.value)] = item.placeholder
	}
	pattern, err := regexp.Compile("(?i)" + strings.Join(alternatives, "|"))
	if err != nil {
		return text
	}
	matches := pattern.FindAllStringIndex(text, -1)
	if len(matches) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		if start < last {
			continue
		}
		boundary := true
		if start > 0 && isIdentifierByte(text[start-1]) {
			boundary = false
		}
		if end < len(text) && isIdentifierByte(text[end]) {
			boundary = false
		}
		if !boundary {
			continue
		}
		b.WriteString(text[last:start])
		if replacement, ok := placeholders[strings.ToLower(text[start:end])]; ok {
			b.WriteString(replacement)
		} else {
			b.WriteString(text[start:end])
		}
		last = end
	}
	b.WriteString(text[last:])
	return b.String()
}

func markdownFence(body string) string {
	maxRun, run := 0, 0
	for i := range len(body) {
		if body[i] == '`' {
			run++
			if run > maxRun {
				maxRun = run
			}
		} else {
			run = 0
		}
	}
	width := 3
	if maxRun+1 > width {
		width = maxRun + 1
	}
	fence := strings.Repeat("`", width)
	return fence + "\n" + body + "\n" + fence
}

func jsonFence(value any) string {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return ""
	}
	return markdownFence(string(encoded))
}

func (rt *ServiceRuntime) exportDiagnostics(ctx context.Context, native NativeHost) (any, error) {
	config, err := rt.Config.Read()
	if err != nil {
		return nil, err
	}
	entries, err := rt.Logs.Read()
	if err != nil {
		return nil, err
	}
	info, err := native.ClientInfo(ctx)
	if err != nil {
		return nil, err
	}
	state := rt.Core.Snapshot()
	language := asStr(config["language"])
	english := strings.HasPrefix(strings.ToLower(language), "en")

	serverCount := 0
	protocols := map[string]int{}
	if servers, ok := config["servers"].([]any); ok {
		serverCount = len(servers)
		for _, raw := range servers {
			if server, ok := raw.(map[string]any); ok {
				protocols[asStr(server["protocol"])]++
			}
		}
	}
	subscriptionCount := 0
	if subscriptions, ok := config["subscriptions"].([]any); ok {
		subscriptionCount = len(subscriptions)
	}
	ruleCount := 0
	if rules, ok := config["customRules"].([]any); ok {
		ruleCount = len(rules)
	}

	recentLines := make([]string, 0, len(entries))
	appLines := make([]string, 0, len(entries))
	for _, entry := range entries {
		encoded, _ := json.Marshal(entry)
		recentLines = append(recentLines, string(encoded))
		line := "[" + asStr(entry["level"]) + "] " + asStr(entry["timestamp"]) +
			" [" + asStr(entry["source"]) + "] " + asStr(entry["message"])
		if stack := asStr(entry["stack"]); stack != "" {
			line += "\n" + stack
		}
		appLines = append(appLines, line)
	}
	recentEvents := RedactLogText(strings.Join(recentLines, "\n"))
	appLogTail := RedactLogText(strings.Join(appLines, "\n"))

	generatedAt := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	heading := func(zh, en string) string {
		if english {
			return en
		}
		return zh
	}
	lines := []string{
		"# " + heading("暗影VPN 诊断报告", "ShadowVPN diagnostic report"),
		"",
		heading(
			"本报告由应用自动生成；节点凭据、订阅地址与日志中的敏感字段已脱敏。",
			"This report is generated locally; credentials, subscription URLs and sensitive log fields are redacted.",
		),
		"",
		"## " + heading("应用与环境", "Application and environment"),
		"",
		"- " + heading("生成时间", "Generated at") + ": " + generatedAt,
		"- " + heading("客户端版本", "Client version") + ": " + info.AppVersion,
		"- " + heading("内核版本", "Core version") + ": " + info.SingBoxVersion,
		"- " + heading("系统", "System") + ": " + info.Platform + " " + info.Arch + " " + info.OSVersion,
		"",
		"## " + heading("运行状态", "Runtime"),
		"",
		"- " + heading("代理模式", "Proxy mode") + ": " + asStr(config["proxyMode"]),
		"- " + heading("VPN 运行中", "VPN running") + ": " + boolText(state.Running, english),
		"- " + heading("运行方式", "Mode") + ": android-vpn-service",
		"",
		"## " + heading("配置结构（仅计数与协议，无凭据）", "Configuration shape (counts and protocols only)"),
		"",
		jsonFence(map[string]any{
			"serverCount":       serverCount,
			"subscriptionCount": subscriptionCount,
			"ruleCount":         ruleCount,
			"protocols":         protocols,
			"singboxConfig":     map[string]any{"available": false, "reason": "Native configuration is not exposed to the renderer"},
		}),
		"",
		"## " + heading("日志证据", "Logging evidence"),
		"",
		jsonFence(map[string]any{
			"reportSchema": 2,
			"retained":     len(entries),
			"timeZone":     time.Now().Location().String(),
			"scope":        "bounded-portable-history",
			"limitations": []string{
				"Android system logcat and native crash dumps are not included",
				"Native configuration is intentionally not exposed to the renderer",
			},
		}),
		"",
		"## " + heading("最近应用事件（已脱敏）", "Recent application events (redacted)"),
		"",
		markdownFence(recentEvents),
		"",
		"## " + heading("应用日志（已脱敏）", "Application log (redacted)"),
		"",
		markdownFence(appLogTail),
		"",
		"## " + heading("内核日志", "Core log"),
		"",
		markdownFence(""),
		"",
	}
	report := strings.Join(lines, "\n")
	report = redactNodeIdentifiers(report, collectNodeIdentifiers(config))
	now := time.Now()
	name := "shadowvpn-diagnostic-" + now.Format("2006-01-02") + ".md"
	canceled, err := native.ExportDocument(ctx, name, report)
	if err != nil {
		return nil, err
	}
	if canceled {
		return map[string]any{"success": false, "error": "cancelled"}, nil
	}
	return map[string]any{"success": true}, nil
}

func boolText(value bool, english bool) string {
	if english {
		if value {
			return "yes"
		}
		return "no"
	}
	if value {
		return "是"
	}
	return "否"
}
