package business

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/dsanying/shadowvpn-core/config"
)

// ---- ip-trace.ts + portable-ip-info.ts 移植：durable、事件驱动事实；读绝不发起请求 ----

var ipv4PartRe = regexp.MustCompile(`^(0|[1-9]\d{0,2})$`)
var ipv6ZoneRe = regexp.MustCompile(`^[a-zA-Z0-9_.:-]+$`)
var ipv6HexRe = regexp.MustCompile(`(?i)^[\da-f:]+$`)
var ipv6GroupRe = regexp.MustCompile(`(?i)^[\da-f]{1,4}$`)

func isIPv4Literal(ip string) bool {
	parts := strings.Split(ip, ".")
	if len(parts) != 4 {
		return false
	}
	for _, part := range parts {
		if !ipv4PartRe.MatchString(part) {
			return false
		}
		n := 0
		for _, c := range part {
			n = n*10 + int(c-'0')
		}
		if n > 255 {
			return false
		}
	}
	return true
}

// IsIPLiteral：字面量校验（浏览器与原生业务引擎通用）；scoped IPv6 同 Node isIP。
func IsIPLiteral(value string) bool {
	if isIPv4Literal(value) {
		return true
	}
	address := value
	if zone := strings.Index(address, "%"); zone >= 0 {
		if !ipv6ZoneRe.MatchString(address[zone+1:]) {
			return false
		}
		address = address[:zone]
	}
	if strings.Contains(address, ".") {
		colon := strings.LastIndex(address, ":")
		if colon < 0 || !isIPv4Literal(address[colon+1:]) {
			return false
		}
		address = address[:colon+1] + "0:0"
	}
	if !ipv6HexRe.MatchString(address) {
		return false
	}
	compressed := strings.Split(address, "::")
	if len(compressed) > 2 {
		return false
	}
	groups := []string{}
	for _, part := range compressed {
		if part != "" {
			groups = append(groups, strings.Split(part, ":")...)
		}
	}
	for _, part := range groups {
		if !ipv6GroupRe.MatchString(part) {
			return false
		}
	}
	if len(compressed) == 2 {
		return len(groups) < 8
	}
	return len(groups) == 8
}

// IPInfo：出口事实。
type IPInfo struct {
	IP          string `json:"ip"`
	CountryCode string `json:"countryCode,omitempty"`
}

// ParseIPTrace：只解析已验证 trace 事实；门户 HTML 与畸形地址绝不成为结果。
func ParseIPTrace(body string) *IPInfo {
	if len(body) > 64*1024 {
		return nil
	}
	fields := map[string]string{}
	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSpace(raw)
		separator := strings.Index(line, "=")
		if separator > 0 {
			fields[line[:separator]] = strings.TrimSpace(line[separator+1:])
		}
	}
	ip := fields["ip"]
	if ip == "" || !IsIPLiteral(ip) {
		return nil
	}
	out := &IPInfo{IP: ip}
	loc := strings.ToUpper(fields["loc"])
	if len(loc) == 2 && loc[0] >= 'A' && loc[0] <= 'Z' && loc[1] >= 'A' && loc[1] <= 'Z' && loc != "XX" {
		out.CountryCode = loc
	}
	return out
}

// IPInfoSnapshot：direct/proxy 出口快照。
type IPInfoSnapshot struct {
	Direct    *IPInfo `json:"direct"`
	Proxy     *IPInfo `json:"proxy"`
	UpdatedAt int64   `json:"updatedAt"`
	Loading   bool    `json:"loading,omitempty"`
	Error     string  `json:"error,omitempty"`
}

// IPInfoHost：身份与追踪原语（编排层注入实现）。
type IPInfoHost interface {
	Identity(ctx context.Context) (key string, proxy bool, err error)
	Trace(ctx context.Context, route, target string) (status int, body string, err error)
}

var ipTraceTargets = []string{
	"https://cloudflare.com/cdn-cgi/trace",
	"https://www.cloudflare.com/cdn-cgi/trace",
}

// IPInfoService：过期代际绝不提交。
type IPInfoService struct {
	store config.DocumentStore
	host  IPInfoHost
	emit  func(value IPInfoSnapshot)

	mu           sync.Mutex
	value        IPInfoSnapshot
	identity     string
	initialized  bool
	generation   int
	closed       bool
	ensuring     bool
	ensureDone   chan struct{}
	ensureErr    error
	cancelActive context.CancelFunc
}

func NewIPInfoService(store config.DocumentStore, host IPInfoHost, emit func(value IPInfoSnapshot)) *IPInfoService {
	return &IPInfoService{
		store: store,
		host:  host,
		emit:  emit,
		value: IPInfoSnapshot{UpdatedAt: 0},
	}
}

func validSavedIPInfo(entry any) bool {
	if entry == nil {
		return true
	}
	m, ok := asMap(entry)
	if !ok {
		return false
	}
	ip := asStr(m["ip"])
	return ip != "" && ParseIPTrace("ip="+ip) != nil
}

