package core

// speedtest_convert.go — SpeedTestNode 的 raw map ↔ 类型化 ServerConfig 转换。
// 指纹保真依赖原始 JSON 形态：TS 对象「键缺失 vs 值为 null」语义在 Go 经 null 剔除近似
// （TS optional undefined = 键缺席；类型化 marshal 的 nil 指针 emitted-as-null 与之同义）。

import "encoding/json"

func serverConfigFromRaw(raw map[string]any) ServerConfig {
	data, err := json.Marshal(raw)
	if err != nil {
		return ServerConfig{}
	}
	var cfg ServerConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return ServerConfig{}
	}
	return cfg
}

func serverConfigToRaw(cfg ServerConfig) map[string]any {
	data, err := json.Marshal(cfg)
	if err != nil {
		return map[string]any{}
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return map[string]any{}
	}
	return stripNulls(raw).(map[string]any)
}

// stripNulls：递归剔除对象中的 null 值键（近似 TS undefined=缺席语义）；数组元素原样保留。
func stripNulls(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			if item == nil {
				continue
			}
			out[k] = stripNulls(item)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = stripNulls(item)
		}
		return out
	default:
		return v
	}
}
