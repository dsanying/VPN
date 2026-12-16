package platform

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const windowsRegPath = `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings`

// legacyHostPort 是系统代理快照/注册表的桌面格式，不是 dial 地址；TS 对裸 IPv6
// 也不加方括号（splitHostPort 以最后一个冒号还原），这里必须逐字保留。
func legacyHostPort(host string, port int) string {
	return host + ":" + strconv.Itoa(port)
}

func (m *SystemProxyManager) enableWindowsProxy(ctx context.Context, address string, httpPort, socksPort int, bypassList []string) error {
	_ = socksPort // mixed-only：Windows 系统代理不写 socks=（见 TS 原实现注释）。
	m.log("info", "正在设置 Windows 系统代理")
	if status, err := m.getWindowsProxyStatus(ctx); err == nil {
		m.originalSettings = m.stripSelf(status, address, httpPort)
		m.log("info", "已保存原始代理设置")
	} else {
		m.log("warn", fmt.Sprintf("无法获取原始代理设置: %v", err))
	}
	m.writeMarker(legacyHostPort(address, httpPort), m.originalSettings)

	err := retryProxyOperation(ctx, m.host, 2, 500*time.Millisecond, func(err error) bool {
		if proxyPermissionLike(err) || isCommandNotFoundError(err) {
			return false
		}
		return true
	}, func(err error, attempt int) {
		m.log("warn", fmt.Sprintf("设置系统代理失败，正在进行第 %d 次重试: %v", attempt, err))
	}, func() error {
		proxyServer := "http=" + legacyHostPort(address, httpPort) + ";https=" + legacyHostPort(address, httpPort)
		if _, err := m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" add "%s" /v ProxyServer /t REG_SZ /d "%s" /f`, m.regExe, windowsRegPath, proxyServer))); err != nil {
			return err
		}
		if _, err := m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" add "%s" /v ProxyEnable /t REG_DWORD /d 1 /f`, m.regExe, windowsRegPath))); err != nil {
			return err
		}
		proxyOverride := FormatBypassForWindows(bypassList, func(entry string) {
			m.log("warn", fmt.Sprintf("Windows 代理 bypass 含 cmd 非法字符，已跳过该项（不静默改写主机名）: %s", entry))
		})
		if _, err := m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" add "%s" /v ProxyOverride /t REG_SZ /d "%s" /f`, m.regExe, windowsRegPath, proxyOverride))); err != nil {
			return err
		}
		_, _ = m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" advfirewall firewall delete rule name="暗影VPN_Block_QUIC"`, m.netshExe)))
		m.notifyWindowsProxyChange(ctx)
		return nil
	})
	if err == nil {
		m.log("info", "Windows 系统代理设置成功")
		return nil
	}

	m.log("error", fmt.Sprintf("设置 Windows 系统代理失败: %v", err))
	if rollbackErr := m.disableWindowsProxy(ctx); rollbackErr != nil {
		m.log("error", fmt.Sprintf("失败兜底关闭/恢复系统代理失败: %v", rollbackErr))
		m.clearMarker()
	}
	if isCommandNotFoundError(err) {
		return fmt.Errorf("设置 Windows 系统代理失败: %s\n\n可能的原因:\n1. 系统命令 reg/netsh 未找到，PATH 可能缺失 C:\\Windows\\System32\n2. 系统环境变量被第三方工具损坏（如 Path 值类型被改为 REG_SZ 致 %%SystemRoot%% 不展开）\n3. 安全软件拦截了系统命令调用", err.Error())
	}
	return fmt.Errorf("设置 Windows 系统代理失败: %s\n\n可能的原因:\n1. 权限不足，请以管理员身份运行\n2. 注册表访问被阻止\n3. 系统策略限制", err.Error())
}

