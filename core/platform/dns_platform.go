package platform

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

func dnsCommand(cmd Command) Command { return cmd.WithTimeout(dnsCommandTimeout) }

func (m *SystemDNSManager) listTargets(ctx context.Context) ([]string, error) {
	switch m.platform {
	case "darwin":
		return m.listMacTargets(ctx)
	case "win32":
		return m.listWindowsTargets(ctx)
	default:
		return m.listLinuxTargets(ctx)
	}
}

func (m *SystemDNSManager) readDNS(ctx context.Context, target string) ([]string, error) {
	switch m.platform {
	case "darwin":
		stdout, err := m.host.Run(ctx, dnsCommand(ArgvCommand("networksetup", "-getdnsservers", target)))
		if err != nil {
			return nil, err
		}
		return ParseMacGetDNSServers(stdout), nil
	case "win32":
		stdout, err := m.host.Run(ctx, dnsCommand(ShellCommand(fmt.Sprintf(`"%s" interface ipv4 show dnsservers name="%s"`, `C:\Windows\System32\netsh.exe`, target))))
		if err != nil {
			return nil, err
		}
		return ParseWinShowDNSServers(stdout), nil
	default:
		stdout, err := m.host.Run(ctx, dnsCommand(ArgvCommand("resolvectl", "dns", target)))
		if err != nil {
			return nil, err
		}
		return ResolvectlLinkValues(stdout, target), nil
	}
}

func (m *SystemDNSManager) applyDNS(ctx context.Context, target string, ips []string) error {
	switch m.platform {
	case "darwin":
		_, err := m.host.Run(ctx, dnsCommand(ArgvCommand("networksetup", MacSetDNSArgs(target, ips)...)))
		return err
	case "win32":
		for _, command := range WinSetDNSCommands(`C:\Windows\System32\netsh.exe`, target, ips) {
			if _, err := m.host.Run(ctx, dnsCommand(ShellCommand(command))); err != nil {
				return err
			}
		}
		return nil
	default:
		return m.applyLinuxDNS(ctx, target, ips)
	}
}

func (m *SystemDNSManager) applyDNSSync(target string, ips []string) error {
	switch m.platform {
	case "darwin":
		_, err := m.host.RunSync(dnsCommand(ArgvCommand("networksetup", MacSetDNSArgs(target, ips)...)))
		return err
	case "win32":
		for _, command := range WinSetDNSCommands(`C:\Windows\System32\netsh.exe`, target, ips) {
			if _, err := m.host.RunSync(dnsCommand(ShellCommand(command))); err != nil {
				return err
			}
		}
		return nil
	default:
		return m.applyLinuxDNSSync(target, ips)
	}
}

func (m *SystemDNSManager) readEffectiveResolvers(ctx context.Context) []string {
	switch m.platform {
	case "darwin":
		stdout, err := m.host.Run(ctx, dnsCommand(ShellCommand("scutil --dns")))
		if err != nil {
			return []string{}
		}
		return ParseScutilNameservers(stdout)
	case "win32":
		return m.readWindowsEffectiveResolvers(ctx)
	default:
		return m.readLinuxEffectiveResolvers(ctx)
	}
}

// ---- macOS ----

func (m *SystemDNSManager) listMacTargets(ctx context.Context) ([]string, error) {
	stdout, err := m.host.Run(ctx, dnsCommand(ShellCommand("networksetup -listallnetworkservices")))
	if err != nil {
		return nil, err
	}
	lines := strings.Split(stdout, "\n")
	services := []string{}
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "*") && !strings.Contains(trimmed, "Bluetooth") {
			services = append(services, trimmed)
		}
	}
	portsOut, portsErr := m.host.Run(ctx, dnsCommand(ShellCommand("networksetup -listallhardwareports")))
	ifconfigOut, ifconfigErr := m.host.Run(ctx, dnsCommand(ShellCommand("ifconfig -a")))
	if portsErr != nil || ifconfigErr != nil {
		err := portsErr
		if err == nil {
			err = ifconfigErr
		}
		m.log("warn", fmt.Sprintf("探测活跃网络服务失败，跳过本次 DNS 接管目标选择: %v", err))
		return []string{}, nil
	}
	return FilterMacActiveTargets(services, ParseMacHardwarePortDevices(portsOut), ParseMacActiveDevices(ifconfigOut)), nil
}

