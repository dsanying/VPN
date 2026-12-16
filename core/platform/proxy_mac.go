package platform

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func (m *SystemProxyManager) enableMacProxy(ctx context.Context, address string, httpPort, socksPort int, bypassList []string) error {
	m.log("info", "正在设置 macOS 系统代理")
	if services, err := m.getMacNetworkServices(ctx); err == nil && len(services) > 0 {
		if status, err := m.readMacServiceProxy(ctx, services[0]); err == nil {
			m.originalSettings = m.stripSelf(status, address, httpPort)
		}
		m.log("info", "已保存原始代理设置")
	} else if err != nil {
		m.log("warn", fmt.Sprintf("无法获取原始代理设置: %v", err))
	}
	m.writeMarker(legacyHostPort(address, httpPort), m.originalSettings)

	err := retryProxyOperation(ctx, m.host, 2, 500*time.Millisecond, func(err error) bool {
		message := strings.ToLower(err.Error())
		return !strings.Contains(message, "permission") && !strings.Contains(message, "not authorized")
	}, func(err error, attempt int) {
		m.log("warn", fmt.Sprintf("设置系统代理失败，正在进行第 %d 次重试: %v", attempt, err))
	}, func() error {
		services, err := m.getMacNetworkServices(ctx)
		if err != nil {
			return err
		}
		m.log("debug", fmt.Sprintf("找到 %d 个网络服务", len(services)))
		for _, service := range services {
			m.log("debug", fmt.Sprintf("正在为网络服务 %q 设置代理", service))
			commands := []string{
				fmt.Sprintf(`networksetup -setwebproxy "%s" %s %d`, service, address, httpPort),
				fmt.Sprintf(`networksetup -setwebproxystate "%s" on`, service),
				fmt.Sprintf(`networksetup -setsecurewebproxy "%s" %s %d`, service, address, httpPort),
				fmt.Sprintf(`networksetup -setsecurewebproxystate "%s" on`, service),
				fmt.Sprintf(`networksetup -setsocksfirewallproxy "%s" %s %d`, service, address, socksPort),
				fmt.Sprintf(`networksetup -setsocksfirewallproxystate "%s" on`, service),
			}
			for _, command := range commands {
				if _, err := m.host.Run(ctx, ShellCommand(command)); err != nil {
					return err
				}
			}
			bypassDomains := FormatBypassForMac(bypassList)
			args := append([]string{"-setproxybypassdomains", service}, bypassDomains...)
			if _, err := m.host.Run(ctx, ArgvCommand("networksetup", args...)); err != nil {
				return err
			}
			m.log("debug", fmt.Sprintf("网络服务 %q 代理设置完成", service))
		}
		return nil
	})
	if err == nil {
		m.log("info", "macOS 系统代理设置成功")
		return nil
	}

	m.log("error", fmt.Sprintf("设置 macOS 系统代理失败: %v", err))
	if rollbackErr := m.disableMacProxy(ctx); rollbackErr != nil {
		m.log("error", fmt.Sprintf("失败兜底关闭/恢复系统代理失败: %v", rollbackErr))
		m.clearMarker()
	}
	return fmt.Errorf("设置 macOS 系统代理失败: %s\n\n可能的原因:\n1. 权限不足，请授予应用网络设置权限\n2. networksetup 命令不可用\n3. 网络服务配置异常", err.Error())
}

func (m *SystemProxyManager) disableMacProxy(ctx context.Context) error {
	m.log("info", "正在禁用 macOS 系统代理")
	var err error
	if m.originalSettings != nil {
		m.log("info", "正在恢复原始代理设置")
		err = m.restoreMacProxySettings(ctx, m.originalSettings)
		if err == nil {
			m.originalSettings = nil
			m.log("info", "已恢复原始代理设置")
		}
	} else {
		var services []string
		services, err = m.getMacNetworkServices(ctx)
		if err == nil {
			for _, service := range services {
				for _, command := range []string{
					fmt.Sprintf(`networksetup -setwebproxystate "%s" off`, service),
					fmt.Sprintf(`networksetup -setsecurewebproxystate "%s" off`, service),
					fmt.Sprintf(`networksetup -setsocksfirewallproxystate "%s" off`, service),
				} {
					if _, err = m.host.Run(ctx, ShellCommand(command)); err != nil {
						break
					}
				}
				if err != nil {
					break
				}
			}
		}
		if err == nil {
			m.log("info", "已禁用系统代理")
		}
	}
	if err != nil {
		m.log("error", fmt.Sprintf("禁用 macOS 系统代理失败: %v", err))
		return fmt.Errorf("禁用 macOS 系统代理失败: %s\n\n建议手动检查系统代理设置", err.Error())
	}
	m.clearMarker()
	return nil
}

