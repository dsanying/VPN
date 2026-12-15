package runtime

import "encoding/json"

// 语料 reality 场景的用户输入是占位公钥 "pk"（非合法 x25519 公钥）——内核正确拒绝。
// 这本身证明 ValidateConfig 能拦截非法密钥；但端到端启动验证需要可实例化输入，
// 故测试将占位公钥替换为真实 x25519 公钥（base64 rawurl，32 字节）。
// 替换仅针对 reality 公钥字段，不改任何其他语义。
const validRealityPublicKey = "NDEAWkrNlItsE2D6CLPO5Ob3G4PB5FK1FlBhA6lAGg4"

// patchRealityInput 在用户配置 JSON  bytes 层面替换 realitySettings.publicKey 占位值。
func patchRealityInput(raw []byte) []byte {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw
	}
	patchRealityNode(v)
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return out
}

// patchRealityConfig 在生成的 sing-box 配置对象层面替换 reality.public_key 占位值。
func patchRealityConfig(cfg map[string]any) {
	patchRealityNode(cfg)
}

func patchRealityNode(v any) {
	switch node := v.(type) {
	case map[string]any:
		if rs, ok := node["realitySettings"].(map[string]any); ok {
			if rs["publicKey"] == "pk" {
				rs["publicKey"] = validRealityPublicKey
			}
		}
		if r, ok := node["reality"].(map[string]any); ok {
			if r["public_key"] == "pk" {
				r["public_key"] = validRealityPublicKey
			}
		}
		for _, child := range node {
			patchRealityNode(child)
		}
	case []any:
		for _, child := range node {
			patchRealityNode(child)
		}
	}
}