var macVirtualInterfaceRe = regexp.MustCompile(`^(utun|tun|tap|bridge|lo\d|awdl|ap\d|llw|anpi|vmenet|vmnet|pktap|gif|stf|fa\d|fw\d)`)
var macDefaultRouteRe = regexp.MustCompile(`^default\s+\S+\s+\S+\s+(\S+)`)

func (m *SystemDNSManager) defaultRouteInterfaces(ctx context.Context) []string {
	if stdout, err := m.host.Run(ctx, dnsCommand(ShellCommand("netstat -rn -f inet"))); err == nil {
		found := []string{}
		for _, line := range strings.Split(stdout, "\n") {
			match := macDefaultRouteRe.FindStringSubmatch(strings.TrimSpace(line))
			if match == nil {
				continue
			}
			iface := match[1]
			if macVirtualInterfaceRe.MatchString(iface) || stringSliceContains(found, iface) {
				continue
			}
			found = append(found, iface)
		}
		if len(found) > 0 {
			return found
		}
	}
	if stdout, err := m.host.Run(ctx, dnsCommand(ShellCommand("route -n get default"))); err == nil {
		if match := regexp.MustCompile(`(?m)^interface:\s+(\S+)`).FindStringSubmatch(stdout); match != nil {
			return []string{match[1]}
		}
	}
	return []string{}
}

var ipv4ExtractGlobalRe = regexp.MustCompile(`(\d{1,3}(?:\.\d{1,3}){3})`)

// readMacLanResolversLive：接管免疫的 DHCP lease 直读。先按 netstat 字面 default
// 找物理接口；核运行中的 /1 auto_route 不会把它误导到 utun。
func (m *SystemDNSManager) readMacLanResolversLive(ctx context.Context) []string {
	ifaces := m.defaultRouteInterfaces(ctx)
	if len(ifaces) == 0 {
		return []string{}
	}
	out := []string{}
	for _, iface := range ifaces {
		stdout, err := m.host.Run(ctx, dnsCommand(ArgvCommand("ipconfig", "getoption", iface, "domain_name_server")))
		if err != nil {
			continue
		}
		for _, match := range ipv4ExtractGlobalRe.FindAllStringSubmatch(stdout, -1) {
			if !stringSliceContains(out, match[1]) {
				out = append(out, match[1])
			}
		}
	}
	return out
}

// ---- Windows（只读取数腿；SET 在平台层收敛 no-op）----

func (m *SystemDNSManager) listWindowsTargets(ctx context.Context) ([]string, error) {
	stdout, err := m.host.Run(ctx, dnsCommand(ShellCommand(`"C:\Windows\System32\netsh.exe" interface ipv4 show interfaces`)))
	if err != nil {
		return nil, err
	}
	return ParseWinInterfaces(stdout), nil
}

// readWindowsEffectiveResolvers：所有接口并行读取，但结果严格按接口原序合并去重。
func (m *SystemDNSManager) readWindowsEffectiveResolvers(ctx context.Context) []string {
	ifaces, err := m.listWindowsTargets(ctx)
	if err != nil || len(ifaces) == 0 {
		return []string{}
	}
	results := make([][]string, len(ifaces))
	var wg sync.WaitGroup
	for i, iface := range ifaces {
		i, iface := i, iface
		wg.Add(1)
		go func() {
			defer wg.Done()
			stdout, err := m.host.Run(ctx, dnsCommand(ArgvCommand(`C:\Windows\System32\netsh.exe`, "interface", "ipv4", "show", "dnsservers", "name="+iface)))
			if err != nil {
				results[i] = []string{}
				return
			}
			results[i] = ExtractIPv4s(stdout)
		}()
	}
	wg.Wait()
	all := []string{}
	for _, ips := range results {
		for _, ip := range ips {
			if !stringSliceContains(all, ip) {
				all = append(all, ip)
			}
		}
	}
	return all
}
