package business

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/dsanying/shadowvpn-core/config"
)

// ---- website-catalog.ts + website-probe.ts + portable-website-measurements.ts 移植 ----
// 官方公开页探测；页面可达不代表账号登录/播放/完整解锁。

// WebsiteCatalog：service id → 官方页。
var WebsiteCatalog = []struct {
	ID  string
	URL string
}{
	{"google", "https://www.google.com/"},
	{"youtube", "https://www.youtube.com/"},
	{"instagram", "https://www.instagram.com/"},
	{"facebook", "https://www.facebook.com/"},
	{"twitter", "https://x.com/"},
	{"telegram", "https://web.telegram.org/"},
	{"tiktok", "https://www.tiktok.com/"},
	{"github", "https://github.com/"},
	{"wikipedia", "https://www.wikipedia.org/"},
	{"reddit", "https://www.reddit.com/"},
	{"chatgpt", "https://chatgpt.com/"},
	{"claude", "https://claude.ai/"},
	{"gemini", "https://gemini.google.com/"},
	{"netflix", "https://www.netflix.com/"},
	{"disney", "https://www.disneyplus.com/"},
	{"spotify", "https://open.spotify.com/"},
}

// UnlockResult：单服务检测结果。
type UnlockResult struct {
	Status     string `json:"status"` // ok | blocked | timeout | error（idle/checking/partial 不由本轮产出）
	HTTPStatus int    `json:"httpStatus,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// UnlockSnapshot：一轮检测完整快照。
type UnlockSnapshot struct {
	Route     string                  `json:"route,omitempty"` // direct | routed
	Results   map[string]UnlockResult `json:"results"`
	CheckedAt int64                   `json:"checkedAt"`
	Egress    any                     `json:"egress"`
}

// classifyWebsite：deny 判定只看短错误响应/显式拒绝重定向；无 marker 不推断。
// 本路径 body 恒空（headersOnly 探测），403/451  denialBody 不命中——与 TS 同参同果。
func classifyWebsite(status int) UnlockResult {
	if status < 200 || status >= 600 {
		return UnlockResult{Status: "error", HTTPStatus: status, Reason: "invalid-http-response"}
	}
	return UnlockResult{Status: "ok", HTTPStatus: status, Reason: "http-response-received"}
}

// WebsiteNetworkContext：当前系统路由身份。
type WebsiteNetworkContext struct {
	Identity string
	Route    string // direct | routed
}

func emptyUnlockSnapshot() UnlockSnapshot {
	return UnlockSnapshot{Results: map[string]UnlockResult{}, CheckedAt: 0, Egress: nil}
}

// WebsiteMeasurements：当前系统路由的 durable 测量；读页面绝不发起请求。
type WebsiteMeasurements struct {
	store   config.DocumentStore
	host    HostTextTransport
	context func(ctx context.Context) (WebsiteNetworkContext, error)
	publish func(snapshot UnlockSnapshot)

	mu        sync.Mutex
	flying    bool
	flyDone   chan struct{}
	flyResult UnlockSnapshot
	flyErr    error
	cancel    context.CancelFunc
	closed    bool
	revision  int
}

func NewWebsiteMeasurements(
	store config.DocumentStore,
	host HostTextTransport,
	contextFn func(ctx context.Context) (WebsiteNetworkContext, error),
	publish func(snapshot UnlockSnapshot),
) *WebsiteMeasurements {
	return &WebsiteMeasurements{store: store, host: host, context: contextFn, publish: publish}
}

func validUnlockResultShape(value any) bool {
	m, ok := asMap(value)
	if !ok {
		return false
	}
	switch asStr(m["status"]) {
	case "ok", "blocked", "timeout", "error":
	default:
		return false
	}
	if raw, present := m["httpStatus"]; present {
		status, isNum := raw.(float64)
		if !isNum || status != float64(int64(status)) || status < 200 || status > 599 {
			return false
		}
	}
	return true
}

// Read：身份/路由不匹配或形状非法 → 空快照。
func (m *WebsiteMeasurements) Read(ctx context.Context) (UnlockSnapshot, error) {
	content, found, err := m.store.ReadDocument("website-measurements")
	if err != nil || !found {
		return emptyUnlockSnapshot(), err
	}
	var saved map[string]any
	if err := json.Unmarshal([]byte(content), &saved); err != nil {
		return emptyUnlockSnapshot(), nil
	}
	networkContext, err := m.context(ctx)
	if err != nil {
		return emptyUnlockSnapshot(), err
	}
	if asNum(saved["schema"]) != 1 || asStr(saved["identity"]) != networkContext.Identity {
		return emptyUnlockSnapshot(), nil
	}
	snapshot, ok := asMap(saved["snapshot"])
	if !ok {
		return emptyUnlockSnapshot(), nil
	}
	checkedAt, isNum := snapshot["checkedAt"].(float64)
	if !isNum || checkedAt <= 0 || asStr(snapshot["route"]) != networkContext.Route {
		return emptyUnlockSnapshot(), nil
	}
	resultsRaw, ok := asMap(snapshot["results"])
	if !ok {
		return emptyUnlockSnapshot(), nil
	}
	results := map[string]UnlockResult{}
	for _, entry := range WebsiteCatalog {
		raw, present := resultsRaw[entry.ID]
		if !present || !validUnlockResultShape(raw) {
			return emptyUnlockSnapshot(), nil
		}
		m2, _ := asMap(raw)
		result := UnlockResult{Status: asStr(m2["status"])}
		if status, ok := m2["httpStatus"].(float64); ok {
			result.HTTPStatus = int(status)
		}
		results[entry.ID] = result
	}
	return UnlockSnapshot{
		Route:     networkContext.Route,
		CheckedAt: int64(checkedAt),
		Egress:    nil,
		Results:   results,
	}, nil
}

// EnsureCurrent：新鲜 → 缓存；否则跑一轮。
func (m *WebsiteMeasurements) EnsureCurrent(ctx context.Context) (UnlockSnapshot, error) {
	snapshot, err := m.Read(ctx)
	if err != nil {
		return emptyUnlockSnapshot(), err
	}
	if ObservationIsFresh(float64(snapshot.CheckedAt), 0) {
		return snapshot, nil
	}
	return m.Run(ctx)
}

// Run：4 并发 worker 逐服务探测；身份/代际变化绝不提交。
func (m *WebsiteMeasurements) Run(ctx context.Context) (UnlockSnapshot, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return emptyUnlockSnapshot(), errors.New("网站检测服务已关闭")
	}
	if m.flying {
		done := m.flyDone
		m.mu.Unlock()
		<-done
		return m.flyResult, m.flyErr
	}
	probeCtx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.flying = true
	m.flyDone = make(chan struct{})
	m.flyResult = emptyUnlockSnapshot()
	m.flyErr = nil
	revision := m.revision
	done := m.flyDone
	m.mu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			m.mu.Lock()
			m.flying = false
			m.cancel = nil
			m.mu.Unlock()
		}()
		result, err := m.runProbes(probeCtx, revision)
		m.mu.Lock()
		m.flyResult = result
		m.flyErr = err
		m.mu.Unlock()
	}()

	<-done
	m.mu.Lock()
	result, err := m.flyResult, m.flyErr
	m.mu.Unlock()
	return result, err
}

func (m *WebsiteMeasurements) runProbes(probeCtx context.Context, revision int) (UnlockSnapshot, error) {
	networkContext, err := m.context(probeCtx)
	if err != nil {
		return emptyUnlockSnapshot(), err
	}
	results := map[string]UnlockResult{}
	var resultsMu sync.Mutex
	requester := NewHostTextRequester(m.host)

	ids := make(chan int, len(WebsiteCatalog))
	go func() {
		for i := range WebsiteCatalog {
			ids <- i
		}
		close(ids)
	}()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range ids {
				if probeCtx.Err() != nil {
					return
				}
				entry := WebsiteCatalog[index]
				response, err := requester.Request(probeCtx, entry.URL, "current", "ShadowVPN", true)
				resultsMu.Lock()
				if err != nil {
					if probeCtx.Err() == nil {
						status := "error"
						if HostErrorCode(err) == "HTTP_TIMEOUT" {
							status = "timeout"
						}
						results[entry.ID] = UnlockResult{Status: status}
					}
				} else {
					results[entry.ID] = classifyWebsite(response.Status)
				}
				resultsMu.Unlock()
			}
		}()
	}
	wg.Wait()

	if probeCtx.Err() != nil {
		return emptyUnlockSnapshot(), errors.New("网络路径已变更")
	}
	m.mu.Lock()
	currentRevision := m.revision
	m.mu.Unlock()
	if revision != currentRevision {
		return emptyUnlockSnapshot(), errors.New("网络路径已变更")
	}
	after, err := m.context(probeCtx)
	if err != nil {
		return emptyUnlockSnapshot(), err
	}
	if after.Identity != networkContext.Identity {
		return emptyUnlockSnapshot(), errors.New("网络路径已变更")
	}
	snapshot := UnlockSnapshot{
		Route:     networkContext.Route,
		Results:   results,
		CheckedAt: nowMillis(),
		Egress:    nil,
	}
	raw, err := json.Marshal(map[string]any{
		"schema":   1,
		"identity": networkContext.Identity,
		"snapshot": snapshot,
	})
	if err != nil {
		return emptyUnlockSnapshot(), err
	}
	if err := m.store.WriteDocument("website-measurements", string(raw)); err != nil {
		return emptyUnlockSnapshot(), err
	}
	m.mu.Lock()
	if probeCtx.Err() != nil || revision != m.revision {
		m.mu.Unlock()
		return emptyUnlockSnapshot(), errors.New("网络路径已变更")
	}
	m.mu.Unlock()
	if m.publish != nil {
		m.publish(snapshot)
	}
	return snapshot, nil
}

// Invalidate：代际递增 + 取消在飞（状态变化的唯一解除点）。
func (m *WebsiteMeasurements) Invalidate() {
	m.mu.Lock()
	m.revision++
	if m.cancel != nil {
		m.cancel()
	}
	m.mu.Unlock()
}

// Close：关闭服务。
func (m *WebsiteMeasurements) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.Invalidate()
}

var _ = strings.TrimSpace
