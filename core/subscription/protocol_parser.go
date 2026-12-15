package subscription

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// ProtocolParser 的 Go 移植：src/shared/protocol-parser.ts 的解析半（parseUrl 链）。
// 生成半（generateUrl）属导出链，不在订阅解析范围。

var supportedSchemes = []string{
	"vless", "vmess", "trojan", "hysteria2", "hy2", "hysteria", "wireguard", "wg",
	"ss", "ssr", "anytls", "snell", "tuic", "naive", "http2", "naive+https",
	"socks5", "socks", "s5", "http", "https",
}

func IsSupportedShareURL(url string) bool {
	for _, s := range supportedSchemes {
		if strings.HasPrefix(url, s+"://") {
			return true
		}
	}
	return false
}

// ParseShareURL 日志出口：obfs 不支持值等 warn 留痕（与 TS this.log('warn') 对齐）。
type WarnSink func(level, message string)

// ParseShareURL：TS ProtocolParser.parseUrl。error 文本与 TS 同文（外包 "URL 解析失败: "）。
func ParseShareURL(rawurl string, warn WarnSink) (*ServerConfig, error) {
	server, err := parseShareURLOnce(rawurl, warn)
	if err != nil {
		return nil, err
	}
	return server, nil
}

func parseShareURLOnce(url string, warn WarnSink) (*ServerConfig, error) {
	if !IsSupportedShareURL(url) {
		scheme := strings.SplitN(url, "://", 2)[0]
		return nil, fmt.Errorf("不支持的协议: %s", scheme)
	}
	server, err := parseShareURLInner(url, warn)
	if err != nil {
		return nil, fmt.Errorf("URL 解析失败: %s", err.Error())
	}
	return server, nil
}

func parseShareURLInner(url string, warn WarnSink) (*ServerConfig, error) {
	if strings.HasPrefix(url, "ssr://") {
		return parseSsr(url)
	}
	url = preprocessBareIpv6(url)
	u, err := parseJSURL(url)
	if err != nil {
		return nil, err
	}
	protocolStr := strings.TrimSuffix(u.protocol, ":")
	switch protocolStr {
	case "hy2":
		protocolStr = "hysteria2"
	case "ss":
		protocolStr = "shadowsocks"
	}
	if protocolStr == "http2" || protocolStr == "naive+https" || protocolStr == "naive" ||
		(protocolStr == "https" && strings.Contains(strings.ToLower(u.hash), "naive")) {
		protocolStr = "naive"
	}

	if protocolStr == "hysteria" {
		return parseHysteria1(u)
	}
	if protocolStr == "wireguard" || protocolStr == "wg" {
		return parseWireguard(u)
	}

	switch protocolStr {
	case "vless":
		return parseVlessURL(u)
	case "trojan":
		return parseTrojanURL(u)
	case "hysteria2":
		return parseHysteria2URL(u, warn)
	case "shadowsocks":
		return parseShadowsocksURL(u)
	case "anytls":
		return parseAnyTlsURL(u)
	case "snell":
		return parseSnellURL(u)
	case "tuic":
		return parseTuicURL(u)
	case "naive":
		return parseNaiveURL(u)
	case "vmess":
		return parseVmessURL(url)
	case "socks", "socks5", "s5":
		return parseSocksURL(u)
	case "http", "https":
		return parseHttpURL(u)
	}
	return nil, fmt.Errorf("不支持的协议: %s", protocolStr)
}

// preprocessBareIpv6：裸 IPv6（无括号）补括号。无 '@' 原样返回。
func preprocessBareIpv6(raw string) string {
	atIdx := strings.IndexByte(raw, '@')
	if atIdx == -1 {
		return raw
	}
	beforeAt := raw[:atIdx+1]
	afterAt := raw[atIdx+1:]
	qIdx := strings.IndexAny(afterAt, "/?#")
	var hostPort, suffix string
	if qIdx >= 0 {
		hostPort = afterAt[:qIdx]
		suffix = afterAt[qIdx:]
	} else {
		hostPort = afterAt
	}
	if strings.HasPrefix(hostPort, "[") {
		return raw
	}
	parts := strings.Split(hostPort, ":")
	if len(parts) >= 4 {
		lastColon := strings.LastIndexByte(hostPort, ':')
		potentialPort := hostPort[lastColon+1:]
		remainder := hostPort[:lastColon]
		if matched, _ := regexp.MatchString(`^\d{2,5}$`, potentialPort); matched {
			if n, err := strconv.Atoi(potentialPort); err == nil && n <= 65535 && isIpv6Literal(remainder) {
				return beforeAt + "[" + remainder + "]:" + potentialPort + suffix
			}
		}
		if isIpv6Literal(hostPort) {
			return beforeAt + "[" + hostPort + "]" + suffix
		}
	}
	return raw
}

func stripIpv6Brackets(host string) string {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return host[1 : len(host)-1]
	}
	return host
}

type baseParts struct {
	address string
	port    float64
	params  *queryParams
	name    string
}

// parseBase：地址去括号 / 端口缺省 / hash 解码为 name（缺省 address:port）。
// hash 的 decodeURIComponent 失败（非法 % 序列/UTF-8）与 TS 同语义——穿透为整节点错误。
func parseBase(u *jsURL, defaultPort float64) (baseParts, error) {
	address := stripIpv6Brackets(u.hostname)
	var port float64
	if u.port != "" {
		if n, err := strconv.Atoi(u.port); err == nil && n != 0 {
			port = float64(n)
		} else if err == nil && n == 0 {
			port = 0 // parseInt('0')=0，`|| defaultPort` 的 0 是 falsy → 用 defaultPort
		}
	}
	// JS: parseInt(url.port) || defaultPort —— NaN 与 0 都回落 defaultPort
	if port == 0 {
		port = defaultPort
	}
	params := parseQueryParams(u.search)
	name := ""
	if len(u.hash) > 1 {
		decoded, err := decodeURIComponentJS(u.hash[1:])
		if err != nil {
			return baseParts{}, err
		}
		name = decoded
	}
	if name == "" {
		name = fmt.Sprintf("%s:%s", address, formatJSNumber(port))
	}
	return baseParts{address, port, params, name}, nil
}

