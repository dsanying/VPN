package subscription

import (
	"fmt"
	"regexp"
	"strings"
)

// clash-subscription-parser.ts 的 Go 移植（解析半：proxies 映射 + filter/override；
// provider 编排的异步 fetch 由 content.go 以注入 fetcher 驱动）。

var clashProbeRe = regexp.MustCompile(`(?m)^(proxies|proxy-providers)\s*:`)

func ClashProbe(trimmed string) bool { return clashProbeRe.MatchString(trimmed) }

var supportedClashTypes = map[string]bool{
	"vless": true, "vmess": true, "trojan": true, "shadowsocks": true, "hysteria2": true,
	"tuic": true, "anytls": true, "snell": true, "socks": true, "http": true, "ssh": true,
}

var mihomoTypes = map[string]bool{
	"ssr": true, "hysteria": true, "mieru": true, "sudoku": true,
	"shadowquic": true, "trusttunnel": true, "masque": true,
}

func normalizeClashType(rawType any) string {
	t, ok := asStr(rawType)
	if !ok || t == "" {
		return ""
	}
	switch strings.ToLower(t) {
	case "ss", "shadowsocks":
		return "shadowsocks"
	case "hysteria2", "hy2":
		return "hysteria2"
	case "socks5", "socks":
		return "socks"
	case "http", "https":
		return "http"
	case "vless":
		return "vless"
	case "vmess":
		return "vmess"
	case "trojan":
		return "trojan"
	case "tuic":
		return "tuic"
	case "anytls":
		return "anytls"
	case "snell":
		return "snell"
	case "ssh":
		return "ssh"
	}
	return ""
}

type ClashParseResult struct {
	Servers  []*ServerConfig
	Skipped  int
	Failed   int
	Warnings []string
}

type nodeOutcome struct {
	kind   string // server | skip | fail
	server *ServerConfig
	reason string
}

func findHostHeader(headers map[string]any) (any, bool) {
	if headers == nil {
		return nil, false
	}
	for k, v := range headers {
		if strings.ToLower(k) == "host" {
			return v, true
		}
	}
	return nil, false
}

func pickHostHeader(headers map[string]any) (string, bool) {
	value, ok := findHostHeader(headers)
	if !ok {
		return "", false
	}
	if arr, isArr := value.([]any); isArr {
		if len(arr) > 0 {
			return asStr(arr[0])
		}
		return "", false
	}
	return asStr(value)
}

func normalizeClashHeaders(headers any) map[string][]string {
	m, ok := objOf(headers)
	if !ok || m == nil {
		return nil
	}
	normalized := map[string][]string{}
	for key, value := range m {
		if strings.ToLower(key) == "host" {
			continue
		}
		var values []string
		if arr, isArr := value.([]any); isArr {
			for _, x := range arr {
				if s, ok := asStr(x); ok {
					values = append(values, s)
				}
			}
		} else {
			if s, ok := asStr(value); ok {
				values = []string{s}
			}
		}
		if len(values) > 0 {
			normalized[key] = values
		}
	}
	if len(normalized) == 0 {
		return nil
	}
	return normalized
}

func toAlpn(v any) []string {
	var parts []string
	if arr, ok := v.([]any); ok {
		for _, x := range arr {
			s, _ := asStr(x)
			parts = append(parts, s)
		}
	} else {
		s, _ := asStr(v)
		parts = []string{s}
	}
	var flat []string
	for _, s := range parts {
		flat = append(flat, strings.Split(s, ",")...)
	}
	alpn := dedupeTrim(flat)
	if len(alpn) == 0 {
		return nil
	}
	return alpn
}

func getStringMap(v any) map[string]any {
	if m, ok := objOf(v); ok {
		return m
	}
	return nil
}

