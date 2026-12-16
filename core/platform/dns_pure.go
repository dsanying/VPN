package platform

import (
	"regexp"
	"strconv"
	"strings"
)

const ControlledTunDNSIP = "8.8.8.8"

var BootstrapDirectDNSIPs = []string{
	"223.5.5.5",
	"223.6.6.6",
	"1.12.12.12",
	"119.29.29.29",
	"119.28.28.28",
	"114.114.114.114",
}

func IsBootstrapDirectDNSIP(ip string) bool {
	trimmed := strings.TrimSpace(ip)
	for _, candidate := range BootstrapDirectDNSIPs {
		if candidate == trimmed {
			return true
		}
	}
	return false
}

// IsControlledDNSIPValid：受控 IP 不得在 bootstrap-direct 列表，否则 :53 被直连放行、逃逸 hijack。
func IsControlledDNSIPValid(ip string) bool {
	return !IsBootstrapDirectDNSIP(ip)
}

type SystemDNSMarker struct {
	ControlledIP    string              `json:"controlledIp"`
	Original        map[string][]string `json:"original"`
	At              int64               `json:"at"`
	TunInet4Address string              `json:"tunInet4Address,omitempty"`
	OriginalOrder   []string            `json:"-"`
}

var macDNSIPLineRe = regexp.MustCompile(`^[0-9a-fA-F:.]+$`)

// ParseMacGetDNSServers：networksetup 未设置输出 → []（DHCP/自动）；过滤非 IP 噪声行。
func ParseMacGetDNSServers(stdout string) []string {
	lines := []string{}
	for _, line := range strings.Split(stdout, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	if len(lines) == 0 {
		return []string{}
	}
	for _, line := range lines {
		if regexp.MustCompile(`(?i)aren't any DNS Servers|there aren't any`).MatchString(line) {
			return []string{}
		}
	}
	out := []string{}
	for _, line := range lines {
		if macDNSIPLineRe.MatchString(line) && (strings.Contains(line, ".") || strings.Contains(line, ":")) {
			out = append(out, line)
		}
	}
	return out
}

func MacSetDNSArgs(service string, ips []string) []string {
	args := []string{"-setdnsservers", service}
	if len(ips) == 0 {
		return append(args, "Empty")
	}
	return append(args, ips...)
}

// WinSetDNSCommands：空 → source=dhcp；非空首 static primary，其余按 index add。
func WinSetDNSCommands(netshExe, iface string, ips []string) []string {
	if len(ips) == 0 {
		return []string{`"` + netshExe + `" interface ipv4 set dnsservers name="` + iface + `" source=dhcp`}
	}
	commands := []string{`"` + netshExe + `" interface ipv4 set dnsservers name="` + iface + `" static ` + ips[0] + ` primary validate=no`}
	for i := 1; i < len(ips); i++ {
		commands = append(commands, `"`+netshExe+`" interface ipv4 add dnsservers name="`+iface+`" address=`+ips[i]+` index=`+strconv.Itoa(i+1)+` validate=no`)
	}
	return commands
}

var ipv4AnyRe = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)

func ParseWinShowDNSServers(stdout string) []string {
	if !regexp.MustCompile(`(?i)Statically Configured DNS Servers|静态配置的 DNS 服务器`).MatchString(stdout) {
		return []string{}
	}
	return dedupeStrings(ipv4AnyRe.FindAllString(stdout, -1))
}

var winInterfaceLineRe = regexp.MustCompile(`^\s*\d+\s+\d+\s+\d+\s+(\S+)\s+(.+?)\s*$`)

func ParseWinInterfaces(stdout string) []string {
	out := []string{}
	for _, line := range strings.Split(stdout, "\n") {
		m := winInterfaceLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		state := strings.ToLower(m[1])
		name := strings.TrimSpace(m[2])
		if state != "connected" || regexp.MustCompile(`(?i)loopback`).MatchString(name) {
			continue
		}
		out = append(out, name)
	}
	return out
}

func IsPrivateIPv4(ip string) bool {
	m := regexp.MustCompile(`^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$`).FindStringSubmatch(strings.TrimSpace(ip))
	if m == nil {
		return false
	}
	parts := make([]int, 4)
	for i := range 4 {
		parts[i], _ = strconv.Atoi(m[i+1])
		if parts[i] > 255 {
			return false
		}
	}
	return parts[0] == 10 || (parts[0] == 172 && parts[1] >= 16 && parts[1] <= 31) || (parts[0] == 192 && parts[1] == 168)
}

var scutilNameserverRe = regexp.MustCompile(`nameserver\[\d+\]\s*:\s*(\S+)`)

func ParseScutilNameservers(stdout string) []string {
	out := []string{}
	for _, match := range scutilNameserverRe.FindAllStringSubmatch(stdout, -1) {
		ip := strings.TrimSpace(match[1])
		if ip != "" && !stringSliceContains(out, ip) {
			out = append(out, ip)
		}
	}
	return out
}

