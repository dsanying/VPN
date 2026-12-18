package core

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// GenerateShareURL：TS ProtocolParser.generateUrl 的 Go 移植（ServerConfig map → 分享链接）。
// 字段与解析侧对称；不支持的协议明确报错。
func GenerateShareURL(server map[string]any) (string, error) {
	raw, err := json.Marshal(server)
	if err != nil {
		return "", err
	}
	var config ServerConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		return "", err
	}
	if config.CompatibilitySettings != nil && config.CompatibilitySettings.Engine == "mihomo" {
		outboundType, _ := config.CompatibilitySettings.Outbound["type"].(string)
		if outboundType == "ssr" {
			return generateSSRURL(config)
		}
		if outboundType == "hysteria" {
			return generateHysteria1URL(config)
		}
	}
	switch strings.ToLower(config.Protocol) {
	case "vless":
		return generateVlessURL(config)
	case "trojan":
		return generateTrojanURL(config)
	case "hysteria2":
		return generateHysteria2URL(config)
	case "shadowsocks":
		return generateShadowsocksURL(config)
	case "anytls":
		return generateAnyTLSURL(config)
	case "snell":
		return generateSnellURL(config)
	case "tuic":
		return generateTuicURL(config)
	case "naive":
		return generateNaiveURL(config)
	case "vmess":
		return generateVmessURL(config)
	case "socks":
		return generateSocksURL(config)
	case "http":
		return generateHTTPURL(config)
	case "wireguard":
		return generateWireguardURL(config)
	}
	return "", fmt.Errorf("不支持的协议: %s", config.Protocol)
}

// shareQuery 保持参数写入顺序（TS URLSearchParams 语义；重复 set 覆盖）。
type shareQuery struct {
	order  []string
	values map[string]string
}

func (q *shareQuery) set(key, value string) {
	if q.values == nil {
		q.values = map[string]string{}
	}
	if _, exists := q.values[key]; !exists {
		q.order = append(q.order, key)
	}
	q.values[key] = value
}

func (q *shareQuery) encode() string {
	parts := make([]string, 0, len(q.order))
	for _, key := range q.order {
		parts = append(parts, url.QueryEscape(key)+"="+url.QueryEscape(q.values[key]))
	}
	return strings.Join(parts, "&")
}

func encodeShareComponent(value string) string {
	return strings.ReplaceAll(url.QueryEscape(value), "+", "%20")
}

func shareHostPort(config ServerConfig) string {
	return net.JoinHostPort(config.Address, strconv.Itoa(config.Port))
}

func encodeShareName(config ServerConfig) string {
	name := config.Name
	if name == "" {
		name = shareHostPort(config)
	}
	return encodeShareComponent(name)
}