func (m *SystemProxyManager) disableWindowsProxy(ctx context.Context) error {
	m.log("info", "正在禁用 Windows 系统代理")
	_, _ = m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" advfirewall firewall delete rule name="暗影VPN_Block_QUIC"`, m.netshExe)))
	var err error
	if m.originalSettings != nil {
		m.log("info", "正在恢复原始代理设置")
		err = m.restoreWindowsProxySettings(ctx, m.originalSettings)
		if err == nil {
			m.originalSettings = nil
			m.log("info", "已恢复原始代理设置")
		}
	} else {
		_, err = m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" add "%s" /v ProxyEnable /t REG_DWORD /d 0 /f`, m.regExe, windowsRegPath)))
		if err == nil {
			m.notifyWindowsProxyChange(ctx)
			m.log("info", "已禁用系统代理")
		}
	}
	if err != nil {
		m.log("error", fmt.Sprintf("禁用 Windows 系统代理失败: %v", err))
		return fmt.Errorf("禁用 Windows 系统代理失败: %s\n\n建议手动检查系统代理设置", err.Error())
	}
	m.clearMarker()
	return nil
}

func (m *SystemProxyManager) disableWindowsProxySync() {
	_, _ = m.host.RunSync(ShellCommand(fmt.Sprintf(`"%s" advfirewall firewall delete rule name="暗影VPN_Block_QUIC"`, m.netshExe)))
	marker := m.readMarker()
	var original *SystemProxyStatus
	if marker != nil {
		original = marker.OriginalSettings
	}
	var mainErr error
	if original != nil && original.Enabled && (original.HTTPProxy != "" || original.HTTPSProxy != "" || original.SocksProxy != "") {
		parts := []string{}
		if original.HTTPProxy != "" {
			parts = append(parts, "http="+original.HTTPProxy)
		}
		if original.HTTPSProxy != "" {
			parts = append(parts, "https="+original.HTTPSProxy)
		}
		if original.SocksProxy != "" {
			parts = append(parts, "socks="+original.SocksProxy)
		}
		_, mainErr = m.host.RunSync(ShellCommand(fmt.Sprintf(`"%s" add "%s" /v ProxyServer /t REG_SZ /d "%s" /f`, m.regExe, windowsRegPath, strings.Join(parts, ";"))))
		if mainErr == nil {
			_, mainErr = m.host.RunSync(ShellCommand(fmt.Sprintf(`"%s" add "%s" /v ProxyEnable /t REG_DWORD /d 1 /f`, m.regExe, windowsRegPath)))
		}
	} else {
		_, mainErr = m.host.RunSync(ShellCommand(fmt.Sprintf(`"%s" add "%s" /v ProxyEnable /t REG_DWORD /d 0 /f`, m.regExe, windowsRegPath)))
	}
	if mainErr != nil {
		m.log("error", fmt.Sprintf("同步禁用 Windows 系统代理失败: %v", mainErr))
		return
	}
	if original != nil && original.Bypass != nil {
		if *original.Bypass != "" {
			_, _ = m.host.RunSync(ShellCommand(fmt.Sprintf(`"%s" add "%s" /v ProxyOverride /t REG_SZ /d "%s" /f`, m.regExe, windowsRegPath, shellQuoteValue(*original.Bypass))))
		} else {
			_, _ = m.host.RunSync(ShellCommand(fmt.Sprintf(`"%s" delete "%s" /v ProxyOverride /f`, m.regExe, windowsRegPath)))
		}
	}
	m.clearMarker()
	_, _ = m.host.RunSync(ShellCommand(fmt.Sprintf(`"%s" /flushdns`, m.ipconfigExe)))
}

var (
	winProxyOverrideRe = regexp.MustCompile(`(?m)ProxyOverride\s+REG_SZ\s+(.+)`)
	winProxyServerRe   = regexp.MustCompile(`(?m)ProxyServer\s+REG_SZ\s+(.+)`)
)

