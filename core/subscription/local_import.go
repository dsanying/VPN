package subscription

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// LocalImportSubscription：本地导入识别出的 Clash proxy-providers（不联网拉取）。
type LocalImportSubscription struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// LocalImportResult：本地导入解析中间结果（已识别格式/节点候选，最终完整性门控由业务层做）。
type LocalImportResult struct {
	Format        string
	Nodes         []map[string]any
	Subscriptions []LocalImportSubscription
	Warnings      []string
	CustomWrapped int
	Skipped       int
	Failed        int
}

var subscriptionURLRe = regexp.MustCompile(`(?i)^https?://`)

// ParseLocalContent：TS PortableImportParser.parseLocalContent 的 Go 移植。
// 只解析不联网（proxy-providers 仅提取 name/url）；最终节点完整性门控在 business 层。
func ParseLocalContent(text string) (*LocalImportResult, error) {
	trimmed := strings.TrimSpace(normalizeSubscriptionInput(text))
	if len([]byte(trimmed)) > maxBodyBytes {
		return nil, errors.New("导入内容过大")
	}
	now := nowISO()
	result := &LocalImportResult{
		Format:        "unknown",
		Nodes:         []map[string]any{},
		Subscriptions: []LocalImportSubscription{},
		Warnings:      []string{},
	}
	warnings := &result.Warnings
	// candidate 可能是 *ServerConfig（转 map）或原生/custom map。
	appendServer := func(server *ServerConfig, clearSource bool) {
		raw, err := json.Marshal(server)
		if err != nil {
			return
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return
		}
		if clearSource {
			delete(m, "subscriptionId")
			delete(m, "providerName")
		}
		result.Nodes = append(result.Nodes, m)
	}
	appendMap := func(m map[string]any) {
		result.Nodes = append(result.Nodes, m)
	}

	collectClash := func(doc map[string]any) {
		r := ParseClashProxies(doc["proxies"], "", now)
		for _, server := range r.Servers {
			appendServer(server, true)
		}
		result.Skipped += r.Skipped
		result.Failed += r.Failed
		*warnings = append(*warnings, r.Warnings...)
		if providers, ok := objOf(doc["proxy-providers"]); ok {
			for name, raw := range providers {
				pv, ok := objOf(raw)
				if !ok {
					continue
				}
				kind := ""
				if t, ok := pv["type"].(string); ok {
					kind = strings.ToLower(t)
				}
				rawURL := ""
				if u, ok := pv["url"].(string); ok {
					rawURL = strings.TrimSpace(u)
				}
				if (kind == "http" || kind == "") && subscriptionURLRe.MatchString(rawURL) {
					result.Subscriptions = append(result.Subscriptions, LocalImportSubscription{Name: name, URL: rawURL})
				}
			}
		}
	}

	if trimmed != "" {
		// 1. JSON：sing-box / Xray / JSON 编码 Clash / native 节点
		if jsonVal, isJSON := tryParseJSON(trimmed); isJSON {
			if obj, ok := objOf(jsonVal); ok {
				if _, hasProtocol := obj["protocol"].(string); hasProtocol {
					result.Format = "native"
					node := map[string]any{}
					for k, v := range obj {
						if k == "subscriptionId" || k == "providerName" {
							continue
						}
						node[k] = v
					}
					node["id"] = newUUIDv4()
					node["createdAt"] = now
					node["updatedAt"] = now
					appendMap(node)
				} else if outbounds, isArr := obj["outbounds"].([]any); isArr {
					looksXray := false
					for _, rawOb := range outbounds {
						ob, ok := objOf(rawOb)
						if !ok {
							continue
						}
						_, hasProtocol := ob["protocol"].(string)
						_, hasType := ob["type"]
						if hasProtocol && !hasType {
							looksXray = true
							break
						}
					}
					if looksXray {
						result.Format = "xray"
						r := ParseXrayOutbounds(outbounds, now)
						for _, server := range r.Servers {
							appendServer(server, false)
						}
						result.Skipped += r.Skipped
						result.Failed += r.Failed
						*warnings = append(*warnings, r.Warnings...)
					} else {
						result.Format = "singbox"
						mapped := ParseSingboxOutbounds(outbounds, "", nil)
						for _, server := range mapped {
							server.SubscriptionID = nil
							server.ProviderName = nil
							created := now
							server.CreatedAt = &created
							updated := now
							server.UpdatedAt = &updated
							appendServer(server, false)
						}
						supportedInputs := 0
						for _, rawOb := range outbounds {
							ob, ok := objOf(rawOb)
							if !ok {
								continue
							}
							t, ok := ob["type"].(string)
							if !ok || strings.TrimSpace(t) == "" {
								continue
							}
							if singboxSupportedTypes[t] {
								supportedInputs++
								continue
							}
							if singboxInternalTypes[t] {
								continue
							}
							tag := t
							if rawTag, ok := ob["tag"].(string); ok && strings.TrimSpace(rawTag) != "" {
								tag = strings.TrimSpace(rawTag)
							}
							address, _ := ob["server"].(string)
							port := 0.0
							if p, ok := ob["server_port"].(float64); ok {
								port = p
							}
							appendMap(map[string]any{
								"id":       newUUIDv4(),
								"name":     tag,
								"protocol": "custom",
								"address":  address,
								"port":     port,
								"customSettings": map[string]any{
									"outbound": ob,
								},
								"createdAt": now,
								"updatedAt": now,
							})
							result.CustomWrapped++
						}
						if mappedLen := len(mapped); supportedInputs > mappedLen {
							result.Failed += supportedInputs - mappedLen
						}
					}
				} else {
					_, hasProxies := obj["proxies"].([]any)
					_, hasProviders := objOf(obj["proxy-providers"])
					if hasProxies || hasProviders {
						result.Format = "clash"
						collectClash(obj)
					}
				}
			}
		}

		// 2. Clash YAML
		if result.Format == "unknown" && ClashProbe(trimmed) {
			result.Format = "clash"
			doc, err := loadClashYAML(trimmed)
			if err != nil {
				return nil, err
			}
			if docMap, ok := objOf(doc); ok {
				collectClash(docMap)
			}
		}

		// 3/4. 分享链接 / Base64
		if result.Format == "unknown" {
			decoded := trimmed
			if !strings.Contains(decoded, "://") {
				if d, err := decodeBase64Utf8(decoded); err == nil {
					decoded = d
				}
			}
			if strings.Contains(decoded, "://") {
				result.Format = "links"
				lines := []string{}
				for _, rawLine := range strings.Split(decoded, "\n") {
					line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
					if line != "" {
						lines = append(lines, line)
					}
				}
				seenSubscriptions := map[string]bool{}
				noopWarn := func(string, string) {}
				for _, line := range lines {
					if subscriptionURLRe.MatchString(line) {
						parsed, err := url.Parse(line)
						if err != nil || parsed.Scheme == "" || parsed.Host == "" {
							result.Skipped++
							continue
						}
						hasCredentials := false
						if parsed.User != nil {
							_, hasPassword := parsed.User.Password()
							hasCredentials = parsed.User.Username() != "" || hasPassword
						}
						if !hasCredentials {
							href := parsed.String()
							if !seenSubscriptions[href] {
								seenSubscriptions[href] = true
								host := strings.TrimPrefix(parsed.Hostname(), "www.")
								result.Subscriptions = append(result.Subscriptions, LocalImportSubscription{Name: host, URL: href})
							}
							continue
						}
						// 带用户信息（naive 等）继续按分享链接解析。
					}
					if !IsSupportedShareURL(line) {
						result.Skipped++
						continue
					}
					server, err := ParseShareURL(line, noopWarn)
					if err != nil {
						result.Failed++
						continue
					}
					server.SubscriptionID = nil
					server.ProviderName = nil
					created := now
					server.CreatedAt = &created
					updated := now
					server.UpdatedAt = &updated
					appendServer(server, false)
				}
			}
		}
	}
	if result.Format == "unknown" {
		return nil, fmt.Errorf("无法识别文件格式")
	}
	return result, nil
}
