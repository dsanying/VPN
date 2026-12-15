package subscription

import (
	"fmt"
	"strconv"
	"strings"
)

// singbox-subscription-parser.ts 的 Go 移植。

var singboxSupportedTypes = map[string]bool{
	"shadowsocks": true, "vless": true, "trojan": true, "hysteria2": true,
	"naive": true, "vmess": true, "tuic": true, "anytls": true, "snell": true,
	"socks": true, "http": true, "ssh": true,
}

var singboxSupportedTransports = map[string]bool{"ws": true, "grpc": true, "http": true, "httpupgrade": true}

var singboxInternalTypes = map[string]bool{"direct": true, "block": true, "dns": true, "selector": true, "urltest": true}

type LogEntry struct {
	Level   string `json:"level"`
	Message string `json:"message"`
	Source  string `json:"source"`
}

type ParseLog struct {
	Entries []LogEntry
}

// add：nil receiver 安全（no-op）——调用方不传日志面时解析不因此而 panic。
func (l *ParseLog) add(level, message, source string) {
	if l == nil {
		return
	}
	l.Entries = append(l.Entries, LogEntry{level, message, source})
}

// mapGet：outbound map 取键（输助：TS 的对象属性访问）。
func mapGet(m map[string]any, key string) any {
	if m == nil {
		return nil
	}
	return m[key]
}

func mapGetStr(m map[string]any, key string) (string, bool) {
	v := mapGet(m, key)
	if v == nil {
		return "", false
	}
	return asStr(v)
}

func mapGetMap(m map[string]any, key string) map[string]any {
	if v, ok := objOf(mapGet(m, key)); ok {
		return v
	}
	return nil
}

func mapGetArr(m map[string]any, key string) []any {
	if v, ok := mapGet(m, key).([]any); ok {
		return v
	}
	return nil
}