func parseVlessURL(u *jsURL) (*ServerConfig, error) {
	uuid := u.username
	base, err := parseBase(u, 443)
	if err != nil {
		return nil, err
	}
	if uuid == "" {
		return nil, fmt.Errorf("VLESS URL 缺少 UUID")
	}
	config := &ServerConfig{
		ID: newUUIDv4(), Name: base.name, Protocol: "vless",
		Address: base.address, Port: base.port,
		UUID:       new(uuid),
		Encryption: new(paramOr(base.params, "encryption", "none")),
	}
	if f, ok := base.params.get("flow"); ok && f != "" {
		config.Flow = new(f)
	}
	if network, ok := base.params.get("type"); ok && network != "" {
		if err := parseTransportSettings(config, base.params, network); err != nil {
			return nil, err
		}
	}
	if security, ok := base.params.get("security"); ok && security != "" {
		config.Security = new(security)
		if security == "tls" || security == "reality" {
			config.TLSSettings = parseTlsSettings(base.params)
		}
		if security == "reality" {
			config.RealitySettings = parseRealitySettings(base.params)
			if config.RealitySettings == nil {
				return nil, fmt.Errorf("Reality 节点缺少 pbk（public key）参数")
			}
		}
	}
	return config, nil
}

func parseTrojanURL(u *jsURL) (*ServerConfig, error) {
	password, err := decodeURIComponentJS(u.username)
	if err != nil {
		return nil, err
	}
	base, err := parseBase(u, 443)
	if err != nil {
		return nil, err
	}
	config := &ServerConfig{
		ID: newUUIDv4(), Name: base.name, Protocol: "trojan",
		Address: base.address, Port: base.port, Password: new(password),
	}
	if network, ok := base.params.get("type"); ok && network != "" {
		if err := parseTransportSettings(config, base.params, network); err != nil {
			return nil, err
		}
	}
	security := paramOr(base.params, "security", "tls")
	config.Security = new(security)
	if security == "tls" || security == "reality" {
		config.TLSSettings = parseTlsSettings(base.params)
	}
	if security == "reality" {
		config.RealitySettings = parseRealitySettings(base.params)
		if config.RealitySettings == nil {
			return nil, fmt.Errorf("Reality 节点缺少 pbk（public key）参数")
		}
	}
	return config, nil
}

func parseHysteria2URL(u *jsURL, warn WarnSink) (*ServerConfig, error) {
	password, err := decodeURIComponentJS(u.username)
	if err != nil {
		return nil, err
	}
	base, err := parseBase(u, 443)
	if err != nil {
		return nil, err
	}
	if password == "" {
		return nil, fmt.Errorf("Hysteria2 URL 缺少密码")
	}
	config := &ServerConfig{
		ID: newUUIDv4(), Name: base.name, Protocol: "hysteria2",
		Address: base.address, Port: base.port,
		Password: new(password), Security: new("tls"),
	}
	hy2 := &Hysteria2Settings{}
	hy2Has := false
	upMbps, ok1 := base.params.get("up_mbps")
	if !ok1 {
		upMbps, ok1 = base.params.get("up")
	}
	downMbps, ok2 := base.params.get("down_mbps")
	if !ok2 {
		downMbps, ok2 = base.params.get("down")
	}
	if ok1 && upMbps != "" {
		if n, err := strconv.Atoi(upMbps); err == nil {
			hy2.UpMbps = new(float64(n))
			hy2Has = true
		} else {
			// JS parseInt 部分解析：'100x' → 100
			hy2.UpMbps = new(float64(jsParseInt(upMbps)))
			hy2Has = true
		}
	}
	if ok2 && downMbps != "" {
		hy2.DownMbps = new(float64(jsParseInt(downMbps)))
		hy2Has = true
	}
	obfs, obfsOk := base.params.get("obfs")
	obfsPassword, obfsPwOk := base.params.get("obfs-password")
	if obfsOk && obfs == "salamander" && obfsPwOk && obfsPassword != "" {
		hy2.Obfs = &Hysteria2ObfsSettings{Type: "salamander", Password: obfsPassword}
		hy2Has = true
	} else if obfsOk && obfs == "salamander" {
		return nil, fmt.Errorf("Hysteria2 obfs=salamander 缺少 obfs-password")
	} else if obfsOk && obfs != "" {
		if warn != nil {
			warn("warn", fmt.Sprintf("Hysteria2 节点 \"%s\" 的 obfs 参数（%s）不受支持，已忽略混淆配置", base.name, obfs))
		}
	}
	if network, ok := base.params.get("network"); ok && network != "" {
		hy2.Network = new(network)
		hy2Has = true
	}
	if hy2Has {
		config.Hysteria2Settings = hy2
	}
	config.TLSSettings = parseTlsSettings(base.params)
	if config.TLSSettings.ServerName == nil {
		sni := firstNonEmptyParam(base.params, "sni", "peer")
		if sni == "" {
			sni = base.address
		}
		config.TLSSettings.ServerName = new(sni)
	}
	return config, nil
}

