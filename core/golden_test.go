package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 黄金语料语义等价测试（v2）：遍历 poc/golden 全部 17 场景（2 模式 × 7 协议 + 3 错误场景），
// 输入为语料自带的原始 UserConfig（input 键，提取原物），Go 输出与语料 config 做递归深度相等
// （对象按键、数组按序、忽略键序）。
//
// 豁免清单（null/undefined 与缺省字段差异的逐处裁决，以 sing-box 语义为准）：
//   —— 无豁免。当前 17 场景全部做到逐字节语义相等/错误同文。
//   若未来场景引入差异，必须在此逐一登记字段路径 + sing-box 语义理由，禁止宽泛豁免。

// 测试宿主 stateDirectory：语料无 tailscale 场景，该值不进任何输出；取合法 android 路径形态即可。
const testStateDirectory = "/data/data/com.shadowvpn/files/state"

type goldenFile struct {
	Input  json.RawMessage `json:"input"`
	Error  *string         `json:"error"`
	Config json.RawMessage `json:"config"`
}

func goldenDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join("..", "poc", "golden")
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("黄金语料目录不可达: %v", err)
	}
	return dir
}

// semanticEqual：递归深度相等。对象按键（键序无关）、数组按序。
// 数字经 JSON 反序列化统一为 float64，杜绝 int/float 表示差异。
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
				*diffs = append(*diffs, fmt.Sprintf("%s.%s: 语料缺失键", path, k))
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

func TestGoldenCorpus(t *testing.T) {
	dir := goldenDir(t)
	manifestRaw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	if err := json.Unmarshal(manifestRaw, &names); err != nil {
		t.Fatal(err)
	}
	if len(names) != 17 {
		t.Fatalf("语料场景数 %d != 17", len(names))
	}

	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			file := name
			if !strings.HasSuffix(file, ".json") {
				file += ".json"
			}
			raw, err := os.ReadFile(filepath.Join(dir, file))
			if err != nil {
				t.Fatal(err)
			}
			var golden goldenFile
			if err := json.Unmarshal(raw, &golden); err != nil {
				t.Fatal(err)
			}
			if len(golden.Input) == 0 {
				t.Fatal("语料缺 input 键")
			}
			var config UserConfig
			if err := json.Unmarshal(golden.Input, &config); err != nil {
				t.Fatalf("input 反序列化失败: %v", err)
			}

			out, err := BuildAndroidCoreConfig(&config, AndroidCoreHost{StateDirectory: testStateDirectory})

			if golden.Error != nil && *golden.Error != "" {
				// 错误场景：语料 error 为 JS `Error: <msg>` 形态，Go 侧必须报同文错误（剥前缀后全等）。
				if err == nil {
					t.Fatalf("语料错误 %q 但 Go 侧未报错", *golden.Error)
				}
				want := strings.TrimPrefix(*golden.Error, "Error: ")
				if err.Error() != want {
					t.Fatalf("错误不同文:\n  语料: %q\n  Go:  %q", want, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("Go 侧报错: %v", err)
			}

			// Go 输出经 JSON 序列化-反序列化归一（与语料同构比较）
			outJSON, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			var outNorm any
			if err := json.Unmarshal(outJSON, &outNorm); err != nil {
				t.Fatal(err)
			}
			var goldenNorm any
			if err := json.Unmarshal(golden.Config, &goldenNorm); err != nil {
				t.Fatal(err)
			}

			diffs := []string{}
			semanticEqual(outNorm, goldenNorm, "$", &diffs)
			if len(diffs) > 0 {
				t.Fatalf("语义差异 %d 处:\n%s", len(diffs), strings.Join(diffs, "\n"))
			}
		})
	}
}

