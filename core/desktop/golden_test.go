package desktop

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 黄金语料语义等价测试：遍历 poc/golden-desktop 全部场景，输入为语料自带的原始
// UserConfig + 宿主事实（input 键，提取原物），Go 输出与语料 output 做递归深度相等
// （对象按键、数组按序、忽略键序；数字经 JSON 统一 float64）。
//
// 豁免清单（null/undefined 与缺省字段差异的逐处裁决，以 sing-box 语义为准）：
//   —— 无豁免。目标：全场景逐字节语义相等/错误同文。
//   若未来场景引入差异，必须在此逐一登记字段路径 + sing-box 语义理由，禁止宽泛豁免。

type goldenInput struct {
	Config      json.RawMessage `json:"config"`
	Platform    string          `json:"platform"`
	Arch        string          `json:"arch"`
	CoreVersion string          `json:"coreVersion"`
	Host        goldenHost      `json:"host"`
}

type goldenHost struct {
	LanResolverForDNS      *string  `json:"lanResolverForDns"`
	RaceServerPort         int      `json:"raceServerPort"`
	RaceUpstreamIps        []string `json:"raceUpstreamIps"`
	ProbeDirectPort        *int     `json:"probeDirectPort"`
	ProbeProxyPort         *int     `json:"probeProxyPort"`
	ProbePoolPorts         []int    `json:"probePoolPorts"`
	UpdateInPort           *int     `json:"updateInPort"`
	TailscaleAPIPort       int      `json:"tailscaleApiPort"`
	CustomRuleFilesPresent []string `json:"customRuleFilesPresent"`
	CustomRulesDir         string   `json:"customRulesDir"`
	OwnLanCidrs            []string `json:"ownLanCidrs"`
	HasCronetLib           bool     `json:"hasCronetLib"`
}

type goldenFile struct {
	Input  json.RawMessage `json:"input"`
	Error  *string         `json:"error"`
	Output *struct {
		Config        map[string]any               `json:"config"`
		IDToTagMap    map[string]string            `json:"idToTagMap"`
		RuleTargetMap map[string]map[string]string `json:"ruleTargetMap"`
	} `json:"output"`
}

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

// normalizeForCompare：Go 输出 marshal→unmarshal 归一（int→float64、map 键序无关化）。
func normalizeForCompare(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("输出 marshal 失败: %v", err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("输出 unmarshal 失败: %v", err)
	}
	return out
}

func TestGoldenDesktopCorpus(t *testing.T) {
	dir := filepath.Join("..", "..", "poc", "golden-desktop")
	manifestRaw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatalf("黄金语料目录不可达: %v", err)
	}
	var names []string
	if err := json.Unmarshal(manifestRaw, &names); err != nil {
		t.Fatal(err)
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
			var input goldenInput
			if err := json.Unmarshal(golden.Input, &input); err != nil {
				t.Fatalf("input 反序列化失败: %v", err)
			}
			var config UserConfig
			if err := json.Unmarshal(input.Config, &config); err != nil {
				t.Fatalf("config 反序列化失败: %v", err)
			}

			host := &Host{
				Platform:         input.Platform,
				Arch:             input.Arch,
				CoreVersion:      input.CoreVersion,
				UserDataDir:      "/fake/userData",
				CustomRulesDir:   input.Host.CustomRulesDir,
				RaceServerPort:   input.Host.RaceServerPort,
				RaceUpstreamIps:  input.Host.RaceUpstreamIps,
				ProbePoolPorts:   input.Host.ProbePoolPorts,
				TailscaleAPIPort: input.Host.TailscaleAPIPort,
				OwnLanCidrs:      input.Host.OwnLanCidrs,
				HasCronetLib:     input.Host.HasCronetLib,
				ValidSRSFile:     func(string) bool { return true },
				CustomRuleFiles:  map[string]bool{},
			}
			if input.Host.LanResolverForDNS != nil {
				host.LanResolverForDNS = *input.Host.LanResolverForDNS
			}
			if input.Host.ProbeDirectPort != nil {
				host.ProbeDirectPort = *input.Host.ProbeDirectPort
			}
			if input.Host.ProbeProxyPort != nil {
				host.ProbeProxyPort = *input.Host.ProbeProxyPort
			}
			if input.Host.UpdateInPort != nil {
				host.UpdateInPort = *input.Host.UpdateInPort
			}
			for _, f := range input.Host.CustomRuleFilesPresent {
				host.CustomRuleFiles[f] = true
			}

			result, genErr := GenerateSingBoxConfig(&config, nil, host)

			if golden.Error != nil && *golden.Error != "" {
				// 错误场景：语料 error 为 `Error: <msg>` 形态，剥前缀后须全等。
				if genErr == nil {
					t.Fatalf("语料期望错误 %q，Go 未报错", *golden.Error)
				}
				want := strings.TrimPrefix(*golden.Error, "Error: ")
				if genErr.Error() != want {
					t.Fatalf("错误消息不等:\n语料: %q\nGo:   %q", want, genErr.Error())
				}
				return
			}
			if genErr != nil {
				t.Fatalf("Go 报错（语料无错误）: %v", genErr)
			}
			if golden.Output == nil {
				t.Fatal("语料缺 output")
			}

			diffs := []string{}
			semanticEqual(normalizeForCompare(t, result.Config), normalizeForCompare(t, golden.Output.Config), "config", &diffs)
			semanticEqual(normalizeForCompare(t, result.IDToTagMap), normalizeForCompare(t, golden.Output.IDToTagMap), "idToTagMap", &diffs)
			semanticEqual(normalizeForCompare(t, result.RuleTargetMap), normalizeForCompare(t, golden.Output.RuleTargetMap), "ruleTargetMap", &diffs)
			if len(diffs) > 0 {
				shown := diffs
				if len(shown) > 30 {
					shown = shown[:30]
				}
				t.Fatalf("语义不等（%d 处，前 %d）:\n%s", len(diffs), len(shown), strings.Join(shown, "\n"))
			}
		})
	}
}
