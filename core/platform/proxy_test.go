package platform

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestSystemProxyBypassPureMatrix(t *testing.T) {
	if len(DefaultBypassLan) != len(dedupeStrings(DefaultBypassLan)) {
		t.Fatal("default bypass contains duplicates")
	}
	for _, item := range []string{"10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7", "fe80::/10", "localhost", ".local"} {
		if !stringSliceContains(DefaultBypassLan, item) {
			t.Fatalf("default bypass missing %s", item)
		}
	}
	for _, hostile := range []string{"captive.apple.com", "www.baidu.com", "mobile-bank.psbc.com"} {
		if stringSliceContains(DefaultBypassLan, hostile) {
			t.Fatalf("ordinary website leaked into bypass defaults: %s", hostile)
		}
	}

	skipped := []string{}
	windows := FormatBypassForWindows([]string{
		" 10.0.0.0/8 ", "evil\";injected\"", "a.com;b.com", "a&calc", "a|whoami", "a%PATH%", "intra_net", "<local>", "normal.com", ".local",
	}, func(entry string) { skipped = append(skipped, entry) })
	if strings.Contains(windows, `"`) || strings.Contains(windows, ";b.com") || strings.Contains(windows, "&calc") || strings.Contains(windows, "|whoami") || strings.Contains(windows, "%PATH%") {
		t.Fatalf("hostile token reached Windows registry override: %q", windows)
	}
	for _, part := range skipped {
		if part == "normal.com" || part == "10.0.0.0/8" {
			t.Fatalf("safe input skipped: %q", part)
		}
	}
	if !strings.Contains(windows, "10.*") || !strings.Contains(windows, "normal.com") || !strings.Contains(windows, "<local>") {
		t.Fatalf("windows bypass formatting drifted: %q", windows)
	}

	mac := FormatBypassForMac([]string{" 10.0.0.0/8 ", "fc00::/7", ".local", "10.0.0.0/8"})
	if len(mac) != 3 || mac[0] != "10.0.0.0/8" || mac[1] != "fc00::/7" || mac[2] != ".local" {
		t.Fatalf("mac=%q", mac)
	}
	linux := FormatBypassForLinux([]string{"localhost", " 192.168.0.0/16 ", "localhost"})
	if len(linux) != 2 || linux[0] != "localhost" || linux[1] != "192.168.0.0/16" {
		t.Fatalf("linux=%v", linux)
	}
}

