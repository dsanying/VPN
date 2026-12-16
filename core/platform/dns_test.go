package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDNSMarkerFileStorePreservesOriginalKeyOrderAndEmptyArrays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "system-dns.marker.json")
	store := NewFileDNSMarkerStore(path)
	original := map[string][]string{"Wi-Fi": {}, "USB 10/100/1000 LAN": {"192.168.2.1"}, "Thunderbolt Bridge": {}}
	if err := store.Save(&SystemDNSMarker{
		ControlledIP: ControlledTunDNSIP, Original: original, OriginalOrder: []string{"Wi-Fi", "USB 10/100/1000 LAN", "Thunderbolt Bridge"}, At: 123,
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, `"Wi-Fi":[]`) || strings.Contains(text, `"Wi-Fi":null`) {
		t.Fatalf("empty original array shape drifted: %s", text)
	}
	if strings.Index(text, `"Wi-Fi"`) > strings.Index(text, `"USB 10/100/1000 LAN"`) || strings.Index(text, `"USB 10/100/1000 LAN"`) > strings.Index(text, `"Thunderbolt Bridge"`) {
		t.Fatalf("marker key order not serialized: %s", text)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(loaded.OriginalOrder, "|") != "Wi-Fi|USB 10/100/1000 LAN|Thunderbolt Bridge" {
		t.Fatalf("loaded order=%v", loaded.OriginalOrder)
	}
}

func TestDNSPureParserMatrix(t *testing.T) {
	if IsBootstrapDirectDNSIP(ControlledTunDNSIP) || !IsControlledDNSIPValid(ControlledTunDNSIP) {
		t.Fatal("controlled DNS IP must never be bootstrap-direct")
	}
	for _, ip := range []string{"223.5.5.5", "223.6.6.6", "1.12.12.12", "119.29.29.29", "119.28.28.28", "114.114.114.114"} {
		if !IsBootstrapDirectDNSIP(ip) {
			t.Fatalf("bootstrap list missing %s", ip)
		}
	}
	if got := ParseMacGetDNSServers("There aren't any DNS Servers set on Wi-Fi.\n"); len(got) != 0 {
		t.Fatalf("dhcp mac dns=%v", got)
	}
	if got := ParseMacGetDNSServers("192.168.10.1\nnoise\n2001:db8::1\n"); strings.Join(got, ",") != "192.168.10.1,2001:db8::1" {
		t.Fatalf("mac dns parse=%v", got)
	}
	if got := MacSetDNSArgs("Wi-Fi", nil); strings.Join(got, "|") != "-setdnsservers|Wi-Fi|Empty" {
		t.Fatalf("mac empty args=%v", got)
	}
	win := WinSetDNSCommands(`C:\Windows\System32\netsh.exe`, "Wi-Fi 2", []string{"192.168.1.1", "10.0.0.1"})
	if len(win) != 2 || !strings.Contains(win[0], `name="Wi-Fi 2" static 192.168.1.1 primary validate=no`) || !strings.Contains(win[1], `index=2`) {
		t.Fatalf("win commands=%v", win)
	}
	if got := ParseWinShowDNSServers("Statically Configured DNS Servers: 192.168.1.1\n                          10.0.0.1\n"); strings.Join(got, ",") != "192.168.1.1,10.0.0.1" {
		t.Fatalf("win dns parse=%v", got)
	}
	if got := ParseWinInterfaces("Idx  Met  MTU    State        Name\n---  ---  -----  -----------  -----\n  1   25  1500  connected    Wi-Fi 2\n  2   25  1500  disconnected Ethernet\n  3   25  1500  connected    Loopback Pseudo\n"); len(got) != 1 || got[0] != "Wi-Fi 2" {
		t.Fatalf("win interfaces=%v", got)
	}
	if got := ParseScutilNameservers("resolver #1\n  nameserver[0] : 192.168.1.1\n  nameserver[1] : 8.8.8.8\nresolver #2\n  nameserver[0] : 192.168.1.1\n"); strings.Join(got, ",") != "192.168.1.1,8.8.8.8" {
		t.Fatalf("scutil=%v", got)
	}
	if got := PickLanResolverIP([]string{"8.8.8.8", "1.1.1.1", "192.168.10.1", "10.0.0.1"}, ControlledTunDNSIP); got != "192.168.10.1" {
		t.Fatalf("lan resolver=%q", got)
	}
	current := map[string][]string{"Wi-Fi": {ControlledTunDNSIP}, "USB": {"192.168.2.1"}, "Gone": {}}
	existing := map[string][]string{"Wi-Fi": {"192.168.1.1"}, "Old": {"10.0.0.1"}}
	original := ComputeOriginalToSave(current, ControlledTunDNSIP, existing)
	if original["Wi-Fi"][0] != "192.168.1.1" || original["USB"][0] != "192.168.2.1" || len(original["Gone"]) != 0 {
		t.Fatalf("original=%#v", original)
	}
	links := ParseResolvectlLinks("Global: 1.1.1.1\nLink 2 (eno1): 192.168.10.1 240e:37a::1\nLink 9 (tun0):\n")
	if len(links) != 2 || links[0].Name != "eno1" || len(links[1].Values) != 0 {
		t.Fatalf("resolvectl links=%#v", links)
	}
	if got := ResolvectlLinkValues("Link 9 (tun0): 8.8.8.8\n", "tun0"); len(got) != 1 || got[0] != ControlledTunDNSIP {
		t.Fatalf("link values=%v", got)
	}
	ifaces := map[string][]NetworkInterfaceAddress{
		"lo":   {{Address: "127.0.0.1", Family: "IPv4", Internal: true}},
		"eno1": {{Address: "192.168.10.20", Family: "IPv4"}},
		"tun0": {{Address: "172.19.0.1", Family: "IPv4"}},
	}
	if got := PickTunInterfaceByAddress(ifaces, "172.19.0.1/30"); got != "tun0" {
		t.Fatalf("tun=%q", got)
	}
	ifaces["tun1"] = []NetworkInterfaceAddress{{Address: "172.19.0.1", Family: "IPv4"}}
	if got := PickTunInterfaceByAddress(ifaces, "172.19.0.1"); got != "" {
		t.Fatalf("same-address multi-interface must fail closed, got %q", got)
	}
}

func dnsMacFixture() (*fakeHost, *memoryDNSMarkers) {
	host := &fakeHost{}
	host.run = func(cmd Command) (string, error) {
		if cmd.Shell != "" {
			switch {
			case strings.Contains(cmd.Shell, "-listallnetworkservices"):
				return "header\nWi-Fi\nUSB 10/100/1000 LAN\nThunderbolt Bridge\nBluetooth PAN\n", nil
			case strings.Contains(cmd.Shell, "-listallhardwareports"):
				return "Hardware Port: Wi-Fi\nDevice: en0\n\nHardware Port: USB 10/100/1000 LAN\nDevice: en5\n\nHardware Port: Thunderbolt Bridge\nDevice: bridge0\n", nil
			case strings.Contains(cmd.Shell, "ifconfig -a"):
				return "en0: flags=8863<UP>\n\tstatus: active\nen5: flags=8863<UP>\n", nil
			case strings.Contains(cmd.Shell, "scutil --dns"):
				return "resolver #1\n  nameserver[0] : 192.168.10.1\n", nil
			case strings.Contains(cmd.Shell, "netstat -rn -f inet"):
				return "Routing tables\nInternet:\nDestination Gateway Flags Netif\ndefault 192.168.10.1 UGScg en0\n", nil
			}
		}
		if cmd.File == "networksetup" && len(cmd.Args) >= 2 && cmd.Args[0] == "-getdnsservers" {
			return "There aren't any DNS Servers set on " + cmd.Args[1] + ".\n", nil
		}
		if cmd.File == "ipconfig" {
			return "lease_time (uint32): 3600\ndomain_name_server (ip_mult): {192.168.10.1, 10.0.0.1}\n", nil
		}
		return "", nil
	}
	return host, &memoryDNSMarkers{}
}

func TestMacDNSSetTakeoverAndRestoreCommands(t *testing.T) {
	host, store := dnsMacFixture()
	manager := NewSystemDNSManager("darwin", host, store)
	if err := manager.SetDNS(context.Background(), SetDNSOptions{}); err != nil {
		t.Fatal(err)
	}
	foundSet := false
	for _, cmd := range host.allCommands() {
		if cmd.File == "networksetup" && strings.Join(cmd.Args, "|") == "-setdnsservers|Wi-Fi|"+ControlledTunDNSIP {
			foundSet = true
		}
		if cmd.File == "networksetup" && len(cmd.Args) > 1 && cmd.Args[0] == "-setdnsservers" && cmd.Args[1] != "Wi-Fi" {
			t.Fatalf("inactive/bluetooth service was hijacked: %#v", cmd.Args)
		}
	}
	if !foundSet {
		t.Fatalf("controlled DNS not applied: %v", commandsText(host.allCommands()))
	}
	marker, err := store.Load()
	if err != nil || marker == nil || len(marker.Original["Wi-Fi"]) != 0 {
		t.Fatalf("marker=%#v err=%v", marker, err)
	}

	host.commands, host.syncCommands = nil, nil
	if err := manager.RestoreDNS(context.Background()); err != nil {
		t.Fatal(err)
	}
	foundEmpty := false
	for _, cmd := range host.allCommands() {
		if cmd.File == "networksetup" && strings.Join(cmd.Args, "|") == "-setdnsservers|Wi-Fi|Empty" {
			foundEmpty = true
		}
	}
	if !foundEmpty {
		t.Fatalf("original empty DNS was not restored: %v", commandsText(host.allCommands()))
	}
	if _, err := store.Load(); err == nil {
		t.Fatal("marker survived successful restore")
	}
}

func TestDNSReconcilePreservesGoneOriginalAndAppliesOnlyUncontrolled(t *testing.T) {
	host, store := dnsMacFixture()
	_ = store.Save(&SystemDNSMarker{
		ControlledIP:  ControlledTunDNSIP,
		Original:      map[string][]string{"Wi-Fi": {"192.168.1.1"}, "Gone": {"10.0.0.1"}, "Thunderbolt Bridge": {}},
		OriginalOrder: []string{"Wi-Fi", "Gone", "Thunderbolt Bridge"},
	})
	host.run = func(cmd Command) (string, error) {
		if cmd.Shell != "" {
			switch {
			case strings.Contains(cmd.Shell, "-listallnetworkservices"):
				return "header\nWi-Fi\nThunderbolt Bridge\n", nil
			case strings.Contains(cmd.Shell, "-listallhardwareports"):
				return "Hardware Port: Wi-Fi\nDevice: en0\n\nHardware Port: Thunderbolt Bridge\nDevice: bridge0\n", nil
			case strings.Contains(cmd.Shell, "ifconfig -a"):
				return "en0: flags=1\n\tstatus: active\nbridge0: flags=1\n\tstatus: active\n", nil
			}
		}
		if cmd.File == "networksetup" && len(cmd.Args) >= 2 && cmd.Args[0] == "-getdnsservers" {
			if cmd.Args[1] == "Wi-Fi" {
				return ControlledTunDNSIP + "\n", nil
			}
			return "There aren't any DNS Servers set on " + cmd.Args[1] + ".\n", nil
		}
		return "", nil
	}
	manager := NewSystemDNSManager("darwin", host, store)
	if err := manager.ReconcileDNS(context.Background()); err != nil {
		t.Fatal(err)
	}
	applied := []string{}
	for _, cmd := range host.allCommands() {
		if cmd.File == "networksetup" && len(cmd.Args) >= 2 && cmd.Args[0] == "-setdnsservers" {
			applied = append(applied, cmd.Args[1])
		}
	}
	if len(applied) != 1 || applied[0] != "Thunderbolt Bridge" {
		t.Fatalf("applied=%v commands=%v", applied, commandsText(host.allCommands()))
	}
	marker, _ := store.Load()
	if marker.Original["Gone"][0] != "10.0.0.1" || marker.Original["Wi-Fi"][0] != "192.168.1.1" {
		t.Fatalf("reconcile overwrote prior originals: %#v", marker.Original)
	}
}

func TestDNSSyncRestorePrefersMarkerAcrossSessions(t *testing.T) {
	host, store := dnsMacFixture()
	_ = store.Save(&SystemDNSMarker{
		ControlledIP: ControlledTunDNSIP,
		Original:     map[string][]string{"Wi-Fi": {"192.168.1.1"}},
	})
	manager := NewSystemDNSManager("darwin", host, store)
	manager.originalDNS = map[string][]string{"MemoryOnly": {"10.0.0.1"}}
	manager.RestoreDNSSync()
	for _, cmd := range host.syncCommands {
		if cmd.File == "networksetup" && len(cmd.Args) > 1 && cmd.Args[1] == "MemoryOnly" {
			t.Fatal("sync restore used memory instead of marker across sessions")
		}
	}
	found := false
	for _, cmd := range host.syncCommands {
		if cmd.File == "networksetup" && strings.Join(cmd.Args, "|") == "-setdnsservers|Wi-Fi|192.168.1.1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("marker original not restored: %v", commandsText(host.syncCommands))
	}
}

func linuxDNSHost() *fakeHost {
	host := &fakeHost{interfaces: map[string][]NetworkInterfaceAddress{
		"lo":   {{Address: "127.0.0.1", Family: "IPv4", Internal: true}},
		"eno1": {{Address: "192.168.10.20", Family: "IPv4"}},
		"tun0": {{Address: "172.19.0.1", Family: "IPv4"}},
	}}
	host.run = func(cmd Command) (string, error) {
		if cmd.File != "resolvectl" {
			return "", nil
		}
		args := strings.Join(cmd.Args, " ")
		switch args {
		case "dns":
			return "Link 2 (eno1): 192.168.10.1\n", nil
		case "dns tun0":
			return "Link 9 (tun0):\n", nil
		case "revert tun0", "dns tun0 " + ControlledTunDNSIP, "domain tun0 ~.":
			return "", nil
		}
		return "", nil
	}
	return host
}

func TestLinuxDNSHappyPathCommandsAndMarkerIdentity(t *testing.T) {
	host := linuxDNSHost()
	store := &memoryDNSMarkers{}
	manager := NewSystemDNSManager("linux", host, store)
	if err := manager.SetDNS(context.Background(), SetDNSOptions{TunInet4Address: "172.19.0.1"}); err != nil {
		t.Fatal(err)
	}
	text := strings.Join(commandsText(host.allCommands()), "\n")
	if !strings.Contains(text, "argv:resolvectl dns tun0 "+ControlledTunDNSIP) || !strings.Contains(text, "argv:resolvectl domain tun0 ~.") {
		t.Fatalf("takeover commands missing: %s", text)
	}
	if strings.Index(text, "argv:resolvectl revert tun0") > strings.Index(text, "argv:resolvectl dns tun0") {
		t.Fatalf("writable probe must precede mutation: %s", text)
	}
	marker, err := store.Load()
	if err != nil || marker.TunInet4Address != "172.19.0.1" || marker.Original["tun0"] == nil || len(marker.Original["tun0"]) != 0 {
		t.Fatalf("marker=%#v err=%v", marker, err)
	}
}

func TestMacDNSRetrySemantics(t *testing.T) {
	newHost := func(failures int, err error) (*fakeHost, *int) {
		host, _ := dnsMacFixture()
		applyCalls := 0
		base := host.run
		host.run = func(cmd Command) (string, error) {
			if cmd.File == "networksetup" && len(cmd.Args) > 0 && cmd.Args[0] == "-setdnsservers" && stringSliceContains(cmd.Args, ControlledTunDNSIP) {
				applyCalls++
				if applyCalls <= failures {
					return "", err
				}
				return "", nil
			}
			return base(cmd)
		}
		return host, &applyCalls
	}

	t.Run("transient failure retries initial plus two retries", func(t *testing.T) {
		host, calls := newHost(2, errors.New("networksetup busy"))
		manager := NewSystemDNSManager("darwin", host, &memoryDNSMarkers{})
		_ = manager.SetDNS(context.Background(), SetDNSOptions{})
		if *calls != 3 {
			t.Fatalf("apply calls=%d", *calls)
		}
	})

	t.Run("permission failure is not retried", func(t *testing.T) {
		host, calls := newHost(10, errors.New("permission denied"))
		manager := NewSystemDNSManager("darwin", host, &memoryDNSMarkers{})
		_ = manager.SetDNS(context.Background(), SetDNSOptions{})
		if *calls != 1 {
			t.Fatalf("permission apply calls=%d", *calls)
		}
	})
}

func TestLinuxDNSFailClosedDegradations(t *testing.T) {
	t.Run("missing resolvectl leaves no marker and writes nothing", func(t *testing.T) {
		host := linuxDNSHost()
		host.run = func(cmd Command) (string, error) {
			return "", errors.New("spawn resolvectl ENOENT")
		}
		store := &memoryDNSMarkers{}
		manager := NewSystemDNSManager("linux", host, store)
		_ = manager.SetDNS(context.Background(), SetDNSOptions{TunInet4Address: "172.19.0.1"})
		if _, err := store.Load(); err == nil {
			t.Fatal("missing resolvectl left marker")
		}
		for _, cmd := range host.allCommands() {
			if len(cmd.Args) > 0 && cmd.Args[0] != "dns" {
				t.Fatalf("write attempted after missing resolvectl: %#v", cmd.Args)
			}
		}
	})

	t.Run("polkit probe failure leaves no stuck marker", func(t *testing.T) {
		host := linuxDNSHost()
		host.run = func(cmd Command) (string, error) {
			args := strings.Join(cmd.Args, " ")
			if args == "dns" {
				return "Link 2 (eno1): 192.168.10.1\n", nil
			}
			if args == "revert tun0" {
				return "", errors.New("Interactive authentication required.")
			}
			return "", nil
		}
		store := &memoryDNSMarkers{}
		manager := NewSystemDNSManager("linux", host, store)
		_ = manager.SetDNS(context.Background(), SetDNSOptions{TunInet4Address: "172.19.0.1"})
		if _, err := store.Load(); err == nil {
			t.Fatal("polkit failure left stuck marker")
		}
		if strings.Contains(strings.Join(commandsText(host.allCommands()), "\n"), "dns tun0 "+ControlledTunDNSIP) {
			t.Fatal("mutation attempted after authorization failure")
		}
	})

	t.Run("missing address never guesses by tun name", func(t *testing.T) {
		host := linuxDNSHost()
		store := &memoryDNSMarkers{}
		manager := NewSystemDNSManager("linux", host, store)
		_ = manager.SetDNS(context.Background(), SetDNSOptions{})
		for _, cmd := range host.allCommands() {
			t.Fatalf("command issued without tun address identity: %#v", cmd)
		}
	})
}

func TestLinuxDNSRestoreOnlyRevertsOwnedControlledLink(t *testing.T) {
	newFixture := func(dnsOnTun string) (*fakeHost, *memoryDNSMarkers, *SystemDNSManager) {
		host := linuxDNSHost()
		host.run = func(cmd Command) (string, error) {
			args := strings.Join(cmd.Args, " ")
			if args == "dns tun0" {
				return "Link 9 (tun0): " + dnsOnTun + "\n", nil
			}
			return "", nil
		}
		store := &memoryDNSMarkers{}
		_ = store.Save(&SystemDNSMarker{ControlledIP: ControlledTunDNSIP, Original: map[string][]string{"tun0": {}}, TunInet4Address: "172.19.0.1"})
		return host, store, NewSystemDNSManager("linux", host, store)
	}

	t.Run("foreign link with same address is never reverted", func(t *testing.T) {
		host, store, manager := newFixture("1.1.1.1")
		_ = manager.RestoreDNS(context.Background())
		if strings.Contains(strings.Join(commandsText(host.allCommands()), "\n"), "revert tun0") {
			t.Fatal("foreign tun link was reverted")
		}
		if _, err := store.Load(); err == nil {
			t.Fatal("foreign-link marker should be cleared as not ours")
		}
	})

	t.Run("controlled link is reverted and marker cleared", func(t *testing.T) {
		host, store, manager := newFixture(ControlledTunDNSIP)
		_ = manager.RestoreDNS(context.Background())
		if !strings.Contains(strings.Join(commandsText(host.allCommands()), "\n"), "argv:resolvectl revert tun0") {
			t.Fatalf("owned link not reverted: %v", commandsText(host.allCommands()))
		}
		if _, err := store.Load(); err == nil {
			t.Fatal("marker survived successful owned-link restore")
		}
	})
}

func TestLinuxLANResolverReadsPhysicalLinksOnly(t *testing.T) {
	host := linuxDNSHost()
	host.run = func(cmd Command) (string, error) {
		if strings.Join(cmd.Args, " ") == "dns" {
			return "Link 2 (eno1): 192.168.10.1\nLink 9 (tun0): 8.8.8.8\n", nil
		}
		return "", nil
	}
	manager := NewSystemDNSManager("linux", host, &memoryDNSMarkers{})
	manager.tunInterface = "tun0"
	if got := manager.GetLanResolverForDNS(context.Background()); got != "192.168.10.1" {
		t.Fatalf("lan resolver=%q", got)
	}
}