func parseTuicURL(u *jsURL) (*ServerConfig, error) {
	params := parseQueryParams(u.search)
	name := ""
	if len(u.hash) > 1 {
		if decoded, err := decodeURIComponentJS(u.hash[1:]); err == nil {
			name = decoded
		} else {
			return nil, err
		}
	}
	var uuid, password string
	if u.hasPass {
		var err error
		uuid, err = decodeURIComponentJS(u.username)
		if err != nil {
			return nil, err
		}
		password, err = decodeURIComponentJS(u.password)
		if err != nil {
			return nil, err
		}
	} else {
		decoded, err := decodeURIComponentJS(u.username)
		if err != nil {
			return nil, err
		}
		sep := strings.IndexByte(decoded, ':')
		if sep >= 0 {
			uuid = decoded[:sep]
			password = decoded[sep+1:]
		} else {
			uuid = decoded
		}
	}
	if uuid == "" || password == "" {
		return nil, fmt.Errorf("TUIC 协议缺少 uuid 或 password")
	}
	var port float64
	if u.port != "" {
		port = float64(jsParseInt(u.port))
	}
	config := &ServerConfig{
		ID: newUUIDv4(), Protocol: "tuic",
		Address: stripIpv6Brackets(u.hostname), Port: port,
		UUID: new(uuid), Password: new(password),
		Network: new("tcp"), Security: new("tls"),
		TuicSettings: &TuicSettings{},
		Name:         name,
	}
	if name == "" {
		config.Name = "TUIC Node"
	}
	config.TLSSettings = parseTlsSettings(params)
	if config.TLSSettings.ServerName == nil {
		sni, _ := params.get("sni")
		if sni == "" {
			sni = u.hostname
		}
		config.TLSSettings.ServerName = new(sni)
	}
	if alpnParam, ok := params.get("alpn"); ok && alpnParam != "" {
		config.TLSSettings.Alpn = dedupeTrim(strings.Split(alpnParam, ","))
	}
	if cc, ok := params.get("congestion_control"); ok && (cc == "bbr" || cc == "cubic" || cc == "new_reno") {
		config.TuicSettings.CongestionControl = new(cc)
	}
	if urm, ok := params.get("udp_relay_mode"); ok && (urm == "native" || urm == "quic") {
		config.TuicSettings.UDPRelayMode = new(urm)
	}
	if hbv, ok := params.get("heartbeat"); ok {
		if hb := normalizeDuration(hbv); hb != nil {
			config.TuicSettings.Heartbeat = hb
		}
	}
	if zrtt, ok := params.get("zero_rtt_handshake"); ok && zrtt != "" {
		config.TuicSettings.ZeroRTTHandshake = new(zrtt == "1" || zrtt == "true")
	}
	// tuicSettings 恒存在（TS 初始即 {}）——heartbeat/zrtt 缺省时 output 为空对象 {}
	return config, nil
}

func parseAnyTlsURL(u *jsURL) (*ServerConfig, error) {
	password, err := decodeURIComponentJS(u.username)
	if err != nil {
		return nil, err
	}
	base, err := parseBase(u, 443)
	if err != nil {
		return nil, err
	}
	if password == "" {
		return nil, fmt.Errorf("AnyTLS URL 缺少密码")
	}
	config := &ServerConfig{
		ID: newUUIDv4(), Name: base.name, Protocol: "anytls",
		Address: base.address, Port: base.port, Password: new(password),
	}
	at := &AnyTLSSettings{}
	atHas := false
	if v, ok := base.params.get("idle_session_check_interval"); ok {
		if d := normalizeDuration(v); d != nil {
			at.IdleSessionCheckInterval = d
			atHas = true
		}
	}
	if v, ok := base.params.get("idle_session_timeout"); ok {
		if d := normalizeDuration(v); d != nil {
			at.IdleSessionTimeout = d
			atHas = true
		}
	}
	if raw, ok := base.params.get("min_idle_session"); ok && strings.TrimSpace(raw) != "" {
		if n, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil {
			at.MinIdleSession = new(n)
			atHas = true
		}
	}
	if atHas {
		config.AnyTLSSettings = at
	}
	security, hasSecurity := base.params.get("security")
	if hasSecurity && security != "" {
		config.Security = new(security)
		if security == "tls" || security == "reality" {
			config.TLSSettings = parseTlsSettings(base.params)
		}
		if security == "reality" {
			config.RealitySettings = parseRealitySettings(base.params)
			if config.RealitySettings == nil {
				return nil, fmt.Errorf("Reality 节点缺少 pbk（public key）参数")
			}
		}
	} else {
		config.Security = new("tls")
		config.TLSSettings = parseTlsSettings(base.params)
	}
	return config, nil
}

func parseSnellURL(u *jsURL) (*ServerConfig, error) {
	var pskRaw string
	if u.hasPass {
		pskRaw = u.username + ":" + u.password
	} else {
		pskRaw = u.username
	}
	psk, err := decodeURIComponentJS(pskRaw)
	if err != nil {
		return nil, err
	}
	base, err := parseBase(u, 443)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(psk) == "" {
		return nil, fmt.Errorf("Snell URL 缺少 psk")
	}
	rawVersion := paramOrFallback(base.params, []string{"version", "v"}, "4")
	version := jsParseInt(rawVersion)
	if version != 4 && version != 6 {
		return nil, fmt.Errorf("Snell 版本不受支持（sing-box 仅支持 4/6）: %s", rawVersion)
	}
	snell := &SnellSettings{Version: float64(version)}
	obfs := ""
	if v, ok := base.params.get("obfs"); ok {
		obfs = v
	} else if v, ok := base.params.get("obfs-mode"); ok {
		obfs = v
	}
	obfs = strings.ToLower(obfs)
	if obfs != "" && obfs != "none" {
		if version == 4 && obfs == "http" {
			snell.ObfsMode = new("http")
			if host, ok := base.params.get("obfs-host"); ok && host != "" {
				snell.ObfsHost = new(host)
			}
		} else {
			return nil, fmt.Errorf("Snell obfs 不受支持: %s", obfs)
		}
	}
	if version == 6 {
		if mode, ok := base.params.get("mode"); ok && (mode == "unshaped" || mode == "unsafe-raw") {
			snell.Mode = new(mode)
		}
	}
	if reuse, ok := base.params.get("reuse"); ok && (reuse == "1" || reuse == "true") {
		snell.Reuse = new(true)
	}
	if network, ok := base.params.get("network"); ok && (network == "tcp" || network == "udp") {
		snell.Network = new(network)
	}
	if userkey, ok := base.params.get("userkey"); ok && userkey != "" {
		snell.Userkey = new(userkey)
	}
	return &ServerConfig{
		ID: newUUIDv4(), Name: base.name, Protocol: "snell",
		Address: base.address, Port: base.port,
		Password: new(psk), SnellSettings: snell,
	}, nil
}

