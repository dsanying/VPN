package subscription

import (
	"fmt"
	"sort"
	"strings"
)

// subscription-content-parser.ts 的 Go 移植：四分支（JSON-singbox / JSON-Clash / Clash-YAML / URL-list）
// + proxy-providers 编排。网络拉取由宿主注入 FetchFunc（SSRF guard/UA/超时归宿主）。
// 与 TS 的差异：TS 侧 provider fetch 是并发 + 15s 超时；Go 侧结果等价（按声明序拼接），
// 并发性由宿主 fetcher 自行保证（语义面不受影响）。

type FetchFunc func(url string) (string, error)

type ContentResult struct {
	Servers         []*ServerConfig
	Partial         bool
	HasPartial      bool
	FailedProviders []string
}

type contentError struct{ msg string }

func (e *contentError) Error() string { return e.msg }

const maxBodyBytes = 10 * 1024 * 1024

type Parser struct {
	Fetch FetchFunc
	Log   *ParseLog
}

func (p *Parser) logWarn(msg string) {
	if p.Log != nil {
		p.Log.add("warn", msg, "Subscription")
	}
}
func (p *Parser) logInfo(msg string) {
	if p.Log != nil {
		p.Log.add("info", msg, "Subscription")
	}
}

// ParseSubscriptionContent：对外入口（归一化 BOM/CR 后内部分支）。
func (p *Parser) ParseSubscriptionContent(trimmed, subscriptionID string, allowProviders, throwOnEmpty bool) (*ContentResult, error) {
	return p.parseInner(normalizeSubscriptionInput(trimmed), subscriptionID, allowProviders, throwOnEmpty)
}

func (p *Parser) parseInner(trimmed, subscriptionID string, allowProviders, throwOnEmpty bool) (*ContentResult, error) {
	if len([]byte(trimmed)) > maxBodyBytes {
		return nil, &contentError{"订阅内容体积超过上限"}
	}

	// ── 1. JSON 分支 ──
	jsonVal, isJSON := tryParseJSON(trimmed)
	if isJSON {
		if obj, ok := objOf(jsonVal); ok {
			if outbounds, isArr := obj["outbounds"].([]any); isArr {
				looksXray := false
				for _, ob := range outbounds {
					if m, ok := objOf(ob); ok {
						_, hasProtocol := m["protocol"]
						_, hasType := m["type"]
						if hasProtocol && !hasType {
							looksXray = true
							break
						}
					}
				}
				if looksXray {
					result := ParseXrayOutbounds(outbounds, nowISO())
					for _, s := range result.Servers {
						s.SubscriptionID = new(subscriptionID)
					}
					if len(result.Servers) == 0 && throwOnEmpty {
						return nil, &contentError{"Xray subscription contains no usable nodes"}
					}
					for _, w := range result.Warnings {
						p.logWarn(w)
					}
					return &ContentResult{
						Servers:    result.Servers,
						Partial:    result.Failed > 0 || result.Skipped > 0,
						HasPartial: result.Failed > 0 || result.Skipped > 0,
					}, nil
				}
				p.logInfo("检测到 sing-box JSON 格式，解析 outbounds...")
				servers := ParseSingboxOutbounds(outbounds, subscriptionID, p.Log)
				if len(servers) == 0 {
					if throwOnEmpty {
						return nil, &contentError{"sing-box 订阅解析得到 0 个可用节点"}
					}
					return &ContentResult{Servers: nil}, nil
				}
				p.logInfo(fmt.Sprintf("成功从 sing-box 订阅解析了 %d 个节点", len(servers)))
				return &ContentResult{Servers: servers}, nil
			}
			_, hasProxies := obj["proxies"].([]any)
			_, hasProviders := objOf(obj["proxy-providers"])
			if hasProxies || hasProviders {
				p.logInfo("检测到 JSON 编码的 Clash 配置，解析 proxies...")
				return p.handleClashDoc(jsonVal, subscriptionID, allowProviders, throwOnEmpty)
			}
		}
	}

	// ── 2. Clash YAML ──
	if ClashProbe(trimmed) {
		p.logInfo("检测到 Clash YAML 格式，解析 proxies...")
		doc, err := loadClashYAML(trimmed)
		if err != nil {
			return nil, err
		}
		docMap, _ := objOf(doc)
		_, hasProxies := docMap["proxies"].([]any)
		_, hasProviders := objOf(docMap["proxy-providers"])
		if !hasProxies && !hasProviders {
			return nil, &contentError{"检测到 Clash 订阅特征，但 proxies/proxy-providers 结构异常"}
		}
		return p.handleClashDoc(doc, subscriptionID, allowProviders, throwOnEmpty)
	}

	// ── 3/4. URL list ──
	decodedContent := trimmed
	if !strings.Contains(decodedContent, "://") {
		if decoded, err := decodeBase64Utf8(decodedContent); err == nil {
			decodedContent = decoded
		} else {
			p.logWarn("尝试 Base64 解码失败，可能原本就是明文")
		}
	}

	var lines []string
	for _, line := range strings.Split(decodedContent, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			lines = append(lines, t)
		}
	}
	var servers []*ServerConfig
	now := nowISO()
	failedLines := 0
	unsupportedSchemes := map[string]int{}
	var schemeOrder []string
	warnSink := func(level, message string) {
		if p.Log != nil {
			p.Log.add(level, message, "ProtocolParser")
		}
	}
	for _, line := range lines {
		if IsSupportedShareURL(line) {
			server, err := ParseShareURL(line, warnSink)
			if err != nil {
				failedLines++
				p.logWarn(fmt.Sprintf("解析订阅中的节点失败: %s", err.Error()))
			} else {
				server.SubscriptionID = new(subscriptionID)
				server.CreatedAt = new(now)
				server.UpdatedAt = new(now)
				servers = append(servers, server)
			}
		} else if strings.Contains(line, "://") {
			scheme := strings.ToLower(strings.TrimSpace(strings.SplitN(line, "://", 2)[0]))
			if _, seen := unsupportedSchemes[scheme]; !seen {
				schemeOrder = append(schemeOrder, scheme)
			}
			unsupportedSchemes[scheme]++
		}
	}
	if len(unsupportedSchemes) > 0 {
		var parts []string
		for _, s := range schemeOrder {
			parts = append(parts, fmt.Sprintf("%s(%d)", s, unsupportedSchemes[s]))
		}
		p.logWarn(fmt.Sprintf("跳过不支持的协议链接: %s", strings.Join(parts, ", ")))
	}

	if len(servers) == 0 {
		hadURLlines := false
		for _, l := range lines {
			if strings.Contains(l, "://") {
				hadURLlines = true
				break
			}
		}
		if throwOnEmpty {
			if hadURLlines {
				return nil, &contentError{"订阅中的节点 URL 均无法解析（协议不支持或格式错误），解析得到 0 个可用节点"}
			}
			return nil, &contentError{"无法识别订阅格式：既非 sing-box JSON，也未发现可解析的节点 URL（可能 Base64 解码失败或格式不受支持）"}
		}
		return &ContentResult{Servers: nil}, nil
	}
	skippedTotal := failedLines
	for _, c := range unsupportedSchemes {
		skippedTotal += c
	}
	suffix := ""
	if skippedTotal > 0 {
		suffix = fmt.Sprintf("（另有 %d 条被跳过/失败，详见上方告警）", skippedTotal)
	}
	p.logInfo(fmt.Sprintf("成功从订阅解析了 %d 个节点%s", len(servers), suffix))
	return &ContentResult{Servers: servers}, nil
}

