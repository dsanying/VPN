package subscription

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
)

// orderedMap：保序对象。JS 对象键插入序即语义（proxy-providers 编排顺序、
// 告警聚合顺序），Go map 无序会丢该维度。JSON/YAML 解码产物中的对象一律用本类型；
// 出口（compatibilitySettings.outbound 等）经 deepCopyAny 转回普通 map（键序在语义比对中无关）。

type orderedMap struct {
	keys   []string
	values map[string]any
}

func newOrderedMap() *orderedMap {
	return &orderedMap{values: map[string]any{}}
}

func (o *orderedMap) set(key string, value any) {
	if _, exists := o.values[key]; !exists {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
}

func (o *orderedMap) get(key string) (any, bool) {
	v, ok := o.values[key]
	return v, ok
}

// objOf：透明解包 orderedMap / map[string]any —— 所有访问器统一走这里。
func objOf(v any) (map[string]any, bool) {
	switch x := v.(type) {
	case orderedMap:
		return x.values, true
	case *orderedMap:
		if x == nil {
			return nil, false
		}
		return x.values, true
	case map[string]any:
		return x, true
	}
	return nil, false
}

// orderedKeys：对象键的插入序（无序类型返回 nil）。
func orderedKeys(v any) []string {
	switch x := v.(type) {
	case orderedMap:
		return x.keys
	case *orderedMap:
		if x == nil {
			return nil
		}
		return x.keys
	}
	return nil
}

// parseJSONOrdered：json.Decoder 流式 token 驱动，对象产 orderedMap（保插入序、重复键后者胜且不移位——
// JS 对象语义：重复赋值不改变首次插入位置）。数字统一 float64（与 json.Unmarshal 一致）。
func parseJSONOrdered(text string) (any, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	return decodeJSONValue(dec)
}

func decodeJSONValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			obj := newOrderedMap()
			for dec.More() {
				ktok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := ktok.(string)
				if !ok {
					return nil, fmt.Errorf("invalid JSON object key")
				}
				val, err := decodeJSONValue(dec)
				if err != nil {
					return nil, err
				}
				obj.set(key, val)
			}
			if _, err := dec.Token(); err != nil { // closing '}'
				return nil, err
			}
			return *obj, nil
		case '[':
			var arr []any
			for dec.More() {
				val, err := decodeJSONValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, val)
			}
			if _, err := dec.Token(); err != nil { // closing ']'
				return nil, err
			}
			if arr == nil {
				arr = []any{}
			}
			return arr, nil
		}
		return nil, fmt.Errorf("unexpected delim %v", t)
	case string:
		return t, nil
	case float64:
		return t, nil
	case json.Number:
		n, err := strconv.ParseFloat(string(t), 64)
		if err != nil {
			return nil, err
		}
		return n, nil
	case bool:
		return t, nil
	case nil:
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected token")
}

// jsonOrderedValid：与 JSON.parse 的「是否 JSON」判定同语义——parseJSONOrdered 成败即分流信号。
func tryParseJSON(trimmed string) (any, bool) {
	v, err := parseJSONOrdered(trimmed)
	if err != nil {
		return nil, false
	}
	return v, true
}
