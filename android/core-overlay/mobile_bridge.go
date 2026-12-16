// Package libbox overlay: Go 业务门面桥（shadowvpn-core/mobile → 绑定面）。
//
// 双 AAR（libbox + 独立 mobile bind）会在同一进程内嵌两个 go runtime——信号
// 处理与调度器冲突必然 crash。本桥把业务门面并入 libbox 单次 gomobile bind：
//   - java 侧经 Libbox.MobileSetBridge 注册原语桥（实现 MobileBridge 接口）；
//   - 业务调用走 Libbox.MobileInvoke(channel, payloadJson) 等 string 进出函数；
//   - 内核控制面在 Go 内进程内直控（core/runtime），不再跨桥。
package libbox

import (
	"encoding/json"
	"fmt"
	"sync"

	"github.com/dsanying/shadowvpn-core/mobile"
)

// MobileBridge：java 侧原语桥。与 core/mobile.HostBridge 同形（string 进出）。
type MobileBridge interface {
	Invoke(method string, request string) (string, error)
	Listen(event string, listener MobileEventListener) int64
}

// MobileEventListener：java 事件回调。
type MobileEventListener interface {
	OnEvent(payload string)
}

// mobileBridgeAdapter：MobileBridge → mobile.HostBridge 适配。
type mobileBridgeAdapter struct{ inner MobileBridge }

func (a mobileBridgeAdapter) Invoke(method, request string) (string, error) {
	return a.inner.Invoke(method, request)
}

func (a mobileBridgeAdapter) Listen(event string, listener mobile.EventListener) int64 {
	return a.inner.Listen(event, callbackAdapter{listener})
}

type callbackAdapter struct{ listener MobileEventListener }

func (c callbackAdapter) OnEvent(payload string) { c.listener.OnEvent(payload) }

var (
	mobileMu     sync.Mutex
	mobileApp    *mobile.App
	mobileBridge MobileBridge
	mobileSvc    *mobile.Service
)

// MobileSetBridge：注册 java 原语桥并装配业务门面。重复调用先关旧实例。
func MobileSetBridge(bridge MobileBridge) error {
	mobileMu.Lock()
	defer mobileMu.Unlock()
	if bridge == nil {
		return fmt.Errorf("bridge is nil")
	}
	mobileBridge = bridge
	svc, err := mobile.New(mobileBridgeAdapter{inner: bridge})
	if err != nil {
		return fmt.Errorf("装配业务门面失败: %w", err)
	}
	mobileSvc = svc
	mobileApp = &mobile.App{S: svc}
	return nil
}

func mobileAppOrError() (*mobile.App, error) {
	mobileMu.Lock()
	defer mobileMu.Unlock()
	if mobileApp == nil {
		return nil, fmt.Errorf("业务门面未就绪: 先调用 MobileSetBridge")
	}
	return mobileApp, nil
}

// MobileInitialize：业务初始化（订阅/核心事件桥 + 首读 + 核心初始化）。
func MobileInitialize() error {
	app, err := mobileAppOrError()
	if err != nil {
		return err
	}
	return app.Initialize()
}

// MobileInvoke：渲染端 IPC 通道分发。返回 APIResponse JSON。
func MobileInvoke(channel string, payload string) (string, error) {
	app, err := mobileAppOrError()
	if err != nil {
		return "", err
	}
	return app.Invoke(channel, payload)
}

// MobileStatus：内核状态 JSON。
func MobileStatus() (string, error) {
	app, err := mobileAppOrError()
	if err != nil {
		return "", err
	}
	return app.Status()
}

// MobileStart：以配置 JSON 启动内核（进程内直控）。
func MobileStart(configJSON string, nodesJSON string) (string, error) {
	app, err := mobileAppOrError()
	if err != nil {
		return "", err
	}
	return app.Start(configJSON, nodesJSON)
}

// MobileStop：停止内核。
func MobileStop() (string, error) {
	app, err := mobileAppOrError()
	if err != nil {
		return "", err
	}
	return app.Stop()
}

// MobileCheckConfig：配置校验。
func MobileCheckConfig(configJSON string) error {
	app, err := mobileAppOrError()
	if err != nil {
		return err
	}
	return app.CheckConfig(configJSON)
}

// MobileReadState：状态文档读取 → {content,found,revision}。
func MobileReadState(name string) (string, error) {
	app, err := mobileAppOrError()
	if err != nil {
		return "", err
	}
	return app.ReadState(name)
}

// MobileWriteState：状态文档写入（revision 乐观并发）→ {revision}。
func MobileWriteState(name string, content string, expectedRevision string) (string, error) {
	app, err := mobileAppOrError()
	if err != nil {
		return "", err
	}
	return app.WriteState(name, content, expectedRevision)
}

// MobileDeleteState：状态文档删除。
func MobileDeleteState(name string) error {
	app, err := mobileAppOrError()
	if err != nil {
		return err
	}
	return app.DeleteState(name)
}

// MobileCapabilities：宿主能力 JSON。
func MobileCapabilities() (string, error) {
	app, err := mobileAppOrError()
	if err != nil {
		return "", err
	}
	return app.Capabilities()
}

// MobileMaintain：后台维护（WorkManager 周期入口）→ {nextAttemptAt}。
func MobileMaintain() (string, error) {
	app, err := mobileAppOrError()
	if err != nil {
		return "", err
	}
	return app.Maintain()
}

// MobileSetStateDirectory：注入内核状态目录（java 启动序列调用）。
func MobileSetStateDirectory(dir string) {
	mobile.SetStateDirectory(dir)
}

// MobileSetInstallSecret：注入安装密钥（留空由 Go 侧首次种子随机生成）。
func MobileSetInstallSecret(secret string) {
	mobile.InstallSecret = secret
}

// MobileEventJSON：把 java 事件 data 本体重新序列化为 string 的辅助（桥实现用）。
func MobileEventJSON(data map[string]any) (string, error) {
	out, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	return string(out), nil
}