// handleClashDoc：内联 proxies + provider 编排 + 合并去重。
func (p *Parser) handleClashDoc(docAny any, subscriptionID string, allowProviders, throwOnEmpty bool) (*ContentResult, error) {
	doc, _ := objOf(docAny)
	now := nowISO()
	inline := ParseClashProxies(doc["proxies"], subscriptionID, now)
	for _, w := range inline.Warnings {
		p.logWarn(w)
	}

	var providerServers []*ServerConfig
	partial := false
	var failedProviders []string

	providersRaw, hasProvidersKey := doc["proxy-providers"]
	if hasProvidersKey {
		if _, isMap := objOf(providersRaw); isMap {
			if !allowProviders {
				p.logWarn("provider 内容再嵌套 proxy-providers，已忽略（不递归，深度封顶 2 层）")
			} else {
				result := p.resolveProxyProviders(providersRaw, subscriptionID, now)
				providerServers = result.servers
				partial = result.anyFailed
				failedProviders = result.failedProviders
				for _, w := range result.warnings {
					p.logWarn(w)
				}
			}
		}
	}

	merged := DedupeByFingerprint(append(inline.Servers, providerServers...))

	if len(merged) == 0 {
		if throwOnEmpty {
			return nil, &contentError{fmt.Sprintf("Clash 订阅解析得到 0 个可用节点（跳过 %d、失败 %d）", inline.Skipped, inline.Failed)}
		}
		return &ContentResult{
			Servers:         nil,
			Partial:         partial,
			HasPartial:      partial,
			FailedProviders: failedProviders,
		}, nil
	}

	partialNote := ""
	if partial {
		partialNote = "（部分 provider 失败，本次将 merge-only 防穿仓）"
	}
	p.logInfo(fmt.Sprintf("Clash 订阅解析完成：内联 %d + provider %d → 去重后 %d 个节点%s",
		len(inline.Servers), len(providerServers), len(merged), partialNote))
	return &ContentResult{
		Servers:         merged,
		Partial:         partial,
		HasPartial:      partial,
		FailedProviders: failedProviders,
	}, nil
}

