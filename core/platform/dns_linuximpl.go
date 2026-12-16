package platform

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

func (m *SystemDNSManager) runResolvectl(ctx context.Context, args ...string) (string, error) {
	return m.host.Run(ctx, dnsCommand(ArgvCommand("resolvectl", args...)))
}

func (m *SystemDNSManager) runResolvectlSync(args ...string) (string, error) {
	return m.host.RunSync(dnsCommand(ArgvCommand("resolvectl", args...)))
}

// ensureResolvectl 探的是 resolvectl dns（服务真的可用），不是 --version（只证明二进制在）。
// 只有二进制不存在才永久缓存；D-Bus/服务瞬态失败不缓存，避免会话中途 resolved 起来后永久失能。
func (m *SystemDNSManager) ensureResolvectl(ctx context.Context) bool {
	if m.resolvectlAvailable == -1 {
		return false
	}
	if m.resolvectlAvailable == 1 {
		return true
	}
	_, err := m.runResolvectl(ctx, "dns")
	if err == nil {
		m.resolvectlAvailable = 1
		return true
	}
	message := err.Error()
	missing := regexp.MustCompile(`(?i)spawn\s+\S*resolvectl.*enoent|command not found`).MatchString(message)
	if missing {
		m.resolvectlAvailable = -1
		m.log("info", "本机无 resolvectl（非 systemd-resolved 发行版），不接管系统 DNS（TUN DNS 仍由 sing-box auto_route 劫持）")
	} else if !m.probeWarned {
		m.probeWarned = true
		firstLine := strings.Split(message, "\n")[0]
		m.log("info", fmt.Sprintf("systemd-resolved 不可用（%s），本次不接管系统 DNS", firstLine))
	}
	return false
}

func (m *SystemDNSManager) currentTunInterface(address string) string {
	if address == "" {
		address = m.tunInet4Address
	}
	if m.host == nil {
		return ""
	}
	return PickTunInterfaceByAddress(m.host.NetworkInterfaces(), address)
}

func (m *SystemDNSManager) resolveTunInterface(ctx context.Context) string {
	rounds := m.WaitRounds
	if rounds <= 0 {
		rounds = 20
	}
	interval := m.WaitInterval
	if interval <= 0 {
		interval = 150 * time.Millisecond
	}
	for i := range rounds {
		if name := m.currentTunInterface(""); name != "" {
			return name
		}
		if i < rounds-1 {
			if err := hostSleep(ctx, m.host, interval); err != nil {
				return ""
			}
		}
	}
	return ""
}

// probeWritable：在写 marker 前证明服务在且有写授权。对新建自家 TUN revert 语义无害；
// polkit 拒绝时 set/revert 会一起拒绝，绝不能先留 stuck marker。
func (m *SystemDNSManager) probeWritable(ctx context.Context, iface string) bool {
	_, err := m.runResolvectl(ctx, ResolvectlRevertArgs(iface)...)
	if err == nil {
		return true
	}
	firstLine := strings.Split(err.Error(), "\n")[0]
	m.log("info", fmt.Sprintf("无权修改 systemd-resolved 链路配置（%s），本次不接管系统 DNS", firstLine))
	return false
}

func (m *SystemDNSManager) listLinuxTargets(ctx context.Context) ([]string, error) {
	_ = ctx
	if name := m.currentTunInterface(""); name != "" {
		return []string{name}, nil
	}
	return []string{}, nil
}

func (m *SystemDNSManager) applyLinuxDNS(ctx context.Context, target string, ips []string) error {
	var err error
	if len(ips) == 0 {
		_, err = m.runResolvectl(ctx, ResolvectlRevertArgs(target)...)
	} else if len(ips) == 1 && ips[0] == m.controlledIP {
		if _, err = m.runResolvectl(ctx, ResolvectlDNSArgs(target, ips)...); err == nil {
			_, err = m.runResolvectl(ctx, ResolvectlDomainArgs(target)...)
		}
	} else {
		if _, err = m.runResolvectl(ctx, ResolvectlRevertArgs(target)...); err == nil {
			_, err = m.runResolvectl(ctx, ResolvectlDNSArgs(target, ips)...)
		}
	}
	if err == nil {
		return nil
	}
	message := err.Error()
	if regexp.MustCompile(`(?i)interactive authentication required|not authorized|access denied`).MatchString(message) {
		return fmt.Errorf("permission denied: %s", message)
	}
	if regexp.MustCompile(`(?i)failed to connect to bus|unit .* not found|is masked|no such unit`).MatchString(message) {
		return fmt.Errorf("permission denied (service unavailable): %s", message)
	}
	return err
}

