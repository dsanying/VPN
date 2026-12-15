package business

// ---- measurement-identity.ts 移植：与宿主无关的传输身份输入 ----

// NodeMeasurementIdentity：节点传输身份（剔除标签/时间戳/归属 id——providerName 保留，
// 与 TS spread 语义一致）。target 空串 = 不带 target 维度（核心控制器路径）。
func NodeMeasurementIdentity(node map[string]any, target string) string {
	transport := map[string]any{}
	for key, value := range node {
		switch key {
		case "id", "name", "createdAt", "updatedAt", "subscriptionId":
			continue
		}
		transport[key] = value
	}
	identity := map[string]any{"transport": transport}
	if target != "" {
		identity["target"] = target
	}
	if asStr(node["protocol"]) == "enterprise" {
		if revision, present := node["updatedAt"]; present {
			identity["enterpriseRevision"] = revision
		}
		identity["enterpriseProbeVersion"] = float64(4)
	}
	return canonicalJSON(identity)
}

// SubscriptionMeasurementIdentity：订阅测量身份（url + 默认 UA）。
func SubscriptionMeasurementIdentity(subscription map[string]any) string {
	return canonicalJSON([]any{subscription["url"], DefaultSubscriptionUserAgent})
}