func ExtractIPv4s(stdout string) []string {
	out := []string{}
	for _, ip := range ipv4AnyRe.FindAllString(stdout, -1) {
		if !stringSliceContains(out, ip) {
			out = append(out, ip)
		}
	}
	return out
}

// PickLanResolverIP：首个私网 IPv4；受控 IP、公网、IPv6、link-local 一律不取。
func PickLanResolverIP(candidates []string, controlledIP string) string {
	if controlledIP == "" {
		controlledIP = ControlledTunDNSIP
	}
	for _, raw := range candidates {
		ip := strings.TrimSpace(raw)
		if ip == controlledIP {
			continue
		}
		if IsPrivateIPv4(ip) {
			return ip
		}
	}
	return ""
}

// ComputeOriginalToSave 防自指：再次接管时当前若全是我方受控 IP，回退既有 marker 的真实原始。
func ComputeOriginalToSave(current map[string][]string, controlledIP string, existingMarkerOriginal map[string][]string) map[string][]string {
	out := map[string][]string{}
	for service, ips := range current {
		isOurs := existingMarkerOriginal != nil && len(ips) > 0
		if isOurs {
			for _, ip := range ips {
				if ip != controlledIP {
					isOurs = false
					break
				}
			}
		}
		if isOurs {
			out[service] = append([]string{}, existingMarkerOriginal[service]...)
		} else {
			out[service] = append([]string{}, ips...)
		}
	}
	return out
}

type ResolvectlLink struct {
	Ifindex int
	Name    string
	Values  []string
}

var resolvectlLinkLineRe = regexp.MustCompile(`^Link\s+(\d+)\s+\(([^)]+)\):\s*(.*)$`)

func ParseResolvectlLinks(stdout string) []ResolvectlLink {
	out := []ResolvectlLink{}
	for _, raw := range strings.Split(stdout, "\n") {
		m := resolvectlLinkLineRe.FindStringSubmatch(strings.TrimSpace(raw))
		if m == nil {
			continue
		}
		ifindex, _ := strconv.Atoi(m[1])
		values := []string{}
		for _, value := range strings.Fields(m[3]) {
			values = append(values, value)
		}
		out = append(out, ResolvectlLink{Ifindex: ifindex, Name: m[2], Values: values})
	}
	return out
}

func ResolvectlLinkValues(stdout, iface string) []string {
	for _, link := range ParseResolvectlLinks(stdout) {
		if link.Name == iface {
			return append([]string(nil), link.Values...)
		}
	}
	return []string{}
}

// PickTunInterfaceByAddress：按 IPv4 地址而不是接口名认自己的 TUN；同址多接口 fail-closed。
func PickTunInterfaceByAddress(ifaces map[string][]NetworkInterfaceAddress, inet4Address string) string {
	if inet4Address == "" {
		return ""
	}
	want := strings.TrimSpace(strings.Split(inet4Address, "/")[0])
	if want == "" {
		return ""
	}
	hits := []string{}
	for name, addrs := range ifaces {
		for _, addr := range addrs {
			if addr.Internal {
				continue
			}
			if addr.Family == "IPv4" && addr.Address == want {
				hits = append(hits, name)
				break
			}
		}
	}
	if len(hits) == 1 {
		return hits[0]
	}
	return ""
}

func ResolvectlDNSArgs(iface string, ips []string) []string {
	return append([]string{"dns", iface}, ips...)
}

func ResolvectlDomainArgs(iface string) []string { return []string{"domain", iface, "~."} }
func ResolvectlRevertArgs(iface string) []string { return []string{"revert", iface} }

func ParseMacHardwarePortDevices(stdout string) map[string]string {
	out := map[string]string{}
	port := ""
	for _, raw := range strings.Split(stdout, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "Hardware Port:") {
			port = strings.TrimSpace(strings.TrimPrefix(line, "Hardware Port:"))
		} else if strings.HasPrefix(line, "Device:") && port != "" {
			dev := strings.TrimSpace(strings.TrimPrefix(line, "Device:"))
			if dev != "" {
				out[port] = dev
			}
			port = ""
		}
	}
	return out
}

var ifconfigHeadRe = regexp.MustCompile(`^(\S+?): flags=`)
var ifconfigActiveRe = regexp.MustCompile(`(?i)^\s*status:\s*(active|associated)\s*$`)

func ParseMacActiveDevices(stdout string) map[string]bool {
	active := map[string]bool{}
	current := ""
	for _, raw := range strings.Split(stdout, "\n") {
		if head := ifconfigHeadRe.FindStringSubmatch(raw); head != nil {
			current = head[1]
			continue
		}
		if current != "" && ifconfigActiveRe.MatchString(raw) {
			active[current] = true
		}
	}
	return active
}

// FilterMacActiveTargets：只接管设备存在且链路活跃的 macOS 网络服务。
func FilterMacActiveTargets(services []string, hardwarePorts map[string]string, activeDevices map[string]bool) []string {
	out := []string{}
	for _, service := range services {
		dev, ok := hardwarePorts[service]
		if ok && activeDevices[dev] {
			out = append(out, service)
		}
	}
	return out
}

func stringSliceContains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