// applyTransportAndTls：CDN 三落点严格不错位。返回 error → 整节点 fail。
func applyTransportAndTls(config *ServerConfig, p map[string]any, forceTls bool) error {
	rawNet, _ := asStr(p["network"])
	rawNet = strings.ToLower(rawNet)
	switch rawNet {
	case "ws":
		config.Network = new("ws")
		wsOpts := getStringMap(p["ws-opts"])
		path, _ := asStr(wsOpts["path"])
		hmap, _ := objOf(wsOpts["headers"])
		host, hostOk := pickHostHeader(hmap)
		ws := &WebSocketSettings{}
		wsHas := false
		if path != "" {
			ws.Path = new(path)
			wsHas = true
		}
		headers := normalizeClashHeaders(wsOpts["headers"])
		if headers != nil || hostOk {
			h := map[string]string{}
			for k, values := range headers {
				h[k] = strings.Join(values, ", ")
			}
			if hostOk {
				h["Host"] = host
			}
			ws.Headers = h
			wsHas = true
		}
		if med, ok := asNum(wsOpts["max-early-data"]); ok {
			ws.MaxEarlyData = new(med)
			wsHas = true
		}
		if edhn, ok := asStr(wsOpts["early-data-header-name"]); ok && edhn != "" {
			ws.EarlyDataHeaderName = new(edhn)
			wsHas = true
		}
		if wsHas {
			config.WSSettings = ws
		}
		if b, ok := asBool(wsOpts["v2ray-http-upgrade"]); ok && b {
			config.Network = new("httpupgrade")
		}
	case "grpc":
		config.Network = new("grpc")
		grpcOpts := getStringMap(p["grpc-opts"])
		gs := &GrpcSettings{}
		if sn, ok := asStr(grpcOpts["grpc-service-name"]); ok && sn != "" {
			gs.ServiceName = new(sn)
		}
		config.GRPCSettings = gs
	case "h2", "http":
		config.Network = new("http")
		h2Opts := getStringMap(p["h2-opts"])
		httpOpts := getStringMap(p["http-opts"])
		httpSettings := &HTTPSettings{}
		hsHas := false
		var rawPath any
		if h2Opts != nil && h2Opts["path"] != nil {
			rawPath = h2Opts["path"]
		} else {
			rawPath = httpOpts["path"]
		}
		var path string
		if arr, ok := rawPath.([]any); ok {
			if len(arr) > 0 {
				path, _ = asStr(arr[0])
			}
		} else {
			path, _ = asStr(rawPath)
		}
		if path != "" {
			httpSettings.Path = new(path)
			hsHas = true
		}
		var rawHost any
		if h2Opts != nil && h2Opts["host"] != nil {
			rawHost = h2Opts["host"]
		} else if httpOpts != nil && httpOpts["host"] != nil {
			rawHost = httpOpts["host"]
		} else if v, ok := findHostHeader(getStringMap(httpOpts["headers"])); ok {
			rawHost = v
		}
		if arr, ok := rawHost.([]any); ok {
			var hosts []string
			for _, x := range arr {
				if s, ok := asStr(x); ok && s != "" {
					hosts = append(hosts, s)
				}
			}
			if len(hosts) > 0 {
				httpSettings.Host = hosts
				hsHas = true
			}
		} else {
			if single, ok := asStr(rawHost); ok && single != "" {
				httpSettings.Host = []string{single}
				hsHas = true
			}
		}
		if method, ok := asStr(httpOpts["method"]); ok && method != "" {
			httpSettings.Method = new(method)
			hsHas = true
		}
		if headers := normalizeClashHeaders(httpOpts["headers"]); headers != nil {
			httpSettings.Headers = headers
			hsHas = true
		}
		if hsHas {
			config.HTTPSettings = httpSettings
		}
	case "xhttp", "splithttp":
		config.Network = new("xhttp")
		opts := p["xhttp-opts"]
		if opts == nil {
			opts = p["splithttp-opts"]
		}
		if opts == nil {
			opts = map[string]any{}
		}
		parsed, err := parseXHttpSettings(opts)
		if err != nil {
			return err
		}
		config.XHTTPSettings = parsed
	case "", "tcp":
		// 缺省/tcp 不写
	default:
		return fmt.Errorf("不支持的传输层类型: %s", rawNet)
	}

	// TLS / Reality
	tlsEnabled := false
	if b, ok := asBool(p["tls"]); ok && b {
		tlsEnabled = true
	}
	tlsEnabled = tlsEnabled || forceTls
	realityOpts := getStringMap(p["reality-opts"])
	publicKey := ""
	hasReality := false
	if realityOpts != nil {
		if pk, ok := asStr(realityOpts["public-key"]); ok && pk != "" {
			publicKey = pk
			hasReality = true
		}
	}
	if realityOpts != nil && !hasReality {
		return fmt.Errorf("reality-opts 缺少 public-key")
	}

	if tlsEnabled || hasReality {
		if hasReality {
			config.Security = new("reality")
		} else {
			config.Security = new("tls")
		}
		tls := &TLSSettings{}
		tlsHas := false
		serverName, _ := asStr(p["servername"])
		if serverName == "" {
			serverName, _ = asStr(p["sni"])
		}
		if serverName == "" && config.WSSettings != nil && config.WSSettings.Headers != nil {
			hm := map[string]any{}
			for k, v := range config.WSSettings.Headers {
				hm[k] = v
			}
			serverName, _ = pickHostHeader(hm)
		}
		if serverName != "" {
			tls.ServerName = new(serverName)
			tlsHas = true
		}
		if b, ok := asBool(p["skip-cert-verify"]); ok && b {
			tls.AllowInsecure = new(true)
			tlsHas = true
		}
		if alpn := toAlpn(p["alpn"]); alpn != nil {
			tls.Alpn = alpn
			tlsHas = true
		}
		if fp, ok := asStr(p["client-fingerprint"]); ok && fp != "" {
			tls.Fingerprint = new(fp)
			tlsHas = true
		}
		if tlsHas {
			config.TLSSettings = tls
		}
		if hasReality {
			rs := &RealitySettings{PublicKey: publicKey}
			if sid, ok := asStr(realityOpts["short-id"]); ok {
				rs.ShortID = new(sid)
			}
			config.RealitySettings = rs
		}
	}

	// smux
	if smux := getStringMap(p["smux"]); smux != nil {
		if b, ok := asBool(smux["enabled"]); ok && b {
			proto, _ := asStr(smux["protocol"])
			if proto != "smux" && proto != "yamux" && proto != "h2mux" {
				proto = "h2mux"
			}
			ms := &MultiplexSettings{Enabled: true, Protocol: proto}
			if n, ok := asNum(smux["max-connections"]); ok {
				ms.MaxConnections = new(n)
			}
			if n, ok := asNum(smux["min-streams"]); ok {
				ms.MinStreams = new(n)
			}
			if b, ok := asBool(smux["padding"]); ok {
				ms.Padding = new(b)
			}
			config.MultiplexSettings = ms
		}
	}
	return nil
}

