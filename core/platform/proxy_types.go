package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SystemProxyStatus 保留平台原生 bypass 序列化形式（Windows ProxyOverride 原串、
// macOS 换行拼接、Linux JSON 数组），快照不跨平台迁移，恢复时原样写回。
type SystemProxyStatus struct {
	Enabled    bool    `json:"enabled"`
	HTTPProxy  string  `json:"httpProxy,omitempty"`
	HTTPSProxy string  `json:"httpsProxy,omitempty"`
	SocksProxy string  `json:"socksProxy,omitempty"`
	Bypass     *string `json:"bypass,omitempty"`
}

type SystemProxyMarker struct {
	OurHostPort      string             `json:"ourHostPort"`
	At               int64              `json:"at"`
	OriginalSettings *SystemProxyStatus `json:"originalSettings,omitempty"`
}

// ProxyMarkerStore 是崩溃/关机恢复 intent 的持久化边界。
type ProxyMarkerStore interface {
	Load() (*SystemProxyMarker, error)
	Save(marker *SystemProxyMarker) error
	Clear() error
}

type fileProxyMarkerStore struct{ path string }

func NewFileProxyMarkerStore(path string) ProxyMarkerStore {
	return fileProxyMarkerStore{path: path}
}

func (s fileProxyMarkerStore) Load() (*SystemProxyMarker, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return nil, err
	}
	var marker SystemProxyMarker
	if json.Unmarshal(raw, &marker) != nil || marker.OurHostPort == "" {
		return nil, nil
	}
	return &marker, nil
}

func (s fileProxyMarkerStore) Save(marker *SystemProxyMarker) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, raw, 0o600)
}

