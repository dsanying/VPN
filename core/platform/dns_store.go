package platform

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
)

// DNSMarkerStore 是 DNS 接管 intent/原始值快照的持久化边界。
type DNSMarkerStore interface {
	Load() (*SystemDNSMarker, error)
	Save(marker *SystemDNSMarker) error
	Clear() error
}

type fileDNSMarkerStore struct{ path string }

func NewFileDNSMarkerStore(path string) DNSMarkerStore { return fileDNSMarkerStore{path: path} }

func (s fileDNSMarkerStore) Load() (*SystemDNSMarker, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return nil, err
	}
	var marker SystemDNSMarker
	if json.Unmarshal(raw, &marker) != nil || marker.ControlledIP == "" || marker.Original == nil {
		return nil, nil
	}
	marker.OriginalOrder = orderedKeysFromJSONObject(raw, "original", marker.Original)
	return &marker, nil
}

func (s fileDNSMarkerStore) Save(marker *SystemDNSMarker) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	raw, err := marshalSystemDNSMarker(marker)
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, raw, 0o600)
}

func (s fileDNSMarkerStore) Clear() error {
	if err := os.Remove(s.path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// SystemDNSMarker 的 original 键顺序是桌面版命令序列语义的一部分（TS Object.keys
// 保留 JSON 对象插入序）。OriginalOrder 不序列化，由文件读写层按 JSON 对象顺序恢复。
func marshalSystemDNSMarker(marker *SystemDNSMarker) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(`{"controlledIp":`)
	controlled, err := json.Marshal(marker.ControlledIP)
	if err != nil {
		return nil, err
	}
	buf.Write(controlled)
	buf.WriteString(`,"original":{`)
	keys := orderedOriginalKeys(marker.Original, marker.OriginalOrder)
	for i, key := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		keyRaw, _ := json.Marshal(key)
		valueRaw, err := json.Marshal(marker.Original[key])
		if err != nil {
			return nil, err
		}
		buf.Write(keyRaw)
		buf.WriteByte(':')
		buf.Write(valueRaw)
	}
	buf.WriteString(`},"at":`)
	at, _ := json.Marshal(marker.At)
	buf.Write(at)
	if marker.TunInet4Address != "" {
		buf.WriteString(`,"tunInet4Address":`)
		address, _ := json.Marshal(marker.TunInet4Address)
		buf.Write(address)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func orderedOriginalKeys(original map[string][]string, preferred []string) []string {
	if original == nil {
		return []string{}
	}
	out := []string{}
	seen := map[string]bool{}
	for _, key := range preferred {
		if _, ok := original[key]; ok && !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}
	rest := []string{}
	for key := range original {
		if !seen[key] {
			rest = append(rest, key)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// orderedKeysFromJSONObject 提取顶层 objectName 成员的键顺序。失败时回退排序序，
// 不影响 marker 内容本身的失败安全语义。
func orderedKeysFromJSONObject(raw []byte, objectName string, values map[string][]string) []string {
	// encoding/json 不保留对象顺序；用 Decoder token 流只找顶层 objectName 的键序。
	decoder := json.NewDecoder(bytes.NewReader(raw))
	order := []string{}
	inOriginal := false
	depth := 0
	for {
		token, err := decoder.Token()
		if err != nil {
			break
		}
		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{', '[':
				depth++
			case '}', ']':
				if inOriginal && delim == '}' && depth == 2 {
					if len(order) == 0 {
						return orderedOriginalKeys(values, nil)
					}
					return order
				}
				depth--
			}
			continue
		}
		key, ok := token.(string)
		if !ok {
			continue
		}
		if !inOriginal {
			if depth == 1 && key == objectName {
				next, err := decoder.Token()
				if err != nil {
					break
				}
				if delim, ok := next.(json.Delim); ok && delim == '{' {
					depth++
					inOriginal = true
				}
			}
			continue
		}
		if depth == 2 {
			order = append(order, key)
		}
	}
	if len(order) == 0 {
		return orderedOriginalKeys(values, nil)
	}
	return order
}
