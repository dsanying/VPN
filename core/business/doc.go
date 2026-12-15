// Package business 暗影VPN Android 业务编排层的 Go 移植
// （web/src/mobile/service-runtime.ts + core-controller.ts + src/shared/portable-* 簇）。
//
// 范围：核心控制（PortableCoreController）、订阅同步编排（获取策略/条件更新/
// partial 失败 merge-only 保留原节点/节点 reconciliation）、测量仓储与节点/订阅连通性
// 测量、刷新协调、出口信息、网站解锁检测、日志仓储、实时流、更新检查、诊断导出、
// 后台维护节拍、客户端服务分发与服务装配。
//
// 铁律：
//  1. 订阅 partial 失败必须保留原节点（merge-only 语义）——失败 provider 名下与
//     无归属信息的旧节点一律保守保留，绝不让临时故障穿仓清空节点。
//  2. 未知传输不能静默退化 TCP（解析侧已在 core/subscription 落地；本层指纹含
//     network 维度，同 host:port:cred 不同传输是不同节点）。
//  3. 测速经代理真实请求——PortableNodeProbe.Measure 必须穿过该确切节点发完整
//     TLS 验证 HTTP 请求，独立于当前选中出口；宿主实现此接口，业务层不做假探测。
//
// 宿主交互（NativeBridge 原语：网络/存储/通知/VPN 控制）全部抽象为 Go interface
// 注入（见 host.go，对照 web/src/mobile/native-contract.ts 方法面）。
//
// 配置文档一律以 map[string]any 承载（与 core/config 同模型），保留「键缺失 vs null」
// 语义。TS 的 promise 串行链 → mutex 串行；AbortController → context.Context。
package business
