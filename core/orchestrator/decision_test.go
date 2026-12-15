package orchestrator

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func testServer(id, addr string, extra map[string]any) map[string]any {
	out := map[string]any{
		"id": id, "name": id, "protocol": "shadowsocks", "address": addr, "port": json.Number("8388"),
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func testWG(id string, extra map[string]any) map[string]any {
	wg := map[string]any{"allowedIPs": []any{"10.0.0.0/24"}}
	for k, v := range extra {
		wg[k] = v
	}
	return map[string]any{
		"id": id, "name": id, "protocol": "wireguard", "address": "wg.example.com", "port": json.Number("51820"),
		"wireguardSettings": wg,
	}
}

func testConfig(servers []any, over map[string]any) map[string]any {
	selected := any(nil)
	if len(servers) > 0 {
		selected = serverID(servers[0].(map[string]any))
	}
	out := map[string]any{
		"servers": servers, "selectedServerId": selected,
		"proxyMode": "smart", "proxyModeType": "tun",
		"customRules": []any{}, "appRules": []any{},
		"mixedPort": json.Number("7890"),
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

func mustConfig(t *testing.T, raw map[string]any) *Config {
	t.Helper()
	c, err := ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func extRule(id string, target any, values []any) map[string]any {
	return map[string]any{
		"id": id, "type": "domainSuffix", "values": values,
		"action": "proxy", "enabled": true, "targetServerId": target,
	}
}

func inlineRule(id string, target any) map[string]any {
	return map[string]any{
		"id": id, "type": "ruleSet", "values": []any{"res:geo-cn"},
		"action": "proxy", "enabled": true, "targetServerId": target,
	}
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestStableStringifyJavaScriptNumberEquivalence(t *testing.T) {
	one := mustConfig(t, map[string]any{"port": json.Number("1"), "nested": map[string]any{"x": json.Number("1.0")}})
	thousand := mustConfig(t, map[string]any{"port": json.Number("1e0"), "nested": map[string]any{"x": json.Number("1.000")}})
	if stableStringify(one.Raw) != stableStringify(thousand.Raw) {
		t.Fatalf("number lexical form leaked into equality: %s vs %s", stableStringify(one.Raw), stableStringify(thousand.Raw))
	}
	changed := mustConfig(t, map[string]any{"port": json.Number("1"), "nested": map[string]any{"x": json.Number("1.000001")}})
	if stableStringify(one.Raw) == stableStringify(changed.Raw) {
		t.Fatal("distinct float values canonicalized equal")
	}
}

func TestCustomRuleFilesKeyExactFamilies(t *testing.T) {
	mk := func(rule map[string]any) *Config {
		return mustConfig(t, testConfig([]any{testServer("A", "1", nil)}, map[string]any{
			"selectedServerId": "A", "customRules": []any{rule},
		}))
	}
	base := extRule("r1", "A", []any{"example.com"})
	base["bypassFakeIP"] = true
	changed := extRule("r1", "A", []any{"other.example"})
	changed["bypassFakeIP"] = true
	if customRuleFilesKey(mk(base)) == customRuleFilesKey(mk(changed)) {
		t.Fatal("external route/DNS value change did not change file key")
	}
	inline := inlineRule("r1", "A")
	if got := customRuleFilesKey(mk(inline)); got != "[]" {
		t.Fatalf("inline rule must have no external files: %s", got)
	}
	// ext-skip 仍可为 bypassFakeIP 产 DNS 文件：AND 下一项条件空 → route fail-closed，
	// 但非空 domain 条件仍编译进 .dns.json（TS custom-rule-files.ts 的明确语义）。
	skip := map[string]any{
		"id": "r1", "action": "proxy", "enabled": true, "targetServerId": "A", "combineMode": "and",
		"conditions": []any{
			map[string]any{"type": "domain", "values": []any{"example.com"}},
			map[string]any{"type": "processName", "values": []any{"   "}},
		},
		"bypassFakeIP": true,
	}
	key := customRuleFilesKey(mk(skip))
	if key == "[]" || !strings.Contains(key, ".dns.json") || strings.Contains(key, `custom-rule-r1.json","`) {
		t.Fatalf("ext-skip DNS file projection wrong: %s", key)
	}
}

func TestReferencedServerIDsClosure(t *testing.T) {
	t.Run("selected detour transitive closure", func(t *testing.T) {
		c := mustConfig(t, testConfig([]any{
			testServer("A", "1.1.1.1", map[string]any{"detour": "B"}),
			testServer("B", "2.2.2.2", map[string]any{"detour": "C"}),
			testServer("C", "3.3.3.3", nil),
			testServer("D", "4.4.4.4", nil),
		}, map[string]any{"selectedServerId": "A"}))
		if got := sortedKeys(referencedServerIDs(c)); !reflect.DeepEqual(got, []string{"A", "B", "C"}) {
			t.Fatalf("referenced=%v", got)
		}
	})

	t.Run("custom and app rule targets with chains", func(t *testing.T) {
		rule := extRule("r1", "C", []any{"x.com"})
		app := map[string]any{"appId": "app1", "action": "proxy", "enabled": true, "targetServerId": "D"}
		c := mustConfig(t, testConfig([]any{
			testServer("A", "1.1.1.1", nil), testServer("B", "2.2.2.2", nil),
			testServer("C", "3.3.3.3", map[string]any{"detour": "B"}), testServer("D", "4.4.4.4", nil),
		}, map[string]any{"selectedServerId": "A", "customRules": []any{rule}, "appRules": []any{app}}))
		if got := sortedKeys(referencedServerIDs(c)); !reflect.DeepEqual(got, []string{"A", "B", "C", "D"}) {
			t.Fatalf("referenced=%v", got)
		}
	})

	t.Run("all native endpoints conservative", func(t *testing.T) {
		c := mustConfig(t, testConfig([]any{
			testServer("A", "1.1.1.1", nil), testServer("B", "2.2.2.2", nil), testWG("wg1", nil),
		}, map[string]any{"selectedServerId": "A"}))
		ref := referencedServerIDs(c)
		if !ref["wg1"] || ref["B"] {
			t.Fatalf("referenced=%v", sortedKeys(ref))
		}
	})

	t.Run("custom endpoint carrying traffic conservative", func(t *testing.T) {
		custom := testServer("custom", "x", map[string]any{
			"protocol": "custom",
			"customSettings": map[string]any{
				"isEndpoint": true,
				"outbound":   map[string]any{"type": "wireguard", "peers": []any{map[string]any{"allowed_ips": []any{"0.0.0.0/0"}}}},
			},
		})
		passive := testServer("passive", "x", map[string]any{
			"protocol":       "custom",
			"customSettings": map[string]any{"isEndpoint": true, "outbound": map[string]any{"type": "x"}},
		})
		c := mustConfig(t, testConfig([]any{testServer("A", "1", nil), custom, passive}, map[string]any{"selectedServerId": "A"}))
		ref := referencedServerIDs(c)
		if !ref["custom"] || ref["passive"] {
			t.Fatalf("referenced=%v", sortedKeys(ref))
		}
	})

	t.Run("direct sentinel disabled rules dangling detour cycle safe", func(t *testing.T) {
		disabled := extRule("r1", "B", []any{"x"})
		disabled["enabled"] = false
		c := mustConfig(t, testConfig([]any{
			testServer("A", "1", map[string]any{"detour": "B"}),
			testServer("B", "2", map[string]any{"detour": "A"}),
			testServer("ghost-src", "4", map[string]any{"detour": "nope"}),
		}, map[string]any{"selectedServerId": directServerID, "customRules": []any{disabled}}))
		if got := referencedServerIDs(c); len(got) != 0 {
			t.Fatalf("referenced=%v", sortedKeys(got))
		}
	})
}

func decodeNorm(t *testing.T, norm string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(norm), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestConfigGenerationNormMatrix(t *testing.T) {
	servers := []any{testServer("A", "1.1.1.1", nil), testServer("B", "2.2.2.2", nil)}
	mk := func(rule map[string]any) *Config {
		return mustConfig(t, testConfig(servers, map[string]any{"customRules": []any{rule}}))
	}

	t.Run("ext target changes equal", func(t *testing.T) {
		a, b := mk(extRule("r1", "A", []any{"x.com"})), mk(extRule("r1", "B", []any{"x.com"}))
		if configGenerationNorm(a, nil) != configGenerationNorm(b, nil) {
			t.Fatal("ext targetServerId must stay outside norm")
		}
	})
	t.Run("ext target to default equal", func(t *testing.T) {
		a, b := mk(extRule("r1", "A", []any{"x.com"})), mk(extRule("r1", nil, []any{"x.com"}))
		if configGenerationNorm(a, nil) != configGenerationNorm(b, nil) {
			t.Fatal("target↔default must stay outside norm")
		}
	})
	t.Run("inline target changes equal", func(t *testing.T) {
		a, b := mk(inlineRule("r1", "A")), mk(inlineRule("r1", "B"))
		if configGenerationNorm(a, nil) != configGenerationNorm(b, nil) {
			t.Fatal("inline targetServerId must stay outside norm")
		}
	})
	t.Run("direct mode user routing projection empty", func(t *testing.T) {
		raw := testConfig(servers, map[string]any{"proxyMode": "direct", "customRules": []any{extRule("r1", "A", []any{"x"})}})
		norm := decodeNorm(t, configGenerationNorm(mustConfig(t, raw), nil))
		if got := norm["customRules"].([]any); len(got) != 0 {
			t.Fatalf("customRules=%v", got)
		}
	})
	t.Run("rule value nonempty changes equal", func(t *testing.T) {
		a, b := mk(extRule("r1", "A", []any{"a.com"})), mk(extRule("r1", "A", []any{"b.com"}))
		if configGenerationNorm(a, nil) != configGenerationNorm(b, nil) {
			t.Fatal("externalized nonempty value edits are file-hot-reloadable")
		}
	})
	t.Run("value empty nonempty flips", func(t *testing.T) {
		a, b := mk(extRule("r1", "A", []any{"a.com"})), mk(extRule("r1", "A", []any{}))
		if configGenerationNorm(a, nil) == configGenerationNorm(b, nil) {
			t.Fatal("empty↔nonempty must flip norm")
		}
	})
	t.Run("add rule action id flip", func(t *testing.T) {
		base := extRule("r1", "A", []any{"x"})
		one := mk(base)
		twoRaw := testConfig(servers, map[string]any{"customRules": []any{base, extRule("r2", "A", []any{"y"})}})
		if configGenerationNorm(one, nil) == configGenerationNorm(mustConfig(t, twoRaw), nil) {
			t.Fatal("rule insertion must flip norm")
		}
		changedAction := extRule("r1", "A", []any{"x"})
		changedAction["action"] = "direct"
		if configGenerationNorm(one, nil) == configGenerationNorm(mk(changedAction), nil) {
			t.Fatal("action change must flip norm")
		}
		if configGenerationNorm(one, nil) == configGenerationNorm(mk(extRule("rX", "A", []any{"x"})), nil) {
			t.Fatal("rule id change must flip norm")
		}
	})
	t.Run("disabled rules absent from projection", func(t *testing.T) {
		disabled := extRule("r2", "B", []any{"x"})
		disabled["enabled"] = false
		a := mustConfig(t, testConfig(servers, map[string]any{"customRules": []any{extRule("r1", "A", []any{"x"}), disabled}}))
		b := mk(extRule("r1", "A", []any{"x"}))
		if configGenerationNorm(a, nil) != configGenerationNorm(b, nil) {
			t.Fatal("disabled rules must not affect norm")
		}
	})
	t.Run("projection shapes", func(t *testing.T) {
		ext := extRule("r1", "A", []any{"a.com", "b.com"})
		ext["combineMode"] = "and"
		ext["bypassFakeIP"] = true
		norm := decodeNorm(t, configGenerationNorm(mk(ext), nil))
		rule := norm["customRules"].([]any)[0].(map[string]any)
		if rule["__ext"] != float64(1) || rule["targetServerId"] != nil || rule["combineMode"] != "and" || rule["bypassFakeIP"] != true {
			b, _ := json.Marshal(rule)
			t.Fatalf("ext projection=%s", b)
		}
		if got := rule["conds"].([]any)[0].(map[string]any); got["t"] != "domainSuffix" || got["ok"] != true {
			t.Fatalf("conds=%v", got)
		}

		inlineNorm := decodeNorm(t, configGenerationNorm(mk(inlineRule("r2", "A")), nil))
		inl := inlineNorm["customRules"].([]any)[0].(map[string]any)
		if _, hasExt := inl["__ext"]; hasExt || inl["type"] != "ruleSet" {
			b, _ := json.Marshal(inl)
			t.Fatalf("inline projection=%s", b)
		}
		if _, hasTarget := inl["targetServerId"]; hasTarget {
			t.Fatalf("inline target leaked: %v", inl)
		}
		// TS 投影把生成无关宿主键显式置 null（不是删键）；这是对外可解析形态契约。
		for _, key := range []string{"uiTheme", "selectedServerId", "restartOnNodeChange", "language"} {
			if v, exists := norm[key]; !exists || v != nil {
				t.Fatalf("projection key %s=%v exists=%v", key, v, exists)
			}
		}
	})
	t.Run("host-only fields excluded", func(t *testing.T) {
		base := testConfig(servers, nil)
		changed := testConfig(servers, nil)
		for k, v := range map[string]any{
			"uiTheme": "light", "desktopNotifications": true, "autoStart": true,
			"autoConnect": true, "autoCheckUpdate": true, "autoUpdateCore": true,
			"speedTestUrl": "https://example.com", "logLevel": "debug",
			"subscriptionUpdateIntervalHours": json.Number("24"), "autoSwitchNode": true,
			"windowBounds": map[string]any{"width": json.Number("900")}, "language": "zh-CN",
			"hardwareAcceleration": false, "windowEffects": false, "restartOnNodeChange": true,
		} {
			changed[k] = v
		}
		if configGenerationNorm(mustConfig(t, base), nil) != configGenerationNorm(mustConfig(t, changed), nil) {
			t.Fatal("host/UI/retired fields must not affect generation norm")
		}
	})
	t.Run("core fields flip", func(t *testing.T) {
		base := testConfig(servers, nil)
		for key, value := range map[string]any{"mixedPort": json.Number("9999"), "enableIPv6": true} {
			changed := testConfig(servers, nil)
			changed[key] = value
			if configGenerationNorm(mustConfig(t, base), nil) == configGenerationNorm(mustConfig(t, changed), nil) {
				t.Fatalf("%s must flip norm", key)
			}
		}
	})
	t.Run("server order timestamps provider ignored", func(t *testing.T) {
		a := testConfig(servers, nil)
		reversed := []any{}
		for i := len(servers) - 1; i >= 0; i-- {
			cp := deepCopyMap(servers[i].(map[string]any))
			cp["createdAt"] = "2020"
			cp["updatedAt"] = "2021"
			cp["providerName"] = "provider"
			reversed = append(reversed, cp)
		}
		b := testConfig(reversed, nil)
		if configGenerationNorm(mustConfig(t, a), nil) != configGenerationNorm(mustConfig(t, b), nil) {
			t.Fatal("server order/timestamps/providerName must not affect norm")
		}
	})
}

func TestCanSkipRestartForAddedUnreferencedMatrix(t *testing.T) {
	ss := func(id, addr string) map[string]any { return testServer(id, addr, nil) }
	base := func(list []any, over map[string]any) *Config {
		return mustConfig(t, testConfig(list, over))
	}
	cases := []struct {
		name string
		old  *Config
		next *Config
		want bool
	}{
		{"pure added unreferenced", base([]any{ss("A", "1"), ss("B", "2")}, nil), base([]any{ss("A", "1"), ss("B", "2"), ss("Z", "9")}, nil), true},
		{"delete unreferenced", base([]any{ss("A", "1"), ss("Z", "9")}, nil), base([]any{ss("A", "1")}, nil), true},
		{"edit unreferenced", base([]any{ss("A", "1"), ss("Z", "9")}, nil), base([]any{ss("A", "1"), ss("Z", "5")}, nil), true},
		{"edit selected", base([]any{ss("A", "1"), ss("B", "2")}, nil), base([]any{ss("A", "8"), ss("B", "2")}, nil), false},
		{"add endpoint", base([]any{ss("A", "1")}, nil), base([]any{ss("A", "1"), testWG("wg", nil)}, nil), false},
		{"change selected", base([]any{ss("A", "1"), ss("B", "2")}, nil), base([]any{ss("A", "1"), ss("B", "2")}, map[string]any{"selectedServerId": "B"}), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := canSkipRestartForAddedUnreferenced(tc.old, tc.next); got != tc.want {
				t.Fatalf("canSkip=%v want %v", got, tc.want)
			}
		})
	}

	t.Run("rule referenced edit restart", func(t *testing.T) {
		rule := extRule("r1", "Z", []any{"x"})
		old := base([]any{ss("A", "1"), ss("Z", "9")}, map[string]any{"customRules": []any{rule}})
		next := base([]any{ss("A", "1"), ss("Z", "5")}, map[string]any{"customRules": []any{rule}})
		if canSkipRestartForAddedUnreferenced(old, next) {
			t.Fatal("referenced target edit must restart")
		}
	})
	t.Run("new node referenced by rule restart", func(t *testing.T) {
		rule := extRule("r1", "Z", []any{"x"})
		old := base([]any{ss("A", "1"), ss("B", "2")}, nil)
		next := base([]any{ss("A", "1"), ss("B", "2"), ss("Z", "9")}, map[string]any{"customRules": []any{rule}})
		if canSkipRestartForAddedUnreferenced(old, next) {
			t.Fatal("new referenced node must restart")
		}
	})
	t.Run("new node detouring old still defer when unreferenced", func(t *testing.T) {
		z := ss("Z", "9")
		z["detour"] = "B"
		old := base([]any{ss("A", "1"), ss("B", "2")}, nil)
		next := base([]any{ss("A", "1"), ss("B", "2"), z}, nil)
		if !canSkipRestartForAddedUnreferenced(old, next) {
			t.Fatal("unreferenced new chain member should defer")
		}
	})
	t.Run("non-server orthogonal change restart", func(t *testing.T) {
		rule := extRule("r1", nil, []any{"x"})
		rule["action"] = "direct"
		old := base([]any{ss("A", "1"), ss("B", "2")}, nil)
		next := base([]any{ss("A", "1"), ss("B", "2"), ss("Z", "9")}, map[string]any{"customRules": []any{rule}})
		if canSkipRestartForAddedUnreferenced(old, next) {
			t.Fatal("mixed rule change must not be swallowed by node defer")
		}
	})
}

func setupHotSwitch() (*Config, map[string]string, map[string]RuleTarget) {
	servers := []any{testServer("A", "1.1.1.1", nil), testServer("B", "2.2.2.2", nil)}
	old := mustConfig(&testing.T{}, testConfig(servers, map[string]any{"selectedServerId": "A"}))
	return old, map[string]string{"A": "tagA", "B": "tagB"}, map[string]RuleTarget{
		"custom:r1": {SelectorTag: "rule-sel-r1", MemberTag: "tagA"},
		"app:app1":  {SelectorTag: "rule-sel-app1", MemberTag: "tagA"},
	}
}

func TestPlanRuleHotSwitchMatrix(t *testing.T) {
	servers := []any{testServer("A", "1", nil), testServer("B", "2", nil)}
	idToTag := map[string]string{"A": "tagA", "B": "tagB"}
	ruleMap := map[string]RuleTarget{"custom:r1": {SelectorTag: "rule-sel-r1", MemberTag: "tagA"}}

	mk := func(target any) *Config {
		return mustConfig(t, testConfig(servers, map[string]any{"customRules": []any{extRule("r1", target, []any{"x"})}}))
	}
	cases := []struct {
		name       string
		oldTarget  any
		newTarget  any
		wantMember string
		wantOld    string
	}{
		{"node to node", "A", "B", "tagB", "tagA"},
		{"node to default", "A", nil, "proxy-selector", "tagA"},
		{"default to node", nil, "B", "tagB", "proxy-selector"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			puts, impossible := planRuleHotSwitch(mk(tc.oldTarget), mk(tc.newTarget), ruleMap, idToTag, nil)
			if impossible || len(puts) != 1 {
				t.Fatalf("puts=%v impossible=%v", puts, impossible)
			}
			if puts[0].SelectorTag != "rule-sel-r1" || puts[0].MemberTag != tc.wantMember || puts[0].OldMemberTag != tc.wantOld {
				t.Fatalf("put=%+v", puts[0])
			}
		})
	}
	t.Run("target unchanged empty puts", func(t *testing.T) {
		puts, impossible := planRuleHotSwitch(mk("A"), mk("A"), ruleMap, idToTag, nil)
		if impossible || len(puts) != 0 {
			t.Fatalf("puts=%v impossible=%v", puts, impossible)
		}
	})
	t.Run("disabled rule target does not plan", func(t *testing.T) {
		disabledRule := func(target any) map[string]any {
			rule := extRule("r1", target, []any{"x"})
			rule["enabled"] = false
			return rule
		}
		oldDisabled := mustConfig(t, testConfig(servers, map[string]any{"customRules": []any{disabledRule("A")}}))
		newDisabled := mustConfig(t, testConfig(servers, map[string]any{"customRules": []any{disabledRule("B")}}))
		puts, impossible := planRuleHotSwitch(oldDisabled, newDisabled, ruleMap, idToTag, nil)
		if impossible || len(puts) != 0 {
			t.Fatalf("puts=%v impossible=%v", puts, impossible)
		}
	})
	t.Run("missing target node impossible", func(t *testing.T) {
		puts, impossible := planRuleHotSwitch(mk("A"), mk("ghost"), ruleMap, idToTag, nil)
		if !impossible || puts != nil {
			t.Fatalf("puts=%v impossible=%v", puts, impossible)
		}
	})
	t.Run("missing rule map entry skips", func(t *testing.T) {
		puts, impossible := planRuleHotSwitch(mk("A"), mk("B"), map[string]RuleTarget{}, idToTag, nil)
		if impossible || len(puts) != 0 {
			t.Fatalf("puts=%v impossible=%v", puts, impossible)
		}
	})
	t.Run("nil rule map empty not impossible", func(t *testing.T) {
		puts, impossible := planRuleHotSwitch(mk("A"), mk("B"), nil, idToTag, nil)
		if impossible || len(puts) != 0 {
			t.Fatalf("puts=%v impossible=%v", puts, impossible)
		}
	})
	t.Run("nil id map impossible", func(t *testing.T) {
		if _, impossible := planRuleHotSwitch(mk("A"), mk("B"), ruleMap, nil, nil); !impossible {
			t.Fatal("nil id map must be impossible")
		}
	})
	t.Run("dirty target impossible", func(t *testing.T) {
		oldFP := computeServersFingerprint(mk("A"))
		next := mk("B")
		serverByID(next, "B")["address"] = "changed"
		if _, impossible := planRuleHotSwitch(mk("A"), next, ruleMap, idToTag, oldFP); !impossible {
			t.Fatal("dirty target must reject hot switch")
		}
	})
	t.Run("app rules node default and multi rule puts", func(t *testing.T) {
		app := func(target any) map[string]any {
			return map[string]any{"appId": "app1", "action": "proxy", "enabled": true, "targetServerId": target}
		}
		mkApp := func(target any) *Config {
			return mustConfig(t, testConfig(servers, map[string]any{"appRules": []any{app(target)}}))
		}
		appMap := map[string]RuleTarget{"app:app1": {SelectorTag: "rule-sel-app1", MemberTag: "tagA"}}
		puts, impossible := planRuleHotSwitch(mkApp("A"), mkApp(nil), appMap, idToTag, nil)
		if impossible || len(puts) != 1 || puts[0].SelectorTag != "rule-sel-app1" || puts[0].MemberTag != "proxy-selector" || puts[0].OldMemberTag != "tagA" {
			t.Fatalf("app puts=%v impossible=%v", puts, impossible)
		}

		bothMap := map[string]RuleTarget{
			"custom:r1": {SelectorTag: "rule-sel-r1", MemberTag: "tagA"},
			"custom:r2": {SelectorTag: "rule-sel-r2", MemberTag: "tagA"},
		}
		old := mustConfig(t, testConfig(servers, map[string]any{"customRules": []any{extRule("r1", "A", []any{"x"}), extRule("r2", "A", []any{"y"})}}))
		next := mustConfig(t, testConfig(servers, map[string]any{"customRules": []any{extRule("r1", "B", []any{"x"}), extRule("r2", nil, []any{"y"})}}))
		puts, impossible = planRuleHotSwitch(old, next, bothMap, idToTag, nil)
		want := []SelectorPut{
			{SelectorTag: "rule-sel-r1", MemberTag: "tagB", OldMemberTag: "tagA"},
			{SelectorTag: "rule-sel-r2", MemberTag: "proxy-selector", OldMemberTag: "tagA"},
		}
		if impossible || !reflect.DeepEqual(puts, want) {
			t.Fatalf("puts=%v impossible=%v want=%v", puts, impossible, want)
		}
	})
}

func TestPlanHotSwitchMatrix(t *testing.T) {
	mkServers := func() []any { return []any{testServer("A", "1", nil), testServer("B", "2", nil)} }
	idToTag := map[string]string{"A": "tagA", "B": "tagB"}
	mk := func(selected string) *Config {
		return mustConfig(t, testConfig(mkServers(), map[string]any{"selectedServerId": selected}))
	}

	t.Run("global switch", func(t *testing.T) {
		plan := planHotSwitch(mk("A"), mk("B"), idToTag, nil, nil, false)
		if plan.Kind != "global" || len(plan.Puts) != 1 || plan.Puts[0].MemberTag != "tagB" || plan.Puts[0].OldMemberTag != "tagA" {
			t.Fatalf("plan=%+v", plan)
		}
	})
	t.Run("direct sentinel switch", func(t *testing.T) {
		plan := planHotSwitch(mk("A"), mk(directServerID), idToTag, nil, nil, false)
		if plan.Kind != "global" || plan.Puts[0].MemberTag != "direct" {
			t.Fatalf("plan=%+v", plan)
		}
	})
	t.Run("target absent in old server set none", func(t *testing.T) {
		next := mk("B")
		serverByID(next, "B")["id"] = "C"
		next.Raw["selectedServerId"] = "C"
		plan := planHotSwitch(mk("A"), next, idToTag, nil, nil, false)
		if plan.Kind != "none" {
			t.Fatalf("plan=%+v", plan)
		}
	})
	t.Run("structural norm flip none", func(t *testing.T) {
		next := mk("B")
		next.Raw["enableIPv6"] = true
		plan := planHotSwitch(mk("A"), next, idToTag, nil, nil, false)
		if plan.Kind != "none" || plan.MustRestart {
			t.Fatalf("plan=%+v", plan)
		}
	})
	t.Run("rules and global both", func(t *testing.T) {
		servers := mkServers()
		ruleMap := map[string]RuleTarget{"custom:r1": {SelectorTag: "rule-sel-r1", MemberTag: "tagA"}}
		oldRaw := testConfig(servers, map[string]any{"selectedServerId": "A", "customRules": []any{extRule("r1", "A", []any{"x"})}})
		newRaw := testConfig(servers, map[string]any{"selectedServerId": "B", "customRules": []any{extRule("r1", "B", []any{"x"})}})
		plan := planHotSwitch(mustConfig(t, oldRaw), mustConfig(t, newRaw), idToTag, ruleMap, nil, false)
		if plan.Kind != "both" || len(plan.Puts) != 2 {
			t.Fatalf("plan=%+v", plan)
		}
	})
}

func TestPlanHotSwitchMeshRouteGuards(t *testing.T) {
	wgFull := testWG("full", map[string]any{"allowInternet": true})
	wgFull2 := testWG("full2", map[string]any{"allowInternet": true})
	wgOff := testWG("off", map[string]any{"allowInternet": false})
	ssNode := testServer("ss", "1", nil)
	idToTag := map[string]string{"full": "tag-full", "full2": "tag-full2", "off": "tag-off", "ss": "tag-ss", "onlysub": "tag-onlysub"}
	mk := func(list []any, selected string) *Config {
		return mustConfig(t, testConfig(list, map[string]any{"selectedServerId": selected}))
	}
	t.Run("full tunnel to offmesh flips fallback", func(t *testing.T) {
		list := []any{wgFull, wgOff}
		plan := planHotSwitch(mk(list, "full"), mk(list, "off"), idToTag, nil, nil, false)
		if plan.Kind != "none" {
			t.Fatalf("plan=%+v", plan)
		}
	})
	t.Run("offmesh to ordinary proxy flips fallback", func(t *testing.T) {
		list := []any{wgOff, ssNode}
		plan := planHotSwitch(mk(list, "off"), mk(list, "ss"), idToTag, nil, nil, false)
		if plan.Kind != "none" {
			t.Fatalf("plan=%+v", plan)
		}
	})
	t.Run("same side full tunnel hot switch", func(t *testing.T) {
		list := []any{wgFull, wgFull2}
		plan := planHotSwitch(mk(list, "full"), mk(list, "full2"), idToTag, nil, nil, false)
		if plan.Kind != "global" || plan.Puts[0].MemberTag != "tag-full2" {
			t.Fatalf("plan=%+v", plan)
		}
	})
	t.Run("selected-only force route subnet blocks hot switch", func(t *testing.T) {
		only := testWG("onlysub", map[string]any{"allowInternet": true, "alwaysRouteSubnets": false, "allowedIPs": []any{"10.5.0.0/24"}})
		list := []any{wgFull, only}
		plan := planHotSwitch(mk(list, "full"), mk(list, "onlysub"), idToTag, nil, nil, false)
		if plan.Kind != "none" {
			t.Fatalf("plan=%+v", plan)
		}
	})
}

func TestConnectionMatchesSwitchedPairs(t *testing.T) {
	pairs := []SwitchedMemberPair{{SelectorTag: "proxy-selector", OldMemberTag: "Hk01"}}
	if !ConnectionMatchesSwitchedPairs([]string{"Hk01", "proxy-selector"}, pairs) {
		t.Fatal("global old-member connection must match")
	}
	if !ConnectionMatchesSwitchedPairs([]string{"Hk01", "proxy-selector", "rule-sel-x"}, pairs) {
		t.Fatal("nested follow-global rule connection must match")
	}
	if ConnectionMatchesSwitchedPairs([]string{"Hk01", "rule-sel-x"}, pairs) {
		t.Fatal("fixed-rule old node must not match global pair")
	}
	if ConnectionMatchesSwitchedPairs([]string{"Hk02", "proxy-selector"}, pairs) {
		t.Fatal("new member must not match")
	}
	directPairs := []SwitchedMemberPair{{SelectorTag: "proxy-selector", OldMemberTag: "direct"}}
	if !ConnectionMatchesSwitchedPairs([]string{"direct", "proxy-selector"}, directPairs) ||
		ConnectionMatchesSwitchedPairs([]string{"direct"}, directPairs) {
		t.Fatal("direct pair must distinguish global direct from rule/local direct")
	}
	if ConnectionMatchesSwitchedPairs(nil, pairs) || ConnectionMatchesSwitchedPairs([]string{}, pairs) {
		t.Fatal("empty chains never match")
	}
}
