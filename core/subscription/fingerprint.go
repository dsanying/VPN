package subscription

import (
	"fmt"
	"strings"
)

// serverFingerprint：subscription-reconciliation.ts 同名函数移植。
// 协议 + 地址 + 端口 + 凭据 + 传输维度；刻意排除 name。
func ServerFingerprint(s *ServerConfig) string {
	cred := ""
	if s.UUID != nil && *s.UUID != "" {
		cred = *s.UUID
	} else if s.Password != nil && *s.Password != "" {
		cred = *s.Password
	} else if s.ShadowsocksSettings != nil && s.ShadowsocksSettings.Password != "" {
		cred = s.ShadowsocksSettings.Password
	} else if s.Username != nil && *s.Username != "" {
		cred = *s.Username
	} else if s.SSHSettings != nil && s.SSHSettings.Password != nil && *s.SSHSettings.Password != "" {
		cred = *s.SSHSettings.Password
	} else if s.WireGuardSettings != nil && s.WireGuardSettings.PeerPublicKey != "" {
		cred = s.WireGuardSettings.PeerPublicKey
	}

	var native map[string]any
	engine := ""
	if s.CompatibilitySettings != nil {
		native = s.CompatibilitySettings.Outbound
		engine = s.CompatibilitySettings.Engine
	}
	nativeCred := ""
	if native != nil {
		if v, ok := native["password"].(string); ok && v != "" {
			nativeCred = v
		} else if v, ok := native["uuid"].(string); ok && v != "" {
			nativeCred = v
		} else if settings, ok := native["settings"].(map[string]any); ok {
			if vnext, ok := settings["vnext"].([]any); ok && len(vnext) > 0 {
				if v0, ok := vnext[0].(map[string]any); ok {
					if users, ok := v0["users"].([]any); ok && len(users) > 0 {
						if u0, ok := users[0].(map[string]any); ok {
							if id, ok := u0["id"].(string); ok {
								nativeCred = id
							}
						}
					}
				}
			}
			if nativeCred == "" {
				if servers, ok := settings["servers"].([]any); ok && len(servers) > 0 {
					if s0, ok := servers[0].(map[string]any); ok {
						if pw, ok := s0["password"].(string); ok {
							nativeCred = pw
						}
					}
				}
			}
		}
	}
	protocol := s.Protocol
	if native != nil {
		t := ""
		if v, ok := native["type"].(string); ok {
			t = v
		} else if v, ok := native["protocol"].(string); ok {
			t = v
		}
		protocol = engine + ":" + t
	}
	network := ""
	if native != nil {
		if ss, ok := native["streamSettings"].(map[string]any); ok {
			if n, ok := ss["network"].(string); ok && n != "" {
				network = n
			}
		}
	}
	if network == "" && s.Network != nil && *s.Network != "" {
		network = *s.Network
	}
	if network == "" {
		network = "tcp"
	}
	finalCred := cred
	if nativeCred != "" {
		finalCred = nativeCred
	}
	return fmt.Sprintf("%s|%s|%s|%s|%s",
		strings.ToLower(protocol), s.Address, formatJSNumber(s.Port), finalCred, strings.ToLower(network))
}

// DedupeByFingerprint：保序去重。
func DedupeByFingerprint(servers []*ServerConfig) []*ServerConfig {
	seen := map[string]bool{}
	var out []*ServerConfig
	for _, s := range servers {
		key := ServerFingerprint(s)
		if !seen[key] {
			seen[key] = true
			out = append(out, s)
		}
	}
	return out
}
