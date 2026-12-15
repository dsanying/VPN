package subscription

import (
	"fmt"
	"strings"
)

// xray-import.ts 的 Go 移植。

var xraySupported = map[string]bool{"vmess": true, "vless": true, "trojan": true, "shadowsocks": true}
var xrayInternal = map[string]bool{"freedom": true, "blackhole": true, "dns": true, "loopback": true}

type XrayParseResult struct {
	Servers  []*ServerConfig
	Skipped  int
	Failed   int
	Warnings []string
}

func xrayFirst(arr any) map[string]any {
	if a, ok := arr.([]any); ok && len(a) > 0 {
		if m, ok := objOf(a[0]); ok {
			return m
		}
	}
	return nil
}

func applyStreamSettings(server *ServerConfig, ss map[string]any) {
	if ss == nil {
		return
	}
	network := "tcp"
	if s, ok := asStr(ss["network"]); ok && s != "" {
		network = strings.ToLower(s)
	}
	switch network {
	case "ws":
		server.Network = new("ws")
		ws := getStringMap(ss["wsSettings"])
		headers := getStringMap(ws["headers"])
		host, _ := asStr(headers["Host"])
		if host == "" {
			host, _ = asStr(headers["host"])
		}
		w := &WebSocketSettings{}
		if p, ok := asStr(ws["path"]); ok && p != "" {
			w.Path = new(p)
		} else {
			w.Path = new("/")
		}
		if host != "" {
			w.Headers = map[string]string{"Host": host}
		}
		server.WSSettings = w
	case "grpc":
		server.Network = new("grpc")
		grpc := getStringMap(ss["grpcSettings"])
		sn, _ := asStr(grpc["serviceName"])
		server.GRPCSettings = &GrpcSettings{ServiceName: new(sn)}
	case "h2", "http":
		server.Network = new("http")
		h2 := getStringMap(ss["httpSettings"])
		h := &HTTPSettings{}
		if p, ok := asStr(h2["path"]); ok && p != "" {
			h.Path = new(p)
		} else {
			h.Path = new("/")
		}
		if hostVal := h2["host"]; hostVal != nil {
			if arr, ok := hostVal.([]any); ok {
				var hosts []string
				for _, x := range arr {
					if s, ok := asStr(x); ok {
						hosts = append(hosts, s)
					}
				}
				if hosts != nil {
					h.Host = hosts
				}
			} else if s, ok := asStr(hostVal); ok && s != "" {
				h.Host = []string{s}
			}
		}
		server.HTTPSettings = h
	case "httpupgrade":
		server.Network = new("httpupgrade")
		hu := getStringMap(ss["httpupgradeSettings"])
		host, _ := asStr(hu["host"])
		w := &WebSocketSettings{}
		if p, ok := asStr(hu["path"]); ok && p != "" {
			w.Path = new(p)
		} else {
			w.Path = new("/")
		}
		if host != "" {
			w.Headers = map[string]string{"Host": host}
		}
		server.WSSettings = w
	case "xhttp", "splithttp":
		server.Network = new("xhttp")
		opts := ss["xhttpSettings"]
		if opts == nil {
			opts = ss["splithttpSettings"]
		}
		if opts == nil {
			opts = map[string]any{}
		}
		parsed, err := parseXHttpSettings(opts)
		if err == nil {
			server.XHTTPSettings = parsed
		}
	case "tcp", "raw", "none":
		server.Network = new("tcp")
	}

	security := "none"
	if s, ok := asStr(ss["security"]); ok && s != "" {
		security = strings.ToLower(s)
	}
	switch security {
	case "tls", "xtls":
		server.Security = new("tls")
		tls := getStringMap(ss["tlsSettings"])
		ts := &TLSSettings{}
		if sn, ok := asStr(tls["serverName"]); ok {
			ts.ServerName = new(sn)
		}
		ts.AllowInsecure = new(tls["allowInsecure"] == true)
		if arr, ok := tls["alpn"].([]any); ok {
			ts.Alpn = anyArrToStrArr(arr)
		}
		fp, _ := asStr(tls["fingerprint"])
		if fp == "" {
			fp = "chrome"
		}
		ts.Fingerprint = new(fp)
		server.TLSSettings = ts
	case "reality":
		server.Security = new("reality")
		reality := getStringMap(ss["realitySettings"])
		ts := &TLSSettings{}
		if sn, ok := asStr(reality["serverName"]); ok {
			ts.ServerName = new(sn)
		}
		fp, _ := asStr(reality["fingerprint"])
		if fp == "" {
			fp = "chrome"
		}
		ts.Fingerprint = new(fp)
		server.TLSSettings = ts
		pk, _ := asStr(reality["publicKey"])
		rs := &RealitySettings{PublicKey: pk}
		if sid, ok := asStr(reality["shortId"]); ok {
			rs.ShortID = new(sid)
		}
		server.RealitySettings = rs
	default:
		server.Security = new("none")
	}
}