// ParseSingboxOutbounds：忠实移植。log 收集三类聚合 warn + snell/per-node warn。
func ParseSingboxOutbounds(outbounds []any, subscriptionID string, log *ParseLog) []*ServerConfig {
	var servers []*ServerConfig
	now := nowISO()

	skipByType := map[string]int{}
	missingFields := 0
	skipByTransport := map[string]int{}
	// insertion order tracking for stable warn text
	var typeOrder, transportOrder []string

	for _, obRaw := range outbounds {
		ob, ok := objOf(obRaw)
		if !ok {
			continue
		}
		obType, _ := mapGetStr(ob, "type")
		if !singboxSupportedTypes[obType] {
			if !singboxInternalTypes[obType] {
				if _, seen := skipByType[obType]; !seen {
					typeOrder = append(typeOrder, obType)
				}
				skipByType[obType]++
			}
			continue
		}
		// effectivePort：server_port ?? server_ports[0] 低位
		var effectivePort float64
		hasPort := false
		if v, ok := asNum(mapGet(ob, "server_port")); ok {
			effectivePort = v
			hasPort = true
		} else if ports := mapGetArr(ob, "server_ports"); len(ports) > 0 {
			if s, ok := ports[0].(string); ok {
				low := strings.SplitN(s, ":", 2)[0]
				if n, err := strconv.Atoi(low); err == nil {
					effectivePort = float64(n)
					hasPort = true
				}
			}
		}
		server, _ := mapGetStr(ob, "server")
		if server == "" || !hasPort || effectivePort == 0 {
			missingFields++
			continue
		}
		transport := mapGetMap(ob, "transport")
		tType, _ := mapGetStr(transport, "type")
		if tType != "" && !singboxSupportedTransports[tType] {
			if _, seen := skipByTransport[tType]; !seen {
				transportOrder = append(transportOrder, tType)
			}
			skipByTransport[tType]++
			continue
		}

		tag, _ := mapGetStr(ob, "tag")
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.add("warn", fmt.Sprintf("解析 sing-box outbound \"%s\" 失败: %v", tag, r), "Subscription")
				}
			}()
			name := tag
			if name == "" {
				name = fmt.Sprintf("%s:%s", server, formatJSNumber(effectivePort))
			}
			base := &ServerConfig{
				ID: newUUIDv4(), Name: name, Address: server, Port: effectivePort,
				SubscriptionID: new(subscriptionID),
				CreatedAt:      new(now), UpdatedAt: new(now),
			}
			if pe := mapGet(ob, "packet_encoding"); pe != nil {
				if s, ok := asStr(pe); ok {
					base.PacketEncoding = new(s)
				}
			}

			// TLS / Reality
			tls := mapGetMap(ob, "tls")
			if tls != nil {
				enabledRaw := mapGet(tls, "enabled")
				enabledFalse := false
				if b, ok := enabledRaw.(bool); ok && !b {
					enabledFalse = true
				}
				if !enabledFalse {
					reality := mapGetMap(tls, "reality")
					realityEnabled := false
					if b, ok := mapGet(reality, "enabled").(bool); ok && b {
						realityEnabled = true
					}
					publicKey, pkOk := mapGetStr(reality, "public_key")
					hasReality := realityEnabled && pkOk && publicKey != ""
					if hasReality {
						base.Security = new("reality")
					} else {
						base.Security = new("tls")
					}
					ts := &TLSSettings{}
					if sn, ok := mapGetStr(tls, "server_name"); ok {
						ts.ServerName = new(sn)
					}
					insecure := false
					if b, ok := mapGet(tls, "insecure").(bool); ok {
						insecure = b
					}
					ts.AllowInsecure = new(insecure)
					if alpnRaw := mapGetArr(tls, "alpn"); alpnRaw != nil {
						var alpn []string
						for _, x := range alpnRaw {
							if s, ok := asStr(x); ok {
								alpn = append(alpn, s)
							}
						}
						if alpn != nil {
							ts.Alpn = alpn
						}
					}
					if fp, ok := mapGetStr(mapGetMap(tls, "utls"), "fingerprint"); ok {
						ts.Fingerprint = new(fp)
					}
					if b, ok := mapGet(mapGetMap(tls, "ech"), "enabled").(bool); ok && b {
						ts.ECH = new(true)
					}
					if b, ok := mapGet(tls, "fragment").(bool); ok && b {
						ts.Fragment = new(true)
					}
					base.TLSSettings = ts
					if hasReality {
						rs := &RealitySettings{PublicKey: publicKey}
						if sid, ok := mapGetStr(reality, "short_id"); ok {
							rs.ShortID = new(sid)
						}
						base.RealitySettings = rs
					}
				}
			}

			// Transport
			if tType != "" {
				base.Network = new(tType)
				if tType == "ws" || tType == "httpupgrade" {
					headers := map[string]string{}
					hasHeaders := false
					if h := mapGetMap(transport, "headers"); h != nil {
						for k, v := range h {
							if arr, ok := v.([]any); ok {
								var parts []string
								for _, x := range arr {
									if s, ok := asStr(x); ok {
										parts = append(parts, s)
									}
								}
								headers[k] = strings.Join(parts, ", ")
							} else if s, ok := asStr(v); ok {
								headers[k] = s
							}
							hasHeaders = true
						}
					}
					if hv := mapGet(transport, "host"); hv != nil {
						if s, ok := hv.(string); ok {
							headers["Host"] = s
							hasHeaders = true
						}
					}
					ws := &WebSocketSettings{}
					if p, ok := mapGetStr(transport, "path"); ok {
						ws.Path = new(p)
					}
					if hasHeaders {
						ws.Headers = headers
					} else {
						ws.Headers = map[string]string{}
					}
					base.WSSettings = ws
				} else if tType == "grpc" {
					gs := &GrpcSettings{}
					if sn, ok := mapGetStr(transport, "service_name"); ok {
						gs.ServiceName = new(sn)
					}
					base.GRPCSettings = gs
				} else if tType == "http" {
					hs := &HTTPSettings{}
					if p, ok := mapGetStr(transport, "path"); ok {
						hs.Path = new(p)
					}
					if hv := mapGet(transport, "host"); hv != nil {
						if s, ok := hv.(string); ok {
							hs.Host = []string{s}
						} else if arr, ok := hv.([]any); ok {
							var hosts []string
							for _, x := range arr {
								if s, ok := asStr(x); ok {
									hosts = append(hosts, s)
								}
							}
							if hosts != nil {
								hs.Host = hosts
							}
						}
					}
					if m, ok := mapGetStr(transport, "method"); ok {
						hs.Method = new(m)
					}
					if h := mapGetMap(transport, "headers"); h != nil {
						normalized := map[string][]string{}
						for k, v := range h {
							if arr, ok := v.([]any); ok {
								var parts []string
								for _, x := range arr {
									if s, ok := asStr(x); ok {
										parts = append(parts, s)
									}
								}
								normalized[k] = parts
							} else if s, ok := asStr(v); ok {
								normalized[k] = []string{s}
							}
						}
						hs.Headers = normalized
					}
					base.HTTPSettings = hs
				}
			}

			// Multiplex
			mux := mapGetMap(ob, "multiplex")
			if mux != nil {
				if b, ok := mapGet(mux, "enabled").(bool); ok && b {
					proto, _ := mapGetStr(mux, "protocol")
					if proto != "smux" && proto != "yamux" && proto != "h2mux" {
						proto = "h2mux"
					}
					ms := &MultiplexSettings{Enabled: true, Protocol: proto}
					if n, ok := asNum(mapGet(mux, "max_connections")); ok {
						ms.MaxConnections = new(n)
					}
					if n, ok := asNum(mapGet(mux, "min_streams")); ok {
						ms.MinStreams = new(n)
					}
					if b, ok := mapGet(mux, "padding").(bool); ok {
						ms.Padding = new(b)
					}
					base.MultiplexSettings = ms
				}
			}

			switch obType {
			case "shadowsocks":
				base.Protocol = "shadowsocks"
				method, _ := mapGetStr(ob, "method")
				if method == "" {
					method = "aes-256-gcm"
				}
				password, _ := mapGetStr(ob, "password")
				ss := &ShadowsocksSettings{Method: method, Password: password}
				if p, ok := mapGetStr(ob, "plugin"); ok {
					ss.Plugin = new(p)
				}
				if p, ok := mapGetStr(ob, "plugin_opts"); ok {
					ss.PluginOptions = new(p)
				}
				base.ShadowsocksSettings = ss
				servers = append(servers, base)
			case "vless":
				base.Protocol = "vless"
				uuid, _ := mapGetStr(ob, "uuid")
				base.UUID = new(uuid)
				if f, ok := mapGetStr(ob, "flow"); ok {
					base.Flow = new(f)
				}
				servers = append(servers, base)
			case "trojan":
				base.Protocol = "trojan"
				password, _ := mapGetStr(ob, "password")
				base.Password = new(password)
				servers = append(servers, base)
			case "hysteria2":
				base.Protocol = "hysteria2"
				password, _ := mapGetStr(ob, "password")
				base.Password = new(password)
				base.Security = new("tls")
				hy2 := &Hysteria2Settings{}
				hy2Has := false
				obfs := mapGetMap(ob, "obfs")
				obfsType, _ := mapGetStr(obfs, "type")
				obfsPw, _ := mapGetStr(obfs, "password")
				if obfsType == "salamander" && obfsPw != "" {
					hy2.Obfs = &Hysteria2ObfsSettings{Type: "salamander", Password: obfsPw}
					hy2Has = true
				}
				if ports := mapGetArr(ob, "server_ports"); len(ports) > 0 {
					var parts []string
					for _, x := range ports {
						if s, ok := asStr(x); ok {
							parts = append(parts, s)
						}
					}
					hy2.ServerPorts = new(strings.Join(parts, ","))
					hy2Has = true
					if hi, ok := mapGetStr(ob, "hop_interval"); ok && hi != "" {
						hy2.HopInterval = new(hi)
					}
				}
				if b, ok := mapGet(ob, "disable_chrome_parrot").(bool); ok && b {
					hy2.DisableChromeParrot = new(true)
					hy2Has = true
				}
				if hy2Has {
					base.Hysteria2Settings = hy2
				}
				servers = append(servers, base)
			case "naive":
				base.Protocol = "naive"
				username, _ := mapGetStr(ob, "username")
				password, _ := mapGetStr(ob, "password")
				base.Username = new(username)
				base.Password = new(password)
				if b, ok := mapGet(ob, "quic").(bool); ok && b {
					base.NaiveSettings = &NaiveSettings{UseHTTP3: true}
				}
				servers = append(servers, base)
			case "vmess":
				base.Protocol = "vmess"
				uuid, _ := mapGetStr(ob, "uuid")
				base.UUID = new(uuid)
				if n, ok := asNum(mapGet(ob, "alter_id")); ok {
					base.AlterID = new(n)
				}
				if s, ok := mapGetStr(ob, "security"); ok {
					base.VmessSecurity = new(s)
				}
				servers = append(servers, base)
			case "tuic":
				base.Protocol = "tuic"
				uuid, _ := mapGetStr(ob, "uuid")
				password, _ := mapGetStr(ob, "password")
				base.UUID = new(uuid)
				base.Password = new(password)
				ts := &TuicSettings{}
				tsHas := false
				if s, ok := mapGetStr(ob, "congestion_control"); ok && s != "" {
					ts.CongestionControl = new(s)
					tsHas = true
				}
				if s, ok := mapGetStr(ob, "udp_relay_mode"); ok && s != "" {
					ts.UDPRelayMode = new(s)
					tsHas = true
				}
				if v := mapGet(ob, "zero_rtt_handshake"); v != nil {
					if b, ok := v.(bool); ok {
						ts.ZeroRTTHandshake = new(b)
						tsHas = true
					}
				}
				if hb := normalizeDuration(mapGet(ob, "heartbeat")); hb != nil {
					ts.Heartbeat = hb
					tsHas = true
				}
				if tsHas {
					base.TuicSettings = ts
				}
				servers = append(servers, base)
			case "anytls":
				base.Protocol = "anytls"
				password, _ := mapGetStr(ob, "password")
				base.Password = new(password)
				as := &AnyTLSSettings{}
				asHas := false
				if s, ok := mapGetStr(ob, "idle_session_check_interval"); ok && s != "" {
					as.IdleSessionCheckInterval = new(s)
					asHas = true
				}
				if s, ok := mapGetStr(ob, "idle_session_timeout"); ok && s != "" {
					as.IdleSessionTimeout = new(s)
					asHas = true
				}
				if v := mapGet(ob, "min_idle_session"); v != nil {
					if n, ok := asNum(v); ok {
						as.MinIdleSession = new(n)
						asHas = true
					}
				}
				if asHas {
					base.AnyTLSSettings = as
				}
				servers = append(servers, base)
			case "socks":
				base.Protocol = "socks"
				if s, ok := mapGetStr(ob, "username"); ok {
					base.Username = new(s)
				}
				if s, ok := mapGetStr(ob, "password"); ok {
					base.Password = new(s)
				}
				servers = append(servers, base)
			case "http":
				base.Protocol = "http"
				if s, ok := mapGetStr(ob, "username"); ok {
					base.Username = new(s)
				}
				if s, ok := mapGetStr(ob, "password"); ok {
					base.Password = new(s)
				}
				servers = append(servers, base)
			case "ssh":
				base.Protocol = "ssh"
				base.Network = new("tcp")
				base.Security = new("none")
				ssh := &SSHSettings{}
				sshHas := false
				if s, ok := mapGetStr(ob, "user"); ok && s != "" {
					ssh.User = new(s)
					sshHas = true
				}
				if s, ok := mapGetStr(ob, "password"); ok && s != "" {
					ssh.Password = new(s)
					sshHas = true
				}
				if s, ok := mapGetStr(ob, "private_key"); ok && s != "" {
					ssh.PrivateKey = new(s)
					sshHas = true
				}
				if s, ok := mapGetStr(ob, "private_key_passphrase"); ok && s != "" {
					ssh.PrivateKeyPassphrase = new(s)
					sshHas = true
				}
				if arr := mapGetArr(ob, "host_key"); len(arr) > 0 {
					ssh.HostKey = anyArrToStrArr(arr)
					sshHas = true
				}
				if arr := mapGetArr(ob, "host_key_algorithms"); len(arr) > 0 {
					ssh.HostKeyAlgorithms = anyArrToStrArr(arr)
					sshHas = true
				}
				if s, ok := mapGetStr(ob, "client_version"); ok && s != "" {
					ssh.ClientVersion = new(s)
					sshHas = true
				}
				if arr := mapGetArr(ob, "cipher"); len(arr) > 0 {
					ssh.Cipher = anyArrToStrArr(arr)
					sshHas = true
				}
				if arr := mapGetArr(ob, "mac"); len(arr) > 0 {
					ssh.Mac = anyArrToStrArr(arr)
					sshHas = true
				}
				if arr := mapGetArr(ob, "kex_algorithm"); len(arr) > 0 {
					ssh.KexAlgorithm = anyArrToStrArr(arr)
					sshHas = true
				}
				if sshHas {
					base.SSHSettings = ssh
				}
				servers = append(servers, base)
			case "snell":
				version, hasVersion := asNum(mapGet(ob, "version"))
				if !hasVersion || (version != 4 && version != 6) {
					vdesc := "(缺失)"
					if hasVersion {
						vdesc = formatJSNumber(version)
					}
					log.add("warn", fmt.Sprintf("跳过 snell outbound \"%s\"：版本 %s 不受支持（sing-box 仅支持 4/6）", tag, vdesc), "Subscription")
					return
				}
				psk, _ := mapGetStr(ob, "psk")
				if strings.TrimSpace(psk) == "" {
					log.add("warn", fmt.Sprintf("跳过 snell outbound \"%s\"：缺 psk", tag), "Subscription")
					return
				}
				snell := &SnellSettings{Version: version}
				obfsMode, _ := mapGetStr(ob, "obfs_mode")
				if version == 4 && obfsMode == "http" {
					snell.ObfsMode = new("http")
					if h, ok := mapGetStr(ob, "obfs_host"); ok && h != "" {
						snell.ObfsHost = new(h)
					}
				}
				if version == 6 {
					if mode, ok := mapGetStr(ob, "mode"); ok && (mode == "unshaped" || mode == "unsafe-raw") {
						snell.Mode = new(mode)
					}
				}
				if b, ok := mapGet(ob, "reuse").(bool); ok && b {
					snell.Reuse = new(true)
				}
				if n, ok := mapGetStr(ob, "network"); ok && (n == "tcp" || n == "udp") {
					snell.Network = new(n)
				}
				if uk, ok := mapGetStr(ob, "userkey"); ok && uk != "" {
					snell.Userkey = new(uk)
				}
				base.Protocol = "snell"
				base.Password = new(psk)
				base.SnellSettings = snell
				servers = append(servers, base)
			}
		}()
	}

	if len(skipByType) > 0 {
		var parts []string
		for _, t := range typeOrder {
			parts = append(parts, fmt.Sprintf("%s(%d)", t, skipByType[t]))
		}
		log.add("warn", fmt.Sprintf("跳过不支持的 outbound 类型: %s", strings.Join(parts, ", ")), "Subscription")
	}
	if len(skipByTransport) > 0 {
		var parts []string
		for _, t := range transportOrder {
			parts = append(parts, fmt.Sprintf("%s(%d)", t, skipByTransport[t]))
		}
		log.add("warn", fmt.Sprintf("跳过不支持的传输层类型: %s", strings.Join(parts, ", ")), "Subscription")
	}
	if missingFields > 0 {
		log.add("warn", fmt.Sprintf("跳过 %d 个缺 server/port 的 outbound", missingFields), "Subscription")
	}
	return servers
}

func anyArrToStrArr(arr []any) []string {
	var out []string
	for _, x := range arr {
		if s, ok := asStr(x); ok {
			out = append(out, s)
		}
	}
	return out
}