func parseShadowsocksURL(u *jsURL) (*ServerConfig, error) {
	name := ""
	if len(u.hash) > 1 {
		if decoded, err := decodeURIComponentJS(u.hash[1:]); err == nil {
			name = decoded
		} else {
			return nil, err
		}
	}
	if name == "" {
		name = "Shadowsocks"
	}
	config := &ServerConfig{
		ID: newUUIDv4(), Protocol: "shadowsocks", Name: name,
		Address:             stripIpv6Brackets(u.hostname),
		Port:                float64(jsParseInt(u.port)),
		ShadowsocksSettings: &ShadowsocksSettings{},
	}
	userInfo := u.username
	userPassword := u.password
	if userInfo == "" {
		return nil, fmt.Errorf("Shadowsocks URL 缺少加密信息")
	}
	var method, password string
	decodedUserInfo, err := decodeURIComponentJS(userInfo)
	b64ok := false
	if err == nil {
		if decoded, derr := decodeBase64Utf8(decodedUserInfo); derr == nil {
			if isPrintableASCII(decoded) && strings.Contains(decoded, ":") {
				colonIdx := strings.IndexByte(decoded, ':')
				method = strings.TrimSpace(decoded[:colonIdx])
				password = strings.TrimSpace(decoded[colonIdx+1:])
				b64ok = true
			}
		}
	}
	if !b64ok {
		if userPassword != "" {
			di, err1 := decodeURIComponentJS(userInfo)
			dp, err2 := decodeURIComponentJS(userPassword)
			if err1 != nil {
				return nil, fmt.Errorf("Shadowsocks URL 格式错误: %s", err1.Error())
			}
			if err2 != nil {
				return nil, fmt.Errorf("Shadowsocks URL 格式错误: %s", err2.Error())
			}
			method = strings.TrimSpace(di)
			password = strings.TrimSpace(dp)
		} else if strings.Contains(userInfo, ":") {
			colonIdx := strings.IndexByte(userInfo, ':')
			di, err1 := decodeURIComponentJS(userInfo[:colonIdx])
			dp, err2 := decodeURIComponentJS(userInfo[colonIdx+1:])
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("Shadowsocks URL 格式错误: 无法解析加密方法和密码：既不是 Base64 编码，也不是明文格式")
			}
			method = strings.TrimSpace(di)
			password = strings.TrimSpace(dp)
		} else {
			return nil, fmt.Errorf("Shadowsocks URL 格式错误: 无法解析加密方法和密码：既不是 Base64 编码，也不是明文格式")
		}
	}
	if method == "" {
		return nil, fmt.Errorf("Shadowsocks URL 格式错误: 加密方法为空")
	}
	if password == "" {
		return nil, fmt.Errorf("Shadowsocks URL 格式错误: 密码为空")
	}
	config.ShadowsocksSettings.Method = method
	config.ShadowsocksSettings.Password = password

	params := parseQueryParams(u.search)
	if plugin, ok := params.get("plugin"); ok && plugin != "" {
		pluginParts := strings.Split(plugin, ";")
		pluginName := pluginParts[0]
		config.ShadowsocksSettings.Plugin = new(pluginName)
		if len(pluginParts) > 1 {
			config.ShadowsocksSettings.PluginOptions = new(strings.Join(pluginParts[1:], ";"))
		}
		if strings.Contains(pluginName, "shadow-tls") {
			stPassword, stPwOk := params.get("shadow-tls-password")
			stSni, stSniOk := params.get("shadow-tls-sni")
			stFp, _ := params.get("shadow-tls-fp")
			if stPwOk && stSniOk && stPassword != "" && stSni != "" {
				if stFp == "" {
					stFp = "chrome"
				}
				config.ShadowTLSSettings = &ShadowTLSSettings{
					Password: stPassword, SNI: stSni, Fingerprint: stFp,
				}
				if tlsPort, ok := params.get("shadow-tls-port"); ok && tlsPort != "" {
					config.ShadowTLSSettings.Port = new(float64(jsParseInt(tlsPort)))
				}
			}
		}
	}
	if config.ShadowTLSSettings == nil {
		stPassword, stPwOk := params.get("shadow-tls-password")
		stSni, stSniOk := params.get("shadow-tls-sni")
		stFp, _ := params.get("shadow-tls-fp")
		if stPwOk && stSniOk && stPassword != "" && stSni != "" {
			if stFp == "" {
				stFp = "chrome"
			}
			config.ShadowTLSSettings = &ShadowTLSSettings{
				Password: stPassword, SNI: stSni, Fingerprint: stFp,
			}
			if stPort, ok := params.get("shadow-tls-port"); ok && stPort != "" {
				config.ShadowTLSSettings.Port = new(float64(jsParseInt(stPort)))
			}
		}
	}
	if shadowTlsParam, ok := params.get("shadow-tls"); ok && shadowTlsParam != "" {
		if decodedParam, err := decodeBase64Utf8(shadowTlsParam); err == nil {
			var stlsConfig map[string]any
			if json.Unmarshal([]byte(decodedParam), &stlsConfig) == nil {
				pw, pwOk := stlsConfig["password"].(string)
				host, hostOk := stlsConfig["host"].(string)
				if pwOk && hostOk && pw != "" && host != "" {
					st := &ShadowTLSSettings{Password: pw, SNI: host, Fingerprint: "chrome"}
					if port, ok := stlsConfig["port"]; ok {
						if s, ok := port.(string); ok {
							st.Port = new(float64(jsParseInt(s)))
						}
					}
					config.ShadowTLSSettings = st
				}
			}
		}
	}
	return config, nil
}

func isPrintableASCII(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r > 0x7E {
			return false
		}
	}
	return true
}

func parseNaiveURL(u *jsURL) (*ServerConfig, error) {
	username, err := decodeURIComponentJS(u.username)
	if err != nil {
		return nil, err
	}
	password, err := decodeURIComponentJS(u.password)
	if err != nil {
		return nil, err
	}
	base, err := parseBase(u, 443)
	if err != nil {
		return nil, err
	}
	if username == "" || password == "" {
		return nil, fmt.Errorf("NaiveProxy URL 缺少用户名或密码")
	}
	config := &ServerConfig{
		ID: newUUIDv4(), Name: base.name, Protocol: "naive",
		Address: base.address, Port: base.port,
		Username: new(username), Password: new(password),
	}
	if network, ok := base.params.get("type"); ok && network != "" {
		if err := parseTransportSettings(config, base.params, network); err != nil {
			return nil, err
		}
	}
	config.Security = new("tls")
	config.TLSSettings = parseTlsSettings(base.params)
	if config.TLSSettings.ServerName == nil {
		config.TLSSettings.ServerName = new(base.address)
	}
	return config, nil
}

