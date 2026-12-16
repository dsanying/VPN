package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func (m *SystemProxyManager) enableLinuxProxy(ctx context.Context, address string, httpPort, socksPort int, bypassList []string) error {
	m.log("info", "正在设置 Linux 系统代理")
	if status, err := m.getLinuxProxyStatus(ctx); err == nil {
		m.originalSettings = m.stripSelf(status, address, httpPort)
		m.log("info", "已保存原始代理设置")
	} else {
		m.log("warn", fmt.Sprintf("无法获取原始代理设置: %v", err))
	}
	err := retryProxyOperation(ctx, m.host, 1, 500*time.Millisecond, nil, nil, func() error {
		commands := []string{
			`gsettings set org.gnome.system.proxy mode "manual"`,
			fmt.Sprintf(`gsettings set org.gnome.system.proxy.http host "%s"`, address),
			fmt.Sprintf(`gsettings set org.gnome.system.proxy.http port %d`, httpPort),
			`gsettings set org.gnome.system.proxy.http enabled true`,
			fmt.Sprintf(`gsettings set org.gnome.system.proxy.https host "%s"`, address),
			fmt.Sprintf(`gsettings set org.gnome.system.proxy.https port %d`, httpPort),
			fmt.Sprintf(`gsettings set org.gnome.system.proxy.socks host "%s"`, address),
			fmt.Sprintf(`gsettings set org.gnome.system.proxy.socks port %d`, socksPort),
		}
		for _, command := range commands {
			if _, err := m.host.Run(ctx, ShellCommand(command)); err != nil {
				return err
			}
		}
		hosts := FormatBypassForLinux(bypassList)
		quoted := make([]string, 0, len(hosts))
		for _, host := range hosts {
			quoted = append(quoted, "'"+host+"'")
		}
		ignoreList := "[" + strings.Join(quoted, ", ") + "]"
		_, err := m.host.Run(ctx, ArgvCommand("gsettings", "set", "org.gnome.system.proxy", "ignore-hosts", ignoreList))
		return err
	})
	if err != nil {
		m.log("error", fmt.Sprintf("设置 Linux 系统代理失败: %v", err))
		return err
	}
	m.writeMarker(legacyHostPort(address, httpPort), m.originalSettings)
	m.log("info", "Linux 系统代理设置成功")
	return nil
}

type linuxProxyRestoreRow struct {
	schema string
	host   string
	port   int
	ok     bool
}

func linuxRestorePlan(snapshot *SystemProxyStatus) []linuxProxyRestoreRow {
	row := func(schema, value string) linuxProxyRestoreRow {
		host, port, ok := splitHostPort(value)
		return linuxProxyRestoreRow{schema: schema, host: host, port: port, ok: ok}
	}
	return []linuxProxyRestoreRow{
		row("http", snapshotProxyValue(snapshot, "http")),
		row("https", snapshotProxyValue(snapshot, "https")),
		row("socks", snapshotProxyValue(snapshot, "socks")),
	}
}

func snapshotProxyValue(snapshot *SystemProxyStatus, schema string) string {
	if snapshot == nil {
		return ""
	}
	switch schema {
	case "http":
		return snapshot.HTTPProxy
	case "https":
		return snapshot.HTTPSProxy
	default:
		return snapshot.SocksProxy
	}
}

func (m *SystemProxyManager) disableLinuxProxy(ctx context.Context) error {
	m.log("info", "正在禁用 Linux 系统代理")
	restored, err := m.restoreOriginalLinuxProxy(ctx)
	if err == nil && !restored {
		if _, err = m.host.Run(ctx, ArgvCommand("gsettings", "set", "org.gnome.system.proxy", "mode", "none")); err == nil {
			m.log("info", "已禁用系统代理")
		}
	}
	if err != nil {
		// 与 TS 一致：恢复/禁用失败不删 marker、不抛出，保留供下次启动重试。
		m.log("error", fmt.Sprintf("禁用 Linux 系统代理失败（保留 marker 供下次重试）: %v", err))
		return nil
	}
	m.clearMarker()
	return nil
}

func (m *SystemProxyManager) restoreOriginalLinuxProxy(ctx context.Context) (bool, error) {
	plan := linuxRestorePlan(m.originalSettings)
	if err := m.restoreLinuxBypass(ctx, m.originalSettings); err != nil {
		// bypass 还原失败不阻断代理主恢复。
	}
	hasProxy := false
	for _, row := range plan {
		if row.ok {
			hasProxy = true
			break
		}
	}
	if m.originalSettings == nil || !m.originalSettings.Enabled || !hasProxy {
		return false, nil
	}
	m.log("info", "正在恢复原始代理设置")
	if _, err := m.host.Run(ctx, ArgvCommand("gsettings", "set", "org.gnome.system.proxy", "mode", "manual")); err != nil {
		return false, err
	}
	for _, row := range plan {
		base := "org.gnome.system.proxy." + row.schema
		if row.ok {
			if _, err := m.host.Run(ctx, ArgvCommand("gsettings", "set", base, "host", row.host)); err != nil {
				return false, err
			}
			if _, err := m.host.Run(ctx, ArgvCommand("gsettings", "set", base, "port", strconv.Itoa(row.port))); err != nil {
				return false, err
			}
			if row.schema == "http" {
				if _, err := m.host.Run(ctx, ArgvCommand("gsettings", "set", base, "enabled", "true")); err != nil {
					return false, err
				}
			}
		} else {
			if _, err := m.host.Run(ctx, ArgvCommand("gsettings", "set", base, "host", "")); err != nil {
				return false, err
			}
			if row.schema == "http" {
				if _, err := m.host.Run(ctx, ArgvCommand("gsettings", "set", base, "enabled", "false")); err != nil {
					return false, err
				}
			}
		}
	}
	m.originalSettings = nil
	m.log("info", "已恢复原始代理设置")
	return true, nil
}

