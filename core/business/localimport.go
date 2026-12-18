package business

import (
	"strings"

	"github.com/dsanying/shadowvpn-core/config"
	"github.com/dsanying/shadowvpn-core/subscription"
)

// ParseLocalImport：本地导入解析 + 最终节点完整性门控（TS PortableImportParser 等价）。
// 仅保留 config.IsServerComplete 可接受、端口/名称合法的节点；custom 透传节点计入 unsupported。
func ParseLocalImport(text string) (any, error) {
	parsed, err := subscription.ParseLocalContent(text)
	if err != nil {
		return nil, err
	}
	nodes := make([]map[string]any, 0, len(parsed.Nodes))
	failed := parsed.Failed
	for _, node := range parsed.Nodes {
		protocol := strings.ToLower(asStr(node["protocol"]))
		portOK := protocol == "custom" || protocol == "tailscale"
		if !portOK {
			if port, ok := node["port"].(float64); ok && port >= 1 && port <= 65535 {
				portOK = true
			}
		}
		nameOK := strings.TrimSpace(asStr(node["name"])) != ""
		if config.IsServerComplete(node) && portOK && nameOK {
			nodes = append(nodes, node)
		} else {
			failed++
		}
	}
	subscriptions := make([]map[string]any, 0, len(parsed.Subscriptions))
	for _, item := range parsed.Subscriptions {
		subscriptions = append(subscriptions, map[string]any{"name": item.Name, "url": item.URL})
	}
	warnings := parsed.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	return map[string]any{
		"nodes":         nodes,
		"subscriptions": subscriptions,
		"stats": map[string]any{
			"imported":    len(nodes),
			"unsupported": parsed.CustomWrapped,
			"skipped":     parsed.Skipped,
			"failed":      failed,
		},
		"warnings": warnings,
		"format":   parsed.Format,
	}, nil
}
