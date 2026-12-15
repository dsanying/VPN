package business

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/dsanying/shadowvpn-core/config"
	"github.com/dsanying/shadowvpn-core/subscription"
)

// ---- portable-subscription-manager.ts 移植：durable 业务编排 ----
// 宿主供网络事实（HostTextTransport）与 post-commit 工作（afterCommit）。

// subscriptionFlight：在飞同步/预览（同 id+url 去重共享；url 变化取消旧的）。
type subscriptionFlight struct {
	url    string
	cancel context.CancelFunc
	done   chan struct{}
	result CommitOutcome
	err    error
}

type previewFlight struct {
	cancel context.CancelFunc
	done   chan struct{}
	result SubscriptionPreviewResult
}

// SubscriptionManager：订阅同步编排（获取策略/条件更新/失败保留原节点/节点 reconciliation）。
type SubscriptionManager struct {
	config         *config.ConfigRepository
	host           HostTextTransport
	proxyAvailable func() bool
	afterCommit    func(groupID string, restartRequired bool) error

	mu       sync.Mutex
	flights  map[string]*subscriptionFlight
	previews map[string]*previewFlight
	closed   bool
}

func NewSubscriptionManager(
	repository *config.ConfigRepository,
	host HostTextTransport,
	proxyAvailable func() bool,
	afterCommit func(groupID string, restartRequired bool) error,
) *SubscriptionManager {
	return &SubscriptionManager{
		config:         repository,
		host:           host,
		proxyAvailable: proxyAvailable,
		afterCommit:    afterCommit,
		flights:        map[string]*subscriptionFlight{},
		previews:       map[string]*previewFlight{},
	}
}

// fetch：'auto' 路径——先直连，可重试失败且代理可用时转代理（至多各一次）。
func (m *SubscriptionManager) fetch(ctx context.Context, rawURL string) (*HostTextResponse, error) {
	requester := NewHostTextRequester(m.host)
	type outcome struct {
		response *HostTextResponse
		err      error
	}
	return RequestSubscription("auto", m.proxyAvailable, func(proxy bool) (*HostTextResponse, error) {
		route := "direct"
		if proxy {
			route = "current"
		}
		result, err := requester.Request(ctx, rawURL, route, DefaultSubscriptionUserAgent, false)
		if err != nil {
			return nil, err
		}
		if result.Status < 200 || result.Status >= 300 {
			code := "HTTP_INVALID_RESPONSE"
			if result.Status == 429 || result.Status >= 500 {
				code = "HTTP_REQUEST_FAILED"
			}
			return nil, &DiagError{
				Message: fmt.Sprintf("Subscription HTTP %d", result.Status),
				Diag:    FailureDiagnostics{HTTPStatus: result.Status},
				Cause:   &CodedError{Code: code, Message: fmt.Sprintf("Subscription HTTP %d", result.Status)},
			}
		}
		return result, nil
	}, IsRetryableHostTextError)
}