func parseVmessURL(url string) (*ServerConfig, error) {
	server, err := parseVmessInner(url)
	if err != nil {
		return nil, fmt.Errorf("VMess URL 解析失败: %s", err.Error())
	}
	return server, nil
}

func parseVmessInner(url string) (*ServerConfig, error) {
	base64Data := url[len("vmess://"):]
	jsonStr, err := decodeBase64Utf8(base64Data)
	if err != nil {
		return nil, fmt.Errorf("VMess 配置信息不完整")
	}
	var vmessData map[string]any
	if err := json.Unmarshal([]byte(jsonStr), &vmessData); err != nil {
		return nil, jsJSONError(err)
	}
	address, _ := vmessData["add"].(string)
	port := jsParseIntInterface(vmessData["port"])
	uuid, _ := vmessData["id"].(string)
	name, _ := vmessData["ps"].(string)
	if name == "" {
		name = fmt.Sprintf("%s:%d", address, port)
	}
	if address == "" || port == 0 || uuid == "" {
		return nil, fmt.Errorf("VMess 配置信息不完整")
	}
	alterID := 0
	if aid := jsParseIntInterface(vmessData["aid"]); aid != 0 {
		alterID = aid
	}
	scy := "auto"
	if s, ok := vmessData["scy"].(string); ok && s != "" {
		scy = s
	}
	config := &ServerConfig{
		ID: newUUIDv4(), Name: name, Protocol: "vmess",
		Address: address, Port: float64(port),
		UUID: new(uuid), AlterID: new(float64(alterID)),
		VmessSecurity: new(scy),
	}
	net := "tcp"
	if n, ok := vmessData["net"].(string); ok && n != "" {
		net = strings.ToLower(n)
	}
	getStr := func(k string) string {
		s, _ := vmessData[k].(string)
		return s
	}
	switch net {
	case "ws", "httpupgrade":
		if net == "ws" {
			config.Network = new("ws")
		} else {
			config.Network = new("httpupgrade")
		}
		ws := &WebSocketSettings{}
		if p := getStr("path"); p != "" {
			ws.Path = new(p)
		} else {
			ws.Path = new("/")
		}
		if h := getStr("host"); h != "" {
			ws.Headers = map[string]string{"Host": h}
		}
		config.WSSettings = ws
	case "h2", "http":
		config.Network = new("http")
		http := &HTTPSettings{}
		if p := getStr("path"); p != "" {
			http.Path = new(p)
		} else {
			http.Path = new("/")
		}
		if h := getStr("host"); h != "" {
			http.Host = strings.Split(h, ",")
		}
		config.HTTPSettings = http
	case "grpc":
		config.Network = new("grpc")
		config.GRPCSettings = &GrpcSettings{ServiceName: new(getStr("path"))}
	case "xhttp", "splithttp":
		config.Network = new("xhttp")
		xh := map[string]any{}
		xh["host"] = getStr("host")
		path := getStr("path")
		if path == "" {
			path = "/"
		}
		xh["path"] = path
		if m := getStr("mode"); m != "" {
			xh["mode"] = m
		}
		if extraRaw, ok := vmessData["extra"]; ok && extraRaw != nil {
			if s, ok := extraRaw.(string); ok {
				var extra any
				if json.Unmarshal([]byte(s), &extra) == nil {
					xh["extra"] = extra
				}
			} else {
				xh["extra"] = extraRaw
			}
		}
		parsed, err := parseXHttpSettings(xh)
		if err != nil {
			return nil, err
		}
		config.XHTTPSettings = parsed
	case "tcp", "raw", "none":
		config.Network = new("tcp")
	default:
		return nil, fmt.Errorf("不支持的传输层类型: %s", net)
	}
	if tls, ok := vmessData["tls"].(string); ok && tls == "tls" {
		config.Security = new("tls")
		tlsSettings := &TLSSettings{}
		sni := getStr("sni")
		if sni == "" {
			sni = getStr("host")
		}
		if sni == "" {
			sni = address
		}
		tlsSettings.ServerName = new(sni)
		allowInsecure := false
		if v, ok := vmessData["insecure"]; ok {
			if b, ok := v.(bool); ok && b {
				allowInsecure = true
			}
			if n, ok := v.(float64); ok && n == 1 {
				allowInsecure = true
			}
		}
		if v, ok := vmessData["allowInsecure"].(bool); ok && v {
			allowInsecure = true
		}
		tlsSettings.AllowInsecure = new(allowInsecure)
		fp := getStr("fp")
		if fp == "" {
			fp = "chrome"
		}
		tlsSettings.Fingerprint = new(fp)
		if alpnRaw, ok := vmessData["alpn"]; ok && alpnRaw != nil {
			var rawAlpn []string
			if arr, ok := alpnRaw.([]any); ok {
				for _, x := range arr {
					rawAlpn = append(rawAlpn, fmt.Sprintf("%v", x))
				}
			} else if s, ok := alpnRaw.(string); ok && s != "" {
				rawAlpn = strings.Split(s, ",")
			}
			if len(rawAlpn) > 0 {
				tlsSettings.Alpn = dedupeTrim(rawAlpn)
			}
		}
		config.TLSSettings = tlsSettings
	} else {
		config.Security = new("none")
	}
	return config, nil
}