func (m *SystemDNSManager) applyLinuxDNSSync(target string, ips []string) error {
	if len(ips) == 0 {
		_, err := m.runResolvectlSync(ResolvectlRevertArgs(target)...)
		return err
	}
	if _, err := m.runResolvectlSync(ResolvectlRevertArgs(target)...); err != nil {
		return err
	}
	_, err := m.runResolvectlSync(ResolvectlDNSArgs(target, ips)...)
	return err
}

func (m *SystemDNSManager) readLinuxEffectiveResolvers(ctx context.Context) []string {
	if !m.ensureResolvectl(ctx) {
		return []string{}
	}
	stdout, err := m.runResolvectl(ctx, "dns")
	if err != nil {
		return []string{}
	}
	out := []string{}
	for _, link := range ParseResolvectlLinks(stdout) {
		if link.Name == m.tunInterface {
			continue
		}
		out = append(out, link.Values...)
	}
	return out
}

func (m *SystemDNSManager) setLinuxDNS(ctx context.Context, opts SetDNSOptions) error {
	if !m.controlledGuard() {
		return nil
	}
	m.tunInet4Address = opts.TunInet4Address
	if m.tunInet4Address == "" {
		m.log("warn", "未取得 TUN 地址，跳过 Linux 系统 DNS 接管（不按接口名猜，避免误改他人链路）")
		return nil
	}
	if !m.ensureResolvectl(ctx) {
		return nil
	}
	m.tunInterface = m.resolveTunInterface(ctx)
	if m.tunInterface == "" {
		m.log("warn", fmt.Sprintf("未找到地址为 %s 的 TUN 接口，跳过系统 DNS 接管", m.tunInet4Address))
		return nil
	}
	if !m.probeWritable(ctx, m.tunInterface) {
		m.tunInterface = ""
		return nil
	}
	m.log("info", fmt.Sprintf("Linux 系统 DNS 接管目标链路：%s", m.tunInterface))
	m.setDNSBase(ctx)
	return nil
}

// isOurLinuxTakeover：地址在崩溃后不再等价于属主；revert 前必须读到链路上确有受控 IP。
func (m *SystemDNSManager) isOurLinuxTakeover(ctx context.Context, iface string) bool {
	ips, err := m.readDNS(ctx, iface)
	if err != nil {
		return false
	}
	return stringSliceContains(ips, m.controlledIP)
}

func (m *SystemDNSManager) restoreLinuxDNS(ctx context.Context) error {
	marker := m.readMarker()
	address := m.tunInet4Address
	if marker != nil && marker.TunInet4Address != "" {
		address = marker.TunInet4Address
	}
	iface := ""
	if address != "" {
		iface = m.currentTunInterface(address)
	}
	if iface == "" || !m.isOurLinuxTakeover(ctx, iface) {
		// 接口已消失/地址对不上/链路不是我们的：我们的配置随接口消失或根本不该动，
		// 只清 marker，绝不按名字 revert 别人的 tun0。
		m.clearMarker()
		m.tunInterface = ""
		m.tunInet4Address = ""
		return nil
	}
	if _, err := m.runResolvectl(ctx, ResolvectlRevertArgs(iface)...); err != nil {
		m.log("warn", fmt.Sprintf("还原链路 %q 的 DNS 失败，保留 marker 交下次启动重试: %v", iface, err))
		return nil
	}
	m.originalDNS = nil
	m.originalOrder = nil
	m.clearMarker()
	m.tunInterface = ""
	m.tunInet4Address = ""
	m.log("info", "系统 DNS 已还原")
	return nil
}

func (m *SystemDNSManager) restoreLinuxDNSSync() {
	marker := m.readMarker()
	address := m.tunInet4Address
	if marker != nil && marker.TunInet4Address != "" {
		address = marker.TunInet4Address
	}
	iface := ""
	if address != "" {
		iface = m.currentTunInterface(address)
	}
	if iface == "" {
		m.clearMarker()
		return
	}
	ours := false
	if stdout, err := m.runResolvectlSync("dns", iface); err == nil {
		ours = stringSliceContains(ResolvectlLinkValues(stdout, iface), m.controlledIP)
	}
	if !ours {
		m.clearMarker()
		return
	}
	if _, err := m.runResolvectlSync(ResolvectlRevertArgs(iface)...); err == nil {
		m.clearMarker()
	}
}
