package core

import (
	"encoding/json"
	"errors"
)

// BuildAndroidNodeProbeConfig：单节点探测配置（TS buildAndroidNodeProbeConfig 等价）。
// 只编译该节点完整 detour 链，强制 global 模式并清空规则，去掉 inbounds/services，
// 使探测成为纯 dial-only 配置（无入站流量可嗅探/劫持）。
func BuildAndroidNodeProbeConfig(node map[string]any, saved map[string]any, host AndroidCoreHost) (configJSON, tag string, err error) {
	rawNode, err := json.Marshal(node)
	if err != nil {
		return "", "", err
	}
	var nodeConfig ServerConfig
	if err := json.Unmarshal(rawNode, &nodeConfig); err != nil {
		return "", "", err
	}
	if nodeConfig.ID == "" {
		return "", "", errors.New("Invalid node identity")
	}
	rawSaved, err := json.Marshal(saved)
	if err != nil {
		return "", "", err
	}
	var userConfig UserConfig
	if err := json.Unmarshal(rawSaved, &userConfig); err != nil {
		return "", "", err
	}
	chain, err := serverDetourChain(nodeConfig, userConfig.Servers)
	if err != nil {
		return "", "", err
	}
	selected := nodeConfig.ID
	userConfig.Servers = chain
	userConfig.SelectedServerID = &selected
	userConfig.ProxyMode = "global"
	userConfig.CustomRules = []Rule{}
	userConfig.AppRules = []AppRule{}
	generated, err := BuildAndroidCoreConfig(&userConfig, host)
	if err != nil {
		return "", "", err
	}
	delete(generated, "inbounds")
	delete(generated, "services")
	if route, ok := generated["route"].(map[string]any); ok {
		route["rules"] = []any{}
	}
	encoded, err := json.Marshal(generated)
	if err != nil {
		return "", "", err
	}
	return string(encoded), tagFor(nodeConfig), nil
}
