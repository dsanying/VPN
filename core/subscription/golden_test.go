package subscription

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 黄金语料语义等价测试：遍历 poc/golden-subscription 五份语料（分享链接 103 / sing-box 9 /
// clash 8 / clash-yaml 5 / 端到端内容 21，合计 146 场景）。输入为语料自带原物，Go 输出与语料
// 输出做递归深度相等（键序无关）。
//
// 豁免清单（逐条登记，禁止宽泛豁免）：
//  1. clash-yaml「invalid」与 content「clash-yaml-invalid」：yaml 解析失败的错误文本豁免逐字相等，
//     仅比对前缀 "Clash YAML 解析失败: "。理由：js-yaml 的错误文本带行列号与源码片段（如
//     "unexpected end of the stream within a flow collection (2:14)\n\n 1 | proxies:..."），
//     是 js-yaml 专有格式，逐字复刻等于移植整个 js-yaml 解析器；语义面（失败这一事实 + 包装前缀
//     + 失败场景节点级不误判）完全等价。错误后缀仍断言非空。
//  2. id/createdAt/updatedAt：TS 侧 crypto.randomUUID() 与时间戳为非确定性噪声，提取时已归一化
//     为 "ID"/"NOW"；Go 侧测试前同样归一化。字段存在性仍逐键比对（归一化不改变键集合）。
//
// 除以上两条外无任何豁免：协议字段保留、传输白名单、错误消息文本全部逐字比对。

func goldenDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join("..", "..", "poc", "golden-subscription")
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("黄金语料目录不可达: %v", err)
	}
	return dir
}

func loadCorpus(t *testing.T, name string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(goldenDir(t), name))
	if err != nil {
		t.Fatalf("语料读取失败 %s: %v", name, err)
	}
	var cases []map[string]any
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatalf("语料解析失败 %s: %v", name, err)
	}
	return cases
}

// semanticEqual：递归深度相等。对象按键（键序无关）、数组按序。
func semanticEqual(a, b any, path string, diffs *[]string) {
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok {
			*diffs = append(*diffs, fmt.Sprintf("%s: 类型不等 object vs %T", path, b))
			return
		}
		for k := range av {
			if _, ok := bv[k]; !ok {
				*diffs = append(*diffs, fmt.Sprintf("%s.%s: Go 输出缺失键（语料有）", path, k))
			}
		}
		for k, bv2 := range bv {
			av2, ok := av[k]
			if !ok {
				*diffs = append(*diffs, fmt.Sprintf("%s.%s: Go 输出缺失键", path, k))
				continue
			}
			semanticEqual(av2, bv2, path+"."+k, diffs)
		}
	case []any:
		bv, ok := b.([]any)
		if !ok {
			*diffs = append(*diffs, fmt.Sprintf("%s: 类型不等 array vs %T", path, b))
			return
		}
		if len(av) != len(bv) {
			*diffs = append(*diffs, fmt.Sprintf("%s: 数组长度 %d != %d", path, len(av), len(bv)))
			return
		}
		for i := range av {
			semanticEqual(av[i], bv[i], fmt.Sprintf("%s[%d]", path, i), diffs)
		}
	default:
		if fmt.Sprintf("%v", a) != fmt.Sprintf("%v", b) || fmt.Sprintf("%T", a) != fmt.Sprintf("%T", b) {
			*diffs = append(*diffs, fmt.Sprintf("%s: 值不等 %v(%T) != %v(%T)", path, a, a, b, b))
		}
	}
}

func compareJSON(t *testing.T, label string, expected json.RawMessage, actual any) {
	t.Helper()
	actualJSON, err := json.Marshal(actual)
	if err != nil {
		t.Fatalf("%s: Go 输出无法序列化: %v", label, err)
	}
	var a, b any
	if err := json.Unmarshal(expected, &a); err != nil {
		t.Fatalf("%s: 语料反序列化失败: %v", label, err)
	}
	if err := json.Unmarshal(actualJSON, &b); err != nil {
		t.Fatalf("%s: Go 输出反序列化失败: %v", label, err)
	}
	var diffs []string
	semanticEqual(a, b, "", &diffs)
	if len(diffs) > 0 {
		if len(diffs) > 10 {
			diffs = diffs[:10]
		}
		t.Errorf("%s: %d 处差异:\n%s", label, len(diffs), strings.Join(diffs, "\n"))
	}
}

