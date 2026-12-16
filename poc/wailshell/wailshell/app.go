package main

import (
	"sync"

	"context"
	"encoding/json"
	"fmt"
	"github.com/dsanying/shadowvpn-core/mobile"
	"github.com/dsanying/shadowvpn-core/runtime"
	"github.com/wailsapp/wails/v2/pkg/logger"
	wails "github.com/wailsapp/wails/v2/pkg/runtime"
	"os"
	"path/filepath"
)

// appLog：壳级日志器（wails 标准输出）。
var appLog = logger.NewDefaultLogger()

// App：wails 桌面壳。渲染端 IPC 形状保持 `ipcRenderer.invoke(channel, payload)`
// 语义——经 bridge 对象暴露（preload 缺口由 wails DOM 注入补齐），通道名与
// IPC_CHANNELS 一一对应，渲染端零改动。
type App struct {
	ctx     context.Context
	service *mobile.Service
	emu     sync.Mutex
}

// Bridge：渲染端可调用的 ipcRenderer 等价物。
type Bridge struct {
	app *App
}

// Invoke：单通道分发。渲染端 `window.go.bridge.App.Invoke(channel, payloadJson)`。
// 载荷与返回值都是字符串 JSON，与移动门面同构。
func (b *Bridge) Invoke(channel string, payload string) (string, error) {
	return b.app.handle(channel, payload)
}

// On：事件订阅（event:* 通道反向推送经 wails EventsEmit）。
func (b *Bridge) On(channel string) error {
	// 渲染端事件订阅由 wails Events 系统承担；此方法仅为形状兼容。
	return nil
}

func NewApp() *App { return &App{} }

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	stateDir, err := os.UserConfigDir()
	if err != nil {
		appLog.Error("状态目录解析失败: " + err.Error())
		return
	}
	stateDir = filepath.Join(stateDir, "ShadowVPN")
	_ = os.MkdirAll(stateDir, 0o700)
	mobile.SetStateDirectory(filepath.Join(stateDir, "core"))
	// 密钥语义对齐 TS：留空由 Go 侧首次种子随机生成并随 config 固化。

	service, err := mobile.NewWithEmit(&desktopBridge{app: a}, func(channel string, data any) {
		out, err := json.Marshal(data)
		if err != nil {
			return
		}
		wails.EventsEmit(a.ctx, channel, string(out))
	})
	if err != nil {
		appLog.Error("业务装配失败: " + err.Error())
		return
	}
	a.service = service
	if err := service.Runtime().Service.Initialize(ctx); err != nil {
		appLog.Error("业务初始化失败: " + err.Error())
	}
}

// desktopBridge：桌面端原语桥。复用 mobile 门面的 NativeHost 面，
// 桌面差异（系统代理/自启/托盘）后续经 platform 包补齐。
type desktopBridge struct {
	app *App
}

func (d *desktopBridge) Invoke(method string, request string) (string, error) {
	// 桌面平台差异面：状态目录已在 Go 侧；其余原语逐个接 platform 包。
	// 当前仅支持无宿主原语的调用面（状态存取走 Go 内存仓储由 mobile 内部处理）。
	return "null", fmt.Errorf("桌面原语桥未实现: %s", method)
}

func (d *desktopBridge) Listen(event string, listener mobile.EventListener) int64 {
	// java 事件监听在桌面没有对应宿主面：桌面事件经 RuntimeHooks.Emit → wails EventsEmit
	// 直接推送（见 startup 里的 emit 桥），此处仅登记成功。
	return 0
}

// handle：IPC 通道分发（渲染端 invoke 入口）。全部通道统一走
// ClientService.Invoke——渲染端 121 个 IPC 通道与业务层通道名同源，
// 壳层不做逐通道复制，未识别通道由业务层显式报错。
func (a *App) handle(channel string, payload string) (string, error) {
	if a.service == nil {
		return "", fmt.Errorf("业务未就绪")
	}
	var args any
	if payload != "" && payload != "null" {
		if err := json.Unmarshal([]byte(payload), &args); err != nil {
			return "", fmt.Errorf("载荷不是合法 JSON: %w", err)
		}
	}
	response := a.service.Runtime().Service.Invoke(a.ctx, channel, args)
	out, err := json.Marshal(response)
	if err != nil {
		return "", err
	}
	if !response.Success && response.Error != "" {
		return string(out), fmt.Errorf("%s", response.Error)
	}
	return string(out), nil
}

func respond(value any, err error) (string, error) {
	if err != nil {
		return "", err
	}
	out, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// ValidateConfig 保留 PoC 入口：独立验证内核连通（不依赖业务装配）。
func (a *App) ValidateConfig(userConfigJSON string) string {
	runtime.Host.StateDirectory = os.TempDir()
	if err := runtime.ValidateConfig([]byte(userConfigJSON)); err != nil {
		return "invalid: " + err.Error()
	}
	return "valid"
}