func parseSocksURL(u *jsURL) (*ServerConfig, error) {
	base, err := parseBase(u, 1080)
	if err != nil {
		return nil, err
	}
	config := &ServerConfig{
		ID: newUUIDv4(), Name: base.name, Protocol: "socks",
		Address: base.address, Port: base.port,
		Network: new("tcp"), Security: new("none"),
	}
	if u.username != "" {
		decoded, derr := decodeURIComponentJS(u.username)
		if derr != nil {
			return nil, derr
		}
		config.Username = new(decoded)
	}
	if u.password != "" {
		decoded, derr := decodeURIComponentJS(u.password)
		if derr != nil {
			return nil, derr
		}
		config.Password = new(decoded)
	}
	return config, nil
}

func parseHttpURL(u *jsURL) (*ServerConfig, error) {
	isHttps := strings.Contains(u.protocol, "https")
	defaultPort := float64(80)
	if isHttps {
		defaultPort = 443
	}
	base, err := parseBase(u, defaultPort)
	if err != nil {
		return nil, err
	}
	config := &ServerConfig{
		ID: newUUIDv4(), Name: base.name, Protocol: "http",
		Address: base.address, Port: base.port,
		Network: new("tcp"),
	}
	if isHttps {
		config.Security = new("tls")
	} else {
		config.Security = new("none")
	}
	if u.username != "" {
		decoded, derr := decodeURIComponentJS(u.username)
		if derr != nil {
			return nil, derr
		}
		config.Username = new(decoded)
	}
	if u.password != "" {
		decoded, derr := decodeURIComponentJS(u.password)
		if derr != nil {
			return nil, derr
		}
		config.Password = new(decoded)
	}
	if isHttps {
		config.TLSSettings = parseTlsSettings(base.params)
		if config.TLSSettings.ServerName == nil {
			config.TLSSettings.ServerName = new(base.address)
		}
	}
	return config, nil
}

// parseTransportSettings：vless/trojan/naive 共用传输映射；未知类型整节点拒绝。
func parseTransportSettings(config *ServerConfig, params *queryParams, rawNetwork string) error {
	network := strings.ToLower(rawNetwork)
	switch network {
	case "ws":
		config.Network = new("ws")
		config.WSSettings = parseWebSocketSettings(params)
	case "httpupgrade":
		config.Network = new("httpupgrade")
		config.WSSettings = parseWebSocketSettings(params)
	case "grpc":
		config.Network = new("grpc")
		config.GRPCSettings = parseGrpcSettings(params)
	case "h2", "http":
		config.Network = new("http")
		config.HTTPSettings = parseHTTPSettings(params)
	case "xhttp", "splithttp":
		config.Network = new("xhttp")
		xh := map[string]any{}
		if v, ok := params.get("host"); ok && v != "" {
			xh["host"] = v
		}
		if v, ok := params.get("path"); ok && v != "" {
			xh["path"] = v
		}
		if v, ok := params.get("mode"); ok && v != "" {
			xh["mode"] = v
		}
		if extra, ok := params.get("extra"); ok && extra != "" {
			var parsed any
			if err := json.Unmarshal([]byte(extra), &parsed); err != nil {
				return jsJSONError(err)
			}
			xh["extra"] = parsed
		}
		parsed, err := parseXHttpSettings(xh)
		if err != nil {
			return err
		}
		config.XHTTPSettings = parsed
	case "tcp", "raw", "none":
		config.Network = new("tcp")
	default:
		return fmt.Errorf("不支持的传输层类型: %s", network)
	}
	return nil
}

func parseWebSocketSettings(params *queryParams) *WebSocketSettings {
	settings := &WebSocketSettings{}
	if path, ok := params.get("path"); ok && path != "" {
		settings.Path = new(path)
	}
	if host, ok := params.get("host"); ok && host != "" {
		settings.Headers = map[string]string{"Host": host}
	}
	if med, ok := params.get("maxEarlyData"); ok && med != "" {
		settings.MaxEarlyData = new(float64(jsParseInt(med)))
	}
	if edhn, ok := params.get("earlyDataHeaderName"); ok && edhn != "" {
		settings.EarlyDataHeaderName = new(edhn)
	}
	return settings
}

func parseGrpcSettings(params *queryParams) *GrpcSettings {
	settings := &GrpcSettings{}
	if sn, ok := params.get("serviceName"); ok && sn != "" {
		settings.ServiceName = new(sn)
	}
	if mode, ok := params.get("mode"); ok && mode == "multi" {
		settings.MultiMode = new(true)
	}
	return settings
}

func parseHTTPSettings(params *queryParams) *HTTPSettings {
	settings := &HTTPSettings{}
	if host, ok := params.get("host"); ok && host != "" {
		settings.Host = strings.Split(host, ",")
	}
	if path, ok := params.get("path"); ok && path != "" {
		settings.Path = new(path)
	}
	if method, ok := params.get("method"); ok && method != "" {
		settings.Method = new(method)
	}
	return settings
}

func parseTlsSettings(params *queryParams) *TLSSettings {
	settings := &TLSSettings{}
	sni := firstNonEmptyParam(params, "sni", "host", "peer")
	if sni != "" {
		settings.ServerName = new(sni)
	}
	if v, ok := firstNonEmptyParamOk(params, "allowInsecure", "insecure", "allow_insecure"); ok {
		settings.AllowInsecure = new(v == "1" || v == "true")
	}
	if alpn, ok := params.get("alpn"); ok && alpn != "" {
		settings.Alpn = dedupeTrim(strings.Split(alpn, ","))
	}
	fp := firstNonEmptyParam(params, "fp", "fingerprint")
	if fp != "" {
		settings.Fingerprint = new(fp)
	}
	return settings
}

func parseRealitySettings(params *queryParams) *RealitySettings {
	publicKey, ok := params.get("pbk")
	if !ok || publicKey == "" {
		return nil
	}
	settings := &RealitySettings{PublicKey: publicKey}
	if sid, ok := params.get("sid"); ok && sid != "" {
		settings.ShortID = new(sid)
	}
	return settings
}

