package platform

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const dnsCommandTimeout = 8 * time.Second

type SetDNSOptions struct {
	TunInet4Address string
}

// SystemDNSManager 是系统 DNS 接管状态机。macOS 真正接管常驻网络服务；Windows
// 按桌面版现行为只读/no-op；Linux 只接管按地址核验属于自己的 TUN 链路。
type SystemDNSManager struct {
	platform string
	host     Host
	markers  DNSMarkerStore

	controlledIP  string
	originalDNS   map[string][]string
	originalOrder []string

	tunInterface        string
	tunInet4Address     string
	resolvectlAvailable int // 0 未探测，1 可用，-1 二进制不存在（仅 ENOENT 永久缓存）
	probeWarned         bool
	WaitRounds          int
	WaitInterval        time.Duration
}

func NewSystemDNSManager(platform string, host Host, markers DNSMarkerStore) *SystemDNSManager {
	if platform != "darwin" && platform != "win32" {
		platform = "linux" // TS createSystemDnsManager 对非 darwin/win32 一律走 Linux 实现
	}
	return &SystemDNSManager{
		platform:     platform,
		host:         host,
		markers:      markers,
		controlledIP: ControlledTunDNSIP,
		WaitRounds:   20,
		WaitInterval: 150 * time.Millisecond,
	}
}

func (m *SystemDNSManager) log(level, message string) { hostLog(m.host, level, message) }

func (m *SystemDNSManager) readMarker() *SystemDNSMarker {
	if m.markers == nil {
		return nil
	}
	marker, err := m.markers.Load()
	if err != nil {
		return nil
	}
	return marker
}

func (m *SystemDNSManager) writeMarker(original map[string][]string, order []string) {
	if m.markers == nil {
		return
	}
	marker := &SystemDNSMarker{
		ControlledIP:  m.controlledIP,
		Original:      copyStringSlicesMap(original),
		OriginalOrder: append([]string(nil), order...),
		At:            time.Now().UnixMilli(),
	}
	if m.platform == "linux" && m.tunInet4Address != "" {
		marker.TunInet4Address = m.tunInet4Address
	}
	if err := m.markers.Save(marker); err != nil {
		m.log("warn", fmt.Sprintf("写入系统 DNS marker 失败: %v", err))
	}
}

func (m *SystemDNSManager) clearMarker() {
	if m.markers == nil {
		return
	}
	if err := m.markers.Clear(); err != nil {
		m.log("warn", fmt.Sprintf("删除系统 DNS marker 失败: %v", err))
	}
}

func (m *SystemDNSManager) HasMarker() bool { return m.readMarker() != nil }

func copyStringSlicesMap(in map[string][]string) map[string][]string {
	out := map[string][]string{}
	for key, values := range in {
		out[key] = append([]string{}, values...)
	}
	return out
}

func dnsPermissionLike(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "permission") || strings.Contains(message, "not authorized")
}

func retryDNSOperation(ctx context.Context, host Host, fn func() error, onRetry func(error, int)) error {
	var last error
	for attempt := 0; attempt <= 2; attempt++ {
		if err := fn(); err != nil {
			last = err
			if attempt >= 2 || dnsPermissionLike(err) {
				return err
			}
			if onRetry != nil {
				onRetry(err, attempt+1)
			}
			if err := hostSleep(ctx, host, 500*time.Millisecond<<attempt); err != nil {
				return err
			}
			continue
		}
		return nil
	}
	return last
}

// SetDNS：TUN 启动接管系统 DNS。best-effort：失败仅告警并尽力回滚，绝不阻断 TUN 启动。
func (m *SystemDNSManager) SetDNS(ctx context.Context, opts SetDNSOptions) error {
	if m.platform == "win32" {
		m.log("info", "Windows 不接管系统 DNS（sing-box TUN strict_route/WFP 已在路由层劫持 :53；netsh set 需管理员、GUI 非提权必失败）")
		return nil
	}
	if m.platform == "linux" {
		return m.setLinuxDNS(ctx, opts)
	}
	m.setDNSBase(ctx)
	return nil
}