// applySsPlugin：true=写入成功；false=未知/残缺 plugin → 整节点跳过。
func applySsPlugin(ss *ShadowsocksSettings, config *ServerConfig, plugin string, pluginOpts map[string]any) bool {
	switch plugin {
	case "obfs", "obfs-local", "simple-obfs":
		var parts []string
		if mode, ok := asStr(pluginOpts["mode"]); ok && mode != "" {
			parts = append(parts, "obfs="+mode)
		}
		if host, ok := asStr(pluginOpts["host"]); ok && host != "" {
			parts = append(parts, "obfs-host="+host)
		}
		ss.Plugin = new("obfs-local")
		ss.PluginOptions = new(strings.Join(parts, ";"))
		return true
	case "v2ray-plugin":
		var parts []string
		if mode, ok := asStr(pluginOpts["mode"]); ok && mode != "" {
			parts = append(parts, "mode="+mode)
		}
		if b, ok := asBool(pluginOpts["tls"]); ok && b {
			parts = append(parts, "tls")
		}
		if host, ok := asStr(pluginOpts["host"]); ok && host != "" {
			parts = append(parts, "host="+host)
		}
		if path, ok := asStr(pluginOpts["path"]); ok && path != "" {
			parts = append(parts, "path="+path)
		}
		ss.Plugin = new("v2ray-plugin")
		ss.PluginOptions = new(strings.Join(parts, ";"))
		return true
	case "shadow-tls":
		password, _ := asStr(pluginOpts["password"])
		host, _ := asStr(pluginOpts["host"])
		if password == "" || host == "" {
			return false
		}
		config.ShadowTLSSettings = &ShadowTLSSettings{
			Password: password, SNI: host, Fingerprint: "chrome",
		}
		if port, ok := asNum(pluginOpts["port"]); ok {
			config.ShadowTLSSettings.Port = new(port)
		}
		return true
	}
	return false
}

