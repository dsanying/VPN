// Package runtime 是 sing-box 内核的进程内宿主层：未来 android 壳经 gomobile 绑定的核心 API。
//
// 构建约束（gomobile 复用同一 tag 集，poc/gocore 实证必需）：
//
//	go build -tags "with_gvisor,with_quic,with_wireguard,with_utls,with_naive_outbound,with_clash_api,with_usbip,badlinkname,tfogo_checklinkname0" -ldflags=-checklinkname=0
//
// 测试同此。缺 with_utls 等 tag 时 uTLS/naive 出站不入注册表，真实节点配置无法实例化。
//
// 能力边界（与 poc/android-core-boot-gate 同一）：生成的 tun 入站在本层替换为 127.0.0.1 上的
// mixed 入站（测试机与校验期均无 TUN 授权）；未来 android 真机注入真实 tun 是壳层职责。
package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"

	"github.com/dsanying/shadowvpn-core"
	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	commonjson "github.com/sagernet/sing/common/json"
)

// Host 是生成配置所需的宿主事实。app 在首次 Start/ValidateConfig 前设置；
// 零值时 StateDirectory 取 android 常规形态（不进任何非 tailscale 输出）。
var Host = core.AndroidCoreHost{StateDirectory: "/data/data/com.shadowvpn/files/state"}

var (
	mu        sync.Mutex
	current   *box.Box
	mixedPort int
)

// ValidateConfig 生成 sing-box 配置并以进程内实例化（box.New + Start + Close）做完整校验。
// 正确输入返回 nil；「dns-direct detour=direct 空 direct 出站」类事故形态在此同步暴露，永不上机。
func ValidateConfig(userConfigJSON []byte) error {
	cfg, err := generate(userConfigJSON)
	if err != nil {
		return err
	}
	return validateGenerated(cfg)
}

// Start 启动单实例内核。重复 Start 先建成新实例再接替旧实例（热替换语义，成本毫秒级）。
// 启动失败清理现场，无残留监听。
func Start(userConfigJSON []byte) error {
	cfg, err := generate(userConfigJSON)
	if err != nil {
		return err
	}
	return startGenerated(cfg)
}

// StartGenerated 消费已生成的 sing-box 配置并启动单实例内核。
// 与 Start 走同一 android 边界：tun 替换为 mixed，监听端口替换为随机空闲端口。
func StartGenerated(config map[string]any) error {
	cfg, err := cloneGeneratedConfig(config)
	if err != nil {
		return err
	}
	return startGenerated(cfg)
}

func startGenerated(cfg map[string]any) error {
	port, err := preparePorts(cfg)
	if err != nil {
		return err
	}
	inst, err := instantiate(cfg)
	if err != nil {
		return err
	}
	if err := inst.Start(); err != nil {
		inst.Close()
		return fmt.Errorf("内核启动失败: %w", err)
	}
	mu.Lock()
	prev := current
	current = inst
	mixedPort = port
	mu.Unlock()
	if prev != nil {
		closeIgnoringListenerNoise(prev.Close())
	}
	return nil
}

// Stop 停止当前实例；无实例时为 no-op。
func Stop() error {
	mu.Lock()
	inst := current
	current = nil
	mixedPort = 0
	mu.Unlock()
	if inst != nil {
		return closeIgnoringListenerNoise(inst.Close())
	}
	return nil
}

// closeIgnoringListenerNoise：1.14.3 上游在存在已处理入站连接后关闭内核时，
// listener 重复关闭报 "use of closed network connection"（关闭路径与连接处理
// 路径竞争，功能无损）。剥出该类错误，其余错误照常传播。
func closeIgnoringListenerNoise(err error) error {
	if err != nil && strings.Contains(err.Error(), "use of closed network connection") {
		return nil
	}
	return err
}

// Running 报告内核实例是否在运行。
func Running() bool {
	mu.Lock()
	defer mu.Unlock()
	return current != nil
}

// MixedPort 返回 tun 替换入站（数据面入口）的端口；未运行时为 0。
func MixedPort() int {
	mu.Lock()
	defer mu.Unlock()
	return mixedPort
}

// generate 用户配置 JSON → sing-box 配置对象（未做端口替换）。
func generate(userConfigJSON []byte) (map[string]any, error) {
	var uc core.UserConfig
	if err := json.Unmarshal(userConfigJSON, &uc); err != nil {
		return nil, fmt.Errorf("用户配置解析失败: %w", err)
	}
	cfg, err := core.BuildAndroidCoreConfig(&uc, Host)
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

func cloneGeneratedConfig(config map[string]any) (map[string]any, error) {
	if config == nil {
		return nil, fmt.Errorf("生成的 sing-box 配置不能为空")
	}
	data, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("生成的 sing-box 配置序列化失败: %w", err)
	}
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("生成的 sing-box 配置解析失败: %w", err)
	}
	return out, nil
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// preparePorts 就地改写 cfg 的监听端口：tun 入站换 mixed（返回其端口），
// 其余 mixed 入站与 api service 换随机空闲端口（避免实例并存/连发冲突）。
func preparePorts(cfg map[string]any) (int, error) {
	mixedPort := 0
	if inbounds, ok := cfg["inbounds"].([]any); ok {
		for i, in := range inbounds {
			m, ok := in.(map[string]any)
			if !ok {
				continue
			}
			switch m["type"] {
			case "tun":
				p, err := freePort()
				if err != nil {
					return 0, err
				}
				inbounds[i] = map[string]any{"type": "mixed", "tag": m["tag"], "listen": "127.0.0.1", "listen_port": p}
				mixedPort = p
			case "mixed":
				p, err := freePort()
				if err != nil {
					return 0, err
				}
				m["listen"] = "127.0.0.1"
				m["listen_port"] = p
			}
		}
	}
	if services, ok := cfg["services"].([]any); ok {
		for _, sv := range services {
			if m, ok := sv.(map[string]any); ok && m["type"] == "api" {
				p, err := freePort()
				if err != nil {
					return 0, err
				}
				m["listen_port"] = p
			}
		}
	}
	return mixedPort, nil
}

// instantiate 解析并构造内核实例（未启动）。必须用 commonjson 扩展解析——
// encoding/json 会得到不同的验证行为（poc 实证坑）。
func instantiate(cfg map[string]any) (*box.Box, error) {
	inst, _, err := instantiateWithContext(context.Background(), cfg)
	return inst, err
}

// instantiateWithContext 在调用方准备的 service registry context 上构造实例。
// box.New 会继续向同一 registry 注册 manager；调用方因而能在库内取回管理面。
func instantiateWithContext(base context.Context, cfg map[string]any) (*box.Box, context.Context, error) {
	if base == nil {
		base = context.Background()
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return nil, nil, err
	}
	ctx := include.Context(base)
	opts, err := commonjson.UnmarshalExtendedContext[option.Options](ctx, data)
	if err != nil {
		return nil, nil, fmt.Errorf("sing-box 配置解析失败: %w", err)
	}
	inst, err := box.New(box.Options{Context: ctx, Options: opts})
	if err != nil {
		return nil, nil, err
	}
	return inst, ctx, nil
}

// validateGenerated 对生成的 sing-box 配置做完整进程内校验：端口替换后实例化并启动。
func validateGenerated(cfg map[string]any) error {
	if _, err := preparePorts(cfg); err != nil {
		return err
	}
	inst, err := instantiate(cfg)
	if err != nil {
		return err
	}
	if err := inst.Start(); err != nil {
		closeIgnoringListenerNoise(inst.Close())
		return err
	}
	return closeIgnoringListenerNoise(inst.Close())
}
