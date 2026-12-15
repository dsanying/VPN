package orchestrator

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func sbConfig(nodes []map[string]any, members []string, def string, rules []any) map[string]any {
	outbounds := []any{}
	for _, n := range nodes {
		cp := map[string]any{"type": "shadowsocks", "tag": n["tag"]}
		if detour, ok := n["detour"]; ok {
			cp["detour"] = detour
		}
		if typ, ok := n["type"]; ok {
			cp["type"] = typ
		}
		outbounds = append(outbounds, cp)
	}
	memberValues := make([]any, len(members))
	for i, m := range members {
		memberValues[i] = m
	}
	outbounds = append(outbounds,
		map[string]any{"type": "selector", "tag": "proxy-selector", "outbounds": memberValues, "default": def},
		map[string]any{"type": "direct", "tag": "direct"},
		map[string]any{"type": "block", "tag": "block"},
	)
	if rules == nil {
		rules = []any{}
	}
	return map[string]any{"log": map[string]any{}, "inbounds": []any{}, "outbounds": outbounds, "route": map[string]any{"rules": rules}}
}

func gateUserConfig(ids []string, selected string) *Config {
	servers := []any{}
	for _, id := range ids {
		servers = append(servers, map[string]any{"id": id})
	}
	c, _ := ParseConfig(map[string]any{"servers": servers, "selectedServerId": selected})
	return c
}

func makePruneState(idToTag map[string]string) *pruneState {
	return &pruneState{idToTag: idToTag, invalidNodes: map[string]InvalidNodeInfo{}, log: func(string, string) {}}
}

func tagsOf(cfg map[string]any) []string {
	out := []string{}
	for _, o := range configObjectsList(cfg, "outbounds") {
		out = append(out, outboundTag(o))
	}
	return out
}

func selector(cfg map[string]any, tag string) map[string]any {
	for _, o := range configObjectsList(cfg, "outbounds") {
		if outboundTag(o) == tag {
			return o
		}
	}
	return nil
}

func containsString(in []string, want string) bool {
	for _, s := range in {
		if s == want {
			return true
		}
	}
	return false
}

func TestParseCheckIndexes(t *testing.T) {
	cases := []struct {
		in       string
		outbound int
		endpoint int
	}{
		{"FATAL outbounds[2].method: unknown method", 2, -1},
		{"initialize outbound[5]: bad", 5, -1},
		{"dependency[ghost] not found for outbound[3]", 3, -1},
		{"endpoints[1]: unknown endpoint type", -1, 1},
		{"endpoint[2]: bad", -1, 2},
		{"outbounds[0].password missing", 0, -1},
		{"some unrelated error", -1, -1},
	}
	for _, tc := range cases {
		ob, hasOb := ParseCheckOutboundIndex(tc.in)
		ep, hasEp := ParseCheckEndpointIndex(tc.in)
		gotOb, gotEp := -1, -1
		if hasOb {
			gotOb = ob
		}
		if hasEp {
			gotEp = ep
		}
		if gotOb != tc.outbound || gotEp != tc.endpoint {
			t.Fatalf("%q → outbound %d endpoint %d", tc.in, gotOb, gotEp)
		}
	}
}

func TestPrunedSelectorDefault(t *testing.T) {
	if got := PrunedSelectorDefault("rule-sel-r1", []string{"jp", "proxy-selector"}); got != "proxy-selector" {
		t.Fatalf("rule-sel default=%q", got)
	}
	if got := PrunedSelectorDefault("rule-sel-app-com.foo", []string{"jp", "proxy-selector"}); got != "proxy-selector" {
		t.Fatalf("app rule-sel default=%q", got)
	}
	if got := PrunedSelectorDefault("proxy-selector", []string{"jp", "sg"}); got != "jp" {
		t.Fatalf("proxy selector default=%q", got)
	}
	if got := PrunedSelectorDefault("auto-urltest", []string{"jp"}); got != "jp" {
		t.Fatalf("urltest default=%q", got)
	}
	if got := PrunedSelectorDefault("proxy-selector", nil); got != "" {
		t.Fatalf("empty default=%q", got)
	}
}