func TestMacOSProxyBypassInjectionUsesArgv(t *testing.T) {
	host := &fakeHost{interfaces: map[string][]NetworkInterfaceAddress{}}
	host.run = func(cmd Command) (string, error) {
		if cmd.File == "networksetup" && len(cmd.Args) > 0 {
			switch cmd.Args[0] {
			case "-getproxybypassdomains":
				return "", nil
			}
		}
		if cmd.Shell != "" {
			switch {
			case strings.Contains(cmd.Shell, "-listallnetworkservices"):
				return "header\nWi-Fi\n", nil
			case strings.Contains(cmd.Shell, "-getwebproxy"), strings.Contains(cmd.Shell, "-getsecurewebproxy"), strings.Contains(cmd.Shell, "-getsocksfirewallproxy"):
				return "Enabled: No\nServer: \nPort: 0\n", nil
			case strings.Contains(cmd.Shell, "-getproxybypassdomains"):
				return "", nil
			}
		}
		return "", nil
	}
	manager, err := NewSystemProxyManager("darwin", host, &memoryProxyMarkers{})
	if err != nil {
		t.Fatal(err)
	}
	err = manager.EnableProxy(context.Background(), "127.0.0.1", 7890, 7891, []string{"evil\"; rm -rf ~\"", "$(whoami)", "`id`"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	usedShellForBypass := false
	for _, cmd := range host.allCommands() {
		if cmd.Shell != "" && strings.Contains(cmd.Shell, "-setproxybypassdomains") {
			usedShellForBypass = true
		}
		if cmd.File == "networksetup" && len(cmd.Args) >= 3 && cmd.Args[0] == "-setproxybypassdomains" {
			found = true
			if cmd.Args[1] != "Wi-Fi" {
				t.Fatalf("service arg=%q", cmd.Args[1])
			}
			joined := strings.Join(cmd.Args[2:], "\x00")
			for _, hostile := range []string{"evil\"; rm -rf ~\"", "$(whoami)", "`id`"} {
				if !strings.Contains(joined, hostile) {
					t.Fatalf("hostile bypass missing as independent argv: %#v", cmd.Args)
				}
			}
		}
	}
	if !found {
		t.Fatalf("no setproxybypassdomains call: %v", commandsText(host.allCommands()))
	}
	if usedShellForBypass {
		t.Fatal("shell used for bypass domains")
	}
}

func TestLinuxProxyBypassInjectionUsesArgvAndRestoreStateMachine(t *testing.T) {
	host := &fakeHost{}
	host.run = func(cmd Command) (string, error) {
		if cmd.File == "gsettings" && len(cmd.Args) >= 3 && cmd.Args[0] == "get" {
			key := cmd.Args[1] + "." + cmd.Args[2]
			switch key {
			case "org.gnome.system.proxy.mode":
				return "'none'\n", nil
			case "org.gnome.system.proxy.ignore-hosts":
				return "['localhost']\n", nil
			case "org.gnome.system.proxy.http.host", "org.gnome.system.proxy.socks.host":
				return "''\n", nil
			case "org.gnome.system.proxy.http.port", "org.gnome.system.proxy.socks.port":
				return "0\n", nil
			}
		}
		return "", nil
	}
	store := &memoryProxyMarkers{}
	manager, err := NewSystemProxyManager("linux", host, store)
	if err != nil {
		t.Fatal(err)
	}
	err = manager.EnableProxy(context.Background(), "127.0.0.1", 7890, 7891, []string{"evil\"; touch /tmp/pwned\"", "`id`", "a;rm -rf /"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, cmd := range host.allCommands() {
		if cmd.Shell != "" && strings.Contains(cmd.Shell, "set org.gnome.system.proxy ignore-hosts") {
			t.Fatalf("shell used for ignore-hosts write: %q", cmd.Shell)
		}
		if cmd.File == "gsettings" && len(cmd.Args) == 4 && cmd.Args[0] == "set" && cmd.Args[2] == "ignore-hosts" {
			found = true
			if !strings.Contains(cmd.Args[3], "evil\"; touch /tmp/pwned\"") || !strings.Contains(cmd.Args[3], "`id`") || !strings.Contains(cmd.Args[3], "a;rm -rf /") {
				t.Fatalf("hostile ignore-hosts not passed literally: %#v", cmd.Args)
			}
		}
	}
	if !found {
		t.Fatalf("no ignore-hosts argv call: %v", commandsText(host.allCommands()))
	}
	marker, err := store.Load()
	if err != nil || marker == nil || marker.OriginalSettings == nil {
		t.Fatalf("marker not written before proxy mutation: %v %#v", err, marker)
	}

	// 恢复必须按 marker 原始快照回写，而不是拍脑袋 mode=none。
	host.commands, host.syncCommands = nil, nil
	original := &SystemProxyStatus{Enabled: true, HTTPProxy: "10.0.0.1:3128"}
	marker.OriginalSettings = original
	_ = store.Save(marker)
	host.run = func(cmd Command) (string, error) { return "", nil }
	manager2, err := NewSystemProxyManager("linux", host, store)
	if err != nil {
		t.Fatal(err)
	}
	manager2.DisableProxySync()
	text := strings.Join(commandsText(host.allCommands()), "\n")
	if !strings.Contains(text, "set org.gnome.system.proxy mode manual") ||
		!strings.Contains(text, "set org.gnome.system.proxy.http host 10.0.0.1") ||
		!strings.Contains(text, "set org.gnome.system.proxy.https host ") {
		t.Fatalf("original proxy snapshot was not restored literally: %s", text)
	}
	if _, err := store.Load(); err == nil {
		t.Fatal("marker survived successful restore")
	}
}

func TestWindowsProxyCommandsAndErrorPropagation(t *testing.T) {
	host := &fakeHost{}
	outputs := map[string]string{
		"ProxyEnable":   "    ProxyEnable    REG_DWORD    0x0\n",
		"ProxyServer":   "    ProxyServer    REG_SZ    \n",
		"ProxyOverride": "    ProxyOverride    REG_SZ    \n",
	}
	host.run = func(cmd Command) (string, error) {
		if cmd.Shell != "" {
			for key, value := range outputs {
				if strings.Contains(cmd.Shell, "/v "+key) {
					return value, nil
				}
			}
		}
		return "", nil
	}
	manager, err := NewSystemProxyManager("win32", host, &memoryProxyMarkers{})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableProxy(context.Background(), "127.0.0.1", 7890, 7891, []string{"10.0.0.0/8", "example.com"}); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(commandsText(host.allCommands()), "\n")
	if !strings.Contains(all, `C:\Windows\System32\reg.exe`) && !strings.Contains(all, `C:/Windows/System32/reg.exe`) {
		t.Fatalf("reg.exe was not resolved as System32 absolute path: %s", all)
	}
	if !strings.Contains(all, "http=127.0.0.1:7890;https=127.0.0.1:7890") {
		t.Fatalf("proxy server string drifted: %s", all)
	}
	if !strings.Contains(all, "10.*;example.com;<local>") {
		t.Fatalf("registry bypass drifted: %s", all)
	}
	if strings.Contains(all, "socks=127.0.0.1") {
		t.Fatalf("Windows registry must not configure socks in system proxy: %s", all)
	}

	// 注册表写入错误必须传播，不能像旧脚本一样吞掉后报告成功。
	failHost := &fakeHost{run: func(cmd Command) (string, error) {
		if strings.Contains(cmd.Shell, "/v ProxyServer") && strings.Contains(cmd.Shell, " add ") {
			return "", errors.New("access denied")
		}
		return "", nil
	}}
	failManager, err := NewSystemProxyManager("win32", failHost, &memoryProxyMarkers{})
	if err != nil {
		t.Fatal(err)
	}
	if err := failManager.EnableProxy(context.Background(), "127.0.0.1", 7890, 7891, nil); err == nil {
		t.Fatal("registry write failure was swallowed")
	}
}

func TestWindowsSyncRestorePreservesMarkerWhenRegistryWriteFails(t *testing.T) {
	store := &memoryProxyMarkers{}
	_ = store.Save(&SystemProxyMarker{OurHostPort: "127.0.0.1:7890", OriginalSettings: &SystemProxyStatus{Enabled: true, HTTPProxy: "10.0.0.1:3128"}})
	host := &fakeHost{runSync: func(cmd Command) (string, error) {
		if strings.Contains(cmd.Shell, "/v ProxyServer") {
			return "", errors.New("registry unavailable")
		}
		return "", nil
	}}
	manager, err := NewSystemProxyManager("win32", host, store)
	if err != nil {
		t.Fatal(err)
	}
	manager.DisableProxySync()
	if _, err := store.Load(); err != nil {
		t.Fatal("registry failure dropped recovery marker")
	}
}

func TestStripSelfPreventsOwnProxyBecomingRestoreSnapshot(t *testing.T) {
	manager, err := NewSystemProxyManager("linux", &fakeHost{}, &memoryProxyMarkers{})
	if err != nil {
		t.Fatal(err)
	}
	if got := manager.stripSelf(nil, "127.0.0.1", 7890); got != nil {
		t.Fatalf("nil=%#v", got)
	}
	self := &SystemProxyStatus{Enabled: true, HTTPProxy: "127.0.0.1:7890", SocksProxy: "127.0.0.1:7891"}
	if got := manager.stripSelf(self, "127.0.0.1", 7890); got != nil {
		t.Fatalf("own proxy persisted: %#v", got)
	}
	other := &SystemProxyStatus{Enabled: true, HTTPProxy: "10.0.0.1:3128"}
	if got := manager.stripSelf(other, "127.0.0.1", 7890); got == nil || got.HTTPProxy != other.HTTPProxy {
		t.Fatalf("foreign proxy stripped: %#v", got)
	}
}
