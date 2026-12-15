package subscription

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// YAML 1.2 core schema 解析（对齐 js-yaml CORE_SCHEMA + merge tag）：
//   null: ~/null/Null/NULL/空串(仅 plain 空) | bool: true/false（大小写变体）
//   int: 十进制/0o八进制/0x十六进制 | float: 小数/指数/.inf/.nan
//   其余一律 string——与 yaml.v3 的 YAML 1.1 解析（yes/no/on/off→bool）刻意分歧。
// merge key（<<）按 YAML merge 语义展开：后者（显式键）优先，多 merge 前者优先。

var (
	yamlIntRe   = regexp.MustCompile(`^[-+]?[0-9]+$`)
	yamlOctRe   = regexp.MustCompile(`^0o[0-7]+$`)
	yamlHexRe   = regexp.MustCompile(`^0x[0-9a-fA-F]+$`)
	yamlFloatRe = regexp.MustCompile(`^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$`)
)

func resolveYamlScalar(node *yaml.Node) any {
	if node.Tag == "!!str" || node.Style == yaml.SingleQuotedStyle || node.Style == yaml.DoubleQuotedStyle || node.Style == yaml.LiteralStyle || node.Style == yaml.FoldedStyle {
		return node.Value
	}
	v := node.Value
	switch v {
	case "~", "null", "Null", "NULL", "":
		if node.Tag == "!!null" || v == "" {
			return nil
		}
		return nil
	case "true", "True", "TRUE":
		return true
	case "false", "False", "FALSE":
		return false
	case ".inf", ".Inf", ".INF", "+.inf", "+.Inf", "+.INF":
		return math.Inf(1)
	case "-.inf", "-.Inf", "-.INF":
		return math.Inf(-1)
	case ".nan", ".NaN", ".NAN":
		return math.NaN()
	}
	if yamlIntRe.MatchString(v) {
		if n, err := strconv.ParseFloat(strings.ReplaceAll(v, "_", ""), 64); err == nil {
			return n
		}
	}
	if yamlOctRe.MatchString(v) {
		if n, err := strconv.ParseInt(v[2:], 8, 64); err == nil {
			return float64(n)
		}
	}
	if yamlHexRe.MatchString(v) {
		if n, err := strconv.ParseInt(v[2:], 16, 64); err == nil {
			return float64(n)
		}
	}
	if yamlFloatRe.MatchString(v) {
		clean := strings.ReplaceAll(v, "_", "")
		// YAML 1.2 float 须有 '.' 或指数；纯整数已在上面捕获
		if strings.ContainsAny(clean, ".eE") {
			if n, err := strconv.ParseFloat(clean, 64); err == nil {
				return n
			}
		}
	}
	// 下划线数字（js-yaml 不支持?）——保守按 string
	return v
}

// yamlNodeToAny：yaml.v3 Node 树 → any，YAML 1.2 解析 + merge 展开 + 重复键后者胜（json:true）。
func yamlNodeToAny(node *yaml.Node) (any, error) {
	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) == 0 {
			return nil, nil
		}
		return yamlNodeToAny(node.Content[0])
	case yaml.AliasNode:
		if node.Alias == nil {
			return nil, fmt.Errorf("undefined alias")
		}
		return yamlNodeToAny(node.Alias)
	case yaml.ScalarNode:
		return resolveYamlScalar(node), nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(node.Content))
		for _, child := range node.Content {
			v, err := yamlNodeToAny(child)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		out := newOrderedMap()
		mergeValues := []map[string]any{} // 按出现序；先出现的 merge 优先
		for i := 0; i+1 < len(node.Content); i += 2 {
			keyNode := node.Content[i]
			valNode := node.Content[i+1]
			key := keyNode.Value
			if keyNode.Tag == "!!merge" || key == "<<" {
				// merge 值：单 mapping 或 mapping 序列
				resolved, err := resolveMergeValue(valNode)
				if err != nil {
					return nil, err
				}
				mergeValues = append(mergeValues, resolved...)
				continue
			}
			v, err := yamlNodeToAny(valNode)
			if err != nil {
				return nil, err
			}
			out.set(key, v) // 重复键后者胜（位置不变，JS 对象语义）
		}
		// merge 展开：显式键优先；多 merge 先出现优先。实现：逆序填充缺失键。
		if len(mergeValues) > 0 {
			for i := len(mergeValues) - 1; i >= 0; i-- {
				for k, v := range mergeValues[i] {
					if _, exists := out.values[k]; !exists {
						out.set(k, v)
					}
				}
			}
		}
		return *out, nil
	}
	return nil, nil
}

func resolveMergeValue(node *yaml.Node) ([]map[string]any, error) {
	if node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	switch node.Kind {
	case yaml.MappingNode:
		v, err := yamlNodeToAny(node)
		if err != nil {
			return nil, err
		}
		if m, ok := objOf(v); ok {
			return []map[string]any{m}, nil
		}
	case yaml.SequenceNode:
		var out []map[string]any
		for _, child := range node.Content {
			if child.Kind == yaml.AliasNode && child.Alias != nil {
				child = child.Alias
			}
			v, err := yamlNodeToAny(child)
			if err != nil {
				return nil, err
			}
			if m, ok := objOf(v); ok {
				out = append(out, m)
			}
		}
		return out, nil
	}
	return nil, nil
}

// loadClashYAML：tryLoadClashDoc 的 Go 对应。错误消息与 js-yaml 不同文（豁免，语义同为「YAML 解析失败」包装）。
func loadClashYAML(trimmed string) (any, error) {
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(trimmed), &node); err != nil {
		return nil, fmt.Errorf("Clash YAML 解析失败: %s", err.Error())
	}
	if len(node.Content) == 0 {
		return nil, fmt.Errorf("检测到 Clash 订阅特征，但文档结构异常（非对象）")
	}
	v, err := yamlNodeToAny(&node)
	if err != nil {
		return nil, fmt.Errorf("Clash YAML 解析失败: %s", err.Error())
	}
	if _, ok := objOf(v); !ok {
		return nil, fmt.Errorf("检测到 Clash 订阅特征，但文档结构异常（非对象）")
	}
	return v, nil
}