func TestPruneTagsClosureCascadeAndDefaults(t *testing.T) {
	t.Run("detour referencer cascades", func(t *testing.T) {
		st := makePruneState(map[string]string{"a": "A", "b": "B", "c": "C"})
		sb := sbConfig([]map[string]any{{"tag": "A"}, {"tag": "B"}, {"tag": "C", "detour": "B"}}, []string{"A", "B", "C"}, "A", nil)
		err := st.pruneTagsClosure(sb, gateUserConfig([]string{"a", "b", "c"}, "a"), map[string]bool{"B": true}, "check")
		if err != nil {
			t.Fatal(err)
		}
		tags := tagsOf(sb)
		if containsString(tags, "B") || containsString(tags, "C") || !containsString(tags, "A") {
			t.Fatalf("tags=%v", tags)
		}
		if got := stringMembers(selector(sb, "proxy-selector")["outbounds"]); !reflect.DeepEqual(got, []string{"A"}) {
			t.Fatalf("members=%v", got)
		}
		if _, ok := st.invalidNodes["b"]; !ok {
			t.Fatalf("invalid nodes=%v", st.invalidNodes)
		}
		if _, ok := st.invalidNodes["c"]; !ok || st.invalidNodes["c"].Reason != "所依赖的节点被剔除（级联）" {
			t.Fatalf("invalid nodes=%v", st.invalidNodes)
		}
		if _, exists := st.idToTag["b"]; exists {
			t.Fatal("pruned id remained in idToTag")
		}
	})

	t.Run("shadowtls outer and inner pair removed", func(t *testing.T) {
		st := makePruneState(map[string]string{"a": "A", "b": "B"})
		sb := sbConfig([]map[string]any{{"tag": "A"}, {"tag": "B", "detour": "stls-out-b"}}, []string{"A", "B"}, "A", nil)
		sb["outbounds"] = append(sb["outbounds"].([]any), map[string]any{"type": "shadowtls", "tag": "stls-out-b"})
		err := st.pruneTagsClosure(sb, gateUserConfig([]string{"a", "b"}, "a"), map[string]bool{"stls-out-b": true}, "check")
		if err != nil {
			t.Fatal(err)
		}
		tags := tagsOf(sb)
		if containsString(tags, "stls-out-b") || containsString(tags, "B") || !containsString(tags, "A") {
			t.Fatalf("tags=%v", tags)
		}
	})

	t.Run("selected cascade throws before mutation", func(t *testing.T) {
		st := makePruneState(map[string]string{"a": "A", "b": "B"})
		sb := sbConfig([]map[string]any{{"tag": "A", "detour": "B"}, {"tag": "B"}}, []string{"A", "B"}, "A", nil)
		err := st.pruneTagsClosure(sb, gateUserConfig([]string{"a", "b"}, "a"), map[string]bool{"B": true}, "check")
		if err == nil || !strings.Contains(err.Error(), "请更换节点") {
			t.Fatalf("err=%v", err)
		}
		if !containsString(tagsOf(sb), "B") {
			t.Fatal("selected-throw must happen before deletion")
		}
	})

	t.Run("selector default semantics after prune", func(t *testing.T) {
		st := makePruneState(map[string]string{"hkid": "hk", "jpid": "jp"})
		sb := map[string]any{
			"outbounds": []any{
				map[string]any{"type": "selector", "tag": "proxy-selector", "outbounds": []any{"hk", "jp"}, "default": "hk"},
				map[string]any{"type": "selector", "tag": "rule-sel-r1", "outbounds": []any{"hk", "jp", "proxy-selector"}, "default": "hk"},
				map[string]any{"type": "vless", "tag": "hk"},
				map[string]any{"type": "vless", "tag": "jp"},
			},
			"route": map[string]any{"rules": []any{}},
		}
		err := st.pruneTagsClosure(sb, gateUserConfig(nil, ""), map[string]bool{"hk": true}, "check")
		if err != nil {
			t.Fatal(err)
		}
		proxySel := selector(sb, "proxy-selector")
		ruleSel := selector(sb, "rule-sel-r1")
		if got := stringMembers(proxySel["outbounds"]); !reflect.DeepEqual(got, []string{"jp"}) {
			t.Fatalf("proxy members=%v", got)
		}
		if got := stringMembers(ruleSel["outbounds"]); !reflect.DeepEqual(got, []string{"jp", "proxy-selector"}) {
			t.Fatalf("rule members=%v", got)
		}
		if ruleSel["default"] != "proxy-selector" || proxySel["default"] != "jp" {
			t.Fatalf("defaults rule=%v proxy=%v", ruleSel["default"], proxySel["default"])
		}
	})

	t.Run("route dead reference repaired", func(t *testing.T) {
		st := makePruneState(map[string]string{"a": "A", "b": "B"})
		rules := []any{map[string]any{"action": "route", "outbound": "B"}}
		sb := sbConfig([]map[string]any{{"tag": "A"}, {"tag": "B"}}, []string{"A", "B"}, "A", rules)
		if err := st.pruneTagsClosure(sb, gateUserConfig([]string{"a", "b"}, "a"), map[string]bool{"B": true}, "check"); err != nil {
			t.Fatal(err)
		}
		rule := configObjectsList(sb["route"].(map[string]any), "rules")[0]
		if rule["outbound"] != "proxy-selector" {
			t.Fatalf("route=%v", rule)
		}
	})

	t.Run("empty proxy selector throws", func(t *testing.T) {
		st := makePruneState(map[string]string{"a": "A"})
		sb := sbConfig([]map[string]any{{"tag": "A"}}, []string{"A"}, "A", nil)
		err := st.pruneTagsClosure(sb, gateUserConfig([]string{"a"}, "zzz"), map[string]bool{"A": true}, "check")
		if err == nil || !strings.Contains(err.Error(), "没有可用的代理节点") {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("endpoints removed too", func(t *testing.T) {
		st := makePruneState(map[string]string{"a": "A", "w": "W"})
		sb := sbConfig([]map[string]any{{"tag": "A"}}, []string{"A"}, "A", nil)
		sb["endpoints"] = []any{map[string]any{"type": "wireguard", "tag": "W"}}
		if err := st.pruneTagsClosure(sb, gateUserConfig([]string{"a", "w"}, "a"), map[string]bool{"W": true}, "check"); err != nil {
			t.Fatal(err)
		}
		if len(configObjectsList(sb, "endpoints")) != 0 {
			t.Fatalf("endpoints=%v", sb["endpoints"])
		}
	})
}

type checkStep struct {
	stderr   string
	failOpen bool
	err      error
}

func checkerOf(steps ...checkStep) (CheckFunc, *int) {
	calls := new(int)
	return func(context.Context, map[string]any) (string, bool, error) {
		i := *calls
		*calls++
		if i >= len(steps) {
			return "", false, nil
		}
		s := steps[i]
		return s.stderr, s.failOpen, s.err
	}, calls
}

func fail(stderr string) checkStep { return checkStep{stderr: stderr, err: errors.New("check failed")} }
func ok() checkStep                { return checkStep{} }

func TestCheckAndPruneConfigMatrix(t *testing.T) {
	t.Run("bad node pruned route repaired invalid recorded", func(t *testing.T) {
		st := makePruneState(map[string]string{"a": "A", "b": "B", "c": "C"})
		rules := []any{map[string]any{"action": "route", "outbound": "B"}}
		sb := sbConfig([]map[string]any{{"tag": "A"}, {"tag": "B"}, {"tag": "C"}}, []string{"A", "B", "C"}, "A", rules)
		checker, calls := checkerOf(fail("FATAL outbounds[1].method: unknown method"), ok())
		pruned, err := st.checkAndPruneConfig(context.Background(), checker, sb, gateUserConfig([]string{"a", "b", "c"}, "a"))
		if err != nil || pruned != 1 || *calls != 2 {
			t.Fatalf("pruned=%d calls=%d err=%v", pruned, *calls, err)
		}
		if containsString(tagsOf(sb), "B") || st.invalidNodes["b"].Reason != "配置无法通过 sing-box 校验" {
			t.Fatalf("tags=%v invalid=%v", tagsOf(sb), st.invalidNodes)
		}
		rule := configObjectsList(sb["route"].(map[string]any), "rules")[0]
		if rule["outbound"] != "proxy-selector" {
			t.Fatalf("route=%v", rule)
		}
	})

	t.Run("iterates until clean", func(t *testing.T) {
		st := makePruneState(map[string]string{"a": "A", "b": "B", "c": "C", "d": "D"})
		sb := sbConfig([]map[string]any{{"tag": "A"}, {"tag": "B"}, {"tag": "C"}, {"tag": "D"}}, []string{"A", "B", "C", "D"}, "A", nil)
		checker, calls := checkerOf(fail("outbounds[1].x: bad"), fail("outbounds[2].x: bad"), ok())
		pruned, err := st.checkAndPruneConfig(context.Background(), checker, sb, gateUserConfig([]string{"a", "b", "c", "d"}, "a"))
		if err != nil || pruned != 2 || *calls != 3 {
			t.Fatalf("pruned=%d calls=%d err=%v", pruned, *calls, err)
		}
		tags := tagsOf(sb)
		if containsString(tags, "B") || containsString(tags, "D") || !containsString(tags, "A") || !containsString(tags, "C") {
			t.Fatalf("tags=%v", tags)
		}
	})

	t.Run("selected node throw", func(t *testing.T) {
		st := makePruneState(map[string]string{"a": "A", "b": "B"})
		sb := sbConfig([]map[string]any{{"tag": "A"}, {"tag": "B"}}, []string{"A", "B"}, "A", nil)
		checker, _ := checkerOf(fail("outbounds[0].method: unknown"))
		_, err := st.checkAndPruneConfig(context.Background(), checker, sb, gateUserConfig([]string{"a", "b"}, "a"))
		if err == nil || !strings.Contains(err.Error(), "请更换节点") {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("opaque error degrades closed", func(t *testing.T) {
		st := makePruneState(map[string]string{"a": "A"})
		sb := sbConfig([]map[string]any{{"tag": "A"}}, []string{"A"}, "A", nil)
		checker, _ := checkerOf(fail("some opaque parse error without index"))
		_, err := st.checkAndPruneConfig(context.Background(), checker, sb, gateUserConfig([]string{"a"}, "a"))
		if err == nil || !strings.Contains(err.Error(), "配置校验失败") {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("builtin outbound hit degrades closed", func(t *testing.T) {
		st := makePruneState(map[string]string{"a": "A"})
		sb := sbConfig([]map[string]any{{"tag": "A"}}, []string{"A"}, "A", nil)
		checker, _ := checkerOf(fail("outbounds[1].outbounds: bad")) // proxy-selector at index 1
		_, err := st.checkAndPruneConfig(context.Background(), checker, sb, gateUserConfig([]string{"a"}, "a"))
		if err == nil || !strings.Contains(err.Error(), "配置校验失败") {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("fail open skipped", func(t *testing.T) {
		st := makePruneState(map[string]string{"a": "A"})
		sb := sbConfig([]map[string]any{{"tag": "A"}}, []string{"A"}, "A", nil)
		checker, _ := checkerOf(checkStep{stderr: "spawn ENOENT", failOpen: true, err: errors.New("spawn ENOENT")})
		pruned, err := st.checkAndPruneConfig(context.Background(), checker, sb, gateUserConfig([]string{"a"}, "a"))
		if err != nil || pruned != 0 || !containsString(tagsOf(sb), "A") {
			t.Fatalf("pruned=%d err=%v tags=%v", pruned, err, tagsOf(sb))
		}
	})

	t.Run("endpoint index pruned", func(t *testing.T) {
		st := makePruneState(map[string]string{"a": "A", "w": "W"})
		sb := sbConfig([]map[string]any{{"tag": "A"}}, []string{"A"}, "A", nil)
		sb["endpoints"] = []any{map[string]any{"type": "custom", "tag": "W"}}
		checker, _ := checkerOf(fail("endpoints[0]: unknown endpoint type: foo"), ok())
		pruned, err := st.checkAndPruneConfig(context.Background(), checker, sb, gateUserConfig([]string{"a", "w"}, "a"))
		if err != nil || pruned != 1 || len(configObjectsList(sb, "endpoints")) != 0 {
			t.Fatalf("pruned=%d err=%v endpoints=%v", pruned, err, sb["endpoints"])
		}
	})

	t.Run("prune cap throws", func(t *testing.T) {
		st := makePruneState(map[string]string{"sel": "SEL", "n1": "N1", "n2": "N2", "n3": "N3", "n4": "N4"})
		sb := sbConfig([]map[string]any{{"tag": "SEL"}, {"tag": "N1"}, {"tag": "N2"}, {"tag": "N3"}, {"tag": "N4"}}, []string{"SEL", "N1", "N2", "N3", "N4"}, "SEL", nil)
		checker, _ := checkerOf(
			fail("outbounds[1].method: bad"), fail("outbounds[1].method: bad"),
			fail("outbounds[1].method: bad"), fail("outbounds[1].method: bad"),
		)
		_, err := st.checkAndPruneConfig(context.Background(), checker, sb, gateUserConfig([]string{"n1", "n2", "n3"}, "sel"))
		if err == nil || !strings.Contains(err.Error(), "已剔除 3 个非法节点仍无法通过校验") {
			t.Fatalf("err=%v", err)
		}
		if len(st.invalidNodes) != 3 || !reflect.DeepEqual(stringMembers(selector(sb, "proxy-selector")["outbounds"]), []string{"SEL", "N4"}) {
			t.Fatalf("invalid=%v members=%v", st.invalidNodes, selector(sb, "proxy-selector"))
		}
	})
}