// parseHysteria1：hysteria:// v1 分享链 → mihomo 兼容 custom 节点。
func parseHysteria1(u *jsURL) (*ServerConfig, error) {
	base, err := parseBase(u, 443)
	if err != nil {
		return nil, err
	}
	auth, _ := base.params.get("auth")
	if auth == "" {
		return nil, fmt.Errorf("Hysteria URL 缺少 auth")
	}
	outbound := map[string]any{
		"name": base.name, "type": "hysteria", "server": base.address,
		"port": base.port, "auth-str": auth,
	}
	sni := firstNonEmptyParam(base.params, "peer", "sni")
	if sni != "" {
		outbound["sni"] = sni
	}
	if insecure, ok := base.params.get("insecure"); ok && (insecure == "1" || insecure == "true") {
		outbound["skip-cert-verify"] = true
	}
	pairs := [][2]string{
		{"upmbps", "up"}, {"downmbps", "down"}, {"obfs", "obfs"}, {"protocol", "protocol"},
		{"mport", "ports"}, {"ca-str", "ca-str"}, {"fingerprint", "fingerprint"}, {"alpn", "alpn"},
	}
	for _, pair := range pairs {
		value, ok := base.params.get(pair[0])
		if !ok || value == "" {
			continue
		}
		if pair[0] == "alpn" {
			var alpn []string
			for _, v := range strings.Split(value, ",") {
				if t := strings.TrimSpace(v); t != "" {
					alpn = append(alpn, t)
				}
			}
			outbound[pair[1]] = alpn
		} else if pair[0] == "upmbps" || pair[0] == "downmbps" {
			n, err := strconv.ParseFloat(value, 64)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("Hysteria %s 无效", pair[0])
			}
			outbound[pair[1]] = n
		} else {
			outbound[pair[1]] = value
		}
	}
	return &ServerConfig{
		ID: newUUIDv4(), Name: base.name, Protocol: "custom",
		Address: base.address, Port: base.port,
		CompatibilitySettings: &CompatibilitySettings{Engine: "mihomo", Outbound: outbound},
	}, nil
}

// parseWireguard：wireguard:// / wg:// 分享链。
func parseWireguard(u *jsURL) (*ServerConfig, error) {
	base, err := parseBase(u, 51820)
	if err != nil {
		return nil, err
	}
	privateKey := ""
	if u.username != "" {
		decoded, derr := decodeURIComponentJS(u.username)
		if derr != nil {
			return nil, derr
		}
		privateKey = decoded
	}
	peerPublicKey, _ := base.params.get("publickey")
	if privateKey == "" || peerPublicKey == "" {
		return nil, fmt.Errorf("WireGuard URL 缺少私钥或对端公钥")
	}
	var localAddress []string
	if addr, ok := base.params.get("address"); ok {
		for _, v := range strings.Split(addr, ",") {
			if t := strings.TrimSpace(v); t != "" {
				localAddress = append(localAddress, t)
			}
		}
	}
	if len(localAddress) == 0 {
		return nil, fmt.Errorf("WireGuard URL 缺少 address 本地隧道地址")
	}
	wg := &WireGuardSettings{
		PrivateKey: privateKey, LocalAddress: localAddress, PeerPublicKey: peerPublicKey,
	}
	if psk, ok := base.params.get("presharedkey"); ok && psk != "" {
		wg.PreSharedKey = new(psk)
	}
	if allowed, ok := base.params.get("allowedips"); ok && allowed != "" {
		for _, v := range strings.Split(allowed, ",") {
			if t := strings.TrimSpace(v); t != "" {
				wg.AllowedIPs = append(wg.AllowedIPs, t)
			}
		}
	}
	if reservedParam, ok := base.params.get("reserved"); ok && reservedParam != "" {
		var reserved []float64
		bad := false
		for _, v := range strings.Split(reservedParam, ",") {
			t := strings.TrimSpace(v)
			if t == "" {
				continue
			}
			n, err := strconv.ParseFloat(t, 64)
			if err != nil {
				n = 0 / 1 // NaN 语义：Number(非数字)
				bad = true
				reserved = append(reserved, -1) // 占位，下面统一判
				continue
			}
			reserved = append(reserved, n)
		}
		if bad || len(reserved) != 3 {
			return nil, fmt.Errorf("WireGuard reserved 须为三个 0-255 字节")
		}
		for _, v := range reserved {
			if v != float64(int(v)) || v < 0 || v > 255 {
				return nil, fmt.Errorf("WireGuard reserved 须为三个 0-255 字节")
			}
		}
		wg.Reserved = reserved
	}
	if mtuParam, ok := base.params.get("mtu"); ok {
		n, err := strconv.ParseFloat(mtuParam, 64)
		if err != nil || mtuParam == "" || n != float64(int64(n)) || n < 576 || n > 65535 {
			return nil, fmt.Errorf("WireGuard mtu 无效")
		}
		wg.MTU = new(n)
	}
	if keepaliveParam, ok := base.params.get("keepalive"); ok {
		n, err := strconv.ParseFloat(keepaliveParam, 64)
		if err != nil || keepaliveParam == "" || n != float64(int64(n)) || n < 0 || n > 65535 {
			return nil, fmt.Errorf("WireGuard keepalive 无效")
		}
		wg.PersistentKeepalive = new(n)
	}
	return &ServerConfig{
		ID: newUUIDv4(), Name: base.name, Protocol: "wireguard",
		Address: base.address, Port: base.port,
		WireGuardSettings: wg,
	}, nil
}

