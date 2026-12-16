package platform

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// DefaultBypassLan：系统代理模式默认绕过清单，仅本地网络、保留网段及本地域名。
var DefaultBypassLan = []string{
	"10.0.0.0/8",
	"100.64.0.0/10",
	"127.0.0.0/8",
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.0.0.0/24",
	"192.88.99.0/24",
	"192.168.0.0/16",
	"224.0.0.0/4",
	"233.252.0.0/24",
	"240.0.0.0/4",
	"fc00::/7",
	"fe80::/10",
	"localhost",
	".local",
}

// EffectiveBypassLan：开关关 → []；开/缺省 → 用户清单，用户清单缺省 → 默认清单副本。
func EffectiveBypassLan(enabled *bool, userList []string) []string {
	if enabled != nil && !*enabled {
		return []string{}
	}
	if userList != nil {
		return append([]string(nil), userList...)
	}
	return append([]string(nil), DefaultBypassLan...)
}

var ipv4CidrShapeRe = regexp.MustCompile(`^(?:\d{1,3}\.){3}\d{1,3}/\d{1,2}$`)
var ipv6CidrPrefixRe = regexp.MustCompile(`^\d{1,3}$`)
var ipv6CidrAddrRe = regexp.MustCompile(`^[0-9a-fA-F:]+$`)

func IsIpv4Cidr(s string) bool {
	return ipv4CidrShapeRe.MatchString(strings.TrimSpace(s))
}

func IsIpv6Cidr(s string) bool {
	t := strings.TrimSpace(s)
	slash := strings.Index(t, "/")
	if slash < 0 {
		return false
	}
	addr, prefix := t[:slash], t[slash+1:]
	if !ipv6CidrPrefixRe.MatchString(prefix) {
		return false
	}
	n, err := strconv.Atoi(prefix)
	if err != nil || n > 128 {
		return false
	}
	return strings.Contains(addr, ":") && ipv6CidrAddrRe.MatchString(addr)
}

func IsIPCIDR(s string) bool { return IsIpv4Cidr(s) || IsIpv6Cidr(s) }

// BypassLanCidrs：只保留 IP CIDR，滤掉域名/通配/localhost/纯 IP。
func BypassLanCidrs(list []string) []string {
	out := []string{}
	for _, item := range list {
		if t := strings.TrimSpace(item); IsIPCIDR(t) {
			out = append(out, t)
		}
	}
	return out
}

var ipv4CidrPartsRe = regexp.MustCompile(`^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})\/(\d{1,2})$`)

// Ipv4CidrToWindowsPatterns：Windows ProxyOverride 不支持 CIDR，仅支持有限前缀通配。
func Ipv4CidrToWindowsPatterns(cidr string) []string {
	m := ipv4CidrPartsRe.FindStringSubmatch(strings.TrimSpace(cidr))
	if m == nil {
		return []string{}
	}
	octets := make([]int, 4)
	for i := range 4 {
		octets[i], _ = strconv.Atoi(m[i+1])
		if octets[i] > 255 {
			return []string{}
		}
	}
	prefix, _ := strconv.Atoi(m[5])
	switch prefix {
	case 8:
		return []string{fmt.Sprintf("%d.*", octets[0])}
	case 16:
		return []string{fmt.Sprintf("%d.%d.*", octets[0], octets[1])}
	case 24:
		return []string{fmt.Sprintf("%d.%d.%d.*", octets[0], octets[1], octets[2])}
	case 12:
		base := octets[1] & 0xf0
		out := []string{}
		for i := base; i < base+16 && i <= 255; i++ {
			out = append(out, fmt.Sprintf("%d.%d.*", octets[0], i))
		}
		return out
	default:
		return []string{}
	}
}

func dedupeTrim(list []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, item := range list {
		t := strings.TrimSpace(item)
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func dedupeStrings(list []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, item := range list {
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}

func FormatBypassForMac(list []string) []string   { return dedupeTrim(list) }
func FormatBypassForLinux(list []string) []string { return dedupeTrim(list) }

var windowsBypassUnsafeRe = regexp.MustCompile(`[^a-zA-Z0-9.\-*:/<>()]`)

// FormatBypassForWindows：IPv4 CIDR→通配、IPv6 CIDR 跳过、域名原样、补 <local>。
// 含 cmd 元字符/非法字符的项整项跳过并回调告警，绝不逐字符剥除后静默改写路由对象。
func FormatBypassForWindows(list []string, onUnsafe func(entry string)) string {
	out := []string{}
	for _, raw := range list {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if windowsBypassUnsafeRe.MatchString(t) {
			if onUnsafe != nil {
				onUnsafe(t)
			}
			continue
		}
		switch {
		case IsIpv4Cidr(t):
			out = append(out, Ipv4CidrToWindowsPatterns(t)...)
		case IsIpv6Cidr(t):
			// Windows 代理例外不擅长 v6 通配，跳过。
		default:
			out = append(out, t)
		}
	}
	foundLocal := false
	for _, item := range out {
		if item == "<local>" {
			foundLocal = true
			break
		}
	}
	if !foundLocal {
		out = append(out, "<local>")
	}
	return strings.Join(dedupeStrings(out), ";")
}