func (m *SystemProxyManager) disableMacProxySync() {
	stdout, err := m.host.RunSync(ShellCommand("networksetup -listallnetworkservices"))
	if err != nil {
		m.log("error", fmt.Sprintf("同步禁用 macOS 系统代理失败: %v", err))
		return
	}
	activeInterfaces := []string{}
	for _, line := range strings.Split(stdout, "\n") {
		if line != "" && !strings.Contains(line, "*") && !strings.Contains(line, "Bluetooth") {
			activeInterfaces = append(activeInterfaces, line)
		}
	}
	var original *SystemProxyStatus
	if marker := m.readMarker(); marker != nil {
		original = marker.OriginalSettings
	}
	restore := original != nil && original.Enabled && (original.HTTPProxy != "" || original.HTTPSProxy != "" || original.SocksProxy != "")
	allOff := true
	for _, service := range activeInterfaces {
		failed := false
		if restore && original != nil {
			rows := []struct{ flag, stateFlag, value string }{
				{"-setwebproxy", "-setwebproxystate", original.HTTPProxy},
				{"-setsecurewebproxy", "-setsecurewebproxystate", original.HTTPSProxy},
				{"-setsocksfirewallproxy", "-setsocksfirewallproxystate", original.SocksProxy},
			}
			for _, row := range rows {
				if row.value != "" {
					host, port, ok := splitHostPort(row.value)
					if !ok {
						failed = true
						continue
					}
					if _, err := m.host.RunSync(ArgvCommand("networksetup", row.flag, service, host, strconv.Itoa(port))); err != nil {
						failed = true
					}
					if _, err := m.host.RunSync(ArgvCommand("networksetup", row.stateFlag, service, "on")); err != nil {
						failed = true
					}
				} else if _, err := m.host.RunSync(ShellCommand(fmt.Sprintf(`networksetup %s "%s" off`, row.stateFlag, service))); err != nil {
					failed = true
				}
			}
			if original.Bypass != nil {
				items := []string{}
				for _, item := range strings.Split(*original.Bypass, "\n") {
					if item != "" {
						items = append(items, item)
					}
				}
				args := append([]string{"-setproxybypassdomains", service}, items...)
				if _, err := m.host.RunSync(ArgvCommand("networksetup", args...)); err != nil {
					// bypass 还原失败不阻断代理主恢复。
				}
			}
		} else {
			for _, flag := range []string{"-setwebproxystate", "-setsecurewebproxystate", "-setsocksfirewallproxystate"} {
				if _, err := m.host.RunSync(ShellCommand(fmt.Sprintf(`networksetup %s "%s" off`, flag, service))); err != nil {
					failed = true
				}
			}
		}
		if failed {
			allOff = false
		}
	}
	if allOff {
		m.clearMarker()
	}
}

func (m *SystemProxyManager) getMacProxyStatus(ctx context.Context) (*SystemProxyStatus, error) {
	services, err := m.getMacNetworkServices(ctx)
	if err != nil {
		return &SystemProxyStatus{Enabled: false}, nil
	}
	for _, service := range services {
		status, err := m.readMacServiceProxy(ctx, service)
		if err != nil {
			return &SystemProxyStatus{Enabled: false}, nil
		}
		if status.Enabled {
			return status, nil
		}
	}
	return &SystemProxyStatus{Enabled: false}, nil
}