func buildBase(p map[string]any, protocol, subscriptionID, now string) *ServerConfig {
	server, _ := asStr(p["server"])
	port, _ := asNum(p["port"])
	name, _ := asStr(p["name"])
	if name == "" {
		name = fmt.Sprintf("%s:%s", server, formatJSNumber(port))
	}
	return &ServerConfig{
		ID: newUUIDv4(), Name: name, Protocol: protocol,
		Address: server, Port: port,
		SubscriptionID: new(subscriptionID),
		CreatedAt:      new(now), UpdatedAt: new(now),
	}
}

func mapClashNode(rawProxy any, subscriptionID, now string) nodeOutcome {
	p, ok := objOf(rawProxy)
	if !ok || p == nil {
		return nodeOutcome{kind: "fail", reason: "节点非对象"}
	}
	rawType := p["type"]
	protocol := normalizeClashType(rawType)
	name, _ := asStr(p["name"])
	if name == "" {
		name = "(未命名)"
	}
	rawTypeStr, _ := asStr(rawType)
	rawTypeLower := strings.ToLower(rawTypeStr)

	if mihomoTypes[rawTypeLower] {
		server, sok := asStr(p["server"])
		port, pok := asNum(p["port"])
		if !sok || server == "" || !pok || port == 0 {
			return nodeOutcome{kind: "fail", reason: fmt.Sprintf("节点 \"%s\" 缺 server/port", name)}
		}
		if rawTypeLower == "ssr" {
			for _, key := range []string{"password", "cipher", "protocol", "obfs"} {
				v, _ := asStr(p[key])
				if strings.TrimSpace(v) == "" {
					return nodeOutcome{kind: "fail", reason: fmt.Sprintf("节点 \"%s\" 缺 SSR 凭据或混淆参数", name)}
				}
			}
		}
		config := buildBase(p, "custom", subscriptionID, now)
		config.CompatibilitySettings = &CompatibilitySettings{
			Engine: "mihomo", Outbound: deepCopyMap(p),
		}
		return nodeOutcome{kind: "server", server: config}
	}
	if protocol == "" {
		reason := rawTypeLower
		if reason == "" {
			reason = "unknown"
		}
		return nodeOutcome{kind: "skip", reason: reason}
	}
	if !supportedClashTypes[protocol] {
		return nodeOutcome{kind: "skip", reason: protocol}
	}

	server, _ := asStr(p["server"])
	port, portOk := asNum(p["port"])
	if server == "" || !portOk || port == 0 {
		return nodeOutcome{kind: "fail", reason: fmt.Sprintf("节点 \"%s\" 缺 server/port", name)}
	}

	config := buildBase(p, protocol, subscriptionID, now)
	var err error

	switch protocol {
	case "vless":
		uuid, _ := asStr(p["uuid"])
		if uuid == "" {
			return nodeOutcome{kind: "fail", reason: fmt.Sprintf("vless 节点 \"%s\" 缺 uuid", name)}
		}
		config.UUID = new(uuid)
		enc, _ := asStr(p["encryption"])
		if enc == "" {
			enc = "none"
		}
		config.Encryption = new(enc)
		if flow, ok := asStr(p["flow"]); ok && flow != "" {
			config.Flow = new(flow)
		}
		if pe := p["packet-encoding"]; pe != nil {
			if s, ok := asStr(pe); ok {
				config.PacketEncoding = new(s)
			}
		}
		err = applyTransportAndTls(config, p, false)
	case "vmess":
		uuid, _ := asStr(p["uuid"])
		if uuid == "" {
			return nodeOutcome{kind: "fail", reason: fmt.Sprintf("vmess 节点 \"%s\" 缺 uuid", name)}
		}
		config.UUID = new(uuid)
		if n, ok := asNum(p["alterId"]); ok {
			config.AlterID = new(n)
		} else {
			config.AlterID = new(0.0)
		}
		cipher, _ := asStr(p["cipher"])
		if cipher == "" {
			cipher = "auto"
		}
		config.VmessSecurity = new(cipher)
		if pe := p["packet-encoding"]; pe != nil {
			if s, ok := asStr(pe); ok {
				config.PacketEncoding = new(s)
			}
		}
		err = applyTransportAndTls(config, p, false)
	case "trojan":
		password, _ := asStr(p["password"])
		if password == "" {
			return nodeOutcome{kind: "fail", reason: fmt.Sprintf("trojan 节点 \"%s\" 缺 password", name)}
		}
		config.Password = new(password)
		err = applyTransportAndTls(config, p, true)
	case "shadowsocks":
		password, _ := asStr(p["password"])
		if password == "" {
			return nodeOutcome{kind: "fail", reason: fmt.Sprintf("ss 节点 \"%s\" 缺 password", name)}
		}
		cipher, _ := asStr(p["cipher"])
		if cipher == "" {
			cipher = "aes-256-gcm"
		}
		ss := &ShadowsocksSettings{Method: cipher, Password: password}
		if plugin, ok := asStr(p["plugin"]); ok && plugin != "" {
			pluginOpts := getStringMap(p["plugin-opts"])
			if !applySsPlugin(ss, config, plugin, pluginOpts) {
				return nodeOutcome{kind: "skip", reason: "ss-plugin:" + plugin}
			}
		}
		config.ShadowsocksSettings = ss
		err = applyTransportAndTls(config, p, false)
	case "hysteria2":
		password, _ := asStr(p["password"])
		if password == "" {
			return nodeOutcome{kind: "fail", reason: fmt.Sprintf("hy2 节点 \"%s\" 缺 password", name)}
		}
		config.Password = new(password)
		config.Security = new("tls")
		hy2 := &Hysteria2Settings{}
		hy2Has := false
		obfs, _ := asStr(p["obfs"])
		obfsPassword, _ := asStr(p["obfs-password"])
		if obfs == "salamander" && obfsPassword != "" {
			hy2.Obfs = &Hysteria2ObfsSettings{Type: "salamander", Password: obfsPassword}
			hy2Has = true
		}
		if up, ok := asNum(p["up"]); ok {
			hy2.UpMbps = new(up)
			hy2Has = true
		}
		if down, ok := asNum(p["down"]); ok {
			hy2.DownMbps = new(down)
			hy2Has = true
		}
		if ports, ok := asStr(p["ports"]); ok && ports != "" {
			var segs []string
			for _, seg := range strings.Split(ports, ",") {
				seg = strings.TrimSpace(seg)
				seg = strings.ReplaceAll(seg, "-", ":")
				if seg == "" {
					continue
				}
				if !strings.Contains(seg, ":") {
					seg = seg + ":" + seg
				}
				segs = append(segs, seg)
			}
			hy2.ServerPorts = new(strings.Join(segs, ","))
			hy2Has = true
			if hop, ok := asNum(p["hop-interval"]); ok {
				hy2.HopInterval = new(formatJSNumber(hop) + "s")
			}
		}
		sni, _ := asStr(p["sni"])
		if sni == "" {
			sni, _ = asStr(p["servername"])
		}
		tls := &TLSSettings{}
		tlsHas := false
		if sni != "" {
			tls.ServerName = new(sni)
			tlsHas = true
		}
		if b, ok := asBool(p["skip-cert-verify"]); ok && b {
			tls.AllowInsecure = new(true)
			tlsHas = true
		}
		if alpn := toAlpn(p["alpn"]); alpn != nil {
			tls.Alpn = alpn
			tlsHas = true
		}
		if fp, ok := asStr(p["client-fingerprint"]); ok && fp != "" {
			tls.Fingerprint = new(fp)
			tlsHas = true
		}
		if tlsHas {
			config.TLSSettings = tls
		}
		if hy2Has {
			config.Hysteria2Settings = hy2
		}
	case "tuic":
		uuid, _ := asStr(p["uuid"])
		password, _ := asStr(p["password"])
		if uuid == "" || password == "" {
			return nodeOutcome{kind: "fail", reason: fmt.Sprintf("tuic 节点 \"%s\" 缺 uuid/password", name)}
		}
		config.UUID = new(uuid)
		config.Password = new(password)
		config.Security = new("tls")
		ts := &TuicSettings{}
		tsHas := false
		cc, _ := asStr(p["congestion-controller"])
		if cc == "" {
			cc, _ = asStr(p["congestion_control"])
		}
		if cc == "bbr" || cc == "cubic" || cc == "new_reno" {
			ts.CongestionControl = new(cc)
			tsHas = true
		}
		urm, _ := asStr(p["udp-relay-mode"])
		if urm == "" {
			urm, _ = asStr(p["udp_relay_mode"])
		}
		if urm == "native" || urm == "quic" {
			ts.UDPRelayMode = new(urm)
			tsHas = true
		}
		zrtt, zrttOk := asBool(p["reduce-rtt"])
		if !zrttOk {
			zrtt, zrttOk = asBool(p["zero-rtt-handshake"])
		}
		if zrttOk {
			ts.ZeroRTTHandshake = new(zrtt)
			tsHas = true
		}
		hbRaw := p["heartbeat-interval"]
		if hbRaw == nil {
			hbRaw = p["heartbeat"]
		}
		if hb := normalizeDuration(hbRaw); hb != nil {
			ts.Heartbeat = hb
			tsHas = true
		}
		if tsHas {
			config.TuicSettings = ts
		}
		sni, _ := asStr(p["sni"])
		if sni == "" {
			sni, _ = asStr(p["servername"])
		}
		tls := &TLSSettings{}
		tlsHas := false
		if sni != "" {
			tls.ServerName = new(sni)
			tlsHas = true
		}
		if b, ok := asBool(p["skip-cert-verify"]); ok && b {
			tls.AllowInsecure = new(true)
			tlsHas = true
		}
		if alpn := toAlpn(p["alpn"]); alpn != nil {
			tls.Alpn = alpn
			tlsHas = true
		}
		if tlsHas {
			config.TLSSettings = tls
		}
	case "anytls":
		password, _ := asStr(p["password"])
		if password == "" {
			return nodeOutcome{kind: "fail", reason: fmt.Sprintf("anytls 节点 \"%s\" 缺 password", name)}
		}
		config.Password = new(password)
		at := &AnyTLSSettings{}
		atHas := false
		ick := p["idle-session-check-interval"]
		if ick == nil {
			ick = p["idle_session_check_interval"]
		}
		if d := normalizeDuration(ick); d != nil {
			at.IdleSessionCheckInterval = d
			atHas = true
		}
		it := p["idle-session-timeout"]
		if it == nil {
			it = p["idle_session_timeout"]
		}
		if d := normalizeDuration(it); d != nil {
			at.IdleSessionTimeout = d
			atHas = true
		}
		mi := p["min-idle-session"]
		if mi == nil {
			mi = p["min_idle_session"]
		}
		if n, ok := asNum(mi); ok {
			at.MinIdleSession = new(n)
			atHas = true
		}
		if atHas {
			config.AnyTLSSettings = at
		}
		err = applyTransportAndTls(config, p, true)
	case "snell":
		psk, _ := asStr(p["psk"])
		if strings.TrimSpace(psk) == "" {
			return nodeOutcome{kind: "fail", reason: fmt.Sprintf("snell 节点 \"%s\" 缺 psk", name)}
		}
		rawVersion := p["version"]
		var version float64
		versionOk := false
		if rawVersion == nil {
			version = 1
			versionOk = true
		} else if n, ok := asNum(rawVersion); ok {
			version = n
			versionOk = true
		}
		if !versionOk || (version != 4 && version != 6) {
			vdesc := "?"
			if versionOk {
				vdesc = formatJSNumber(version)
			} else if s, ok := asStr(rawVersion); ok {
				vdesc = s
			}
			return nodeOutcome{kind: "skip", reason: "snell-v" + vdesc}
		}
		config.Password = new(psk)
		snell := &SnellSettings{Version: version}
		obfsOpts := getStringMap(p["obfs-opts"])
		obfsMode, _ := asStr(obfsOpts["mode"])
		obfsMode = strings.ToLower(obfsMode)
		if obfsMode != "" && obfsMode != "none" {
			if version == 4 && obfsMode == "http" {
				snell.ObfsMode = new("http")
				if host, ok := asStr(obfsOpts["host"]); ok && host != "" {
					snell.ObfsHost = new(host)
				}
			} else {
				return nodeOutcome{kind: "skip", reason: "snell-obfs:" + obfsMode}
			}
		}
		config.SnellSettings = snell
	case "socks":
		if s, ok := asStr(p["username"]); ok {
			config.Username = new(s)
		}
		if s, ok := asStr(p["password"]); ok {
			config.Password = new(s)
		}
		config.Network = new("tcp")
		config.Security = new("none")
	case "http":
		isTls := false
		if b, ok := asBool(p["tls"]); ok && b {
			isTls = true
		}
		if s, ok := asStr(p["username"]); ok {
			config.Username = new(s)
		}
		if s, ok := asStr(p["password"]); ok {
			config.Password = new(s)
		}
		config.Network = new("tcp")
		if isTls {
			config.Security = new("tls")
			tls := &TLSSettings{}
			sni, _ := asStr(p["sni"])
			if sni == "" {
				sni, _ = asStr(p["servername"])
			}
			if sni == "" {
				sni = server
			}
			tls.ServerName = new(sni)
			if b, ok := asBool(p["skip-cert-verify"]); ok && b {
				tls.AllowInsecure = new(true)
			}
			config.TLSSettings = tls
		} else {
			config.Security = new("none")
		}
	case "ssh":
		ssh := &SSHSettings{}
		sshHas := false
		if s, ok := asStr(p["username"]); ok && s != "" {
			ssh.User = new(s)
			sshHas = true
		}
		if s, ok := asStr(p["password"]); ok && s != "" {
			ssh.Password = new(s)
			sshHas = true
		}
		if s, ok := asStr(p["private-key"]); ok && s != "" {
			ssh.PrivateKey = new(s)
			sshHas = true
		}
		if arr, ok := p["host-key"].([]any); ok {
			var hk []string
			for _, x := range arr {
				if s, ok := asStr(x); ok && s != "" {
					hk = append(hk, s)
				}
			}
			if len(hk) > 0 {
				ssh.HostKey = hk
				sshHas = true
			}
		}
		if arr, ok := p["host-key-algorithms"].([]any); ok {
			var hka []string
			for _, x := range arr {
				if s, ok := asStr(x); ok && s != "" {
					hka = append(hka, s)
				}
			}
			if len(hka) > 0 {
				ssh.HostKeyAlgorithms = hka
				sshHas = true
			}
		}
		if s, ok := asStr(p["client-version"]); ok && s != "" {
			ssh.ClientVersion = new(s)
			sshHas = true
		}
		config.Network = new("tcp")
		config.Security = new("none")
		if sshHas {
			config.SSHSettings = ssh
		}
	}

	if err != nil {
		return nodeOutcome{kind: "fail", reason: fmt.Sprintf("节点 \"%s\" 映射异常: %s", name, err.Error())}
	}

	// Clash network:http（vmess/vless）→ 透传 mihomo 兼容出站
	if protocol == "vmess" || protocol == "vless" {
		if n, ok := asStr(p["network"]); ok && strings.ToLower(n) == "http" {
			config.CompatibilitySettings = &CompatibilitySettings{
				Engine: "mihomo", Outbound: deepCopyMap(p),
			}
		}
	}
	return nodeOutcome{kind: "server", server: config}
}