func (m *SystemDNSManager) controlledGuard() bool {
	if IsControlledDNSIPValid(m.controlledIP) {
		return true
	}
	m.log("error", fmt.Sprintf("受控 DNS IP %s 在 bootstrap-direct 列表，拒绝接管（会逃逸 hijack）", m.controlledIP))
	return false
}

func (m *SystemDNSManager) setDNSBase(ctx context.Context) {
	if !m.controlledGuard() {
		return
	}
	m.log("info", "正在接管系统 DNS（TUN 模式）")
	targets, err := m.listTargets(ctx)
	if err != nil {
		m.log("warn", fmt.Sprintf("获取网络服务列表失败，跳过 DNS 接管: %v", err))
		return
	}
	if len(targets) == 0 {
		m.log("warn", "无可接管的网络服务，跳过 DNS 接管")
		return
	}
	current := map[string][]string{}
	for _, target := range targets {
		ips, err := m.readDNS(ctx, target)
		if err != nil {
			ips = []string{}
		}
		current[target] = ips
	}
	var existingOriginal map[string][]string
	if existing := m.readMarker(); existing != nil {
		existingOriginal = existing.Original
	}
	original := ComputeOriginalToSave(current, m.controlledIP, existingOriginal)
	m.originalDNS = original
	m.originalOrder = append([]string(nil), targets...)
	m.writeMarker(original, targets)

	err = retryDNSOperation(ctx, m.host, func() error {
		for _, target := range targets {
			if err := m.applyDNS(ctx, target, []string{m.controlledIP}); err != nil {
				return err
			}
		}
		return nil
	}, func(err error, attempt int) {
		m.log("warn", fmt.Sprintf("设置系统 DNS 失败，正在进行第 %d 次重试: %v", attempt, err))
	})
	if err == nil {
		m.log("info", fmt.Sprintf("系统 DNS 已接管为 %s", m.controlledIP))
		return
	}
	m.log("error", fmt.Sprintf("接管系统 DNS 失败: %v", err))
	if rollbackErr := m.RestoreDNS(ctx); rollbackErr != nil {
		m.log("error", fmt.Sprintf("失败兜底还原系统 DNS 失败: %v", rollbackErr))
		m.clearMarker()
	}
}

// ReconcileDNS 热插重灌：仅 marker 在才动手；已受控跳过；单服务失败不阻断其余，绝不抛。
func (m *SystemDNSManager) ReconcileDNS(ctx context.Context) error {
	if !IsControlledDNSIPValid(m.controlledIP) {
		return nil
	}
	marker := m.readMarker()
	if marker == nil {
		return nil
	}
	targets, err := m.listTargets(ctx)
	if err != nil || len(targets) == 0 {
		return nil
	}
	current := map[string][]string{}
	for _, target := range targets {
		ips, err := m.readDNS(ctx, target)
		if err != nil {
			ips = []string{}
		}
		current[target] = ips
	}
	computed := ComputeOriginalToSave(current, m.controlledIP, marker.Original)
	merged := copyStringSlicesMap(marker.Original)
	for key, value := range computed {
		merged[key] = value
	}
	isControlled := func(ips []string) bool {
		return len(ips) == 1 && ips[0] == m.controlledIP
	}
	toApply := []string{}
	for _, target := range targets {
		if !isControlled(current[target]) {
			toApply = append(toApply, target)
		}
	}
	if len(toApply) == 0 {
		return nil
	}
	order := orderedOriginalKeys(marker.Original, marker.OriginalOrder)
	for _, target := range targets {
		if !stringSliceContains(order, target) {
			order = append(order, target)
		}
	}
	m.originalDNS = merged
	m.originalOrder = append([]string(nil), order...)
	m.writeMarker(merged, order)
	for _, target := range toApply {
		if err := m.applyDNS(ctx, target, []string{m.controlledIP}); err != nil {
			m.log("warn", fmt.Sprintf("重灌服务 %q DNS 失败: %v", target, err))
		}
	}
	m.log("info", fmt.Sprintf("DNS 重灌：%d 个未受控服务接管为 %s", len(toApply), m.controlledIP))
	return nil
}