type providersResult struct {
	servers         []*ServerConfig
	warnings        []string
	anyFailed       bool
	failedProviders []string
	succeeded       int
	attempted       int
}

const defaultMaxProviders = 8

func (p *Parser) resolveProxyProviders(providersRaw any, subscriptionID, now string) providersResult {
	result := providersResult{}
	// Object.entries 顺序 = 插入序：providers 经 orderedMap 解码承载（见 ordered.go）。
	providers, _ := objOf(providersRaw)
	var names []string
	if keys := orderedKeys(providersRaw); keys != nil {
		names = keys
	} else {
		for k := range providers {
			names = append(names, k)
		}
		sort.Strings(names) // 退化路径仅求确定性（正常链路恒有序）
	}
	if len(names) > defaultMaxProviders {
		result.warnings = append(result.warnings, fmt.Sprintf("proxy-providers 数量 %d 超上限 %d，已截断", len(names), defaultMaxProviders))
		names = names[:defaultMaxProviders]
	}

	type settled struct {
		ok        bool
		name      string
		servers   []*ServerConfig
		warnings  []string
		reason    string
		permanent bool
	}
	var outcomes []settled

	for _, name := range names {
		outcome := func() settled {
			rawProvider := providers[name]
			prov, ok := objOf(rawProvider)
			if !ok || prov == nil {
				return settled{ok: false, name: name, reason: "配置非对象", permanent: true}
			}
			typeStr, _ := asStr(prov["type"])
			typeLower := strings.ToLower(typeStr)
			if typeLower == "file" {
				return settled{ok: false, name: name, reason: "type:file 不支持（安全面，忽略）", permanent: true}
			}
			if typeLower != "http" {
				desc := typeLower
				if desc == "" {
					desc = "(缺省)"
				}
				return settled{ok: false, name: name, reason: fmt.Sprintf("不支持的 provider type: %s", desc), permanent: true}
			}
			url, _ := asStr(prov["url"])
			if url == "" {
				return settled{ok: false, name: name, reason: "缺 url", permanent: true}
			}
			text, err := p.Fetch(url)
			if err != nil {
				return settled{ok: false, name: name, reason: err.Error(), permanent: false}
			}
			trimmed := strings.TrimSpace(text)
			parsed, err := p.ParseSubscriptionContent(trimmed, subscriptionID, false, false)
			if err != nil {
				return settled{ok: false, name: name, reason: err.Error(), permanent: false}
			}
			var provWarnings []string

			filter, _ := asStr(prov["filter"])
			excludeFilter, _ := asStr(prov["exclude-filter"])
			servers := parsed.Servers
			if filter != "" || excludeFilter != "" {
				var asNamed []any
				for _, s := range servers {
					asNamed = append(asNamed, map[string]any{"name": s.Name, "_s": s})
				}
				filtered := applyProviderFilters(asNamed, filter, excludeFilter, func(m string) {
					provWarnings = append(provWarnings, m)
				}, name)
				var kept []*ServerConfig
				for _, item := range filtered {
					if m, ok := objOf(item); ok {
						if s, ok := m["_s"].(*ServerConfig); ok {
							kept = append(kept, s)
						}
					}
				}
				servers = kept
			}
			if prov["override"] != nil {
				applyOverride(servers, prov["override"])
			}
			if len(servers) == 0 {
				return settled{ok: false, name: name, reason: "0 节点", permanent: true}
			}
			return settled{ok: true, name: name, servers: servers, warnings: provWarnings}
		}()
		outcomes = append(outcomes, outcome)
	}

	var failureDetails []string
	for _, o := range outcomes {
		if o.ok {
			result.succeeded++
			for _, s := range o.servers {
				s.ProviderName = new(o.name)
			}
			result.servers = append(result.servers, o.servers...)
			for _, w := range o.warnings {
				result.warnings = append(result.warnings, fmt.Sprintf("[%s] %s", o.name, w))
			}
		} else {
			if !o.permanent {
				result.anyFailed = true
				result.failedProviders = append(result.failedProviders, o.name)
			}
			failureDetails = append(failureDetails, fmt.Sprintf("%s(%s)", o.name, o.reason))
		}
	}
	result.attempted = len(names)
	if len(failureDetails) > 0 {
		result.warnings = append(result.warnings, fmt.Sprintf("proxy-providers %d/%d 成功，失败: %s",
			result.succeeded, result.attempted, strings.Join(failureDetails, ", ")))
	}
	return result
}