// ParseClashProxies：proxies 数组 → 结果 + 聚合告警。
func ParseClashProxies(proxies any, subscriptionID, now string) ClashParseResult {
	result := ClashParseResult{}
	arr, ok := proxies.([]any)
	if !ok {
		return result
	}
	skipByReason := map[string]int{}
	var skipOrder []string
	var failReasons []string

	for _, proxy := range arr {
		outcome := mapClashNode(proxy, subscriptionID, now)
		switch outcome.kind {
		case "server":
			result.Servers = append(result.Servers, outcome.server)
		case "skip":
			result.Skipped++
			if _, seen := skipByReason[outcome.reason]; !seen {
				skipOrder = append(skipOrder, outcome.reason)
			}
			skipByReason[outcome.reason]++
		default:
			result.Failed++
			failReasons = append(failReasons, outcome.reason)
		}
	}

	if len(skipByReason) > 0 {
		var parts []string
		for _, r := range skipOrder {
			parts = append(parts, fmt.Sprintf("%s(%d)", r, skipByReason[r]))
		}
		result.Warnings = append(result.Warnings, fmt.Sprintf("跳过 %d 个不支持/未知 plugin 节点: %s", result.Skipped, strings.Join(parts, ", ")))
	}
	if len(failReasons) > 0 {
		first := failReasons
		if len(first) > 5 {
			first = first[:5]
		}
		result.Warnings = append(result.Warnings, fmt.Sprintf("%d 个节点解析失败: %s", result.Failed, strings.Join(first, "; ")))
	}
	return result
}