func (m *SystemProxyManager) restoreLinuxBypass(ctx context.Context, settings *SystemProxyStatus) error {
	if settings == nil || settings.Bypass == nil {
		return nil
	}
	var items []string
	if err := json.Unmarshal([]byte(*settings.Bypass), &items); err != nil {
		return err
	}
	quoted := make([]string, 0, len(items))
	for _, item := range items {
		quoted = append(quoted, "'"+strings.ReplaceAll(item, "'", "''")+"'")
	}
	gvariant := "[" + strings.Join(quoted, ", ") + "]"
	_, err := m.host.Run(ctx, ArgvCommand("gsettings", "set", "org.gnome.system.proxy", "ignore-hosts", gvariant))
	return err
}

var linuxGvariantStringRe = regexp.MustCompile(`'((?:[^']|'')*)'`)

func parseLinuxGvariantStrings(raw string) ([]string, bool) {
	if !strings.HasPrefix(strings.TrimSpace(raw), "[") {
		return nil, false
	}
	items := []string{}
	for _, match := range linuxGvariantStringRe.FindAllStringSubmatch(raw, -1) {
		items = append(items, strings.ReplaceAll(match[1], "''", "'"))
	}
	return items, true
}

func (m *SystemProxyManager) getLinuxProxyStatus(ctx context.Context) (*SystemProxyStatus, error) {
	var bypass *string
	if hostsResult, err := m.host.Run(ctx, ShellCommand("gsettings get org.gnome.system.proxy ignore-hosts")); err == nil {
		if items, ok := parseLinuxGvariantStrings(strings.TrimSpace(hostsResult)); ok {
			if raw, err := json.Marshal(items); err == nil {
				value := string(raw)
				bypass = &value
			}
		}
	}
	modeResult, err := m.host.Run(ctx, ShellCommand("gsettings get org.gnome.system.proxy mode"))
	if err != nil {
		return &SystemProxyStatus{Enabled: false}, nil
	}
	if !strings.Contains(modeResult, "'manual'") {
		return &SystemProxyStatus{Enabled: false, Bypass: bypass}, nil
	}
	collect := func(schema string) string {
		host, err := m.host.Run(ctx, ShellCommand(fmt.Sprintf("gsettings get org.gnome.system.proxy.%s host", schema)))
		if err != nil {
			return ""
		}
		host = strings.TrimSpace(strings.ReplaceAll(host, "'", ""))
		if host == "" {
			return ""
		}
		port, err := m.host.Run(ctx, ShellCommand(fmt.Sprintf("gsettings get org.gnome.system.proxy.%s port", schema)))
		if err != nil {
			return ""
		}
		port = regexp.MustCompile(`(?i)^uint\d+\s+`).ReplaceAllString(strings.TrimSpace(port), "")
		return host + ":" + port
	}
	status := &SystemProxyStatus{
		Enabled:    true,
		HTTPProxy:  collect("http"),
		HTTPSProxy: collect("https"),
		SocksProxy: collect("socks"),
		Bypass:     bypass,
	}
	if status.HTTPProxy == "" && status.HTTPSProxy == "" && status.SocksProxy == "" {
		status.Enabled = false
	}
	return status, nil
}

func (m *SystemProxyManager) disableLinuxProxySync() {
	gsettingsOK := false
	gset := func(args ...string) {
		if _, err := m.host.RunSync(ArgvCommand("gsettings", args...)); err == nil {
			gsettingsOK = true
		}
	}
	marker := m.readMarker()
	snapshot := m.originalSettings
	if snapshot == nil && marker != nil {
		snapshot = marker.OriginalSettings
	}
	plan := linuxRestorePlan(snapshot)
	hasProxy := false
	for _, row := range plan {
		if row.ok {
			hasProxy = true
			break
		}
	}
	if snapshot != nil && snapshot.Enabled && hasProxy {
		gset("set", "org.gnome.system.proxy", "mode", "manual")
		for _, row := range plan {
			base := "org.gnome.system.proxy." + row.schema
			if row.ok {
				gset("set", base, "host", row.host)
				gset("set", base, "port", strconv.Itoa(row.port))
				if row.schema == "http" {
					gset("set", base, "enabled", "true")
				}
			} else {
				gset("set", base, "host", "")
				if row.schema == "http" {
					gset("set", base, "enabled", "false")
				}
			}
		}
	} else {
		gset("set", "org.gnome.system.proxy", "mode", "none")
	}
	if snapshot != nil && snapshot.Bypass != nil {
		var items []string
		if json.Unmarshal([]byte(*snapshot.Bypass), &items) == nil {
			quoted := make([]string, 0, len(items))
			for _, item := range items {
				quoted = append(quoted, "'"+strings.ReplaceAll(item, "'", "''")+"'")
			}
			gset("set", "org.gnome.system.proxy", "ignore-hosts", "["+strings.Join(quoted, ", ")+"]")
		}
	}
	m.originalSettings = nil
	if gsettingsOK {
		m.clearMarker()
	}
	// KDE best-effort：Plasma 5/6 二选一；GNOME 快照不覆盖 KDE，与 TS 原语义一致。
	kwriteArgs := []string{"--file", "kioslaverc", "--group", "Proxy Settings", "--key", "ProxyType", "0"}
	for _, bin := range []string{"kwriteconfig5", "kwriteconfig6"} {
		if _, err := m.host.RunSync(ArgvCommand(bin, kwriteArgs...)); err == nil {
			break
		} else if !strings.Contains(strings.ToLower(err.Error()), "enoent") {
			break
		}
	}
}