func mapXrayOutbound(o map[string]any, proto, now string) *ServerConfig {
	settings := getStringMap(o["settings"])
	tag, _ := asStr(o["tag"])

	base := func(address string, port float64) *ServerConfig {
		name := tag
		if name == "" {
			name = fmt.Sprintf("%s:%s", address, formatJSNumber(port))
		}
		return &ServerConfig{
			ID: newUUIDv4(), Name: name, Protocol: proto,
			Address: address, Port: port,
			CreatedAt: new(now), UpdatedAt: new(now),
		}
	}

	switch proto {
	case "vmess", "vless":
		vnext := xrayFirst(settings["vnext"])
		if vnext == nil {
			return nil
		}
		address, _ := asStr(vnext["address"])
		port, portOk := asNum(vnext["port"])
		user := xrayFirst(vnext["users"])
		uuid := ""
		if user != nil {
			uuid, _ = asStr(user["id"])
		}
		if address == "" || !portOk || port == 0 || uuid == "" {
			return nil
		}
		server := base(address, port)
		server.UUID = new(uuid)
		if proto == "vmess" {
			if n, ok := asNum(user["alterId"]); ok {
				server.AlterID = new(n)
			} else {
				server.AlterID = new(0.0)
			}
			sec, _ := asStr(user["security"])
			if sec == "" {
				sec = "auto"
			}
			server.VmessSecurity = new(sec)
		} else {
			if f, ok := asStr(user["flow"]); ok {
				server.Flow = new(f)
			}
			enc, _ := asStr(user["encryption"])
			if enc == "" {
				enc = "none"
			}
			server.Encryption = new(enc)
		}
		applyStreamSettings(server, getStringMap(o["streamSettings"]))
		return server
	case "trojan":
		srv := xrayFirst(settings["servers"])
		if srv == nil {
			return nil
		}
		address, _ := asStr(srv["address"])
		port, portOk := asNum(srv["port"])
		password, _ := asStr(srv["password"])
		if address == "" || !portOk || port == 0 || password == "" {
			return nil
		}
		server := base(address, port)
		server.Password = new(password)
		applyStreamSettings(server, getStringMap(o["streamSettings"]))
		return server
	case "shadowsocks":
		srv := xrayFirst(settings["servers"])
		if srv == nil {
			return nil
		}
		address, _ := asStr(srv["address"])
		port, portOk := asNum(srv["port"])
		method, _ := asStr(srv["method"])
		password, _ := asStr(srv["password"])
		if address == "" || !portOk || port == 0 || method == "" || password == "" {
			return nil
		}
		server := base(address, port)
		server.ShadowsocksSettings = &ShadowsocksSettings{Method: method, Password: password}
		applyStreamSettings(server, getStringMap(o["streamSettings"]))
		return server
	}
	return nil
}

func ParseXrayOutbounds(outbounds any, now string) XrayParseResult {
	result := XrayParseResult{}
	arr, ok := outbounds.([]any)
	if !ok {
		return result
	}
	skipByProto := map[string]int{}
	var skipOrder []string

	for _, obRaw := range arr {
		o, ok := objOf(obRaw)
		if !ok || o == nil {
			result.Failed++
			continue
		}
		protoStr, _ := asStr(o["protocol"])
		proto := strings.ToLower(protoStr)
		if !xraySupported[proto] {
			if !xrayInternal[proto] {
				result.Skipped++
				key := proto
				if key == "" {
					key = "(empty)"
				}
				if _, seen := skipByProto[key]; !seen {
					skipOrder = append(skipOrder, key)
				}
				skipByProto[key]++
			}
			continue
		}
		server := mapXrayOutbound(o, proto, now)
		if server != nil {
			server.CompatibilitySettings = &CompatibilitySettings{
				Engine: "xray", Outbound: deepCopyMap(o),
			}
			result.Servers = append(result.Servers, server)
		} else {
			result.Failed++
		}
	}

	if len(skipByProto) > 0 {
		var parts []string
		for _, p := range skipOrder {
			parts = append(parts, fmt.Sprintf("%s(%d)", p, skipByProto[p]))
		}
		result.Warnings = append(result.Warnings, fmt.Sprintf("跳过 %d 个不支持的 Xray 协议: %s", result.Skipped, strings.Join(parts, ", ")))
	}
	return result
}