// 服务器 JSON 文档化：typed 解析产物 → map（键存在性语义经 custom MarshalJSON 保留）。
func serverToMap(server *subscription.ServerConfig) map[string]any {
	raw, err := json.Marshal(server)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func serversToMaps(servers []*subscription.ServerConfig) []map[string]any {
	out := make([]map[string]any, 0, len(servers))
	for _, server := range servers {
		if m := serverToMap(server); m != nil {
			out = append(out, m)
		}
	}
	return out
}

// materializeParsedIdentities：core/subscription 当前把 id/createdAt/updatedAt 硬编码为字面
// "UUID"/"NOW"（其黄金测试归一化掩盖了这一点——已上报）。TS 语义为每节点 crypto.randomUUID()
// + 真实时间戳；身份补缺在编排层一次到位（reconcile 按指纹对账，不依赖 parse 期 id 稳定性）。
func materializeParsedIdentities(servers []map[string]any, now string) {
	for _, server := range servers {
		if asStr(server["id"]) == "UUID" || asStr(server["id"]) == "" {
			server["id"] = randomUUID()
		}
		if asStr(server["createdAt"]) == "NOW" || asStr(server["createdAt"]) == "" {
			server["createdAt"] = now
		}
		if asStr(server["updatedAt"]) == "NOW" || asStr(server["updatedAt"]) == "" {
			server["updatedAt"] = now
		}
	}
}

var errSubscriptionNotFound = errors.New("Subscription not found")

// SetAfterCommit：装配环回填（构造期 refresh 未就绪；调用时机在任何 Sync 之前）。
func (m *SubscriptionManager) SetAfterCommit(fn func(groupID string, restartRequired bool) error) {
	m.mu.Lock()
	m.afterCommit = fn
	m.mu.Unlock()
}

// parseBody：trim + 信封解包 + 解析；失败时把脱敏预览/上游消息挂到诊断上（首个写入者胜出）。
func (m *SubscriptionManager) parseBody(ctx context.Context, body, subscriptionID string) (*subscription.ContentResult, string, error) {
	trimmed := strings.TrimSpace(body)
	parseBody := trimmed
	if unwrapped := UnwrapNestedContainer(trimmed); unwrapped != "" {
		parseBody = unwrapped
	}
	parser := &subscription.Parser{
		// 解析日志面：nil Log 会在跳过计数时报 nil panic（core/subscription 的 ParseLog.add
		// 是值接收者语义）；TS 把这些警告进日志仓储，业务编排层当前不落该面。
		Log: &subscription.ParseLog{},
		Fetch: func(providerURL string) (string, error) {
			response, err := m.fetch(ctx, providerURL)
			if err != nil {
				return "", err
			}
			return response.Body, nil
		},
	}
	parsed, err := parser.ParseSubscriptionContent(parseBody, subscriptionID, true, true)
	if err != nil {
		// 失败诊断：格式/结构类失败挂响应体预览（体积超限由 fetch 层负责）；首个写入者胜出。
		if err.Error() != "订阅内容体积超过上限" {
			carrier := &PreviewCarrier{}
			AttachBodyPreview(carrier, trimmed)
			AttachUpstreamMessage(carrier, trimmed)
			return nil, parseBody, &DiagError{
				Message: err.Error(),
				Diag: FailureDiagnostics{
					BodyPreview:     carrier.BodyPreview,
					UpstreamMessage: carrier.UpstreamMessage,
				},
				Cause: err,
			}
		}
		return nil, parseBody, err
	}
	return parsed, parseBody, nil
}

// Sync：同步一个订阅组。并发同 url 共享同一请求；url 变化取消旧飞行。
func (m *SubscriptionManager) Sync(id string) (SubscriptionCommitResult, error) {
	saved, err := m.config.Read()
	if err != nil {
		return SubscriptionCommitResult{}, err
	}
	source := findSubscription(saved, id)
	if source == nil {
		return SubscriptionCommitResult{}, errSubscriptionNotFound
	}
	sourceURL := asStr(source["url"])

	m.mu.Lock()
	if existing, ok := m.flights[id]; ok {
		if existing.url == sourceURL {
			m.mu.Unlock()
			<-existing.done
			return existing.result.Result, existing.err
		}
		existing.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	flight := &subscriptionFlight{url: sourceURL, cancel: cancel, done: make(chan struct{})}
	m.flights[id] = flight
	m.mu.Unlock()

	go m.runSync(ctx, flight, id, sourceURL)

	<-flight.done
	return flight.result.Result, flight.err
}

func (m *SubscriptionManager) runSync(ctx context.Context, flight *subscriptionFlight, id, sourceURL string) {
	defer close(flight.done)
	defer func() {
		m.mu.Lock()
		if m.flights[id] == flight {
			delete(m.flights, id)
		}
		m.mu.Unlock()
	}()

	var usage Usage
	var headers map[string]string
	parsed, _, err := func() (*subscription.ContentResult, string, error) {
		response, err := m.fetch(ctx, sourceURL)
		if err != nil {
			return nil, "", err
		}
		headers = response.Headers
		usage = ParseSubscriptionUserInfo(response.Headers["subscription-userinfo"])
		return m.parseBody(ctx, response.Body, id)
	}()

	if err != nil || ctx.Err() != nil {
		if err == nil {
			err = ErrAborted
		}
		// 失败诊断持久化（仅拉取/解析阶段；节点保留原样防穿仓）。订阅被并发删除时静默放弃。
		if ctx.Err() == nil {
			enriched := EnrichUpstreamEmpty(err, usage)
			_, _ = m.config.Update(func(draft map[string]any) (map[string]any, error) {
				live := findSubscription(draft, id)
				if live != nil && asStr(live["url"]) == sourceURL {
					live["lastSyncError"] = BuildLastSyncError(enriched, isoNow())
					if usage != nil {
						live["userInfo"] = usage
					}
				}
				return draft, nil
			})
		}
		flight.err = err
		return
	}
	if ctx.Err() != nil {
		flight.err = ErrAborted
		return
	}

	// 提交阶段：durable write 失败保留原配置不变量由仓储保证。
	servers := serversToMaps(parsed.Servers)
	materializeParsedIdentities(servers, isoNow())
	fetched := FetchedSubscription{
		Servers:         servers,
		Partial:         parsed.Partial || parsed.HasPartial,
		FailedProviders: parsed.FailedProviders,
		UserInfo:        usage,
		ETag:            headers["etag"],
		LastModified:    headers["last-modified"],
		// 本宿主恒拉取新鲜内容；provider 资源不会被 304 掩盖。
		HasProviders: boolPtr(serversAnyProvider(parsed.Servers)),
	}
	now := isoNow()
	var committed CommitOutcome
	_, err = m.config.Update(func(draft map[string]any) (map[string]any, error) {
		if ctx.Err() != nil {
			return draft, ErrAborted
		}
		outcome, err := CommitSubscriptionResult(draft, id, sourceURL, fetched, now, ExitRankingContext{})
		if err != nil {
			return draft, err
		}
		committed = outcome
		return draft, nil
	})
	if err != nil {
		flight.err = err
		return
	}
	if m.afterCommit != nil {
		if err := m.afterCommit(id, committed.RestartRequired); err != nil {
			flight.err = err
			return
		}
	}
	flight.result = committed
}

func serversAnyProvider(servers []*subscription.ServerConfig) bool {
	for _, server := range servers {
		if server.ProviderName != nil {
			return true
		}
	}
	return false
}

// Preview：新增订阅预检——拉取+解析但不写 config、不建记录、不碰 reconcile。
func (m *SubscriptionManager) Preview(rawURL string) SubscriptionPreviewResult {
	m.mu.Lock()
	if existing, ok := m.previews[rawURL]; ok {
		m.mu.Unlock()
		<-existing.done
		return existing.result
	}
	ctx, cancel := context.WithCancel(context.Background())
	flight := &previewFlight{cancel: cancel, done: make(chan struct{})}
	m.previews[rawURL] = flight
	m.mu.Unlock()

	go m.runPreview(ctx, flight, rawURL)
	<-flight.done
	return flight.result
}

func (m *SubscriptionManager) runPreview(ctx context.Context, flight *previewFlight, rawURL string) {
	defer close(flight.done)
	defer func() {
		m.mu.Lock()
		if m.previews[rawURL] == flight {
			delete(m.previews, rawURL)
		}
		m.mu.Unlock()
	}()

	response, err := m.fetch(ctx, rawURL)
	var parsed *subscription.ContentResult
	if err == nil {
		parsed, _, err = m.parseBody(ctx, response.Body, "preview")
	}
	if err == nil && ctx.Err() != nil {
		err = ErrAborted
	}
	if err != nil {
		code := HostErrorCode(err)
		httpStatus := DiagOf(err).HTTPStatus
		kind, status := ClassifySubscriptionError(err.Error(), code, httpStatus)
		result := SubscriptionPreviewResult{OK: false, ErrorKind: kind}
		if status != 0 {
			result.HTTPStatus = status
		}
		flight.result = result
		return
	}
	maps := serversToMaps(parsed.Servers)
	materializeParsedIdentities(maps, isoNow())
	// 计数按首见插入序（mobile 管理器语义，非桌面排序版）。
	counts := map[string]int{}
	order := []string{}
	for _, server := range maps {
		protocol := asStr(server["protocol"])
		if _, seen := counts[protocol]; !seen {
			order = append(order, protocol)
		}
		counts[protocol]++
	}
	protocols := make([]ProtocolCount, 0, len(order))
	for _, protocol := range order {
		protocols = append(protocols, ProtocolCount{Protocol: protocol, Count: counts[protocol]})
	}
	result := SubscriptionPreviewResult{
		OK:        len(maps) > 0,
		NodeCount: len(maps),
		Protocols: protocols,
	}
	if len(maps) == 0 {
		result.ErrorKind = ErrKindEmpty
	}
	flight.result = result
}

// Cancel：取消在飞同步（订阅删除时调用）。
func (m *SubscriptionManager) Cancel(id string) {
	m.mu.Lock()
	flight := m.flights[id]
	m.mu.Unlock()
	if flight != nil {
		flight.cancel()
	}
}

// Close：取消全部在飞同步与预览。
func (m *SubscriptionManager) Close() {
	m.mu.Lock()
	previews := m.previews
	flights := m.flights
	m.previews = map[string]*previewFlight{}
	m.flights = map[string]*subscriptionFlight{}
	m.closed = true
	m.mu.Unlock()
	for _, flight := range previews {
		flight.cancel()
	}
	for _, flight := range flights {
		flight.cancel()
	}
}