// ── provider filter / override ──────────────────────────────────────────────

const maxFilterPatternLen = 200
const maxFilterNameLen = 256

var charClassRe = regexp.MustCompile(`\[(?:[^\]\\]|\\.)*\]`)
var groupQuantRe = regexp.MustCompile(`\((?:[^()\\]|\\.)*\)[+*{]`)
var innerQuantRe = regexp.MustCompile(`[+*]|[{]\d`)

// compileProviderFilter：ReDoS 两层护栏 + Go 正则编译。非法/危险返回 nil。
func compileProviderFilter(pattern string) *regexp.Regexp {
	if pattern == "" || len(pattern) > maxFilterPatternLen {
		return nil
	}
	outside := charClassRe.ReplaceAllString(pattern, " ")
	if groupQuantRe.MatchString(outside) {
		group := groupQuantRe.FindString(outside)
		inner := group[1:strings.LastIndex(group, ")")]
		innerStripped := charClassRe.ReplaceAllString(inner, " ")
		innerHasQuantifier := innerQuantRe.MatchString(innerStripped)
		overlapping := false
		branches := strings.Split(inner, "|")
		var cleaned []string
		for _, b := range branches {
			b = regexp.MustCompile(`\\.`).ReplaceAllString(b, "x")
			b = regexp.MustCompile(`[^\\]?[{]\d+(,\d*)?[}]`).ReplaceAllString(b, "x")
			if b != "" {
				cleaned = append(cleaned, b)
			}
		}
		for i, a := range cleaned {
			for j, b := range cleaned {
				if j != i && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a)) {
					overlapping = true
				}
			}
		}
		if innerHasQuantifier || overlapping {
			return nil
		}
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil
	}
	return re
}