// error 路径单元测试：语料 3 个错误场景之外的 android 特有校验类别忠诚性（TS 同文错误）。
func TestErrorContracts(t *testing.T) {
	trojan := ServerConfig{
		ID: "node-trojan", Name: "Trojan", Protocol: "trojan",
		Address: "example.com", Port: 443, Password: new("pw"),
	}
	selected := trojan.ID

	cases := []struct {
		name    string
		mutate  func(c *UserConfig, h *AndroidCoreHost)
		wantErr string
	}{
		{
			name: "stateDirectory 相对路径拒绝",
			mutate: func(c *UserConfig, h *AndroidCoreHost) {
				h.StateDirectory = "relative/path"
			},
			wantErr: "Invalid native state directory",
		},
		{
			name: "stateDirectory 含 .. 拒绝",
			mutate: func(c *UserConfig, h *AndroidCoreHost) {
				h.StateDirectory = "/data/../evil"
			},
			wantErr: "Invalid native state directory",
		},
		{
			name: "未选中出口",
			mutate: func(c *UserConfig, h *AndroidCoreHost) {
				c.SelectedServerID = nil
			},
			wantErr: "A valid exit must be selected",
		},
		{
			name: "mesh system 接口拒绝",
			mutate: func(c *UserConfig, h *AndroidCoreHost) {
				wg := ServerConfig{
					ID: "wg1", Name: "wg", Protocol: "wireguard", Address: "10.0.0.1", Port: 51820,
					WireGuardSettings: &WireGuardSettings{
						PrivateKey: "k", LocalAddress: []string{"10.0.0.2/32"}, PeerPublicKey: "pk",
						AllowedIPs: []string{"10.0.0.0/24"}, ReverseMesh: true,
					},
				}
				c.Servers = append(c.Servers, wg)
				target := "wg1"
				c.CustomRules[0].TargetServerID = &target
			},
			wantErr: "Android cannot create privileged mesh system interfaces",
		},
		{
			name: "TLS spoof 规则拒绝",
			mutate: func(c *UserConfig, h *AndroidCoreHost) {
				spoof := "www.example.com"
				c.CustomRules[0].TLSSpoof = &spoof
			},
			wantErr: "Android arm64 cannot apply TLS spoofing rules",
		},
		{
			name: "compatibility engine 不可用",
			mutate: func(c *UserConfig, h *AndroidCoreHost) {
				xhttp := "xhttp"
				enc := "mlkem768x25519plus"
				c.Servers[0].Network = &xhttp
				c.Servers[0].Encryption = &enc
				c.Servers[0].Protocol = "vless"
			},
			wantErr: "Compatibility engine is unavailable",
		},
		{
			name: "非法自定义 DNS",
			mutate: func(c *UserConfig, h *AndroidCoreHost) {
				c.DNSConfig = &DNSConfig{DomesticDNS: "bare-domain.example.com"}
			},
			wantErr: "Invalid configured DNS endpoint",
		},
		{
			name: "代理链环检测",
			mutate: func(c *UserConfig, h *AndroidCoreHost) {
				a := trojan
				a.ID = "chain-a"
				a.Detour = new("chain-b")
				b := trojan
				b.ID = "chain-b"
				b.Detour = new("chain-a")
				c.Servers = append(c.Servers, a, b)
				c.SelectedServerID = new("chain-a")
			},
			wantErr: "Proxy chain contains a cycle",
		},
		{
			name: "代理链目标缺失",
			mutate: func(c *UserConfig, h *AndroidCoreHost) {
				c.Servers[0].Detour = new("ghost")
			},
			wantErr: "Proxy chain target does not exist",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config := &UserConfig{
				Servers:          []ServerConfig{trojan},
				SelectedServerID: &selected,
				ProxyMode:        "global",
				CustomRules: []Rule{
					{ID: "r1", Type: "domain", Values: []string{"x.example.com"}, Action: "proxy", Enabled: true},
				},
				ClashAPISecret: "test-secret",
			}
			host := AndroidCoreHost{StateDirectory: testStateDirectory}
			tc.mutate(config, &host)
			_, err := BuildAndroidCoreConfig(config, host)
			if err == nil {
				t.Fatalf("未报错，期望 %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("错误类别不符: got %q want 含 %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// detour 修复语义钉住：dns-direct 的 detour=='direct' 必须省略（sing-box 拒空 direct detour），
// dns-proxy 在 direct 模式同样省略、在非 direct 模式指向 final。
func TestDNSDetourOmission(t *testing.T) {
	for _, mode := range []string{"direct", "global"} {
		config := &UserConfig{
			Servers: []ServerConfig{{
				ID: "node-trojan", Name: "Trojan", Protocol: "trojan",
				Address: "example.com", Port: 443, Password: new("pw"),
			}},
			SelectedServerID: new("node-trojan"),
			ProxyMode:        mode,
			ClashAPISecret:   "test-secret",
		}
		out, err := BuildAndroidCoreConfig(config, AndroidCoreHost{StateDirectory: testStateDirectory})
		if err != nil {
			t.Fatal(err)
		}
		servers := out["dns"].(map[string]any)["servers"].([]any)
		var direct, proxy map[string]any
		for _, s := range servers {
			m := s.(map[string]any)
			if m["tag"] == "dns-direct" {
				direct = m
			}
			if m["tag"] == "dns-proxy" {
				proxy = m
			}
		}
		if _, ok := direct["detour"]; ok {
			t.Errorf("%s 模式 dns-direct 不得携带 detour", mode)
		}
		if mode == "direct" {
			if _, ok := proxy["detour"]; ok {
				t.Errorf("direct 模式 dns-proxy 不得携带 detour（指向空 direct 出站被 sing-box 拒绝）")
			}
		} else {
			if proxy["detour"] != "proxy-selector" {
				t.Errorf("global 模式 dns-proxy detour 应为 proxy-selector，got %v", proxy["detour"])
			}
		}
	}
}
