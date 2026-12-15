package orchestrator

import (
	"context"
	"testing"

	"github.com/dsanying/shadowvpn-core/desktop"
)

func desktopTestHost(context.Context, *Config) (*desktop.Host, error) {
	return &desktop.Host{
		Platform: "linux", Arch: "x64", CoreVersion: "1.14.0",
		UserDataDir: "/tmp/shadowvpn-orchestrator-test", CustomRulesDir: "/tmp/shadowvpn-orchestrator-test/rules",
		ProbeDirectPort: 18081, ProbeProxyPort: 18082, TailscaleAPIPort: 19090,
		ValidSRSFile: func(string) bool { return true }, CustomRuleFiles: map[string]bool{},
	}, nil
}

func validSSServer(id, name string, extra map[string]any) map[string]any {
	out := testServer(id, "198.51.100.10", map[string]any{
		"shadowsocksSettings": map[string]any{"method": "aes-128-gcm", "password": "pw"},
	})
	out["name"] = name
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func TestDesktopBuilderAdapter(t *testing.T) {
	builder := NewDesktopBuilder(desktopTestHost, nil)
	raw := testConfig([]any{
		validSSServer("a", "Node A", nil),
		validSSServer("b", "Node B", map[string]any{"detour": "naive-n"}),
		map[string]any{"id": "naive-n", "name": "Naive N", "protocol": "naive", "address": "n.example.com", "port": 443},
	}, map[string]any{"selectedServerId": "a", "mixedPort": 7890, "proxyModeType": "systemProxy"})
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	res, err := builder.Build(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Config == nil || res.IDToTagMap["a"] == "" {
		t.Fatalf("result=%+v", res)
	}
	if _, alive := res.IDToTagMap["b"]; alive {
		t.Fatalf("detour referencer should be pre-pruned from id map: %+v", res.IDToTagMap)
	}
	if len(res.InvalidNodes) != 1 || res.InvalidNodes[0].ID != "b" || res.InvalidNodes[0].Tag != "Node B" {
		t.Fatalf("invalid=%+v", res.InvalidNodes)
	}
}
