package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dsanying/shadowvpn-core/desktop"
	"github.com/dsanying/shadowvpn-core/orchestrator"
	"github.com/sagernet/sing-box/common/srs"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
)

type desktopGoldenTestInput struct {
	Config      json.RawMessage `json:"config"`
	Platform    string          `json:"platform"`
	Arch        string          `json:"arch"`
	CoreVersion string          `json:"coreVersion"`
}

type desktopGoldenTestFile struct {
	Input json.RawMessage `json:"input"`
}

func readDesktopGoldenInput(t *testing.T, name string) desktopGoldenTestInput {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "poc", "golden-desktop", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var file desktopGoldenTestFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	var input desktopGoldenTestInput
	if err := json.Unmarshal(file.Input, &input); err != nil {
		t.Fatal(err)
	}
	return input
}

func mustFreePort(t *testing.T) int {
	t.Helper()
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func writeEmptySRS(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := srs.Write(file, option.PlainRuleSet{}, C.RuleSetVersionCurrent); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func desktopIntegrationBuilder(t *testing.T, input desktopGoldenTestInput) orchestrator.Builder {
	t.Helper()
	userDataDir := t.TempDir()
	customRulesDir := filepath.Join(userDataDir, "custom-rules")
	if err := os.MkdirAll(customRulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, fileName := range []string{"geosite-cn.srs", "geosite-geolocation-!cn.srs", "geoip-cn.srs", "geosite-private.srs"} {
		writeEmptySRS(t, filepath.Join(userDataDir, "rules", fileName))
	}
	tailscaleAPIPort := mustFreePort(t)
	return orchestrator.NewDesktopBuilder(
		func(context.Context, *orchestrator.Config) (*desktop.Host, error) {
			return &desktop.Host{
				Platform:         input.Platform,
				Arch:             input.Arch,
				CoreVersion:      input.CoreVersion,
				UserDataDir:      userDataDir,
				CustomRulesDir:   customRulesDir,
				TailscaleAPIPort: tailscaleAPIPort,
				ValidSRSFile: func(path string) bool {
					_, err := os.Stat(path)
					return err == nil
				},
				CustomRuleFiles: map[string]bool{},
			}, nil
		},
		nil,
	)
}

func desktopGoldenConfig(t *testing.T, input desktopGoldenTestInput) map[string]any {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal(input.Config, &raw); err != nil {
		t.Fatal(err)
	}
	raw["mixedPort"] = mustFreePort(t)
	return raw
}

func selectorNow(t *testing.T, kernel *EmbeddedKernel, tag string) string {
	t.Helper()
	inst := kernel.instance()
	if inst == nil {
		t.Fatal("内核未运行")
	}
	outbound, loaded := inst.box.Outbound().Outbound(tag)
	if !loaded {
		t.Fatalf("selector %s 不存在", tag)
	}
	group, ok := outbound.(interface{ Now() string })
	if !ok {
		t.Fatalf("%s 不是 outbound group", tag)
	}
	return group.Now()
}

func waitPortClosed(t *testing.T, port int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond)
		if err != nil {
			return
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("端口在 Stop 后仍接受连接")
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func prepareGoldenVLESSForBoot(raw map[string]any) {
	for _, item := range raw["servers"].([]any) {
		server := item.(map[string]any)
		if server["protocol"] == "vless" {
			server["uuid"] = "3fa85f64-5717-4562-b3fc-2c963f66afa6"
		}
	}
}

func TestEmbeddedKernelOrchestratorGoldenEndToEnd(t *testing.T) {
	input := readDesktopGoldenInput(t, "multi-node-select-second")
	raw := desktopGoldenConfig(t, input)
	prepareGoldenVLESSForBoot(raw)
	mixedPort := raw["mixedPort"].(int)

	kernel := NewEmbeddedKernel()
	orch := orchestrator.New(orchestrator.Options{
		Builder:              desktopIntegrationBuilder(t, input),
		Kernel:               kernel,
		ReassertAttempts:     1,
		ReassertRetryDelay:   0,
		TailscaleStateExists: func(string) bool { return false },
	})
	outcome, err := orch.Start(context.Background(), raw)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if outcome.Decision != orchestrator.DecisionStarted || !orch.Status().Running || !kernel.Running() {
		t.Fatalf("启动结果异常 outcome=%+v status=%+v kernelRunning=%v", outcome, orch.Status(), kernel.Running())
	}
	if got := selectorNow(t, kernel, "proxy-selector"); got != "日本" {
		t.Fatalf("初始 selector=%q，want 日本", got)
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", mixedPort), time.Second)
	if err != nil {
		t.Fatalf("mixed 端口不可连接: %v", err)
	}
	conn.Close()

	next, err := cloneGeneratedConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	next["selectedServerId"] = "s1"
	outcome, err = orch.ApplyConfig(context.Background(), next)
	if err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	if outcome.Decision != orchestrator.DecisionHotSwitchGlobal {
		t.Fatalf("热切决策=%s outcome=%+v", outcome.Decision, outcome)
	}
	if got := selectorNow(t, kernel, "proxy-selector"); got != "香港" {
		t.Fatalf("热切后 selector=%q，want 香港", got)
	}

	if err := orch.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if orch.Status().Running || kernel.Running() {
		t.Fatal("Stop 后仍标记运行")
	}
	waitPortClosed(t, mixedPort)
}

type failSelectOnceKernel struct {
	*EmbeddedKernel
	fail atomic.Bool
}

func (k *failSelectOnceKernel) SelectOutbound(ctx context.Context, selectorTag, memberTag string) error {
	if k.fail.Swap(false) {
		return errors.New("injected selector failure")
	}
	return k.EmbeddedKernel.SelectOutbound(ctx, selectorTag, memberTag)
}

func TestEmbeddedKernelHotReplacePreservesSelectorCache(t *testing.T) {
	input := readDesktopGoldenInput(t, "global-shadowsocks")
	raw := desktopGoldenConfig(t, input)
	builder := desktopIntegrationBuilder(t, input)
	userConfig, err := orchestrator.ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	built, err := builder.Build(context.Background(), userConfig)
	if err != nil {
		t.Fatal(err)
	}

	kernel := NewEmbeddedKernel()
	if err := kernel.Start(context.Background(), built.Config); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer kernel.Stop(context.Background())
	if got := selectorNow(t, kernel, "proxy-selector"); got != "HK" {
		t.Fatalf("初始 selector=%q，want HK", got)
	}
	if err := kernel.SelectOutbound(context.Background(), "proxy-selector", "direct"); err != nil {
		t.Fatalf("SelectOutbound: %v", err)
	}
	if err := kernel.Start(context.Background(), built.Config); err != nil {
		t.Fatalf("固定端口/cache_file 热替换失败: %v", err)
	}
	if got := selectorNow(t, kernel, "proxy-selector"); got != "direct" {
		t.Fatalf("热替换后 selector=%q，want direct（共享 cache_file 持久态）", got)
	}
}

func TestHotSwitchFailureFallsBackToRealKernelReplace(t *testing.T) {
	input := readDesktopGoldenInput(t, "multi-node-select-second")
	raw := desktopGoldenConfig(t, input)
	prepareGoldenVLESSForBoot(raw)
	mixedPort := raw["mixedPort"].(int)

	kernel := &failSelectOnceKernel{EmbeddedKernel: NewEmbeddedKernel()}
	orch := orchestrator.New(orchestrator.Options{
		Builder:            desktopIntegrationBuilder(t, input),
		Kernel:             kernel,
		ReassertAttempts:   1,
		ReassertRetryDelay: 0,
	})
	if _, err := orch.Start(context.Background(), raw); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer orch.Stop(context.Background())

	next, err := cloneGeneratedConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	next["selectedServerId"] = "s1"
	kernel.fail.Store(true)
	outcome, err := orch.ApplyConfig(context.Background(), next)
	if err != nil {
		t.Fatalf("ApplyConfig 兜底热替换失败: %v", err)
	}
	if outcome.Decision != orchestrator.DecisionRestarted || !outcome.Restarted {
		t.Fatalf("未走整核热替换兜底: %+v", outcome)
	}
	if !kernel.Running() {
		t.Fatal("兜底后内核未运行")
	}
	if got := selectorNow(t, kernel.EmbeddedKernel, "proxy-selector"); got != "香港" {
		t.Fatalf("兜底后 selector=%q，want 香港", got)
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", mixedPort), time.Second)
	if err != nil {
		t.Fatalf("兜底后 mixed 端口不可连接: %v", err)
	}
	conn.Close()
}

func startEchoServer(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buf := make([]byte, 4096)
				for {
					n, err := conn.Read(buf)
					if n > 0 {
						if _, writeErr := conn.Write(buf[:n]); writeErr != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func handleTestSocksConn(conn net.Conn, targetPort int) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	head := make([]byte, 2)
	if _, err := io.ReadFull(conn, head); err != nil || head[0] != 5 {
		return
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return
	}
	request := make([]byte, 4)
	if _, err := io.ReadFull(conn, request); err != nil || request[0] != 5 || request[1] != 1 {
		return
	}
	var host string
	switch request[3] {
	case 1:
		addr := make([]byte, 4)
		if _, err := io.ReadFull(conn, addr); err != nil {
			return
		}
		host = net.IP(addr).String()
	case 3:
		length := make([]byte, 1)
		if _, err := io.ReadFull(conn, length); err != nil {
			return
		}
		name := make([]byte, int(length[0]))
		if _, err := io.ReadFull(conn, name); err != nil {
			return
		}
		host = string(name)
	case 4:
		addr := make([]byte, 16)
		if _, err := io.ReadFull(conn, addr); err != nil {
			return
		}
		host = net.IP(addr).String()
	default:
		return
	}
	portBytes := make([]byte, 2)
	if _, err := io.ReadFull(conn, portBytes); err != nil {
		return
	}
	// 目标是公网 TEST-NET 地址（只为让路由走进代理）；测试上游统一回接到本地 echo 服务器。
	_ = host
	_ = portBytes
	target, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", targetPort), 2*time.Second)
	if err != nil {
		conn.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer target.Close()
	if _, err := conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() { io.Copy(target, conn); done <- struct{}{} }()
	go func() { io.Copy(conn, target); done <- struct{}{} }()
	<-done
}

func startTestSocksServer(t *testing.T, targetPort int) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go handleTestSocksConn(conn, targetPort)
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func connectThroughMixed(t *testing.T, mixedPort int, target string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", mixedPort), time.Second)
	if err != nil {
		t.Fatalf("连接 mixed 入站失败: %v", err)
	}
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
		conn.Close()
		t.Fatalf("CONNECT 写入失败: %v", err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		conn.Close()
		t.Fatalf("CONNECT 响应失败: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		conn.Close()
		t.Fatalf("CONNECT status=%s", response.Status)
	}
	return conn
}

func socksNode(id, name string, port int) map[string]any {
	return map[string]any{
		"id": id, "name": name, "protocol": "socks",
		"address": "127.0.0.1", "port": port,
	}
}

func hasChainTag(chain []string, tag string) bool {
	for _, item := range chain {
		if item == tag {
			return true
		}
	}
	return false
}

func TestConnectionControlThroughRealKernelAndHotSwitchClose(t *testing.T) {
	targetPort := startEchoServer(t)
	upstreamA := startTestSocksServer(t, targetPort)
	upstreamB := startTestSocksServer(t, targetPort)
	mixedPort := mustFreePort(t)

	input := readDesktopGoldenInput(t, "multi-node-select-second")
	raw := map[string]any{
		"servers": []any{
			socksNode("a", "Node A", upstreamA),
			socksNode("b", "Node B", upstreamB),
		},
		"selectedServerId":             "a",
		"proxyMode":                    "smart",
		"proxyModeType":                "systemProxy",
		"mixedPort":                    mixedPort,
		"bypassLAN":                    false,
		"interruptConnectionsOnSwitch": true,
		"disableLogFile":               true,
		"customRules":                  []any{},
		"appRules":                     []any{},
	}

	kernel := NewEmbeddedKernel()
	orch := orchestrator.New(orchestrator.Options{
		Builder:            desktopIntegrationBuilder(t, input),
		Kernel:             kernel,
		ReassertAttempts:   1,
		ReassertRetryDelay: 0,
	})
	if _, err := orch.Start(context.Background(), raw); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer orch.Stop(context.Background())

	conn := connectThroughMixed(t, mixedPort, fmt.Sprintf("192.0.2.1:%d", targetPort))
	defer conn.Close()
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatalf("代理链路写入失败: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	pong := make([]byte, 4)
	if _, err := io.ReadFull(conn, pong); err != nil || string(pong) != "ping" {
		t.Fatalf("代理链路 echo 失败 pong=%q err=%v", pong, err)
	}
	conn.SetReadDeadline(time.Time{})

	var connections []orchestrator.Connection
	deadline := time.Now().Add(2 * time.Second)
	for {
		var err error
		connections, err = orch.Connections(context.Background())
		if err != nil {
			t.Fatalf("Connections: %v", err)
		}
		if len(connections) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("流量跟踪器没有枚举到活动连接")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !hasChainTag(connections[0].ChainList, "Node A") || !hasChainTag(connections[0].ChainList, "proxy-selector") {
		t.Fatalf("连接链不含旧节点/selector: %+v", connections[0])
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatalf("热切换前代理链路已关闭（写）: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(conn, pong); err != nil || string(pong) != "ping" {
		t.Fatalf("热切换前代理链路已关闭（读） pong=%q err=%v", pong, err)
	}
	conn.SetReadDeadline(time.Time{})
	connections, connErr := orch.Connections(context.Background())
	if connErr != nil {
		t.Fatalf("热切换前 Connections: %v", connErr)
	}
	if len(connections) != 1 || !hasChainTag(connections[0].ChainList, "Node A") {
		t.Fatalf("热切换前活动连接跟踪异常: %+v", connections)
	}

	next, err := cloneGeneratedConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	next["selectedServerId"] = "b"
	outcome, err := orch.ApplyConfig(context.Background(), next)
	if err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	if outcome.Decision != orchestrator.DecisionHotSwitchGlobal {
		t.Fatalf("热切决策异常: %+v", outcome)
	}
	if outcome.ClosedConnections != 1 {
		after, _ := orch.Connections(context.Background())
		t.Fatalf("精准断连数=%d，want 1（outcome=%+v after=%+v）", outcome.ClosedConnections, outcome, after)
	}
	if got := selectorNow(t, kernel, "proxy-selector"); got != "Node B" {
		t.Fatalf("热切后 selector=%q，want Node B", got)
	}

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("旧节点连接在精准断连后仍可读")
	}

	deadline = time.Now().Add(2 * time.Second)
	for {
		connections, err = orch.Connections(context.Background())
		if err != nil {
			t.Fatalf("Connections after close: %v", err)
		}
		if len(connections) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("连接关闭后仍枚举: %+v", connections)
		}
		time.Sleep(20 * time.Millisecond)
	}

	conn2 := connectThroughMixed(t, mixedPort, fmt.Sprintf("192.0.2.1:%d", targetPort))
	defer conn2.Close()
	deadline = time.Now().Add(2 * time.Second)
	for {
		connections, err = orch.Connections(context.Background())
		if err != nil {
			t.Fatalf("Connections before close-all: %v", err)
		}
		if len(connections) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("CloseAll 前活动连接数异常: %+v", connections)
		}
		time.Sleep(20 * time.Millisecond)
	}
	ok, status := orch.CloseConnection(context.Background(), "")
	if !ok || status != 200 {
		t.Fatalf("CloseAll 返回 ok=%v status=%d", ok, status)
	}
	conn2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn2.Read(make([]byte, 1)); err == nil {
		t.Fatal("CloseAll 后连接仍可读")
	}
}

func TestStartGeneratedConsumesGeneratedConfig(t *testing.T) {
	g := readGolden(t, "direct--shadowsocks")
	cfg, err := generate(patchRealityInput(g.Input))
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if err := StartGenerated(cfg); err != nil {
		t.Fatalf("StartGenerated: %v", err)
	}
	if !Running() {
		t.Fatal("StartGenerated 后 Running=false")
	}
	port := MixedPort()
	if port == 0 {
		t.Fatal("StartGenerated 后 MixedPort=0")
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		t.Fatalf("StartGenerated mixed 端口不可连接: %v", err)
	}
	conn.Close()
	if err := Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestEmbeddedKernelUsesBoxTrafficManagerWithAPIService(t *testing.T) {
	input := readDesktopGoldenInput(t, "global-shadowsocks")
	input.CoreVersion = "1.14.0"
	raw := desktopGoldenConfig(t, input)
	kernel := NewEmbeddedKernel()
	orch := orchestrator.New(orchestrator.Options{
		Builder:            desktopIntegrationBuilder(t, input),
		Kernel:             kernel,
		ReassertAttempts:   1,
		ReassertRetryDelay: 0,
	})
	if _, err := orch.Start(context.Background(), raw); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer orch.Stop(context.Background())
	inst := kernel.instance()
	if inst == nil {
		t.Fatal("内核未运行")
	}
	if inst.ownsTracker {
		t.Fatal("API service 场景未复用 box 内建 traffic manager")
	}
	status, err := orch.ApplyConfigForcingRestart(context.Background(), raw)
	if err != nil {
		t.Fatalf("API service 固定端口热替换失败: %v", err)
	}
	if status != "applied" {
		t.Fatalf("ApplyConfigForcingRestart status=%q", status)
	}
	if kernel.instance().ownsTracker {
		t.Fatal("热替换后 API service 场景未复用 box 内建 traffic manager")
	}
	if _, err := orch.Connections(context.Background()); err != nil {
		t.Fatalf("API service 场景连接枚举失败: %v", err)
	}
}

func TestEmbeddedKernelRejectsSelectorMemberLikeLibrary(t *testing.T) {
	input := readDesktopGoldenInput(t, "global-shadowsocks")
	raw := desktopGoldenConfig(t, input)
	kernel := NewEmbeddedKernel()
	orch := orchestrator.New(orchestrator.Options{
		Builder:            desktopIntegrationBuilder(t, input),
		Kernel:             kernel,
		ReassertAttempts:   1,
		ReassertRetryDelay: 0,
	})
	if _, err := orch.Start(context.Background(), raw); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer orch.Stop(context.Background())
	if err := kernel.SelectOutbound(context.Background(), "proxy-selector", "missing-member"); err == nil ||
		!strings.Contains(err.Error(), "missing-member") {
		t.Fatalf("库内 selector 未拒绝缺失成员: %v", err)
	}
}