func marshalNormalizedServers(servers []*ServerConfig) []any {
	out := []any{}
	for _, s := range servers {
		data, _ := json.Marshal(s)
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		// 与提取侧同口径归一化（存在性保留、值归一）
		if _, ok := m["id"]; ok {
			m["id"] = "ID"
		}
		if _, ok := m["createdAt"]; ok {
			m["createdAt"] = "NOW"
		}
		if _, ok := m["updatedAt"]; ok {
			m["updatedAt"] = "NOW"
		}
		out = append(out, m)
	}
	return out
}

func entriesOrEmpty(l *ParseLog) []LogEntry {
	if l.Entries == nil {
		return []LogEntry{}
	}
	return l.Entries
}

func warningsOrEmpty(w []string) []string {
	if w == nil {
		return []string{}
	}
	return w
}

func stringsOrEmpty(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// assertRealIdentities：归一化豁免的反噬护栏——对比仍走归一化（噪声字段），但解析输出的
// 原始身份必须真实：id 非字面 "UUID"/非空且场景内两两唯一；createdAt/updatedAt 非字面 "NOW"
// 且为合法 ISO8601 毫秒时间戳（TS crypto.randomUUID + Date.toISOString 语义）。
var isoMillisRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`)
var uuidV4Re = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func assertRealIdentities(t *testing.T, label string, servers []*ServerConfig) {
	t.Helper()
	seen := map[string]string{}
	for i, s := range servers {
		at := fmt.Sprintf("%s[%d]", label, i)
		if s.ID == "" || s.ID == "UUID" {
			t.Errorf("%s: id 为空或字面占位 %q", at, s.ID)
		} else {
			if !uuidV4Re.MatchString(s.ID) {
				t.Errorf("%s: id 非 UUID v4 形态: %q", at, s.ID)
			}
			if prev, dup := seen[s.ID]; dup {
				t.Errorf("%s: id 与 %s 重复（%s）——同批节点身份碰撞", at, prev, s.ID)
			}
			seen[s.ID] = at
		}
		for _, ts := range []struct {
			key string
			val *string
		}{{"createdAt", s.CreatedAt}, {"updatedAt", s.UpdatedAt}} {
			if ts.val == nil {
				continue
			}
			if *ts.val == "NOW" {
				t.Errorf("%s.%s: 字面占位 NOW", at, ts.key)
			} else if !isoMillisRe.MatchString(*ts.val) {
				t.Errorf("%s.%s: 非 ISO8601 毫秒时间戳: %q", at, ts.key, *ts.val)
			}
		}
	}
}

func rawJSON(v any) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}

func TestGoldenShareLinks(t *testing.T) {
	for _, c := range loadCorpus(t, "share-links.json") {
		name := c["name"].(string)
		t.Run(name, func(t *testing.T) {
			input := c["input"].(string)
			server, err := ParseShareURL(input, func(level, message string) {})
			if expectErr, hasErr := c["error"]; hasErr {
				if err == nil {
					t.Fatalf("期望错误 %v，实际解析成功", expectErr)
				}
				if err.Error() != expectErr.(string) {
					t.Fatalf("错误文本不等:\n语料: %s\nGo  : %s", expectErr, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("期望成功，实际错误: %s", err.Error())
			}
			assertRealIdentities(t, name, []*ServerConfig{server})
			compareJSON(t, name, rawJSON(c["server"]), marshalNormalizedServers([]*ServerConfig{server})[0])
		})
	}
}

func TestGoldenSingbox(t *testing.T) {
	for _, c := range loadCorpus(t, "singbox.json") {
		name := c["name"].(string)
		t.Run(name, func(t *testing.T) {
			inputRaw := rawJSON(c["input"])
			input, ok := tryParseJSON(string(inputRaw))
			if !ok {
				t.Fatalf("语料输入无法解析")
			}
			arr, _ := input.([]any)
			log := &ParseLog{}
			servers := ParseSingboxOutbounds(arr, "SUB", log)
			assertRealIdentities(t, name, servers)
			compareJSON(t, name+".servers", rawJSON(c["servers"]), marshalNormalizedServers(servers))
			compareJSON(t, name+".logs", rawJSON(c["logs"]), entriesOrEmpty(log))
		})
	}
}

func TestGoldenClash(t *testing.T) {
	for _, c := range loadCorpus(t, "clash.json") {
		name := c["name"].(string)
		t.Run(name, func(t *testing.T) {
			inputRaw := rawJSON(c["input"])
			input, _ := tryParseJSON(string(inputRaw))
			result := ParseClashProxies(input, "SUB", nowISO())
			assertRealIdentities(t, name, result.Servers)
			compareJSON(t, name+".servers", rawJSON(c["servers"]), marshalNormalizedServers(result.Servers))
			if n := c["skipped"].(float64); float64(result.Skipped) != n {
				t.Errorf("skipped %d != %v", result.Skipped, n)
			}
			if n := c["failed"].(float64); float64(result.Failed) != n {
				t.Errorf("failed %d != %v", result.Failed, n)
			}
			compareJSON(t, name+".warnings", rawJSON(c["warnings"]), warningsOrEmpty(result.Warnings))
		})
	}
}

func TestGoldenClashYAML(t *testing.T) {
	for _, c := range loadCorpus(t, "clash-yaml.json") {
		name := c["name"].(string)
		t.Run(name, func(t *testing.T) {
			yamlText := c["input"].(string)
			doc, err := loadClashYAML(yamlText)
			if expectErr, hasErr := c["error"]; hasErr {
				if err == nil {
					t.Fatalf("期望错误 %v，实际解析成功", expectErr)
				}
				// 豁免 1：js-yaml 专有错误文本，仅比前缀
				exp := expectErr.(string)
				if strings.HasPrefix(exp, "Clash YAML 解析失败: ") {
					if !strings.HasPrefix(err.Error(), "Clash YAML 解析失败: ") || len(err.Error()) <= len("Clash YAML 解析失败: ") {
						t.Fatalf("错误前缀/非空不符:\n语料: %s\nGo  : %s", exp, err.Error())
					}
				} else if err.Error() != exp {
					t.Fatalf("错误文本不等:\n语料: %s\nGo  : %s", exp, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("期望成功，实际错误: %s", err.Error())
			}
			docMap, _ := objOf(doc)
			result := ParseClashProxies(docMap["proxies"], "SUB", nowISO())
			assertRealIdentities(t, name, result.Servers)
			compareJSON(t, name+".servers", rawJSON(c["servers"]), marshalNormalizedServers(result.Servers))
			if n := c["skipped"].(float64); float64(result.Skipped) != n {
				t.Errorf("skipped %d != %v", result.Skipped, n)
			}
			if n := c["failed"].(float64); float64(result.Failed) != n {
				t.Errorf("failed %d != %v", result.Failed, n)
			}
			compareJSON(t, name+".warnings", rawJSON(c["warnings"]), warningsOrEmpty(result.Warnings))
		})
	}
}

func TestGoldenContent(t *testing.T) {
	for _, c := range loadCorpus(t, "content.json") {
		name := c["name"].(string)
		t.Run(name, func(t *testing.T) {
			input := c["input"].(string)
			allowProviders, _ := c["allowProviders"].(bool)
			fetcherTable := map[string]any{}
			if f, ok := c["fetcher"].(map[string]any); ok {
				fetcherTable = f
			}
			fetch := func(url string) (string, error) {
				v, ok := fetcherTable[url]
				if !ok {
					return "", fmt.Errorf("no such url: %s", url)
				}
				if s, ok := v.(string); ok {
					return s, nil
				}
				if m, ok := v.(map[string]any); ok {
					if e, ok := m["error"].(string); ok {
						return "", fmt.Errorf("%s", e)
					}
				}
				return "", fmt.Errorf("bad fixture")
			}
			log := &ParseLog{}
			parser := &Parser{Fetch: fetch, Log: log}
			result, err := parser.ParseSubscriptionContent(input, "SUB", allowProviders, true)
			if expectErr, hasErr := c["error"]; hasErr {
				if err == nil {
					t.Fatalf("期望错误 %v，实际解析成功", expectErr)
				}
				exp := expectErr.(string)
				if strings.HasPrefix(exp, "Clash YAML 解析失败: ") {
					// 豁免 1：同 clash-yaml
					if !strings.HasPrefix(err.Error(), "Clash YAML 解析失败: ") {
						t.Fatalf("错误前缀不符:\n语料: %s\nGo  : %s", exp, err.Error())
					}
				} else if err.Error() != exp {
					t.Fatalf("错误文本不等:\n语料: %s\nGo  : %s", exp, err.Error())
				}
			} else {
				if err != nil {
					t.Fatalf("期望成功，实际错误: %s", err.Error())
				}
				assertRealIdentities(t, name, result.Servers)
				compareJSON(t, name+".servers", rawJSON(c["servers"]), marshalNormalizedServers(result.Servers))
				if pv, ok := c["partial"]; ok {
					if result.HasPartial != pv.(bool) {
						t.Errorf("partial %v != %v", result.HasPartial, pv)
					}
				}
				if fp, ok := c["failedProviders"]; ok {
					compareJSON(t, name+".failedProviders", rawJSON(fp), stringsOrEmpty(result.FailedProviders))
				}
			}
			compareJSON(t, name+".logs", rawJSON(c["logs"]), entriesOrEmpty(log))
		})
	}
}