func (m *SystemProxyManager) getWindowsProxyStatus(ctx context.Context) (*SystemProxyStatus, error) {
	var bypass *string
	if overrideResult, err := m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" query "%s" /v ProxyOverride`, m.regExe, windowsRegPath))); err == nil {
		if match := winProxyOverrideRe.FindStringSubmatch(overrideResult); match != nil {
			value := strings.TrimSpace(match[1])
			bypass = &value
		}
	}
	enableResult, err := m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" query "%s" /v ProxyEnable`, m.regExe, windowsRegPath)))
	if err != nil {
		return nil, err
	}
	status := &SystemProxyStatus{Enabled: strings.Contains(enableResult, "0x1"), Bypass: bypass}
	if !status.Enabled {
		return status, nil
	}
	serverResult, err := m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" query "%s" /v ProxyServer`, m.regExe, windowsRegPath)))
	if err != nil {
		return nil, err
	}
	match := winProxyServerRe.FindStringSubmatch(serverResult)
	if match == nil {
		return status, nil
	}
	for _, part := range strings.Split(strings.TrimSpace(match[1]), ";") {
		pieces := strings.Split(part, "=")
		if len(pieces) < 2 || pieces[0] == "" || pieces[1] == "" {
			continue
		}
		switch strings.ToLower(pieces[0]) {
		case "http":
			status.HTTPProxy = pieces[1]
		case "https":
			status.HTTPSProxy = pieces[1]
		case "socks":
			status.SocksProxy = pieces[1]
		}
	}
	return status, nil
}

func (m *SystemProxyManager) restoreWindowsProxySettings(ctx context.Context, settings *SystemProxyStatus) error {
	if settings.Enabled && (settings.HTTPProxy != "" || settings.HTTPSProxy != "" || settings.SocksProxy != "") {
		parts := []string{}
		if settings.HTTPProxy != "" {
			parts = append(parts, "http="+settings.HTTPProxy)
		}
		if settings.HTTPSProxy != "" {
			parts = append(parts, "https="+settings.HTTPSProxy)
		}
		if settings.SocksProxy != "" {
			parts = append(parts, "socks="+settings.SocksProxy)
		}
		if len(parts) > 0 {
			if _, err := m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" add "%s" /v ProxyServer /t REG_SZ /d "%s" /f`, m.regExe, windowsRegPath, strings.Join(parts, ";")))); err != nil {
				return err
			}
		}
		if _, err := m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" add "%s" /v ProxyEnable /t REG_DWORD /d 1 /f`, m.regExe, windowsRegPath))); err != nil {
			return err
		}
	} else {
		if _, err := m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" add "%s" /v ProxyEnable /t REG_DWORD /d 0 /f`, m.regExe, windowsRegPath))); err != nil {
			return err
		}
		_, _ = m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" advfirewall firewall delete rule name="暗影VPN_Block_QUIC"`, m.netshExe)))
	}
	if settings.Bypass != nil {
		if *settings.Bypass != "" {
			_, _ = m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" add "%s" /v ProxyOverride /t REG_SZ /d "%s" /f`, m.regExe, windowsRegPath, shellQuoteValue(*settings.Bypass))))
		} else {
			_, _ = m.host.Run(ctx, ShellCommand(fmt.Sprintf(`"%s" delete "%s" /v ProxyOverride /f`, m.regExe, windowsRegPath)))
		}
	}
	m.notifyWindowsProxyChange(ctx)
	return nil
}

func (m *SystemProxyManager) notifyWindowsProxyChange(ctx context.Context) {
	script := `
      Add-Type -TypeDefinition @"
      using System;
      using System.Runtime.InteropServices;
      public class WinInet {
        [DllImport("wininet.dll")]
        public static extern bool InternetSetOption(IntPtr hInternet, int dwOption, IntPtr lpBuffer, int dwBufferLength);
        public const int INTERNET_OPTION_SETTINGS_CHANGED = 39;
        public const int INTERNET_OPTION_REFRESH = 37;
      }
"@
      [WinInet]::InternetSetOption([IntPtr]::Zero, 39, [IntPtr]::Zero, 0) | Out-Null
      [WinInet]::InternetSetOption([IntPtr]::Zero, 37, [IntPtr]::Zero, 0) | Out-Null
    `
	cmd := ArgvCommand(m.psExe, "-NoProfile", "-Command", script)
	cmd.WindowsHide = true
	if _, err := m.host.Run(ctx, cmd); err != nil {
		m.log("warn", fmt.Sprintf("通知系统刷新代理设置失败: %v", err))
	}
}