func safeFilterName(p any) string {
	m, ok := objOf(p)
	if !ok || m == nil {
		return ""
	}
	n, _ := asStr(m["name"])
	if len(n) > maxFilterNameLen {
		return n[:maxFilterNameLen]
	}
	return n
}

// applyProviderFilters：filter(留) → exclude-filter(剔)。
func applyProviderFilters(proxies []any, filter, excludeFilter string, warn func(string), providerName string) []any {
	result := proxies
	if filter != "" {
		if re := compileProviderFilter(filter); re != nil {
			var kept []any
			for _, p := range result {
				if re.MatchString(safeFilterName(p)) {
					kept = append(kept, p)
				}
			}
			result = kept
		} else {
			warn(fmt.Sprintf("provider [%s] filter 非法或超长正则，已忽略该过滤: %s", providerName, truncateRunes(filter, 80)))
		}
	}
	if excludeFilter != "" {
		if re := compileProviderFilter(excludeFilter); re != nil {
			var kept []any
			for _, p := range result {
				if !re.MatchString(safeFilterName(p)) {
					kept = append(kept, p)
				}
			}
			result = kept
		} else {
			warn(fmt.Sprintf("provider [%s] exclude-filter 非法或超长正则，已忽略该过滤: %s", providerName, truncateRunes(excludeFilter, 80)))
		}
	}
	return result
}

