package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// 黄金语料语义等价测试：遍历 poc/golden-config 全部场景，输入为语料自带的原始配置/参数
// （提取原物），Go 输出与语料 output/error/warnings 递归深度相等。
//
// 豁免清单（逐处登记，禁止宽泛豁免）：
//  1. validate--dnstimeout-nan 的 warnings[0] 尾部：提取时输入为 JS NaN（告警插值 "NaN"），
//     但 NaN 不可 JSON 表示 → 语料 input 实为 null；Go 重放 null 输入告警插值应为 "null"。
//     输出 config 完全一致，仅告警中该插值按输入值差异豁免（输入本身在提取期已失真）。
//  2. nodegroup--add 的 id/createdAt：随机 UUID/时间戳，两侧均按同一正则归一化为
//     <UUID>/<NOW> 后比较（提取期已归一化语料）。

type scenario struct {
	Kind     string          `json:"kind"`
	Name     string          `json:"name"`
	Input    json.RawMessage `json:"input"`
	Output   json.RawMessage `json:"output"`
	Error    *string         `json:"error"`
	Warnings []string        `json:"warnings"`
	Extra    json.RawMessage `json:"extra"`
}

var (
	uuidRe = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	nowRe  = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z`)
)

// normalizeDynamic：与提取侧同一归一化（UUID/ISO 时间戳 → 占位符）。
func normalizeDynamic(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = normalizeDynamic(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = normalizeDynamic(x)
		}
		return out
	case string:
		s := uuidRe.ReplaceAllString(t, "<UUID>")
		return nowRe.ReplaceAllString(s, "<NOW>")
	default:
		return v
	}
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

func decode(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("语料 JSON 解码失败: %v", err)
	}
	return v
}

func assertSemantic(t *testing.T, label string, expected, actual any) {
	t.Helper()
	diffs := []string{}
	semanticEqual(normalizeDynamic(expected), normalizeDynamic(actual), "$", &diffs)
	if len(diffs) > 0 {
		t.Errorf("%s 语义不等:\n  %s", label, strings.Join(diffs, "\n  "))
	}
}

func goldenDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join("..", "..", "poc", "golden-config")
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("黄金语料目录不可达: %v", err)
	}
	return dir
}

func TestGoldenConfig(t *testing.T) {
	dir := goldenDir(t)
	manifestRaw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatalf("manifest 不可读: %v", err)
	}
	var manifest struct {
		Count int      `json:"count"`
		Files []string `json:"files"`
	}
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		t.Fatalf("manifest 解码失败: %v", err)
	}
	if len(manifest.Files) == 0 {
		t.Fatal("语料为空")
	}
	for _, file := range manifest.Files {
		file := file
		t.Run(strings.TrimSuffix(file, ".json"), func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(dir, file))
			if err != nil {
				t.Fatalf("语料不可读: %v", err)
			}
			var sc scenario
			if err := json.Unmarshal(raw, &sc); err != nil {
				t.Fatalf("语料解码失败: %v", err)
			}
			runScenario(t, sc)
		})
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func runScenario(t *testing.T, sc scenario) {
	t.Helper()
	switch sc.Kind {
	case "validate":
		runValidate(t, sc)
	case "retired", "retired-runtime":
		config := decode(t, sc.Input).(map[string]any)
		var changed bool
		if sc.Kind == "retired" {
			changed = ClearRetiredConfigData(config)
		} else {
			changed = ClearRetiredRuntimeSettings(config)
		}
		assertSemantic(t, "output", decode(t, sc.Output), config)
		extra := decode(t, sc.Extra).(map[string]any)
		if got, want := changed, extra["changed"].(bool); got != want {
			t.Errorf("changed %v != %v", got, want)
		}
	case "process-condition":
		input := decode(t, sc.Input).(map[string]any)
		assertSemantic(t, "output", decode(t, sc.Output), RuleHasProcessCondition(input))
	case "rule-value":
		input := decode(t, sc.Input).(map[string]any)
		got := ValidateRuleValue(input["type"].(string), input["value"].(string))
		assertSemantic(t, "output", decode(t, sc.Output), got)
	case "ipcidr":
		input := decode(t, sc.Input).(string)
		assertSemantic(t, "output", decode(t, sc.Output), IsValidIPCIDR(input))
	case "validate-rule":
		input := decode(t, sc.Input).(map[string]any)
		assertSemantic(t, "output", decode(t, sc.Output), ValidateRule(input))
	case "migrate-rules":
		input := decode(t, sc.Input).([]any)
		out := MigrateCustomRules(input)
		got := make([]any, len(out))
		for i, m := range out {
			got[i] = m
		}
		assertSemantic(t, "output", decode(t, sc.Output), got)
		extra := decode(t, sc.Extra).(map[string]any)
		if got, want := CustomRulesNeedMigration(input), extra["needsMigration"].(bool); got != want {
			t.Errorf("needsMigration %v != %v", got, want)
		}
	case "subscription-source":
		input := decode(t, sc.Input).(map[string]any)
		err := ValidateSubscriptionSource(input)
		assertErrorOrOK(t, sc, err, "ok")
	case "merge-subscription":
		input := decode(t, sc.Input).(map[string]any)
		out, err := MergeSubscriptionUpdate(
			input["stored"].(map[string]any), input["incoming"].(map[string]any))
		assertErrorOrOutput(t, sc, out, err)
	case "disable-rules-targeting":
		config := decode(t, sc.Input).(map[string]any)
		DisableRulesTargeting(config, map[string]bool{"srv1": true})
		assertSemantic(t, "output", decode(t, sc.Output), config)
	case "remove-subscription-cascade":
		config := decode(t, sc.Input).(map[string]any)
		id := "sub1"
		if sc.Name == "missing" {
			id = "nope"
		}
		removed, err := RemoveSubscriptionCascade(config, id)
		if sc.Error != nil {
			if err == nil || err.Error() != *sc.Error {
				t.Errorf("错误不等: got %v want %v", err, *sc.Error)
			}
			return
		}
		if err != nil {
			t.Fatalf("意外错误: %v", err)
		}
		ids := make([]string, 0, len(removed))
		for rid := range removed {
			ids = append(ids, rid)
		}
		sort.Strings(ids)
		idsAny := make([]any, len(ids))
		for i, s := range ids {
			idsAny[i] = s
		}
		assertSemantic(t, "output", decode(t, sc.Output), map[string]any{"config": config, "removed": idsAny})
	case "nodegroup":
		runNodeGroup(t, sc)
	case "protocol-requirement":
		input := decode(t, sc.Input).(map[string]any)
		got := ProtocolRequirementError(input)
		var want any
		if len(sc.Output) > 0 {
			want = decode(t, sc.Output)
		}
		// TS null（齐备）→ 语料 output 缺失/null；Go "" 同样语义
		if want == nil {
			if got != "" {
				t.Errorf("齐备判定不等: got %q want 齐备", got)
			}
		} else {
			assertSemantic(t, "output", want, got)
		}
	case "server-complete":
		input := decode(t, sc.Input).(map[string]any)
		assertSemantic(t, "output", decode(t, sc.Output), IsServerComplete(input))
	case "tun-exclude":
		input := decode(t, sc.Input).(string)
		cidr, valid := NormalizeTunExcludeCIDR(input)
		var got any
		if valid {
			got = cidr
		}
		assertSemantic(t, "output", decode(t, sc.Output), got)
	case "backup-count":
		input := decode(t, sc.Input).(map[string]any)
		got := CountCategory(input["config"].(map[string]any), input["category"].(string))
		assertSemantic(t, "output", decode(t, sc.Output), float64(got))
	case "backup-detect":
		config := decode(t, sc.Input).(map[string]any)
		assertSemantic(t, "output", decode(t, sc.Output), stringsToAny(DetectCategories(config)))
	case "backup-pick":
		input := decode(t, sc.Input).(map[string]any)
		config := input["config"].(map[string]any)
		selected := anyListToStrings(input["selected"].([]any))
		assertSemantic(t, "output", decode(t, sc.Output), PickCategories(config, selected))
	case "backup-merge":
		input := decode(t, sc.Input).(map[string]any)
		current := input["current"].(map[string]any)
		backup := input["backup"].(map[string]any)
		selected := anyListToStrings(input["selected"].([]any))
		merged, skipped := MergeCategories(current, backup, selected)
		assertSemantic(t, "output", decode(t, sc.Output), map[string]any{
			"config": merged, "skipped": stringsToAny(skipped),
		})
	case "backup-parse":
		raw := decode(t, sc.Input).(string)
		config, platform, errCode := ParseBackupContent(raw)
		expected := decode(t, sc.Output).(map[string]any)
		if errCode != "" {
			assertSemantic(t, "output", expected, map[string]any{"error": errCode})
			return
		}
		got := map[string]any{"config": config}
		if platform != "" {
			got["platform"] = platform
		}
		assertSemantic(t, "output", expected, got)
	case "backup-sanitize-cross":
		input := decode(t, sc.Input).(map[string]any)
		bp, _ := input["backupPlatform"].(string)
		tp, _ := input["targetPlatform"].(string)
		config := crossConfigFixture()
		n := SanitizeCrossPlatformRules(config, bp, tp)
		assertSemantic(t, "output", decode(t, sc.Output), map[string]any{"config": config, "disabled": float64(n)})
	case "backup-info":
		config := decode(t, sc.Input).(map[string]any)
		disabled := 0
		if sc.Name == "with-disabled" {
			disabled = 2
		}
		assertSemantic(t, "output", decode(t, sc.Output), BuildBackupInfo(config, disabled))
	default:
		t.Fatalf("未知场景 kind: %s", sc.Kind)
	}
}

// crossConfigFixture：与提取侧 crossConfig() 同一固定输入（该场景语料 input 不含 config——
// 提取时 config 由脚本内工厂构造、仅平台参数入语料）。
func crossConfigFixture() map[string]any {
	return map[string]any{
		"servers":          []any{},
		"selectedServerId": nil,
		"proxyMode":        "smart",
		"customRules": []any{
			map[string]any{"id": "r1", "type": "processPathRegex", "values": []any{"^/fictional/"}, "action": "direct", "enabled": true},
			map[string]any{"id": "r2", "type": "processName", "values": []any{"x"}, "action": "direct", "enabled": false},
			map[string]any{"id": "r3", "type": "domain", "values": []any{"a.com"}, "action": "proxy", "enabled": true},
		},
	}
}

func assertErrorOrOK(t *testing.T, sc scenario, err error, okValue string) {
	t.Helper()
	if sc.Error != nil {
		if err == nil || err.Error() != *sc.Error {
			t.Errorf("错误不等: got %v want %v", err, *sc.Error)
		}
		return
	}
	if err != nil {
		t.Fatalf("意外错误: %v", err)
	}
	assertSemantic(t, "output", decode(t, sc.Output), okValue)
}

func assertErrorOrOutput(t *testing.T, sc scenario, out any, err error) {
	t.Helper()
	if sc.Error != nil {
		if err == nil || err.Error() != *sc.Error {
			t.Errorf("错误不等: got %v want %v", err, *sc.Error)
		}
		return
	}
	if err != nil {
		t.Fatalf("意外错误: %v", err)
	}
	assertSemantic(t, "output", decode(t, sc.Output), out)
}

func runValidate(t *testing.T, sc scenario) {
	t.Helper()
	input := decode(t, sc.Input)
	if sc.Error != nil {
		// null-config：input 为 JSON null
		if input == nil {
			err := ValidateUserConfig(nil, noopLog)
			if err == nil || err.Error() != *sc.Error {
				t.Errorf("错误不等: got %v want %v", err, *sc.Error)
			}
			return
		}
		config := input.(map[string]any)
		warnings := []string{}
		err := ValidateUserConfig(config, func(_, msg string) { warnings = append(warnings, msg) })
		if err == nil {
			t.Fatalf("期望错误 %q，实际无错", *sc.Error)
		}
		if err.Error() != *sc.Error {
			t.Errorf("错误不等:\n  got  %q\n  want %q", err.Error(), *sc.Error)
		}
		return
	}
	config, ok := input.(map[string]any)
	if !ok {
		t.Fatalf("非 object 输入却无错误预期: %v", input)
	}
	warnings := []string{}
	if err := ValidateUserConfig(config, func(_, msg string) { warnings = append(warnings, msg) }); err != nil {
		t.Fatalf("意外错误: %v", err)
	}
	assertSemantic(t, "output", decode(t, sc.Output), config)
	// warnings 比较（含 dnstimeout-nan 豁免 1）
	expectedWarnings := sc.Warnings
	if sc.Name == "dnstimeout-nan" {
		for i, w := range expectedWarnings {
			expectedWarnings[i] = strings.Replace(w, ": NaN", ": null", 1)
		}
	}
	if len(warnings) != len(expectedWarnings) {
		t.Errorf("warnings 数量不等 %d != %d\ngot:  %v\nwant: %v", len(warnings), len(expectedWarnings), warnings, expectedWarnings)
		return
	}
	for i := range warnings {
		if warnings[i] != expectedWarnings[i] {
			t.Errorf("warnings[%d] 不等:\n  got  %q\n  want %q", i, warnings[i], expectedWarnings[i])
		}
	}
}

func runNodeGroup(t *testing.T, sc scenario) {
	t.Helper()
	input := decode(t, sc.Input)
	switch sc.Name {
	case "validate-ok", "validate-blank", "validate-dupe-case", "validate-dupe-excluded-self":
		in := input.(map[string]any)
		config := map[string]any{"nodeGroups": deepClone(in["groups"]), "servers": []any{}}
		exclude := ""
		if sc.Name == "validate-dupe-excluded-self" {
			exclude = "g1"
		}
		out, err := ValidateNodeGroupName(config, in["name"], exclude)
		if sc.Error != nil {
			if err == nil || err.Error() != *sc.Error {
				t.Errorf("错误不等: got %v want %v", err, *sc.Error)
			}
			return
		}
		if err != nil {
			t.Fatalf("意外错误: %v", err)
		}
		assertSemantic(t, "output", decode(t, sc.Output), out)
	case "add":
		in := input.(map[string]any)
		config := deepClone(in["config"]).(map[string]any)
		added, err := AddNodeGroup(config, in["name"])
		if err != nil {
			t.Fatalf("意外错误: %v", err)
		}
		assertSemantic(t, "output", decode(t, sc.Output), map[string]any{"config": config, "added": added})
	case "rename", "rename-missing", "rename-bad-id":
		config := input.(map[string]any)
		var id any = "g1"
		name := any("Beta")
		if sc.Name == "rename-missing" {
			id = "nope"
		}
		if sc.Name == "rename-bad-id" {
			id = float64(42)
		}
		err := RenameNodeGroup(config, id, name)
		if sc.Error != nil {
			if err == nil || err.Error() != *sc.Error {
				t.Errorf("错误不等: got %v want %v", err, *sc.Error)
			}
			return
		}
		if err != nil {
			t.Fatalf("意外错误: %v", err)
		}
		assertSemantic(t, "output", decode(t, sc.Output), config)
	case "delete", "delete-missing":
		config := input.(map[string]any)
		id := any("g1")
		if sc.Name == "delete-missing" {
			id = "nope"
		}
		err := DeleteNodeGroup(config, id)
		if sc.Error != nil {
			if err == nil || err.Error() != *sc.Error {
				t.Errorf("错误不等: got %v want %v", err, *sc.Error)
			}
			return
		}
		if err != nil {
			t.Fatalf("意外错误: %v", err)
		}
		assertSemantic(t, "output", decode(t, sc.Output), config)
	case "reorder-mixed", "reorder-partial-unknown", "reorder-noop":
		in := input.(map[string]any)
		config := deepClone(in["config"]).(map[string]any)
		changed, err := ReorderSubscriptionGroups(config, deepClone(in["ids"]))
		if err != nil {
			t.Fatalf("意外错误: %v", err)
		}
		assertSemantic(t, "output", decode(t, sc.Output), map[string]any{"config": config, "changed": changed})
	case "reorder-invalid":
		_, err := ReorderSubscriptionGroups(map[string]any{}, []any{"a", float64(42)})
		if sc.Error != nil {
			if err == nil || err.Error() != *sc.Error {
				t.Errorf("错误不等: got %v want %v", err, *sc.Error)
			}
			return
		}
		if err != nil {
			t.Fatalf("意外错误: %v", err)
		}
	case "reorder-nonarray":
		_, err := ReorderSubscriptionGroups(map[string]any{}, "x")
		if sc.Error != nil {
			if err == nil || err.Error() != *sc.Error {
				t.Errorf("错误不等: got %v want %v", err, *sc.Error)
			}
			return
		}
		if err != nil {
			t.Fatalf("意外错误: %v", err)
		}
	default:
		t.Fatalf("未知 nodegroup 场景: %s", sc.Name)
	}
}