// RestoreDNS：按 marker.original 键全量还原；全部成功才清 marker。
func (m *SystemDNSManager) RestoreDNS(ctx context.Context) error {
	if m.platform == "win32" {
		m.clearMarker()
		return nil
	}
	if m.platform == "linux" {
		return m.restoreLinuxDNS(ctx)
	}
	m.restoreDNSBase(ctx)
	return nil
}

func (m *SystemDNSManager) restoreDNSBase(ctx context.Context) {
	marker := m.readMarker()
	original := m.originalDNS
	order := append([]string(nil), m.originalOrder...)
	if original == nil && marker != nil {
		original = marker.Original
		order = orderedOriginalKeys(marker.Original, marker.OriginalOrder)
	}
	if original == nil {
		m.clearMarker()
		return
	}
	m.log("info", "正在还原系统 DNS")
	allOK := true
	for _, target := range orderedOriginalKeys(original, order) {
		if err := m.applyDNS(ctx, target, original[target]); err != nil {
			allOK = false
			m.log("warn", fmt.Sprintf("还原网络服务 %q 的 DNS 失败: %v", target, err))
		}
	}
	if allOK {
		m.originalDNS = nil
		m.originalOrder = nil
		m.clearMarker()
		m.log("info", "系统 DNS 已还原")
	} else {
		m.log("warn", "部分网络服务 DNS 还原失败，保留 marker 交下次启动重试")
	}
}

// RestoreDNSSync：退出/关机紧急路径；读 marker 跨会话还原，全部成功才清 marker。
func (m *SystemDNSManager) RestoreDNSSync() {
	if m.platform == "win32" {
		m.clearMarker()
		return
	}
	if m.platform == "linux" {
		m.restoreLinuxDNSSync()
		return
	}
	marker := m.readMarker()
	original := map[string][]string(nil)
	order := []string{}
	if marker != nil {
		original = marker.Original
		order = orderedOriginalKeys(marker.Original, marker.OriginalOrder)
	} else if m.originalDNS != nil {
		original = m.originalDNS
		order = append([]string(nil), m.originalOrder...)
	}
	if original == nil {
		return
	}
	allOK := true
	for _, target := range orderedOriginalKeys(original, order) {
		if err := m.applyDNSSync(target, original[target]); err != nil {
			allOK = false
		}
	}
	if allOK {
		m.clearMarker()
	}
}

// GetLanResolverForDNS：新鲜生效解析器优先，免劫持活体探测其次，marker 原始值殿后。
func (m *SystemDNSManager) GetLanResolverForDNS(ctx context.Context) string {
	if m.platform == "linux" {
		return PickLanResolverIP(m.readEffectiveResolvers(ctx), m.controlledIP)
	}
	fresh := m.readEffectiveResolvers(ctx)
	live := m.ReadLanResolversLive(ctx)
	fromMarker := []string{}
	if marker := m.readMarker(); marker != nil {
		for _, key := range orderedOriginalKeys(marker.Original, marker.OriginalOrder) {
			fromMarker = append(fromMarker, marker.Original[key]...)
		}
	}
	candidates := append([]string(nil), fresh...)
	for _, ip := range append(live, fromMarker...) {
		if !stringSliceContains(candidates, ip) {
			candidates = append(candidates, ip)
		}
	}
	return PickLanResolverIP(candidates, m.controlledIP)
}

// ReadLanResolversLive：默认与生效解析器相同；macOS 覆写为 DHCP lease 直读以免劫持。
func (m *SystemDNSManager) ReadLanResolversLive(ctx context.Context) []string {
	if m.platform == "darwin" {
		return m.readMacLanResolversLive(ctx)
	}
	return m.readEffectiveResolvers(ctx)
}