var (
	macProxyServerRe = regexp.MustCompile(`(?m)Server: (.+)`)
	macProxyPortRe   = regexp.MustCompile(`(?m)Port: (\d+)`)
)

func (m *SystemProxyManager) readMacServiceProxy(ctx context.Context, service string) (*SystemProxyStatus, error) {
	read := func(sub string) (string, error) {
		stdout, err := m.host.Run(ctx, ShellCommand(fmt.Sprintf(`networksetup %s "%s"`, sub, service)))
		if err != nil {
			return "", err
		}
		if !strings.Contains(stdout, "Enabled: Yes") {
			return "", nil
		}
		server := macProxyServerRe.FindStringSubmatch(stdout)
		port := macProxyPortRe.FindStringSubmatch(stdout)
		if server == nil || port == nil {
			return "", nil
		}
		return strings.TrimSpace(server[1]) + ":" + strings.TrimSpace(port[1]), nil
	}
	status := &SystemProxyStatus{}
	var err error
	if status.HTTPProxy, err = read("-getwebproxy"); err != nil {
		return nil, err
	}
	if status.HTTPSProxy, err = read("-getsecurewebproxy"); err != nil {
		return nil, err
	}
	if status.SocksProxy, err = read("-getsocksfirewallproxy"); err != nil {
		return nil, err
	}
	status.Enabled = status.HTTPProxy != "" || status.HTTPSProxy != "" || status.SocksProxy != ""
	if stdout, err := m.host.Run(ctx, ShellCommand(fmt.Sprintf(`networksetup -getproxybypassdomains "%s"`, service))); err == nil {
		if regexp.MustCompile(`(?i)there aren't any`).MatchString(stdout) {
			empty := ""
			status.Bypass = &empty
		} else {
			items := []string{}
			for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
				if trimmed := strings.TrimSpace(line); trimmed != "" {
					items = append(items, trimmed)
				}
			}
			joined := strings.Join(items, "\n")
			status.Bypass = &joined
		}
	}
	return status, nil
}

func (m *SystemProxyManager) getMacNetworkServices(ctx context.Context) ([]string, error) {
	stdout, err := m.host.Run(ctx, ShellCommand("networksetup -listallnetworkservices"))
	if err != nil {
		return nil, fmt.Errorf("获取网络服务列表失败: %s", err.Error())
	}
	lines := strings.Split(stdout, "\n")
	services := []string{}
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "*") && !strings.Contains(trimmed, "Bluetooth") {
			services = append(services, trimmed)
		}
	}
	return services, nil
}

func (m *SystemProxyManager) restoreMacProxySettings(ctx context.Context, settings *SystemProxyStatus) error {
	services, err := m.getMacNetworkServices(ctx)
	if err != nil {
		return err
	}
	for _, service := range services {
		rows := []struct{ flag, stateFlag, value string }{
			{"-setwebproxy", "-setwebproxystate", settings.HTTPProxy},
			{"-setsecurewebproxy", "-setsecurewebproxystate", settings.HTTPSProxy},
			{"-setsocksfirewallproxy", "-setsocksfirewallproxystate", settings.SocksProxy},
		}
		for _, row := range rows {
			if settings.Enabled && row.value != "" {
				host, port, ok := splitHostPort(row.value)
				if !ok {
					continue
				}
				if _, err := m.host.Run(ctx, ArgvCommand("networksetup", row.flag, service, host, strconv.Itoa(port))); err != nil {
					return err
				}
				if _, err := m.host.Run(ctx, ArgvCommand("networksetup", row.stateFlag, service, "on")); err != nil {
					return err
				}
			} else {
				if _, err := m.host.Run(ctx, ArgvCommand("networksetup", row.stateFlag, service, "off")); err != nil {
					return err
				}
			}
		}
		if settings.Bypass != nil {
			items := []string{}
			for _, item := range strings.Split(*settings.Bypass, "\n") {
				if item != "" {
					items = append(items, item)
				}
			}
			args := append([]string{"-setproxybypassdomains", service}, items...)
			_, _ = m.host.Run(ctx, ArgvCommand("networksetup", args...))
		}
	}
	return nil
}
