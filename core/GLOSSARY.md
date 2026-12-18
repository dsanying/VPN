# shadowvpn-core 术语表（Go 业务内核）

## 模块地图

- `core/`（根）：配置生成（BuildAndroidCoreConfig / desktop 全链）、黄金契约测试。
- `core/config`：配置仓储（revision 乐观并发）、种子/迁移/校验、备份导入导出。
- `core/subscription`：订阅解析（clash/xray/base64 全协议字段保真）。
- `core/business`：客户端业务编排（ClientService 分发 121 个 IPC 通道、
  ServiceRuntime 装配、维护周期、测速/订阅测量）。宿主交互经 `NativeHost` 接口。
- `core/orchestrator`：桌面编排决策（canSkip 热切判定/detour 闭包/级联剔除）。
- `core/runtime`：嵌核宿主（ValidateConfig/Start/Stop 单例）+ EmbeddedKernel
  （orchestrator.Kernel 的 sing-box 库内实现，热替换 <1ms）。
- `core/desktop`：桌面 sing-box 配置生成全链。
- `core/platform`：平台胶水（更新信任链/系统代理/DNS 状态机），OS 执行经接口注入。
- `core/mobile`：gomobile 门面。`App` 是 java/wails 的唯一直调 seam（全 string 进出）；
  `HostBridge` 是原语桥 seam（Android 内核控制面经桥委托 NativeClientPrimitives/VpnService；
  桌面壳在自己的桥里提供进程内 runtime 实现）。

## 事件形状

- java 桥事件：订阅按事件名（statusChanged/networkChanged/coreEvent），
  回调 payload 是 data 本体 JSON（无 event 包装）。
- 业务事件广播：`RuntimeHooks.Emit(channel, data)`，channel 与 TS EventXxx 常量同源。

## 错误形状

- 业务返回统一 APIResponse {success,data,error,code}；跨 gomobile 以 error 返回。

## 测试 seam

- 黄金契约：poc/golden*（TS 侧 jest 提取，Go 语义等价零豁免）。
- mobile 宿主测试：host_test.go（fakeBridge 内存原语桥）。
- 嵌核端到端：runtime/embedded_test.go（真实 sing-box 库 + 编排全链）。