func truncateRunes(s string, n int) string {
	// JS slice(0,80) 按 UTF-16 code unit；ASCII 面等价字节。CJK 场景差——此处 pattern 实际 ASCII。
	if len(s) > n {
		return s[:n]
	}
	return s
}

// applyOverride：skip-cert-verify → tlsSettings.allowInsecure（仅 TLS 节点）；up/down → hy2。
func applyOverride(servers []*ServerConfig, override any) {
	ov := getStringMap(override)
	if ov == nil {
		return
	}
	skipCert, skipCertOk := asBool(ov["skip-cert-verify"])
	up, upOk := asNum(ov["up"])
	down, downOk := asNum(ov["down"])
	for _, s := range servers {
		if skipCertOk {
			isTLSNode := false
			if s.Security != nil && (*s.Security == "tls" || *s.Security == "reality") {
				isTLSNode = true
			}
			if s.TLSSettings != nil || s.RealitySettings != nil {
				isTLSNode = true
			}
			if isTLSNode {
				if s.TLSSettings == nil {
					s.TLSSettings = &TLSSettings{}
				}
				s.TLSSettings.AllowInsecure = new(skipCert)
			}
		}
		if s.Protocol == "hysteria2" && (upOk || downOk) {
			if s.Hysteria2Settings == nil {
				s.Hysteria2Settings = &Hysteria2Settings{}
			}
			if upOk {
				s.Hysteria2Settings.UpMbps = new(up)
			}
			if downOk {
				s.Hysteria2Settings.DownMbps = new(down)
			}
		}
	}
}