func buildShareURL(scheme, credentials string, config ServerConfig, params *shareQuery) string {
	query := ""
	if params != nil {
		if encoded := params.encode(); encoded != "" {
			query = "?" + encoded
		}
	}
	return fmt.Sprintf("%s://%s@%s%s#%s", scheme, credentials, shareHostPort(config), query, encodeShareName(config))
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func tsScalarString(value any) (string, bool) {
	switch v := value.(type) {
	case string:
		return v, true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case int:
		return strconv.Itoa(v), true
	case int64:
		return strconv.FormatInt(v, 10), true
	case bool:
		if v {
			return "true", true
		}
		return "false", true
	}
	return "", false
}

func appendTransportParams(params *shareQuery, config ServerConfig) {
	network := derefString(config.Network)
	if network != "" {
		params.set("type", network)
	}
	if network == "xhttp" && config.XHTTPSettings != nil {
		for _, key := range []string{"host", "path", "mode"} {
			if value, ok := config.XHTTPSettings[key].(string); ok {
				params.set(key, value)
			}
		}
		merged := map[string]any{}
		if extra, ok := config.XHTTPSettings["extra"].(map[string]any); ok {
			for key, value := range extra {
				merged[key] = value
			}
		}
		for key, value := range config.XHTTPSettings {
			switch key {
			case "host", "path", "mode", "extra":
				continue
			}
			merged[key] = value
		}
		if len(merged) > 0 {
			encoded, _ := json.Marshal(merged)
			params.set("extra", string(encoded))
		}
	}
	if (network == "ws" || network == "httpupgrade") && config.WSSettings != nil {
		if path := derefString(config.WSSettings.Path); path != "" {
			params.set("path", path)
		}
		if host := config.WSSettings.Headers["Host"]; host != "" {
			params.set("host", host)
		}
		if config.WSSettings.MaxEarlyData != nil {
			params.set("maxEarlyData", strconv.Itoa(*config.WSSettings.MaxEarlyData))
		}
		if name := derefString(config.WSSettings.EarlyDataHeaderName); name != "" {
			params.set("earlyDataHeaderName", name)
		}
	}
	if network == "grpc" && config.GRPCSettings != nil {
		if name := derefString(config.GRPCSettings.ServiceName); name != "" {
			params.set("serviceName", name)
		}
		if config.GRPCSettings.MultiMode {
			params.set("mode", "multi")
		}
	}
	if network == "http" && config.HTTPSettings != nil {
		if len(config.HTTPSettings.Host) > 0 {
			params.set("host", strings.Join(config.HTTPSettings.Host, ","))
		}
		if path := derefString(config.HTTPSettings.Path); path != "" {
			params.set("path", path)
		}
		if method := derefString(config.HTTPSettings.Method); method != "" {
			params.set("method", method)
		}
	}
}

func appendSecurityParams(params *shareQuery, config ServerConfig) {
	if security := derefString(config.Security); security != "" {
		params.set("security", security)
	}
	if tls := config.TLSSettings; tls != nil {
		if sni := derefString(tls.ServerName); sni != "" {
			params.set("sni", sni)
		}
		if tls.AllowInsecure {
			params.set("allowInsecure", "1")
		}
		if len(tls.Alpn) > 0 {
			params.set("alpn", strings.Join(tls.Alpn, ","))
		}
		if fp := derefString(tls.Fingerprint); fp != "" {
			params.set("fp", fp)
		}
	}
	if derefString(config.Security) == "reality" && config.RealitySettings != nil {
		params.set("pbk", config.RealitySettings.PublicKey)
		if sid := derefString(config.RealitySettings.ShortID); sid != "" {
			params.set("sid", sid)
		}
	}
}

func generateVlessURL(config ServerConfig) (string, error) {
	params := &shareQuery{}
	if config.Encryption != nil && *config.Encryption != "" {
		params.set("encryption", *config.Encryption)
	}
	if config.Flow != nil && *config.Flow != "" {
		params.set("flow", *config.Flow)
	}
	appendTransportParams(params, config)
	appendSecurityParams(params, config)
	return buildShareURL("vless", derefString(config.UUID), config, params), nil
}

func generateTrojanURL(config ServerConfig) (string, error) {
	params := &shareQuery{}
	appendTransportParams(params, config)
	appendSecurityParams(params, config)
	return buildShareURL("trojan", encodeShareComponent(derefString(config.Password)), config, params), nil
}

func generateHysteria2URL(config ServerConfig) (string, error) {
	params := &shareQuery{}
	if h := config.Hysteria2Settings; h != nil {
		if h.UpMbps > 0 {
			params.set("up_mbps", strconv.Itoa(h.UpMbps))
		}
		if h.DownMbps > 0 {
			params.set("down_mbps", strconv.Itoa(h.DownMbps))
		}
		if h.Obfs != nil {
			obfsType := derefString(h.Obfs.Type)
			if obfsType == "" {
				obfsType = "salamander"
			}
			params.set("obfs", obfsType)
			if password := derefString(h.Obfs.Password); password != "" {
				params.set("obfs-password", password)
			}
		}
		if network := derefString(h.Network); network != "" {
			params.set("network", network)
		}
	}
	if tls := config.TLSSettings; tls != nil {
		if sni := derefString(tls.ServerName); sni != "" {
			params.set("sni", sni)
		}
		if tls.AllowInsecure {
			params.set("insecure", "1")
		}
		if len(tls.Alpn) > 0 {
			params.set("alpn", strings.Join(tls.Alpn, ","))
		}
	}
	return buildShareURL("hysteria2", encodeShareComponent(derefString(config.Password)), config, params), nil
}

func generateTuicURL(config ServerConfig) (string, error) {
	params := &shareQuery{}
	if tls := config.TLSSettings; tls != nil {
		if sni := derefString(tls.ServerName); sni != "" {
			params.set("sni", sni)
		}
		if tls.AllowInsecure {
			params.set("allow_insecure", "1")
		}
		if len(tls.Alpn) > 0 {
			params.set("alpn", strings.Join(tls.Alpn, ","))
		}
	}
	if tuic := config.TuicSettings; tuic != nil {
		if cc := derefString(tuic.CongestionControl); cc != "" {
			params.set("congestion_control", cc)
		}
		if mode := derefString(tuic.UDPRelayMode); mode != "" {
			params.set("udp_relay_mode", mode)
		}
		if heartbeat, ok := tsScalarString(tuic.Heartbeat); ok && heartbeat != "" && heartbeat != "0" {
			params.set("heartbeat", heartbeat)
		}
		if tuic.ZeroRTTHandshake != nil {
			if *tuic.ZeroRTTHandshake {
				params.set("zero_rtt_handshake", "1")
			} else {
				params.set("zero_rtt_handshake", "0")
			}
		}
	}
	query := ""
	if encoded := params.encode(); encoded != "" {
		query = "?" + encoded
	}
	credentials := encodeShareComponent(derefString(config.UUID) + ":" + derefString(config.Password))
	name := encodeShareComponent(config.Name)
	return fmt.Sprintf("tuic://%s@%s%s#%s", credentials, shareHostPort(config), query, name), nil
}

func generateNaiveURL(config ServerConfig) (string, error) {
	credentials := encodeShareComponent(derefString(config.Username)) + ":" + encodeShareComponent(derefString(config.Password))
	return buildShareURL("http2", credentials, config, &shareQuery{}), nil
}

func generateVmessURL(config ServerConfig) (string, error) {
	port := strconv.Itoa(config.Port)
	alterID := 0
	if config.AlterID != nil {
		alterID = *config.AlterID
	}
	security := derefString(config.VmessSecurity)
	if security == "" {
		security = "auto"
	}
	network := derefString(config.Network)
	if network == "" {
		network = "tcp"
	}
	vmess := map[string]any{
		"v":    "2",
		"ps":   config.Name,
		"add":  config.Address,
		"port": port,
		"id":   derefString(config.UUID),
		"aid":  strconv.Itoa(alterID),
		"scy":  security,
		"net":  network,
		"type": "none",
		"host": "",
		"path": "",
		"tls":  "",
	}
	if derefString(config.Security) == "tls" {
		vmess["tls"] = "tls"
	}
	if (network == "ws" || network == "httpupgrade") && config.WSSettings != nil {
		path := derefString(config.WSSettings.Path)
		if path == "" {
			path = "/"
		}
		vmess["path"] = path
		vmess["host"] = config.WSSettings.Headers["Host"]
	} else if network == "http" && config.HTTPSettings != nil {
		path := derefString(config.HTTPSettings.Path)
		if path == "" {
			path = "/"
		}
		vmess["path"] = path
		vmess["host"] = strings.Join(config.HTTPSettings.Host, ",")
	} else if network == "xhttp" && config.XHTTPSettings != nil {
		path, _ := config.XHTTPSettings["path"].(string)
		if path == "" {
			path = "/"
		}
		vmess["path"] = path
		if host, ok := config.XHTTPSettings["host"].(string); ok {
			vmess["host"] = host
		}
		if mode, ok := config.XHTTPSettings["mode"].(string); ok {
			vmess["mode"] = mode
		}
		extra := map[string]any{}
		if rawExtra, ok := config.XHTTPSettings["extra"].(map[string]any); ok {
			for key, value := range rawExtra {
				extra[key] = value
			}
		}
		for key, value := range config.XHTTPSettings {
			switch key {
			case "host", "path", "mode", "extra":
				continue
			}
			extra[key] = value
		}
		vmess["extra"] = extra
	} else if network == "grpc" && config.GRPCSettings != nil {
		vmess["path"] = derefString(config.GRPCSettings.ServiceName)
	}
	if derefString(config.Security) == "tls" && config.TLSSettings != nil {
		vmess["sni"] = derefString(config.TLSSettings.ServerName)
		vmess["fp"] = derefString(config.TLSSettings.Fingerprint)
		if len(config.TLSSettings.Alpn) > 0 {
			vmess["alpn"] = strings.Join(config.TLSSettings.Alpn, ",")
		}
	}
	encoded, err := json.Marshal(vmess)
	if err != nil {
		return "", err
	}
	return "vmess://" + base64.StdEncoding.EncodeToString(encoded), nil
}

func generateShadowsocksURL(config ServerConfig) (string, error) {
	if config.ShadowsocksSettings == nil {
		return "", errors.New("Shadowsocks 配置不完整")
	}
	ss := config.ShadowsocksSettings
	userInfo := base64.StdEncoding.EncodeToString([]byte(ss.Method + ":" + ss.Password))
	params := &shareQuery{}
	if ss.Plugin != nil && *ss.Plugin != "" {
		plugin := *ss.Plugin
		if ss.PluginOptions != nil && *ss.PluginOptions != "" {
			plugin += ";" + *ss.PluginOptions
		}
		params.set("plugin", plugin)
	}
	if st := config.ShadowTLSSettings; st != nil {
		params.set("shadow-tls-password", st.Password)
		params.set("shadow-tls-sni", st.SNI)
		if st.Fingerprint != nil && *st.Fingerprint != "" {
			params.set("shadow-tls-fp", *st.Fingerprint)
		}
		if st.Port != nil && *st.Port != 0 {
			params.set("shadow-tls-port", strconv.Itoa(*st.Port))
		}
	}
	return buildShareURL("ss", userInfo, config, params), nil
}

func generateAnyTLSURL(config ServerConfig) (string, error) {
	params := &shareQuery{}
	appendSecurityParams(params, config)
	if anyTLS := config.AnyTLSSettings; anyTLS != nil {
		if interval, ok := tsScalarString(anyTLS.IdleSessionCheckInterval); ok && interval != "" && interval != "0" {
			params.set("idle_session_check_interval", interval)
		}
		if timeout, ok := tsScalarString(anyTLS.IdleSessionTimeout); ok && timeout != "" && timeout != "0" {
			params.set("idle_session_timeout", timeout)
		}
		if anyTLS.MinIdleSession != nil {
			params.set("min_idle_session", strconv.Itoa(*anyTLS.MinIdleSession))
		}
	}
	return buildShareURL("anytls", encodeShareComponent(derefString(config.Password)), config, params), nil
}

func generateSnellURL(config ServerConfig) (string, error) {
	params := &shareQuery{}
	version := 4
	var snell *SnellSettings
	if config.SnellSettings != nil {
		snell = config.SnellSettings
		if snell.Version != 0 {
			version = snell.Version
		}
	}
	params.set("version", strconv.Itoa(version))
	if snell != nil {
		if version == 4 && derefString(snell.ObfsMode) == "http" {
			params.set("obfs", "http")
			if host := derefString(snell.ObfsHost); host != "" {
				params.set("obfs-host", host)
			}
		}
		if version == 6 {
			if mode := derefString(snell.Mode); mode != "" && mode != "default" {
				params.set("mode", mode)
			}
		}
		if snell.Reuse {
			params.set("reuse", "1")
		}
		if network := derefString(snell.Network); network != "" {
			params.set("network", network)
		}
		if userkey := derefString(snell.Userkey); userkey != "" {
			params.set("userkey", userkey)
		}
	}
	psk := encodeShareComponent(derefString(config.Password))
	return buildShareURL("snell", psk, config, params), nil
}

func generateSocksURL(config ServerConfig) (string, error) {
	username := encodeShareComponent(derefString(config.Username))
	password := encodeShareComponent(derefString(config.Password))
	credentials := ""
	if username != "" || password != "" {
		credentials = username + ":" + password + "@"
	}
	return fmt.Sprintf("socks5://%s%s#%s", credentials, shareHostPort(config), encodeShareName(config)), nil
}

func generateHTTPURL(config ServerConfig) (string, error) {
	prefix := "http://"
	if derefString(config.Security) == "tls" {
		prefix = "https://"
	}
	username := encodeShareComponent(derefString(config.Username))
	password := encodeShareComponent(derefString(config.Password))
	credentials := ""
	if username != "" || password != "" {
		credentials = username + ":" + password + "@"
	}
	return fmt.Sprintf("%s%s%s#%s", prefix, credentials, shareHostPort(config), encodeShareName(config)), nil
}

func generateWireguardURL(config ServerConfig) (string, error) {
	wg := config.WireGuardSettings
	if wg == nil || wg.PrivateKey == "" || wg.PeerPublicKey == "" || len(wg.LocalAddress) == 0 {
		return "", errors.New("WireGuard 节点缺少私钥、对端公钥或本地地址")
	}
	if (wg.AllowInternet != nil && !*wg.AllowInternet) ||
		(wg.AlwaysRouteSubnets != nil && !*wg.AlwaysRouteSubnets) ||
		wg.ReverseMesh || wg.WarpDevice != nil {
		return "", errors.New("WireGuard 分享链接不支持该节点的组网/WARP 语义，请导出完整配置")
	}
	params := &shareQuery{}
	params.set("publickey", wg.PeerPublicKey)
	params.set("address", strings.Join(wg.LocalAddress, ","))
	if wg.PreSharedKey != nil && *wg.PreSharedKey != "" {
		params.set("presharedkey", *wg.PreSharedKey)
	}
	if len(wg.AllowedIPs) > 0 {
		params.set("allowedips", strings.Join(wg.AllowedIPs, ","))
	}
	if len(wg.Reserved) > 0 {
		parts := make([]string, 0, len(wg.Reserved))
		for _, v := range wg.Reserved {
			parts = append(parts, strconv.Itoa(v))
		}
		params.set("reserved", strings.Join(parts, ","))
	}
	if wg.MTU > 0 {
		params.set("mtu", strconv.Itoa(wg.MTU))
	}
	if wg.PersistentKeepalive > 0 {
		params.set("keepalive", strconv.Itoa(wg.PersistentKeepalive))
	}
	query := ""
	if encoded := params.encode(); encoded != "" {
		query = "?" + encoded
	}
	return fmt.Sprintf("wireguard://%s@%s%s#%s", encodeShareComponent(wg.PrivateKey), shareHostPort(config), query, encodeShareName(config)), nil
}

func generateHysteria1URL(config ServerConfig) (string, error) {
	if config.CompatibilitySettings == nil {
		return "", errors.New("Hysteria 节点缺少 auth-str，无法导出分享链接")
	}
	raw := config.CompatibilitySettings.Outbound
	auth, _ := raw["auth-str"].(string)
	if auth == "" {
		return "", errors.New("Hysteria 节点缺少 auth-str，无法导出分享链接")
	}
	params := &shareQuery{}
	params.set("auth", auth)
	if sni, ok := raw["sni"].(string); ok && sni != "" {
		params.set("peer", sni)
	}
	if insecure, ok := raw["skip-cert-verify"].(bool); ok && insecure {
		params.set("insecure", "1")
	}
	for _, field := range [][2]string{
		{"up", "upmbps"}, {"down", "downmbps"}, {"obfs", "obfs"},
		{"protocol", "protocol"}, {"ports", "mport"}, {"ca-str", "ca-str"},
		{"fingerprint", "fingerprint"},
	} {
		value, present := raw[field[0]]
		if !present || value == nil {
			continue
		}
		if text, ok := tsScalarString(value); ok && text != "" {
			params.set(field[1], text)
		}
	}
	if alpn, ok := raw["alpn"].([]any); ok && len(alpn) > 0 {
		parts := make([]string, 0, len(alpn))
		for _, item := range alpn {
			if text, ok := item.(string); ok {
				parts = append(parts, text)
			}
		}
		if len(parts) > 0 {
			params.set("alpn", strings.Join(parts, ","))
		}
	}
	return fmt.Sprintf("hysteria://%s?%s#%s", shareHostPort(config), params.encode(), encodeShareName(config)), nil
}

func generateSSRURL(config ServerConfig) (string, error) {
	if config.CompatibilitySettings == nil {
		return "", errors.New("SSR 节点缺少兼容配置")
	}
	raw := config.CompatibilitySettings.Outbound
	encode := func(value string) string {
		return base64.RawURLEncoding.EncodeToString([]byte(value))
	}
	protocol, _ := raw["protocol"].(string)
	cipher, _ := raw["cipher"].(string)
	obfs, _ := raw["obfs"].(string)
	password, _ := raw["password"].(string)
	params := &shareQuery{}
	params.set("remarks", encode(config.Name))
	keys := make([]string, 0, len(raw))
	for key := range raw {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		switch key {
		case "type", "name", "server", "port", "password", "cipher", "protocol", "obfs":
			continue
		}
		text, ok := raw[key].(string)
		if !ok {
			return "", fmt.Errorf("SSR share format cannot represent %s; export native config instead", key)
		}
		paramKey := key
		if key == "obfs-param" {
			paramKey = "obfsparam"
		} else if key == "protocol-param" {
			paramKey = "protoparam"
		}
		params.set(paramKey, encode(text))
	}
	main := fmt.Sprintf("%s:%s:%s:%s:%s/?%s", shareHostPort(config), protocol, cipher, obfs, encode(password), params.encode())
	return "ssr://" + encode(main), nil
}