// parseSsr：ssr:// URL-safe base64 分享格式 → mihomo custom。
func parseSsr(url string) (*ServerConfig, error) {
	decode := func(value string) (string, error) {
		stripped := regexp.MustCompile(`\s+`).ReplaceAllString(value, "")
		if !regexp.MustCompile(`^[A-Za-z0-9_+/-]*={0,2}$`).MatchString(stripped) {
			return "", fmt.Errorf("Invalid SSR Base64")
		}
		return decodeBase64Utf8(value)
	}
	decoded, err := decode(url[len("ssr://"):])
	if err != nil {
		return nil, err
	}
	parts := strings.SplitN(decoded, "/?", 2)
	main := parts[0]
	query := ""
	if len(parts) == 2 {
		query = parts[1]
	}
	m := regexp.MustCompile(`^(.*):(\d+):([^:]+):([^:]+):([^:]+):([^:]*)$`).FindStringSubmatch(main)
	if m == nil {
		return nil, fmt.Errorf("Invalid SSR fields")
	}
	host, portText, protocol, cipher, obfs, encodedPassword := m[1], m[2], m[3], m[4], m[5], m[6]
	address := stripIpv6Brackets(host)
	port, _ := strconv.ParseFloat(portText, 64)
	password, err := decode(encodedPassword)
	if err != nil {
		return nil, err
	}
	if address == "" || password == "" || port < 1 || port > 65535 {
		return nil, fmt.Errorf("Invalid SSR address, port or password")
	}
	params := parseQueryParams(query)
	name := ""
	if v, ok := params.get("remarks"); ok {
		if d, err := decode(v); err == nil {
			name = d
		}
	}
	if name == "" {
		name = fmt.Sprintf("%s:%s", address, formatJSNumber(port))
	}
	outbound := map[string]any{
		"name": name, "type": "ssr", "server": address, "port": port,
		"password": password, "cipher": cipher, "protocol": protocol, "obfs": obfs,
	}
	for i, k := range params.keys {
		if k == "remarks" {
			continue
		}
		field := k
		if k == "obfsparam" {
			field = "obfs-param"
		} else if k == "protoparam" {
			field = "protocol-param"
		}
		if d, err := decode(params.values[i]); err == nil {
			outbound[field] = d
		}
	}
	ssrNow := nowISO() // TS: const now = new Date().toISOString() 单点取值
	return &ServerConfig{
		ID: newUUIDv4(), Name: name, Protocol: "custom",
		Address: address, Port: port,
		CompatibilitySettings: &CompatibilitySettings{Engine: "mihomo", Outbound: outbound},
		CreatedAt:             new(ssrNow),
		UpdatedAt:             new(ssrNow),
	}, nil
}

// ---- 参数工具 ----

func paramOr(params *queryParams, key, def string) string {
	if v, ok := params.get(key); ok && v != "" {
		return v
	}
	return def
}

func paramOrFallback(params *queryParams, keys []string, def string) string {
	for _, k := range keys {
		if v, ok := params.get(k); ok {
			return v
		}
	}
	return def
}

func firstNonEmptyParam(params *queryParams, keys ...string) string {
	for _, k := range keys {
		if v, ok := params.get(k); ok && v != "" {
			return v
		}
	}
	return ""
}

func firstNonEmptyParamOk(params *queryParams, keys ...string) (string, bool) {
	for _, k := range keys {
		if v, ok := params.get(k); ok {
			// JS `params.get('allowInsecure') || params.get(...)` 链：空串是 falsy 继续下探
			if v != "" {
				return v, true
			}
		}
	}
	return "", false
}

// jsParseInt：JS parseInt(string) 语义——前导空白、可选符号、最长数字前缀、无数字 NaN(→0)。
func jsParseInt(s string) int {
	s = strings.TrimLeft(s, " \t\n\r")
	if s == "" {
		return 0
	}
	i := 0
	neg := false
	if s[0] == '-' {
		neg = true
		i++
	} else if s[0] == '+' {
		i++
	}
	// 0x 前缀（parseInt 默认推断十六进制）
	if i+1 < len(s) && s[i] == '0' && (s[i+1] == 'x' || s[i+1] == 'X') {
		j := i + 2
		start := j
		for j < len(s) && isHex(s[j]) {
			j++
		}
		if j == start {
			return 0
		}
		n, _ := strconv.ParseInt(s[start:j], 16, 64)
		if neg {
			n = -n
		}
		return int(n)
	}
	start := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == start {
		return 0
	}
	n, err := strconv.Atoi(s[start:i])
	if err != nil {
		return 0
	}
	if neg {
		n = -n
	}
	return n
}

func jsParseIntInterface(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case string:
		return jsParseInt(x)
	}
	return 0
}

// parseXHttpSettings：core-capabilities.ts 同名校验——host/path 须 string、mode 枚举、extra 须 object。
func parseXHttpSettings(value any) (map[string]any, error) {
	m, ok := objOf(value)
	if !ok || m == nil {
		return nil, fmt.Errorf("XHTTP settings must be an object")
	}
	settings := deepCopyMap(m)
	for _, key := range []string{"host", "path"} {
		if v, ok := settings[key]; ok {
			if _, isStr := v.(string); !isStr {
				return nil, fmt.Errorf("Invalid XHTTP %s", key)
			}
		}
	}
	if v, ok := settings["mode"]; ok {
		s, isStr := v.(string)
		if !isStr || (s != "auto" && s != "packet-up" && s != "stream-up" && s != "stream-one") {
			return nil, fmt.Errorf("Invalid XHTTP mode")
		}
	}
	if v, ok := settings["extra"]; ok {
		if v == nil {
			return nil, fmt.Errorf("Invalid XHTTP extra")
		}
		if _, isMap := objOf(v); !isMap {
			return nil, fmt.Errorf("Invalid XHTTP extra")
		}
	}
	return settings, nil
}

func deepCopyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopyAny(v)
	}
	return out
}

// deepCopyValue：任意对象（含 orderedMap）深拷贝为普通 map。
func deepCopyValue(v any) map[string]any {
	m, ok := objOf(v)
	if !ok {
		return nil
	}
	return deepCopyMap(m)
}

func deepCopyAny(v any) any {
	switch x := v.(type) {
	case orderedMap:
		return deepCopyMap(x.values)
	case *orderedMap:
		if x != nil {
			return deepCopyMap(x.values)
		}
		return nil
	case map[string]any:
		return deepCopyMap(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = deepCopyAny(item)
		}
		return out
	}
	return v
}

// jsJSONError：把 Go encoding/json 的错误文本映射为 V8 JSON.parse 的同义文本。
// 完整映射表不可穷举（V8 22+ 为带语境的 "… is not valid JSON" 句式）；覆盖解析链实际
// 可命中面：空输入/截断（EOF）——订阅侧 base64 乱码、extra 截断恒归此两类之一。
func jsJSONError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if msg == "unexpected end of JSON input" {
		return fmt.Errorf("Unexpected end of JSON input")
	}
	return err
}