func (s fileProxyMarkerStore) Clear() error {
	if err := os.Remove(s.path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// SystemProxyManager 是桌面系统代理的决策状态机。所有 OS 命令均由 Host 执行。
type SystemProxyManager struct {
	platform string
	host     Host
	markers  ProxyMarkerStore

	originalSettings *SystemProxyStatus

	regExe      string
	netshExe    string
	ipconfigExe string
	psExe       string
}

func NewSystemProxyManager(platform string, host Host, markers ProxyMarkerStore) (*SystemProxyManager, error) {
	if platform != "win32" && platform != "darwin" && platform != "linux" {
		return nil, fmt.Errorf("不支持平台: %s", platform)
	}
	return &SystemProxyManager{
		platform:    platform,
		host:        host,
		markers:     markers,
		regExe:      `C:\Windows\System32\reg.exe`,
		netshExe:    `C:\Windows\System32\netsh.exe`,
		ipconfigExe: `C:\Windows\System32\ipconfig.exe`,
		psExe:       `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`,
	}, nil
}

func (m *SystemProxyManager) log(level, message string) { hostLog(m.host, level, message) }

func (m *SystemProxyManager) readMarker() *SystemProxyMarker {
	if m.markers == nil {
		return nil
	}
	marker, err := m.markers.Load()
	if err != nil {
		return nil
	}
	return marker
}

func (m *SystemProxyManager) writeMarker(ourHostPort string, original *SystemProxyStatus) {
	if m.markers == nil {
		return
	}
	marker := &SystemProxyMarker{OurHostPort: ourHostPort, At: time.Now().UnixMilli()}
	if original != nil {
		copy := *original
		marker.OriginalSettings = &copy
	}
	if err := m.markers.Save(marker); err != nil {
		m.log("warn", fmt.Sprintf("写入系统代理 marker 失败: %v", err))
	}
}

func (m *SystemProxyManager) clearMarker() {
	if m.markers == nil {
		return
	}
	if err := m.markers.Clear(); err != nil {
		m.log("warn", fmt.Sprintf("删除系统代理 marker 失败: %v", err))
	}
}

// stripSelf 防自指：原代理若指向本次代理或 marker 中我方代理，视为无原始。
func (m *SystemProxyManager) stripSelf(status *SystemProxyStatus, address string, httpPort int) *SystemProxyStatus {
	if status == nil || !status.Enabled {
		return status
	}
	ours := fmt.Sprintf("%s:%d", address, httpPort)
	markerHostPort := ""
	if marker := m.readMarker(); marker != nil {
		markerHostPort = marker.OurHostPort
	}
	pointsToUs := func(p string) bool {
		return p != "" && (p == ours || (markerHostPort != "" && p == markerHostPort))
	}
	if pointsToUs(status.HTTPProxy) || pointsToUs(status.HTTPSProxy) || pointsToUs(status.SocksProxy) {
		return nil
	}
	return status
}

func (m *SystemProxyManager) EnableProxy(ctx context.Context, address string, httpPort, socksPort int, bypassList []string) error {
	switch m.platform {
	case "win32":
		return m.enableWindowsProxy(ctx, address, httpPort, socksPort, bypassList)
	case "darwin":
		return m.enableMacProxy(ctx, address, httpPort, socksPort, bypassList)
	default:
		return m.enableLinuxProxy(ctx, address, httpPort, socksPort, bypassList)
	}
}

func (m *SystemProxyManager) DisableProxy(ctx context.Context) error {
	switch m.platform {
	case "win32":
		return m.disableWindowsProxy(ctx)
	case "darwin":
		return m.disableMacProxy(ctx)
	default:
		return m.disableLinuxProxy(ctx)
	}
}

func (m *SystemProxyManager) DisableProxySync() {
	switch m.platform {
	case "win32":
		m.disableWindowsProxySync()
	case "darwin":
		m.disableMacProxySync()
	default:
		m.disableLinuxProxySync()
	}
}

func (m *SystemProxyManager) GetProxyStatus(ctx context.Context) (*SystemProxyStatus, error) {
	switch m.platform {
	case "win32":
		return m.getWindowsProxyStatus(ctx)
	case "darwin":
		return m.getMacProxyStatus(ctx)
	default:
		return m.getLinuxProxyStatus(ctx)
	}
}

func retryProxyOperation(ctx context.Context, host Host, maxRetries int, delay time.Duration, shouldRetry func(error) bool, onRetry func(error, int), fn func() error) error {
	var last error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := fn(); err != nil {
			last = err
			if attempt >= maxRetries || (shouldRetry != nil && !shouldRetry(err)) {
				return err
			}
			if onRetry != nil {
				onRetry(err, attempt+1)
			}
			currentDelay := delay << attempt
			if err := hostSleep(ctx, host, currentDelay); err != nil {
				return err
			}
			continue
		}
		return nil
	}
	return last
}

func isCommandNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "不是内部或外部命令") ||
		strings.Contains(message, "is not recognized") ||
		strings.Contains(message, "command not found") ||
		strings.Contains(message, "系统找不到指定的路径") ||
		strings.Contains(message, "cannot find the path") ||
		strings.Contains(message, "enoent")
}

func proxyPermissionLike(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "access denied") || strings.Contains(message, "permission")
}

func shellQuoteValue(value string) string {
	return strings.ReplaceAll(value, `"`, "")
}

func splitHostPort(value string) (host string, port int, ok bool) {
	if value == "" {
		return "", 0, false
	}
	idx := strings.LastIndex(value, ":")
	if idx <= 0 {
		return "", 0, false
	}
	host = value[:idx]
	var parsed int
	if _, err := fmt.Sscanf(value[idx+1:], "%d", &parsed); err != nil || host == "" || parsed <= 0 || parsed > 65535 {
		return "", 0, false
	}
	// 端口必须整段都是数字；fmt.Sscanf 的前缀语义比 JS parseInt 宽，这里收紧到 splitHostPort 的 Number.isFinite 语义。
	for _, r := range value[idx+1:] {
		if r < '0' || r > '9' {
			return "", 0, false
		}
	}
	return host, parsed, true
}

var errNoOriginalProxy = errors.New("no original proxy snapshot")
