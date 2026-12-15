package config

import (
	"regexp"
	"strings"
)

// ---- neighbor.ts 移植（仅校验侧）----

var (
	macColonRe = regexp.MustCompile(`^[0-9a-fA-F]{2}(:[0-9a-fA-F]{2}){5}$`)
	macDashRe  = regexp.MustCompile(`^[0-9a-fA-F]{2}(-[0-9a-fA-F]{2}){5}$`)
	macCiscoRe = regexp.MustCompile(`^[0-9a-fA-F]{4}\.[0-9a-fA-F]{4}\.[0-9a-fA-F]{4}$`)
	hostnameRe = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)
)

// IsValidMacAddress：EUI-48 三种写法（冒号/连字符/Cisco 点分），对齐 Go net.ParseMAC 的 48-bit 子集。
func IsValidMacAddress(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" {
		return false
	}
	return macColonRe.MatchString(v) || macDashRe.MatchString(v) || macCiscoRe.MatchString(v)
}

// IsValidSourceHostname：DHCP 租约主机名形状校验。
func IsValidSourceHostname(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" || len(v) > 253 {
		return false
	}
	return hostnameRe.MatchString(v)
}