// Read：初始化时水合持久缓存；读绝不发起请求。
func (s *IPInfoService) Read() (IPInfoSnapshot, error) {
	s.mu.Lock()
	if !s.initialized && !s.closed {
		content, found, err := s.store.ReadDocument("ip-info")
		if err == nil && found {
			var saved struct {
				Identity string `json:"identity"`
				Value    struct {
					Direct    any    `json:"direct"`
					Proxy     any    `json:"proxy"`
					UpdatedAt int64  `json:"updatedAt"`
					Error     string `json:"error"`
				} `json:"value"`
			}
			if json.Unmarshal([]byte(content), &saved) == nil &&
				saved.Identity != "" && validSavedIPInfo(saved.Value.Direct) && validSavedIPInfo(saved.Value.Proxy) {
				s.identity = saved.Identity
				s.value = IPInfoSnapshot{
					Direct:    decodeIPInfo(saved.Value.Direct),
					Proxy:     decodeIPInfo(saved.Value.Proxy),
					UpdatedAt: saved.Value.UpdatedAt,
				}
				if saved.Value.Error != "" {
					s.value.Error = "出口检测失败"
				}
			}
		}
		s.initialized = true
	}
	value := s.value
	s.mu.Unlock()
	return value, nil
}

func decodeIPInfo(raw any) *IPInfo {
	m, ok := asMap(raw)
	if !ok {
		return nil
	}
	info := &IPInfo{IP: asStr(m["ip"]), CountryCode: asStr(m["countryCode"])}
	if info.IP == "" {
		return nil
	}
	return info
}

func (s *IPInfoService) publish(value IPInfoSnapshot) {
	s.value = value
	if s.emit != nil {
		s.emit(value)
	}
}

// EnsureCurrent：身份变化/过期/在飞加载 → 刷新；否则读缓存。
func (s *IPInfoService) EnsureCurrent(ctx context.Context) (IPInfoSnapshot, error) {
	s.mu.Lock()
	if s.ensuring {
		done := s.ensureDone
		s.mu.Unlock()
		<-done
		return s.Read()
	}
	s.ensuring = true
	s.ensureDone = make(chan struct{})
	done := s.ensureDone
	s.mu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			s.mu.Lock()
			s.ensuring = false
			s.mu.Unlock()
		}()
		_, _ = s.Read()
		key, _, err := s.host.Identity(ctx)
		if err != nil {
			return
		}
		s.mu.Lock()
		stale := key != s.identity || !ObservationIsFresh(float64(s.value.UpdatedAt), 0) || s.value.Loading
		closed := s.closed
		s.mu.Unlock()
		if !closed && stale {
			_ = s.Refresh(ctx)
		}
	}()

	<-done
	return s.Read()
}

// Refresh：直连+代理双路 trace；失败保留旧值并标错误。
func (s *IPInfoService) Refresh(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.generation++
	generation := s.generation
	if s.cancelActive != nil {
		s.cancelActive()
	}
	probeCtx, cancelProbe := context.WithCancel(context.Background())
	s.cancelActive = cancelProbe
	s.mu.Unlock()

	timer := time.AfterFunc(20*time.Second, cancelProbe)
	defer timer.Stop()
	defer cancelProbe()

	current := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.closed && generation == s.generation
	}

	if _, err := s.Read(); err != nil {
		return err
	}
	key, proxy, err := s.host.Identity(probeCtx)
	if err != nil {
		return err
	}
	if !current() || probeCtx.Err() != nil {
		return nil
	}
	s.mu.Lock()
	var previous IPInfoSnapshot
	if key == s.identity {
		previous = s.value
	} else {
		previous = IPInfoSnapshot{UpdatedAt: 0}
	}
	s.identity = key
	loading := previous
	if !proxy {
		loading.Proxy = nil
	}
	loading.Loading = true
	s.publish(loading)
	s.mu.Unlock()

	detect := func(route string) *IPInfo {
		for _, target := range ipTraceTargets {
			if probeCtx.Err() != nil {
				return nil
			}
			status, body, err := s.host.Trace(probeCtx, route, target)
			if err != nil {
				continue
			}
			if probeCtx.Err() != nil {
				return nil
			}
			if status >= 200 && status < 300 {
				if result := ParseIPTrace(body); result != nil {
					return result
				}
			}
		}
		return nil
	}

	type routeResult struct {
		info *IPInfo
	}
	directCh := make(chan routeResult, 1)
	proxyCh := make(chan routeResult, 1)
	go func() { directCh <- routeResult{detect("direct")} }()
	go func() {
		if proxy {
			proxyCh <- routeResult{detect("proxy")}
		} else {
			proxyCh <- routeResult{nil}
		}
	}()
	directResult := <-directCh
	proxyResult := <-proxyCh

	if !current() {
		return nil
	}
	direct := directResult.info
	proxyInfo := proxyResult.info
	hasError := direct == nil || (proxy && proxyInfo == nil)
	value := IPInfoSnapshot{
		Direct:    direct,
		UpdatedAt: nowMillis(),
	}
	if value.Direct == nil {
		value.Direct = previous.Direct
	}
	if proxy {
		value.Proxy = proxyInfo
		if value.Proxy == nil {
			value.Proxy = previous.Proxy
		}
	}
	if hasError {
		value.Error = "出口检测失败"
	}
	savedRaw, err := json.Marshal(map[string]any{"identity": key, "value": value})
	if err == nil && current() {
		if err := s.store.WriteDocument("ip-info", string(savedRaw)); err != nil {
			return err
		}
	}
	if current() {
		s.mu.Lock()
		s.publish(value)
		s.mu.Unlock()
	}
	return nil
}

// Close：作废代际并取消在飞。
func (s *IPInfoService) Close() {
	s.mu.Lock()
	s.closed = true
	s.generation++
	if s.cancelActive != nil {
		s.cancelActive()
	}
	s.mu.Unlock()
}
